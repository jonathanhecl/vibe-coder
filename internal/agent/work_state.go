package agent

import (
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

// workState groups durable and per-run task state (goal, mission, working
// notes, resume checkpoint, checklist pause state, and ephemeral run context
// blocks). Accesses are synchronized through Agent.mu.
type workState struct {
	currentGoal      string
	resume           *resumeCheckpoint
	checklistPaused  bool
	runContextBlocks []string
	mission          *tools.MissionStore
	notes            *tools.NoteStore
	notesSessionID   string
}

func newWorkState(sessionID string) workState {
	return workState{
		mission:        tools.NewMissionStore(),
		notes:          tools.NewNoteStore(),
		notesSessionID: sessionID,
	}
}
