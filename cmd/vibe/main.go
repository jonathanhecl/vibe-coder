package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/agent"
	"github.com/jonathanhecl/vibe-coder/internal/background"
	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/contextfiles"
	"github.com/jonathanhecl/vibe-coder/internal/decision"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/logger"
	"github.com/jonathanhecl/vibe-coder/internal/lsp"
	"github.com/jonathanhecl/vibe-coder/internal/mcp"
	"github.com/jonathanhecl/vibe-coder/internal/ollama"
	"github.com/jonathanhecl/vibe-coder/internal/onboarding"
	"github.com/jonathanhecl/vibe-coder/internal/openai"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/sidecar"
	"github.com/jonathanhecl/vibe-coder/internal/skills"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
	"github.com/jonathanhecl/vibe-coder/internal/version"
	"github.com/jonathanhecl/vibe-coder/internal/visionrole"
	"github.com/jonathanhecl/vibe-coder/internal/watcher"
)

const maxExternalEmptyRetries = 2

type exitCodeError struct {
	code int
	err  error
}

func (e exitCodeError) Error() string {
	if e.err == nil {
		return ""
	}
	return e.err.Error()
}

func main() {
	if err := runMain(); err != nil {
		var coded exitCodeError
		if errors.As(err, &coded) {
			if coded.err != nil {
				logger.Errorf("Fatal error: %v", coded.err)
				fmt.Fprintf(os.Stderr, "error: %v\n", coded.err)
			}
			os.Exit(coded.code)
		}
		exitWithError(err)
	}
}

