package agent

import (
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

type commandUI struct {
	coverageUI
	commands []string
	hidden   bool
}

func (c *commandUI) TakeQueuedCommand() (string, bool) {
	if len(c.commands) == 0 {
		return "", false
	}
	line := c.commands[0]
	c.commands = c.commands[1:]
	return line, true
}

func (c *commandUI) RunWithFooterHidden(fn func()) {
	c.hidden = true
	fn()
}

func TestRunQueuedCommandsExecutesAtSafePoint(t *testing.T) {
	ui := &commandUI{commands: []string{"/autocontinue on", "/soul Eres feliz."}}
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionAllowOnce, true)
	ag.SetUI(ui)

	var ran []string
	ag.SetCommandRunner(func(line string) error {
		ran = append(ran, line)
		return nil
	})

	ag.runQueuedCommands()

	if !ui.hidden {
		t.Fatal("a queued command should run with the footer hidden")
	}
	if len(ran) != 2 || ran[0] != "/autocontinue on" || ran[1] != "/soul Eres feliz." {
		t.Fatalf("ran = %#v", ran)
	}
}
