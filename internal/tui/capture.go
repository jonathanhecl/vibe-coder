package tui

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
)

// QueuedPrompt is one prompt typed while the agent worked. Priority marks a
// prompt the user pushed with /push N: it runs at the next safe point in the
// current turn instead of waiting for the turn to end.
type QueuedPrompt struct {
	Text     string
	Priority bool
}

// promptCapture keeps what the user types while a turn is running. The terminal
// is already in non-canonical mode for the ESC monitor, so those bytes reach the
// UI; instead of dropping everything that is not ESC, they build a draft and a
// queue that the composer picks up when the turn ends.
//
// The draft line is painted at the end of the transcript and erased before every
// write, so streamed output never glues itself to what the user is typing. The
// capture owns its own mutex: the UI writers hold PlainUI.mu, and taking it here
// would deadlock.
type promptCapture struct {
	mu    sync.Mutex
	raw   io.Writer
	style Style

	enabled  bool
	spinning bool
	visible  bool
	// suspended suppresses repaint while the caller rewrites transcript rows
	// with cursor-up escapes: those edits assume the footer is gone, so the
	// writer must not paint it back mid-edit.
	suspended bool
	// visibleRows is how many terminal rows the painted box occupies, so it is
	// erased exactly (a miscount leaves the old box's tail on screen).
	visibleRows int
	// atLineStart reports that the cursor sits at column 0 of a fresh row, which
	// is the only place where a live draft line can be painted without
	// overwriting streamed content.
	atLineStart bool

	draft  []rune
	cursor int
	queue  []QueuedPrompt
	// images holds the markers of the clipboard images attached to the draft
	// with Ctrl+V. They travel with the prompt when it is queued instead of
	// being typed into the draft: a marker carries an absolute path, and a path
	// painted inside the box would wrap and break the footer's row math.
	images []string
	// attach reads a clipboard image and returns its marker. Nil when the
	// runtime has no clipboard attachment wired.
	attach func() (string, error)
	// totalElapsed is the work time accumulated for the current chain of turns,
	// measured from the user's last prompt. Auto-continue and checkpoint
	// resumes add to it instead of restarting it; only a new user prompt
	// resets it. turnStarted/turnActive cover the turn in flight, so the
	// painted total is totalElapsed + time since turnStarted.
	totalElapsed time.Duration
	turnStarted  time.Time
	turnActive   bool
	// editStats counts the files and lines the agent changed for the current
	// ask. Files are keyed by absolute path; editOrder keeps the first-seen
	// order so the end-of-turn summary reads chronologically.
	editOrder []string
	editLines map[string]editLineStat
	// commands holds slash commands typed while the turn runs. They are not
	// prompts for the model: the agent loop runs them at the next safe point.
	commands []string
	// task is the current checklist item shown on the top-right of the box,
	// e.g. "3/5 fix the parser". Empty when no active or pending task exists.
	task string
	// phase is what the agent is doing right now, shown as a tag in the box's
	// top border so a working/thinking run is obvious without reading the
	// spinner.
	phase      runPhase
	phaseLabel string
	phaseSince time.Time
	// animGlyph is the spinner frame rendered inside the box title while a
	// spinner runs. Keeping the animation on the border instead of a row of its
	// own keeps the footer height constant, so the box does not jump a line when
	// the spinner starts or stops.
	animGlyph string
	// holdOnce makes the next GetInput show the queue instead of running it.
	// Used after a cancellation: Ctrl+C stops the work, it does not mean "run
	// what I queued anyway".
	holdOnce bool

	// parser state across reads: the monitor gets bytes in arbitrary chunks, so
	// an escape sequence or a multi-byte rune can arrive split.
	state        captureState
	seq          []byte
	paste        []byte
	pastePending []byte
	utf8buf      []byte
	escAt        time.Time
	// lastESC is the time of the last confirmed standalone ESC press waiting
	// for its pair. It lives beside the parser state so an intervening normal
	// key cannot erase the first press of a double-tap.
	lastESC time.Time
	oscEsc  bool
	// stateAt and pasteAt bound how long a malformed sequence or an
	// unterminated paste may keep swallowing input.
	stateAt time.Time
	pasteAt time.Time
}

type captureState int

const (
	captureNormal captureState = iota
	captureEsc
	captureCSI
	capturePaste
	captureUTF8
	captureOSC
	captureSS3
)

// captureESCWindow is how close two standalone ESC presses must be to cancel
// the run. It is deliberately generous: slow double-taps and laggy terminals
// (or SSH round-trips) easily exceed a half-second, and the old tight window
// meant a user tapping ESC at their own rhythm could press it forever without
// ever cancelling.
const captureESCWindow = 1500 * time.Millisecond

// captureSeqWindow is how long after an ESC byte a following '[' / ']' / 'O'
// (or any other key) still counts as part of a terminal escape sequence or an
// Alt+<key> chord rather than as a separate keystroke. Real terminal sequences
// arrive as a burst in a single read.
const captureSeqWindow = 80 * time.Millisecond

// captureSeqTimeout abandons a CSI, SS3, OSC or UTF-8 sequence that never
// completes. Without it a stray or truncated prefix kept the parser in a state
// that swallowed every later ESC, so ESC stopped responding for the rest of the
// turn while Ctrl+C (a signal) still worked.
const captureSeqTimeout = 250 * time.Millisecond

// capturePasteIdleTimeout abandons a bracketed paste whose end marker never
// arrives, for the same reason: a stuck paste state swallows every key.
const capturePasteIdleTimeout = 5 * time.Second

// capturePasteLimit bounds a paste captured mid-run so a huge clipboard cannot
// grow without bound.
const capturePasteLimit = 64 * 1024

// capturePasteEnd is the bracketed-paste end marker sent by the terminal.
var capturePasteEnd = []byte("\x1b[201~")

// setRaw installs the terminal writer the capture paints to. Without it the
// capture still parses ESC (the cancel gesture) but stores nothing.
func (c *promptCapture) setRaw(w io.Writer, st Style) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.raw = w
	c.style = st
}

// editLineStat is one file's contribution to the edit counter.
type editLineStat struct {
	added   int
	removed int
}

