package swarm

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

const (
	defaultMaxConcurrent = 4
	maxBatchTasks        = 6
)

var safeIDRe = regexp.MustCompile(`[^a-z0-9_-]+`)

// ModelEndpoint pairs an llm.Client with its model id, scheduling key, and
// short display label ("main" or "speed").
type ModelEndpoint struct {
	Client      llm.Client
	Model       string
	EndpointKey string
	Label       string
}

// Config configures a swarm Manager.
type Config struct {
	AppCfg        *config.Config
	Main          ModelEndpoint
	Speed         ModelEndpoint
	Scheduler     *EndpointScheduler
	Prober        ProbeProvider // optional; nil leaves unit tests deterministic
	Observer      Observer
	MaxConcurrent int
}

// Manager coordinates bounded, local-first swarms of typed workers.
type Manager struct {
	mu          sync.RWMutex
	cfg         Config
	last        Snapshot
	lastBatchID uint64
	lastSeq     uint64
	batchSeq    uint64
	obsMu       sync.Mutex
	applyMu     sync.RWMutex
}

var (
	_ tools.SwarmExecutor        = (*Manager)(nil)
	_ tools.SwarmRequestExecutor = (*Manager)(nil)
)

// NewManager creates a swarm Manager with safe defaults.
func NewManager(cfg Config) *Manager {
	if cfg.Scheduler == nil {
		cfg.Scheduler = DefaultEndpointScheduler()
	}
	if cfg.MaxConcurrent < 1 {
		cfg.MaxConcurrent = defaultMaxConcurrent
	}
	if strings.TrimSpace(cfg.Main.Label) == "" {
		cfg.Main.Label = "main"
	}
	if strings.TrimSpace(cfg.Speed.Label) == "" {
		cfg.Speed.Label = "speed"
	}
	return &Manager{cfg: cfg}
}

// Rewire updates the live main and speed model endpoints (e.g. after /provider
// or /setmodel changes) and invalidates cached probe entries for the old targets.
func (m *Manager) Rewire(main, speed ModelEndpoint) {
	if m == nil {
		return
	}
	if strings.TrimSpace(main.Label) == "" {
		main.Label = "main"
	}
	if strings.TrimSpace(speed.Label) == "" {
		speed.Label = "speed"
	}
	m.mu.Lock()
	oldMain := m.cfg.Main
	oldSpeed := m.cfg.Speed
	prober := m.cfg.Prober
	m.cfg.Main = main
	m.cfg.Speed = speed
	m.mu.Unlock()

	if prober != nil {
		if strings.TrimSpace(oldMain.Model) != "" {
			prober.Invalidate(CanonicalHostKey(oldMain.EndpointKey), oldMain.Model)
		}
		if strings.TrimSpace(oldSpeed.Model) != "" {
			prober.Invalidate(CanonicalHostKey(oldSpeed.EndpointKey), oldSpeed.Model)
		}
	}
}

// SetObserver registers the overview UI callback.
func (m *Manager) SetObserver(obs Observer) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.cfg.Observer = obs
	m.mu.Unlock()
}

