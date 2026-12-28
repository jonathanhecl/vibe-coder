package config

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type cliOptions struct {
	prompt            optionalString
	goal              optionalBool
	interactive       optionalBool
	model             optionalString
	ui                optionalString
	sidecar           optionalString
	noSidecar         bool
	decisionModel     optionalString
	decisionEndpoint  optionalString
	yesMode           optionalBool
	assistedYes       optionalBool
	permissionTimeout optionalDuration
	offline           optionalBool
	debug             optionalBool
	resume            optionalBool
	newSession        optionalBool
	temporal          optionalBool
	isolated          optionalBool
	sessionID         optionalString
	listSessions      optionalBool
	ollamaHost        optionalString
	endpoint          optionalString
	modelProvider     optionalString
	sidecarEndpoint   optionalString
	sidecarProvider   optionalString
	maxTokens         optionalInt
	temperature       optionalFloat
	contextWindow     optionalInt
	keepAliveMain     optionalInt
	keepAliveWorker   optionalInt
	keepToolResults   optionalInt
	toolOutputMax     optionalInt
	compactAtPercent  optionalInt
	rag               optionalBool
	ragMode           optionalString
	ragPath           optionalString
	ragTopK           optionalInt
	ragIndex          optionalString
	contextEngine     optionalString
	contextFiles      stringSlice
	skillsDirs        optionalString
	lsp               bool
	noLSP             bool
	lspServers        optionalString
	lspTimeout        optionalInt
	noLSPAfterEdit    bool
	webGuard          bool
	noWebGuard        bool
	sandboxMode       optionalString
	noSandbox         bool
	sandboxWrite      optionalString
	help              optionalBool
	version           optionalBool
	thinkLevel        optionalString
	noThink           bool
	hideThink         bool
	showThink         bool
	cliMode           bool
}

