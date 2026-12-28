package agent

import (
	"context"
	"strings"
)

// priorityPromptSource is implemented by a UI that can hand the agent a prompt
// the user pushed with /push N. Kept local so alternate UIs and test fakes stay
// untouched.
type priorityPromptSource interface {
	TakePriorityQueuedPrompt() (string, bool)
}

// priorityPromptEchoer paints an injected prompt in the transcript, so a
// pushed prompt reads as a user message even though it was typed mid-turn.
type priorityPromptEchoer interface {
	EchoInjectedPrompt(text string)
}

// injectPriorityPrompt adds a pushed prompt to the transcript at a safe point
// in the turn. The loop calls it at the top of every iteration: that lands
// after a tool call or a thinking block closes and before the next model call.
// A new user instruction also resets the per-turn anti-loop guards, because the
// model is answering a different request now.
func (a *Agent) injectPriorityPrompt(ctx context.Context) bool {
	if a == nil || a.ui == nil || a.sess == nil {
		return false
	}
	source, ok := a.ui.(priorityPromptSource)
	if !ok {
		return false
	}
	text, ok := source.TakePriorityQueuedPrompt()
	if !ok {
		return false
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	if echoer, ok := a.ui.(priorityPromptEchoer); ok {
		echoer.EchoInjectedPrompt(text)
	}
	a.sess.AddUser(text)
	a.vmemIngestUserTurn(ctx, text)
	if !isContinuationMessage(text) {
		a.mu.Lock()
		a.work.currentGoal = text
		a.work.runContextBlocks = nil
		a.mu.Unlock()
		if !a.MissionActive() {
			if a.hasPendingTodos() {
				a.setChecklistPaused(true)
			} else {
				a.setChecklistPaused(false)
				if tw := a.todoWriteTool(); tw != nil && len(tw.Store().Snapshot()) > 0 {
					tw.Store().Reset()
					if a.ui != nil {
						a.ui.ShowTodos(nil)
					}
				}
			}
		}
	}
	a.guards.noProgress.reset()
	a.guards.replyRepeat.reset()
	a.guards.inspection.reset()
	a.resetInspectionEvidence()
	a.persistMissionProgress()
	return true
}
