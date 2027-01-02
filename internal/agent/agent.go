package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/contextfiles"
	"github.com/jonathanhecl/vibe-coder/internal/decision"
	gitx "github.com/jonathanhecl/vibe-coder/internal/git"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/metrics"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/sandbox"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/sidecar"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
	"github.com/jonathanhecl/vibe-coder/internal/vision"
	"github.com/jonathanhecl/vibe-coder/internal/visionrole"
	"github.com/jonathanhecl/vibe-coder/internal/watcher"
)

const (
	MaxIterations    = 50
	MaxRetries       = 2
	MaxToolsPerReply = 5
)

// Default waits before retrying a model that reports it is busy. The first
// retry comes after 30 seconds; later retries repeat every minute until the
// model answers or the user cancels the turn.
const (
	defaultBusyRetryFirstDelay = 30 * time.Second
	defaultBusyRetryNextDelay  = 60 * time.Second
)

// turnStop is how the provider ended one streamed reply: its stop reason and
// whether the stream was cut before the provider finished. It distinguishes a
// tool call truncated mid-JSON from one the model genuinely malformed.
type turnStop struct {
	Reason      string
	Interrupted bool
}

// truncated reports a reply the provider cut at its output limit.
func (t turnStop) truncated() bool {
	return strings.EqualFold(strings.TrimSpace(t.Reason), llm.StopReasonLength)
}

// LastStopReason reports how the provider ended the last streamed reply ("" when
// it never said). The REPL logs it when /autocontinue decides not to continue.
func (a *Agent) LastStopReason() string {
	if a == nil {
		return ""
	}
	return a.wire.lastStop.Reason
}

type Agent struct {
	cfg    *config.Config
	client llm.Client
	reg    *tools.Registry
	perm   *permissions.Manager
	sess   *session.Session
	ui     tui.UI
	// commandRunner executes slash commands typed while a turn is running.
	// Nil when the runtime has no command surface (tests, one-shot runs).
	commandRunner func(string) error

	mu          sync.RWMutex
	delegatedMu sync.Mutex
	planMode    bool
	reviewMode  bool
	watcher     *watcher.Watcher
	cp          *gitx.Checkpoint
	autoTest    *gitx.AutoTest
	// diagnostics is the language server consulted after every successful edit.
	// Nil (the default) disables the automatic diagnostics path.
	diagnostics        diagnosticsSource
	rag                ragProvider
	paths              *pathMemory
	side               *sidecar.Pool
	visionRole         *visionrole.Describer
	rabbitVisionClient llm.Client
	rabbitVisionModel  string
	decider            decision.Decider
	ctxStore           *contextfiles.Store
	imgCache           *vision.Cache
	lastImage          string // newest user-attached image path; guarded by mu
	descCacheStore     *vision.Cache
	metrics            *metrics.Recorder
	metricsSeq         int
	// busyRetryFirst/busyRetryNext override how long chatOnce waits before
	// retrying a model that reports it is busy (zero uses the defaults: 30s
	// then 60s). Tests shorten them so the retry path runs without real sleeps.
	busyRetryFirst time.Duration
	busyRetryNext  time.Duration

	// work holds durable and per-run task state (goal, mission, notes, resume
	// checkpoint, checklist pause flag, and ephemeral run context blocks).
	work workState
	// guards holds per-turn anti-loop guards and inspection accounting state.
	guards turnGuards
	// wire holds send-time transcript windowing, read/prompt caches, compaction
	// diagnostics, and last-reply provider metadata.
	wire wirePipeline
	// vmem holds the optional per-session experimental paged context graph.
	vmem vmemRuntime
	// failureDiag caches recent tool failure classifications to avoid
	// repeated decision-model round trips on identical errors.
	failureDiag failureDiagCache
}

// promptCache holds memoized system prompt fragments between turns.
type promptCache struct {
	mu           sync.Mutex
	stableKey    string
	stableBody   string
	cachePlan    bool
	cacheReview  bool
	cacheMission string
	cacheOffline bool
	full         string
	// schemaKey/schemaTokens memoize the native tool schema token estimate
	// per registered tool-name list (schema rarely changes between turns).
	schemaKey    string
	schemaTokens int
}

func IsEmptyAssistantResponseErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "empty assistant response")
}

// emptyAssistantResponseErr builds the give-up error for a model that answered
// with nothing. Every path that ends a run for this reason must use this
// wording: the caller detects it with IsEmptyAssistantResponseErr to offer a
// retry, and ending with a nil error instead is what made a dead turn look
// like a crash with no message.
func emptyAssistantResponseErr() error {
	return errors.New("empty assistant response: the model returned no visible text and no tool call (it may have spent its output budget on reasoning)")
}

type ragProvider interface {
	QueryText(ctx context.Context, query string, k int) (string, error)
}

func New(
	cfg *config.Config,
	client llm.Client,
	reg *tools.Registry,
	perm *permissions.Manager,
	sess *session.Session,
	ui tui.UI,
) *Agent {
	sessID := ""
	if sess != nil {
		sessID = sess.ID()
	}
	a := &Agent{
		cfg:      cfg,
		client:   client,
		reg:      reg,
		perm:     perm,
		sess:     sess,
		ui:       ui,
		cp:       gitx.NewCheckpoint(cfg.Cwd),
		autoTest: gitx.NewAutoTest(cfg.Cwd),
		paths:    newPathMemory(cfg.Cwd),
		side:     sidecar.New(cfg, client),
		work:     newWorkState(sessID),
	}
	a.configureAutoTest()
	// Lazily resolved on each record: the session id can change (resume,
	// /new) and temporal/isolated state lives on cfg.
	a.metrics = metrics.NewRecorder(func() string { return a.MetricsPath() })
	a.decider = decision.FromConfig(cfg)
	// Mission tools were retired in favor of TodoWrite + /goal autonomous mode.
	if reg != nil {
		reg.Register(tools.NewSessionNotesTool(a.work.notes))
		// One shared output cap for every tool that honors it, derived from
		// the harness tuning knob (or 15% of the context window on auto).
		reg.SetOutputLimit(tools.OutputLimitBytes(cfg))
	}
	return a
}

func (a *Agent) configureAutoTest() {
	if a == nil || a.autoTest == nil || a.cfg == nil {
		return
	}
	cfg := a.cfg
	a.autoTest.SetSandboxPolicy(func() sandbox.Policy {
		return sandbox.Policy{
			Mode:            sandbox.Mode(cfg.Sandbox.EffectiveMode()),
			Virtual:         cfg.VirtualSandbox,
			Workspace:       cfg.Cwd,
			TempDir:         cfg.LocalTempDir(),
			ExtraWritePaths: append([]string(nil), cfg.Sandbox.WritePaths...),
			ConfigDir:       cfg.ConfigDir,
			DenyNetwork:     cfg.Offline,
		}
	})
}

// EnterVirtualSandbox re-points every workspace-bound component of the agent
// at the ephemeral /sandbox root and clears previous work state. Diagnostics
// and RAG are disabled so nothing keeps referring to the host project.
func (a *Agent) EnterVirtualSandbox(root string) {
	if a == nil {
		return
	}
	root = strings.TrimSpace(root)
	if root == "" {
		return
	}
	a.mu.Lock()
	a.paths = newPathMemory(root)
	a.cp = gitx.NewCheckpoint(root)
	oldWatcher := a.watcher
	if oldWatcher != nil {
		a.watcher = watcher.New(root)
	}
	a.diagnostics = nil
	a.rag = nil
	if a.autoTest != nil {
		a.autoTest = gitx.NewAutoTest(root)
	}
	a.mu.Unlock()
	if oldWatcher != nil {
		oldWatcher.Close()
	}
	a.configureAutoTest()
	a.ResetWorkState()
}

// SetClient replaces the active main LLM client in-place (used when providers
// or the main role change during a session).
func (a *Agent) SetClient(client llm.Client) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.client = client
	a.mu.Unlock()
}

