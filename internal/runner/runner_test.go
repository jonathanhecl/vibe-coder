package runner

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/agent"
	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

type stubLLM struct {
	replies []llm.Chunk
	err     error
}

func (s *stubLLM) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	if s.err != nil {
		return nil, s.err
	}
	ch := make(chan llm.Chunk, len(s.replies)+1)
	for _, c := range s.replies {
		ch <- c
	}
	close(ch)
	return ch, nil
}

func (s *stubLLM) ChatSync(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{}, s.err
}

func (s *stubLLM) Tags(ctx context.Context) ([]llm.Model, error) { return nil, nil }
func (s *stubLLM) Version(ctx context.Context) (string, error)   { return "test", nil }
func (s *stubLLM) Pull(ctx context.Context, model string, progress func(llm.PullEvent)) error {
	return nil
}

func newTestRunner(t *testing.T, cli llm.Client) (*Runner, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		Cwd:           dir,
		ConfigDir:     dir,
		StateDir:      dir,
		SessionsDir:   dir,
		Temporal:      true,
		Model:         "stub:1b",
		ContextWindow: 8192,
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(cfg)
	ui := tui.NewPlain()
	ag := agent.New(cfg, cli, reg, perm, sess, ui)
	var out, errBuf bytes.Buffer
	r := New(cfg, sess, ag, ui, Hooks{
		Out:   &out,
		Err:   &errBuf,
		IsTTY: func() bool { return false },
	})
	return r, &out, &errBuf
}

func TestAutoContinueEligibilityAndReasons(t *testing.T) {
	t.Parallel()
	r, _, _ := newTestRunner(t, &stubLLM{})

	if r.AutoContinueEligible(nil) {
		t.Fatal("fresh agent should not be eligible")
	}
	if got := r.AutoContinueStopReason(nil); got != "" {
		t.Fatalf("expected empty stop reason, got %q", got)
	}

	r.Agent.EnterPlanMode()
	if got := r.AutoContinueStopReason(nil); !strings.Contains(got, "interactive") {
		t.Fatalf("expected interactive reason in plan mode, got %q", got)
	}
	r.Agent.ExitPlanMode()

	if r.AutoContinueEligible(agent.ErrTurnCancelled) {
		t.Fatal("cancelled turn must not be eligible")
	}
	if got := r.AutoContinueStopReason(errors.New("boom")); !strings.Contains(got, "error") {
		t.Fatalf("expected error reason, got %q", got)
	}
}

func TestFinishTurnWithStepCapWrapUpAndTurnCap(t *testing.T) {
	t.Parallel()

	t.Run("step cap runs wrap-up turns with auto-continue off", func(t *testing.T) {
		t.Parallel()
		r, out, _ := newTestRunner(t, &stubLLM{})
		r.Agent.StartMission("finish task")
		r.Agent.BlockActiveMission("") // ensure not blocked
		r.Agent.ResumeMission()
		stepCap := errors.New("iteration cap reached (50): stopped")
		var prompts []string
		err := r.FinishTurnWith(context.Background(), stepCap, func(prompt string) error {
			prompts = append(prompts, prompt)
			if len(prompts) >= capAutoContinueTurns {
				return nil
			}
			return stepCap
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(prompts) != capAutoContinueTurns {
			t.Fatalf("got %d wrap-up turns, want %d", len(prompts), capAutoContinueTurns)
		}
		if !strings.Contains(out.String(), "[wrap-up]") {
			t.Fatalf("expected wrap-up log in output, got %q", out.String())
		}
	})

	t.Run("respects AutoContinueTurnCap", func(t *testing.T) {
		t.Parallel()
		r, _, errBuf := newTestRunner(t, &stubLLM{})
		r.Cfg.AutoContinue = true
		r.AutoContinueTurnCap = 2
		r.Agent.StartMission("long task")
		stepCap := errors.New("iteration cap reached (50): stopped")
		runs := 0
		_ = r.FinishTurnWith(context.Background(), stepCap, func(string) error {
			runs++
			return stepCap
		})
		if runs != 2 {
			t.Fatalf("runs = %d, want 2", runs)
		}
		if !strings.Contains(errBuf.String(), "paused after 2 turns") {
			t.Fatalf("expected cap pause message, got %q", errBuf.String())
		}
	})
}

func TestRunTurnWithEmptyRetryInteractiveDeclineAndNonTTY(t *testing.T) {
	t.Parallel()

	t.Run("non-TTY returns empty error immediately", func(t *testing.T) {
		t.Parallel()
		r, _, _ := newTestRunner(t, &stubLLM{replies: []llm.Chunk{{Done: true}}})
		err := r.RunTurnWithEmptyRetry(context.Background(), "hi")
		if !agent.IsEmptyAssistantResponseErr(err) {
			t.Fatalf("expected empty response error, got %v", err)
		}
	})

	t.Run("TTY decline ends cleanly with notice", func(t *testing.T) {
		t.Parallel()
		r, out, _ := newTestRunner(t, &stubLLM{replies: []llm.Chunk{{Done: true}}})
		r.Hooks.IsTTY = func() bool { return true }
		r.Hooks.AskRetry = func(string) (string, error) { return "n", nil }
		err := r.RunTurnWithEmptyRetry(context.Background(), "hi")
		if err != nil {
			t.Fatalf("expected nil after decline, got %v", err)
		}
		if !strings.Contains(out.String(), "No retry requested") {
			t.Fatalf("expected decline notice, got %q", out.String())
		}
	})
}

func TestRunPromptNilAgentReturnsError(t *testing.T) {
	t.Parallel()
	r := New(nil, nil, nil, nil, Hooks{})
	if err := r.RunPrompt(context.Background(), "hello"); err == nil {
		t.Fatal("expected error when agent is nil")
	}
}
