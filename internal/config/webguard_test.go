package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebGuardDefaultEnabled(t *testing.T) {
	t.Parallel()

	cfg := defaultConfig(t.TempDir(), t.TempDir(), t.TempDir())
	if !cfg.WebGuard.Enabled {
		t.Fatal("WebGuard.Enabled should default to true")
	}
}

func TestWebGuardFromConfigFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "vibe-coder.env")
	if err := os.WriteFile(path, []byte("WEBGUARD_ENABLED=false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig(dir, dir, dir)
	if err := applyConfigFile(cfg, path); err != nil {
		t.Fatalf("applyConfigFile: %v", err)
	}
	if cfg.WebGuard.Enabled {
		t.Fatal("expected WEBGUARD_ENABLED=false to disable the guard")
	}
}

func TestWebGuardEnvOverridesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vibe-coder.env")
	if err := os.WriteFile(path, []byte("WEBGUARD_ENABLED=off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIBE_CODER_WEBGUARD_ENABLED", "on")

	cfg := defaultConfig(dir, dir, dir)
	if err := applyConfigFile(cfg, path); err != nil {
		t.Fatalf("applyConfigFile: %v", err)
	}
	applyEnv(cfg)
	if !cfg.WebGuard.Enabled {
		t.Fatal("expected env VIBE_CODER_WEBGUARD_ENABLED=on to override the file")
	}
}

func TestWebGuardFlagOverridesEnvAndFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vibe-coder.env")
	if err := os.WriteFile(path, []byte("WEBGUARD_ENABLED=off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIBE_CODER_CONFIG", path)
	t.Setenv("VIBE_CODER_WEBGUARD_ENABLED", "on")

	cfg, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.WebGuard.Enabled {
		t.Fatal("env should enable the guard over the config file")
	}

	cfg, err = Load([]string{"--no-webguard"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebGuard.Enabled {
		t.Fatal("--no-webguard should win over env and file")
	}

	cfg, err = Load([]string{"--webguard"})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.WebGuard.Enabled {
		t.Fatal("--webguard should force the guard on")
	}
}

func TestWebGuardFlagConflict(t *testing.T) {
	t.Parallel()

	_, err := parseCLI([]string{"--webguard", "--no-webguard"})
	if err == nil || !strings.Contains(err.Error(), "cannot use both --webguard and --no-webguard") {
		t.Fatalf("err = %v, want a conflict naming both flags", err)
	}
}
