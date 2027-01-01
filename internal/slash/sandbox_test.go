package slash

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/contextfiles"
	"github.com/jonathanhecl/vibe-coder/internal/sandbox"
	"github.com/jonathanhecl/vibe-coder/internal/session"
)

func TestSandboxCommand(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	ctx := &Ctx{
		Cfg: &config.Config{Sandbox: config.SandboxConfig{Mode: "auto"}},
		Out: &out,
	}

	handled, shouldExit, err := Dispatch(ctx, "/sandbox status")
	if err != nil || !handled || shouldExit {
		t.Fatalf("status dispatch: handled=%t exit=%t err=%v", handled, shouldExit, err)
	}
	if !strings.Contains(out.String(), "OS sandbox: auto") {
		t.Fatalf("expected auto status output, got %q", out.String())
	}

	out.Reset()
	_, _, err = Dispatch(ctx, "/sandbox off")
	if err != nil {
		t.Fatalf("off dispatch: %v", err)
	}
	if got := ctx.Cfg.Sandbox.EffectiveMode(); got != "off" {
		t.Fatalf("mode = %q, want off", got)
	}

	out.Reset()
	_, _, err = Dispatch(ctx, "/sandbox on")
	if err != nil {
		t.Fatalf("on dispatch: %v", err)
	}
	if got := ctx.Cfg.Sandbox.EffectiveMode(); got != "on" {
		t.Fatalf("mode = %q, want on", got)
	}

	out.Reset()
	_, _, err = Dispatch(ctx, "/sandbox nope")
	if err != nil {
		t.Fatalf("invalid dispatch: %v", err)
	}
	if !strings.Contains(out.String(), "Usage: /sandbox [auto|on|off|status]") {
		t.Fatalf("expected usage message, got %q", out.String())
	}
}

func TestSandboxCommandNilConfig(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	ctx := &Ctx{Out: &out}
	if _, _, err := Dispatch(ctx, "/sandbox status"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out.String(), "unavailable") {
		t.Fatalf("expected unavailable message, got %q", out.String())
	}
}

func TestSandboxCommandStartsEmptyVirtualSessionAfterConfirmation(t *testing.T) {
	if ok, reason := sandbox.VirtualSupported(); !ok {
		t.Skipf("virtual sandbox unavailable: %s", reason)
	}
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "context.txt"), []byte("project context\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Model:         "test-model",
		ContextWindow: 32768,
		Cwd:           tmp,
		ConfigDir:     t.TempDir(),
		StateDir:      t.TempDir(),
		SessionsDir:   filepath.Join(t.TempDir(), "sessions"),
	}
	sess := session.New(cfg)
	sess.AddUser("old conversation that must not enter the sandbox")
	sess.AddAssistant("old answer")
	store := contextfiles.NewStore()
	if _, _, err := store.Add(filepath.Join(tmp, "context.txt")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	prompter := &fakePrompter{answers: []string{"n"}}
	ctx := &Ctx{
		Cfg:      cfg,
		Session:  sess,
		Agent:    &fakePlanAgent{},
		Out:      &out,
		Contexts: store,
		Prompter: prompter,
	}

	// Declining leaves everything untouched.
	handled, shouldExit, err := Dispatch(ctx, "/sandbox")
	if err != nil || !handled || shouldExit {
		t.Fatalf("decline dispatch: handled=%t exit=%t err=%v", handled, shouldExit, err)
	}
	if cfg.VirtualSandbox || sess.MessageCount() != 2 {
		t.Fatalf("declined sandbox changed state: virtual=%t messages=%d", cfg.VirtualSandbox, sess.MessageCount())
	}
	if len(prompter.asked) != 1 {
		t.Fatalf("expected a confirmation prompt, got %d", len(prompter.asked))
	}

	// Accepting starts a new empty temporary session in a virtual workspace.
	prompter.answers = []string{"y"}
	out.Reset()
	handled, shouldExit, err = Dispatch(ctx, "/sandbox")
	if err != nil || !handled || shouldExit {
		t.Fatalf("confirm dispatch: handled=%t exit=%t err=%v", handled, shouldExit, err)
	}
	t.Cleanup(func() { _ = cfg.CleanupVirtualSandbox() })
	if !cfg.VirtualSandbox || cfg.VirtualRoot == "" || !cfg.Temporal {
		t.Fatalf("virtual sandbox not active: %+v", cfg)
	}
	if sess.MessageCount() != 0 {
		t.Fatalf("sandbox session should be empty, has %d messages", sess.MessageCount())
	}
	if store.Count() != 0 {
		t.Fatalf("pinned host contexts should be cleared, got %d", store.Count())
	}
	if !cfg.YesMode {
		t.Fatal("virtual sandbox should enable yes mode to run controlled tests without per-action prompts")
	}
	copied, err := os.ReadFile(filepath.Join(cfg.VirtualRoot, "context.txt"))
	if err != nil || string(copied) != "project context\n" {
		t.Fatalf("folder snapshot missing from sandbox: %q err=%v", copied, err)
	}
	if !strings.Contains(out.String(), "Virtual sandbox session started") {
		t.Fatalf("expected start message, got %q", out.String())
	}

	// Once active the mode cannot be exited and host-disk commands are blocked.
	out.Reset()
	if _, _, err := Dispatch(ctx, "/sandbox off"); err != nil {
		t.Fatal(err)
	}
	if !cfg.VirtualSandbox || cfg.Sandbox.EffectiveMode() != "on" {
		t.Fatalf("/sandbox off must not disable an active virtual sandbox: %+v", cfg.Sandbox)
	}
	out.Reset()
	if _, _, err := Dispatch(ctx, "/save"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Unavailable in a virtual sandbox") {
		t.Fatalf("host /save should be blocked, got %q", out.String())
	}
}
