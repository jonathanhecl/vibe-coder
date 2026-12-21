package tui

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
)

func newTestCapture(raw *bytes.Buffer) *promptCapture {
	c := &promptCapture{}
	c.setRaw(raw, NewStyleForTest(true))
	c.setEnabled(true)
	return c
}

// Typing during a run builds a draft; Enter moves it to the queue so the turn
// does not lose it.
func TestCaptureDraftBecomesQueuedPrompt(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("arregla el test"))
	c.handle([]byte("\r"))

	if got := c.pendingQueue(); got != 1 {
		t.Fatalf("queued=%d, want 1", got)
	}
	draft, _, queue := c.take()
	if draft != "" {
		t.Fatalf("draft=%q, want empty after Enter", draft)
	}
	if len(queue) != 1 || queue[0].Text != "arregla el test" {
		t.Fatalf("queue=%#v", queue)
	}
	// The prompt is stacked above the input box as a pending item, not printed
	// in the transcript as if it had already been sent.
	out := raw.String()
	if !strings.Contains(out, "queued 1") || !strings.Contains(out, "[1] arregla el test") {
		t.Fatalf("pending prompt missing from the footer: %q", out)
	}
	if q, box := strings.LastIndex(out, "queued 1"), strings.LastIndex(out, "╭"); q < 0 || box < q {
		t.Fatalf("the pending prompt must sit above the box: %q", out)
	}
}

// A run can end with text still being typed: it stays a draft for the composer.
func TestCaptureKeepsUnfinishedDraft(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("a medio escribir"))
	draft, _, queue := c.take()

	if draft != "a medio escribir" || len(queue) != 0 {
		t.Fatalf("draft=%q queue=%#v", draft, queue)
	}
}

// Backspace edits the draft, Ctrl+U clears it, and a Delete escape sequence
// behaves like backspace.
func TestCaptureEditingKeys(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("abc"))
	c.handle([]byte{0x7f})
	draft, _, _ := c.take()
	if draft != "ab" {
		t.Fatalf("draft=%q, want %q", draft, "ab")
	}

	c.handle([]byte("borrame"))
	c.handle([]byte{0x15})
	draft, _, _ = c.take()
	if draft != "" {
		t.Fatalf("Ctrl+U left %q", draft)
	}
}

// A multi-byte rune can arrive split across reads and must still be inserted.
func TestCaptureSplitsUTF8AcrossReads(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte{0xc3})
	c.handle([]byte{0xb1})
	draft, _, _ := c.take()
	if draft != "ñ" {
		t.Fatalf("draft=%q, want ñ", draft)
	}
}

// Bracketed paste inserts its payload as-is, newlines included, instead of
// submitting on the first line.
func TestCaptureBracketedPaste(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("\x1b[200~primera\nsegunda\x1b[201~"))
	if got := c.pendingQueue(); got != 0 {
		t.Fatalf("a paste must not submit, queued=%d", got)
	}
	draft, _, _ := c.take()
	if draft != "primera\nsegunda" {
		t.Fatalf("draft=%q", draft)
	}
}

// Two ESC presses still cancel the run.
func TestCaptureDoubleESC(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	if c.handle([]byte{0x1b}) {
		t.Fatal("a single ESC must not cancel")
	}
	if !c.handle([]byte{0x1b}) {
		t.Fatal("two ESC presses must cancel the run")
	}
}

// A slow double-tap that exceeds the old 500 ms window must still cancel; the
// second press restarts the pair when it arrives after the window.
func TestCaptureDoubleESCAcceptsSlowDoubleTap(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	if c.handle([]byte{0x1b}) {
		t.Fatal("a single ESC must not cancel")
	}
	c.mu.Lock()
	c.escAt = time.Now().Add(-captureESCWindow + 200*time.Millisecond)
	c.mu.Unlock()
	if !c.handle([]byte{0x1b}) {
		t.Fatal("two ESC presses inside the window must cancel")
	}
}

// Presses outside the window must not cancel, and the newer press starts a
// fresh pair so a following quick ESC completes it.
func TestCaptureStaleDoubleESCStartsFreshPair(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	if c.handle([]byte{0x1b}) {
		t.Fatal("a single ESC must not cancel")
	}
	c.mu.Lock()
	c.escAt = time.Now().Add(-captureESCWindow - 500*time.Millisecond)
	c.mu.Unlock()
	if c.handle([]byte{0x1b}) {
		t.Fatal("ESC presses outside the window must not cancel")
	}
	if !c.handle([]byte{0x1b}) {
		t.Fatal("a quick ESC after a stale one must cancel")
	}
}

// A truncated CSI sequence used to keep the parser in captureCSI forever,
// swallowing every later ESC; pressing ESC twice must escape it and cancel.
func TestCaptureTruncatedSequenceDoesNotSwallowESC(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("\x1b["))
	if !c.handle([]byte{0x1b, 0x1b}) {
		t.Fatalf("ESC twice after a truncated CSI must cancel (state=%v)", c.state)
	}
}

// A partial or malformed UTF-8 rune must not swallow the ESC that follows it.
func TestCapturePartialUTF8DoesNotSwallowESC(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte{0xc3})
	if !c.handle([]byte{0x1b, 0x1b}) {
		t.Fatalf("ESC twice after a split UTF-8 rune must cancel (state=%v)", c.state)
	}
}

