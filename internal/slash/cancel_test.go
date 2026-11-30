package slash

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

// fakeQueue is a Prompter that also owns the prompt queue, mirroring the TUI.
type fakeQueue struct {
	items    []string
	priority []bool
}

func newFakeQueue(items ...string) *fakeQueue {
	return &fakeQueue{items: items, priority: make([]bool, len(items))}
}

func (f *fakeQueue) GetInput(string) (string, error) { return "", nil }
func (f *fakeQueue) QueuedPrompts() int              { return len(f.items) }
func (f *fakeQueue) TopQueuedPrompt(n int) bool {
	if n < 1 || n > len(f.items) {
		return false
	}
	item, prio := f.items[n-1], f.priority[n-1]
	f.items = append([]string{item}, append(f.items[:n-1], f.items[n:]...)...)
	f.priority = append([]bool{prio}, append(f.priority[:n-1], f.priority[n:]...)...)
	return true
}

func (f *fakeQueue) MarkQueuedPromptPriority(n int) (string, bool) {
	if n < 1 || n > len(f.items) {
		return "", false
	}
	f.priority[n-1] = true
	return f.items[n-1], true
}

func (f *fakeQueue) CancelAllQueuedPrompts() int {
	count := len(f.items)
	f.items = nil
	f.priority = nil
	return count
}

func (f *fakeQueue) CancelQueuedPrompt(n int) (string, bool) {
	if n < 1 || n > len(f.items) {
		return "", false
	}
	text := f.items[n-1]
	f.items = append(f.items[:n-1], f.items[n:]...)
	f.priority = append(f.priority[:n-1], f.priority[n:]...)
	return text, true
}

func newCancelCtx(items ...string) (*Ctx, *bytes.Buffer) {
	var out bytes.Buffer
	cfg := &config.Config{Cwd: "/tmp"}
	return &Ctx{Cfg: cfg, Out: &out, Prompter: newFakeQueue(items...)}, &out
}

func TestCancelCommandRemovesQueuedPrompt(t *testing.T) {
	t.Parallel()
	ctx, out := newCancelCtx("primero", "segundo")

	handled, exit, err := Dispatch(ctx, "/cancel 2")
	if err != nil || !handled || exit {
		t.Fatalf("unexpected result: handled=%t exit=%t err=%v", handled, exit, err)
	}
	queue := ctx.Prompter.(*fakeQueue)
	if len(queue.items) != 1 || queue.items[0] != "primero" {
		t.Fatalf("queue=%#v", queue.items)
	}
	if !strings.Contains(out.String(), "Cancelled queued prompt #2: segundo") {
		t.Fatalf("unexpected output: %q", out.String())
	}
}

func TestCancelAllCommandClearsQueue(t *testing.T) {
	t.Parallel()
	ctx, out := newCancelCtx("uno", "dos", "tres")

	if _, _, err := Dispatch(ctx, "/cancel all"); err != nil {
		t.Fatal(err)
	}
	queue := ctx.Prompter.(*fakeQueue)
	if len(queue.items) != 0 {
		t.Fatalf("queue after /cancel all = %#v, want empty", queue.items)
	}
	if !strings.Contains(out.String(), "Cancelled all 3 queued prompts") {
		t.Fatalf("unexpected output: %q", out.String())
	}
}

func TestCancelAllAcceptsStar(t *testing.T) {
	t.Parallel()
	ctx, _ := newCancelCtx("uno")

	if _, _, err := Dispatch(ctx, "/cancel *"); err != nil {
		t.Fatal(err)
	}
	if queue := ctx.Prompter.(*fakeQueue); len(queue.items) != 0 {
		t.Fatalf("queue after /cancel * = %#v, want empty", queue.items)
	}
}

// With nothing queued the command is a silent no-op, by design.
func TestCancelCommandWithoutQueueDoesNothing(t *testing.T) {
	t.Parallel()
	ctx, out := newCancelCtx()

	if _, _, err := Dispatch(ctx, "/cancel 2"); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("expected silence, got %q", out.String())
	}
}

func TestCancelCommandValidation(t *testing.T) {
	t.Parallel()
	ctx, out := newCancelCtx("uno")

	if _, _, err := Dispatch(ctx, "/cancel"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Usage: /cancel <n|all>") {
		t.Fatalf("expected usage, got %q", out.String())
	}

	out.Reset()
	if _, _, err := Dispatch(ctx, "/cancel 9"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No queued prompt #9") {
		t.Fatalf("expected range error, got %q", out.String())
	}
}

func TestTopCommandMovesPromptToTop(t *testing.T) {
	t.Parallel()
	ctx, out := newCancelCtx("uno", "dos", "tres")

	if _, _, err := Dispatch(ctx, "/top 3"); err != nil {
		t.Fatal(err)
	}
	queue := ctx.Prompter.(*fakeQueue)
	if len(queue.items) != 3 || queue.items[0] != "tres" || queue.items[1] != "uno" || queue.items[2] != "dos" {
		t.Fatalf("queue=%#v", queue.items)
	}
	if !strings.Contains(out.String(), "Moved queued prompt #3 to the top") {
		t.Fatalf("unexpected output: %q", out.String())
	}
}

func TestPushCommandMarksPriority(t *testing.T) {
	t.Parallel()
	ctx, out := newCancelCtx("uno", "dos", "tres")

	if _, _, err := Dispatch(ctx, "/push 2"); err != nil {
		t.Fatal(err)
	}
	queue := ctx.Prompter.(*fakeQueue)
	if len(queue.items) != 3 || queue.items[0] != "uno" || queue.items[1] != "dos" || queue.items[2] != "tres" {
		t.Fatalf("push must not reorder the queue: %#v", queue.items)
	}
	if queue.priority[0] || !queue.priority[1] || queue.priority[2] {
		t.Fatalf("priority=%#v, want only #2", queue.priority)
	}
	if !strings.Contains(out.String(), "Pushed queued prompt #2 to run at the next step: dos") {
		t.Fatalf("unexpected output: %q", out.String())
	}
}

func TestPushCommandWithoutQueueIsSilent(t *testing.T) {
	t.Parallel()
	ctx, out := newCancelCtx()
	if _, _, err := Dispatch(ctx, "/push 2"); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("expected silence, got %q", out.String())
	}
}