func runMain() error {
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		cfg, err := config.Load(nil)
		if err != nil {
			return err
		}
		return mcp.RunCLI(cfg.ConfigDir, cfg.Cwd, os.Args[2:])
	}
	if len(os.Args) > 1 && (os.Args[1] == "skill" || os.Args[1] == "skills") {
		cfg, err := config.Load(nil)
		if err != nil {
			return err
		}
		return skills.RunCLI(cfg, os.Args[2:])
	}

	args, persistModelSettings := extractPersistDirective(os.Args[1:])
	cfg, err := config.Load(args)
	if err != nil {
		return err
	}

	closer, logErr := logger.Init(cfg.LogPath())
	if logErr != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to initialize log file: %v\n", logErr)
	} else if closer != nil {
		defer closer.Close()
	}
	// A /sandbox virtual session is created mid-run; its ephemeral root is
	// removed on every normal exit path (signals call this too).
	defer func() {
		if err := cfg.CleanupVirtualSandbox(); err != nil {
			logger.Infof("virtual sandbox cleanup: %v", err)
		}
	}()
	// A sandboxed run keeps every temporary file inside its working directory:
	// the folder-local scratch dir becomes TMPDIR for this process and for every
	// command it spawns, so no global temp root (/tmp, /var/tmp) is written by
	// accident. It is removed again when the run ends.
	if localTemp, err := cfg.EnterLocalTemp(); err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
		logger.Infof("local temp dir unavailable: %v", err)
	} else if localTemp != "" {
		logger.Infof("local temp dir: %s (TMPDIR redirected)", localTemp)
		defer func() {
			if err := cfg.CleanupLocalTemp(); err != nil {
				logger.Infof("local temp dir cleanup: %v", err)
			}
		}()
	}
	defer background.DefaultManager().KillAll()

	logger.Infof("vibe %s starting", version.Value)
	// Args are redacted: --env values and other secrets must never land in the log.
	logger.Infof("CLI args: %v", logger.RedactArgs(os.Args))
	logger.Infof("ConfigDir: %s, ConfigFile: %s", cfg.ConfigDir, cfg.ConfigFile)
	logger.Infof("ModelEndpoint: %s (openai=%t), Model: %s, UI: %s", cfg.EffectiveModelEndpoint(), cfg.IsModelOpenAI(), cfg.Model, cfg.UI)
	if cfg.SidecarInUse() {
		if cfg.SidecarUsesMain() {
			logger.Infof("SidecarModel: unbound, using main model %s", cfg.Model)
		} else {
			logger.Infof("SidecarEndpoint: %s (openai=%t), SidecarModel: %s", cfg.EffectiveSidecarEndpoint(), cfg.IsSidecarOpenAI(), cfg.SidecarModel)
		}
	}
	if strings.TrimSpace(cfg.DecisionModel) != "" {
		logger.Infof("DecisionModel: %s", cfg.DecisionModel)
	}
	if strings.TrimSpace(cfg.DecisionEndpoint) != "" {
		logger.Infof("DecisionEndpoint: %s", cfg.DecisionEndpoint)
	}
	if !cfg.ShowHelp && !cfg.ShowVer {
		handleLegacyJevstyle(cfg, os.Stderr)
	}
	if persistModelSettings {
		cfg.PersistSidecarOffFromSave(true)
		if err := config.SaveModelSettings(cfg); err != nil {
			return fmt.Errorf("failed to save model settings: %w", err)
		}
		fmt.Fprintf(os.Stdout, "Saved model settings to %s\n", cfg.ConfigFile)
	}

	binName := filepath.Base(os.Args[0])
	if cfg.ShowHelp {
		fmt.Fprint(os.Stdout, config.Usage(binName))
		return nil
	}

	if cfg.ShowVer {
		fmt.Fprintf(os.Stdout, "vibe %s\n", version.Value)
		return nil
	}

	if shouldRunFirstRunOnboarding(cfg, persistModelSettings) {
		logger.Infof("Onboarding flow detected, starting...")
		if err := onboarding.RunFirstRun(context.Background(), cfg, version.Value, os.Stdin, os.Stdout); err != nil {
			if errors.Is(err, onboarding.ErrInterrupted) {
				logger.Infof("Onboarding interrupted by user.")
				fmt.Fprintln(os.Stdout, "\nBye.")
				return exitCodeError{code: 130}
			}
			return fmt.Errorf("first-run setup failed: %w", err)
		}
		logger.Infof("Onboarding flow completed successfully.")
	}

	client := createLLMClient(cfg.EffectiveModelEndpoint(), cfg.ModelApiKey, cfg.IsModelOpenAI())
	sideClient := sidecarClientFor(cfg, client)
	visionRole := newVisionRole(cfg, client, sideClient)
	fastClient, fastModel := fastRetrievalFor(cfg, client, sideClient)

	sess := session.New(cfg)
	sess.SetClient(client)
	sess.SetSidecarClient(sideClient)
	modelChecks := resolveVisionSupport(cfg, client, sideClient)
	probeRoleVisionModels(cfg, client, sideClient)
	fastVClient, fastVModel := fastVisionFor(cfg, client, sideClient)
	ctxStore := contextfiles.NewStore()
	preloadSessionContexts(cfg, ctxStore)
	ui, err := tui.NewFromMode(cfg)
	if err != nil {
		return err
	}
	wireHybridSlashCommands(ui)
	uiBox := newUIHolder(ui)
	st := tui.NewStyle(os.Stdout)
	background.DefaultManager().OnTaskFinished(func(task *background.Task) {
		snap := task.Snapshot()
		status := "completed"
		if snap.Status == background.StatusFailed {
			status = fmt.Sprintf("failed (exit %d)", snap.ExitCode)
		} else if snap.Status == background.StatusKilled {
			status = "killed"
		} else {
			status = fmt.Sprintf("completed (exit %d)", snap.ExitCode)
		}
		logger.Infof("Background task %s (%s) %s (elapsed: %s)", snap.ID, snap.Command, status, snap.Elapsed)
		fmt.Fprintf(os.Stdout, "\n%s %s: task %s (%s) %s\n",
			st.BoldCyan("[background]"),
			st.Dim(snap.Elapsed),
			st.Bold(snap.ID),
			snap.Command,
			status,
		)
	})
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	reg.SetConfig(cfg)
	sub := tools.NewSubAgentTool(cfg, client)
	sub.SetFastClient(fastClient, fastModel)
	reg.Register(sub)
	reg.Register(tools.NewParallelAgentsTool(sub))
	swarmMgr := buildSwarmManager(cfg, client, fastClient, fastModel, uiBox)
	reg.Register(tools.NewSwarmTool(swarmMgr))
	perm := permissions.NewManager(cfg)
	// Discovered skill roots are read-only for the agent: Read/Glob/Grep
	// under them run prompt-free; writes still prompt.
	perm.SetReadOnlyRoots(skills.ReadOnlyDirs(cfg))
	var decider decision.Decider
	var decisionCheckErr error
	if decisionClient := decision.FromConfig(cfg); decisionClient != nil {
		checkCtx, checkCancel := context.WithTimeout(context.Background(), 5*time.Second)
		info, checkErr := decisionClient.Check(checkCtx)
		checkCancel()
		decisionCheckErr = checkErr
		if checkErr != nil {
			fmt.Fprintf(os.Stderr, "warning: decision model check failed: %v\n", checkErr)
			logger.Infof("decision model check failed: %v", checkErr)
		} else {
			logger.Infof("decision backend: %s (model: %s)", info.Backend, info.Model)
		}
		decider = decisionClient
	}
	if decider != nil && decider.Enabled() {
		perm.SetSafetyDecider(decider)
	}
	// One shared sidecar pool for the agent and the DescribeImage tool so
	// vision second-opinions respect the same load controls as summaries.
	sidePool := sidecar.New(cfg, sideClient)
	sidePool.SetMainClient(client)
	if cfg.DecisionInUse() {
		sidePool.SetDecider(decider)
	}
	reg.Register(tools.NewDescribeImageTool(cfg, client, sidePool).SetVisionRole(visionRole).SetFastVision(fastVClient, fastVModel))
	reg.Register(tools.NewScreenshotTool(cfg, client, sidePool).SetVisionRole(visionRole).SetFastVision(fastVClient, fastVModel))
	reg.Register(tools.NewSkillTool(cfg))

	// Language servers are resolved once per session from the workspace markers
	// and PATH. The manager exists even when nothing resolves, so /status can
	// say why; the tool is registered only when there is a server to ask, so the
	// model never sees a diagnostics tool that cannot answer.
	lspMgr := lsp.NewManager(lsp.Config{
		Root:    cfg.Cwd,
		Servers: cfg.LSP.Servers,
		Timeout: cfg.LSP.Timeout(),
	})
	defer lspMgr.Close()
	switch {
	case !cfg.LSP.Requested():
		logger.Infof("Language server diagnostics: disabled")
	case lspMgr.Available():
		reg.Register(tools.NewDiagnosticsTool(lspMgr))
		logger.Infof("Language servers: %v", lspMgr.Resolved())
	case cfg.LSP.Demanded():
		// An explicit request that found nothing is worth saying out loud: the
		// alternative is a session that silently never checks anything.
		logger.Infof("Language server diagnostics: no server found for %s (LSP_ENABLED=on)", cfg.Cwd)
	}

	// MCP servers are best effort and independent: each one is started on its
	// own budget and its state is reported after the banner instead of a single
	// failure dropping the servers behind it. Isolated runs skip global servers
	// so host-wide MCP processes never start outside the folder's scope.
	mcpMgr := mcp.InitAll(context.Background(), cfg.ConfigDir, cfg.Cwd, !cfg.Isolated)
	for _, tool := range mcpMgr.Tools() {
		reg.Register(tool)
		perm.AddAskTool(tool.Name())
	}
	defer mcpMgr.Stop()

	// The tool asks through the UI so a single owner reads stdin; otherwise its
	// own reader races the line editor and the ESC monitor, which leaves the
	// typed answer invisible.
	wireAsker(reg, ui)

	ag := agent.New(cfg, client, reg, perm, sess, ui)
	defer ag.Close()
	ag.SetContextStore(ctxStore)
	ag.SetSidecar(sidePool)
	ag.SetVisionRole(visionRole)
	ag.SetRabbitVision(fastVClient, fastVModel)
	ag.SetEmbeddingClient(embeddingClientFor(cfg, client, sideClient))
	if lspMgr.Available() && cfg.LSP.Requested() && cfg.LSP.AfterEdit {
		// The same manager behind the tool: an edit is checked automatically
		// when there is a server that can answer for the file.
		ag.SetDiagnostics(lspMgr)
	}
	if cfg.DecisionInUse() {
		ag.SetDecider(decider)
	}
	fileWatcher := watcher.New(cfg.Cwd)
	ag.SetWatcher(fileWatcher)
	defer fileWatcher.Close()
	defer uiBox.Stop()

	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()
	installSignalHandler(uiBox, sess, globalInterrupter, func() {
		background.DefaultManager().KillAll()
		_ = cfg.CleanupVirtualSandbox()
	})

	logger.Infof("Configuring RAG...")
	ragHandled, ragMsg, ragClose, ragErr := configureRAG(rootCtx, cfg, embeddingClientFor(cfg, client, sideClient), ag)
	if ragClose != nil {
		defer ragClose()
	}
	if ragErr != nil {
		return ragErr
	}
	if ragHandled {
		logger.Infof("RAG hand-off completed.")
		if strings.TrimSpace(ragMsg) != "" {
			fmt.Fprintln(os.Stdout, ragMsg)
		}
		return nil
	}

	if cfg.ListSessions {
		logger.Infof("Listing available models from host...")
		if err := printAvailableModels(rootCtx, client); err != nil {
			return err
		}
		return nil
	}

	if cfg.SessionHistoryRAGEnabled() && strings.TrimSpace(cfg.ContextEngine) == "" {
		fmt.Fprintln(os.Stderr, "note: --rag-mode context is deprecated and now routes to the paged session memory engine (vmem, paged-hybrid).")
	}

	resumed, err := resolveSession(cfg, sess)
	if err != nil {
		return err
	}
	applyIsolatedPermissions(cfg, sess, perm)
	if resumed {
		restoreSessionContexts(sess, ctxStore)
		// Restore durable TODO/mission/notes state, but pause leftover work on
		// startup unless this invocation explicitly continues via -p.
		ag.RestoreWorkState(sess.WorkState())
		// A stale pending checklist is paused even for `-p continue`: the
		// one-shot path then fails with ErrStaleChecklist instead of resuming
		// work the user has not reviewed.
		if ag.StaleChecklist(time.Now()) || !(strings.TrimSpace(cfg.Prompt) != "" && agent.IsContinuationPrompt(cfg.Prompt)) {
			ag.PauseRestoredWork()
		}
		// An isolated session keeps no history file: Up/Down recall is
		// seeded from the prompts stored in the transcript itself.
		if cfg.Isolated {
			seedIsolatedPromptHistory(ui, sess)
		}
	}
	// Sync paged context AFTER RestoreWorkState because RestoreWorkState calls
	// ResetWorkState (which closes any previously opened vmem store).
	if err := ag.SyncPagedContext(rootCtx); err != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to initialize paged context engine: %v\n", err)
	} else if mode := ag.PagedMemoryMode(); mode != "classic" {
		fmt.Fprintf(os.Stdout, "Experimental paged context engine enabled (mode=%s, db=%s).\n", mode, sess.VMemDBPath())
	}
	sess.SetPinnedContexts(ctxStore.Paths())
	offlineModels := startupOfflineModels(rootCtx, cfg, client, sideClient, modelChecks, decisionCheckErr)

	// A one-shot run never reaches the composer, so the live prompt box would
	// collect keystrokes nobody reads. Keep it for runs that will enter the
	// REPL, and leave the ESC monitor (cancellation) untouched.
	if cfg.Prompt != "" && !shouldContinueInteractiveAfterPrompt(cfg, stdinIsTTY(), stdoutIsTTY()) {
		if setter, ok := ui.(tui.LiveCapture); ok {
			setter.SetLiveCapture(false)
		}
	}

	bannerPrinted := false
	if cfg.Prompt != "" {
		logger.Infof("Running one-shot prompt flow: %q", cfg.Prompt)
		shouldContinue, err := runInitialPrompt(rootCtx, cfg, ag, sess, ui, resumed, mcpMgr, offlineModels)
		if err != nil {
			return err
		}
		bannerPrinted = true
		if !shouldContinue {
			logger.Infof("One-shot prompt completed without continuation.")
			return nil
		}
		cfg.Prompt = ""
	}

	if !bannerPrinted {
		fmt.Fprint(os.Stdout, startupBanner(cfg, sess.ID(), resumed, tui.NewStyle(os.Stdout), offlineModels))
	}
	printMCPBlock(os.Stdout, tui.NewStyle(os.Stdout), mcpMgr)
	if resumed {
		reportPendingWork(ag, uiBox.Get())
	}
	logger.Infof("Entering interactive REPL loop.")
	runInteractiveREPL(rootCtx, cfg, client, ag, sess, perm, reg, uiBox, ctxStore, mcpMgr, lspMgr, swarmMgr)
	logger.Infof("Exiting interactive REPL loop, finishing execution.")
	return nil
}

