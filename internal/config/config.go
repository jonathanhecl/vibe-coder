package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/ollama"
)

const (
	defaultOllamaHost = "http://localhost:11434"
	// defaultMaxTokens is 0: no output cap is sent, so the provider's limit
	// (or, for Ollama, num_ctx) bounds the reply instead of cutting a large
	// tool call at 8192 tokens and leaving its JSON unterminated.
	defaultMaxTokens     = 0
	defaultTemperature   = 0.7
	defaultContextWindow = 32768
	maxConfigFileSize    = 64 * 1024
	// defaultKeepAliveMain pins the main model in memory forever.
	defaultKeepAliveMain = -1
	// defaultKeepAliveWorker unloads a worker model after 5 idle minutes.
	defaultKeepAliveWorker = 300
	// AutoContextCeiling caps automatic context-window raises from model metadata
	// so a local engine does not over-allocate KV cache when the user never chose
	// a window explicitly.
	AutoContextCeiling = 65536
)

// ApplyDetectedContextWindow raises cfg.ContextWindow toward detected (capped
// at AutoContextCeiling) when the user did not set an explicit window. It never
// lowers the window. It returns the previous and new values and whether it
// changed.
func ApplyDetectedContextWindow(cfg *Config, detected int) (previous, target int, changed bool) {
	if cfg == nil || detected <= 0 || cfg.ContextWindowExplicit {
		return 0, 0, false
	}
	target = detected
	if target > AutoContextCeiling {
		target = AutoContextCeiling
	}
	if target <= cfg.ContextWindow {
		return 0, 0, false
	}
	previous = cfg.ContextWindow
	cfg.ContextWindow = target
	return previous, target, true
}