// Arrow keys are CSI sequences, not standalone ESC presses: two in a row must
// never be mistaken for a double-ESC cancel.
func TestCaptureArrowKeysDoNotCancel(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	if c.handle([]byte("\x1b[A\x1b[B\x1b[C\x1b[D")) {
		t.Fatal("arrow keys must not trigger double-ESC cancellation")
	}
	if c.handle([]byte{0x1b}) {
		t.Fatal("a lone ESC after arrow keys must not cancel")
	}
	if !c.handle([]byte{0x1b}) {
		t.Fatal("a real double-ESC must still cancel after arrow keys")
	}
}

// A paste larger than capturePasteLimit used to truncate the head on every
// byte, discarding the end marker and leaving the parser stuck in capturePaste
// (every later key, including ESC, swallowed). It must close and ESC must work.
func TestCaptureLargePasteStillClosesAndEscCancels(t *testing.T) {
	t.Parallel()
	var c promptCapture
	c.setEnabled(false)

	in := make([]byte, 0, capturePasteLimit+2048)
	in = append(in, []byte("\x1b[200~")...)
	in = append(in, bytes.Repeat([]byte("a"), capturePasteLimit+1024)...)
	in = append(in, []byte("\x1b[201~")...)
	c.handle(in)

	if c.state != captureNormal {
		t.Fatalf("parser stuck in state %v after a large paste", c.state)
	}
	c.handle([]byte{0x1b})
	if !c.handle([]byte{0x1b}) {
		t.Fatal("ESC twice after a large paste must cancel")
	}
}

// An unterminated bracketed paste must not trap the parser forever: after the
// idle timeout the next bytes are handled normally and ESC works again.
func TestCaptureUnterminatedPasteTimesOut(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("\x1b[200~some text without an end marker"))
	c.mu.Lock()
	c.pasteAt = time.Now().Add(-capturePasteIdleTimeout - time.Second)
	c.mu.Unlock()
	if !c.handle([]byte{0x1b, 0x1b}) {
		t.Fatalf("ESC twice after a stuck paste must cancel (state=%v)", c.state)
	}
}

// An OSC sequence that never terminates must time out instead of swallowing
// every later keystroke, and ESC ESC inside it must eventually cancel.
func TestCaptureStuckOSCRecovers(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("\x1b]0;window title"))
	c.mu.Lock()
	c.stateAt = time.Now().Add(-captureSeqTimeout - 100*time.Millisecond)
	c.mu.Unlock()
	if !c.handle([]byte{0x1b, 0x1b}) {
		t.Fatalf("ESC twice after a stuck OSC must cancel (state=%v)", c.state)
	}
}

// The draft line is erased before streamed content and repainted after, so it
// never glues itself to the model's output.
func TestCaptureDraftLineAroundStreamedWrite(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("hola"))
	if !strings.Contains(raw.String(), "hola") {
		t.Fatalf("draft was not painted: %q", raw.String())
	}
	raw.Reset()

	if _, err := c.write(&raw, []byte("respuesta\n")); err != nil {
		t.Fatal(err)
	}
	out := raw.String()
	content := strings.Index(out, "respuesta")
	draft := strings.LastIndex(out, "hola")
	if content < 0 || draft < 0 {
		t.Fatalf("missing content or draft: %q", out)
	}
	if draft < content {
		t.Fatalf("the draft must be repainted after the streamed line: %q", out)
	}
	if !strings.Contains(out[:content], "\r\x1b[2K") {
		t.Fatalf("the draft row must be cleared before content: %q", out[:content])
	}
}

// A partial line (no trailing newline) must not get a draft row painted under
// it: the cursor is not at a line start and the next chunk continues the line.
func TestCaptureWaitsForLineStart(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("hola"))
	raw.Reset()
	if _, err := c.write(&raw, []byte("parcial")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw.String(), "✎") {
		t.Fatalf("draft must not be painted mid-line: %q", raw.String())
	}
}

// While a tool runs, the spinner block carries the draft as a second row so the
// animation keeps accounting for both rows and clears them together.
func TestSpinnerFrameCarriesDraft(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer

	ui := &PlainUI{out: &raw, style: NewStyleForTest(true)}
	ui.capture.setRaw(&raw, ui.style)
	ui.capture.setEnabled(true)

	// The prompt box is visible from the start, so a user looking at a running
	// turn knows where to type.
	if got := ui.spinnerFrameText("Shell $ ls", 0, "1s"); !strings.Contains(got, "type to queue a prompt") {
		t.Fatalf("the spinner must show the prompt box: %q", got)
	}

	ui.capture.handle([]byte("mientras corre"))
	frame := ui.spinnerFrameText("Shell $ ls", 0, "1s")
	if !strings.Contains(frame, "\n") || !strings.Contains(frame, "mientras corre") {
		t.Fatalf("draft missing from the spinner block: %q", frame)
	}
}

// The prompt line is painted the moment the run starts, not only after the first
// keystroke: an invisible composer looks exactly like a missing feature.
func TestCaptureShowsPromptLineOnEnable(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer

	c := &promptCapture{}
	c.setRaw(&raw, NewStyleForTest(true))
	c.setEnabled(true)

	out := raw.String()
	if !strings.Contains(out, "╭") || !strings.Contains(out, "type to queue a prompt") {
		t.Fatalf("no prompt box after enabling capture: %q", out)
	}
}

