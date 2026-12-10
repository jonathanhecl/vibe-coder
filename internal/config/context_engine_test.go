package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPagedContextMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		engine  string
		wantOn  bool
		wantSub string
	}{
		{"", false, ""},
		{"classic", false, ""},
		{"off", false, ""},
		{"paged", true, "hybrid"},
		{"paged-hybrid", true, "hybrid"},
		{"hybrid", true, "hybrid"},
		{"on", true, "hybrid"},
		{"paged-pull", true, "pull"},
		{"pull", true, "pull"},
		{"unknown", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.engine, func(t *testing.T) {
			cfg := &Config{ContextEngine: tc.engine}
			on, sub := cfg.PagedContextMode()
			if on != tc.wantOn || sub != tc.wantSub {
				t.Fatalf("PagedContextMode(%q) = (%v, %q), want (%v, %q)", tc.engine, on, sub, tc.wantOn, tc.wantSub)
			}
		})
	}
}

func TestContextEngineCLIBeatsEnvAndNeverPersistsGlobally(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfgFile := filepath.Join(home, "vibe-coder.env")
	t.Setenv("VIBE_CODER_CONFIG", cfgFile)
	t.Setenv("VIBE_CONTEXT_ENGINE", "paged-pull")

	cfg, err := Load([]string{"--context-engine", "paged-hybrid"})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	on, sub := cfg.PagedContextMode()
	if !on || sub != "hybrid" {
		t.Fatalf("expected CLI to override env to hybrid, got (%v, %q)", on, sub)
	}

	if err := SaveModelSettings(cfg); err != nil {
		t.Fatalf("SaveModelSettings: %v", err)
	}
	raw, err := os.ReadFile(cfgFile)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(raw), "CONTEXT_ENGINE") || strings.Contains(string(raw), "paged-hybrid") {
		t.Fatalf("experimental context engine must never persist to vibe-coder.env:\n%s", string(raw))
	}
}