type Config struct {
	OllamaHost   string
	Model        string
	UI           string
	SidecarModel string
	// ModelEndpoint overrides the host/endpoint for the main model (defaults to OllamaHost).
	ModelEndpoint string
	// ModelApiKey holds an optional API key for the main model endpoint.
	ModelApiKey string
	// ModelProvider explicitly specifies "ollama" or "openai" for the main model (auto-detected if unset).
	ModelProvider string
	// SidecarEndpoint overrides the host/endpoint for the sidecar model.
	SidecarEndpoint string
	// SidecarApiKey holds an optional API key for the sidecar endpoint.
	SidecarApiKey string
	// SidecarProvider explicitly specifies "ollama" or "openai" for the sidecar model (auto-detected if unset).
	SidecarProvider string
	// DecisionModel holds the optional decision model name (Ollama model with the "decision" capability).
	DecisionModel string
	// DecisionEndpoint holds the optional decision model endpoint URL.
	// When empty and DecisionModel is set, the main Ollama host is used.
	DecisionEndpoint string
	// DecisionAPIKey holds an optional bearer token for the decision endpoint.
	DecisionAPIKey string
	// LegacyJevstyle reports that removed JEVSTYLE_* config keys or env vars
	// were found during load; the caller surfaces a one-time warning.
	LegacyJevstyle bool
	// LegacyJevstyleFileKeys records distinct legacy JEVSTYLE_* keys found in ConfigFile.
	LegacyJevstyleFileKeys []string
	// LegacyJevstyleEnvVars records distinct legacy JEVSTYLE_* env vars found in the environment.
	LegacyJevstyleEnvVars []string
	ConfigFileExists      bool
	// SidecarDisabled, when true, turns off the sidecar until changed in config (SIDECAR_DISABLED / SIDECAR_ENABLED).
	SidecarDisabled bool
	// SidecarSkipSession skips the sidecar for this process only (--no-sidecar, /sidecar off); not persisted.
	SidecarSkipSession bool
	// AutoContinue keeps starting continuation turns while a finished turn
	// left durable work (pending TODOs, an active goal, a resume checkpoint).
	// It is session-only on purpose: /autocontinue toggles it, /save never
	// writes it, and a restart cannot silently resume an unattended loop.
	AutoContinue bool
	// MaxTokens caps one generated reply (num_predict / max_tokens). Zero, the
	// default, sends no cap at all so the provider's own limit applies: a
	// model can then write a large file in one call instead of being cut at
	// 8192 tokens mid-JSON. A positive value is sent verbatim.
	MaxTokens   int
	Temperature float64
	// ContextWindow is the window the harness budgets against. When it came from
	// the config file or a flag, ContextWindowExplicit is set and startup must
	// not replace it with the model's reported context.
	ContextWindow         int
	ContextWindowExplicit bool
	// KeepAliveMain is the Ollama keep_alive (idle seconds, may be -1) for the
	// main role: -1 pins the model forever, 0 omits the field so the provider
	// applies its own default, N > 0 unloads it after N idle seconds.
	// Default -1 so the main model stays hot.
	KeepAliveMain int
	// KeepAliveWorker is the keep_alive for every worker role (sidecar,
	// decision, embedding, vision). Default 300 so a worker does not pin
	// VRAM while the main model needs it.
	KeepAliveWorker int
	Prompt          string
	Goal            bool
	Interactive     bool
	YesMode         bool
	AssistedYes     bool
	Debug           bool
	Resume          bool
	NewSession      bool
	// Temporal runs an ephemeral session without persisting session history
	// or updating project session indexes on exit.
	Temporal bool
	// VirtualSandbox marks a /sandbox session: an irreversible temporary session
	// whose workspace lives in an ephemeral root and whose tools/commands cannot
	// see the host filesystem. Closing vibe discards everything.
	VirtualSandbox bool
	// VirtualRoot is the host path backing the ephemeral virtual workspace; it
	// is removed on exit. Empty outside a virtual sandbox session.
	VirtualRoot string
	// Snapshot stats for the one-way workspace copy made when /sandbox starts.
	VirtualSeedFiles   int
	VirtualSeedBytes   int64
	VirtualSeedWarning string
	// Isolated runs a folder-local session stored exclusively in <cwd>/.vibe-isolated.jsonl
	// rather than in the global state sessions directory.
	Isolated bool
	// Offline blocks external network tools and shell commands accessing the internet.
	Offline      bool
	SessionID    string
	ListSessions bool
	Cwd          string
	// ContextFiles holds user-provided guide files pinned as persistent
	// session instructions (repeatable --context flag). Contents are
	// injected into the system prompt and never compacted.
	ContextFiles []string
	// VisionAvailable reports whether the active model advertises vision
	// capability. VisionKnown is false when detection failed (e.g. Ollama
	// unreachable at startup); the agent then stays honest about trying.
	VisionAvailable bool
	VisionKnown     bool
	// VisionByModel caches vision support per endpoint-scoped model key so
	// /setmodel switches resolve without extra network calls (see capability_cache.go).
	VisionByModel map[string]bool
	// SidecarVisionAvailable/Known mirror the main vision flags for the
	// sidecar model. When the main model cannot see but the sidecar can,
	// attached images arrive as sidecar-generated descriptions.
	SidecarVisionAvailable bool
	SidecarVisionKnown     bool

	RAG      bool
	RAGPath  string
	RAGTopK  int
	RAGIndex string
	RAGMode  string
	// ContextEngine selects the experimental per-session context strategy
	// ("classic" default, "paged", "paged-pull", or "paged-hybrid"). It is
	// scoped to the session and never persisted into vibe-coder.env.
	ContextEngine string
	ShowHelp      bool
	ShowVer       bool
	ConfigDir     string
	ConfigFile    string
	StateDir      string
	SessionsDir   string
	PermFile      string
	HistoryFile   string
	// ChatTimeout caps one streaming chat call to Ollama (0 = use default, see EffectiveChatTimeout).
	ChatTimeout time.Duration
	// PermissionTimeout bounds how long a permission prompt waits for an answer
	// before the action is denied (see EffectivePermissionTimeout). Zero uses the
	// 3-minute default; a negative value disables the countdown.
	PermissionTimeout time.Duration
	// OllamaNoThink disables native thinking in /api/chat when false is sent (faster replies; quality trade-off).
	OllamaNoThink bool
	// OllamaThinkLevel selects the Ollama think value: "" (unset, default
	// thinking), "off", "on", "low", "medium", "high" or "max". An explicit
	// level wins over OllamaNoThink. Persisted via THINK with --save.
	OllamaThinkLevel string
	// ThinkingSupported/ThinkingKnown describe the active model's thinking
	// capability as advertised by Ollama Tags. Unknown until detection runs.
	ThinkingSupported bool
	ThinkingKnown     bool
	// ThinkingByModel caches thinking support per endpoint-scoped model key so
	// /setmodel and /think resolve without extra network calls.
	ThinkingByModel map[string]bool
	// ToolsSupported/ToolsKnown describe the active model's native function-
	// calling capability as advertised by Ollama Tags. Unknown until
	// detection runs; the agent sends native tools optimistically unless
	// the model is known-unsupported (the client also falls back per
	// session on a 400 tool error).
	ToolsSupported bool
	ToolsKnown     bool
	// ToolsByModel caches native tool support per endpoint-scoped model key so
	// /setmodel switches resolve without extra network calls.
	ToolsByModel map[string]bool
	// OllamaHideThink hides native and in-band thinking blocks in TUI (shows response without thinking section).
	OllamaHideThink bool
	// Soul is the user-authored persona prompt injected into the system
	// message. It shapes tone, attitude, and approach without overriding
	// safety rules or the tool protocol. Persisted as SOUL by /save.
	Soul string
	// Harness holds the agent-harness tunables (context budget, tool-result
	// retention, metrics). Precedence: defaults < config file < env.
	Harness HarnessConfig
	// LSP holds the language-server settings (enabled, server overrides,
	// automatic post-edit diagnostics, wait timeout). Precedence: defaults <
	// config file < env < CLI; see lsp.go.
	LSP LSPConfig
	// WebGuard holds the experimental web-content prompt-injection guard
	// settings applied to web tools. Precedence: defaults < config file < env
	// < CLI; see webguard.go.
	WebGuard WebGuardConfig
	// Sandbox holds OS-level shell execution isolation settings (macOS
	// Seatbelt, Linux bubblewrap). Precedence: defaults < config file < env
	// < CLI; see sandbox.go.
	Sandbox SandboxConfig
	// SkillsDirs lists extra directories scanned for Agent Skills
	// (<dir>/<skill-name>/SKILL.md). Sources: SKILLS_DIRS (file),
	// VIBE_CODER_SKILLS_DIRS (env), --skills-dirs (flag); a higher source
	// replaces a lower one. Entries are normalized in Load: leading ~
	// expanded, blanks trimmed, duplicates dropped, and relative entries
	// resolved against Cwd.
	SkillsDirs []string
	// Providers is the named provider registry. The default provider
	// "ollama" always exists; see provider.go.
	Providers map[string]Provider
	// RoleModels binds each role (main, sidecar, decision, embedding, vision)
	// to a provider and a model name; see provider.go.
	RoleModels map[Role]RoleModel
	// roleOverridden marks roles whose legacy flat fields were set by env or
	// CLI, so they win over config-file ROLE_* bindings.
	roleOverridden map[Role]bool
}