// Queued prompts are a pipeline: the next one runs when the turn ends, without
// another Enter, in the order they were typed.
func TestCaptureDequeuesInOrder(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("primero\r"))
	c.handle([]byte("segundo\r"))
	if got := c.pendingQueue(); got != 2 {
		t.Fatalf("queued=%d, want 2", got)
	}

	for _, want := range []string{"primero", "segundo"} {
		got, ok := c.dequeue()
		if !ok || got != want {
			t.Fatalf("dequeue = (%q, %t), want %q", got, ok, want)
		}
	}
	if _, ok := c.dequeue(); ok {
		t.Fatal("an empty queue must not dequeue")
	}
}

// /push N flags a queued prompt to run at the next safe point and leaves it in
// the queue; the agent takes it with takePriority.
func TestCapturePushMarksPriority(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("primero\r"))
	c.handle([]byte("segundo\r"))
	c.handle([]byte("tercero\r"))
	c.handle([]byte("/push 3\r"))

	if got, ok := c.takePriority(); !ok || got != "tercero" {
		t.Fatalf("takePriority = (%q, %t), want tercero", got, ok)
	}
	if _, ok := c.takePriority(); ok {
		t.Fatal("only one prompt was pushed")
	}
	if got := c.pendingQueue(); got != 2 {
		t.Fatalf("queued=%d, want 2", got)
	}
}

// A pushed prompt jumps the line when the turn ends before the agent took it.
func TestCaptureDequeuePrefersPriority(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("primero\r"))
	c.handle([]byte("segundo\r"))
	c.handle([]byte("/push 2\r"))

	if got, ok := c.dequeue(); !ok || got != "segundo" {
		t.Fatalf("dequeue = (%q, %t), want the pushed prompt", got, ok)
	}
	if got, ok := c.dequeue(); !ok || got != "primero" {
		t.Fatalf("dequeue = (%q, %t), want primero", got, ok)
	}
}

// /top N still moves the prompt to the front without flagging priority.
func TestCaptureTopMovesWithoutPriority(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("primero\r"))
	c.handle([]byte("segundo\r"))
	c.handle([]byte("/top 2\r"))

	queue := c.snapshotQueue()
	if len(queue) != 2 || queue[0].Text != "segundo" || queue[1].Text != "primero" {
		t.Fatalf("queue = %#v", queue)
	}
	if queue[0].Priority || queue[1].Priority {
		t.Fatalf("/top must not flag priority: %#v", queue)
	}
}

// The live line must turn bracketed paste back on: GetInput disables it when it
// returns, and without the mode a multiline paste arrives as separate lines.
func TestCaptureEnablesBracketedPasteWhileActive(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := &promptCapture{}
	c.setRaw(&raw, NewStyleForTest(true))

	c.setEnabled(true)
	if !strings.Contains(raw.String(), enableBracketedPaste) {
		t.Fatalf("enabling capture must enable bracketed paste, got %q", raw.String())
	}

	raw.Reset()
	c.setEnabled(false)
	if !strings.Contains(raw.String(), disableBracketedPaste) {
		t.Fatalf("disabling capture must disable bracketed paste, got %q", raw.String())
	}
}

// A bracketed multiline paste stays one draft and becomes one queued prompt,
// instead of each pasted line turning into its own queue entry.
func TestCaptureMultilinePasteIsOnePrompt(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("\x1b[200~linea uno\nlinea dos\nlinea tres\x1b[201~"))
	c.handle([]byte("\r"))

	queue := c.snapshotQueue()
	if len(queue) != 1 {
		t.Fatalf("queue=%#v, want exactly one prompt", queue)
	}
	want := "linea uno\nlinea dos\nlinea tres"
	if queue[0].Text != want {
		t.Fatalf("queued text = %q, want %q", queue[0].Text, want)
	}
}

// A slash command typed mid-run is not a model prompt: it waits for the agent
// loop, which runs it at the next safe point.
func TestCaptureSlashCommandQueuesForTheAgent(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("/save\r"))
	c.handle([]byte("un prompt\r"))

	if got := c.pendingQueue(); got != 1 {
		t.Fatalf("queued prompts=%d, want 1 (the command must not be a prompt)", got)
	}
	if got, ok := c.takeCommand(); !ok || got != "/save" {
		t.Fatalf("takeCommand = (%q, %t), want /save", got, ok)
	}
	if _, ok := c.takeCommand(); ok {
		t.Fatal("only one command was typed")
	}
	if queue := c.snapshotQueue(); len(queue) != 1 || queue[0].Text != "un prompt" {
		t.Fatalf("queue = %#v", queue)
	}
}

// The unfinished draft is handed to the composer without touching the queue.
func TestCaptureTakeDraftLeavesQueue(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("en cola\r"))
	c.handle([]byte("a medio escribir"))

	draft, _ := c.takeDraft()
	if draft != "a medio escribir" {
		t.Fatalf("draft=%q", draft)
	}
	if got := c.pendingQueue(); got != 1 {
		t.Fatalf("takeDraft must not consume the queue, got %d", got)
	}
}

// A cancellation holds the queue for one prompt: Ctrl+C must not run what was
// queued on the way out, but the next prompt reviews it instead of losing it.
func TestCaptureQueueHoldIsOneShot(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	if c.takeHold() {
		t.Fatal("nothing holds the queue yet")
	}
	c.holdNext()
	if !c.takeHold() {
		t.Fatal("holdNext must hold the next prompt")
	}
	if c.takeHold() {
		t.Fatal("the hold must be consumed once")
	}
}

