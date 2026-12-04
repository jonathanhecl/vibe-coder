package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResolveDirs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		goos         string
		home         string
		localAppData string
		wantConfig   string
		wantState    string
		wantErr      bool
	}{
		{
			name:         "windows uses local app data",
			goos:         "windows",
			localAppData: `C:\Users\test\AppData\Local`,
			wantConfig:   filepath.Join(`C:\Users\test\AppData\Local`, "vibe-coder"),
			wantState:    filepath.Join(`C:\Users\test\AppData\Local`, "vibe-coder"),
		},
		{
			name:       "linux uses xdg-like defaults",
			goos:       "linux",
			home:       "/home/tester",
			wantConfig: filepath.Join("/home/tester", ".config", "vibe-coder"),
			wantState:  filepath.Join("/home/tester", ".local", "state", "vibe-coder"),
		},
		{
			name:    "windows without local app data fails",
			goos:    "windows",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gotConfig, gotState, err := resolveDirs(tc.goos, tc.home, tc.localAppData)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotConfig != tc.wantConfig {
				t.Fatalf("config dir mismatch: got %q want %q", gotConfig, tc.wantConfig)
			}
			if gotState != tc.wantState {
				t.Fatalf("state dir mismatch: got %q want %q", gotState, tc.wantState)
			}
		})
	}
}

func TestLoadPrecedenceAndDirs(t *testing.T) {
	tmp := t.TempDir()
	localAppData := filepath.Join(tmp, "localapp")
	configFile := filepath.Join(tmp, "custom.env")

	content := strings.Join([]string{
		`MODEL="file-model"`,
		`OLLAMA_HOST="http://file-host:11434"`,
		`MAX_TOKENS="1024"`,
		`TEMPERATURE="0.2"`,
		`CONTEXT_WINDOW="2048"`,
	}, "\n")
	if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}

	t.Setenv("LOCALAPPDATA", localAppData)
	t.Setenv("VIBE_CODER_CONFIG", configFile)
	t.Setenv("OLLAMA_HOST", "http://env-host:11434")
	t.Setenv("VIBE_CODER_MODEL", "env-model")
	t.Setenv("VIBE_CODER_SIDECAR_MODEL", "env-sidecar")
	t.Setenv("VIBE_CODER_DEBUG", "true")

	cfg, err := Load([]string{
		"--interactive",
		"--ollama-host", "http://cli-host:11434",
		"-m", "cli-model",
		"--max-tokens", "4096",
		"--temperature", "0.4",
		"--context-window", "8192",
		"--sidecar", "cli-sidecar",
		"-y",
		"--session-id", "abc123",
	})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if cfg.OllamaHost != "http://cli-host:11434" {
		t.Fatalf("expected CLI ollama host, got %q", cfg.OllamaHost)
	}
	if cfg.Model != "cli-model" {
		t.Fatalf("expected CLI model, got %q", cfg.Model)
	}
	if cfg.SidecarModel != "cli-sidecar" {
		t.Fatalf("expected CLI sidecar model, got %q", cfg.SidecarModel)
	}
	if cfg.MaxTokens != 4096 {
		t.Fatalf("expected CLI max tokens, got %d", cfg.MaxTokens)
	}
	if cfg.Temperature != 0.4 {
		t.Fatalf("expected CLI temperature, got %v", cfg.Temperature)
	}
	if cfg.ContextWindow != 8192 {
		t.Fatalf("expected CLI context window, got %d", cfg.ContextWindow)
	}
	if !cfg.YesMode {
		t.Fatal("expected yes mode true from CLI")
	}
	if cfg.SessionID != "abc123" {
		t.Fatalf("expected session id from CLI, got %q", cfg.SessionID)
	}
	if !cfg.Interactive {
		t.Fatal("expected interactive true from CLI")
	}
	if !cfg.ConfigFileExists {
		t.Fatal("expected config file to be marked as existing")
	}
	if !cfg.Debug {
		t.Fatal("expected debug true from env")
	}

	if _, err := os.Stat(cfg.ConfigDir); err != nil {
		t.Fatalf("config dir not created: %v", err)
	}
	if _, err := os.Stat(cfg.StateDir); err != nil {
		t.Fatalf("state dir not created: %v", err)
	}
	if _, err := os.Stat(cfg.SessionsDir); err != nil {
		t.Fatalf("sessions dir not created: %v", err)
	}
}

