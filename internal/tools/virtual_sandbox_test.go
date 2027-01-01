package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/sandbox"
)

func virtualTestConfig(t *testing.T) (*config.Config, string) {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		Cwd:            root,
		VirtualSandbox: true,
		VirtualRoot:    root,
		Temporal:       true,
		Sandbox:        config.SandboxConfig{Mode: "on"},
	}
	if err := os.MkdirAll(filepath.Join(root, ".vibe-tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	return cfg, root
}

func TestVirtualSandboxFileToolsConfined(t *testing.T) {
	cfg, root := virtualTestConfig(t)
	cfgPtr := cfg
	wt := NewWriteTool()
	wt.SetConfig(cfgPtr)
	rt := NewReadTool()
	rt.SetConfig(cfgPtr)
	et := NewEditTool()
	et.SetConfig(cfgPtr)
	gt := NewGlobTool()
	gt.SetConfig(cfgPtr)
	gr := NewGrepTool()
	gr.SetConfig(cfgPtr)

	if res := wt.Execute(context.Background(), map[string]any{
		"file_path": "inside.txt",
		"contents":  "hello virtual\n",
	}); res.IsError {
		t.Fatalf("relative write inside sandbox failed: %s", res.Output)
	}
	if res := rt.Execute(context.Background(), map[string]any{"file_path": "inside.txt"}); res.IsError || !strings.Contains(res.Output, "hello virtual") {
		t.Fatalf("read inside sandbox failed: %s", res.Output)
	}
	if res := et.Execute(context.Background(), map[string]any{"file_path": "inside.txt", "old_string": "virtual", "new_string": "sandbox"}); res.IsError {
		t.Fatalf("edit inside sandbox failed: %s", res.Output)
	}
	if res := gt.Execute(context.Background(), map[string]any{"pattern": "*.txt"}); res.IsError || !strings.Contains(res.Output, filepath.Join(root, "inside.txt")) {
		t.Fatalf("glob inside sandbox failed: %s", res.Output)
	}
	if res := gr.Execute(context.Background(), map[string]any{"pattern": "hello sandbox"}); res.IsError || !strings.Contains(res.Output, "hello sandbox") {
		t.Fatalf("grep inside sandbox failed: %s", res.Output)
	}

	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("host secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := rt.Execute(context.Background(), map[string]any{"file_path": outside}); !res.IsError || !strings.Contains(res.Output, "SANDBOX ESCAPE") {
		t.Fatalf("read outside sandbox should be refused, got: %s", res.Output)
	}
	if res := wt.Execute(context.Background(), map[string]any{"file_path": outside, "contents": "x"}); !res.IsError || !strings.Contains(res.Output, "SANDBOX ESCAPE") {
		t.Fatalf("write outside sandbox should be refused, got: %s", res.Output)
	}
	if res := rt.Execute(context.Background(), map[string]any{"file_path": "/etc/passwd"}); !res.IsError || !strings.Contains(res.Output, "SANDBOX ESCAPE") {
		t.Fatalf("host /etc/passwd read should be refused, got: %s", res.Output)
	}
	if res := gt.Execute(context.Background(), map[string]any{"pattern": "*", "path": "/"}); !res.IsError || !strings.Contains(res.Output, "SANDBOX ESCAPE") {
		t.Fatalf("glob outside sandbox should be refused, got: %s", res.Output)
	}
	if res := gr.Execute(context.Background(), map[string]any{"pattern": "root", "path": "/etc"}); !res.IsError || !strings.Contains(res.Output, "SANDBOX ESCAPE") {
		t.Fatalf("grep outside sandbox should be refused, got: %s", res.Output)
	}
}

func TestVirtualSandboxBashHidesHost(t *testing.T) {
	if ok, reason := sandbox.VirtualSupported(); !ok {
		t.Skipf("virtual sandbox unavailable: %s", reason)
	}
	cfg, root := virtualTestConfig(t)
	if err := os.WriteFile(filepath.Join(root, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bt := NewBashTool()
	bt.SetConfig(cfg)
	res := bt.Execute(context.Background(), map[string]any{
		"command": "test ! -e /mnt && test ! -e /sys && test ! -e /home && test ! -e /etc/passwd && test -f seed.txt && echo made > new.txt && cat seed.txt",
	})
	if res.IsError {
		t.Fatalf("virtual bash failed: %s", res.Output)
	}
	if !strings.Contains(res.Output, "seed") {
		t.Fatalf("seed not visible in virtual bash: %s", res.Output)
	}
	if data, err := os.ReadFile(filepath.Join(root, "new.txt")); err != nil || strings.TrimSpace(string(data)) != "made" {
		t.Fatalf("virtual bash write did not land in workspace: %q err=%v", data, err)
	}

	offline := *cfg
	offline.Offline = true
	btOff := NewBashTool()
	btOff.SetConfig(&offline)
	res = btOff.Execute(context.Background(), map[string]any{"command": "test -d /proc && echo ok"})
	if res.IsError {
		t.Fatalf("offline virtual bash failed: %s", res.Output)
	}
}