// A multi-line draft keeps its line breaks inside the box instead of collapsing
// into one unreadable row.
func TestCaptureBoxKeepsLineBreaks(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("\x1b[200~linea uno\nlinea dos\x1b[201~"))
	out := raw.String()

	if !strings.Contains(out, "linea uno") || !strings.Contains(out, "linea dos") {
		t.Fatalf("both lines must render: %q", out)
	}
	if got := strings.Count(out, "\n"); got < 3 {
		t.Fatalf("a two-line draft needs top border + 2 rows + bottom, got %d newlines: %q", got, out)
	}
}

// A draft longer than the box scrolls to its tail: the part being typed is what
// stays visible.
func TestCaptureBoxShowsTheTailOfALongDraft(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	head := "INICIO-DEL-TEXTO"
	tail := "FINAL-QUE-ESTOY-ESCRIBIENDO"
	c.handle([]byte(head + strings.Repeat("x", 1000) + tail))
	out := raw.String()

	// The tail may wrap across the last row, so check its closing characters.
	if !strings.Contains(out, tail[len(tail)-6:]) {
		t.Fatalf("the tail must stay visible: %q", out)
	}
	if strings.Contains(out, head) {
		t.Fatalf("a long draft must scroll, not overflow its box: %q", out)
	}
}

// The painted box is erased by its full row count before content is printed, so
// no border tails survive under a streamed line.
func TestCaptureBoxIsClearedByRows(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("hola"))
	raw.Reset()
	if _, err := c.write(&raw, []byte("respuesta\n")); err != nil {
		t.Fatal(err)
	}
	out := raw.String()
	if !strings.Contains(out, "\x1b[1A") {
		t.Fatalf("a multi-row box must move up to erase every row: %q", out)
	}
	if !strings.Contains(out, "respuesta") {
		t.Fatalf("content missing: %q", out)
	}
}

// The box carries the turn state in its top border: thinking, working or the
// running tool, so a slow run is visibly doing something.
func TestCaptureBoxShowsPhaseTag(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	boxFor := func() string {
		c.mu.Lock()
		defer c.mu.Unlock()
		box, _ := c.boxLocked()
		return stripTestANSI(box)
	}

	c.setPhase(phaseThinking, "")
	if got := boxFor(); !strings.Contains(got, "● thinking") {
		t.Fatalf("thinking tag missing:\n%s", got)
	}

	c.setPhase(phaseWorking, "")
	if got := boxFor(); !strings.Contains(got, "● working") || strings.Contains(got, "thinking") {
		t.Fatalf("working tag missing:\n%s", got)
	}

	c.setPhase(phaseTool, "BackgroundRun")
	if got := boxFor(); !strings.Contains(got, "running BackgroundRun") {
		t.Fatalf("tool tag missing:\n%s", got)
	}

	c.setPhase(phaseIdle, "")
	if got := boxFor(); strings.Contains(got, "●") {
		t.Fatalf("idle box must have no tag:\n%s", got)
	}

	// The tag lives in the top border: both border rows keep the box width.
	c.setPhase(phaseThinking, "")
	lines := strings.Split(boxFor(), "\n")
	if len(lines) < 2 || displayWidth(lines[0]) != displayWidth(lines[1]) {
		t.Fatalf("titled box rows differ in width:\n%s", strings.Join(lines, "\n"))
	}
}

// "/cancel N" typed into the live prompt line drops a pending prompt instead of
// queueing itself.
func TestCaptureCancelCommandOnLiveLine(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("primero\r"))
	c.handle([]byte("segundo\r"))
	c.handle([]byte("/cancel 1\r"))

	if got := c.pendingQueue(); got != 1 {
		t.Fatalf("queued=%d, want 1", got)
	}
	draft, _, queue := c.take()
	if draft != "" {
		t.Fatalf("the command must not stay as a draft: %q", draft)
	}
	if len(queue) != 1 || queue[0].Text != "segundo" {
		t.Fatalf("queue=%#v, want [segundo]", queue)
	}
}

// "/cancel all" drops every pending prompt and is not queued itself.
func TestCaptureCancelAllCommandOnLiveLine(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("uno\r"))
	c.handle([]byte("dos\r"))
	c.handle([]byte("tres\r"))
	c.handle([]byte("/cancel all\r"))

	if got := c.pendingQueue(); got != 0 {
		t.Fatalf("queued=%d, want 0 after /cancel all", got)
	}
	if draft, _, _ := c.take(); draft != "" {
		t.Fatalf("the command must not become a draft: %q", draft)
	}
}

// With no pending prompt the command does nothing and is not kept.
func TestCaptureCancelCommandWithoutQueueIsNoOp(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("/cancel 2\r"))
	if got := c.pendingQueue(); got != 0 {
		t.Fatalf("queued=%d, want 0", got)
	}
	if draft, _, _ := c.take(); draft != "" {
		t.Fatalf("the command must not become a draft: %q", draft)
	}
}

// "/top N" moves the n-th pending prompt to the top and is not queued itself.
func TestCaptureTopCommandOnLiveLine(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("uno\r"))
	c.handle([]byte("dos\r"))
	c.handle([]byte("tres\r"))
	c.handle([]byte("/top 3\r"))

	_, _, queue := c.take()
	if len(queue) != 3 || queue[0].Text != "tres" || queue[1].Text != "uno" || queue[2].Text != "dos" {
		t.Fatalf("queue=%#v", queue)
	}
}

