package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func queueModel(prompts ...string) hybridInputModel {
	return newHybridInputModel("> ", StatusInfo{}, nil, nil, 100).withQueue(prompts)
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
	if len(m.queue) != 1 || m.queue[0] != "primero" {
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
	if len(m.queue) != 1 || m.queue[0] != "viejo" {
		t.Fatalf("queue must survive a typed send: %#v", m.queue)
	}
}

// Ctrl+X discards the selection and Ctrl+O loads it for editing.
func TestQueuedPromptDiscardAndEdit(t *testing.T) {
	m := queueModel("a", "b")
	m = pressKey(t, m, tea.KeyCtrlX)
	if len(m.queue) != 1 || m.queue[0] != "b" {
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

// /push, /edit and /cancel typed in the composer act on the queue and keep the
// composer open; they never submit.
func TestComposerQueueCommands(t *testing.T) {
	m := queueModel("uno", "dos", "tres")

	m.buf = []rune("/push 3")
	m.cursor = len(m.buf)
	m = pressKey(t, m, tea.KeyEnter)
	if m.submitted {
		t.Fatal("/push must not submit")
	}
	if len(m.queue) != 3 || m.queue[0] != "tres" || m.queue[1] != "uno" || m.queue[2] != "dos" {
		t.Fatalf("queue after /push = %#v", m.queue)
	}
	if m.notice == "" {
		t.Fatal("expected a notice for /push")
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
	if len(m.queue) != 2 || m.queue[0] != "uno" || m.queue[1] != "dos" {
		t.Fatalf("queue after /edit = %#v", m.queue)
	}

	m.buf = []rune("/cancel 1")
	m.cursor = len(m.buf)
	m = pressKey(t, m, tea.KeyEnter)
	if m.submitted {
		t.Fatal("/cancel must not submit")
	}
	if len(m.queue) != 1 || m.queue[0] != "dos" {
		t.Fatalf("queue after /cancel = %#v", m.queue)
	}
	if m.value() != "" {
		t.Fatalf("buffer after /cancel = %q, want empty", m.value())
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