// LastSnapshot returns a deep copy of the most recent (or active) snapshot.
func (m *Manager) LastSnapshot() Snapshot {
	if m == nil {
		return Snapshot{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneSnapshot(m.last)
}

// Inspect returns the status and captured output of workerID from the latest swarm.
func (m *Manager) Inspect(workerID string) (WorkerStatus, bool) {
	if m == nil {
		return WorkerStatus{}, false
	}
	want := strings.ToLower(strings.TrimSpace(workerID))
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, w := range m.last.Workers {
		if strings.ToLower(w.ID) == want {
			return cloneWorkerStatus(w), true
		}
	}
	return WorkerStatus{}, false
}

// RunBatchSummary implements tools.SwarmExecutor.
func (m *Manager) RunBatchSummary(ctx context.Context, goal string, specs []tools.SwarmTaskSpec) (string, error) {
	return m.RunBatchRequest(ctx, tools.SwarmRequest{Goal: goal, Tasks: specs})
}

// RunBatchRequest implements tools.SwarmRequestExecutor, forwarding the
// parent agent's per-call tool authorization callback into each worker.
func (m *Manager) RunBatchRequest(ctx context.Context, req tools.SwarmRequest) (string, error) {
	converted := make([]TaskSpec, 0, len(req.Tasks))
	for _, s := range req.Tasks {
		role, ok := ParseRole(s.Role)
		if !ok {
			return "", fmt.Errorf("invalid worker role %q (expected reader|author|verifier)", s.Role)
		}
		tier, ok := ParseModelTier(s.Tier)
		if !ok {
			return "", fmt.Errorf("invalid model tier %q (expected auto|speed|main)", s.Tier)
		}
		converted = append(converted, TaskSpec{
			ID:       s.ID,
			Role:     role,
			Title:    s.Title,
			Prompt:   s.Prompt,
			Tier:     tier,
			MaxTurns: s.MaxTurns,
		})
	}
	snap, err := m.runBatch(ctx, req.Goal, converted, req.ToolExec)
	return FormatSummary(snap), err
}

// RunBatch runs 1..6 workers under goal, updating the Observer on state transitions.
func (m *Manager) RunBatch(ctx context.Context, goal string, rawSpecs []TaskSpec) (Snapshot, error) {
	return m.runBatch(ctx, goal, rawSpecs, nil)
}

func (m *Manager) runBatch(
	ctx context.Context,
	goal string,
	rawSpecs []TaskSpec,
	toolExec func(ctx context.Context, name string, params map[string]any) (string, error),
) (Snapshot, error) {
	if m == nil {
		return Snapshot{}, fmt.Errorf("swarm manager is nil")
	}
	if len(rawSpecs) == 0 || len(rawSpecs) > maxBatchTasks {
		return Snapshot{}, fmt.Errorf("swarm requires 1 to %d tasks, got %d", maxBatchTasks, len(rawSpecs))
	}

	specs := normalizeSpecs(rawSpecs)

	m.mu.RLock()
	cfg := m.cfg.AppCfg
	mainEP := m.cfg.Main
	speedEP := m.cfg.Speed
	prober := m.cfg.Prober
	sched := m.cfg.Scheduler
	maxConc := m.cfg.MaxConcurrent
	m.mu.RUnlock()

	if maxConc < 1 {
		maxConc = defaultMaxConcurrent
	}
	if strings.TrimSpace(mainEP.Label) == "" {
		mainEP.Label = "main"
	}
	if strings.TrimSpace(speedEP.Label) == "" {
		speedEP.Label = "speed"
	}

	m.mu.Lock()
	m.batchSeq++
	batchID := m.batchSeq
	m.mu.Unlock()

	workspace := ""
	if cfg != nil {
		workspace = strings.TrimSpace(cfg.Cwd)
	}

	// Short-circuit immediately when already cancelled before probing or creating worktrees.
	if ctx.Err() != nil {
		now := time.Now()
		cancelled := Snapshot{
			Goal:        strings.TrimSpace(goal),
			Active:      false,
			StartedAt:   now,
			FinishedAt:  now,
			Workers:     make([]WorkerStatus, len(specs)),
			TotalCount:  len(specs),
			FailedCount: len(specs),
		}
		for i, spec := range specs {
			cancelled.Workers[i] = WorkerStatus{
				ID:         spec.ID,
				Role:       spec.Role,
				Title:      spec.Title,
				Tier:       spec.Tier,
				ModelName:  mainEP.Label,
				State:      StateCancelled,
				Activity:   "cancelled",
				FinishedAt: now,
				Err:        ctx.Err().Error(),
			}
		}
		m.publishSnapshot(batchID, 1, cancelled)
		return m.LastSnapshot(), ctx.Err()
	}

	gitOK := workspace != "" && IsGitRepo(ctx, workspace)

	// Run optional pre-flight probes once and freeze the plan for the whole batch.
	var probes map[string]ModelProbe
	if prober != nil {
		toProbe := make([]ModelEndpoint, 0, 2)
		if mainEP.Client != nil && strings.TrimSpace(mainEP.Model) != "" {
			toProbe = append(toProbe, mainEP)
		}
		if speedEP.Client != nil && strings.TrimSpace(speedEP.Model) != "" {
			toProbe = append(toProbe, speedEP)
		}
		if len(toProbe) > 0 {
			probes = prober.ProbeBatch(ctx, toProbe)
		}
	}

	envParallel := defaultEndpointParallel
	if sched != nil && sched.defaultLimit > 0 {
		envParallel = sched.defaultLimit
	}
	plan := BuildPlan(specs, mainEP, speedEP, probes, PlanConfig{
		EnvEndpointParallel: envParallel,
		MaxBatchWorkers:     maxConc,
		DefaultMaxTurns:     defaultWorkerTurns,
	})
	for i := range specs {
		if t, ok := plan.MaxTurns[i]; ok && t > 0 {
			specs[i].MaxTurns = t
		}
	}

	phaseOfIdx := make([]int, len(specs))
	for _, p := range plan.Phases {
		for _, idx := range p.Indices {
			phaseOfIdx[idx] = p.Index
		}
	}

	snap := Snapshot{
		Goal:        strings.TrimSpace(goal),
		Active:      true,
		Profile:     string(plan.Profile),
		PlanNote:    plan.PlanNote,
		Phase:       0,
		TotalPhases: len(plan.Phases),
		StartedAt:   time.Now(),
		Workers:     make([]WorkerStatus, len(specs)),
		TotalCount:  len(specs),
	}
	for i, spec := range specs {
		ep := plan.Routed[i]
		act := "queued"
		if len(plan.Phases) > 1 && phaseOfIdx[i] > 0 {
			act = fmt.Sprintf("phase %d/%d", phaseOfIdx[i], len(plan.Phases))
		}
		snap.Workers[i] = WorkerStatus{
			ID:        spec.ID,
			Role:      spec.Role,
			Title:     spec.Title,
			Tier:      spec.Tier,
			OrigTier:  plan.OrigTiers[i],
			ModelName: ep.Label,
			State:     StateQueued,
			Activity:  act,
			Isolated:  spec.Role == RoleAuthor && gitOK,
		}
	}

	var snapMu sync.Mutex
	var seq uint64
	publish := func() {
		snapMu.Lock()
		done, failed := 0, 0
		for _, w := range snap.Workers {
			switch w.State {
			case StateDone:
				done++
			case StateFailed, StateCancelled:
				failed++
			}
		}
		snap.DoneCount = done
		snap.FailedCount = failed
		seq++
		curSeq := seq
		copied := cloneSnapshot(snap)
		snapMu.Unlock()

		m.publishSnapshot(batchID, curSeq, copied)
	}
	updateWorker := func(idx int, fn func(w *WorkerStatus)) {
		snapMu.Lock()
		fn(&snap.Workers[idx])
		snapMu.Unlock()
		publish()
	}
	sweepQueuedCancelled := func(reason, errText string) {
		now := time.Now()
		snapMu.Lock()
		for i := range snap.Workers {
			if snap.Workers[i].State == StateQueued {
				snap.Workers[i].State = StateCancelled
				snap.Workers[i].FinishedAt = now
				snap.Workers[i].Activity = reason
				snap.Workers[i].Err = errText
			}
		}
		snapMu.Unlock()
		publish()
	}

	publish()

	sawAuthor := false
	anyAuthorSucceeded := false
	for _, phase := range plan.Phases {
		if ctx.Err() != nil {
			sweepQueuedCancelled("cancelled", ctx.Err().Error())
			break
		}

		snapMu.Lock()
		snap.Phase = phase.Index
		snapMu.Unlock()
		publish()

		activeIndices := make([]int, 0, len(phase.Indices))
		for _, idx := range phase.Indices {
			if specs[idx].Role == RoleVerifier && sawAuthor && !anyAuthorSucceeded {
				now := time.Now()
				updateWorker(idx, func(w *WorkerStatus) {
					w.State = StateCancelled
					w.FinishedAt = now
					w.Activity = "skipped (author failed)"
					w.Err = "skipped because all preceding author tasks failed"
				})
				continue
			}
			activeIndices = append(activeIndices, idx)
		}
		if len(activeIndices) == 0 {
			continue
		}

		phaseLimit := plan.MaxWorkers
		if phaseLimit < 1 {
			phaseLimit = 1
		}
		if phaseLimit > len(activeIndices) {
			phaseLimit = len(activeIndices)
		}

		var eg errgroup.Group
		eg.SetLimit(phaseLimit)
		for _, idx := range activeIndices {
			i := idx
			spec := specs[i]
			ep := plan.Routed[i]
			hostKey := CanonicalHostKey(ep.EndpointKey)
			hostLimit := plan.HostParallel[hostKey]
			probe, hasProbe := lookupProbe(probes, hostKey, ep.Model)
			eg.Go(func() error {
				if ctx.Err() != nil {
					updateWorker(i, func(w *WorkerStatus) {
						w.State = StateCancelled
						w.FinishedAt = time.Now()
						w.Activity = "cancelled"
						w.Err = ctx.Err().Error()
					})
					return nil
				}

				updateWorker(i, func(w *WorkerStatus) {
					w.State = StateRunning
					w.StartedAt = time.Now()
					w.Activity = "starting"
				})

				workDir := workspace
				var wt *Worktree
				wtHandled := false
				defer func() {
					if wt != nil && !wtHandled {
						_, _ = SaveWorktreePatch(context.Background(), workspace, wt)
						RemoveWorktreeKeepBranch(context.Background(), workspace, wt)
					}
				}()

				if spec.Role == RoleAuthor {
					if gitOK {
						created, err := CreateWorktree(ctx, workspace, spec.ID)
						if err != nil {
							updateWorker(i, func(w *WorkerStatus) {
								w.State = StateFailed
								w.FinishedAt = time.Now()
								w.Activity = "worktree failed"
								w.Err = err.Error()
							})
							return nil
						}
						wt = created
						workDir = wt.EffectiveWorkDir()
						updateWorker(i, func(w *WorkerStatus) {
							w.Isolated = true
							w.Worktree = wt.Path
						})
					} else {
						m.applyMu.Lock()
						defer m.applyMu.Unlock()
					}
				}

				opts := workerRunOptions{
					HostKey:   hostKey,
					HostLimit: hostLimit,
					Probe:     probe,
					HasProbe:  hasProbe,
					Prober:    prober,
					ToolExec:  toolExec,
					RootLock:  &m.applyMu,
				}
				out, runErr := m.runWorker(ctx, spec, ep, workDir, opts, func(activity string, turns int) {
					updateWorker(i, func(w *WorkerStatus) {
						w.Activity = activity
						w.Turns = turns
					})
				})

				if runErr != nil {
					state := StateFailed
					if errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
						state = StateCancelled
					}
					errMsg := runErr.Error()
					if wt != nil {
						patchPath, _ := SaveWorktreePatch(context.Background(), workspace, wt)
						RemoveWorktreeKeepBranch(context.Background(), workspace, wt)
						wtHandled = true
						errMsg = appendRecoveryHint(errMsg, wt.Branch, patchPath)
					}
					updateWorker(i, func(w *WorkerStatus) {
						w.State = state
						w.FinishedAt = time.Now()
						w.Output = out
						w.Err = errMsg
						w.Activity = string(state)
					})
					return nil
				}

				var changed []string
				if wt != nil {
					m.applyMu.Lock()
					applied, applyErr := ApplyWorktree(ctx, workspace, wt)
					m.applyMu.Unlock()
					if applyErr != nil {
						patchPath, _ := SaveWorktreePatch(context.Background(), workspace, wt)
						RemoveWorktreeKeepBranch(context.Background(), workspace, wt)
						wtHandled = true
						errMsg := appendRecoveryHint(applyErr.Error(), wt.Branch, patchPath)
						updateWorker(i, func(w *WorkerStatus) {
							w.State = StateFailed
							w.FinishedAt = time.Now()
							w.Output = out
							w.Err = errMsg
							w.Activity = "apply conflict"
						})
						return nil
					}
					RemoveWorktree(context.Background(), workspace, wt)
					wtHandled = true
					changed = applied
				}

				updateWorker(i, func(w *WorkerStatus) {
					w.State = StateDone
					w.FinishedAt = time.Now()
					w.Output = out
					w.ChangedFiles = changed
					w.Activity = "done"
					if len(changed) > 0 {
						w.Activity = fmt.Sprintf("done (%d files)", len(changed))
					}
				})
				return nil
			})
		}
		_ = eg.Wait()

		snapMu.Lock()
		for _, idx := range phase.Indices {
			if specs[idx].Role == RoleAuthor {
				sawAuthor = true
				if snap.Workers[idx].State == StateDone {
					anyAuthorSucceeded = true
				}
			}
		}
		snapMu.Unlock()
	}

	snapMu.Lock()
	snap.Active = false
	snap.FinishedAt = time.Now()
	snapMu.Unlock()
	publish()

	final := m.LastSnapshot()
	if ctx.Err() != nil {
		return final, ctx.Err()
	}
	return final, nil
}

func (m *Manager) publishSnapshot(batchID, seq uint64, copied Snapshot) {
	m.obsMu.Lock()
	defer m.obsMu.Unlock()

	m.mu.Lock()
	isNewer := batchID > m.lastBatchID || (batchID == m.lastBatchID && seq > m.lastSeq)
	if isNewer {
		m.lastBatchID = batchID
		m.lastSeq = seq
		m.last = cloneSnapshot(copied)
	}
	obs := m.cfg.Observer
	m.mu.Unlock()

	if isNewer && obs != nil {
		obs(copied)
	}
}

func appendRecoveryHint(errMsg, branch, patchPath string) string {
	var parts []string
	if strings.TrimSpace(branch) != "" {
		parts = append(parts, "branch: "+branch)
	}
	if strings.TrimSpace(patchPath) != "" {
		parts = append(parts, "patch: "+patchPath)
	}
	if len(parts) == 0 {
		return errMsg
	}
	return fmt.Sprintf("%s (saved %s)", errMsg, strings.Join(parts, ", "))
}

func (m *Manager) resolveEndpoint(role Role, tier ModelTier) ModelEndpoint {
	m.mu.RLock()
	mainEP := m.cfg.Main
	speedEP := m.cfg.Speed
	m.mu.RUnlock()

	speedUsable := speedEP.Client != nil && strings.TrimSpace(speedEP.Model) != ""
	switch tier {
	case TierMain:
		return mainEP
	case TierSpeed:
		if speedUsable {
			return speedEP
		}
		return mainEP
	default: // TierAuto
		if (role == RoleReader || role == RoleVerifier) && speedUsable {
			return speedEP
		}
		return mainEP
	}
}

func (m *Manager) appCfg() *config.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.AppCfg
}

