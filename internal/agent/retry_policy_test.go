package agent

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

func TestDecideChatRetryPolicy(t *testing.T) {
	t.Parallel()
	ag := &Agent{cfg: &config.Config{ContextWindow: 4096}}

	t.Run("generic stream error stops immediately", func(t *testing.T) {
		t.Parallel()
		st := newRetryState()
		dec := ag.decideChatRetry(errors.New("stream failed"), st)
		if dec.action != retryStop || dec.fatal == nil {
			t.Fatalf("generic stream error must stop, got %+v", dec)
		}
	})

	t.Run("non-retryable 4xx stops immediately", func(t *testing.T) {
		t.Parallel()
		st := newRetryState()
		dec := ag.decideChatRetry(errors.New("http 400: invalid request"), st)
		if dec.action != retryStop || dec.fatal == nil {
			t.Fatalf("400 must stop, got %+v", dec)
		}
	})

	t.Run("transient status uses shared retry budget", func(t *testing.T) {
		t.Parallel()
		st := newRetryState()
		err := errors.New("http 500: internal error")
		for i, want := range []retryAction{retryTransient, retryTransient, retryStop} {
			dec := ag.decideChatRetry(err, st)
			if dec.action != want {
				t.Fatalf("call %d action = %v, want %v", i+1, dec.action, want)
			}
			if want == retryTransient && dec.delay == 0 {
				t.Fatalf("transient retry must have a backoff delay")
			}
		}
	})

	t.Run("overflow compacts once then stops", func(t *testing.T) {
		t.Parallel()
		st := newRetryState()
		err := errors.New("Context window exceeded")
		if dec := ag.decideChatRetry(err, st); dec.action != retryCompact {
			t.Fatalf("first overflow action = %v, want compact", dec.action)
		}
		dec := ag.decideChatRetry(err, st)
		if dec.action != retryStop || !IsContextOverflowErr(dec.fatal) {
			t.Fatalf("second overflow must be fatal, got %+v", dec)
		}
	})

	t.Run("empty reply retries once with reminder then stops", func(t *testing.T) {
		t.Parallel()
		st := newRetryState()
		err := emptyAssistantResponseErr()
		dec := ag.decideChatRetry(err, st)
		if dec.action != retrySame || !strings.Contains(dec.reminder, "no visible answer") {
			t.Fatalf("first empty reply decision = %+v", dec)
		}
		dec = ag.decideChatRetry(err, st)
		if dec.action != retryStop || !IsEmptyAssistantResponseErr(dec.fatal) {
			t.Fatalf("second empty reply must stop, got %+v", dec)
		}
	})

	t.Run("reasoning-only empty reply disables thinking once", func(t *testing.T) {
		t.Parallel()
		st := newRetryState()
		err := errors.New("empty assistant response (no assistant text or tool call; model may have only emitted thinking)")
		dec := ag.decideChatRetry(err, st)
		if dec.action != retryDisableThinking || !dec.disableThinking {
			t.Fatalf("reasoning-only decision = %+v", dec)
		}
		if dec = ag.decideChatRetry(err, st); dec.action != retryStop {
			t.Fatalf("second reasoning-only reply must stop, got %+v", dec)
		}
	})

	t.Run("busy wait does not consume transient budget", func(t *testing.T) {
		t.Parallel()
		st := newRetryState()
		err := errors.New("Model is busy. Retry shortly.")
		for i := 0; i < 3; i++ {
			dec := ag.decideChatRetry(err, st)
			if dec.action != retryBusy {
				t.Fatalf("busy call %d action = %v, want retryBusy", i+1, dec.action)
			}
		}
		if st.transientUsed != 0 {
			t.Fatalf("busy waits consumed transient budget: %d", st.transientUsed)
		}
	})

	t.Run("thinking loop resets then stops at limit", func(t *testing.T) {
		t.Parallel()
		st := newRetryState()
		if dec := ag.decideChatRetry(ErrThinkingLoopRepeated, st); dec.action != retryResetThinking {
			t.Fatalf("first loop action = %v, want reset", dec.action)
		}
		dec := ag.decideChatRetry(ErrThinkingLoopRepeated, st)
		if dec.action != retryStop || !IsThinkingLoopLimitErr(dec.fatal) {
			t.Fatalf("second loop must hit limit, got %+v", dec)
		}
	})
}

func TestClassifyTurnRetry(t *testing.T) {
	t.Parallel()
	if got := ClassifyTurnRetry(emptyAssistantResponseErr()); got != TurnRetryAskUser {
		t.Fatalf("empty response classified as %q, want ask_user", got)
	}
	if got := ClassifyTurnRetry(errors.New("http 500: boom")); got != TurnRetryStop {
		t.Fatalf("hard error classified as %q, want stop", got)
	}
}

type countingStreamErrClient struct {
	fakeClient
	calls int32
}

func (c *countingStreamErrClient) Chat(context.Context, llm.ChatRequest) (<-chan llm.Chunk, error) {
	atomic.AddInt32(&c.calls, 1)
	ch := make(chan llm.Chunk, 1)
	ch <- llm.Chunk{Err: errors.New("stream failed"), Done: true}
	close(ch)
	return ch, nil
}

func TestChatOnceDoesNotRetryGenericStreamError(t *testing.T) {
	client := &countingStreamErrClient{}
	ag := newChatErrAgent(t, client, false)
	if _, _, err := ag.chatOnce(context.Background()); err == nil {
		t.Fatal("expected the stream error to be returned")
	}
	if calls := atomic.LoadInt32(&client.calls); calls != 1 {
		t.Fatalf("generic stream error was retried: %d Chat calls, want 1", calls)
	}
}

func TestChatOnceEmptyReplyUsesSingleRetry(t *testing.T) {
	client := &emptyReplyClient{}
	ag := newChatErrAgent(t, client, false)
	if _, _, err := ag.chatOnce(context.Background()); !IsEmptyAssistantResponseErr(err) {
		t.Fatalf("expected empty response error, got %v", err)
	}
	if client.calls != 2 {
		t.Fatalf("empty reply calls = %d, want initial + single retry (2)", client.calls)
	}
}

type inbandThinkingClient struct {
	fakeClient
	calls int32
}

func (c *inbandThinkingClient) Chat(context.Context, llm.ChatRequest) (<-chan llm.Chunk, error) {
	atomic.AddInt32(&c.calls, 1)
	ch := make(chan llm.Chunk, 1)
	ch <- llm.Chunk{Delta: "<think>still planning without answering</think>", Done: true}
	close(ch)
	return ch, nil
}

func TestRunInBandThinkingWithPendingTodosStopsWithinBudget(t *testing.T) {
	client := &inbandThinkingClient{}
	ag := newCoverageAgent(t, client, tui.DecisionAllowOnce, true)
	tw, ok := ag.reg.Get("TodoWrite").(*tools.TodoWriteTool)
	if !ok || tw == nil {
		t.Fatal("TodoWrite tool not available")
	}
	seed := tw.Execute(context.Background(), map[string]any{
		"todos": []any{
			map[string]any{"id": "step-1", "content": "Create startup script", "status": "pending"},
		},
	})
	if seed.IsError {
		t.Fatalf("failed to seed todo store: %s", seed.Output)
	}

	err := ag.Run(context.Background(), "continue")
	if err == nil {
		t.Fatal("expected an error when replies keep having no visible answer")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "pending todos") {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls := atomic.LoadInt32(&client.calls); calls != 2 {
		t.Fatalf("reasoning-only TODO loop made %d calls, want 2 (no reset before TODOs branch)", calls)
	}
}