// HarnessConfig centralizes the agent-harness tunables so they can be set
// from the config file or the environment instead of being hardcoded.
type HarnessConfig struct {
	// KeepToolResults bounds how many recent tool results stay unmasked in
	// the transcript window (default 6; values <1 fall back to default).
	KeepToolResults int
	// ToolOutputMaxTokens caps a single tool result's token size
	// (default 0 = auto; negative values normalize to 0).
	ToolOutputMaxTokens int
	// CompactAtPercent is the context-window fill percentage that triggers
	// compaction (default 85, clamped to 50..95).
	CompactAtPercent int
	// MetricsDisabled turns off JSONL metrics recording (the in-memory
	// summary still updates).
	MetricsDisabled bool
}

const (
	defaultKeepToolResults  = 6
	defaultCompactAtPercent = 85
	minCompactAtPercent     = 50
	maxCompactAtPercent     = 95
)

// normalize clamps the harness tunables to their documented ranges.
func (h *HarnessConfig) normalize() {
	if h.KeepToolResults < 1 {
		h.KeepToolResults = defaultKeepToolResults
	}
	if h.ToolOutputMaxTokens < 0 {
		h.ToolOutputMaxTokens = 0
	}
	if h.CompactAtPercent < minCompactAtPercent {
		h.CompactAtPercent = minCompactAtPercent
	}
	if h.CompactAtPercent > maxCompactAtPercent {
		h.CompactAtPercent = maxCompactAtPercent
	}
}

