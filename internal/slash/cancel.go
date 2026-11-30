package slash

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// promptQueueController is the slice of the UI that owns the prompts typed while
// the agent works. Kept local so alternate UIs and test fakes stay untouched.
type promptQueueController interface {
	QueuedPrompts() int
	CancelQueuedPrompt(n int) (string, bool)
	CancelAllQueuedPrompts() int
	TopQueuedPrompt(n int) bool
	MarkQueuedPromptPriority(n int) (string, bool)
}

// runCancelCommand implements /cancel N and /cancel all: drop the N-th queued
// prompt or every queued prompt. When no prompt is queued the command does
// nothing at all, which is the point — it is only meaningful while prompts are
// pending.
func runCancelCommand(c *Ctx, args []string) error {
	queue, ok := c.Prompter.(promptQueueController)
	if !ok || queue.QueuedPrompts() == 0 {
		return nil
	}
	st := tui.NewStyle(c.Out)
	if len(args) != 1 {
		fmt.Fprintln(c.Out, "Usage: /cancel <n|all> (n = the queued prompt number shown above the input)")
		return nil
	}
	arg := strings.ToLower(strings.TrimSpace(args[0]))
	if arg == "all" || arg == "*" {
		count := queue.CancelAllQueuedPrompts()
		if count == 0 {
			return nil
		}
		fmt.Fprintf(c.Out, "%s\n", st.Yellow(fmt.Sprintf("Cancelled all %d queued prompts", count)))
		return nil
	}
	n, err := strconv.Atoi(arg)
	if err != nil || n <= 0 {
		fmt.Fprintf(c.Out, "Invalid queued prompt number %q: use /cancel <n|all>.\n", args[0])
		return nil
	}
	text, removed := queue.CancelQueuedPrompt(n)
	if !removed {
		fmt.Fprintf(c.Out, "No queued prompt #%d (%d queued).\n", n, queue.QueuedPrompts())
		return nil
	}
	line := strings.Join(strings.Fields(strings.SplitN(text, "\n", 2)[0]), " ")
	fmt.Fprintf(c.Out, "%s\n", st.Yellow(fmt.Sprintf("Cancelled queued prompt #%d: %s", n, line)))
	return nil
}

// runTopCommand implements /top N: bring the N-th queued prompt to the top of
// the list so it is the next one to run. Like /cancel it is a silent no-op when
// nothing is queued.
func runTopCommand(c *Ctx, args []string) error {
	queue, ok := c.Prompter.(promptQueueController)
	if !ok || queue.QueuedPrompts() == 0 {
		return nil
	}
	st := tui.NewStyle(c.Out)
	if len(args) != 1 {
		fmt.Fprintln(c.Out, "Usage: /top <n> (n = the queued prompt number shown above the input)")
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(args[0]))
	if err != nil || n <= 0 {
		fmt.Fprintf(c.Out, "Invalid queued prompt number %q: use /top <n>.\n", args[0])
		return nil
	}
	if !queue.TopQueuedPrompt(n) {
		fmt.Fprintf(c.Out, "No queued prompt #%d (%d queued).\n", n, queue.QueuedPrompts())
		return nil
	}
	fmt.Fprintf(c.Out, "%s\n", st.Yellow(fmt.Sprintf("Moved queued prompt #%d to the top", n)))
	return nil
}

// runPushCommand implements /push N: flag the N-th queued prompt to run at the
// next safe point in the current turn, right after a tool call or a thinking
// block closes, instead of waiting for the turn to end. The prompt stays in the
// queue (painted yellow) until the agent takes it. Like /cancel it is a silent
// no-op when nothing is queued.
func runPushCommand(c *Ctx, args []string) error {
	queue, ok := c.Prompter.(promptQueueController)
	if !ok || queue.QueuedPrompts() == 0 {
		return nil
	}
	st := tui.NewStyle(c.Out)
	if len(args) != 1 {
		fmt.Fprintln(c.Out, "Usage: /push <n> (n = the queued prompt number shown above the input)")
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(args[0]))
	if err != nil || n <= 0 {
		fmt.Fprintf(c.Out, "Invalid queued prompt number %q: use /push <n>.\n", args[0])
		return nil
	}
	text, ok := queue.MarkQueuedPromptPriority(n)
	if !ok {
		fmt.Fprintf(c.Out, "No queued prompt #%d (%d queued).\n", n, queue.QueuedPrompts())
		return nil
	}
	line := strings.Join(strings.Fields(strings.SplitN(text, "\n", 2)[0]), " ")
	fmt.Fprintf(c.Out, "%s\n", st.Yellow(fmt.Sprintf("Pushed queued prompt #%d to run at the next step: %s", n, line)))
	return nil
}

// runEditQueuedCommand exists only as a dispatch fallback: /edit N is handled by
// the prompt line and the composer themselves, because it has to load the text
// into the input box. Reaching here means there is no queue to edit, so it is a
// no-op.
func runEditQueuedCommand(c *Ctx, _ []string) error {
	return nil
}