// "/edit N" pulls the n-th prompt out of the queue and into the draft, ready to
// be changed and queued again.
func TestCaptureEditCommandPullsIntoDraft(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("primero\r"))
	c.handle([]byte("segundo\r"))
	c.handle([]byte("/edit 1\r"))

	draft, _, queue := c.take()
	if draft != "primero" {
		t.Fatalf("draft=%q, want the edited prompt", draft)
	}
	if len(queue) != 1 || queue[0].Text != "segundo" {
		t.Fatalf("queue=%#v", queue)
	}
}

// refresh repaints the footer in place so the phase clock stays current while a
// renderer (live thinking) does not touch the transcript.
func TestCaptureRefreshRepaintsPhaseTag(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	if !c.live() {
		t.Fatal("an enabled capture with a writer must be live")
	}
	c.setPhase(phaseThinking, "")
	raw.Reset()
	c.refresh()
	if !strings.Contains(stripTestANSI(raw.String()), "● thinking") {
		t.Fatalf("refresh did not repaint the tag: %q", raw.String())
	}
}

// After the spinner erases its block the cursor is back at a line start; the
// footer must be paintable again even though the last write did not end in a
// newline (a spinner frame never does).
func TestCaptureNoteLineStartReenablesFooter(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	if _, err := c.write(&raw, []byte("\r⠋ frame\x1b[K")); err != nil { // spinner frame
		t.Fatal(err)
	}
	raw.Reset()
	c.refresh()
	if strings.Contains(raw.String(), "╭") {
		t.Fatalf("mid-line refresh must not paint: %q", raw.String())
	}

	c.noteLineStart()
	c.refresh()
	if !strings.Contains(raw.String(), "╭") {
		t.Fatalf("after noteLineStart the footer must paint: %q", raw.String())
	}
}

// A terminal reply (OSC colour query) or window title is not typing: it must be
// swallowed instead of landing in the prompt.
func TestCaptureSwallowsOperatingSystemCommands(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("\x1b]11;rgb:0000/0000/0000\x1b\\hola"))
	c.handle([]byte("\x1b]0;title\x07mundo"))
	draft, _, _ := c.take()
	if draft != "holamundo" {
		t.Fatalf("draft=%q, want the typed text only", draft)
	}
}

// The footer draws its own caret; the terminal's block cursor is hidden for the
// run and restored when it ends.
func TestCaptureHidesAndRestoresTerminalCursor(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	if !strings.Contains(raw.String(), cursorHide) {
		t.Fatalf("cursor not hidden when capture starts: %q", raw.String())
	}
	raw.Reset()
	c.setEnabled(false)
	if !strings.Contains(raw.String(), cursorShow) {
		t.Fatalf("cursor not restored when capture ends: %q", raw.String())
	}
}

// Arrows, Home/End, Backspace and Delete edit the draft around the insertion
// point, like the composer — not only at the end.
func TestCaptureCursorEditing(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("ac"))
	c.handle([]byte("\x1b[D")) // left
	c.handle([]byte("b"))
	if draft, _, _ := c.take(); draft != "abc" {
		t.Fatalf("insert at cursor: %q", draft)
	}

	c.handle([]byte("abc"))
	c.handle([]byte("\x1b[H")) // home
	c.handle([]byte("X"))
	c.handle([]byte("\x1b[F")) // end
	c.handle([]byte("Y"))
	if draft, _, _ := c.take(); draft != "XabcY" {
		t.Fatalf("home/end: %q", draft)
	}

	c.handle([]byte("abc"))
	c.handle([]byte("\x1b[D\x1b[D")) // cursor between a and b
	c.handle([]byte{0x7f})           // backspace deletes the rune to the left
	if draft, _, _ := c.take(); draft != "bc" {
		t.Fatalf("backspace at cursor: %q", draft)
	}

	c.handle([]byte("abc"))
	c.handle([]byte("\x1b[D\x1b[D"))
	c.handle([]byte("\x1b[3~")) // delete removes the rune under the cursor
	if draft, _, _ := c.take(); draft != "ac" {
		t.Fatalf("delete at cursor: %q", draft)
	}

	// SS3 home/end (some terminals).
	c.handle([]byte("ab"))
	c.handle([]byte("\x1bOH"))
	c.handle([]byte("Z"))
	c.handle([]byte("\x1bOF"))
	c.handle([]byte("!"))
	if draft, _, _ := c.take(); draft != "Zab!" {
		t.Fatalf("ss3 home/end: %q", draft)
	}
}

// Ctrl+U clears the whole draft, from wherever the cursor is.
func TestCaptureClearAllAndKillToEnd(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("texto completo"))
	c.handle([]byte{0x01}) // Ctrl+A
	c.handle([]byte{0x15}) // Ctrl+U clears all
	if draft, _, _ := c.take(); draft != "" {
		t.Fatalf("Ctrl+U left %q", draft)
	}

	c.handle([]byte("texto completo"))
	c.handle([]byte("\x1b[D\x1b[D")) // before the last two runes
	c.handle([]byte{0x0b})           // Ctrl+K kills to end
	if draft, _, _ := c.take(); draft != "texto comple" {
		t.Fatalf("Ctrl+K left %q", draft)
	}
}