// seedIsolatedPromptHistory loads the transcript's user prompts into the
// terminal's input history so Up/Down recall keeps working in isolated mode,
// which deliberately keeps no history file. UIs without SeedHistory (and
// test fakes) are skipped through the type assertion.
func seedIsolatedPromptHistory(ui tui.UI, sess *session.Session) {
	if sess == nil {
		return
	}
	if seeder, ok := ui.(interface{ SeedHistory([]string) }); ok {
		seeder.SeedHistory(sess.UserPrompts())
	}
}

func exitWithError(err error) {
	// Centralizes fatal CLI errors so the top-level flow stays readable.
	logger.Errorf("Fatal error: %v", err)
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	os.Exit(1)
}

func printAvailableModels(rootCtx context.Context, client llm.Client) error {
	ctx, cancel := context.WithTimeout(rootCtx, 2*time.Minute)
	defer cancel()
	versionInfo, err := client.Version(ctx)
	if err != nil {
		return fmt.Errorf("failed to connect to Ollama: %w", err)
	}
	models, err := client.Tags(ctx)
	if err != nil {
		return fmt.Errorf("failed to list Ollama models: %w", err)
	}

	fmt.Fprintf(os.Stdout, "Ollama %s\n", versionInfo)
	if len(models) == 0 {
		fmt.Fprintln(os.Stdout, "No downloaded models found yet.")
		return nil
	}
	fmt.Fprintln(os.Stdout, "Available models:")
	for _, model := range models {
		fmt.Fprintf(os.Stdout, "- %s\n", model.Name)
	}
	return nil
}

