package agent

import (
	"context"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

type priorityUI struct {
	coverageUI
	prompt string
	echoed string
}

func (p *priorityUI) TakePriorityQueuedPrompt() (string, bool) {
	if p.prompt == "" {
		return "", false
	}
	text := p.prompt
	p.prompt = ""
	return text, true
}

func (p *priorityUI) EchoInjectedPrompt(text string) { p.echoed = text }

func TestInjectPriorityPromptAddsUserMessageAndSyncsState(t *testing.T) {
	ui := &priorityUI{prompt: "change the footer color"}
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionAllowOnce, true)
	ag.SetUI(ui)
	ag.mu.Lock()
	ag.work.currentGoal = "old goal"
	ag.work.runContextBlocks = []string{"[RAG Context]\n// stale.go:1-2\nold"}
	ag.mu.Unlock()
	ag.todoWriteTool().Store().Replace([]tools.TodoItem{
		{ID: "1", Content: "create shortcut", Status: tools.TodoStatusPending},
	})

	if !ag.injectPriorityPrompt(context.Background()) {
		t.Fatal("expected the pushed prompt to be injected")
	}
	if ui.echoed != "change the footer color" {
		t.Fatalf("echoed = %q", ui.echoed)
	}
	msgs := ag.sess.Messages()
	if len(msgs) != 1 || msgs[0].Role != "user" || msgs[0].Content != "change the footer color" {
		t.Fatalf("messages = %#v", msgs)
	}
	if got := ag.currentGoalSnapshot(); got != "change the footer color" {
		t.Fatalf("currentGoal = %q, want %q", got, "change the footer color")
	}
	if got := ag.runContextNote(); got != "" {
		t.Fatalf("expected stale runContextBlocks to clear on pushed prompt, got %q", got)
	}
	if !ag.ChecklistPaused() {
		t.Fatal("expected leftover pending TODOs to pause when a new priority prompt arrives")
	}
	if ag.injectPriorityPrompt(context.Background()) {
		t.Fatal("the pushed prompt should be consumed once")
	}
}

func TestInjectPriorityPromptResetsCompletedTodos(t *testing.T) {
	ui := &priorityUI{prompt: "remove the desktop shortcut"}
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionAllowOnce, true)
	ag.SetUI(ui)
	ag.todoWriteTool().Store().Replace([]tools.TodoItem{
		{ID: "1", Content: "create desktop shortcut", Status: tools.TodoStatusCompleted},
	})

	if !ag.injectPriorityPrompt(context.Background()) {
		t.Fatal("expected the pushed prompt to be injected")
	}
	if items := ag.todoWriteTool().Store().Snapshot(); len(items) != 0 {
		t.Fatalf("expected completed TODOs to be cleared, got %#v", items)
	}
	if ag.ChecklistPaused() {
		t.Fatal("completed TODOs must not set checklistPaused")
	}
}
