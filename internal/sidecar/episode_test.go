package sidecar

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

func TestSummarizeEpisodeDisabledAndEnabled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	disabled := New(&config.Config{}, &fakeClient{})
	got, err := disabled.SummarizeEpisode(ctx, "user: hello")
	if err != nil || got != "" {
		t.Fatalf("disabled SummarizeEpisode = (%q, %v), want empty", got, err)
	}

	cli := &fakeClient{reply: `{"title":"Auth","summary":"Switched to cookies"}`}
	enabled := New(&config.Config{
		Model:        "main",
		SidecarModel: "sidecar",
	}, cli)
	got, err = enabled.SummarizeEpisode(ctx, "user: switch auth to cookies")
	if err != nil {
		t.Fatalf("SummarizeEpisode: %v", err)
	}
	if atomic.LoadInt32(&cli.calls) != 1 || got != cli.reply {
		t.Fatalf("calls=%d got=%q, want 1 and %q", atomic.LoadInt32(&cli.calls), got, cli.reply)
	}
}