// applyIsolatedPermissions keeps an isolated session self-contained. Its file
// already carries the work state and the memory; the answers the user gives to
// the permission prompt belong there too, both the session-scoped ones ("allow
// this session", "block this session") and the saved ones ("always allow/deny"),
// so a resume restores them and nothing leaks into the user's global permission
// store. Every rule change is written at once: a crash must not lose "always".
func applyIsolatedPermissions(cfg *config.Config, sess *session.Session, perm *permissions.Manager) {
	if cfg == nil || sess == nil || perm == nil || !cfg.Isolated {
		return
	}
	perm.SetIsolated(true)
	if raw := sess.PermissionState(); len(raw) > 0 {
		if err := perm.RestoreRules(raw); err != nil {
			logger.Infof("isolated session: could not restore the permission rules: %v", err)
		}
	}
	perm.OnRulesChanged(func(raw []byte) {
		sess.SetPermissionState(raw)
		if err := sess.Save(); err != nil {
			logger.Infof("isolated session: could not save the permission rules: %v", err)
		}
	})
}

// resolveSession loads or starts the session this run works on.
func resolveSession(cfg *config.Config, sess *session.Session) (bool, error) {
	if cfg == nil || sess == nil || cfg.Temporal {
		return false, nil
	}
	if cfg.SessionID != "" {
		if err := sess.Load(cfg.SessionID); err != nil {
			return false, fmt.Errorf("failed to load session %q: %w", cfg.SessionID, err)
		}
		return true, nil
	}
	// Explicit isolated session requested (--isolated)
	if cfg.Isolated {
		if !cfg.NewSession {
			ok, err := sess.LoadIsolated()
			if err != nil {
				return false, fmt.Errorf("failed to load isolated session: %w", err)
			}
			if ok {
				return true, nil
			}
		} else {
			_ = sess.ClearIsolated()
		}
		return false, nil
	}
	// Auto-detect isolated session in current directory. Load settles this for
	// the normal flow; this covers callers that resolve a session directly.
	if !cfg.NewSession && !cfg.Temporal && session.HasIsolatedSession(cfg.Cwd) {
		ok, err := sess.LoadIsolated()
		if err == nil && ok {
			cfg.Isolated = true
			return true, nil
		}
	}
	if cfg.Resume {
		ok, err := sess.LoadByProject()
		if err != nil {
			return false, fmt.Errorf("failed to resume session by project: %w", err)
		}
		if !ok {
			fmt.Fprintln(os.Stderr, "No previous session found for this project; started a new session.")
			return false, nil
		}
		return true, nil
	}
	if !cfg.NewSession {
		ok, err := sess.LoadByProject()
		if err == nil && ok {
			return true, nil
		}
	}
	return false, nil
}