// editFileStat is one file's line counts, as the end-of-turn summary reports
// them.
type editFileStat struct {
	Path    string
	Added   int
	Removed int
}

// startUserPrompt restarts the total clock and the edit counter: the user just
// sent a prompt. A continuation of the same prompt must not call this.
func (c *promptCapture) startUserPrompt() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.totalElapsed = 0
	c.turnStarted = time.Time{}
	c.turnActive = false
	c.editOrder = nil
	c.editLines = nil
}

// noteFileEdit records what one edit changed in a file. A file counts once no
// matter how many edits it took; its lines add up.
func (c *promptCapture) noteFileEdit(path string, added, removed int) {
	if strings.TrimSpace(path) == "" || (added == 0 && removed == 0) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.editLines == nil {
		c.editLines = make(map[string]editLineStat)
	}
	stat, seen := c.editLines[path]
	if !seen {
		c.editOrder = append(c.editOrder, path)
	}
	stat.added += added
	stat.removed += removed
	c.editLines[path] = stat
}

// editTotalsLocked is the number of changed files and their line counts.
func (c *promptCapture) editTotalsLocked() (files, added, removed int) {
	for _, stat := range c.editLines {
		added += stat.added
		removed += stat.removed
	}
	return len(c.editOrder), added, removed
}

// takeEditStats returns every edited file with its own line counts (in
// first-seen order) plus the totals, then clears them: the end-of-turn summary
// consumes the counter.
func (c *promptCapture) takeEditStats() (files []editFileStat, added, removed int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	files = make([]editFileStat, 0, len(c.editOrder))
	for _, path := range c.editOrder {
		stat := c.editLines[path]
		files = append(files, editFileStat{Path: path, Added: stat.added, Removed: stat.removed})
		added += stat.added
		removed += stat.removed
	}
	c.editOrder = nil
	c.editLines = nil
	return files, added, removed
}

// editBadgeLocked renders the edit counter for the box's bottom-left corner:
// "3 files +121 -12", or "" when nothing was edited yet.
func (c *promptCapture) editBadgeLocked() string {
	files, added, removed := c.editTotalsLocked()
	if files == 0 {
		return ""
	}
	label := "1 file"
	if files != 1 {
		label = fmt.Sprintf("%d files", files)
	}
	parts := []string{captureTotalStyle.Render(label)}
	if added > 0 {
		parts = append(parts, captureEditAddStyle.Render(fmt.Sprintf("+%d", added)))
	}
	if removed > 0 {
		parts = append(parts, captureEditRemoveStyle.Render(fmt.Sprintf("-%d", removed)))
	}
	return strings.Join(parts, " ")
}

// beginTurn opens one turn span of the current prompt. The clock keeps
// accumulating across turns, so auto-continue and checkpoint resumes only add
// their own span.
func (c *promptCapture) beginTurn() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.turnActive && !c.turnStarted.IsZero() {
		c.totalElapsed += time.Since(c.turnStarted)
	}
	c.turnStarted = time.Now()
	c.turnActive = true
}

// endTurn folds the span of the turn that just finished into the total, so the
// idle gap before the next turn is not counted.
func (c *promptCapture) endTurn() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.turnActive || c.turnStarted.IsZero() {
		return
	}
	c.totalElapsed += time.Since(c.turnStarted)
	c.turnStarted = time.Time{}
	c.turnActive = false
}

// totalTitleLocked renders the total elapsed time for the bottom border of the
// live box, or "" when no prompt has started the clock yet.
func (c *promptCapture) totalTitleLocked() string {
	total := c.totalElapsed
	if c.turnActive && !c.turnStarted.IsZero() {
		total += time.Since(c.turnStarted)
	}
	if total <= 0 && !c.turnActive {
		return ""
	}
	// Plain text, no clock emoji: U+23F1 is double-width in some fonts, which
	// would shift the right corner of the border by a cell.
	return captureTotalStyle.Render("total " + formatElapsed(total))
}

// setAttacher installs the Ctrl+V clipboard image callback. It is set once at
// startup and before any run, so the parser can call it without a lock lookup.
func (c *promptCapture) setAttacher(attach func() (string, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.attach = attach
}

func (c *promptCapture) available() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.raw != nil
}

// runPhase is the coarse state of the turn, rendered as the input box's tag.
type runPhase int

const (
	phaseIdle runPhase = iota
	phaseWaiting
	phaseThinking
	phaseWorking
	phaseTool
)

// setPhase records what the agent is doing. The next paint shows it in the box
// title; callers set it from the events they already emit. A repeated call with
// the same phase keeps the clock running (a stream must not reset it per token).
func (c *promptCapture) setPhase(phase runPhase, label string) {
	c.applyPhase(phase, label, false)
}

// restartPhase records a phase whose clock starts over even when the phase is
// unchanged: a new wait or a new tool call is new progress.
func (c *promptCapture) restartPhase(phase runPhase, label string) {
	c.applyPhase(phase, label, true)
}

func (c *promptCapture) applyPhase(phase runPhase, label string, restart bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !restart && c.phase == phase && c.phaseLabel == label {
		return
	}
	c.phase = phase
	c.phaseLabel = label
	c.phaseSince = time.Now()
}

// phaseTitleLocked renders the state tag: a colored dot, the phase and how long
// it has been in it, so "no output for a while" reads as progress, not a hang.
func (c *promptCapture) phaseTitleLocked() string {
	var color string
	var text string
	switch c.phase {
	case phaseWaiting:
		color, text = "81", "waiting"
	case phaseThinking:
		color, text = "63", "thinking"
	case phaseWorking:
		color, text = "42", "working"
	case phaseTool:
		name := strings.TrimSpace(c.phaseLabel)
		if name == "" {
			name = "tool"
		}
		if len([]rune(name)) > 16 {
			name = string([]rune(name)[:15]) + "…"
		}
		color, text = "74", "running "+name
	default:
		return ""
	}
	style := lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Bold(true)
	elapsed := ""
	if !c.phaseSince.IsZero() {
		elapsed = " · " + formatElapsed(time.Since(c.phaseSince))
	}
	marker := "● "
	if c.animGlyph != "" {
		marker = c.animGlyph + " "
	}
	return style.Render(marker+text) + lipgloss.NewStyle().Foreground(lipgloss.Color("242")).Render(elapsed)
}

