package slash

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

func TestDispatchMidTurnRunsSettingsCommand(t *testing.T) {
	cfg := &config.Config{}
	var out bytes.Buffer
	ctx := &Ctx{Cfg: cfg, Out: &out}

	handled, err := DispatchMidTurn(ctx, "/soul Eres feliz.")
	if err != nil || !handled {
		t.Fatalf("unexpected result: handled=%t err=%v", handled, err)
	}
	if cfg.Soul != "Eres feliz." {
		t.Fatalf("soul = %q", cfg.Soul)
	}
}

func TestDispatchMidTurnRefusesSessionControl(t *testing.T) {
	cfg := &config.Config{}
	var out bytes.Buffer
	ctx := &Ctx{Cfg: cfg, Out: &out}

	handled, err := DispatchMidTurn(ctx, "/new")
	if err != nil || !handled {
		t.Fatalf("unexpected result: handled=%t err=%v", handled, err)
	}
	if !strings.Contains(out.String(), "not available while the agent is working") {
		t.Fatalf("expected a refusal, got %q", out.String())
	}
}