func TestAutoDetectModelWhenEmpty(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("VIBE_CODER_CONFIG", filepath.Join(tmp, "nonexistent.env"))
	t.Setenv("VIBE_CODER_MODEL", "")
	t.Setenv("VIBEGO_MODEL", "")
	t.Setenv("VIBE_CODER_RAM_GB", "32")

	cfg, err := Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Model != "qwen3.5:9b" {
		t.Fatalf("unexpected auto model: %q", cfg.Model)
	}
}

func TestLoadHelpAndVersionFlags(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	cfg, err := Load([]string{"--help", "--version"})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.ShowHelp {
		t.Fatal("expected show help to be true")
	}
	if !cfg.ShowVer {
		t.Fatal("expected show version to be true")
	}
}

func TestLoadInteractiveFlagOrderWithPrompt(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	first, err := Load([]string{"-I", "-p", "hello"})
	if err != nil {
		t.Fatalf("load config (-i then -p): %v", err)
	}
	if !first.Interactive {
		t.Fatal("expected interactive=true when -I appears before -p")
	}
	if first.Prompt != "hello" {
		t.Fatalf("expected prompt=hello, got %q", first.Prompt)
	}

	second, err := Load([]string{"-p", "hello", "-I"})
	if err != nil {
		t.Fatalf("load config (-p then -i): %v", err)
	}
	if !second.Interactive {
		t.Fatal("expected interactive=true when -I appears after -p")
	}
	if second.Prompt != "hello" {
		t.Fatalf("expected prompt=hello, got %q", second.Prompt)
	}
}

func TestLoadConfigFileExistsFalseWhenMissing(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "missing.env")
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("VIBE_CODER_CONFIG", cfgPath)

	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.ConfigFileExists {
		t.Fatalf("expected ConfigFileExists=false for %s", cfgPath)
	}
}

func TestSaveModelSettingsPreservesOtherConfig(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "vibe-coder.env")
	initial := strings.Join([]string{
		"# keep this comment",
		"MAX_TOKENS=2048",
		"MODEL=old-model",
		"SIDECAR_MODEL=old-sidecar",
		"OLLAMA_HOST=http://localhost:11434",
		"",
	}, "\n")
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial config: %v", err)
	}

	cfg := &Config{
		ConfigDir:    tmp,
		ConfigFile:   cfgPath,
		Model:        "qwen3.5:9b",
		SidecarModel: "qwen3.5:4b",
		OllamaHost:   "http://192.168.1.50:11434",
	}
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatalf("save model settings: %v", err)
	}

	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	saved := string(data)
	for _, want := range []string{
		"# keep this comment",
		"MAX_TOKENS=2048",
		"ROLE_MAIN_MODEL=qwen3.5:9b",
		"ROLE_SIDECAR_MODEL=qwen3.5:4b",
		"PROVIDER_OLLAMA_ENDPOINT=http://192.168.1.50:11434",
	} {
		if !strings.Contains(saved, want) {
			t.Fatalf("saved config missing %q:\n%s", want, saved)
		}
	}
	if strings.Contains(saved, "SIDECAR_DISABLED") {
		t.Fatalf("did not expect SIDECAR_DISABLED when SidecarDisabled is false:\n%s", saved)
	}
}