func parseCLI(args []string) (cliOptions, error) {
	var opts cliOptions

	fs := flag.NewFlagSet("vibe", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	fs.Var(&opts.prompt, "p", "one-shot prompt")
	fs.Var(&opts.prompt, "prompt", "one-shot prompt")
	fs.Var(&opts.goal, "goal", "run -p prompt in autonomous goal mode (unattended, continues across step caps)")
	fs.Var(&opts.interactive, "I", "interactive mode")
	fs.Var(&opts.interactive, "interactive", "interactive mode")
	fs.Var(&opts.model, "m", "model")
	fs.Var(&opts.model, "model", "model")
	fs.Var(&opts.ui, "ui", "ui mode (cli|tui)")
	fs.BoolVar(&opts.cliMode, "cli", false, "classic CLI instead of the TUI")
	fs.Var(&opts.sidecar, "sidecar", "sidecar model")
	fs.BoolVar(&opts.noSidecar, "no-sidecar", false, "disable sidecar for this session only")
	fs.Var(&opts.decisionModel, "decision-model", "decision model name (Ollama model with the \"decision\" capability)")
	fs.Var(&opts.decisionEndpoint, "decision-endpoint", "decision model endpoint URL (Ollama host or custom System One server)")
	fs.Var(&opts.yesMode, "y", "yes mode")
	fs.Var(&opts.yesMode, "yes", "yes mode")
	fs.Var(&opts.assistedYes, "assisted-yes", "enable assisted execution mode with the decision model")
	fs.Var(&opts.assistedYes, "assisted", "enable assisted execution mode with the decision model (alias)")
	fs.Var(&opts.permissionTimeout, "permission-timeout", "how long a permission prompt waits before denying the action (e.g. 3m, off to wait forever)")
	fs.Var(&opts.offline, "offline", "enable offline mode (blocks network tools and external commands)")
	fs.Var(&opts.debug, "debug", "debug logs")
	fs.Var(&opts.newSession, "n", "start a new session (do not auto-resume)")
	fs.Var(&opts.newSession, "new", "start a new session (do not auto-resume)")
	fs.Var(&opts.temporal, "temporal", "start a temporal session (discards session history on exit)")
	fs.Var(&opts.temporal, "temp", "start a temporal session (alias)")
	fs.Var(&opts.temporal, "t", "start a temporal session (shorthand)")
	fs.Var(&opts.isolated, "isolated", "run an isolated session stored only in the current directory")
	fs.Var(&opts.isolated, "isolate", "run an isolated session (alias)")
	// -i is the isolated shorthand (it matches the mode's initial); interactive
	// keeps the capital I so both stay one letter.
	fs.Var(&opts.isolated, "i", "run an isolated session (shorthand)")
	fs.Var(&opts.resume, "resume", "resume session")
	fs.Var(&opts.sessionID, "session-id", "session id")
	fs.Var(&opts.listSessions, "list-sessions", "list sessions")
	fs.Var(&opts.ollamaHost, "ollama-host", "ollama host")
	fs.Var(&opts.endpoint, "endpoint", "main model endpoint URL (Ollama or OpenAI-compatible /v1)")
	fs.Var(&opts.endpoint, "model-endpoint", "main model endpoint URL (alias)")
	fs.Var(&opts.modelProvider, "provider", "main model provider: ollama|openai (auto-detected by default)")
	fs.Var(&opts.modelProvider, "model-provider", "main model provider (alias)")
	fs.Var(&opts.sidecarEndpoint, "sidecar-endpoint", "sidecar model endpoint URL")
	fs.Var(&opts.sidecarProvider, "sidecar-provider", "sidecar model provider: ollama|openai")
	fs.Var(&opts.maxTokens, "max-tokens", "cap on one generated reply in tokens (0 = the provider's own limit)")
	fs.Var(&opts.temperature, "temperature", "temperature")
	fs.Var(&opts.contextWindow, "context-window", "context window (default: the model's reported context, capped at 65536)")
	fs.Var(&opts.keepAliveMain, "keep-alive-main", "seconds to keep the main model loaded (-1 pins forever, 0 uses the provider default)")
	fs.Var(&opts.keepAliveWorker, "keep-alive-worker", "seconds to keep worker models loaded (-1 pins forever, 0 uses the provider default)")
	fs.Var(&opts.keepToolResults, "keep-tool-results", "recent tool results kept unmasked in the transcript window (default 6)")
	fs.Var(&opts.toolOutputMax, "tool-output-max-tokens", "cap on a single tool result's token size (0 = auto)")
	fs.Var(&opts.compactAtPercent, "compact-at-percent", "context-window fill percentage that triggers compaction (default 85, clamped 50..95)")
	fs.Var(&opts.rag, "rag", "rag mode")
	fs.Var(&opts.ragMode, "rag-mode", "rag mode type")
	fs.Var(&opts.ragPath, "rag-path", "rag path")
	fs.Var(&opts.ragTopK, "rag-topk", "rag top-k")
	fs.Var(&opts.ragIndex, "rag-index", "rag index path")
	fs.Var(&opts.contextEngine, "context-engine", "experimental per-session context engine (classic|paged|paged-pull|paged-hybrid)")
	fs.Var(&opts.contextFiles, "context", "pin a .md/.txt guide file as persistent session instruction (repeatable)")
	fs.Var(&opts.skillsDirs, "skills-dirs", "extra directories scanned for skills (path-list separated)")
	fs.BoolVar(&opts.lsp, "lsp", false, "enable language-server diagnostics for this run")
	fs.BoolVar(&opts.noLSP, "no-lsp", false, "disable language-server diagnostics for this run")
	fs.Var(&opts.lspServers, "lsp-servers", "override a language server command (family:command, family:command)")
	fs.Var(&opts.lspTimeout, "lsp-timeout", "milliseconds to wait for the language server's report (250..60000)")
	fs.BoolVar(&opts.noLSPAfterEdit, "no-lsp-after-edit", false, "do not check diagnostics automatically after a written file")
	fs.BoolVar(&opts.webGuard, "webguard", false, "force the experimental web-content prompt-injection guard on for this run")
	fs.BoolVar(&opts.noWebGuard, "no-webguard", false, "disable the experimental web-content prompt-injection guard for this run")
	fs.Var(&opts.sandboxMode, "sandbox", "OS shell sandbox mode: auto|on|off")
	fs.BoolVar(&opts.noSandbox, "no-sandbox", false, "disable OS shell sandboxing for this run")
	fs.Var(&opts.sandboxWrite, "sandbox-write", "extra writable paths for sandboxed commands (path-list separated)")
	fs.Var(&opts.help, "help", "show help")
	fs.Var(&opts.version, "version", "show version")
	fs.Var(&opts.thinkLevel, "think", "thinking effort: off|low|medium|high|max")
	fs.Var(&opts.thinkLevel, "think-level", "thinking effort: off|low|medium|high|max")
	fs.BoolVar(&opts.noThink, "no-think", false, "disable model thinking (faster replies)")
	fs.BoolVar(&opts.hideThink, "hide-think", false, "hide Ollama thinking blocks in CLI output")
	fs.BoolVar(&opts.showThink, "show-think", false, "show Ollama thinking blocks in CLI output")

	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	if opts.hideThink && opts.showThink {
		return opts, fmt.Errorf("cannot use both --hide-think and --show-think")
	}
	if opts.lsp && opts.noLSP {
		return opts, fmt.Errorf("cannot use both --lsp and --no-lsp")
	}
	if opts.webGuard && opts.noWebGuard {
		return opts, fmt.Errorf("cannot use both --webguard and --no-webguard")
	}
	if opts.sandboxMode.set {
		norm, err := parseSandboxMode(opts.sandboxMode.value, "--sandbox")
		if err != nil {
			return opts, err
		}
		opts.sandboxMode.value = norm
		if opts.noSandbox && norm != "off" {
			return opts, fmt.Errorf("cannot use both --sandbox %s and --no-sandbox", norm)
		}
	}
	if len(fs.Args()) > 0 {
		return opts, fmt.Errorf("unexpected positional arguments: %s", strings.Join(fs.Args(), " "))
	}
	return opts, nil
}

func applyCLI(cfg *Config, cli cliOptions) {
	if cli.prompt.set {
		cfg.Prompt = cli.prompt.value
	}
	if cli.goal.set {
		cfg.Goal = cli.goal.value
	}
	if cli.interactive.set {
		cfg.Interactive = cli.interactive.value
	}
	if cli.model.set {
		cfg.Model = cli.model.value
		cfg.markRoleOverride(RoleMain)
	}
	if cli.ui.set {
		cfg.UI = cli.ui.value
	}
	if cli.cliMode {
		// -cli is the explicit way back to the classic prompt. It wins over the
		// configured mode, which is the TUI by default.
		cfg.UI = "plain"
	}
	if cli.sidecar.set {
		cfg.SidecarModel = cli.sidecar.value
		cfg.markRoleOverride(RoleSidecar)
	}
	if cli.noSidecar {
		cfg.SidecarSkipSession = true
	}
	if cli.decisionModel.set {
		cfg.DecisionModel = cli.decisionModel.value
		cfg.markRoleOverride(RoleDecision)
	}
	if cli.decisionEndpoint.set {
		cfg.DecisionEndpoint = cli.decisionEndpoint.value
		cfg.markRoleOverride(RoleDecision)
	}
	if cli.yesMode.set {
		cfg.YesMode = cli.yesMode.value
	}
	if cli.assistedYes.set {
		cfg.AssistedYes = cli.assistedYes.value
	}
	if cli.offline.set {
		cfg.Offline = cli.offline.value
	}
	if cli.debug.set {
		cfg.Debug = cli.debug.value
	}
	if cli.resume.set {
		cfg.Resume = cli.resume.value
	}
	if cli.newSession.set {
		cfg.NewSession = cli.newSession.value
	}
	if cli.temporal.set {
		cfg.Temporal = cli.temporal.value
	}
	if cfg.Temporal {
		cfg.NewSession = true
	}
	if cli.isolated.set {
		cfg.Isolated = cli.isolated.value
	}
	if cli.sessionID.set {
		cfg.SessionID = cli.sessionID.value
	}
	if cli.listSessions.set {
		cfg.ListSessions = cli.listSessions.value
	}
	if cli.ollamaHost.set {
		cfg.OllamaHost = cli.ollamaHost.value
	}
	if cli.endpoint.set {
		cfg.ModelEndpoint = cli.endpoint.value
		cfg.markRoleOverride(RoleMain)
	}
	if cli.modelProvider.set {
		cfg.ModelProvider = cli.modelProvider.value
		cfg.markRoleOverride(RoleMain)
	}
	if cli.sidecarEndpoint.set {
		cfg.SidecarEndpoint = cli.sidecarEndpoint.value
		cfg.markRoleOverride(RoleSidecar)
	}
	if cli.sidecarProvider.set {
		cfg.SidecarProvider = cli.sidecarProvider.value
		cfg.markRoleOverride(RoleSidecar)
	}
	if cli.maxTokens.set {
		cfg.MaxTokens = cli.maxTokens.value
	}
	if cli.temperature.set {
		cfg.Temperature = cli.temperature.value
	}
	if cli.contextWindow.set {
		cfg.ContextWindow = cli.contextWindow.value
		cfg.ContextWindowExplicit = true
	}
	if cli.keepAliveMain.set {
		cfg.KeepAliveMain = cli.keepAliveMain.value
	}
	if cli.keepAliveWorker.set {
		cfg.KeepAliveWorker = cli.keepAliveWorker.value
	}
	if cli.keepToolResults.set {
		cfg.Harness.KeepToolResults = cli.keepToolResults.value
	}
	if cli.toolOutputMax.set {
		cfg.Harness.ToolOutputMaxTokens = cli.toolOutputMax.value
	}
	if cli.compactAtPercent.set {
		cfg.Harness.CompactAtPercent = cli.compactAtPercent.value
	}
	if cli.rag.set {
		cfg.RAG = cli.rag.value
	}
	if cli.ragMode.set {
		cfg.RAGMode = cli.ragMode.value
	}
	if cli.ragPath.set {
		cfg.RAGPath = cli.ragPath.value
	}
	if cli.ragTopK.set {
		cfg.RAGTopK = cli.ragTopK.value
	}
	if cli.ragIndex.set {
		cfg.RAGIndex = cli.ragIndex.value
	}
	if cli.contextEngine.set {
		cfg.ContextEngine = cli.contextEngine.value
	}
	if len(cli.contextFiles.values) > 0 {
		cfg.ContextFiles = append(cfg.ContextFiles, cli.contextFiles.values...)
	}
	if cli.skillsDirs.set {
		cfg.SkillsDirs = splitPathList(cli.skillsDirs.value)
	}
	if cli.help.set {
		cfg.ShowHelp = cli.help.value
	}
	if cli.version.set {
		cfg.ShowVer = cli.version.value
	}
	if cli.noThink {
		cfg.OllamaNoThink = true
	}
	if cli.thinkLevel.set {
		cfg.OllamaThinkLevel = cli.thinkLevel.value
	}
	if cli.hideThink {
		cfg.OllamaHideThink = true
	}
	if cli.showThink {
		cfg.OllamaHideThink = false
	}
	if cli.lsp {
		cfg.LSP.Enabled = LSPOn
	}
	if cli.noLSP {
		cfg.LSP.Enabled = LSPOff
	}
	if cli.lspServers.set {
		cfg.LSP.Servers = parseLSPServers(cli.lspServers.value)
	}
	if cli.lspTimeout.set {
		cfg.LSP.TimeoutMS = cli.lspTimeout.value
	}
	if cli.noLSPAfterEdit {
		cfg.LSP.AfterEdit = false
	}
	if cli.webGuard {
		cfg.WebGuard.Enabled = true
	}
	if cli.noWebGuard {
		cfg.WebGuard.Enabled = false
	}
	if cli.sandboxMode.set {
		cfg.Sandbox.Mode = cli.sandboxMode.value
	}
	if cli.noSandbox {
		cfg.Sandbox.Mode = "off"
	}
	if cli.sandboxWrite.set {
		cfg.Sandbox.WritePaths = normalizeSkillsDirs(cfg.Cwd, splitPathList(cli.sandboxWrite.value))
	}
	if cli.permissionTimeout.set {
		cfg.PermissionTimeout = cli.permissionTimeout.value
	}
}

// NormalizeUIMode maps UI mode aliases onto their canonical mode names. There
// are two modes: the hybrid TUI (the default) and the classic CLI, whose
// canonical name is "plain" so older config files keep working.
func NormalizeUIMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "plain", "cli":
		return "plain", true
	case "tui", "hybrid":
		return "tui", true
	default:
		return "", false
	}
}

