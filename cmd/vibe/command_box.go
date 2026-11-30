package main

import (
	"bytes"
	"os"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/slash"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// commandOutput buffers a slash command's output while reporting the real
// terminal descriptor, so the command's style and width detection keep working
// even though the bytes are held until the command finishes.
type commandOutput struct {
	bytes.Buffer
	fd uintptr
}

func (c *commandOutput) Fd() uintptr { return c.fd }

// boxedPrompter flushes the buffered command output before a command asks the
// user a question, then delegates to the real prompter. It also mirrors the
// prompt-queue methods so /cancel, /top and /push keep working through the
// dispatcher.
type boxedPrompter struct {
	real  slash.InputPrompter
	flush func()
}

func (p *boxedPrompter) GetInput(prompt string) (string, error) {
	p.flush()
	return p.real.GetInput(prompt)
}

func (p *boxedPrompter) QueuedPrompts() int {
	if q, ok := p.real.(interface{ QueuedPrompts() int }); ok {
		return q.QueuedPrompts()
	}
	return 0
}

func (p *boxedPrompter) CancelQueuedPrompt(n int) (string, bool) {
	if q, ok := p.real.(interface {
		CancelQueuedPrompt(int) (string, bool)
	}); ok {
		return q.CancelQueuedPrompt(n)
	}
	return "", false
}

func (p *boxedPrompter) CancelAllQueuedPrompts() int {
	if q, ok := p.real.(interface{ CancelAllQueuedPrompts() int }); ok {
		return q.CancelAllQueuedPrompts()
	}
	return 0
}

func (p *boxedPrompter) TopQueuedPrompt(n int) bool {
	if q, ok := p.real.(interface{ TopQueuedPrompt(int) bool }); ok {
		return q.TopQueuedPrompt(n)
	}
	return false
}

func (p *boxedPrompter) MarkQueuedPromptPriority(n int) (string, bool) {
	if q, ok := p.real.(interface {
		MarkQueuedPromptPriority(int) (string, bool)
	}); ok {
		return q.MarkQueuedPromptPriority(n)
	}
	return "", false
}

// withCommandBox runs one slash command with its output buffered and renders
// the result inside a gray box. It is a no-op when stdout is not a terminal, so
// pipes and logs keep the plain output.
func withCommandBox(c *slash.Ctx, line string, run func() error) error {
	if c == nil || c.Out == nil || !stdoutIsTTY() {
		return run()
	}
	realOut := c.Out
	realPrompter := c.Prompter
	buf := &commandOutput{fd: os.Stdout.Fd()}
	render := func() {
		if buf.Len() == 0 {
			return
		}
		tui.WriteCommandBox(realOut, tui.NewStyle(realOut), slashCommandTitle(line), buf.String())
		buf.Reset()
	}
	c.Out = buf
	if realPrompter != nil {
		c.Prompter = &boxedPrompter{real: realPrompter, flush: render}
	}
	defer func() {
		c.Out = realOut
		// /ui replaces the prompter from inside the command; do not undo it.
		if _, ok := c.Prompter.(*boxedPrompter); ok {
			c.Prompter = realPrompter
		}
	}()
	err := run()
	render()
	return err
}

// dispatchSlashCommand runs a slash command and boxes its output.
func dispatchSlashCommand(c *slash.Ctx, line string) (handled, shouldExit bool, err error) {
	err = withCommandBox(c, line, func() error {
		var runErr error
		handled, shouldExit, runErr = slash.Dispatch(c, line)
		return runErr
	})
	return handled, shouldExit, err
}

// dispatchMidTurnCommand runs a slash command typed while the agent works and
// boxes its output like any other command response.
func dispatchMidTurnCommand(c *slash.Ctx, line string) error {
	return withCommandBox(c, line, func() error {
		_, err := slash.DispatchMidTurn(c, line)
		return err
	})
}

// slashCommandTitle keeps the box label short: the command name, not its
// arguments.
func slashCommandTitle(line string) string {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}