func TestSaveModelSettingsSidecarDisabled(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "vibe-coder.env")
	if err := os.WriteFile(cfgPath, []byte("MODEL=a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{
		ConfigDir:       tmp,
		ConfigFile:      cfgPath,
		Model:           "a",
		SidecarModel:    "s",
		OllamaHost:      "http://localhost:11434",
		SidecarDisabled: true,
	}
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(data), "SIDECAR_DISABLED=true") {
		t.Fatalf("expected SIDECAR_DISABLED=true, got:\n%s", string(data))
	}
	cfg.SidecarDisabled = false
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(cfgPath)
	if strings.Contains(string(data), "SIDECAR_DISABLED") {
		t.Fatalf("expected SIDECAR_DISABLED removed, got:\n%s", string(data))
	}
}

func TestEffectiveChatTimeout(t *testing.T) {
	t.Parallel()
	if d := (&Config{}).EffectiveChatTimeout(); d != 15*time.Minute {
		t.Fatalf("default: got %v want 15m", d)
	}
	if d := (&Config{ChatTimeout: 30 * time.Second}).EffectiveChatTimeout(); d != 30*time.Second {
		t.Fatalf("custom: got %v", d)
	}
}

func TestLoadChatTimeoutFromEnv(t *testing.T) {
	tmp := t.TempDir()
	localAppData := filepath.Join(tmp, "localapp")
	t.Setenv("LOCALAPPDATA", localAppData)
	t.Setenv("VIBE_CODER_CHAT_TIMEOUT", "45s")
	cfg, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ChatTimeout != 45*time.Second {
		t.Fatalf("ChatTimeout: got %v", cfg.ChatTimeout)
	}
	if cfg.EffectiveChatTimeout() != 45*time.Second {
		t.Fatalf("EffectiveChatTimeout: got %v", cfg.EffectiveChatTimeout())
	}
}

func TestLoadNoThinkFromEnvAndCLI(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "localapp"))
	t.Setenv("VIBE_CODER_NO_THINK", "true")
	cfg, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OllamaNoThink {
		t.Fatal("expected OllamaNoThink from env")
	}
	t.Setenv("VIBE_CODER_NO_THINK", "")
	cfg2, err := Load([]string{"--no-think"})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg2.OllamaNoThink {
		t.Fatal("expected OllamaNoThink from CLI")
	}
}

func TestLoadUIModePrecedence(t *testing.T) {
	tmp := t.TempDir()
	configFile := filepath.Join(tmp, "vibe-coder.env")
	if err := os.WriteFile(configFile, []byte("UI=plain\n"), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}

	t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "localapp"))
	t.Setenv("VIBE_CODER_CONFIG", configFile)
	t.Setenv("VIBE_CODER_UI", "tui")

	fromEnv, err := Load(nil)
	if err != nil {
		t.Fatalf("load config from env: %v", err)
	}
	if fromEnv.UI != "tui" {
		t.Fatalf("expected env UI override, got %q", fromEnv.UI)
	}

	fromCLI, err := Load([]string{"--ui", "plain"})
	if err != nil {
		t.Fatalf("load config from cli: %v", err)
	}
	if fromCLI.UI != "plain" {
		t.Fatalf("expected cli UI override, got %q", fromCLI.UI)
	}

	// -cli wins over the configured mode so the classic prompt is one flag away
	// even when the config (or the env) asks for the TUI.
	fromFlag, err := Load([]string{"-cli"})
	if err != nil {
		t.Fatalf("load config from -cli: %v", err)
	}
	if fromFlag.UI != "plain" {
		t.Fatalf("-cli: got %q, want plain", fromFlag.UI)
	}
}

// The hybrid TUI is the default mode: a config with no UI line gets it.
func TestLoadUIModeDefaultsToTUI(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("VIBE_CODER_CONFIG", filepath.Join(tmp, "vibe-coder.env"))
	t.Setenv("VIBE_CODER_UI", "")

	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.UI != "tui" {
		t.Fatalf("default UI = %q, want tui", cfg.UI)
	}
}