// The caret is painted where the cursor is, between characters.
func TestCaptureCaretIsRenderedInPlace(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.handle([]byte("ac"))
	c.handle([]byte("\x1b[D"))
	raw.Reset()
	c.refresh()
	if got := stripTestANSI(raw.String()); !strings.Contains(got, "a c") {
		t.Fatalf("caret not between a and c: %q", got)
	}
}

// A cursor-up rewrite of transcript rows must not land inside the footer: the
// footer is hidden first and repainted after, so the box keeps covering the
// queued prompts instead of being shifted over them.
func TestFooterHiddenDuringCursorUpEdit(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("uno\r"))
	c.setPhase(phaseThinking, "")
	c.refresh()
	before := raw.String()
	if !strings.Contains(before, "[1] uno") || !strings.Contains(before, "╭") {
		t.Fatalf("footer with queue not painted: %q", before)
	}
	rowsBefore := c.visibleRows
	if rowsBefore == 0 {
		t.Fatal("footer must be visible")
	}

	// Simulate an assistant-header erase above the footer.
	c.withFooterHidden(func() {
		fmt.Fprint(&raw, "\x1b[1A\x1b[J")
	})
	if c.visibleRows == 0 {
		t.Fatal("footer must be repainted after the edit")
	}
	after := raw.String()
	lastBox := after[strings.LastIndex(after, "queued 1"):]
	if !strings.Contains(lastBox, "[1] uno") || !strings.Contains(lastBox, "╭") {
		t.Fatalf("queue must survive the edit intact: %q", after)
	}
}

// While suspended, streamed writes must not repaint the footer mid-edit.
func TestFooterSuspendedDuringEdit(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.mu.Lock()
	c.suspended = true
	c.mu.Unlock()
	raw.Reset()
	if _, err := c.write(&raw, []byte("line\n")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw.String(), "╭") {
		t.Fatalf("no repaint while suspended: %q", raw.String())
	}
	c.mu.Lock()
	c.suspended = false
	c.mu.Unlock()
}

// refresh must repaint the same footer a fresh paint would: queued prompts above
// the box. Painting only the box hid the queue on every refresh (each thinking
// chunk) and shortened the row count, so the next clear orphaned the queue rows
// and the box ended up covering them.
func TestRefreshKeepsQueuedPrompts(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("primero\r"))
	c.handle([]byte("segundo\r"))
	raw.Reset()
	c.refresh()

	out := raw.String()
	for _, want := range []string{"queued 2", "[1] primero", "[2] segundo", "╭", "╰"} {
		if !strings.Contains(stripTestANSI(out), want) {
			t.Fatalf("refresh lost the queue, got: %q", out)
		}
	}
	// Rows: 1 header + 2 items + 3 box rows. A short count orphans rows.
	if c.visibleRows != 6 {
		t.Fatalf("visibleRows=%d, want 6", c.visibleRows)
	}
	if got := strings.Count(stripTestANSI(out), "\n"); got != 5 {
		t.Fatalf("footer newlines=%d, want 5", got)
	}
}

// The spinner frame lives in the box title while the footer is on screen: the
// block keeps its height, so the box does not jump a line when the spinner
// starts or stops.
func TestCaptureAnimationKeepsFooterHeight(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.handle([]byte("uno\r"))
	c.setPhase(phaseWaiting, "")
	c.refresh()

	rows := c.visibleRows
	if rows == 0 {
		t.Fatal("footer must be visible")
	}

	c.animate("⠋")
	if c.visibleRows != rows {
		t.Fatalf("animating changed footer height: %d -> %d", rows, c.visibleRows)
	}
	if got := stripTestANSI(raw.String()); !strings.Contains(got, "⠋ waiting") {
		t.Fatalf("frame not rendered in the title: %q", got)
	}

	c.clearAnimation()
	if c.visibleRows != rows {
		t.Fatalf("clearing the animation changed footer height: %d -> %d", rows, c.visibleRows)
	}
	if got := stripTestANSI(raw.String()[strings.LastIndex(raw.String(), "\r"):]); strings.Contains(got, "⠋") {
		t.Fatalf("frame still painted after clear: %q", got)
	}
}

// A queued prompt running in the background is a new turn, but the draft the
// user is typing survives it: the insertion point must survive too, not jump to
// the start and force arrowing back to the end.
func TestCaptureKeepsCursorAcrossTurns(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.handle([]byte("hola mundo"))
	c.handle([]byte("\x1b[D\x1b[D")) // caret before the last two runes

	// Turn boundary: the capture is disabled at the end of a run and enabled
	// again when the next queued prompt starts.
	c.setEnabled(false)
	c.setEnabled(true)

	c.handle([]byte("X"))
	draft, _, _ := c.take()
	if draft != "hola munXdo" {
		t.Fatalf("inserted at the wrong place after a turn boundary: %q", draft)
	}
}

