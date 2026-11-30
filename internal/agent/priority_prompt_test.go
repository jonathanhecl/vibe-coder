package agent

import (
	"testing"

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

func TestInjectPriorityPromptAddsUserMessage(t *testing.T) {
	ui := &priorityUI{prompt: "cambia el color del footer"}
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionAllowOnce, true)
	ag.SetUI(ui)

	if !ag.injectPriorityPrompt() {
		t.Fatal("expected the pushed prompt to be injected")
	}
	if ui.echoed != "cambia el color del footer" {
		t.Fatalf("echoed = %q", ui.echoed)
	}
	msgs := ag.sess.Messages()
	if len(msgs) != 1 || msgs[0].Role != "user" || msgs[0].Content != "cambia el color del footer" {
		t.Fatalf("messages = %#v", msgs)
	}
	if ag.injectPriorityPrompt() {
		t.Fatal("the pushed prompt should be consumed once")
	}
}