func TestLoadInvalidUIMode(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	_, err := Load([]string{"--ui", "neon"})
	if err == nil {
		t.Fatal("expected invalid UI mode error")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "invalid ui mode") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestLoadLongFlagAliases(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	cfg, err := Load([]string{"--prompt", "hello world", "--yes"})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Prompt != "hello world" {
		t.Fatalf("expected Prompt='hello world', got %q", cfg.Prompt)
	}
	if !cfg.YesMode {
		t.Fatal("expected YesMode=true")
	}
}

func TestLoadHideThinkFromEnvAndCLI(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "localapp"))
	t.Setenv("VIBE_CODER_HIDE_THINK", "true")
	cfg, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OllamaHideThink {
		t.Fatal("expected OllamaHideThink from env HIDE_THINK")
	}

	t.Setenv("VIBE_CODER_HIDE_THINK", "")
	t.Setenv("VIBE_CODER_HIDE_THINKING", "true")
	cfg2, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg2.OllamaHideThink {
		t.Fatal("expected OllamaHideThink from env HIDE_THINKING")
	}

	t.Setenv("VIBE_CODER_HIDE_THINKING", "")
	cfg3, err := Load([]string{"--hide-think"})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg3.OllamaHideThink {
		t.Fatal("expected OllamaHideThink from CLI")
	}

	t.Setenv("VIBE_CODER_HIDE_THINK", "true")
	cfg4, err := Load([]string{"--show-think"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg4.OllamaHideThink {
		t.Fatal("expected --show-think to override env HIDE_THINK")
	}

	if _, err := Load([]string{"--hide-think", "--show-think"}); err == nil {
		t.Fatal("expected error for conflicting --hide-think and --show-think")
	}
}

func TestSaveModelSettingsHideThink(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "vibe-coder.env")
	if err := os.WriteFile(cfgPath, []byte("MODEL=a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{
		ConfigDir:       tmp,
		ConfigFile:      cfgPath,
		Model:           "a",
		SidecarModel:    "s",
		OllamaHost:      "http://localhost:11434",
		OllamaHideThink: true,
	}
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(data), "HIDE_THINK=true") {
		t.Fatalf("expected HIDE_THINK=true, got:\n%s", string(data))
	}
	cfg.OllamaHideThink = false
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(cfgPath)
	if !strings.Contains(string(data), "HIDE_THINK=false") {
		t.Fatalf("expected HIDE_THINK=false, got:\n%s", string(data))
	}
}