// noteLineStart records that the cursor now sits at column 0 of a row the UI
// owns, so the footer can be painted there. Renderers that erase rows they drew
// (the spinner) leave the cursor exactly there; without this the writer still
// believed it was mid-line and refused to repaint.
func (c *promptCapture) noteLineStart() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.atLineStart = true
}

// live reports whether the footer is installed and active (a run is in flight).
func (c *promptCapture) live() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enabled && c.raw != nil
}

// animate installs one spinner frame in the box title and repaints the footer.
// The animation shares the border with the phase tag, so starting or stopping
// the spinner never changes the block's height.
func (c *promptCapture) animate(glyph string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.enabled || c.raw == nil {
		return
	}
	if c.animGlyph == glyph {
		return
	}
	c.animGlyph = glyph
	c.paintAtomicLocked()
}

// clearAnimation removes the spinner frame from the title.
func (c *promptCapture) clearAnimation() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.animGlyph == "" {
		return
	}
	c.animGlyph = ""
	if c.enabled && c.raw != nil {
		c.paintAtomicLocked()
	}
}

// paintAtomicLocked erases the painted footer and redraws it in one write, so
// the terminal never commits a blank frame between the two.
func (c *promptCapture) paintAtomicLocked() {
	if !c.enabled || c.raw == nil {
		return
	}
	var b strings.Builder
	if c.visible {
		b.WriteString(clearPendingRows(c.visibleRows))
		c.visible = false
	}
	if c.atLineStart && !c.suspended {
		footer, rows := c.footerLocked()
		b.WriteString(footer)
		c.visible = true
		c.visibleRows = rows
	}
	if b.Len() > 0 {
		fmt.Fprint(c.raw, b.String())
	}
}

// refresh repaints the footer in place, updating the phase clock. Renderers that
// stream text without touching the transcript (live thinking) call it so the box
// stays current without rewriting rows above it.
// withFooterHidden clears the footer, runs fn (which rewrites transcript rows
// with cursor-up escapes that assume the footer is gone), then repaints. Any
// direct cursor-up edit while the footer is painted lands inside the footer and
// shifts the box over the queued prompts, so every such edit must go through
// here. It is a no-op when the footer is not on screen.
func (c *promptCapture) withFooterHidden(fn func()) {
	c.mu.Lock()
	wasVisible := c.visible
	if wasVisible {
		c.clearPaintedLocked()
	}
	c.suspended = true
	c.mu.Unlock()
	fn()
	c.mu.Lock()
	c.suspended = false
	// Cursor-up erasures (\x1b[NA\x1b[J) leave the cursor at column 0 of a
	// cleared row, but the last byte they wrote is 'J', so the byte-based
	// line-start tracking would refuse to repaint and the box would stay gone
	// for the whole thinking phase. The contract of fn is that it leaves the
	// cursor at a line start (all our erasures start from column 0 and print
	// no text), so restore it explicitly.
	c.atLineStart = true
	c.mu.Unlock()
	if wasVisible {
		c.refresh()
	}
}

func (c *promptCapture) refresh() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.enabled || c.raw == nil || c.suspended {
		return
	}
	c.paintAtomicLocked()
}

// Terminal cursor hide/show: while the run-time footer owns the bottom of the
// screen it draws its own caret, and the terminal's block cursor left over the
// box only distracts.
const (
	cursorHide = "\x1b[?25l"
	cursorShow = "\x1b[?25h"
)

// setEnabled turns capture on for a run and clears the painted line when it ends.
func (c *promptCapture) setEnabled(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A half-read escape sequence from the previous boundary must not leak into
	// the next run.
	c.resetParserLocked()
	if on {
		c.enabled = true
		c.atLineStart = true
		// The draft survives an auto-run turn, so the insertion point has to
		// survive with it: resetting to 0 sent the caret to the start of text the
		// user was still typing. Only clamp it to the text's length.
		if c.cursor < 0 {
			c.cursor = 0
		}
		if c.cursor > len(c.draft) {
			c.cursor = len(c.draft)
		}
		if c.raw != nil {
			// Bracketed paste has to cover the live line too: without it, a
			// multiline paste arrives as separate lines and each one becomes its
			// own queued prompt. GetInput disables the mode when it returns, so
			// the run has to turn it back on.
			fmt.Fprint(c.raw, enableBracketedPaste, cursorHide)
		}
		// Show the prompt line immediately: the affordance is the point. Waiting
		// for the first keystroke left the user with no visible place to type.
		c.paintLocked()
		return
	}
	c.enabled = false
	c.clearPaintedLocked()
	if c.raw != nil {
		fmt.Fprint(c.raw, disableBracketedPaste, cursorShow)
	}
}

// setSpinning tells the capture the animated tool line owns the cursor row. The
// spinner renders the draft inside its own block, so the capture must not paint
// a second line while it runs.
func (c *promptCapture) setSpinning(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spinning = on
	if on {
		c.clearPaintedLocked()
	}
}

// draftBox returns the footer the spinner appends below its own line: the
// pending prompts stacked above the input box.
func (c *promptCapture) draftBox() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	footer, _ := c.footerLocked()
	return footer
}

// write is the terminal writer's front door: it erases the draft before the
// content and repaints it after the write leaves the cursor on a fresh row.
func (c *promptCapture) write(w io.Writer, p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.raw == nil {
		return w.Write(p)
	}
	if c.visible {
		c.clearPaintedLocked()
	}
	n, err := w.Write(p)
	if len(p) > 0 {
		c.atLineStart = p[len(p)-1] == '\n'
	}
	if c.enabled && c.atLineStart && !c.spinning && !c.suspended {
		c.paintLocked()
	}
	return n, err
}

// handle feeds terminal bytes to the parser. It reports the double-ESC cancel
// gesture so the monitor can interrupt the run; everything else edits the draft.
func (c *promptCapture) handle(p []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	cancelled := false
	for _, b := range p {
		if c.feedLocked(b) {
			cancelled = true
		}
	}
	if c.enabled {
		c.repaintLocked()
	}
	return cancelled
}

