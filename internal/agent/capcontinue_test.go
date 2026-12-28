package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

// The first wrap-up turn must name the cost of the capped turn and forbid new
// investigation: repeating "continue" is what spent the budget in the first
// place.
func TestCapContinuationPromptConverges(t *testing.T) {
	ag := newMissionAgent(t)
	ag.guards.started = time.Now().Add(-4 * time.Minute)
	ag.guards.toolCalls.Store(38)
	ag.todoWriteTool().Store().Replace([]tools.TodoItem{
		{ID: "1", Content: "Finish the migration", Status: tools.TodoStatusPending},
	})

	got := ag.CapContinuationPrompt(1)
	for _, want := range []string{
		capPromptPrefix,
		"whole step budget",
		"50 steps",
		"4m",
		"38 tool calls",
		"1 open item",
		"Finish the migration",
		"Do not start new investigation",
		"smallest change",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("convergence prompt missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "do not call tools") {
		t.Fatalf("the first wrap-up turn still does real work:\n%s", got)
	}
}

// The second wrap-up turn is the handoff: plain text only, with the three
// sections a next session needs.
func TestCapContinuationPromptHandsOff(t *testing.T) {
	ag := newMissionAgent(t)

	got := ag.CapContinuationPrompt(2)
	for _, want := range []string{
		capPromptPrefix,
		"do not call tools",
		"Done",
		"Remaining",
		"Next",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("handoff prompt missing %q:\n%s", want, got)
		}
	}
	// A turn past the ladder keeps the last instruction instead of inventing a
	// third behaviour.
	if late := ag.CapContinuationPrompt(9); late != got {
		t.Fatalf("turn past the ladder changed the instruction:\n%s", late)
	}
}

// The wrap-up text is a helper message, never the user's goal: goal resolution
// must fall back to the request that was being worked on.
func TestCapPromptDoesNotBecomeTheGoal(t *testing.T) {
	ag := newMissionAgent(t)
	ag.sess.AddUser("migrate the widget store to SQLite")
	ag.sess.AddUser(ag.CapContinuationPrompt(1))

	if goal := resolveGoalForRun(ag.sess, ag.CapContinuationPrompt(1)); goal != "migrate the widget store to SQLite" {
		t.Fatalf("goal resolved to %q", goal)
	}
}