func Load(args []string) (*Config, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("resolve cwd: %w", err)
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home dir: %w", err)
	}

	configDir, stateDir, err := resolveDirs(runtime.GOOS, homeDir, os.Getenv("LOCALAPPDATA"))
	if err != nil {
		return nil, err
	}

	cfg := defaultConfig(cwd, configDir, stateDir)

	configPath := envFirstNonEmpty("VIBE_CODER_CONFIG", "CONFIG")
	if configPath == "" {
		configPath = filepath.Join(cfg.ConfigDir, "vibe-coder.env")
	}
	cfg.ConfigFile = configPath
	exists, err := configFileExists(configPath)
	if err != nil {
		return nil, err
	}
	cfg.ConfigFileExists = exists
	if strings.TrimSpace(cfg.PermFile) == "" {
		cfg.PermFile = cfg.ConfigFile
	}

	if err := applyConfigFile(cfg, configPath); err != nil {
		return nil, err
	}

	cli, err := parseCLI(args)
	if err != nil {
		return nil, err
	}

	// The isolated mode is settled before the settings are read from the
	// folder, so the folder file stays at file level: the shared file is read
	// first, the folder file refines it, and the environment and the CLI still
	// win. It also keeps a run that stays in its folder from creating or
	// writing into the user-level config and state directories.
	if !cfg.Isolated && isolatedRequested(cli, cfg.Cwd) {
		cfg.Isolated = true
	}
	if cfg.Isolated {
		if err := cfg.EnterIsolatedLayout(); err != nil {
			return nil, err
		}
	}

	applyEnv(cfg)

	applyCLI(cfg, cli)
	// Every setting is clamped once every source has had its say: the CLI
	// reaches the harness tunables too, so nothing can bypass the documented
	// ranges by being typed on the command line.
	cfg.Harness.normalize()
	cfg.LSP.normalize()
	cfg.SkillsDirs = normalizeSkillsDirs(cfg.Cwd, cfg.SkillsDirs)

	cfg.reconcileRegistry()
	if strings.TrimSpace(cfg.RoleModels[RoleMain].Model) == "" {
		provider := NormalizeProviderName(cfg.RoleModels[RoleMain].Provider)
		if provider == "" {
			provider = DefaultProviderName
		}
		if err := cfg.SetRoleModel(RoleMain, provider, autoDetectModel()); err != nil {
			return nil, err
		}
	}
	if err := validateUIMode(cfg.UI); err != nil {
		return nil, err
	}
	if norm, ok := NormalizeUIMode(cfg.UI); ok {
		cfg.UI = norm
	}
	if norm, ok := llm.NormalizeThinkLevel(cfg.OllamaThinkLevel); !ok {
		return nil, fmt.Errorf("invalid think level %q: expected off|low|medium|high|max", cfg.OllamaThinkLevel)
	} else {
		cfg.OllamaThinkLevel = norm
	}

	if _, err := url.ParseRequestURI(cfg.OllamaHost); err != nil {
		return nil, fmt.Errorf("invalid ollama host %q: %w", cfg.OllamaHost, err)
	}

	// Isolated and temporal runs never touch the user-level directories: the
	// isolated one writes only inside its working directory, the temporal one
	// leaves no trace, so neither creates these directories.
	if !cfg.Isolated && !cfg.Temporal {
		if err := os.MkdirAll(cfg.ConfigDir, 0o755); err != nil {
			return nil, fmt.Errorf("create config dir: %w", err)
		}
		if err := os.MkdirAll(cfg.StateDir, 0o755); err != nil {
			return nil, fmt.Errorf("create state dir: %w", err)
		}
		if err := os.MkdirAll(cfg.SessionsDir, 0o755); err != nil {
			return nil, fmt.Errorf("create sessions dir: %w", err)
		}
	}

	return cfg, nil
}

