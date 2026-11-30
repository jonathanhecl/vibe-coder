package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func queueModel(prompts ...string) hybridInputModel {
	queue := make([]QueuedPrompt, len(prompts))
	for i, prompt := range prompts {
		queue[i] = QueuedPrompt{Text: prompt}
	}
	return newHybridInputModel("> ", StatusInfo{}, nil, nil, 100).withQueue(queue)
}

func pressKey(t *testing.T, m hybridInputModel, key tea.KeyType) hybridInputModel {
	t.Helper()
	next, _ := m.Update(tea.KeyMsg{Type: key})
	model, ok := next.(hybridInputModel)
	if !ok {
		t.Fatalf("Update returned %T", next)
	}
	return model
}

// Enter on an empty line runs the selected queued prompt; the rest of the queue
// stays for the next prompt instead of being dropped.
func TestQueuedPromptRunsOnEmptyEnter(t *testing.T) {
	m := queueModel("primero", "segundo")
	m = pressKey(t, m, tea.KeyCtrlN)
	if m.queueIdx != 1 {
		t.Fatalf("selected=%d, want 1", m.queueIdx)
	}

	m = pressKey(t, m, tea.KeyEnter)
	if !m.submitted {
		t.Fatal("Enter must submit the selected queued prompt")
	}
	if got := m.value(); got != "segundo" {
		t.Fatalf("value=%q, want the second queued prompt", got)
	}
	if len(m.queue) != 1 || m.queue[0].Text != "primero" {
		t.Fatalf("remaining queue=%#v", m.queue)
	}
}

// A non-empty input line keeps priority: the queue is untouched.
func TestQueuedPromptDoesNotHijackTypedInput(t *testing.T) {
	m := queueModel("viejo")
	m = pressKey(t, m, tea.KeyRunes)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("nuevo")})
	m = next.(hybridInputModel)

	m = pressKey(t, m, tea.KeyEnter)
	if got := m.value(); got != "nuevo" {
		t.Fatalf("value=%q, want the typed line", got)
	}
	if len(m.queue) != 1 || m.queue[0].Text != "viejo" {
		t.Fatalf("queue must survive a typed send: %#v", m.queue)
	}
}

// Ctrl+X discards the selection and Ctrl+O loads it for editing.
func TestQueuedPromptDiscardAndEdit(t *testing.T) {
	m := queueModel("a", "b")
	m = pressKey(t, m, tea.KeyCtrlX)
	if len(m.queue) != 1 || m.queue[0].Text != "b" {
		t.Fatalf("after discard queue=%#v", m.queue)
	}

	m = pressKey(t, m, tea.KeyCtrlO)
	if m.value() != "b" {
		t.Fatalf("Ctrl+O must load the prompt for editing, got %q", m.value())
	}
	if len(m.queue) != 0 {
		t.Fatalf("an edited prompt must leave the queue so it cannot send twice: %#v", m.queue)
	}
}

// The queue is visible above the footer, with the selected entry marked.
func TestQueuedPromptsRender(t *testing.T) {
	m := queueModel("arreglá el test", "después documentá")
	m = pressKey(t, m, tea.KeyCtrlN)

	view := m.View()
	for _, want := range []string{"queued", "2/2", "arreglá el test", "después documentá", "›"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
}

// /top, /push, /edit and /cancel typed in the composer act on the queue and
// keep the composer open; they never submit.
func TestComposerQueueCommands(t *testing.T) {
	m := queueModel("uno", "dos", "tres")

	// /top moves a prompt to the front without submitting.
	m.buf = []rune("/top 3")
	m.cursor = len(m.buf)
	m = pressKey(t, m, tea.KeyEnter)
	if m.submitted {
		t.Fatal("/top must not submit")
	}
	if len(m.queue) != 3 || m.queue[0].Text != "tres" || m.queue[1].Text != "uno" || m.queue[2].Text != "dos" {
		t.Fatalf("queue after /top = %#v", m.queue)
	}

	// /push flags priority and keeps the order.
	m.buf = []rune("/push 2")
	m.cursor = len(m.buf)
	m = pressKey(t, m, tea.KeyEnter)
	if m.submitted {
		t.Fatal("/push must not submit")
	}
	if len(m.queue) != 3 || m.queue[0].Text != "tres" || m.queue[1].Text != "uno" || m.queue[2].Text != "dos" {
		t.Fatalf("queue after /push = %#v", m.queue)
	}
	if m.queue[0].Priority || !m.queue[1].Priority || m.queue[2].Priority {
		t.Fatalf("priority after /push = %#v", m.queue)
	}
	if !strings.Contains(m.notice, "Pushed #2") {
		t.Fatalf("notice after /push = %q", m.notice)
	}

	m.buf = []rune("/edit 1")
	m.cursor = len(m.buf)
	m = pressKey(t, m, tea.KeyEnter)
	if m.submitted {
		t.Fatal("/edit must not submit")
	}
	if got := m.value(); got != "tres" {
		t.Fatalf("buffer after /edit = %q, want the queued text", got)
	}
	if len(m.queue) != 2 || m.queue[0].Text != "uno" || m.queue[1].Text != "dos" {
		t.Fatalf("queue after /edit = %#v", m.queue)
	}

	m.buf = []rune("/cancel 1")
	m.cursor = len(m.buf)
	m = pressKey(t, m, tea.KeyEnter)
	if m.submitted {
		t.Fatal("/cancel must not submit")
	}
	if len(m.queue) != 1 || m.queue[0].Text != "dos" {
		t.Fatalf("queue after /cancel = %#v", m.queue)
	}
	if m.value() != "" {
		t.Fatalf("buffer after /cancel = %q, want empty", m.value())
	}
}

// /cancel all clears every queued prompt without submitting.
func TestComposerCancelAll(t *testing.T) {
	m := queueModel("uno", "dos", "tres")

	m.buf = []rune("/cancel all")
	m.cursor = len(m.buf)
	m = pressKey(t, m, tea.KeyEnter)
	if m.submitted {
		t.Fatal("/cancel all must not submit")
	}
	if len(m.queue) != 0 {
		t.Fatalf("queue after /cancel all = %#v, want empty", m.queue)
	}
	if m.value() != "" {
		t.Fatalf("buffer after /cancel all = %q, want empty", m.value())
	}
	if !strings.Contains(m.notice, "Cancelled all 3") {
		t.Fatalf("notice after /cancel all = %q", m.notice)
	}
}

// A normal line still submits.
func TestComposerNormalLineStillSubmits(t *testing.T) {
	m := queueModel("uno")
	m.buf = []rune("hola")
	m.cursor = len(m.buf)
	m = pressKey(t, m, tea.KeyEnter)
	if !m.submitted || m.value() != "hola" {
		t.Fatalf("submitted=%t value=%q", m.submitted, m.value())
	}
}