// confirmStandaloneESCLocked records a confirmed standalone ESC press at time
// t and reports whether it pairs with the previous one inside the double-ESC
// window. A lone press stays registered so an intervening keystroke does not
// throw it away.
func (c *promptCapture) confirmStandaloneESCLocked(t time.Time) bool {
	if !c.lastESC.IsZero() && !t.Before(c.lastESC) && t.Sub(c.lastESC) <= captureESCWindow {
		c.lastESC = time.Time{}
		return true
	}
	c.lastESC = t
	return false
}

// feedLocked advances the parser by one byte. It returns true when the byte
// completes a double-ESC.
func (c *promptCapture) feedLocked(b byte) bool {
	// A truncated control sequence or an unfinished UTF-8 rune must never own
	// the parser forever: after a short timeout the state is abandoned and the
	// byte is handled again from scratch, so ESC stays responsive.
	if c.state != captureNormal && c.state != captureEsc && c.state != capturePaste {
		if !c.stateAt.IsZero() && time.Since(c.stateAt) > captureSeqTimeout {
			c.abortSequenceLocked()
		}
	}
	if c.state == capturePaste && !c.pasteAt.IsZero() && time.Since(c.pasteAt) > capturePasteIdleTimeout {
		c.abortPasteLocked()
	}

	switch c.state {
	case captureEsc:
		if b == 0x1b {
			// Two ESC bytes in a row: the first one is now known to be a
			// standalone press. Register both and cancel when the pair falls
			// inside the window (otherwise the newer one starts a fresh pair).
			paired := c.confirmStandaloneESCLocked(c.escAt)
			if c.confirmStandaloneESCLocked(time.Now()) {
				paired = true
			}
			if paired {
				c.resetParserLocked()
				return true
			}
			c.escAt = time.Now()
			return false
		}
		elapsed := time.Since(c.escAt)
		if b == '[' || b == ']' || b == 'O' {
			if elapsed <= captureSeqWindow {
				c.stateAt = time.Now()
				switch b {
				case '[':
					c.state = captureCSI
					c.seq = c.seq[:0]
				case ']':
					c.state = captureOSC
					c.oscEsc = false
				case 'O':
					c.state = captureSS3
				}
				return false
			}
			// Too late to be a sequence prefix: the ESC was a real key press
			// and this byte is ordinary input.
			cancelled := c.confirmStandaloneESCLocked(c.escAt)
			c.state = captureNormal
			c.escAt = time.Time{}
			return c.feedLocked(b) || cancelled
		}
		if elapsed <= captureSeqWindow {
			// Classic Alt+<key>: the ESC prefix is dropped and the key is
			// handled as input, never counted as a standalone press.
			c.state = captureNormal
			c.escAt = time.Time{}
			return c.feedLocked(b)
		}
		cancelled := c.confirmStandaloneESCLocked(c.escAt)
		c.state = captureNormal
		c.escAt = time.Time{}
		return c.feedLocked(b) || cancelled

	case captureCSI:
		if b == 0x1b {
			// An ESC inside a CSI aborts the sequence and starts a fresh ESC
			// press, so a truncated sequence cannot swallow cancellation.
			c.seq = c.seq[:0]
			c.state = captureEsc
			c.stateAt = time.Time{}
			c.escAt = time.Now()
			return false
		}
		c.seq = append(c.seq, b)
		if b >= 0x40 && b <= 0x7e {
			c.finishCSILocked()
		}
		return false

	case captureSS3:
		c.stateAt = time.Time{}
		if b == 0x1b {
			c.state = captureEsc
			c.escAt = time.Now()
			return false
		}
		c.state = captureNormal
		switch b {
		case 'C':
			c.moveCursorLocked(1)
		case 'D':
			c.moveCursorLocked(-1)
		case 'H':
			c.cursor = 0
		case 'F':
			c.cursor = len(c.draft)
		}
		return false

	case captureOSC:
		// Operating-system commands (a terminal's colour/position reply, an OSC
		// title) are not typing: swallow them up to BEL or ST.
		if c.oscEsc {
			c.oscEsc = false
			if b == '\\' || b == 0x07 {
				c.state = captureNormal
				c.stateAt = time.Time{}
				return false
			}
			if b == 0x1b {
				// ESC ESC inside an OSC: drop the broken OSC and start a fresh
				// ESC press.
				c.state = captureEsc
				c.stateAt = time.Time{}
				c.escAt = time.Now()
				return false
			}
			return false
		}
		switch b {
		case 0x07:
			c.state = captureNormal
			c.stateAt = time.Time{}
		case 0x1b:
			c.oscEsc = true
		}
		return false

	case capturePaste:
		c.feedPasteLocked(b)
		return false

	case captureUTF8:
		if b == 0x1b {
			// A partial or malformed rune must not swallow the ESC: drop it
			// and treat the ESC as a fresh press.
			c.utf8buf = c.utf8buf[:0]
			c.state = captureEsc
			c.stateAt = time.Time{}
			c.escAt = time.Now()
			return false
		}
		c.utf8buf = append(c.utf8buf, b)
		if utf8.FullRune(c.utf8buf) {
			r, _ := utf8.DecodeRune(c.utf8buf)
			c.utf8buf = c.utf8buf[:0]
			c.state = captureNormal
			c.stateAt = time.Time{}
			if r != utf8.RuneError {
				c.insertLocked(string(r))
			}
		} else if len(c.utf8buf) >= utf8.UTFMax {
			c.utf8buf = c.utf8buf[:0]
			c.state = captureNormal
			c.stateAt = time.Time{}
		}
		return false
	}

	// captureNormal
	switch {
	case b == 0x1b:
		c.state = captureEsc
		c.escAt = time.Now()
	case b == 0x7f || b == 0x08:
		c.backspaceLocked()
	case b == 0x15: // Ctrl+U clears the whole draft
		c.draft = c.draft[:0]
		c.cursor = 0
	case b == 0x0b: // Ctrl+K deletes from the cursor to the end
		if c.cursor < len(c.draft) {
			c.draft = c.draft[:c.cursor]
		}
	case b == 0x01: // Ctrl+A: start of the draft
		c.cursor = 0
	case b == 0x05: // Ctrl+E: end of the draft
		c.cursor = len(c.draft)
	case b == 0x16: // Ctrl+V: attach a clipboard image to this prompt
		c.attachImageLocked()
	case b == 0x07: // Ctrl+G: same gesture for terminals that own Ctrl+V
		c.attachImageLocked()
	case b == '\r' || b == '\n':
		c.enqueueLocked()
	case b >= 0x20 && b < 0x80:
		c.insertLocked(string(rune(b)))
	case b >= 0x80:
		c.state = captureUTF8
		c.stateAt = time.Now()
		c.utf8buf = append(c.utf8buf[:0], b)
	}
	return false
}