func Usage(binName string) string {
	return fmt.Sprintf(`Usage:
  %[1]s [flags]

Flags:
  --version                 Print version and exit
  --help                    Show this help and exit
  --ui string               UI mode (cli|tui; default tui)
  --cli                     Classic CLI instead of the TUI
  -p, --prompt string       One-shot prompt
  --goal                    Run -p prompt in autonomous goal mode (unattended, continues across step caps)
  -I, --interactive         Interactive mode (with -p, keep chatting)
  -m, --model string        Model name
  --sidecar string          Sidecar model name
  --no-sidecar              Disable sidecar for this session only
  --decision-model string   Decision model name (Ollama model with the "decision" capability)
  --decision-endpoint string   Decision model endpoint URL (Ollama host or custom System One server)
  -y, --yes                 Enable yes mode
  --assisted-yes            Enable assisted execution mode with the decision model (auto-approve safe commands)
  --offline                 Enable offline mode (blocks network tools and external commands)
  --debug                   Enable debug logs
  -n, --new                 Start a new session (do not auto-resume previous session)
  -t, --temporal            Start a temporal session (discards session history on exit)
  -i, --isolated            Start an isolated session (stored only in the current directory)
  --resume                  Resume last session for this project
  --session-id string       Resume specific session id
  --list-sessions           List known sessions
  --endpoint string         Main model endpoint URL (Ollama or OpenAI-compatible /v1)
  --provider string         Main model provider: ollama|openai (auto-detected by default)
  --sidecar-endpoint string Sidecar model endpoint URL
  --sidecar-provider string Sidecar model provider: ollama|openai
  --ollama-host string      Ollama base URL
  --max-tokens int          Max generated tokens
  --temperature float       Sampling temperature
  --context-window int      Model context window
  --keep-alive-main int     Ollama keep_alive (idle seconds) for the main model: -1 pins forever, 0 provider default, N unload after N seconds (default -1)
  --keep-alive-worker int   Ollama keep_alive (idle seconds) for worker roles (sidecar, decision, embedding, vision) (default 300)
  --keep-tool-results int   Recent tool results kept unmasked in the transcript window (default 6)
  --tool-output-max-tokens int  Cap on a single tool result's token size (0 = auto)
  --compact-at-percent int  Context-window fill percentage that triggers compaction (default 85, clamped 50..95)
  --context-engine string   Context strategy for this session (classic|paged|paged-pull|paged-hybrid; experimental)
  --context string          Pin a .md/.txt guide file as persistent session instruction (repeatable)
  --skills-dirs string      Extra directories scanned for skills (path-list separated)
  --rag                     Enable RAG mode
  --rag-mode string         Codebase RAG mode (code); session memory values (context|chat|hybrid|rag|session) now alias to --context-engine paged-hybrid
  --rag-path string         RAG path
  --rag-topk int            RAG top-k chunks
  --rag-index string        Build/index RAG path and exit
  --no-think                Disable model thinking (faster replies)
  --webguard                Force the experimental web-content guard on for this run (default on)
  --no-webguard             Disable the experimental web-content guard for this run
  --sandbox <mode>          OS shell sandbox mode: auto|on|off (default auto)
  --no-sandbox              Disable OS shell sandboxing for this run
  --sandbox-write <paths>   Extra writable paths for sandboxed commands (path-list separated)
  --think <level>           Thinking effort: off|low|medium|high|max (default: model default)
  --hide-think              Hide Ollama thinking blocks in CLI output
  --show-think              Show Ollama thinking blocks in CLI output (overrides config/env)

Special directive:
  --save                    Persist model, sidecar, decision, host, hide-think, think to vibe-coder.env; with --no-sidecar also SIDECAR_DISABLED=true
`, binName)
}

