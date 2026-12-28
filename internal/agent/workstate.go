package agent

import (
	"encoding/json"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

// workStateVersion is bumped when the persisted work-state shape changes.
const workStateVersion = 3

// workStateSnapshot is the task-agnostic durable state of an autonomous run:
// the TODO checklist the model maintains plus any explicit tasks. Keeping it
// generic means it works for any long process (image batches, migrations,
// audits), not just one domain.
type workStateSnapshot struct {
	Version int              `json:"version"`
	Todos   []tools.TodoItem `json:"todos,omitempty"`
	// TodosUpdatedAt is when the checklist last meaningfully changed. It is
	// what lets a restored pending list ask for review once it is old enough;
	// snapshots written before it existed leave it unset and are treated as
	// needing one review.
	TodosUpdatedAt *time.Time          `json:"todos_updated_at,omitempty"`
	Notes          []tools.SessionNote `json:"notes,omitempty"`
	// Mission is the agent-declared long-running goal, when one exists. It is
	// what lets an interrupted autonomous run resume and keep going.
	Mission *tools.Mission `json:"mission,omitempty"`
	// Resume is the compact continuation cursor. It is present only while
	// durable work remains, so a finished task cannot be resumed by mistake.
	Resume *resumeCheckpoint `json:"resume,omitempty"`
}

// captureWorkState serializes the current checklist/task state. It returns
// nil when there is nothing to persist so an empty session keeps no sidecar.
func (a *Agent) captureWorkState() []byte {
	a.ensureNotesSession()
	snap := workStateSnapshot{
		Version: workStateVersion,
	}
	if tw := a.todoWriteTool(); tw != nil {
		items, updatedAt := tw.Store().SnapshotState()
		snap.Todos = items
		if len(items) != 0 && !updatedAt.IsZero() {
			snap.TodosUpdatedAt = &updatedAt
		}
	}
	if a.work.mission != nil {
		if m := a.work.mission.Snapshot(); m.Status != "" {
			snap.Mission = &m
		}
	}
	if a.work.notes != nil {
		snap.Notes = a.work.notes.Snapshot()
	}
	snap.Resume = a.buildResumeCheckpoint()
	a.mu.Lock()
	a.work.resume = snap.Resume
	a.mu.Unlock()
	if len(snap.Todos) == 0 && snap.Mission == nil && len(snap.Notes) == 0 && snap.Resume == nil {
		return nil
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return nil
	}
	return raw
}

// applyWorkState restores a persisted snapshot into the live stores. All stores
// are cleared first so switching sessions (e.g. /resume or /resume <id>) to
// a session with empty, corrupt, or legacy work state never leaks stale TODOs,
// missions, or notes from the previous session.
func (a *Agent) applyWorkState(raw []byte) {
	a.ResetWorkState()
	if len(raw) > 0 {
		var snap workStateSnapshot
		if err := json.Unmarshal(raw, &snap); err == nil {
			var updatedAt time.Time
			if snap.TodosUpdatedAt != nil {
				updatedAt = *snap.TodosUpdatedAt
			}
			if tw := a.todoWriteTool(); tw != nil && len(snap.Todos) > 0 {
				tw.Store().Restore(snap.Todos, updatedAt)
			}
			if snap.Mission != nil && a.work.mission != nil {
				a.work.mission.Restore(*snap.Mission)
			}
			if a.work.notes != nil && len(snap.Notes) > 0 {
				a.work.notes.Restore(snap.Notes)
			}
			a.applyResumeCheckpoint(snap.Resume)
		}
	}
	// The restored notes (or their absence) now belong to the current session.
	if a.sess != nil {
		a.mu.Lock()
		a.work.notesSessionID = a.sess.ID()
		a.mu.Unlock()
	}
}

// ResetWorkState clears all in-memory work tracking (checklist, mission, notes,
// resume checkpoint, currentGoal, and read cache) for a fresh session.
func (a *Agent) ResetWorkState() {
	if a == nil {
		return
	}
	if tw := a.todoWriteTool(); tw != nil {
		tw.Store().Reset()
	}
	if a.work.mission != nil {
		a.work.mission.Restore(tools.Mission{})
	}
	if a.work.notes != nil {
		a.work.notes.Restore(nil)
	}
	a.wire.reads.reset()
	a.closeVMem()
	a.mu.Lock()
	a.work.resume = nil
	a.work.currentGoal = ""
	a.work.checklistPaused = false
	if a.sess != nil {
		a.work.notesSessionID = a.sess.ID()
	}
	a.mu.Unlock()
	if a.perm != nil {
		a.perm.SetUnattended(false)
	}
	// Clear the live box's current-task label too; otherwise a reset session
	// keeps showing the checklist item from the session it just left.
	if a.ui != nil {
		a.ui.ShowTodos(nil)
	}
}

// PauseRestoredWork pauses leftover pending TODOs and any active mission from a
// restored session so typing a new question never silently resumes old work;
// pressing Enter or sending an explicit continuation resumes it.
func (a *Agent) PauseRestoredWork() {
	if a == nil {
		return
	}
	if a.hasPendingTodos() {
		a.setChecklistPaused(true)
	}
	if a.MissionSnapshot().Status == tools.MissionStatusActive {
		a.work.mission.Block("Paused on session restore; press Enter to continue or type a new request.")
	}
	if a.perm != nil {
		a.perm.SetUnattended(false)
	}
}

// PersistWorkState snapshots the checklist/task state into the session so it
// survives compaction, process restarts, and --resume. It is safe to call on
// every turn; the session only bumps its revision when the bytes change.
func (a *Agent) PersistWorkState() {
	if a == nil || a.sess == nil {
		return
	}
	a.sess.SetWorkState(a.captureWorkState())
}

// RestoreWorkState loads a persisted blob (as returned by Session.WorkState)
// into the live stores. An empty blob still clears session notes: notes are
// scoped to one session and must never leak across a restore boundary.
func (a *Agent) RestoreWorkState(raw []byte) {
	if a == nil {
		return
	}
	// A restored session starts with no known current task on screen; the next
	// TodoWrite (or the first checklist update) fills the live box again. This
	// also clears the label left by the session being replaced.
	if a.ui != nil {
		a.ui.ShowTodos(nil)
	}
	a.applyWorkState(raw)
}