func TestDecisionConfig(t *testing.T) {
	tmp := t.TempDir()
	configFile := filepath.Join(tmp, "vibe-coder.env")

	// 1. File loading
	if err := os.WriteFile(configFile, []byte("DECISION_MODEL=file-decision\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("VIBE_CODER_CONFIG", configFile)
	t.Setenv("OLLAMA_HOST", "http://localhost:11434")

	cfg, err := Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.DecisionModel != "file-decision" {
		t.Fatalf("expected file-decision, got %q", cfg.DecisionModel)
	}

	// 2. Env override
	t.Setenv("VIBE_CODER_DECISION_MODEL", "env-decision")
	cfg, err = Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.DecisionModel != "env-decision" {
		t.Fatalf("expected env-decision, got %q", cfg.DecisionModel)
	}

	// 3. CLI override (--decision-model)
	cfg, err = Load([]string{"--decision-model", "cli-decision"})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.DecisionModel != "cli-decision" {
		t.Fatalf("expected cli-decision, got %q", cfg.DecisionModel)
	}
}

func TestDecisionEndpointConfig(t *testing.T) {
	tmp := t.TempDir()
	configFile := filepath.Join(tmp, "vibe-coder.env")
	if err := os.WriteFile(configFile, []byte("DECISION_ENDPOINT=http://file:8765\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIBE_CODER_CONFIG", configFile)
	t.Setenv("VIBE_CODER_DECISION_ENDPOINT", "http://env:8765")

	cfg, err := Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.DecisionEndpoint != "http://env:8765" {
		t.Fatalf("expected env endpoint, got %q", cfg.DecisionEndpoint)
	}
	if cfg.DecisionEffectiveEndpoint() != "http://env:8765" {
		t.Fatalf("expected effective endpoint env, got %q", cfg.DecisionEffectiveEndpoint())
	}

	cfg, err = Load([]string{"--decision-endpoint", "http://cli:8765"})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.DecisionEndpoint != "http://cli:8765" {
		t.Fatalf("expected cli endpoint, got %q", cfg.DecisionEndpoint)
	}
	if !cfg.DecisionInUse() {
		t.Fatal("expected DecisionInUse true")
	}
}

func TestDecisionEffectiveEndpointFallsBackToOllama(t *testing.T) {
	cfg := &Config{OllamaHost: "localhost:11434", DecisionModel: "tev1:0.8b"}
	if got := cfg.DecisionEffectiveEndpoint(); got != "http://localhost:11434" {
		t.Fatalf("expected Ollama fallback endpoint, got %q", got)
	}
}

func TestLegacyJevstyleWarning(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("LOCALAPPDATA", tmp)
	configFile := filepath.Join(tmp, "vibe-coder.env")
	if err := os.WriteFile(configFile, []byte("JEVSTYLE_V3_ENDPOINT=http://legacy:8765\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIBE_CODER_CONFIG", configFile)

	cfg, err := Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.LegacyJevstyle {
		t.Fatal("expected LegacyJevstyle flag for legacy file key")
	}
	if len(cfg.LegacyJevstyleFileKeys) != 1 || cfg.LegacyJevstyleFileKeys[0] != "JEVSTYLE_V3_ENDPOINT" {
		t.Fatalf("expected LegacyJevstyleFileKeys [JEVSTYLE_V3_ENDPOINT], got %v", cfg.LegacyJevstyleFileKeys)
	}
	if cfg.DecisionEndpoint != "" {
		t.Fatalf("legacy key must not be mapped, got %q", cfg.DecisionEndpoint)
	}

	t.Setenv("JEVSTYLE_MODEL", "legacy-env")
	cfg, err = Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.LegacyJevstyle {
		t.Fatal("expected LegacyJevstyle flag for legacy env var")
	}
	if len(cfg.LegacyJevstyleEnvVars) != 1 || cfg.LegacyJevstyleEnvVars[0] != "JEVSTYLE_MODEL" {
		t.Fatalf("expected LegacyJevstyleEnvVars [JEVSTYLE_MODEL], got %v", cfg.LegacyJevstyleEnvVars)
	}
	if cfg.DecisionModel != "" {
		t.Fatalf("legacy env must not be mapped, got %q", cfg.DecisionModel)
	}
}

func TestSaveModelSettingsDecision(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "vibe-coder.env")
	if err := os.WriteFile(cfgPath, []byte("MODEL=main-model\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := &Config{
		ConfigDir:     tmp,
		ConfigFile:    cfgPath,
		Model:         "main-model",
		DecisionModel: "decision-model-v1",
		OllamaHost:    "http://localhost:11434",
	}
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "ROLE_DECISION_MODEL=decision-model-v1") {
		t.Fatalf("expected ROLE_DECISION_MODEL=decision-model-v1, got:\n%s", string(data))
	}

	// When cleared, the decision role should be removed
	cfg.DecisionModel = ""
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "ROLE_DECISION_MODEL") {
		t.Fatalf("expected ROLE_DECISION_MODEL removed, got:\n%s", string(data))
	}
}

func TestTemporalConfigPrecedence(t *testing.T) {
	// 1. Default is false
	cfg, err := Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Temporal {
		t.Fatal("expected Temporal to be false by default")
	}

	// 2. Env var VIBE_CODER_TEMPORAL=true
	t.Setenv("VIBE_CODER_TEMPORAL", "1")
	cfg, err = Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.Temporal {
		t.Fatal("expected Temporal to be true from VIBE_CODER_TEMPORAL")
	}

	// 3. CLI override --temporal=false
	cfg, err = Load([]string{"--temporal=false"})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Temporal {
		t.Fatal("expected Temporal to be false when overridden by CLI")
	}

	// 4. CLI flags: --temporal, --temp, -t
	for _, flag := range []string{"--temporal", "--temp", "-t"} {
		cfg, err = Load([]string{flag})
		if err != nil {
			t.Fatalf("load config with %s: %v", flag, err)
		}
		if !cfg.Temporal {
			t.Fatalf("expected Temporal to be true for flag %s", flag)
		}
		if !cfg.NewSession {
			t.Fatalf("expected NewSession to be true when Temporal is true (flag %s)", flag)
		}
	}
}

func TestIsolatedConfigPrecedence(t *testing.T) {
	// 1. Default is false
	cfg, err := Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Isolated {
		t.Fatal("expected Isolated to be false by default")
	}

	// 2. Env var VIBE_CODER_ISOLATED=true
	t.Setenv("VIBE_CODER_ISOLATED", "1")
	cfg, err = Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.Isolated {
		t.Fatal("expected Isolated to be true from VIBE_CODER_ISOLATED")
	}

	// 3. CLI override --isolated=false
	cfg, err = Load([]string{"--isolated=false"})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Isolated {
		t.Fatal("expected Isolated to be false when overridden by CLI")
	}

	// 4. CLI flags: --isolated, --isolate
	for _, flag := range []string{"--isolated", "--isolate", "-i"} {
		cfg, err = Load([]string{flag})
		if err != nil {
			t.Fatalf("load config with %s: %v", flag, err)
		}
		if !cfg.Isolated {
			t.Fatalf("expected Isolated to be true for flag %s", flag)
		}
	}

	// 5. Config file ISOLATED=true
	tmp := t.TempDir()
	envPath := filepath.Join(tmp, "vibe-coder.env")
	if err := os.WriteFile(envPath, []byte("ISOLATED=true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIBE_CODER_ISOLATED", "")
	t.Setenv("VIBE_CODER_CONFIG", envPath)
	cfg, err = Load([]string{})
	if err != nil {
		t.Fatalf("load config with custom file: %v", err)
	}
	if !cfg.Isolated {
		t.Fatal("expected Isolated to be true from config file")
	}
}

func TestIsOpenAIEndpoint(t *testing.T) {
	tests := []struct {
		url  string
		want bool
	}{
		{"http://127.0.0.1:8080/v1", true},
		{"http://127.0.0.1:8080/v1/", true},
		{"https://api.openai.com/v1", true},
		{"http://localhost:11434", false},
		{"http://localhost:11434/api", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsOpenAIEndpoint(tt.url); got != tt.want {
			t.Errorf("IsOpenAIEndpoint(%q) = %t, want %t", tt.url, got, tt.want)
		}
	}
}

func TestEndpointAndProviderPrecedence(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("VIBE_CODER_CONFIG", filepath.Join(tmp, "nonexistent.env"))
	t.Setenv("OLLAMA_HOST", "")
	t.Setenv("MODEL_ENDPOINT", "")
	t.Setenv("SIDECAR_ENDPOINT", "")

	// 1. Defaults
	cfg, err := Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.EffectiveModelEndpoint() != "http://localhost:11434" {
		t.Errorf("expected default ollama host, got %q", cfg.EffectiveModelEndpoint())
	}
	if cfg.IsModelOpenAI() {
		t.Errorf("expected default not to be OpenAI")
	}

	// 2. Env variable
	t.Setenv("MODEL_ENDPOINT", "http://127.0.0.1:8080/v1")
	cfg, err = Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.EffectiveModelEndpoint() != "http://127.0.0.1:8080/v1" {
		t.Errorf("expected env endpoint, got %q", cfg.EffectiveModelEndpoint())
	}
	if !cfg.IsModelOpenAI() {
		t.Errorf("expected auto-detected OpenAI endpoint")
	}

	// 2b. When main is OpenAI and no explicit sidecar endpoint is set, the
	// sidecar must fall back to the Ollama host instead of the main endpoint.
	t.Setenv("MODEL_ENDPOINT", "http://127.0.0.1:8080/v1")
	t.Setenv("OLLAMA_HOST", "http://side-ollama:11434")
	cfg, err = Load([]string{})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.EffectiveModelEndpoint() != "http://127.0.0.1:8080/v1" {
		t.Errorf("expected env endpoint, got %q", cfg.EffectiveModelEndpoint())
	}
	if cfg.EffectiveSidecarEndpoint() != "http://side-ollama:11434" {
		t.Errorf("expected sidecar to fall back to Ollama host, got %q", cfg.EffectiveSidecarEndpoint())
	}
	if cfg.IsSidecarOpenAI() {
		t.Errorf("expected sidecar endpoint not to be OpenAI")
	}

	// 3. CLI override
	cfg, err = Load([]string{"--endpoint", "http://my-host:9000/v1", "--sidecar-endpoint", "http://side-host:11434"})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.EffectiveModelEndpoint() != "http://my-host:9000/v1" {
		t.Errorf("expected CLI endpoint, got %q", cfg.EffectiveModelEndpoint())
	}
	if !cfg.IsModelOpenAI() {
		t.Errorf("expected CLI endpoint to be OpenAI")
	}
	if cfg.EffectiveSidecarEndpoint() != "http://side-host:11434" {
		t.Errorf("expected CLI sidecar endpoint, got %q", cfg.EffectiveSidecarEndpoint())
	}
	if cfg.IsSidecarOpenAI() {
		t.Errorf("expected sidecar endpoint not to be OpenAI")
	}
}

func TestNormalizeAndLoadUIModeAliases(t *testing.T) {
	cases := []struct {
		flag string
		want string
	}{
		{"plain", "plain"},
		{"cli", "plain"},
		{"tui", "tui"},
		{"hybrid", "tui"},
	}
	for _, tc := range cases {
		tmp := t.TempDir()
		t.Setenv("LOCALAPPDATA", tmp)
		t.Setenv("VIBE_CODER_CONFIG", filepath.Join(tmp, "vibe-coder.env"))
		cfg, err := Load([]string{"--ui", tc.flag})
		if err != nil {
			t.Fatalf("Load(--ui %s) failed: %v", tc.flag, err)
		}
		if cfg.UI != tc.want {
			t.Fatalf("--ui %s: got %q, want %q", tc.flag, cfg.UI, tc.want)
		}
	}
}

// The removed modes must be rejected with a message that says so, instead of
// silently falling back to another renderer.
func TestUIModeRemovedRichIsRejected(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("VIBE_CODER_CONFIG", filepath.Join(tmp, "vibe-coder.env"))

	_, err := Load([]string{"--ui", "rich"})
	if err == nil {
		t.Fatal("--ui rich must fail")
	}
	if !strings.Contains(err.Error(), "removed") {
		t.Fatalf("error = %v, want it to say the mode was removed", err)
	}
}

func TestSaveModelSettingsPersistsUI(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "vibe-coder.env")
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("VIBE_CODER_CONFIG", cfgPath)

	cfg := &Config{
		ConfigDir:  tmp,
		ConfigFile: cfgPath,
		UI:         "tui",
		Model:      "qwen3:8b",
	}
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatalf("SaveModelSettings(tui): %v", err)
	}
	loaded, err := Load(nil)
	if err != nil {
		t.Fatalf("Load after tui save: %v", err)
	}
	if loaded.UI != "tui" {
		t.Fatalf("expected persisted UI=tui, got %q", loaded.UI)
	}

	cfg.UI = "cli"
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatalf("SaveModelSettings(cli): %v", err)
	}
	loaded2, err := Load(nil)
	if err != nil {
		t.Fatalf("Load after cli save: %v", err)
	}
	if loaded2.UI != "plain" {
		t.Fatalf("expected normalized UI=plain, got %q", loaded2.UI)
	}
}
