package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/ollama"
)

const defaultChatRequestTimeout = 15 * time.Minute

// EffectiveChatTimeout returns the deadline used for a single Ollama /api/chat turn
// (main agent and SubAgent). When ChatTimeout is zero or unset, 15 minutes is used.
func (c *Config) EffectiveChatTimeout() time.Duration {
	if c != nil && c.ChatTimeout > 0 {
		return c.ChatTimeout
	}
	return defaultChatRequestTimeout
}

// defaultPermissionPromptTimeout is how long a permission prompt waits for the
// user before denying the action. A local model can work unattended for long
// stretches, and a prompt nobody answers is indistinguishable from a hung run.
const defaultPermissionPromptTimeout = 3 * time.Minute

// EffectivePermissionTimeout returns how long a permission prompt waits for an
// answer before the action is denied. An unset value means the 3-minute
// default; a negative value disables the countdown and waits forever.
func (c *Config) EffectivePermissionTimeout() time.Duration {
	if c == nil {
		return defaultPermissionPromptTimeout
	}
	if c.PermissionTimeout < 0 {
		return 0
	}
	if c.PermissionTimeout > 0 {
		return c.PermissionTimeout
	}
	return defaultPermissionPromptTimeout
}

// ParsePermissionTimeout parses a permission timeout in Go duration form. A
// bare number means seconds, so "90" and "90s" are the same setting. The words
// off/never/none disable the countdown, as do a zero or negative duration.
// It returns false when the value cannot be parsed, so the caller can keep the
// previous setting instead of silently dropping it.
func ParsePermissionTimeout(v string) (time.Duration, bool) {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" {
		return 0, false
	}
	switch s {
	case "off", "never", "none", "false":
		return -1, true
	}
	if secs, err := strconv.Atoi(s); err == nil {
		if secs <= 0 {
			return -1, true
		}
		return time.Duration(secs) * time.Second, true
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return 0, false
	}
	if parsed <= 0 {
		return -1, true
	}
	return parsed, true
}

// FormatPermissionTimeout renders a positive timeout the way the setting is
// written: whole minutes as "3m", whole seconds as "45s", otherwise the Go
// duration form. Non-positive values render as "off".
func FormatPermissionTimeout(d time.Duration) string {
	switch {
	case d <= 0:
		return "off"
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d%time.Second == 0:
		return fmt.Sprintf("%ds", int(d/time.Second))
	default:
		return d.String()
	}
}

// formatPermissionTimeoutSetting encodes the timeout for the config file. An
// unset value stays empty so /save does not write a key the user never chose.
func formatPermissionTimeoutSetting(d time.Duration) string {
	if d == 0 {
		return ""
	}
	return FormatPermissionTimeout(d)
}

