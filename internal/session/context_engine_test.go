package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

func TestSessionContextEnginePersistenceAndVMemDBPath(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	cfg := &config.Config{
		Cwd:         filepath.Join(tmp, "proj"),
		SessionsDir: filepath.Join(tmp, "sessions"),
	}
	if err := os.MkdirAll(cfg.Cwd, 0o755); err != nil {
		t.Fatal(err)
	}

	s := New(cfg)
	s.AddUser("hello")
	s.SetContextEngine("hybrid")
	if err := s.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	gotPath := s.VMemDBPath()
	wantPath := filepath.Join(cfg.SessionsDir, s.ID()+".vmem.db")
	if gotPath != wantPath {
		t.Fatalf("VMemDBPath() = %q, want %q", gotPath, wantPath)
	}
	// Create dummy vmem db files so DeleteSession cleanup is verified.
	for _, suffix := range []string{".vmem.db", ".vmem.db-wal", ".vmem.db-shm"} {
		if err := os.WriteFile(filepath.Join(cfg.SessionsDir, s.ID()+suffix), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	reloaded := New(cfg)
	if err := reloaded.Load(s.ID()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if reloaded.ContextEngine() != "hybrid" {
		t.Fatalf("ContextEngine() = %q, want hybrid", reloaded.ContextEngine())
	}

	reloaded.Clear()
	if reloaded.ContextEngine() != "" {
		t.Fatalf("expected Clear() to reset ContextEngine, got %q", reloaded.ContextEngine())
	}

	if err := DeleteSession(cfg, s.ID()); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	for _, suffix := range []string{".vmem.db", ".vmem.db-wal", ".vmem.db-shm"} {
		if _, err := os.Stat(filepath.Join(cfg.SessionsDir, s.ID()+suffix)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be deleted", suffix)
		}
	}
}

func TestIsolatedAndTemporalVMemDBPathAndCleanup(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	isoCfg := &config.Config{
		Cwd:      tmp,
		Isolated: true,
	}
	iso := New(isoCfg)
	if got := iso.VMemDBPath(); got != filepath.Join(tmp, ".vibe-isolated-vmem.db") {
		t.Fatalf("isolated VMemDBPath() = %q", got)
	}
	iso.AddUser("hello isolated")
	iso.SetContextEngine("pull")
	if err := iso.Save(); err != nil {
		t.Fatalf("Save isolated: %v", err)
	}
	if err := os.WriteFile(iso.VMemDBPath(), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}

	reloaded := New(isoCfg)
	ok, err := reloaded.LoadIsolated()
	if err != nil || !ok {
		t.Fatalf("LoadIsolated() = (%v, %v)", ok, err)
	}
	if reloaded.ContextEngine() != "pull" {
		t.Fatalf("isolated ContextEngine() = %q, want pull", reloaded.ContextEngine())
	}

	if err := reloaded.ClearIsolated(); err != nil {
		t.Fatalf("ClearIsolated: %v", err)
	}
	if _, err := os.Stat(iso.VMemDBPath()); !os.IsNotExist(err) {
		t.Fatalf("expected isolated vmem db to be removed on ClearIsolated")
	}

	tempCfg := &config.Config{Temporal: true}
	tempSess := New(tempCfg)
	if got := tempSess.VMemDBPath(); got != ":memory:" {
		t.Fatalf("temporal VMemDBPath() = %q, want :memory:", got)
	}
}