func createLLMClient(endpoint, apiKey string, isOpenAI bool) llm.Client {
	if isOpenAI {
		var opts []openai.Option
		if apiKey != "" {
			opts = append(opts, openai.WithAPIKey(apiKey))
		}
		return openai.New(endpoint, opts...)
	}
	return ollama.NewHTTPWithAPIKey(endpoint, apiKey)
}

// reuseClientTarget reports whether the sidecar can share the main client:
// the two roles point at the same endpoint and speak the same protocol. One
// client per provider is the point of the provider registry, so the common
// single-provider setup never builds a second one.
func reuseClientTarget(mainEndpoint, sideEndpoint string, mainOpenAI, sideOpenAI bool) bool {
	return mainEndpoint == sideEndpoint && mainOpenAI == sideOpenAI
}

// sidecarClientFor returns the client sidecar work should use. An unbound
// sidecar role runs on the main model, so it must reuse the main client even
// when the legacy sidecar endpoint differs (for example an OpenAI main
// provider with the default Ollama host). A bound sidecar shares the main
// client when both target the same endpoint and protocol.
func sidecarClientFor(cfg *config.Config, client llm.Client) llm.Client {
	if cfg == nil || cfg.SidecarUsesMain() || reuseClientTarget(cfg.EffectiveModelEndpoint(), cfg.EffectiveSidecarEndpoint(), cfg.IsModelOpenAI(), cfg.IsSidecarOpenAI()) {
		return client
	}
	return createLLMClient(cfg.EffectiveSidecarEndpoint(), cfg.SidecarApiKey, cfg.IsSidecarOpenAI())
}

// newVisionRole builds the describer for the optional vision role. It returns
// nil unless the role is bound.
func newVisionRole(cfg *config.Config, client, sideClient llm.Client) *visionrole.Describer {
	vc := visionClientFor(cfg, client, sideClient)
	if vc == nil {
		return nil
	}
	v := visionrole.New(vc, cfg.RoleModelName(config.RoleVision), cfg.KeepAliveFor(config.RoleVision))
	if v != nil {
		v.SetContextPolicy(cfg.Model, cfg.ContextWindow)
	}
	return v
}

// fastVisionFor returns the bound Rabbit/Fast client and model when that model
// has verified vision capability, so it can serve as a last-resort eye for
// text-only main and sidecar models.
func fastVisionFor(cfg *config.Config, client, sideClient llm.Client) (llm.Client, string) {
	if cfg == nil || !cfg.RoleInUse(config.RoleRabbit) {
		return nil, ""
	}
	rc := rabbitClientFor(cfg, client, sideClient)
	model := cfg.RoleModelName(config.RoleRabbit)
	if rc == nil || model == "" || !cfg.ModelHasVisionForRole(config.RoleRabbit, model) {
		return nil, ""
	}
	return rc, model
}

// probeRoleVisionModels fills VisionByModel for the bound vision and rabbit
// models via /api/show when Tags did not already report their capabilities,
// so fast-vision fallback only activates on verified vision models.
func probeRoleVisionModels(cfg *config.Config, mainClient, sideClient llm.Client) {
	if cfg == nil {
		return
	}
	probeOne := func(model string, client llm.Client, role config.Role) {
		model = strings.TrimSpace(model)
		if model == "" || client == nil {
			return
		}
		scope := cfg.RoleEndpointScope(role)
		if _, known := config.LookupCapabilityCache(cfg.VisionByModel, scope, model); known {
			return
		}
		inspector, ok := client.(interface {
			Show(context.Context, string) (llm.Model, error)
		})
		if !ok {
			return
		}
		pctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		info, err := inspector.Show(pctx, model)
		if err != nil || !info.CapabilitiesKnown {
			return
		}
		if cfg.VisionByModel == nil {
			cfg.VisionByModel = map[string]bool{}
		}
		config.StoreCapabilityCache(cfg.VisionByModel, scope, model, info.SupportsVision())
	}
	if cfg.RoleInUse(config.RoleVision) {
		probeOne(cfg.RoleModelName(config.RoleVision), visionClientFor(cfg, mainClient, sideClient), config.RoleVision)
	}
	if cfg.RoleInUse(config.RoleRabbit) {
		probeOne(cfg.RoleModelName(config.RoleRabbit), rabbitClientFor(cfg, mainClient, sideClient), config.RoleRabbit)
	}
}

// visionClientFor returns the client the vision role should use: the main or
// sidecar client when the role points at the same provider, otherwise a
// dedicated client for that provider. It returns nil when the role is unbound
// or its provider has no endpoint.
func visionClientFor(cfg *config.Config, client, sideClient llm.Client) llm.Client {
	if cfg == nil || !cfg.RoleInUse(config.RoleVision) {
		return nil
	}
	provider, ok := cfg.RoleProvider(config.RoleVision)
	if !ok || strings.TrimSpace(provider.Endpoint) == "" {
		return nil
	}
	switch provider.Name {
	case cfg.RoleBinding(config.RoleMain).Provider:
		return client
	case cfg.RoleBinding(config.RoleSidecar).Provider:
		return sideClient
	default:
		return createLLMClient(provider.Endpoint, provider.APIKey, provider.Kind == config.ProviderOpenAI)
	}
}