// feedPasteLocked accumulates a bracketed paste and closes it when the end
// marker arrives. The end marker is matched with a small pending prefix so a
// paste larger than capturePasteLimit still closes (the old code truncated the
// head after exceeding the cap, which discarded every later byte including the
// marker and left the parser swallowing all input for the rest of the turn).
func (c *promptCapture) feedPasteLocked(b byte) {
	c.pasteAt = time.Now()
	candidate := make([]byte, 0, len(c.pastePending)+1)
	candidate = append(candidate, c.pastePending...)
	candidate = append(candidate, b)
	if bytes.HasPrefix(capturePasteEnd, candidate) {
		if len(candidate) < len(capturePasteEnd) {
			c.pastePending = candidate
			return
		}
		// Complete end marker: the paste is over.
		c.pastePending = c.pastePending[:0]
		c.state = captureNormal
		c.stateAt = time.Time{}
		c.pasteAt = time.Time{}
		body := append([]byte(nil), c.paste...)
		c.paste = c.paste[:0]
		text := strings.ReplaceAll(string(body), "\r\n", "\n")
		text = strings.ReplaceAll(text, "\r", "\n")
		// An empty paste is what a terminal sends when the clipboard holds an
		// image instead of text, so it is the same gesture as Ctrl+V.
		if strings.TrimSpace(text) == "" {
			c.attachImageLocked()
			return
		}
		c.insertLocked(text)
		return
	}
	// The pending bytes were not a marker after all: flush them into the body
	// and reconsider the current byte on its own.
	if len(c.pastePending) > 0 {
		c.appendPasteLocked(c.pastePending)
		c.pastePending = c.pastePending[:0]
	}
	if b == capturePasteEnd[0] {
		c.pastePending = append(c.pastePending, b)
		return
	}
	c.appendPasteLocked([]byte{b})
}

// appendPasteLocked adds bytes to the stored paste body, capped at
// capturePasteLimit. The marker scanner keeps running after the cap.
func (c *promptCapture) appendPasteLocked(p []byte) {
	if len(c.paste) >= capturePasteLimit || len(p) == 0 {
		return
	}
	room := capturePasteLimit - len(c.paste)
	if len(p) > room {
		p = p[:room]
	}
	c.paste = append(c.paste, p...)
}

// abortSequenceLocked drops an unfinished CSI/SS3/OSC/UTF-8 sequence.
func (c *promptCapture) abortSequenceLocked() {
	c.state = captureNormal
	c.seq = c.seq[:0]
	c.utf8buf = c.utf8buf[:0]
	c.oscEsc = false
	c.stateAt = time.Time{}
}

// abortPasteLocked drops an unterminated bracketed paste.
func (c *promptCapture) abortPasteLocked() {
	c.state = captureNormal
	c.paste = c.paste[:0]
	c.pastePending = c.pastePending[:0]
	c.stateAt = time.Time{}
	c.pasteAt = time.Time{}
}

// finishCSILocked interprets a complete CSI sequence: paste markers open the
// paste state, the arrow keys move the insertion point, Home/End jump to the
// edges and Delete removes the rune under the cursor.
func (c *promptCapture) finishCSILocked() {
	seq := string(c.seq)
	c.seq = c.seq[:0]
	c.state = captureNormal
	c.stateAt = time.Time{}
	switch seq {
	case "200~":
		c.state = capturePaste
		c.paste = c.paste[:0]
		c.pastePending = c.pastePending[:0]
		c.pasteAt = time.Now()
		c.stateAt = c.pasteAt
	case "201~":
		// Stray end marker: nothing to close.
	case "C":
		c.moveCursorLocked(1)
	case "D":
		c.moveCursorLocked(-1)
	case "H", "1~", "7~":
		c.cursor = 0
	case "F", "4~", "8~":
		c.cursor = len(c.draft)
	case "3~":
		c.deleteAtCursorLocked()
	}
}

// moveCursorLocked moves the insertion point by one rune, clamped to the draft.
func (c *promptCapture) moveCursorLocked(delta int) {
	if !c.enabled {
		return
	}
	c.cursor += delta
	if c.cursor < 0 {
		c.cursor = 0
	}
	if c.cursor > len(c.draft) {
		c.cursor = len(c.draft)
	}
}

// deleteAtCursorLocked removes the rune to the right of the insertion point.
func (c *promptCapture) deleteAtCursorLocked() {
	if !c.enabled || c.cursor < 0 || c.cursor >= len(c.draft) {
		return
	}
	c.draft = append(c.draft[:c.cursor], c.draft[c.cursor+1:]...)
}

func (c *promptCapture) resetParserLocked() {
	c.state = captureNormal
	c.seq = c.seq[:0]
	c.paste = c.paste[:0]
	c.pastePending = c.pastePending[:0]
	c.utf8buf = c.utf8buf[:0]
	c.oscEsc = false
	c.escAt = time.Time{}
	c.lastESC = time.Time{}
	c.stateAt = time.Time{}
	c.pasteAt = time.Time{}
}

func (c *promptCapture) insertLocked(s string) {
	if !c.enabled || s == "" {
		return
	}
	rs := []rune(s)
	if c.cursor < 0 || c.cursor > len(c.draft) {
		c.cursor = len(c.draft)
	}
	next := make([]rune, 0, len(c.draft)+len(rs))
	next = append(next, c.draft[:c.cursor]...)
	next = append(next, rs...)
	next = append(next, c.draft[c.cursor:]...)
	c.draft = next
	c.cursor += len(rs)
}

func (c *promptCapture) backspaceLocked() {
	if !c.enabled || c.cursor <= 0 || len(c.draft) == 0 {
		return
	}
	if c.cursor > len(c.draft) {
		c.cursor = len(c.draft)
	}
	c.draft = append(c.draft[:c.cursor-1], c.draft[c.cursor:]...)
	c.cursor--
}

