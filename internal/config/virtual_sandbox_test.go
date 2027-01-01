package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/sandbox"
)

func TestStartVirtualSandboxCopiesWorkspaceAndCleansUp(t *testing.T) {
	if ok, reason := sandbox.VirtualSupported(); !ok {
		t.Skipf("virtual sandbox unavailable: %s", reason)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "note.txt"), []byte("host content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "inside.txt"), []byte("inside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".git", "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(src, "note.txt"), filepath.Join(src, "link.txt")); err != nil {
		t.Fatal(err)
	}

	cfg := &Config{Cwd: src, ConfigDir: t.TempDir(), StateDir: t.TempDir(), SessionsDir: t.TempDir()}
	if err := cfg.StartVirtualSandbox(); err != nil {
		t.Fatalf("StartVirtualSandbox: %v", err)
	}
	root := cfg.VirtualRoot
	t.Cleanup(func() { _ = cfg.CleanupVirtualSandbox() })
	if !cfg.VirtualSandbox || !cfg.Temporal || cfg.Cwd != root || root == "" {
		t.Fatalf("unexpected config state: %+v", cfg)
	}
	if cfg.Mode() != "sandbox" || !cfg.Sandboxed() {
		t.Fatalf("mode=%q sandboxed=%t", cfg.Mode(), cfg.Sandboxed())
	}
	if cfg.VirtualSeedFiles != 2 {
		t.Fatalf("copied files = %d, want 2", cfg.VirtualSeedFiles)
	}
	copied, err := os.ReadFile(filepath.Join(root, "note.txt"))
	if err != nil || string(copied) != "host content\n" {
		t.Fatalf("copied root file = %q err=%v", copied, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "sub", "inside.txt")); err != nil || string(data) != "inside\n" {
		t.Fatalf("copied nested file = %q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); !os.IsNotExist(err) {
		t.Fatalf(".git should not be copied into sandbox")
	}
	if _, err := os.Lstat(filepath.Join(root, "link.txt")); !os.IsNotExist(err) {
		t.Fatalf("symlink should not be copied into sandbox")
	}
	if _, err := os.Stat(filepath.Join(root, LocalTempDirName)); err != nil {
		t.Fatalf("sandbox temp dir missing: %v", err)
	}

	// Edits inside the sandbox never touch the source folder.
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("sandbox edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	original, _ := os.ReadFile(filepath.Join(src, "note.txt"))
	if string(original) != "host content\n" {
		t.Fatalf("sandbox edit leaked to source: %q", original)
	}
	if err := cfg.CleanupVirtualSandbox(); err != nil {
		t.Fatalf("CleanupVirtualSandbox: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("virtual root was not removed: %v", err)
	}
	if cfg.VirtualSandbox || cfg.VirtualRoot != "" {
		t.Fatalf("config not reset after cleanup: %+v", cfg)
	}
}

func TestVirtualSandboxSeedSkipsScratchAndCapsWarning(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, ".vibe-tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".vibe-tmp", "scratch"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, _, warn, err := seedVirtualWorkspace(src, dst)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if files != 1 || warn != "" {
		t.Fatalf("files=%d warn=%q", files, warn)
	}
	if _, err := os.Stat(filepath.Join(dst, ".vibe-tmp")); !os.IsNotExist(err) {
		t.Fatalf("scratch dir should be skipped")
	}
	content, _ := os.ReadFile(filepath.Join(dst, "keep.txt"))
	if !strings.Contains(string(content), "keep") {
		t.Fatalf("kept file missing: %q", content)
	}
}
