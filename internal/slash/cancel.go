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
}

// runCancelCommand implements /cancel N: drop the N-th queued prompt. When no
// prompt is queued the command does nothing at all, which is the point — it is
// only meaningful while quotes are pending.
func runCancelCommand(c *Ctx, args []string) error {
	queue, ok := c.Prompter.(promptQueueController)
	if !ok || queue.QueuedPrompts() == 0 {
		return nil
	}
	st := tui.NewStyle(c.Out)
	if len(args) != 1 {
		fmt.Fprintln(c.Out, "Usage: /cancel <n> (n = the queued prompt number shown above the input)")
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(args[0]))
	if err != nil || n <= 0 {
		fmt.Fprintf(c.Out, "Invalid queued prompt number %q: use /cancel <n>.\n", args[0])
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
