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
	Observer      Observer
	MaxConcurrent int
}

// Manager coordinates bounded, local-first swarms of typed workers.
type Manager struct {
	mu      sync.RWMutex
	cfg     Config
	last    Snapshot
	applyMu sync.Mutex
}

var _ tools.SwarmExecutor = (*Manager)(nil)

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
// or /setmodel changes).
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
	m.cfg.Main = main
	m.cfg.Speed = speed
	m.mu.Unlock()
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
	converted := make([]TaskSpec, 0, len(specs))
	for _, s := range specs {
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
	snap, err := m.RunBatch(ctx, goal, converted)
	return FormatSummary(snap), err
}

// RunBatch runs 1..6 workers under goal, updating the Observer on state transitions.
func (m *Manager) RunBatch(ctx context.Context, goal string, rawSpecs []TaskSpec) (Snapshot, error) {
	if m == nil {
		return Snapshot{}, fmt.Errorf("swarm manager is nil")
	}
	if len(rawSpecs) == 0 || len(rawSpecs) > maxBatchTasks {
		return Snapshot{}, fmt.Errorf("swarm requires 1 to %d tasks, got %d", maxBatchTasks, len(rawSpecs))
	}

	specs := normalizeSpecs(rawSpecs)
	workspace := ""
	if cfg := m.appCfg(); cfg != nil {
		workspace = strings.TrimSpace(cfg.Cwd)
	}
	gitOK := workspace != "" && IsGitRepo(ctx, workspace)

	snap := Snapshot{
		Goal:       strings.TrimSpace(goal),
		Active:     true,
		StartedAt:  time.Now(),
		Workers:    make([]WorkerStatus, len(specs)),
		TotalCount: len(specs),
	}
	endpoints := make([]ModelEndpoint, len(specs))
	for i, spec := range specs {
		ep := m.resolveEndpoint(spec.Role, spec.Tier)
		endpoints[i] = ep
		snap.Workers[i] = WorkerStatus{
			ID:        spec.ID,
			Role:      spec.Role,
			Title:     spec.Title,
			Tier:      spec.Tier,
			ModelName: ep.Label,
			State:     StateQueued,
			Activity:  "queued",
			Isolated:  spec.Role == RoleAuthor && gitOK,
		}
	}

	var snapMu sync.Mutex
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
		copied := cloneSnapshot(snap)
		snapMu.Unlock()

		m.mu.Lock()
		m.last = cloneSnapshot(copied)
		obs := m.cfg.Observer
		m.mu.Unlock()
		if obs != nil {
			obs(copied)
		}
	}
	updateWorker := func(idx int, fn func(w *WorkerStatus)) {
		snapMu.Lock()
		fn(&snap.Workers[idx])
		snapMu.Unlock()
		publish()
	}

	publish()

	maxConc := m.maxConcurrent()
	var eg errgroup.Group
	eg.SetLimit(maxConc)
	for i := range specs {
		i := i
		spec := specs[i]
		ep := endpoints[i]
		eg.Go(func() error {
			updateWorker(i, func(w *WorkerStatus) {
				w.State = StateRunning
				w.StartedAt = time.Now()
				w.Activity = "starting"
			})

			workDir := workspace
			var wt *Worktree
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
					workDir = wt.Path
					defer RemoveWorktree(context.Background(), workspace, wt)
					updateWorker(i, func(w *WorkerStatus) {
						w.Isolated = true
						w.Worktree = wt.Path
					})
				} else {
					m.applyMu.Lock()
					defer m.applyMu.Unlock()
				}
			}

			out, runErr := m.runWorker(ctx, spec, ep, workDir, func(activity string, turns int) {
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
				updateWorker(i, func(w *WorkerStatus) {
					w.State = state
					w.FinishedAt = time.Now()
					w.Output = out
					w.Err = runErr.Error()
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
					updateWorker(i, func(w *WorkerStatus) {
						w.State = StateFailed
						w.FinishedAt = time.Now()
						w.Output = out
						w.Err = applyErr.Error()
						w.Activity = "apply conflict"
					})
					return nil
				}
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
			title = strings.Join(strings.Fields(s.Prompt), " ")
			if len(title) > 48 {
				title = title[:47] + "…"
			}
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