// joinImageMarkers appends image markers to a prompt so the agent resolves them
// at send time. Markers are plain text, which is what lets a queued prompt carry
// an attachment through the same path as a typed one.
func joinImageMarkers(text string, markers []string) string {
	if len(markers) == 0 {
		return text
	}
	joined := strings.Join(markers, "\n")
	if strings.TrimSpace(text) == "" {
		return joined
	}
	return text + "\n\n" + joined
}

// attachImageLocked runs the Ctrl+V clipboard callback and remembers the marker
// for the prompt being typed. A clipboard without an image is the common case
// and not an error to report: the badge simply does not change.
func (c *promptCapture) attachImageLocked() {
	if c.attach == nil {
		return
	}
	marker, err := c.attach()
	if err != nil || marker == "" {
		return
	}
	for _, existing := range c.images {
		if existing == marker {
			return
		}
	}
	c.images = append(c.images, marker)
}

// enqueueLocked moves the finished draft into the queue. When the animated line
// owns the cursor row the queue count is shown there instead of printing a
// permanent line, which would desynchronize the spinner's row accounting.
func (c *promptCapture) enqueueLocked() {
	text := strings.TrimSpace(string(c.draft))
	if text == "" && len(c.images) == 0 {
		return
	}
	// Queue commands typed into the live prompt line act on the pending list
	// instead of queueing themselves; with no queue (or a bad index) they do
	// nothing and are not kept.
	if cmd, n, ok := parsePromptQueueCommand(text); ok {
		switch cmd {
		case "/cancel":
			if n == 0 {
				c.cancelAllQueuedLocked()
			} else {
				c.cancelQueuedLocked(n)
			}
		case "/top":
			c.moveQueuedToFrontLocked(n)
		case "/push":
			c.markQueuedPriorityLocked(n)
		case "/edit":
			if pulled, ok := c.takeQueuedLocked(n); ok {
				c.draft = []rune(pulled)
				c.cursor = len(c.draft)
			}
		}
		if cmd != "/edit" {
			c.draft = c.draft[:0]
			c.cursor = 0
		}
		return
	}
	// A slash command typed mid-run is not a model prompt: queue it for the
	// agent loop, which runs it at the next safe point, between model calls.
	if strings.HasPrefix(text, "/") {
		c.commands = append(c.commands, text)
		c.draft = c.draft[:0]
		c.cursor = 0
		c.images = nil
		c.clearPaintedLocked()
		return
	}
	c.queue = append(c.queue, QueuedPrompt{Text: joinImageMarkers(text, c.images)})
	c.draft = c.draft[:0]
	c.cursor = 0
	c.images = nil
	c.clearPaintedLocked()
	// The prompt now shows in the pending list above the box; printing it in the
	// transcript would make it look like a message that was already sent.
}

// take drains the draft, its attachments and the queue for the composer.
func (c *promptCapture) take() (string, []string, []QueuedPrompt) {
	c.mu.Lock()
	defer c.mu.Unlock()
	draft := strings.TrimSpace(string(c.draft))
	images := append([]string(nil), c.images...)
	queue := append([]QueuedPrompt(nil), c.queue...)
	c.draft = c.draft[:0]
	c.cursor = 0
	c.images = nil
	c.queue = nil
	c.clearPaintedLocked()
	return draft, images, queue
}

// parsePromptQueueCommand parses "/cancel N", "/cancel all", "/top N",
// "/push N" or "/edit N" (N > 0) case-insensitively. A zero N means "all" and
// is only valid for /cancel.
func parsePromptQueueCommand(text string) (cmd string, n int, ok bool) {
	fields := strings.Fields(text)
	if len(fields) != 2 {
		return "", 0, false
	}
	cmd = strings.ToLower(fields[0])
	switch cmd {
	case "/cancel", "/top", "/push", "/edit":
	default:
		return "", 0, false
	}
	if cmd == "/cancel" {
		switch strings.ToLower(fields[1]) {
		case "all", "*":
			return cmd, 0, true
		}
	}
	n, err := strconv.Atoi(fields[1])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return cmd, n, true
}

// takeDraft removes the unfinished draft and leaves the queue untouched.
func (c *promptCapture) takeDraft() (string, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	draft := strings.TrimSpace(string(c.draft))
	images := append([]string(nil), c.images...)
	c.draft = c.draft[:0]
	c.cursor = 0
	c.images = nil
	c.clearPaintedLocked()
	return draft, images
}

// moveQueuedToFront moves the n-th queued prompt (1-based) to the top of the
// list: /top N.
func (c *promptCapture) moveQueuedToFront(n int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.moveQueuedToFrontLocked(n)
}

func (c *promptCapture) moveQueuedToFrontLocked(n int) bool {
	if n < 1 || n > len(c.queue) {
		return false
	}
	item := c.queue[n-1]
	c.queue = append([]QueuedPrompt{item}, append(c.queue[:n-1], c.queue[n:]...)...)
	c.clearPaintedLocked()
	return true
}

// markPriority flags the n-th queued prompt (1-based) to run at the next safe
// point in the current turn: /push N. It stays in the queue (painted yellow)
// until the agent takes it.
func (c *promptCapture) markPriority(n int) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.markQueuedPriorityLocked(n)
}

func (c *promptCapture) markQueuedPriorityLocked(n int) (string, bool) {
	if n < 1 || n > len(c.queue) {
		return "", false
	}
	c.queue[n-1].Priority = true
	c.clearPaintedLocked()
	return c.queue[n-1].Text, true
}

// takePriority pops the oldest prompt flagged with /push N. The agent calls it
// at the top of a loop iteration, after a tool call finishes.
func (c *promptCapture) takePriority() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, item := range c.queue {
		if !item.Priority {
			continue
		}
		c.queue = append(c.queue[:i], c.queue[i+1:]...)
		c.clearPaintedLocked()
		return item.Text, true
	}
	return "", false
}