func validateUIMode(mode string) error {
	if strings.TrimSpace(mode) == "" {
		return errors.New("ui mode cannot be empty")
	}
	if _, ok := NormalizeUIMode(mode); !ok {
		if strings.EqualFold(strings.TrimSpace(mode), "rich") {
			return fmt.Errorf("ui mode %q was removed: expected cli or tui", mode)
		}
		return fmt.Errorf("invalid ui mode %q: expected cli or tui", mode)
	}
	return nil
}

type optionalString struct {
	value string
	set   bool
}

func (o *optionalString) Set(v string) error {
	o.value = v
	o.set = true
	return nil
}
func (o *optionalString) String() string { return o.value }

type optionalBool struct {
	value bool
	set   bool
}

func (o *optionalBool) Set(v string) error {
	parsed, err := strconv.ParseBool(v)
	if err != nil {
		return err
	}
	o.value = parsed
	o.set = true
	return nil
}
func (o *optionalBool) String() string   { return strconv.FormatBool(o.value) }
func (o *optionalBool) IsBoolFlag() bool { return true }

type optionalInt struct {
	value int
	set   bool
}

func (o *optionalInt) Set(v string) error {
	parsed, err := strconv.Atoi(v)
	if err != nil {
		return err
	}
	o.value = parsed
	o.set = true
	return nil
}
func (o *optionalInt) String() string { return strconv.Itoa(o.value) }

