package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteAppendPreservesExistingContent(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	path := filepath.Join(tmp, "hosts")
	if err := os.WriteFile(path, []byte("127.0.0.1 localhost\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res := NewWriteTool().Execute(context.Background(), map[string]any{
		"file_path": path,
		"contents":  "192.168.0.33 mac-mini.local\n",
		"append":    true,
	})
	if res.IsError {
		t.Fatalf("append failed: %s", res.Output)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "127.0.0.1 localhost\n192.168.0.33 mac-mini.local\n"
	if string(data) != want {
		t.Fatalf("append content = %q, want %q", data, want)
	}
}

func TestWriteAppendCreatesMissingFile(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	path := filepath.Join(tmp, "new.jsonl")
	res := NewWriteTool().Execute(context.Background(), map[string]any{
		"file_path": path,
		"contents":  "{\"a\":1}\n",
		"append":    true,
	})
	if res.IsError {
		t.Fatalf("append to new file failed: %s", res.Output)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{\"a\":1}\n" {
		t.Fatalf("new appended file = %q err=%v", data, err)
	}
}

func TestWriteOverwriteStillReplaces(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	path := filepath.Join(tmp, "f.txt")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := NewWriteTool().Execute(context.Background(), map[string]any{
		"file_path": path,
		"contents":  "new\n",
	})
	if res.IsError {
		t.Fatalf("overwrite failed: %s", res.Output)
	}
	if data, _ := os.ReadFile(path); string(data) != "new\n" {
		t.Fatalf("overwrite content = %q, want %q", data, "new\n")
	}
}

func TestWriteAndReadRejectSymlinksAndAncestorSymlinks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("original\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	leafLink := filepath.Join(root, "link.txt")
	if err := os.Symlink(secret, leafLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if res := NewWriteTool().Execute(context.Background(), map[string]any{
		"file_path": leafLink,
		"contents":  "pwned\n",
		"append":    true,
	}); !res.IsError {
		t.Fatalf("expected append through symlink to fail, got %+v", res)
	}
	if data, _ := os.ReadFile(secret); string(data) != "original\n" {
		t.Fatalf("outside target modified via symlink append: %q", data)
	}

	dirLink := filepath.Join(root, "linkdir")
	if err := os.Symlink(outside, dirLink); err != nil {
		t.Skipf("dir symlinks unavailable: %v", err)
	}
	throughLink := filepath.Join(dirLink, "secret.txt")
	if res := NewWriteTool().Execute(context.Background(), map[string]any{
		"file_path": throughLink,
		"contents":  "x\n",
	}); !res.IsError {
		t.Fatalf("expected write through symlink parent dir to fail, got %+v", res)
	}
	if vr := validateExistingFileForRead(throughLink); !vr.IsError() {
		t.Fatalf("expected read through symlink parent dir to fail")
	}

	// Multi-level symlink escape check via ValidatePathWithinRoot.
	nested := filepath.Join(outside, "sub")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidatePathWithinRoot(root, filepath.Join("linkdir", "sub", "secret.txt")); err == nil {
		t.Fatal("expected multi-level symlink traversal rejected")
	}
	if _, err := ValidatePathWithinRoot(root, filepath.Join("..", "escape.txt")); err == nil {
		t.Fatal("expected lexical escape rejected")
	}
	okPath, err := ValidatePathWithinRoot(root, filepath.Join("safe", "file.txt"))
	if err != nil {
		t.Fatalf("expected safe relative path accepted, got %v", err)
	}
	if okPath != filepath.Join(root, "safe", "file.txt") {
		t.Fatalf("unexpected resolved safe path: %q", okPath)
	}
}