// takeCommand pops the next slash command typed while the turn was running.
// The agent loop calls it at the top of an iteration and runs the command
// itself, so it never reaches the model as a prompt.
func (c *promptCapture) takeCommand() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.commands) == 0 {
		return "", false
	}
	line := c.commands[0]
	c.commands = c.commands[1:]
	c.clearPaintedLocked()
	return line, true
}

// snapshotCommands copies the slash commands still waiting for the next safe
// point.
func (c *promptCapture) snapshotCommands() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.commands...)
}

// takeQueued removes the n-th queued prompt without returning it to the queue:
// /edit N hands it back to the prompt so it can be edited.
func (c *promptCapture) takeQueued(n int) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.takeQueuedLocked(n)
}

func (c *promptCapture) takeQueuedLocked(n int) (string, bool) {
	if n < 1 || n > len(c.queue) {
		return "", false
	}
	text := c.queue[n-1].Text
	c.queue = append(c.queue[:n-1], c.queue[n:]...)
	c.clearPaintedLocked()
	return text, true
}

// cancelAllQueued clears every pending prompt: /cancel all. It returns how many
// were dropped.
func (c *promptCapture) cancelAllQueued() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cancelAllQueuedLocked()
}

func (c *promptCapture) cancelAllQueuedLocked() int {
	count := len(c.queue)
	c.queue = nil
	c.clearPaintedLocked()
	return count
}

// cancelQueued removes the n-th queued prompt (1-based) and returns it. It is
// how /cancel N works both from the composer and from the live prompt line.
func (c *promptCapture) cancelQueued(n int) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cancelQueuedLocked(n)
}

func (c *promptCapture) cancelQueuedLocked(n int) (string, bool) {
	if n < 1 || n > len(c.queue) {
		return "", false
	}
	text := c.queue[n-1].Text
	c.queue = append(c.queue[:n-1], c.queue[n:]...)
	c.clearPaintedLocked()
	return text, true
}

// dequeue pops the next queued prompt. Prompts enqueued with Enter are a
// pipeline: they run when the turn ends, not when the user presses Enter again.
// A prompt flagged with /push N jumps the line, so it is popped first.
func (c *promptCapture) dequeue() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.queue) == 0 {
		return "", false
	}
	idx := 0
	for i, item := range c.queue {
		if item.Priority {
			idx = i
			break
		}
	}
	next := c.queue[idx].Text
	c.queue = append(c.queue[:idx], c.queue[idx+1:]...)
	return next, true
}

// snapshotQueue copies the pending prompts.
func (c *promptCapture) snapshotQueue() []QueuedPrompt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]QueuedPrompt(nil), c.queue...)
}

// holdNext makes the next GetInput review the queue instead of running it.
func (c *promptCapture) holdNext() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.holdOnce = true
}

// takeHold consumes the one-shot hold.
func (c *promptCapture) takeHold() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	held := c.holdOnce
	c.holdOnce = false
	return held
}

// setQueue stores the prompts the composer left pending, so the next prompt
// shows them again instead of dropping them.
func (c *promptCapture) setQueue(queue []QueuedPrompt) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queue = append([]QueuedPrompt(nil), queue...)
}

// setTaskLabel updates the current checklist item shown on the box border. The
// label is plain text; the border renderer styles and truncates it.
func (c *promptCapture) setTaskLabel(label string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	label = strings.TrimSpace(label)
	if c.task == label {
		return
	}
	c.task = label
	c.repaintLocked()
}

// pendingQueue reports how many prompts are queued (used by tests and status).
func (c *promptCapture) pendingQueue() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.queue)
}

func (c *promptCapture) repaintLocked() {
	c.clearPaintedLocked()
	c.paintLocked()
}

func (c *promptCapture) clearPaintedLocked() {
	if !c.visible || c.raw == nil {
		return
	}
	fmt.Fprint(c.raw, clearPendingRows(c.visibleRows))
	c.visible = false
	c.visibleRows = 0
}

func (c *promptCapture) paintLocked() {
	if !c.enabled || c.visible || c.spinning || c.suspended || !c.atLineStart || c.raw == nil {
		return
	}
	box, rows := c.footerLocked()
	if box == "" {
		return
	}
	fmt.Fprint(c.raw, "\r\x1b[2K", box)
	c.visible = true
	c.visibleRows = rows
}

// captureBoxMaxContentRows bounds the draft box: a long prompt scrolls to its
// tail, which is where the cursor is and what the user is typing.
const captureBoxMaxContentRows = 4

// captureQueueShown bounds how many pending prompts are stacked above the box.
const captureQueueShown = 3

// captureCommandShown bounds how many pending slash commands are listed above
// the box. They usually run at the next step, so the list is short-lived.
const captureCommandShown = 2

// A queued prompt's own text wears a dark green, distinct from the dim gray
// hint and the lime index: it is the user's words waiting to run, not chrome.
// A prompt pushed with /push N wears yellow instead: it runs inside the
// current turn, at the next safe point.
var (
	captureQueueHintStyle          = lipgloss.NewStyle().Foreground(lipgloss.Color("242"))
	captureQueueIndexStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true)
	captureQueueTextStyle          = lipgloss.NewStyle().Foreground(lipgloss.Color("28"))
	captureQueuePriorityIndexStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Bold(true)
	captureQueuePriorityTextStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Bold(true)
	// captureTotalStyle is the total clock on the box's bottom border: dim, so
	// it reads as chrome next to the phase tag and the task.
	captureTotalStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	// The edit counter mirrors a diff: added lines in green, removed in red.
	captureEditAddStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	captureEditRemoveStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
)