// embeddingClientFor returns the client the embedding role should use for RAG
// embeddings: the main or sidecar client when the role points at the same
// provider, a dedicated client otherwise. Unlike the vision role it never
// returns nil for an unbound role: retrieval then falls back to the main client
// which has no Embed method, so the engine runs in text-only mode.
func embeddingClientFor(cfg *config.Config, client, sideClient llm.Client) llm.Client {
	if cfg == nil || !cfg.RoleInUse(config.RoleEmbedding) {
		return client
	}
	provider, ok := cfg.RoleProvider(config.RoleEmbedding)
	if !ok || strings.TrimSpace(provider.Endpoint) == "" {
		return client
	}
	switch provider.Name {
	case cfg.RoleBinding(config.RoleMain).Provider:
		return client
	case cfg.RoleBinding(config.RoleSidecar).Provider:
		return sideClient
	default:
		return createLLMClient(provider.Endpoint, provider.APIKey, provider.Kind == config.ProviderOpenAI)
	}
}

// fastRetrievalFor resolves the connection and model used by read-only
// retrieval (read-only sub-agents): the rabbit role when it is bound and its
// provider has an endpoint, otherwise the role its fallback chain names — the
// sidecar and then the main model — so retrieval degrades exactly as the intro
// and /providers describe. It returns nil when the chain lands on the main
// model, because that is already the sub-agent's own client and model.
func fastRetrievalFor(cfg *config.Config, client, sideClient llm.Client) (llm.Client, string) {
	if cfg == nil {
		return nil, ""
	}
	if cfg.RoleInUse(config.RoleRabbit) {
		if rabbitClient := rabbitClientFor(cfg, client, sideClient); rabbitClient != nil {
			return rabbitClient, cfg.RoleModelName(config.RoleRabbit)
		}
	}
	_, model, landed, ok := cfg.FallbackRoleModel(config.RoleRabbit)
	if !ok {
		return nil, ""
	}
	switch landed {
	case config.RoleSidecar:
		if sideClient == nil {
			return nil, ""
		}
		return sideClient, model
	default:
		return nil, ""
	}
}

// rabbitClientFor returns the client the bound rabbit role should use: main or
// sidecar when the role shares that provider, a dedicated client for any other
// provider, and nil when the role is unbound or its provider has no endpoint,
// which leaves the fallback chain to resolve the retrieval model.
func rabbitClientFor(cfg *config.Config, client, sideClient llm.Client) llm.Client {
	if cfg == nil || !cfg.RoleInUse(config.RoleRabbit) {
		return nil
	}
	provider, ok := cfg.RoleProvider(config.RoleRabbit)
	if !ok || strings.TrimSpace(provider.Endpoint) == "" {
		return nil
	}
	switch provider.Name {
	case cfg.RoleBinding(config.RoleMain).Provider:
		if client != nil {
			return client
		}
	case cfg.RoleBinding(config.RoleSidecar).Provider:
		if sideClient != nil {
			return sideClient
		}
	}
	return createLLMClient(provider.Endpoint, provider.APIKey, provider.Kind == config.ProviderOpenAI)
}

// resolveVisionSupport detects once, at startup, whether the active model
// advertises vision capability. It is best-effort: on any failure the agent
// runs with VisionKnown=false and stays honest about trying. It also returns
// the per-client Tags outcome so the startup banner can mark unreachable
// providers without issuing a second request for the same client.
func resolveVisionSupport(cfg *config.Config, client llm.Client, extraClients ...llm.Client) map[llm.Client]error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	results := make(map[llm.Client]error)
	tags := func(c llm.Client) ([]llm.Model, error) {
		active := ctx.Err() == nil
		models, err := c.Tags(ctx)
		if active {
			results[c] = err
		}
		return models, err
	}
	if cfg.VisionByModel == nil {
		cfg.VisionByModel = make(map[string]bool)
	}
	if cfg.ThinkingByModel == nil {
		cfg.ThinkingByModel = make(map[string]bool)
	}
	if cfg.ToolsByModel == nil {
		cfg.ToolsByModel = make(map[string]bool)
	}
	mainScope := cfg.RoleEndpointScope(config.RoleMain)
	sideScope := cfg.RoleEndpointScope(config.RoleSidecar)
	models, err := tags(client)
	if err != nil {
		logger.Infof("Vision detection skipped for main client (tags failed): %v", err)
	} else {
		for _, m := range models {
			name := strings.ToLower(strings.TrimSpace(m.Name))
			if name == "" {
				continue
			}
			// Each capability is recorded only when the provider actually
			// reported it. OpenAI-compatible catalogs can describe vision
			// (input_modalities / name heuristics) without declaring tools or
			// thinking; silence there must stay unknown so native tool calling
			// keeps working.
			if m.CapabilitiesKnown {
				config.StoreCapabilityCache(cfg.VisionByModel, mainScope, name, m.SupportsVision())
			}
			if m.ThinkingSupportKnown {
				config.StoreCapabilityCache(cfg.ThinkingByModel, mainScope, name, m.SupportsThinking())
			}
			if m.ToolsSupportKnown {
				config.StoreCapabilityCache(cfg.ToolsByModel, mainScope, name, m.SupportsTools())
			}
		}
		probeModelCapabilities(ctx, cfg, client, mainScope, []string{cfg.Model, cfg.SidecarModel}, cfg.Model)
	}
	for _, extra := range extraClients {
		if extra == nil || extra == client || strings.TrimSpace(cfg.SidecarModel) == "" {
			continue
		}
		if extraModels, err := tags(extra); err == nil {
			for _, m := range extraModels {
				name := strings.ToLower(strings.TrimSpace(m.Name))
				if name == "" {
					continue
				}
				if m.CapabilitiesKnown {
					config.StoreCapabilityCache(cfg.VisionByModel, sideScope, name, m.SupportsVision())
				}
				if m.ThinkingSupportKnown {
					config.StoreCapabilityCache(cfg.ThinkingByModel, sideScope, name, m.SupportsThinking())
				}
				if m.ToolsSupportKnown {
					config.StoreCapabilityCache(cfg.ToolsByModel, sideScope, name, m.SupportsTools())
				}
			}
			// Only probe the sidecar model on the sidecar endpoint: probing main's
			// model name there (or applying its context window to main) mixes two
			// distinct servers.
			probeModelCapabilities(ctx, cfg, extra, sideScope, []string{cfg.SidecarModel}, "")
		} else {
			logger.Infof("Vision detection skipped for extra client (tags failed): %v", err)
		}
	}
	applyVisionForModel(cfg)
	applyThinkingForModel(cfg)
	applyToolsForModel(cfg)
	return results
}

