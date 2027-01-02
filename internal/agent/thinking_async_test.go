package agent

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/decision"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

type asyncThinkDecider struct {
	decision.Decider
	enabled    bool
	delay      time.Duration
	loopResult bool
	calls      atomic.Int32
}

func (d *asyncThinkDecider) Enabled() bool { return d.enabled }

func (d *asyncThinkDecider) CheckThinkingLoop(ctx context.Context, _ string) (bool, error) {
	d.calls.Add(1)
	if d.delay > 0 {
		select {
		case <-time.After(d.delay):
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return d.loopResult, nil
}

func TestThinkingStreamDeciderCheckDoesNotBlockDrain(t *testing.T) {
	origInterval := thinkingCheckInterval
	thinkingCheckInterval = 20 * time.Millisecond
	defer func() { thinkingCheckInterval = origInterval }()

	cfg := &config.Config{Model: "thinker", ContextWindow: 4096}
	dec := &asyncThinkDecider{enabled: true, delay: 1000 * time.Millisecond, loopResult: false}
	ag := New(cfg, nil, tools.NewRegistry(), permissions.NewManager(&config.Config{YesMode: true}), session.New(cfg), &fakeUI{})
	ag.SetDecider(dec)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stream := make(chan llm.Chunk, 32)
	go func() {
		for i := 0; i < 12; i++ {
			stream <- llm.Chunk{Thinking: fmt.Sprintf("step %d reasoning along nicely\n\n", i)}
			time.Sleep(20 * time.Millisecond)
		}
		stream <- llm.Chunk{Delta: "final answer", Done: true}
	}()

	start := time.Now()
	got, _, err := ag.streamAssistantResponse(ctx, cancel, stream)
	elapsed := time.Since(start)

	if err != nil || got != "final answer" {
		t.Fatalf("expected final answer, got %q err=%v", got, err)
	}
	// A synchronous decider call in the timer branch would block >= 1000ms
	// before draining the buffered chunks; async supervision finishes in ~240ms.
	if elapsed > 700*time.Millisecond {
		t.Fatalf("stream drain stalled on decider for %v, expected <700ms", elapsed)
	}
	if dec.calls.Load() < 1 {
		t.Fatal("expected thinking supervision to invoke the decider at least once")
	}
}

func TestThinkingStreamLocalRepetitionRunsWithDeciderEnabled(t *testing.T) {
	origInterval := thinkingCheckInterval
	thinkingCheckInterval = 5 * time.Second
	defer func() { thinkingCheckInterval = origInterval }()

	cfg := &config.Config{Model: "thinker", ContextWindow: 4096}
	dec := &asyncThinkDecider{enabled: true, loopResult: false}
	ag := New(cfg, nil, tools.NewRegistry(), permissions.NewManager(&config.Config{YesMode: true}), session.New(cfg), &fakeUI{})
	ag.SetDecider(dec)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stream := make(chan llm.Chunk, 1)
	stream <- llm.Chunk{Thinking: repeatedThinkingParagraphs}

	_, _, err := ag.streamAssistantResponse(ctx, cancel, stream)
	if !errors.Is(err, ErrThinkingLoopRepeated) {
		t.Fatalf("expected ErrThinkingLoopRepeated with decider enabled, got %v", err)
	}
	if dec.calls.Load() != 0 {
		t.Fatalf("expected local check to catch loop without decider round trip, got %d calls", dec.calls.Load())
	}
}