// footerLocked renders the pending prompts and slash commands above the input
// box. Queued prompts are not transcript lines: they wait for this turn to end
// (or for the next safe point when pushed), so they belong next to the composer
// that accepted them. Slash commands also run at the next safe point, but the
// runtime executes them instead of the model.
func (c *promptCapture) footerLocked() (string, int) {
	box, boxRows := c.boxLocked()
	cols := c.colsLocked()
	dim := captureQueueHintStyle

	var b strings.Builder
	extraRows := 0

	if len(c.queue) > 0 {
		shown := c.queue
		if len(shown) > captureQueueShown {
			shown = shown[len(shown)-captureQueueShown:]
		}
		header := fmt.Sprintf("queued %d · they run when this turn ends", len(c.queue))
		pushed := 0
		for _, item := range c.queue {
			if item.Priority {
				pushed++
			}
		}
		if pushed > 0 {
			header = fmt.Sprintf("queued %d · %d pushed to run at the next step", len(c.queue), pushed)
		}
		fmt.Fprintf(&b, "%s\n", dim.Render(truncateANSIWidth(header, cols-2)))
		first := len(c.queue) - len(shown)
		for i, item := range shown {
			line := strings.SplitN(strings.ReplaceAll(item.Text, "\r\n", "\n"), "\n", 2)[0]
			line = strings.Join(strings.Fields(line), " ")
			textWidth := cols - 8
			if textWidth < 8 {
				textWidth = 8
			}
			indexStyle := captureQueueIndexStyle
			textStyle := captureQueueTextStyle
			if item.Priority {
				indexStyle = captureQueuePriorityIndexStyle
				textStyle = captureQueuePriorityTextStyle
			}
			fmt.Fprintf(&b, " %s %s\n", indexStyle.Render(fmt.Sprintf("[%d]", first+i+1)), textStyle.Render(truncateANSIWidth(line, textWidth)))
		}
		extraRows += 1 + len(shown)
	}

	if len(c.commands) > 0 {
		shown := c.commands
		if len(shown) > captureCommandShown {
			shown = shown[len(shown)-captureCommandShown:]
		}
		header := fmt.Sprintf("commands %d · they run at the next step", len(c.commands))
		fmt.Fprintf(&b, "%s\n", dim.Render(truncateANSIWidth(header, cols-2)))
		for _, cmd := range shown {
			fmt.Fprintf(&b, " %s\n", captureQueuePriorityTextStyle.Render(truncateANSIWidth("↪ "+cmd, cols-2)))
		}
		extraRows += 1 + len(shown)
	}

	if len(c.images) > 0 {
		label := fmt.Sprintf("📎 %d images attached · Enter queues them with the prompt", len(c.images))
		if len(c.images) == 1 {
			label = "📎 1 image attached · Enter queues it with the prompt"
		}
		fmt.Fprintf(&b, "%s\n", captureQueueTextStyle.Render(truncateANSIWidth(label, cols-2)))
		extraRows++
	}

	b.WriteString(box)
	return b.String(), boxRows + extraRows
}

// boxLocked renders the draft with the same rounded box the composer uses, so
// the place to type looks the same whether the agent is idle or working. It
// returns the box and the number of terminal rows it occupies.
func (c *promptCapture) boxLocked() (string, int) {
	cols := c.colsLocked()
	boxWidth := cols - 2
	if boxWidth < 12 {
		boxWidth = cols
		if boxWidth < 6 {
			boxWidth = 6
		}
	}
	inner := boxWidth - 4
	if inner < 2 {
		inner = 2
	}

	accent := lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("242"))
	// Same caret as the composer: a reversed cell at the insertion point. On an
	// empty box it sits right after the prompt, before the placeholder, instead
	// of trailing the hint as if the hint were typed text.
	cursor := lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Reverse(true).Render(" ")
	prompt := accent.Render(">") + " "

	// One logical line per newline, with the prompt on the first and alignment
	// spaces on the rest.
	prefixLines := func(text string) []string {
		raw := strings.Split(text, "\n")
		out := make([]string, 0, len(raw))
		for i, ln := range raw {
			if i == 0 {
				out = append(out, prompt+ln)
			} else {
				out = append(out, "  "+ln)
			}
		}
		return out
	}
	wrapAll := func(lines []string) []string {
		var out []string
		for _, ln := range lines {
			out = append(out, wrapANSILine(ln, inner)...)
		}
		return out
	}

	runes := []rune(string(c.draft))
	cur := c.cursor
	if cur < 0 {
		cur = 0
	}
	if cur > len(runes) {
		cur = len(runes)
	}

	var wrapped []string
	if len(runes) == 0 {
		hint := " type to queue a prompt · Enter adds it to the queue"
		if c.attach != nil {
			hint = " type to queue a prompt · Enter adds it · Ctrl+G attaches an image"
		}
		wrapped = wrapAll([]string{prompt + cursor + dim.Render(hint)})
	} else {
		// Wrap what precedes the caret to learn its row, then the whole display
		// with the caret placed between the two halves: the box must show the
		// insertion point wherever it is, not only at the end.
		caretRow := len(wrapAll(prefixLines(string(runes[:cur])))) - 1
		if caretRow < 0 {
			caretRow = 0
		}
		display := string(runes[:cur]) + cursor + string(runes[cur:])
		wrapped = wrapAll(prefixLines(display))
		if len(wrapped) > captureBoxMaxContentRows {
			start := caretRow - captureBoxMaxContentRows + 1
			if start < 0 {
				start = 0
			}
			if maxStart := len(wrapped) - captureBoxMaxContentRows; start > maxStart {
				start = maxStart
			}
			wrapped = wrapped[start:]
			if len(wrapped) > captureBoxMaxContentRows {
				wrapped = wrapped[:captureBoxMaxContentRows]
			}
		}
	}

	task := ""
	if c.task != "" {
		task = lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Bold(true).Render(c.task)
	}
	box := renderBoxWithBottomTitles(wrapped, lipgloss.NewStyle().Foreground(lipgloss.Color("42")), boxWidth, c.phaseTitleLocked(), task, c.editBadgeLocked(), c.totalTitleLocked())
	return box, strings.Count(box, "\n") + 1
}

func (c *promptCapture) colsLocked() int {
	cols := terminalColumns(c.raw)
	if cols <= 0 {
		cols = 80
	}
	return cols
}

// liveWriter is the writer every UI print goes through in the hybrid TUI. It
// only adds the draft-line protocol; the bytes are written untouched.
type liveWriter struct {
	ui *PlainUI
	w  io.Writer
}

func (l *liveWriter) Write(p []byte) (int, error) {
	return l.ui.capture.write(l.w, p)
}

// Fd forwards the terminal descriptor so width detection keeps working with the
// writer wrapped.
func (l *liveWriter) Fd() uintptr {
	if f, ok := l.w.(interface{ Fd() uintptr }); ok {
		return f.Fd()
	}
	return 0
}
