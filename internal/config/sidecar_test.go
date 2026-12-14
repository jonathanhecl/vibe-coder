package config

import "testing"

func TestSidecarInUse(t *testing.T) {
	t.Parallel()
	var cfg Config
	cfg.SidecarModel = "m"
	if !cfg.SidecarInUse() {
		t.Fatal("expected in use with model only")
	}
	cfg.SidecarDisabled = true
	if cfg.SidecarInUse() {
		t.Fatal("config disable should win")
	}
	cfg.SidecarDisabled = false
	cfg.SidecarSkipSession = true
	if cfg.SidecarInUse() {
		t.Fatal("session skip should disable")
	}
	cfg.SidecarSkipSession = false
	cfg.SidecarModel = ""
	if cfg.SidecarInUse() {
		t.Fatal("empty model should disable")
	}
}

func TestSidecarFallsBackToMainWhenUnbound(t *testing.T) {
	t.Parallel()
	cfg := Config{Model: "main-model"}
	if !cfg.SidecarUsesMain() || !cfg.SidecarInUse() {
		t.Fatal("unbound sidecar should fall back to main")
	}
	if got := cfg.SidecarTargetModel(); got != "main-model" {
		t.Fatalf("SidecarTargetModel = %q, want main-model", got)
	}
	cfg.SidecarDisabled = true
	if cfg.SidecarInUse() {
		t.Fatal("config disable should win over main fallback")
	}
	cfg.SidecarDisabled = false
	cfg.SidecarSkipSession = true
	if cfg.SidecarInUse() {
		t.Fatal("session skip should disable main fallback")
	}
	cfg.SidecarSkipSession = false
	cfg.SidecarModel = "side-model"
	if cfg.SidecarUsesMain() || cfg.SidecarTargetModel() != "side-model" {
		t.Fatal("bound sidecar should win over main")
	}
}

func TestPersistSidecarOffFromSave(t *testing.T) {
	t.Parallel()
	c := &Config{SidecarSkipSession: true}
	c.PersistSidecarOffFromSave(true)
	if !c.SidecarDisabled {
		t.Fatal("expected SidecarDisabled after -save + --no-sidecar")
	}
	c2 := &Config{SidecarSkipSession: true}
	c2.PersistSidecarOffFromSave(false)
	if c2.SidecarDisabled {
		t.Fatal("without -save must not set SidecarDisabled")
	}
	c3 := &Config{SidecarSkipSession: false}
	c3.PersistSidecarOffFromSave(true)
	if c3.SidecarDisabled {
		t.Fatal("without --no-sidecar must not set SidecarDisabled")
	}
}