func (m *Manager) scheduler() *EndpointScheduler {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.Scheduler
}

func (m *Manager) maxConcurrent() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.cfg.MaxConcurrent < 1 {
		return defaultMaxConcurrent
	}
	return m.cfg.MaxConcurrent
}

func normalizeSpecs(raw []TaskSpec) []TaskSpec {
	out := make([]TaskSpec, 0, len(raw))
	usedIDs := map[string]int{}
	for _, s := range raw {
		role := s.Role
		if role == "" {
			role = RoleReader
		}
		tier := s.Tier
		if tier == "" {
			tier = TierAuto
		}
		turns := s.MaxTurns
		if turns <= 0 {
			turns = defaultWorkerTurns
		}
		if turns > maxWorkerTurns {
			turns = maxWorkerTurns
		}
		baseID := sanitizeWorkerID(s.ID)
		if baseID == "" {
			baseID = string(role)
		}
		usedIDs[baseID]++
		id := baseID
		if usedIDs[baseID] > 1 || s.ID == "" {
			id = fmt.Sprintf("%s-%d", baseID, usedIDs[baseID])
		}
		title := strings.TrimSpace(s.Title)
		if title == "" {
			title = truncateRunes(strings.Join(strings.Fields(s.Prompt), " "), 48)
		}
		out = append(out, TaskSpec{
			ID:       id,
			Role:     role,
			Title:    title,
			Prompt:   strings.TrimSpace(s.Prompt),
			Tier:     tier,
			MaxTurns: turns,
		})
	}
	return out
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	return string(r[:max-1]) + "…"
}

