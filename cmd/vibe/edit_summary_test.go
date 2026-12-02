package main

import (
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// editSummaryRecorder counts the summary calls without a terminal.
type editSummaryRecorder struct {
	tui.UI
	calls int
}

func (r *editSummaryRecorder) ShowEditSummary() { r.calls++ }

// The runtime asks any UI that implements the surface; a fake or an older UI
// without it must be skipped, never panic.
func TestShowEditSummarySkipsUIsWithoutTheSurface(t *testing.T) {
	showEditSummary(&plainUIStub{})
	showEditSummary(nil)

	recorder := &editSummaryRecorder{}
	showEditSummary(recorder)
	if recorder.calls != 1 {
		t.Fatalf("ShowEditSummary calls = %d, want 1", recorder.calls)
	}
}
