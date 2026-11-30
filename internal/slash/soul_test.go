package slash

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

func TestSoulCommandSetShowClear(t *testing.T) {
	cfg := &config.Config{}
	var out bytes.Buffer
	ctx := &Ctx{Cfg: cfg, Out: &out}

	if err := runSoulCommand(ctx, "Eres feliz y entusiasta."); err != nil {
		t.Fatalf("set: %v", err)
	}
	if cfg.Soul != "Eres feliz y entusiasta." {
		t.Fatalf("soul = %q", cfg.Soul)
	}
	if !strings.Contains(out.String(), "Soul set") {
		t.Fatalf("expected a confirmation, got %q", out.String())
	}

	out.Reset()
	if err := runSoulCommand(ctx, ""); err != nil {
		t.Fatalf("show: %v", err)
	}
	if !strings.Contains(out.String(), "Eres feliz y entusiasta.") {
		t.Fatalf("expected the current soul, got %q", out.String())
	}

	out.Reset()
	if err := runSoulCommand(ctx, "clear"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if cfg.Soul != "" {
		t.Fatalf("soul should be cleared, got %q", cfg.Soul)
	}
	if !strings.Contains(out.String(), "Soul cleared") {
		t.Fatalf("expected a clear confirmation, got %q", out.String())
	}

	out.Reset()
	if err := runSoulCommand(ctx, ""); err != nil {
		t.Fatalf("show empty: %v", err)
	}
	if !strings.Contains(out.String(), "No soul configured") {
		t.Fatalf("expected the empty message, got %q", out.String())
	}
}

func TestSoulCommandRejectsTooLong(t *testing.T) {
	cfg := &config.Config{}
	var out bytes.Buffer
	ctx := &Ctx{Cfg: cfg, Out: &out}

	long := strings.Repeat("á", config.MaxSoulRunes+1)
	if err := runSoulCommand(ctx, long); err != nil {
		t.Fatalf("too long: %v", err)
	}
	if cfg.Soul != "" {
		t.Fatal("an over-limit soul must not be stored")
	}
	if !strings.Contains(out.String(), "too long") {
		t.Fatalf("expected a length error, got %q", out.String())
	}
}

func TestSoulCommandCountsRunesNotBytes(t *testing.T) {
	cfg := &config.Config{}
	ctx := &Ctx{Cfg: cfg, Out: io.Discard}

	// 1024 accented characters are 2048 bytes but exactly the rune limit.
	atLimit := strings.Repeat("á", config.MaxSoulRunes)
	if err := runSoulCommand(ctx, atLimit); err != nil {
		t.Fatalf("at limit: %v", err)
	}
	if cfg.Soul != atLimit {
		t.Fatalf("soul at the rune limit should be accepted, got %d runes", len([]rune(cfg.Soul)))
	}
}

func TestDispatchSoul(t *testing.T) {
	cfg := &config.Config{}
	ctx := &Ctx{Cfg: cfg, Out: io.Discard}

	handled, shouldExit, err := Dispatch(ctx, "/soul Eres crítico y analítico.")
	if err != nil || !handled || shouldExit {
		t.Fatalf("unexpected /soul result: handled=%t exit=%t err=%v", handled, shouldExit, err)
	}
	if cfg.Soul != "Eres crítico y analítico." {
		t.Fatalf("soul = %q", cfg.Soul)
	}
}
