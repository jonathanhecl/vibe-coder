package agent

import (
	"fmt"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/prompt"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

// progressPromptBlock renders a compact, durable summary of the checklist and
// tasks. It rides in the trailing runtime-state note (rebuilt every
// request), so unlike transcript notes it can never be summarized away by
// compaction — the model always knows what is done and what remains on a
// long run.
func (a *Agent) progressPromptBlock() string {
	if a.isChecklistPaused() {
		return ""
	}
	tw := a.todoWriteTool()
	total, done, pending := 0, 0, 0
	var next []string
	if tw != nil {
		for _, it := range tw.Store().Snapshot() {
			if !isMeaningfulTodoContent(it.Content) {
				continue
			}
			total++
			switch it.Status {
			case tools.TodoStatusCompleted:
				done++
			case tools.TodoStatusPending, tools.TodoStatusInProgress:
				pending++
				if len(next) < 5 {
					mark := ""
					if it.Status == tools.TodoStatusInProgress {
						mark = " (in progress)"
					}
					next = append(next, fmt.Sprintf("%s: %s%s", it.ID, it.Content, mark))
				}
			}
		}
	}

	if total == 0 || pending == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("# Work Progress (durable)\n")
	fmt.Fprintf(&b, "Checklist: %d total, %d done, %d pending\n", total, done, pending)
	if len(next) > 0 {
		b.WriteString("Next steps:\n")
		for _, item := range next {
			b.WriteString("- ")
			b.WriteString(item)
			b.WriteString("\n")
		}
	}
	b.WriteString("Continue top to bottom and mark items completed as they finish.")
	return strings.TrimSpace(b.String())
}

// goalAnchorToolCallThreshold delays repeating the user's goal as a trailing
// user-role reminder until enough tool calls have accumulated that the original
// prompt sits far back in the transcript. Short multi-batch read turns keep the
// prompt close on the wire, and injecting a trailing user reminder right after
// the first tool call triggers repeated turn-opening preambles.
const goalAnchorToolCallThreshold = 15

func (a *Agent) wireContextCompressed() bool {
	if a == nil || a.sess == nil {
		return false
	}
	gen := a.sess.Generation()
	a.wire.mu.Lock()
	defer a.wire.mu.Unlock()
	return a.wire.state.set && a.wire.state.gen == gen && (a.wire.state.start > 0 || a.wire.state.maskBefore > 0)
}

// shouldAnchorGoal reports whether the current request should carry the active
// goal reminder at the tail of the wire window: once enough tool calls have
// executed this turn, when the wire window trimmed or masked earlier history,
// while TODOs or a mission are active, when ephemeral/notes context is present,
// after compaction summarized the earlier transcript, or on a continuation
// shorthand. Short uncompacted turns omit it so the model continues cleanly
// without re-opening the turn.
func (a *Agent) shouldAnchorGoal() bool {
	if a == nil {
		return false
	}
	if a.ToolCallsThisTurn() >= goalAnchorToolCallThreshold || a.wireContextCompressed() || a.hasActivePendingTodos() || a.MissionActive() {
		return true
	}
	if a.runContextNote() != "" || a.sessionNotesPromptBlock() != "" {
		return true
	}
	if a.sess != nil {
		msgs := a.sess.MessagesReadOnly()
		if len(msgs) > 0 && strings.HasPrefix(msgs[0].Content, "[Earlier conversation summary]") {
			return true
		}
		if len(msgs) > 0 && msgs[len(msgs)-1].Role == "user" && isContinuationMessage(msgs[len(msgs)-1].Content) {
			return true
		}
	}
	return false
}

// runtimeStateNote assembles the ephemeral state appended after the
// transcript window on every request: the durable work progress, the mission
// continuation turn count, and the active goal anchor on multi-step turns.
// Keeping it out of both the system prompt and the stored transcript means it
// is always current, never accumulates, and never invalidates the prefix KV cache.
func (a *Agent) runtimeStateNote() string {
	var b strings.Builder
	if block := a.progressPromptBlock(); block != "" {
		b.WriteString(block)
	}
	if block := a.sessionNotesPromptBlock(); block != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(block)
	}
	if block := a.pagedMemoryTOCBlock(); block != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(block)
	}
	if m := a.MissionSnapshot(); m.Status == tools.MissionStatusActive && m.Turns > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "Mission continuation turns so far: %d", m.Turns)
	}
	if a.shouldAnchorGoal() {
		a.mu.RLock()
		goal := strings.TrimSpace(a.work.currentGoal)
		a.mu.RUnlock()
		// When a mission is active its block already carries the goal;
		// skip the duplicate only when identical, so follow-up refinements
		// and choices still stay anchored at the tail.
		m := a.MissionSnapshot()
		missionGoal := strings.TrimSpace(m.Goal)
		if goal != "" && !strings.HasPrefix(goal, missionPromptPrefix) && !isContinuationMessage(goal) &&
			(m.Status != tools.MissionStatusActive || missionGoal == "" || goal != missionGoal) {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(prompt.Render("goal", struct{ Goal string }{Goal: goal}))
		}
	}
	return strings.TrimSpace(b.String())
}
