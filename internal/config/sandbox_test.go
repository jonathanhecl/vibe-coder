package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSandboxConfigPrecedence(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "vibe-coder")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(cfgDir, "vibe-coder.env")
	t.Setenv("VIBE_CODER_CONFIG", cfgFile)
	t.Setenv("VIBE_CODER_SANDBOX", "")
	t.Setenv("SANDBOX", "")
	t.Setenv("VIBE_CODER_SANDBOX_WRITE_PATHS", "")

	// Default is auto.
	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("Load default: %v", err)
	}
	if got := cfg.Sandbox.EffectiveMode(); got != "auto" {
		t.Fatalf("default mode = %q, want auto", got)
	}

	// Config file overrides default.
	extraFile := filepath.Join(home, "file-write")
	if err := os.WriteFile(cfgFile, []byte("SANDBOX=off\nSANDBOX_WRITE_PATHS="+extraFile+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(nil)
	if err != nil {
		t.Fatalf("Load file: %v", err)
	}
	if got := cfg.Sandbox.EffectiveMode(); got != "off" {
		t.Fatalf("file mode = %q, want off", got)
	}
	if len(cfg.Sandbox.WritePaths) != 1 || cfg.Sandbox.WritePaths[0] != extraFile {
		t.Fatalf("file write paths = %v, want [%s]", cfg.Sandbox.WritePaths, extraFile)
	}

	// Env overrides file.
	extraEnv := filepath.Join(home, "env-write")
	t.Setenv("VIBE_CODER_SANDBOX", "on")
	t.Setenv("VIBE_CODER_SANDBOX_WRITE_PATHS", extraEnv)
	cfg, err = Load(nil)
	if err != nil {
		t.Fatalf("Load env: %v", err)
	}
	if got := cfg.Sandbox.EffectiveMode(); got != "on" {
		t.Fatalf("env mode = %q, want on", got)
	}
	if len(cfg.Sandbox.WritePaths) != 1 || cfg.Sandbox.WritePaths[0] != extraEnv {
		t.Fatalf("env write paths = %v, want [%s]", cfg.Sandbox.WritePaths, extraEnv)
	}

	// CLI overrides env and file.
	extraCLI := filepath.Join(home, "cli-write")
	cfg, err = Load([]string{"--no-sandbox", "--sandbox-write", extraCLI})
	if err != nil {
		t.Fatalf("Load --no-sandbox: %v", err)
	}
	if got := cfg.Sandbox.EffectiveMode(); got != "off" {
		t.Fatalf("--no-sandbox mode = %q, want off", got)
	}
	if len(cfg.Sandbox.WritePaths) != 1 || cfg.Sandbox.WritePaths[0] != extraCLI {
		t.Fatalf("CLI write paths = %v, want [%s]", cfg.Sandbox.WritePaths, extraCLI)
	}

	cfg, err = Load([]string{"--sandbox", "on"})
	if err != nil {
		t.Fatalf("Load --sandbox on: %v", err)
	}
	if got := cfg.Sandbox.EffectiveMode(); got != "on" {
		t.Fatalf("--sandbox on mode = %q, want on", got)
	}
}

func TestSandboxFlagValidation(t *testing.T) {
	t.Parallel()
	if _, err := parseCLI([]string{"--sandbox", "on", "--no-sandbox"}); err == nil || !strings.Contains(err.Error(), "cannot use both --sandbox on and --no-sandbox") {
		t.Fatalf("expected conflict error, got %v", err)
	}
	if _, err := parseCLI([]string{"--sandbox", "auto", "--no-sandbox"}); err == nil || !strings.Contains(err.Error(), "cannot use both --sandbox auto and --no-sandbox") {
		t.Fatalf("expected conflict error for auto, got %v", err)
	}
	if _, err := parseCLI([]string{"--sandbox", "bogus"}); err == nil || !strings.Contains(err.Error(), "invalid --sandbox value") {
		t.Fatalf("expected invalid mode error, got %v", err)
	}
}