func (a *Agent) getClient() llm.Client {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	cli := a.client
	a.mu.RUnlock()
	return cli
}

// SetDecider overrides the decision model decider.
func (a *Agent) SetDecider(d decision.Decider) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.decider = d
}

// Decider returns the current decision model decider.
func (a *Agent) Decider() decision.Decider {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.decider
}

// SetSidecar overrides the default sidecar pool. Tests use this to inject
// a fake; production code should leave the default in place.
func (a *Agent) SetSidecar(p *sidecar.Pool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.side = p
	if a.sess != nil {
		if p != nil {
			a.sess.SetSidecarClient(p.ChatClient())
		} else {
			a.sess.SetSidecarClient(nil)
		}
	}
}

// SetVisionRole installs the optional vision-role describer. A nil describer
// (the default) means no vision role is bound and image routing falls back to
// the main model and then the sidecar.
func (a *Agent) SetVisionRole(d *visionrole.Describer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.visionRole = d
}

// SetRabbitVision wires a vision-capable Rabbit/Fast model as a fallback eye
// when the vision role, main model, and sidecar cannot describe an image.
func (a *Agent) SetRabbitVision(c llm.Client, model string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rabbitVisionClient = c
	a.rabbitVisionModel = strings.TrimSpace(model)
}

func (a *Agent) rabbitVisionSnapshot() (llm.Client, string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.rabbitVisionClient, a.rabbitVisionModel
}

func (a *Agent) rabbitVisionMaySee() bool {
	if a.cfg == nil {
		return false
	}
	c, model := a.rabbitVisionSnapshot()
	return c != nil && model != "" && a.cfg.ModelHasVisionForRole(config.RoleRabbit, model)
}

func (a *Agent) SetRAG(r ragProvider) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rag = r
}

func (a *Agent) SetWatcher(w *watcher.Watcher) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.watcher = w
}

// SetContextStore pins a context-file store whose contents are injected
// into the system prompt on every turn. The same store instance should be
// shared with the slash dispatcher so /context updates take effect
// immediately. A nil store disables pinned context.
func (a *Agent) SetContextStore(s *contextfiles.Store) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ctxStore = s
}

func (a *Agent) getContextStore() *contextfiles.Store {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.ctxStore
}

func (a *Agent) getContextBlock() string {
	store := a.getContextStore()
	if store == nil {
		return ""
	}
	return store.RenderBlock()
}

func (a *Agent) contextFingerprint() string {
	store := a.getContextStore()
	if store == nil {
		return ""
	}
	return store.Fingerprint()
}

func (a *Agent) EnterPlanMode() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.planMode = true
}

func (a *Agent) ExitPlanMode() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.planMode = false
}

func (a *Agent) InPlanMode() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.planMode
}

// SetUI replaces the active terminal UI in-place (used by /ui hot-swap).
func (a *Agent) SetUI(ui tui.UI) {
	if a == nil || ui == nil {
		return
	}
	a.mu.Lock()
	a.ui = ui
	a.mu.Unlock()
}

// TodoCounts returns the number of completed and total meaningful TODO items.
func (a *Agent) TodoCounts() (done, total int) {
	if a == nil {
		return 0, 0
	}
	tw := a.todoWriteTool()
	if tw == nil {
		return 0, 0
	}
	for _, it := range tw.Store().Snapshot() {
		if !isMeaningfulTodoContent(it.Content) {
			continue
		}
		total++
		if it.Status == tools.TodoStatusCompleted {
			done++
		}
	}
	return done, total
}

func (a *Agent) EnterReviewMode() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reviewMode = true
}

func (a *Agent) ExitReviewMode() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reviewMode = false
}

func (a *Agent) InReviewMode() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.reviewMode
}

func (a *Agent) getWatcher() *watcher.Watcher {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.watcher
}

func (a *Agent) getRAG() ragProvider {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.rag
}

func (a *Agent) isOffline() bool {
	if a.perm != nil {
		return a.perm.OfflineMode()
	}
	return a.cfg != nil && a.cfg.Offline
}