// probeModelCapabilities resolves "unknown" capability state for the active
// and sidecar models via Show. Other models stay unknown until used.
func probeModelCapabilities(ctx context.Context, cfg *config.Config, client llm.Client, scope string, targets []string, contextModel string) {
	inspector, ok := client.(interface {
		Show(context.Context, string) (llm.Model, error)
	})
	if !ok {
		return
	}
	probed := map[string]bool{}
	mainKey := strings.ToLower(strings.TrimSpace(contextModel))
	for _, want := range targets {
		want = strings.TrimSpace(want)
		if want == "" {
			continue
		}
		key := strings.ToLower(want)
		if probed[key] {
			continue
		}
		// Capabilities already cached for this endpoint mean no probe is needed —
		// unless the model still has to report its context window and the user
		// never chose one.
		_, visionKnown := config.LookupCapabilityCache(cfg.VisionByModel, scope, want)
		_, thinkingKnown := config.LookupCapabilityCache(cfg.ThinkingByModel, scope, want)
		_, toolsKnown := config.LookupCapabilityCache(cfg.ToolsByModel, scope, want)
		needContext := contextModel != "" && key == mainKey && !cfg.ContextWindowExplicit
		if visionKnown && thinkingKnown && toolsKnown && !needContext {
			continue
		}
		probed[key] = true
		info, err := inspector.Show(ctx, want)
		if err != nil {
			continue
		}
		// Tags stay authoritative when they already answered a capability
		// question; Show only fills gaps and reports the context window.
		if !visionKnown && info.CapabilitiesKnown {
			config.StoreCapabilityCache(cfg.VisionByModel, scope, want, info.SupportsVision())
		}
		if !thinkingKnown && info.ThinkingSupportKnown {
			config.StoreCapabilityCache(cfg.ThinkingByModel, scope, want, info.SupportsThinking())
		}
		if !toolsKnown && info.ToolsSupportKnown {
			config.StoreCapabilityCache(cfg.ToolsByModel, scope, want, info.SupportsTools())
		}
		if info.CapabilitiesKnown || info.ThinkingSupportKnown || info.ToolsSupportKnown {
			logger.Infof("Capability probe for model %q via Show: vision=%t thinking=%t tools=%t",
				key, info.SupportsVision(), info.SupportsThinking(), info.SupportsTools())
		}
		if needContext {
			applyDetectedContext(cfg, info.ContextLength)
		}
	}
}

// autoContextCeiling is how far the detected window may raise the harness on its
// own. A 256k model would otherwise be used at 32k, but a local engine has to
// allocate the KV cache for whatever num_ctx asks, so the automatic value stops
// at a size that still fits a normal workstation. CONTEXT_WINDOW overrides it.
const autoContextCeiling = config.AutoContextCeiling

// applyDetectedContext adopts the context window the model reports when the user
// never chose one. It only ever raises the window, never lowers it, and stays
// silent when the configured value is already at or above the detection.
func applyDetectedContext(cfg *config.Config, detected int) {
	previous, target, changed := config.ApplyDetectedContextWindow(cfg, detected)
	if !changed {
		return
	}
	logger.Infof("Context window raised %d -> %d from the model's reported context (%d); set CONTEXT_WINDOW to override",
		previous, target, detected)
}

// applyVisionForModel refreshes the vision flags for the active model from
// the cached Tags map. Unknown models leave VisionKnown=false. The sidecar
// model resolves through the same map; it only changes via CLI/env, so
// startup detection is enough for the whole session.
func applyVisionForModel(cfg *config.Config) {
	available, known := cfg.CapabilityForRole(config.RoleMain, cfg.VisionByModel, cfg.Model)
	cfg.VisionAvailable = available
	cfg.VisionKnown = known
	logger.Infof("Vision support for model %q: available=%t known=%t", cfg.Model, available, known)
	if strings.TrimSpace(cfg.SidecarModel) == "" {
		cfg.SidecarVisionAvailable, cfg.SidecarVisionKnown = false, false
		return
	}
	sideAvailable, sideKnown := cfg.CapabilityForRole(config.RoleSidecar, cfg.VisionByModel, cfg.SidecarModel)
	cfg.SidecarVisionAvailable, cfg.SidecarVisionKnown = sideAvailable, sideKnown
	logger.Infof("Vision support for sidecar %q: available=%t known=%t", cfg.SidecarModel, sideAvailable, sideKnown)
}

