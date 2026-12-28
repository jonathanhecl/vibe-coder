package slash

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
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