// optionalDuration accepts a Go duration (or off/never) so a flag can carry the
// same syntax as the config file and the environment.
type optionalDuration struct {
	value time.Duration
	set   bool
}

func (o *optionalDuration) Set(v string) error {
	parsed, ok := ParsePermissionTimeout(v)
	if !ok {
		return fmt.Errorf("invalid duration %q: use a Go duration such as 90s or 3m, or off", v)
	}
	o.value = parsed
	o.set = true
	return nil
}

func (o *optionalDuration) String() string {
	if o.value == 0 {
		return ""
	}
	return o.value.String()
}

type optionalFloat struct {
	value float64
	set   bool
}

func (o *optionalFloat) Set(v string) error {
	parsed, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return err
	}
	o.value = parsed
	o.set = true
	return nil
}
func (o *optionalFloat) String() string {
	return strconv.FormatFloat(o.value, 'f', -1, 64)
}

// stringSlice collects repeatable string flags such as --context.
// Each occurrence appends one value; commas are preserved so paths
// containing commas keep working.
type stringSlice struct {
	values []string
	set    bool
}

func (s *stringSlice) Set(v string) error {
	s.values = append(s.values, v)
	s.set = true
	return nil
}

func (s *stringSlice) String() string { return strings.Join(s.values, ", ") }
