package session

import (
	"path/filepath"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

func TestIsolatedSessionPersistsSoul(t *testing.T) {
	projectDir := t.TempDir()
	cfg := &config.Config{
		Cwd:         projectDir,
		Isolated:    true,
		SessionsDir: filepath.Join(t.TempDir(), "sessions"),
		Soul:        "Eres feliz.",
	}
	s := New(cfg)
	s.AddUser("hola")
	if err := s.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	// Changing the soul alone does not touch the transcript, so Touch must
	// force the next save to rewrite the metadata.
	cfg.Soul = "Eres crítico."
	s.Touch()
	if err := s.Save(); err != nil {
		t.Fatalf("save after touch: %v", err)
	}

	loadedCfg := &config.Config{
		Cwd:         projectDir,
		Isolated:    true,
		SessionsDir: cfg.SessionsDir,
		Soul:        "default from config",
	}
	loaded := New(loadedCfg)
	ok, err := loaded.LoadIsolated()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !ok {
		t.Fatal("expected the isolated session to load")
	}
	if loadedCfg.Soul != "Eres crítico." {
		t.Fatalf("soul = %q, want %q", loadedCfg.Soul, "Eres crítico.")
	}
}

func TestIsolatedSessionPersistsSoulWithoutMessages(t *testing.T) {
	projectDir := t.TempDir()
	cfg := &config.Config{
		Cwd:         projectDir,
		Isolated:    true,
		SessionsDir: filepath.Join(t.TempDir(), "sessions"),
		Soul:        "Eres feliz.",
	}
	s := New(cfg)
	if err := s.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	if !HasIsolatedSession(projectDir) {
		t.Fatal("expected the marker file to keep the soul before the first message")
	}

	loadedCfg := &config.Config{
		Cwd:         projectDir,
		Isolated:    true,
		SessionsDir: cfg.SessionsDir,
	}
	loaded := New(loadedCfg)
	ok, err := loaded.LoadIsolated()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if ok {
		t.Fatal("a marker-only session should not report loaded messages")
	}
	if loadedCfg.Soul != "Eres feliz." {
		t.Fatalf("soul = %q, want %q", loadedCfg.Soul, "Eres feliz.")
	}
}

func TestIsolatedSessionPersistsClearedSoul(t *testing.T) {
	projectDir := t.TempDir()
	cfg := &config.Config{
		Cwd:         projectDir,
		Isolated:    true,
		SessionsDir: filepath.Join(t.TempDir(), "sessions"),
	}
	s := New(cfg)
	s.AddUser("hola")
	if err := s.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}

	loadedCfg := &config.Config{
		Cwd:         projectDir,
		Isolated:    true,
		SessionsDir: cfg.SessionsDir,
		Soul:        "default from config",
	}
	loaded := New(loadedCfg)
	ok, err := loaded.LoadIsolated()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !ok {
		t.Fatal("expected the isolated session to load")
	}
	if loadedCfg.Soul != "" {
		t.Fatalf("an explicitly empty soul should win over the config default, got %q", loadedCfg.Soul)
	}
}