func applyEnv(cfg *Config) {
	if v := strings.TrimSpace(os.Getenv("OLLAMA_HOST")); v != "" {
		cfg.OllamaHost = v
	}
	if v := strings.TrimSpace(os.Getenv("OLLAMA_API_KEY")); v != "" {
		p := cfg.ensureProviderMap()[DefaultProviderName]
		p.Name = DefaultProviderName
		p.APIKey = v
		cfg.Providers[DefaultProviderName] = p
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_MODEL_ENDPOINT", "VIBE_CODER_ENDPOINT", "MODEL_ENDPOINT", "ENDPOINT")); v != "" {
		cfg.ModelEndpoint = v
		cfg.markRoleOverride(RoleMain)
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_MODEL_API_KEY", "MODEL_API_KEY", "OPENAI_API_KEY")); v != "" {
		cfg.ModelApiKey = v
		cfg.markRoleOverride(RoleMain)
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_MODEL_PROVIDER", "MODEL_PROVIDER", "PROVIDER")); v != "" {
		cfg.ModelProvider = v
		cfg.markRoleOverride(RoleMain)
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_SIDECAR_ENDPOINT", "SIDECAR_ENDPOINT")); v != "" {
		cfg.SidecarEndpoint = v
		cfg.markRoleOverride(RoleSidecar)
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_SIDECAR_API_KEY", "SIDECAR_API_KEY")); v != "" {
		cfg.SidecarApiKey = v
		cfg.markRoleOverride(RoleSidecar)
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_SIDECAR_PROVIDER", "SIDECAR_PROVIDER")); v != "" {
		cfg.SidecarProvider = v
		cfg.markRoleOverride(RoleSidecar)
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_MODEL", "VIBEGO_MODEL")); v != "" {
		cfg.Model = v
		cfg.markRoleOverride(RoleMain)
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_UI", "VIBEGO_UI")); v != "" {
		cfg.UI = v
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_SIDECAR_MODEL", "VIBEGO_SIDECAR_MODEL")); v != "" {
		cfg.SidecarModel = v
		cfg.markRoleOverride(RoleSidecar)
	}
	for _, key := range []string{
		"VIBE_CODER_JEVSTYLE_MODEL", "VIBEGO_JEVSTYLE_MODEL", "VIBE_JEVSTYLE_MODEL", "JEVSTYLE_MODEL",
		"VIBE_CODER_JEVSTYLE_V3_ENDPOINT", "VIBEGO_JEVSTYLE_V3_ENDPOINT", "JEVSTYLE_V3_ENDPOINT",
	} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			cfg.LegacyJevstyle = true
			cfg.LegacyJevstyleEnvVars = appendUnique(cfg.LegacyJevstyleEnvVars, key)
		}
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_DECISION_MODEL", "DECISION_MODEL")); v != "" {
		cfg.DecisionModel = v
		cfg.markRoleOverride(RoleDecision)
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_DECISION_ENDPOINT", "DECISION_ENDPOINT")); v != "" {
		cfg.DecisionEndpoint = v
		cfg.markRoleOverride(RoleDecision)
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_DECISION_API_KEY", "DECISION_API_KEY")); v != "" {
		cfg.DecisionAPIKey = v
		cfg.markRoleOverride(RoleDecision)
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_ASSISTED_YES", "VIBEGO_ASSISTED_YES", "ASSISTED_YES")); v != "" {
		if b, ok := parseBoolish(v); ok {
			cfg.AssistedYes = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_SIDECAR_DISABLED")); v != "" {
		if b, ok := parseBoolish(v); ok {
			cfg.SidecarDisabled = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_SIDECAR_ENABLED")); v != "" {
		if b, ok := parseBoolish(v); ok {
			cfg.SidecarDisabled = !b
		}
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_DEBUG", "VIBEGO_DEBUG")); v != "" {
		if parsed, err := strconv.ParseBool(v); err == nil {
			cfg.Debug = parsed
		}
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_TEMPORAL", "VIBEGO_TEMPORAL", "TEMPORAL")); v != "" {
		if b, ok := parseBoolish(v); ok {
			cfg.Temporal = b
		}
	}
	if b, ok := isolatedEnv(); ok {
		cfg.Isolated = b
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_CHAT_TIMEOUT")); v != "" {
		if parsed, err := time.ParseDuration(v); err == nil && parsed > 0 {
			cfg.ChatTimeout = parsed
		}
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_USER_TIMEOUT", "VIBE_CODER_PERMISSION_TIMEOUT")); v != "" {
		// VIBE_USER_TIMEOUT is the name: the budget covers every prompt that
		// waits on the user, not just permissions. The old name still works so
		// an existing shell or env file does not silently lose its setting.
		if parsed, ok := ParsePermissionTimeout(v); ok {
			cfg.PermissionTimeout = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_NO_THINK")); v != "" {
		if b, ok := parseBoolish(v); ok && b {
			cfg.OllamaNoThink = true
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_THINK")); v != "" {
		if norm, ok := ollama.NormalizeThinkLevel(v); ok && norm != "" {
			cfg.OllamaThinkLevel = norm
		}
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_HIDE_THINK", "VIBE_CODER_HIDE_THINKING")); v != "" {
		if b, ok := parseBoolish(v); ok {
			cfg.OllamaHideThink = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_SOUL")); v != "" {
		cfg.Soul = TruncateSoul(CleanSoul(v))
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_CONTEXT")); v != "" {
		cfg.ContextFiles = append(cfg.ContextFiles, splitPathList(v)...)
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_SKILLS_DIRS")); v != "" {
		cfg.SkillsDirs = splitPathList(v)
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_KEEP_TOOL_RESULTS")); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			cfg.Harness.KeepToolResults = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_TOOL_OUTPUT_MAX_TOKENS")); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			cfg.Harness.ToolOutputMaxTokens = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_COMPACT_AT_PERCENT")); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			cfg.Harness.CompactAtPercent = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_KEEP_ALIVE_MAIN")); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			cfg.KeepAliveMain = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_KEEP_ALIVE_WORKER")); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			cfg.KeepAliveWorker = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_METRICS_DISABLED")); v != "" {
		if b, ok := parseBoolish(v); ok {
			cfg.Harness.MetricsDisabled = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_LSP_ENABLED")); v != "" {
		cfg.LSP.Enabled = v
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_LSP_SERVERS")); v != "" {
		cfg.LSP.Servers = parseLSPServers(v)
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_LSP_AFTER_EDIT")); v != "" {
		if b, ok := parseBoolish(v); ok {
			cfg.LSP.AfterEdit = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_LSP_TIMEOUT_MS")); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			cfg.LSP.TimeoutMS = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_WEBGUARD_ENABLED")); v != "" {
		if b, ok := parseBoolish(v); ok {
			cfg.WebGuard.Enabled = b
		}
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_SANDBOX", "SANDBOX")); v != "" {
		if mode, err := parseSandboxMode(v, "VIBE_CODER_SANDBOX"); err == nil {
			cfg.Sandbox.Mode = mode
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBE_CODER_SANDBOX_WRITE_PATHS")); v != "" {
		cfg.Sandbox.WritePaths = normalizeSkillsDirs(cfg.Cwd, splitPathList(v))
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CODER_RAG_MODE", "RAG_MODE")); v != "" {
		cfg.RAGMode = v
	}
	if v := strings.TrimSpace(envFirstNonEmpty("VIBE_CONTEXT_ENGINE", "VIBE_CODER_CONTEXT_ENGINE")); v != "" {
		cfg.ContextEngine = v
	}
}

// splitPathList splits an env/config path list on the OS path-list
// separator, dropping empty entries.
func splitPathList(v string) []string {
	parts := strings.Split(v, string(os.PathListSeparator))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// parseBoolish parses common truthy/falsey strings for env/config keys.
func parseBoolish(s string) (value bool, ok bool) {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "1", "true", "yes", "y", "on":
		return true, true
	case "0", "false", "no", "n", "off":
		return false, true
	default:
		return false, false
	}
}
