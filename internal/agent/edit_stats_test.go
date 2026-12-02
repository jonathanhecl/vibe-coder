package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// fakeEditTracker records what the agent reports, without a terminal.
type fakeEditTracker struct {
	fakeUI
	paths   []string
	added   int
	removed int
}

func (f *fakeEditTracker) NoteFileEdit(path string, added, removed int) {
	f.paths = append(f.paths, path)
	f.added += added
	f.removed += removed
}

// A replaced block counts its old lines as removed and its new lines as added,
// using the file's real content rather than the tool parameters.
func TestEditBaselineReportsRealLineDelta(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "file.go")
	if err := os.WriteFile(path, []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	baseline := newEditBaseline(path)
	if !baseline.valid {
		t.Fatal("baseline is not valid for an existing file")
	}
	if err := os.WriteFile(path, []byte("a\nB\nC\nd\n"), 0o644); err != nil {
		t.Fatalf("rewrite fixture: %v", err)
	}
	tracker := &fakeEditTracker{}

	baseline.report(tracker)

	if len(tracker.paths) != 1 || tracker.paths[0] != path {
		t.Fatalf("paths = %v, want the absolute file path", tracker.paths)
	}
	if tracker.added != 3 || tracker.removed != 2 {
		t.Fatalf("delta = +%d -%d, want +3 -2", tracker.added, tracker.removed)
	}
}

// Creating a file reports every line as added, which is the whole point of a
// usable empty baseline.
func TestEditBaselineCountsANewFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "new.txt")
	baseline := newEditBaseline(path)
	if !baseline.valid {
		t.Fatal("a missing file must still give a valid empty baseline")
	}
	if err := os.WriteFile(path, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	tracker := &fakeEditTracker{}

	baseline.report(tracker)

	if tracker.added != 2 || tracker.removed != 0 {
		t.Fatalf("delta = +%d -%d, want +2 -0", tracker.added, tracker.removed)
	}
}

// An unchanged file (or a failed edit, which never calls report) adds nothing.
func TestEditBaselineIgnoresUnchangedFiles(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "same.txt")
	if err := os.WriteFile(path, []byte("same\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	baseline := newEditBaseline(path)
	tracker := &fakeEditTracker{}

	baseline.report(tracker)

	if len(tracker.paths) != 0 || tracker.added != 0 || tracker.removed != 0 {
		t.Fatalf("unchanged file reported: %+v", tracker)
	}
}

// A UI that does not implement the tracker must not break the run.
func TestEditBaselineToleratesAUIWithoutTracking(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "file.txt")
	baseline := newEditBaseline(path)
	if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	var ui tui.UI = &fakeUI{}
	baseline.report(ui) // no panic, no tracking
}
