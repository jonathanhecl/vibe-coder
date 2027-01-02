package sidecar

import (
	"context"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

func TestPoolNumCtxStability(t *testing.T) {
	t.Parallel()

	t.Run("unbound sidecar on main model uses exact main window", func(t *testing.T) {
		t.Parallel()
		cfg := &config.Config{Model: "qwen-main", SidecarModel: "", ContextWindow: 32768}
		fc := &fakeClient{reply: "short summary"}
		p := New(cfg, fc, WithSummariseThreshold(10))
		_, used, err := p.SummariseToolOutput(context.Background(), "Bash", "a much longer tool output that exceeds the tiny threshold")
		if err != nil || !used {
			t.Fatalf("SummariseToolOutput: used=%v err=%v", used, err)
		}
		if len(fc.lastReqs) != 1 {
			t.Fatalf("expected 1 chat request, got %d", len(fc.lastReqs))
		}
		if got := fc.lastReqs[0].Options.NumCtx; got != 32768 {
			t.Fatalf("unbound sidecar NumCtx = %d, want main ContextWindow 32768", got)
		}
	})

	t.Run("bound sidecar snaps prompts to stable rungs", func(t *testing.T) {
		t.Parallel()
		cfg := &config.Config{Model: "qwen-main", SidecarModel: "gemma-side", ContextWindow: 32768}
		p := New(cfg, &fakeClient{reply: "ok"})
		a := p.numCtxFor(300, 64)
		b := p.numCtxFor(700, 64)
		if a != b || a != 4096 {
			t.Fatalf("expected tiny rewrites to share 4096 rung, got %d and %d", a, b)
		}
		if got := p.numCtxFor(12000, 512); got != 8192 {
			t.Fatalf("expected 12000-char prompt on 8192 rung, got %d", got)
		}
	})
}