// The queued prompt is the user's own text: it wears dark green, while the hint
// and the index keep their own colors.
func TestQueuedPromptTextIsDarkGreen(t *testing.T) {
	t.Parallel()
	if got := captureQueueTextStyle.GetForeground(); got != lipgloss.Color("28") {
		t.Fatalf("queued prompt text must be dark green, got %v", got)
	}
	if got := captureQueueHintStyle.GetForeground(); got != lipgloss.Color("242") {
		t.Fatalf("queue hint must stay dim gray, got %v", got)
	}
	if got := captureQueueIndexStyle.GetForeground(); got != lipgloss.Color("42") {
		t.Fatalf("queue index must stay green, got %v", got)
	}

	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.handle([]byte("texto en cola"))
	c.handle([]byte("\r"))
	if out := stripTestANSI(raw.String()); !strings.Contains(out, "[1] texto en cola") {
		t.Fatalf("queued prompt text missing: %q", out)
	}
}

// Ctrl+V during a run attaches a clipboard image to the prompt being typed. The
// marker never enters the draft (a path in the box would wrap and break the
// footer), and Enter carries it into the queued prompt.
func TestCaptureCtrlVAttachesAnImageToTheQueuedPrompt(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	calls := 0
	c.setAttacher(func() (string, error) {
		calls++
		return "[image mem=img1]", nil
	})

	c.handle([]byte("mira esto"))
	c.handle([]byte{0x16})
	c.handle([]byte("\r"))

	_, _, queue := c.take()
	if calls != 1 {
		t.Fatalf("attacher called %d times, want 1", calls)
	}
	if len(queue) != 1 {
		t.Fatalf("queue = %#v, want one prompt", queue)
	}
	if queue[0].Text != "mira esto\n\n[image mem=img1]" {
		t.Fatalf("queued text = %q, want the prompt plus the marker", queue[0].Text)
	}
}

// An image with no text is still a prompt: Enter must queue it instead of doing
// nothing.
func TestCaptureCtrlVWithoutTextQueuesTheImage(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.setAttacher(func() (string, error) { return "[image mem=img2]", nil })

	c.handle([]byte{0x16})
	c.handle([]byte("\r"))

	_, _, queue := c.take()
	if len(queue) != 1 || queue[0].Text != "[image mem=img2]" {
		t.Fatalf("queue = %#v, want the image marker alone", queue)
	}
}

// The badge tells the user an image rides with the prompt, and the footer row
// count includes it so the box is erased exactly.
func TestCaptureAttachmentBadgeCountsItsRow(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.setAttacher(func() (string, error) { return "[image mem=img3]", nil })

	c.handle([]byte{0x16})

	footer, rows := c.footerLocked()
	if !strings.Contains(footer, "1 image attached") {
		t.Fatalf("footer = %q, want the attachment badge", footer)
	}
	if want := strings.Count(footer, "\n") + 1; rows != want {
		t.Fatalf("rows = %d, want %d (one per painted line)", rows, want)
	}
}

// A failed read (no image in the clipboard) must leave the prompt untouched.
func TestCaptureAttachIgnoresAnEmptyClipboard(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.setAttacher(func() (string, error) { return "", nil })

	c.handle([]byte{0x16})
	c.handle([]byte("\r"))

	_, _, queue := c.take()
	if len(queue) != 0 {
		t.Fatalf("queue = %#v, want nothing queued", queue)
	}
}

// An unfinished draft hands its attachments to the composer instead of losing
// them with the run.
func TestCaptureTakeDraftCarriesAttachments(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.setAttacher(func() (string, error) { return "[image mem=img4]", nil })

	c.handle([]byte("sin enviar"))
	c.handle([]byte{0x16})

	draft, images := c.takeDraft()
	if draft != "sin enviar" {
		t.Fatalf("draft = %q", draft)
	}
	if len(images) != 1 || images[0] != "[image mem=img4]" {
		t.Fatalf("images = %#v, want the attachment", images)
	}
}

// A terminal that pastes with Ctrl+V sends an empty bracketed paste for an
// image clipboard; the live prompt box must treat it as the same gesture.
func TestCaptureEmptyBracketedPasteAttachesAnImage(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.setAttacher(func() (string, error) { return "[image mem=img5]", nil })

	c.handle([]byte("\x1b[200~\x1b[201~"))
	c.handle([]byte("\r"))

	_, _, queue := c.take()
	if len(queue) != 1 || queue[0].Text != "[image mem=img5]" {
		t.Fatalf("queue = %#v, want the image marker", queue)
	}
}

// A one-shot run has no composer, so the live prompt box must be denied while
// ESC cancellation keeps working (the monitor still parses the input).
func TestLiveCaptureCanBeDenied(t *testing.T) {
	t.Parallel()
	u := &PlainUI{}

	if !u.liveCaptureAllowed() {
		t.Fatal("the box must be allowed by default")
	}
	u.SetLiveCapture(false)
	if u.liveCaptureAllowed() {
		t.Fatal("SetLiveCapture(false) must deny the box")
	}
	u.SetLiveCapture(true)
	if !u.liveCaptureAllowed() {
		t.Fatal("SetLiveCapture(true) must allow the box again")
	}
	var nilUI *PlainUI
	if nilUI.liveCaptureAllowed() {
		t.Fatal("a nil UI must not report an allowed box")
	}
	nilUI.SetLiveCapture(false) // must not panic
}

// Konsole binds Ctrl+V to its own Paste and swallows the key, so the run-time
// box must offer a gesture the terminal always forwards.
func TestCaptureCtrlGAttachesAnImage(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.setAttacher(func() (string, error) { return "[image mem=img6]", nil })

	c.handle([]byte("mira"))
	c.handle([]byte{0x07})
	c.handle([]byte("\r"))

	_, _, queue := c.take()
	if len(queue) != 1 || queue[0].Text != "mira\n\n[image mem=img6]" {
		t.Fatalf("queue = %#v, want the prompt plus the marker", queue)
	}
}