// applyThinkingForModel refreshes the thinking-capability flags for the
// active model from the cached Tags map. Unknown models leave
// ThinkingKnown=false.
func applyThinkingForModel(cfg *config.Config) {
	supported, known := cfg.CapabilityForRole(config.RoleMain, cfg.ThinkingByModel, cfg.Model)
	cfg.ThinkingSupported = supported
	cfg.ThinkingKnown = known
	logger.Infof("Thinking support for model %q: supported=%t known=%t", cfg.Model, supported, known)
}

// applyToolsForModel refreshes the native tool-calling flags for the active
// model from the cached Tags map. Unknown models leave ToolsKnown=false,
// which still sends tools optimistically (the client falls back per
// session on a 400 tool error and caches the result).
func applyToolsForModel(cfg *config.Config) {
	supported, known := cfg.CapabilityForRole(config.RoleMain, cfg.ToolsByModel, cfg.Model)
	cfg.ToolsSupported = supported
	cfg.ToolsKnown = known
	logger.Infof("Tools support for model %q: supported=%t known=%t", cfg.Model, supported, known)
}

// preloadSessionContexts pins every --context file (accumulated) into the
// shared store before the session starts. Failures warn but keep the CLI
// usable so one bad path does not kill the whole run.
func preloadSessionContexts(cfg *config.Config, store *contextfiles.Store) {
	for _, p := range cfg.ContextFiles {
		entry, _, err := store.Add(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: skipping context file %q: %v\n", p, err)
			continue
		}
		fmt.Fprintf(os.Stdout, "Pinned context: %s\n", entry.Name)
	}
}

// restoreSessionContexts reloads files pinned by a resumed session into the
// shared store, unioned with any --context files already preloaded.
func restoreSessionContexts(sess *session.Session, store *contextfiles.Store) {
	for _, p := range sess.PinnedContexts() {
		if _, _, err := store.Add(p); err != nil {
			fmt.Fprintf(os.Stderr, "warning: pinned context %q could not be reloaded: %v\n", p, err)
		}
	}
}

// handleLegacyJevstyle auto-migrates removed JEVSTYLE_* keys in the config
// file (outside sandboxed runs) and warns on any leftover legacy env vars.
func handleLegacyJevstyle(cfg *config.Config, stderr io.Writer) {
	if cfg == nil {
		return
	}
	if stderr == nil {
		stderr = io.Discard
	}

	if len(cfg.LegacyJevstyleFileKeys) > 0 {
		if cfg.Sandboxed() {
			msg := fmt.Sprintf(
				"legacy JEVSTYLE_* keys (%s) in %s are no longer supported; update to DECISION_MODEL / DECISION_ENDPOINT (skipped in %s mode)",
				strings.Join(cfg.LegacyJevstyleFileKeys, ", "),
				cfg.ConfigFile,
				cfg.Mode(),
			)
			logger.Infof("warning: %s", msg)
			fmt.Fprintf(stderr, "warning: %s\n", msg)
		} else {
			res, err := config.MigrateLegacyJevstyleConfig(cfg)
			if err != nil {
				msg := fmt.Sprintf(
					"failed to auto-migrate legacy JEVSTYLE_* keys in %s (%v); update to DECISION_MODEL / DECISION_ENDPOINT (see README)",
					cfg.ConfigFile,
					err,
				)
				logger.Infof("warning: %s", msg)
				fmt.Fprintf(stderr, "warning: %s\n", msg)
			} else if res.Changed {
				var msg string
				switch {
				case res.MigratedFromKey != "" && len(res.RemovedKeys) > 0:
					msg = fmt.Sprintf(
						"migrated %s to DECISION_ENDPOINT and removed unsupported legacy keys (%s) in %s; configure a decision model via /decision or DECISION_MODEL if needed",
						res.MigratedFromKey,
						strings.Join(res.RemovedKeys, ", "),
						cfg.ConfigFile,
					)
				case res.MigratedFromKey != "":
					msg = fmt.Sprintf(
						"migrated %s to DECISION_ENDPOINT in %s",
						res.MigratedFromKey,
						cfg.ConfigFile,
					)
				case len(res.RemovedKeys) > 0:
					msg = fmt.Sprintf(
						"removed unsupported legacy keys (%s) from %s; configure a decision model via /decision or DECISION_MODEL if needed",
						strings.Join(res.RemovedKeys, ", "),
						cfg.ConfigFile,
					)
				}
				if msg != "" {
					logger.Infof("notice: %s", msg)
					fmt.Fprintf(stderr, "notice: %s\n", msg)
				}
			}
		}
	}

	if len(cfg.LegacyJevstyleEnvVars) > 0 {
		msg := fmt.Sprintf(
			"legacy env var(s) %s are no longer supported; remove them from your shell environment and use DECISION_MODEL / DECISION_ENDPOINT (see README)",
			strings.Join(cfg.LegacyJevstyleEnvVars, ", "),
		)
		logger.Infof("warning: %s", msg)
		fmt.Fprintf(stderr, "warning: %s\n", msg)
	}
}
