package slash

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

func newWebGuardTestCtx(t *testing.T, enabled bool) (*Ctx, *config.Config, *bytes.Buffer) {
	t.Helper()
	tmp := t.TempDir()
	cfg := &config.Config{
		WebGuard:    config.WebGuardConfig{Enabled: enabled},
		Cwd:         tmp,
		SessionsDir: tmp,
	}
	s := session.New(cfg)
	out := &bytes.Buffer{}
	return &Ctx{Cfg: cfg, Session: s, Out: out}, cfg, out
}

func TestWebGuardCommandToggleAndStatus(t *testing.T) {
	ctx, cfg, out := newWebGuardTestCtx(t, true)

	handled, shouldExit, err := Dispatch(ctx, "/webguard status")
	if err != nil || !handled || shouldExit {
		t.Fatalf("status dispatch: handled=%v exit=%v err=%v", handled, shouldExit, err)
	}
	if !strings.Contains(out.String(), "Web guard is currently ON") {
		t.Fatalf("expected ON status, got: %s", out.String())
	}

	out.Reset()
	handled, shouldExit, err = Dispatch(ctx, "/webguard")
	if err != nil || !handled || shouldExit {
		t.Fatalf("toggle dispatch: handled=%v exit=%v err=%v", handled, shouldExit, err)
	}
	if cfg.WebGuard.Enabled {
		t.Fatal("expected toggle to disable the guard")
	}
	if !strings.Contains(out.String(), "Web guard disabled") {
		t.Fatalf("expected disabled message, got: %s", out.String())
	}

	out.Reset()
	_, _, _ = Dispatch(ctx, "/webguard status")
	if !strings.Contains(out.String(), "Web guard is currently OFF") {
		t.Fatalf("expected OFF status, got: %s", out.String())
	}

	out.Reset()
	_, _, _ = Dispatch(ctx, "/webguard")
	if !cfg.WebGuard.Enabled {
		t.Fatal("expected second toggle to enable the guard")
	}
	if !strings.Contains(out.String(), "Web guard enabled") {
		t.Fatalf("expected enabled message, got: %s", out.String())
	}
}

func TestWebGuardCommandExplicitValues(t *testing.T) {
	ctx, cfg, out := newWebGuardTestCtx(t, true)

	_, _, _ = Dispatch(ctx, "/webguard off")
	if cfg.WebGuard.Enabled {
		t.Fatal("expected /webguard off to disable the guard")
	}

	_, _, _ = Dispatch(ctx, "/webguard on")
	if !cfg.WebGuard.Enabled {
		t.Fatal("expected /webguard on to enable the guard")
	}

	out.Reset()
	_, _, _ = Dispatch(ctx, "/webguard rm")
	if !strings.Contains(out.String(), "Usage: /webguard [on|off|status]") {
		t.Fatalf("expected usage message, got: %s", out.String())
	}
}

func TestWebGuardCommandNilConfig(t *testing.T) {
	out := &bytes.Buffer{}
	ctx := &Ctx{Out: out}
	_, _, err := Dispatch(ctx, "/webguard status")
	if err != nil {
		t.Fatalf("unexpected dispatch error: %v", err)
	}
	if !strings.Contains(out.String(), "unavailable in this session") {
		t.Fatalf("expected unavailable message, got: %s", out.String())
	}
}

func TestStatusIncludesWebGuardRow(t *testing.T) {
	ctx, cfg, out := newWebGuardTestCtx(t, true)
	ctx.Agent = &fakePlanAgent{}

	writeStatus(ctx, tui.NewStyleForTest(false))
	if !strings.Contains(out.String(), "Web guard: on") {
		t.Fatalf("expected 'Web guard: on' in status, got: %s", out.String())
	}

	cfg.WebGuard.Enabled = false
	out.Reset()
	writeStatus(ctx, tui.NewStyleForTest(false))
	if !strings.Contains(out.String(), "Web guard: off") {
		t.Fatalf("expected 'Web guard: off' in status, got: %s", out.String())
	}
}