func sanitizeWorkerID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = safeIDRe.ReplaceAllString(s, "-")
	return strings.Trim(s, "-_")
}

func cloneWorkerStatus(w WorkerStatus) WorkerStatus {
	w.ChangedFiles = append([]string(nil), w.ChangedFiles...)
	return w
}

func cloneSnapshot(s Snapshot) Snapshot {
	if len(s.Workers) > 0 {
		ws := make([]WorkerStatus, len(s.Workers))
		for i, w := range s.Workers {
			ws[i] = cloneWorkerStatus(w)
		}
		s.Workers = ws
	}
	return s
}

// FormatSummary renders a concise Markdown summary suitable for the
// coordinator model to synthesize the final answer.
func FormatSummary(snap Snapshot) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Swarm summary: %d/%d done", snap.DoneCount, snap.TotalCount)
	if snap.FailedCount > 0 {
		fmt.Fprintf(&b, ", %d failed/cancelled", snap.FailedCount)
	}
	if d := snap.Elapsed(time.Now()); d > 0 {
		fmt.Fprintf(&b, " (%s)", d.Round(100*time.Millisecond))
	}
	b.WriteByte('\n')
	if snap.Goal != "" {
		fmt.Fprintf(&b, "Goal: %s\n", snap.Goal)
	}
	if p := strings.TrimSpace(snap.Profile); p != "" {
		fmt.Fprintf(&b, "Plan: %s", p)
		if note := strings.TrimSpace(snap.PlanNote); note != "" {
			fmt.Fprintf(&b, " (%s)", note)
		}
		b.WriteByte('\n')
	}
	for _, w := range snap.Workers {
		fmt.Fprintf(&b, "\n### %s [%s/%s] — %s\n", w.ID, w.Role, w.ModelName, w.State)
		if w.Title != "" {
			fmt.Fprintf(&b, "Task: %s\n", w.Title)
		}
		if len(w.ChangedFiles) > 0 {
			fmt.Fprintf(&b, "Changed files: %s\n", strings.Join(w.ChangedFiles, ", "))
		}
		if w.Err != "" {
			fmt.Fprintf(&b, "Error: %s\n", w.Err)
		}
		if out := strings.TrimSpace(w.Output); out != "" {
			b.WriteString(out)
			b.WriteByte('\n')
		}
	}
	return strings.TrimSpace(b.String())
}
