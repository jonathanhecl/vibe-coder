package agent

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// editStatsMaxBytes caps the file size read for the "+N -M" counter and the
// edited-files summary. Reading a generated file twice per edit for a cosmetic
// number is not worth it, so a bigger file is simply not counted.
const editStatsMaxBytes = 4 << 20

// editBaseline remembers a file's content before an edit, so the counter can
// report the real lines added and removed instead of trusting the tool's
// parameters (a Write that rewrites the same file would otherwise look like a
// full-file replacement).
type editBaseline struct {
	path  string
	data  string
	valid bool
}

// newEditBaseline snapshots path. A file that does not exist yet is a valid
// empty baseline — a Write creating it reports every line as added — while a
// file that exists but cannot be read is not, so the counter skips it rather
// than guessing.
func newEditBaseline(path string) editBaseline {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return editBaseline{}
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return editBaseline{}
	}
	baseline := editBaseline{path: abs}
	info, err := os.Stat(abs)
	if os.IsNotExist(err) {
		baseline.valid = true
		return baseline
	}
	if err != nil || info.IsDir() || info.Size() > editStatsMaxBytes {
		return editBaseline{}
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return editBaseline{}
	}
	baseline.data, baseline.valid = string(data), true
	return baseline
}

// report diffs the file against the baseline, hands the counts to the UI, and
// returns the line delta. Nothing is reported when the baseline is unusable or
// the file did not change.
func (b editBaseline) report(ui tui.UI) (added, removed int) {
	if !b.valid {
		return 0, 0
	}
	after, err := os.ReadFile(b.path)
	if err != nil || len(after) > editStatsMaxBytes {
		return 0, 0
	}
	added, removed = tools.LineDelta(b.data, string(after))
	if added == 0 && removed == 0 {
		return 0, 0
	}
	if ui != nil {
		if tracker, ok := ui.(tui.EditTracker); ok {
			tracker.NoteFileEdit(b.path, added, removed)
		}
	}
	return added, removed
}