// NormalizeSkillsDirs expands leading ~, resolves relative entries against
// cwd, trims blanks and drops duplicates while keeping the first
// occurrence. Exported so /skills set can reuse the same normalization.
func NormalizeSkillsDirs(cwd string, dirs []string) []string {
	return normalizeSkillsDirs(cwd, dirs)
}

// normalizeSkillsDirs expands leading ~, resolves relative entries against
// cwd, trims blanks and drops duplicates while keeping the first occurrence.
func normalizeSkillsDirs(cwd string, dirs []string) []string {
	home, _ := os.UserHomeDir()
	seen := map[string]struct{}{}
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if d == "~" || strings.HasPrefix(d, "~/") || strings.HasPrefix(d, `~\`) {
			if home != "" {
				d = filepath.Join(home, d[1:])
			}
		}
		if !filepath.IsAbs(d) && cwd != "" {
			d = filepath.Join(cwd, d)
		}
		d = filepath.Clean(d)
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	return out
}

func defaultConfig(cwd, configDir, stateDir string) *Config {
	return &Config{
		OllamaHost:    defaultOllamaHost,
		MaxTokens:     defaultMaxTokens,
		Temperature:   defaultTemperature,
		ContextWindow: defaultContextWindow,
		// The main model stays hot; worker roles unload after a short idle
		// window so they do not pin VRAM while the main model needs it.
		KeepAliveMain:   defaultKeepAliveMain,
		KeepAliveWorker: defaultKeepAliveWorker,
		UI:              "tui",
		Cwd:             cwd,
		ConfigDir:       configDir,
		StateDir:        stateDir,
		SessionsDir:     filepath.Join(stateDir, "sessions"),
		// PermFile is set in Load() to ConfigFile so permissions live in config.env.
		PermFile:    "",
		HistoryFile: filepath.Join(stateDir, "history.txt"),
		Harness: HarnessConfig{
			KeepToolResults:  defaultKeepToolResults,
			CompactAtPercent: defaultCompactAtPercent,
		},
		LSP: LSPConfig{
			Enabled:   defaultLSPEnabled,
			AfterEdit: true,
			TimeoutMS: defaultLSPTimeout,
		},
		WebGuard: WebGuardConfig{
			Enabled: defaultWebGuardEnabled,
		},
		Sandbox: SandboxConfig{
			Mode: defaultSandboxMode,
		},
		Providers: map[string]Provider{
			DefaultProviderName: {
				Name:     DefaultProviderName,
				Kind:     ProviderOllama,
				Endpoint: defaultOllamaHost,
			},
		},
		RoleModels: map[Role]RoleModel{},
	}
}

// KeepAliveFor returns the configured Ollama keep_alive (idle seconds, may be
// -1) for a role. The main role is pinned hot by default; every other role
// uses the worker value. It is nil-safe and returns 0 (provider default) when
// the config is nil.
func (c *Config) KeepAliveFor(role Role) int {
	if c == nil {
		return 0
	}
	if role == RoleMain {
		return c.KeepAliveMain
	}
	return c.KeepAliveWorker
}

func (c *Config) rawModelEndpoint() string {
	if c != nil && strings.TrimSpace(c.ModelEndpoint) != "" {
		return strings.TrimSpace(c.ModelEndpoint)
	}
	if c != nil && strings.TrimSpace(c.OllamaHost) != "" {
		return strings.TrimSpace(c.OllamaHost)
	}
	return defaultOllamaHost
}

func (c *Config) rawSidecarEndpoint() string {
	if c != nil && strings.TrimSpace(c.SidecarEndpoint) != "" {
		return strings.TrimSpace(c.SidecarEndpoint)
	}
	// The sidecar defaults to the Ollama host, not to the main model's
	// endpoint, because the main model may live on an OpenAI-compatible
	// provider while the sidecar stays on native Ollama.
	if c != nil && strings.TrimSpace(c.OllamaHost) != "" {
		return strings.TrimSpace(c.OllamaHost)
	}
	return defaultOllamaHost
}

// EffectiveModelEndpoint returns the resolved endpoint URL for the main model.
func (c *Config) EffectiveModelEndpoint() string {
	raw := c.rawModelEndpoint()
	if c != nil && !c.IsModelOpenAI() {
		return ollama.NormalizeURL(raw)
	}
	return raw
}

// EffectiveSidecarEndpoint returns the resolved endpoint URL for the sidecar model.
func (c *Config) EffectiveSidecarEndpoint() string {
	raw := c.rawSidecarEndpoint()
	if c != nil && !c.IsSidecarOpenAI() {
		return ollama.NormalizeURL(raw)
	}
	return raw
}

// IsModelOpenAI reports whether the main model endpoint uses the OpenAI-compatible protocol.
func (c *Config) IsModelOpenAI() bool {
	if c == nil {
		return false
	}
	p := strings.ToLower(strings.TrimSpace(c.ModelProvider))
	if p == "openai" || p == "openai-compatible" {
		return true
	}
	if p == "ollama" {
		return false
	}
	return IsOpenAIEndpoint(c.rawModelEndpoint())
}

// IsSidecarOpenAI reports whether the sidecar model endpoint uses the OpenAI-compatible protocol.
func (c *Config) IsSidecarOpenAI() bool {
	if c == nil {
		return false
	}
	p := strings.ToLower(strings.TrimSpace(c.SidecarProvider))
	if p == "openai" || p == "openai-compatible" {
		return true
	}
	if p == "ollama" {
		return false
	}
	return IsOpenAIEndpoint(c.rawSidecarEndpoint())
}

// SessionHistoryRAGEnabled reports whether a legacy session-history RAG flag
// (--rag-mode context|chat|hybrid|rag|session) was set. Legacy .mem.json recall
// is retired; PagedContextMode maps these values to vmem "hybrid".
func (c *Config) SessionHistoryRAGEnabled() bool {
	if c == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(c.RAGMode)) {
	case "context", "chat", "hybrid", "rag", "session":
		return true
	}
	return false
}

// PagedContextMode resolves the per-session paged context graph (vmem) engine
// setting. It returns (enabled, retrieval) where retrieval is "hybrid" or
// "pull" when enabled, and "" otherwise. Legacy --rag-mode context aliases to
// "hybrid" when ContextEngine is unset.
func (c *Config) PagedContextMode() (bool, string) {
	if c == nil {
		return false, ""
	}
	raw := strings.ToLower(strings.TrimSpace(c.ContextEngine))
	if raw == "" && c.SessionHistoryRAGEnabled() {
		return true, "hybrid"
	}
	switch raw {
	case "paged", "paged-hybrid", "hybrid", "on":
		return true, "hybrid"
	case "paged-pull", "pull":
		return true, "pull"
	default:
		return false, ""
	}
}

// IsOpenAIEndpoint reports whether an endpoint URL matches OpenAI-compatible (/v1) conventions.
func IsOpenAIEndpoint(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	trimmed := strings.TrimRight(strings.ToLower(raw), "/")
	if strings.HasSuffix(trimmed, "/v1") {
		return true
	}
	u, err := url.Parse(raw)
	if err == nil {
		p := strings.TrimRight(strings.ToLower(u.Path), "/")
		if strings.HasSuffix(p, "/v1") {
			return true
		}
	}
	return false
}
