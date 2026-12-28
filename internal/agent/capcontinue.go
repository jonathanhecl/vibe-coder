package agent

import (
	"fmt"
	"time"
)

// capPromptPrefix marks the runtime's wrap-up turns after a per-turn step cap.
// It keeps goal resolution and the user anchor pointing at the real request
// instead of the synthetic convergence text.
const capPromptPrefix = "[cap]"

// CapContinuationTurns is how many automatic wrap-up turns a per-turn step cap
// earns. The first asks the model to converge on the smallest verifiable
// change; the second is the handoff, in plain text, with no tool calls.
const CapContinuationTurns = 2

// CapContinuationPrompt builds the follow-up a capped turn receives. The cap
// error alone tells the model nothing it did not already know, so a plain
// "continue" reproduces the spend that exhausted the budget. This prompt names
// the cost and changes the goal of the turn: land the work, then hand off.
//
// turn is 1-based. A value past CapContinuationTurns is clamped to the last
// step, because the handoff text is still the right instruction there.
func (a *Agent) CapContinuationPrompt(turn int) string {
	if turn < 1 {
		turn = 1
	}
	if turn > CapContinuationTurns {
		turn = CapContinuationTurns
	}
	spent := fmt.Sprintf("%d steps", MaxIterations)
	if a != nil {
		if elapsed := a.turnElapsed(); elapsed > 0 {
			spent += fmt.Sprintf(" in %s", elapsed)
		}
		if calls := a.ToolCallsThisTurn(); calls > 0 {
			spent += fmt.Sprintf(", %d tool calls", calls)
		}
	}
	open := ""
	if a != nil {
		if pending := a.PendingTodoCount(); pending > 0 {
			open = fmt.Sprintf(" The checklist still has %d open item(s).", pending)
			if next := a.nextPendingTodo(); next != "" {
				open += fmt.Sprintf(" Next: %q.", next)
			}
		}
	}
	if turn == 1 {
		return fmt.Sprintf(
			"%s Your previous turn spent its whole step budget (%s) and stopped before finishing. "+
				"The runtime continued the same request for you, so nothing is lost.%s "+
				"Do not start new investigation: no re-reads of files you already covered and no new searches for context you already have. "+
				"Converge now: finish the smallest change that moves the request forward, verify it once, then reply with a short plain-text summary of what is done and what remains.",
			capPromptPrefix, spent, open,
		)
	}
	return fmt.Sprintf(
		"%s The step budget ran out again after the wrap-up turn (%s), so this turn is the handoff, not new work: do not call tools.%s "+
			"Reply in plain text, in this order: Done (what is finished and verified), Remaining (what is not, and why), Next (the single next action, naming the exact file or command). "+
			"If the request is actually complete, say so in Done and leave the other two sections empty.",
		capPromptPrefix, spent, open,
	)
}

// turnElapsed is how long the last Run took, or 0 when no turn has started.
func (a *Agent) turnElapsed() time.Duration {
	if a.guards.started.IsZero() {
		return 0
	}
	return time.Since(a.guards.started).Round(time.Second)
}