// The total clock keeps adding turn spans for the same prompt and only restarts
// when the user sends a new one.
func TestCaptureTotalClockAccumulatesAcrossTurns(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.startUserPrompt()
	c.beginTurn()
	c.turnStarted = time.Now().Add(-30 * time.Second) // this turn has run 30s
	c.endTurn()
	if got := c.totalElapsed; got < 29*time.Second || got > 32*time.Second {
		t.Fatalf("totalElapsed = %v, want ~30s", got)
	}

	// A continuation opens a new turn: its own span is added, the previous one
	// stays in the total.
	c.beginTurn()
	c.turnStarted = time.Now().Add(-10 * time.Second)
	title := c.totalTitleLocked()
	if !strings.Contains(title, "40s") {
		t.Fatalf("total title = %q, want 40s", title)
	}
	c.endTurn()

	// A brand new user prompt starts over.
	c.startUserPrompt()
	if c.totalElapsed != 0 {
		t.Fatalf("totalElapsed = %v after a new prompt, want 0", c.totalElapsed)
	}
	if title := c.totalTitleLocked(); title != "" {
		t.Fatalf("total title = %q, want none before the turn starts", title)
	}
}

// The total is painted on the bottom border, so it does not cost a row.
func TestCaptureTotalClockPaintsOnTheBottomBorder(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.startUserPrompt()
	c.beginTurn()
	c.turnStarted = time.Now().Add(-90 * time.Second)

	box, _ := c.boxLocked()
	lines := strings.Split(box, "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, "total 1m30s") {
		t.Fatalf("bottom border = %q, want the total clock", last)
	}
	if !strings.HasSuffix(last, "╯") {
		t.Fatalf("bottom border does not close the box: %q", last)
	}
	if w := displayWidth(last); w != c.boxWidthLockedForTest() {
		t.Fatalf("bottom border width = %d, want the box width %d", w, c.boxWidthLockedForTest())
	}
}

// boxWidthLockedForTest mirrors the width rule in boxLocked for the assertions.
func (c *promptCapture) boxWidthLockedForTest() int {
	cols := c.colsLocked()
	boxWidth := cols - 2
	if boxWidth < 12 {
		boxWidth = cols
		if boxWidth < 6 {
			boxWidth = 6
		}
	}
	return boxWidth
}

// The edit counter dedupes by file and sums the lines of every edit, so the
// badge reads as "how many files and how many lines this ask touched".
func TestCaptureEditCounterDedupesAndSums(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.noteFileEdit("/repo/a.go", 100, 5)
	c.noteFileEdit("/repo/b.go", 21, 7)
	c.noteFileEdit("/repo/a.go", 3, 0) // second edit of the same file

	badge := c.editBadgeLocked()
	for _, want := range []string{"2 files", "+124", "-12"} {
		if !strings.Contains(badge, want) {
			t.Fatalf("badge = %q, want it to contain %q", badge, want)
		}
	}
	if strings.Contains(badge, "3 files") {
		t.Fatalf("badge counted the file twice: %q", badge)
	}
	// A single file reads as "1 file".
	c.startUserPrompt()
	c.noteFileEdit("/repo/a.go", 1, 0)
	if badge := c.editBadgeLocked(); !strings.Contains(badge, "1 file") || strings.Contains(badge, "1 files") {
		t.Fatalf("badge = %q, want singular", badge)
	}
}

// The counter lives on the bottom border next to the total clock, so the box
// stays three rows tall.
func TestCaptureEditBadgePaintsOnTheBottomBorder(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.startUserPrompt()
	c.noteFileEdit("/repo/a.go", 121, 12)
	c.beginTurn()
	c.turnStarted = time.Now().Add(-65 * time.Second)

	box, rows := c.boxLocked()
	lines := strings.Split(box, "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, "1 file") || !strings.Contains(last, "+121") || !strings.Contains(last, "-12") {
		t.Fatalf("bottom border = %q, want the edit counter", last)
	}
	if !strings.Contains(last, "total 1m05s") {
		t.Fatalf("bottom border = %q, want the total clock on the right", last)
	}
	if rows != len(lines) || !strings.HasSuffix(last, "╯") {
		t.Fatalf("bottom border did not close the box: %q", last)
	}
	for _, line := range lines {
		if got := displayWidth(line); got != c.boxWidthLockedForTest() {
			t.Fatalf("line width = %d, want %d: %q", got, c.boxWidthLockedForTest(), line)
		}
	}
}

// A new prompt clears the counter, and the summary consumes it.
func TestCaptureEditCounterResets(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)

	c.noteFileEdit("/repo/a.go", 5, 0)
	c.startUserPrompt()
	if badge := c.editBadgeLocked(); badge != "" {
		t.Fatalf("badge = %q after a new prompt, want empty", badge)
	}

	c.noteFileEdit("/repo/a.go", 5, 0)
	files, added, removed := c.takeEditStats()
	if len(files) != 1 || added != 5 || removed != 0 {
		t.Fatalf("takeEditStats = (%v, +%d, -%d)", files, added, removed)
	}
	if files, _, _ := c.takeEditStats(); len(files) != 0 {
		t.Fatalf("a second take returned %v, want the counter consumed", files)
	}
}
