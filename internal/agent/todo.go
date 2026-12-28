package agent

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

func (a *Agent) isChecklistPaused() bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.work.checklistPaused
}

// ChecklistPaused reports whether leftover pending TODOs from an earlier turn
// are paused while a newer user request runs.
func (a *Agent) ChecklistPaused() bool {
	return a.isChecklistPaused()
}

func (a *Agent) setChecklistPaused(paused bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.work.checklistPaused = paused
	a.mu.Unlock()
}

func (a *Agent) hasActivePendingTodos() bool {
	if a.isChecklistPaused() {
		return false
	}
	return a.hasPendingTodos()
}

func (a *Agent) hasPendingTodos() bool {
	tw := a.todoWriteTool()
	if tw == nil {
		return false
	}
	for _, it := range tw.Store().Snapshot() {
		if !isMeaningfulTodoContent(it.Content) {
			continue
		}
		if it.Status == tools.TodoStatusPending || it.Status == tools.TodoStatusInProgress {
			return true
		}
	}
	return false
}
func (a *Agent) todoProgressNote() string {
	tw := a.todoWriteTool()
	if tw == nil {
		return ""
	}
	snap := tw.Store().Snapshot()
	if len(snap) == 0 {
		return ""
	}
	var b strings.Builder
	meaningful := 0
	for _, it := range snap {
		if isMeaningfulTodoContent(it.Content) {
			meaningful++
		}
	}
	if meaningful == 0 {
		return ""
	}
	fmt.Fprintf(&b, "TODO progress (%d items):\n", meaningful)
	for _, it := range snap {
		if !isMeaningfulTodoContent(it.Content) {
			continue
		}
		status := it.Status
		if status == "" {
			status = tools.TodoStatusPending
		}
		switch status {
		case tools.TodoStatusCompleted:
			fmt.Fprintf(&b, "  [DONE] %s: %s\n", it.ID, it.Content)
		case tools.TodoStatusInProgress:
			fmt.Fprintf(&b, "  [IN PROGRESS] %s: %s — execute this now and mark DONE when finished.\n", it.ID, it.Content)
		default:
			fmt.Fprintf(&b, "  [PENDING] %s: %s\n", it.ID, it.Content)
		}
	}
	b.WriteString("Use the data from earlier tool results to complete pending steps in listed order top to bottom. Do not re-investigate what you already know. Completed items never move.")
	return b.String()
}

// nextPendingTodo names the item the model should be executing right now: the
// first one in progress, else the first pending. The repeated-reply reminder
// and its stop message point at it by name, because "continue with the pending
// steps" is the instruction the loop was already ignoring.
func (a *Agent) nextPendingTodo() string {
	tw := a.todoWriteTool()
	if tw == nil {
		return ""
	}
	snap := tw.Store().Snapshot()
	for _, want := range []string{tools.TodoStatusInProgress, tools.TodoStatusPending} {
		for _, it := range snap {
			if !isMeaningfulTodoContent(it.Content) {
				continue
			}
			status := it.Status
			if status == "" {
				status = tools.TodoStatusPending
			}
			if status == want {
				return strings.TrimSpace(it.Content)
			}
		}
	}
	return ""
}

func (a *Agent) todoWriteTool() *tools.TodoWriteTool {
	// Tests may use partial registries, so missing or replaced TodoWrite is valid.
	if a == nil || a.reg == nil {
		return nil
	}
	tw, _ := a.reg.Get("TodoWrite").(*tools.TodoWriteTool)
	return tw
}

func isMeaningfulTodoContent(content string) bool {
	content = strings.TrimSpace(content)
	if content == "" {
		return false
	}
	for _, r := range content {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}
