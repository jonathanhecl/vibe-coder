package tui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/vision"
	"golang.org/x/term"
)

// UI is the shared contract between main/agent and concrete terminal
// renderers (plain and the hybrid TUI).
type UI interface {
	StartESCMonitor(interrupt func()) error
	StopESCMonitor()
	StartTurn()
	SetPlanMode(enabled bool)
	StreamAssistant(text string)
	EndAssistant(usage TurnUsage)
	StreamThinking(text string)
	EndThinking()
	StartWaiting(label string)
	StopWaiting()
	ShowToolCall(name string, params map[string]any)
	ShowToolResult(name, output string, isError bool, toolParams map[string]any)
	ShowTodos(items []TodoItem)
	AskPermission(tool string, params map[string]any) Decision
	GetInput(prompt string) (string, error)
	Stop()
	CollapseAssistantOutput()
}

var (
	// The concrete plain renderer implements every optional surface it declares,
	// so a signature drift breaks the build instead of the feature.
	_ ImageAttacher = (*PlainUI)(nil)
	_ TurnClock     = (*PlainUI)(nil)
	_ LiveCapture   = (*PlainUI)(nil)
	_ EditTracker   = (*PlainUI)(nil)
	_ EditSummary   = (*PlainUI)(nil)
	_ SwarmReporter = (*PlainUI)(nil)
)

// SwarmWorkerView is the compact, overview-only state of one swarm worker.
type SwarmWorkerView struct {
	ID       string
	Role     string
	ModelTag string
	Title    string
	State    string // queued | running | done | failed | cancelled
	Activity string
	Elapsed  time.Duration
	Isolated bool
}

// SwarmSnapshot carries the summarized swarm state rendered in the TUI card.
type SwarmSnapshot struct {
	Goal        string
	Profile     string
	PlanNote    string
	Phase       int
	TotalPhases int
	Active      bool
	Done        int
	Total       int
	Failed      int
	Elapsed     time.Duration
	Workers     []SwarmWorkerView
}

// SwarmReporter is implemented by UIs that display compact swarm overview cards.
type SwarmReporter interface {
	ShowSwarm(snap SwarmSnapshot)
}

// ImageAttacher is implemented by a UI that can attach a clipboard image to the
// prompt being typed (Ctrl+G). The runtime wires the clipboard through it; a UI
// that does not implement it simply has no gesture.
type ImageAttacher interface {
	SetImageAttacher(attach func() (string, error))
}

// TurnClock is implemented by a UI that paints how long the current ask has
// been running. StartUserPrompt restarts the clock because the user sent a new
// prompt; EndTurn closes the span of the turn that just finished. Continuations
// and auto-continue turns call neither, so the total keeps accumulating.
type TurnClock interface {
	StartUserPrompt()
	EndTurn()
}

// LiveCapture is implemented by a UI whose run-time prompt box can be turned
// off for a run that will never reach the composer (a one-shot -p).
type LiveCapture interface {
	SetLiveCapture(on bool)
}

// EditTracker is implemented by a UI that counts the files and lines the agent
// changed during the current ask, for the live counter on the prompt box and the
// summary printed when the turn ends. Paths are absolute.
type EditTracker interface {
	NoteFileEdit(path string, added, removed int)
}

// EditSummary is implemented by a UI that prints the edited-files summary when
// a turn ends, consuming the counter.
type EditSummary interface {
	ShowEditSummary()
}

// ContinuationEchoer is implemented by a UI that paints the bare-Enter resume
// inside the user card instead of a loose line below it. Callers fall back to a
// plain colored line when the active UI does not implement it.
type ContinuationEchoer interface {
	EchoContinuation(text string)
}

// TurnUsage carries the provider-reported generation metrics for the assistant
// turn that just ended. EvalDuration is the model's own generation time, which
// Ollama reports in nanoseconds on the final stream chunk. A zero EvalDuration
// means the provider reported token counts without timings, so the footer omits
// the speed segment instead of printing a misleading number.
type TurnUsage struct {
	CompletionTokens int
	EvalDuration     time.Duration
}

// PlainUI renders an interactive session in a way inspired by Cursor's chat:
// streamed assistant text, a single-line tool "card" that gets rewritten in
// place when the result arrives, and dim "thinking" sections.
//
// PlainUI uses raw mode only while reading interactive input so bracketed paste
// can be rendered as a compact block instead of being echoed in full. The
// reader restores the terminal immediately after Enter, paste completion, or
// Ctrl+C (which clears the current line without exiting); the rest of the UI
// continues to use buffered stdin reads.
type PlainUI struct {
	in  *os.File
	out io.Writer

	reader *bufio.Reader
	style  Style
	// outIsTTY is resolved once at construction: the card decorations that
	// assume a real terminal (spinner, output tails) stay off when stdout is a
	// pipe or a file, which keeps -p and redirected runs parseable.
	outIsTTY            bool
	planMode            bool
	bracketedPaste      bool
	restoreTerminalMode func()
	cfg                 *config.Config
	history             *inputHistory

	mu       sync.Mutex
	stopCh   chan struct{}
	stopOnce sync.Once

	pendingTool   string
	pendingHeader string
	pendingActive bool
	// pendingStart is when the tool card opened, so the final line can report
	// how long the command itself ran. The card opens after the permission
	// prompt, so the user's own thinking time is not counted.
	pendingStart time.Time
	// pendingRows is how many terminal rows the animated line occupied the last
	// time it was painted. A long command wraps, and clearing it with a
	// single-row escape left the wrapped tail on screen.
	pendingRows int

	streamingAssistant     bool
	thinkingActive         bool
	thinkingPendingNewline bool
	thinkingStart          time.Time
	assistantReplyStart    time.Time
	turnStart              time.Time
	assistantHadVisible    bool
	assistantLines         int
	streamBuffer           strings.Builder
	markdown               *MarkdownRenderer

	// spinner state. spinnerMu guards spinner only (a small lock that does
	// NOT cover stdout writes); the running goroutine takes mu to paint
	// frames, so callers must never hold mu when manipulating spinner.
	spinnerMu sync.Mutex
	spinner   *spinner

	// ESC monitor: watches for double-ESC during agent execution to cancel
	// the in-flight operation. escMu coordinates stdin reads between the ESC
	// monitor goroutine and readSingleChar (used by AskPermission).
	escMu      sync.Mutex
	escCancel  func()
	escStop    chan struct{}
	escDone    chan struct{}
	escRestore func()

	// capture collects what the user types while a turn runs. It is installed
	// only by the hybrid TUI (enablePromptCapture), which is the mode with a
	// composer to hand the draft and the queue to.
	capture promptCapture

	// attachImage reads an image from the clipboard and returns the transcript
	// marker for it. Nil when the runtime has no clipboard attachment wired
	// (tests, one-shot runs). The terminal never carries image bytes on paste,
	// so Ctrl+G (and Ctrl+V where the terminal forwards it) reaches this
	// callback instead.
	attachImage func() (string, error)

	// captureDenied hides the run-time prompt box for runs with no composer to
	// receive the queue (a one-shot -p). Zero value means allowed.
	captureDenied bool

	// rawRestore tracks interactive raw mode during input reading so Stop()
	// can restore the terminal cleanly on signal termination.
	rawMu      sync.Mutex
	rawRestore func()
}

type Decision int

const (
	DecisionDenyOnce Decision = iota
	DecisionAllowOnce
	DecisionAllowSession
	DecisionAllowPersistent
	DecisionDenySession
	DecisionDenyPersistent
	DecisionYesMode
	DecisionCancel
	// DecisionTimeout is reported when the permission prompt expired before the
	// user answered. It is a denial, not a cancellation: the action does not run
	// and the agent keeps working on the rest of the task.
	DecisionTimeout
)

// Backward-compatible aliases for older call sites and tests.
const (
	DecisionDeny     = DecisionDenyOnce
	DecisionAllowAll = DecisionAllowPersistent
	DecisionDenyAll  = DecisionDenyPersistent
)

const (
	iconUser      = "👤"
	iconAssistant = "🤖"
	iconRunning   = "🔄"
	iconTool      = "🔨"
	iconShell     = "🛡️"
	iconDone      = "✅"
	iconErr       = "❌"
	iconThink     = "☁️"
	iconRule      = "🕑"
	iconBar       = "💭"
)

// NewPlain constructs a PlainUI bound to standard streams. Colors are emitted
// only when stdout is a TTY and NO_COLOR is unset.
func NewPlain(cfg ...*config.Config) *PlainUI {
	var c *config.Config
	if len(cfg) > 0 {
		c = cfg[0]
	}
	st := NewStyle(os.Stdout)
	u := &PlainUI{
		in:        os.Stdin,
		out:       os.Stdout,
		reader:    bufio.NewReader(os.Stdin),
		style:     st,
		outIsTTY:  term.IsTerminal(int(os.Stdout.Fd())),
		stopCh:    make(chan struct{}),
		markdown:  NewMarkdownRenderer(st),
		cfg:       c,
		turnStart: time.Now(),
	}
	if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
		if restore, ok := configureTerminalForBracketedPaste(os.Stdin, os.Stdout); ok {
			u.bracketedPaste = true
			u.restoreTerminalMode = restore
		}
	}
	if c != nil {
		u.history = loadHistory(c.HistoryFile)
	}
	return u
}

// enablePromptCapture installs the live writer and lets the run capture
// keystrokes. Only the hybrid TUI calls it: the plain mode has no
// composer to review a queue in, and wrapping its writer would change how it
// prints the status line.
func (u *PlainUI) enablePromptCapture() {
	// Both ends must be a terminal: the live footer paints escape sequences
	// around the draft, and writing those into a pipe or a redirected file
	// would corrupt the output of a one-shot run.
	if u == nil || u.in == nil || !term.IsTerminal(int(u.in.Fd())) || !u.outIsTTY {
		return
	}
	if u.capture.available() {
		return
	}
	u.capture.setRaw(u.out, u.style)
	u.out = &liveWriter{ui: u, w: u.out}
}

// rawWriter is the terminal behind the live writer. Width and height probes need
// the real file, not the wrapper.
func (u *PlainUI) rawWriter() io.Writer {
	if u.capture.available() {
		u.capture.mu.Lock()
		raw := u.capture.raw
		u.capture.mu.Unlock()
		if raw != nil {
			return raw
		}
	}
	return u.out
}

// takeRunDraft hands the composer the unfinished draft and its attachments, and
// leaves queued prompts where the run loop can dequeue them.
func (u *PlainUI) takeRunDraft() (string, []string) { return u.capture.takeDraft() }

// SetLiveCapture turns the run-time prompt box on or off. A one-shot -p run has
// no composer to hand the queue to, so the runtime turns it off there. ESC
// cancellation keeps working: the monitor still parses the input, it just does
// not paint.
func (u *PlainUI) SetLiveCapture(on bool) {
	if u == nil {
		return
	}
	u.mu.Lock()
	u.captureDenied = !on
	u.mu.Unlock()
	if !on {
		u.capture.setEnabled(false)
	}
}

// liveCaptureAllowed reports whether the run-time prompt box may paint.
func (u *PlainUI) liveCaptureAllowed() bool {
	if u == nil {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return !u.captureDenied
}

// NoteFileEdit records one file's added and removed lines for the live counter
// and the end-of-turn summary.
func (u *PlainUI) NoteFileEdit(path string, added, removed int) {
	u.capture.noteFileEdit(path, added, removed)
}

// ShowEditSummary prints what the turn changed: one line per file with that
// file's own added and removed lines, under a header with the totals. Nothing is
// printed when no file changed.
func (u *PlainUI) ShowEditSummary() {
	files, added, removed := u.capture.takeEditStats()
	if len(files) == 0 {
		return
	}
	st := u.style
	label := fmt.Sprintf("%d file", len(files))
	if len(files) != 1 {
		label = fmt.Sprintf("%d files", len(files))
	}
	header := "✎ " + st.Dim(label+" edited") + " · " +
		st.Green(fmt.Sprintf("+%d", added)) + " " + st.Red(fmt.Sprintf("-%d", removed))

	var width int
	u.mu.Lock()
	defer u.mu.Unlock()
	u.flushPendingToolLocked()
	u.endAssistantLineLocked()
	width = terminalColumns(u.out)
	if width > 2 {
		header = truncateANSIWidth(header, width-2)
	}
	fmt.Fprintln(u.out, header)
	for _, line := range editSummaryLines(st, u.cfgCwd(), files, width) {
		fmt.Fprintln(u.out, line)
	}
}

// editSummaryMaxFiles bounds the per-file list: a summary is a reading aid, not
// a second transcript.
const editSummaryMaxFiles = 12

// editSummaryLines renders "path (+x -y)" for each edited file, in the order
// the files were first touched.
func editSummaryLines(st Style, cwd string, files []editFileStat, width int) []string {
	shown := files
	extra := 0
	if len(shown) > editSummaryMaxFiles {
		shown = shown[:editSummaryMaxFiles]
		extra = len(files) - editSummaryMaxFiles
	}
	lines := make([]string, 0, len(shown)+1)
	for _, file := range shown {
		name := editDisplayPath(cwd, file.Path)
		suffix := " " + editCountsRendered(st, file.Added, file.Removed)
		// Keep the counts visible: a long path shrinks before the numbers do.
		if width > 2 {
			if room := width - 2 - displayWidth(suffix); room > 0 && displayWidth(name) > room {
				name = truncateANSIWidth(name, room)
			}
		}
		lines = append(lines, "  "+st.Dim(name)+suffix)
	}
	if extra > 0 {
		lines = append(lines, "  "+st.Dim(fmt.Sprintf("+%d more", extra)))
	}
	return lines
}

// editCountsRendered formats "(+added -removed)" with a color per side. Both
// sides always print, so the shape is the same for a new file (+40 -0) as for
// a rewrite (+12 -3).
func editCountsRendered(st Style, added, removed int) string {
	return "(" + st.Green(fmt.Sprintf("+%d", added)) + " " + st.Red(fmt.Sprintf("-%d", removed)) + ")"
}

// editDisplayPath shows a file relative to the workspace when it lives inside it.
func editDisplayPath(cwd, path string) string {
	if cwd == "" {
		return path
	}
	if rel, err := filepath.Rel(cwd, path); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

// cfgCwd is the workspace the counter renders paths against.
func (u *PlainUI) cfgCwd() string {
	if u == nil || u.cfg == nil {
		return ""
	}
	return u.cfg.Cwd
}

// SetImageAttacher wires the Ctrl+V clipboard image gesture. attach returns the
// transcript marker for the image it stored, or an error explaining why the
// clipboard had none.
func (u *PlainUI) SetImageAttacher(attach func() (string, error)) {
	u.mu.Lock()
	u.attachImage = attach
	u.mu.Unlock()
	u.capture.setAttacher(attach)
}

// imageAttacher returns the wired callback, if any.
func (u *PlainUI) imageAttacher() func() (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.attachImage
}

// DequeuePrompt pops the next queued prompt. The hybrid composer calls it before
// opening so a prompt typed during the last turn runs without another Enter.
func (u *PlainUI) DequeuePrompt() (string, bool) { return u.capture.dequeue() }

// PromptQueue returns a copy of the prompts still queued.
func (u *PlainUI) PromptQueue() []QueuedPrompt { return u.capture.snapshotQueue() }

// CancelQueuedPrompt removes the n-th queued prompt (1-based) and returns its
// text, so /cancel N can drop it by number.
func (u *PlainUI) CancelQueuedPrompt(n int) (string, bool) { return u.capture.cancelQueued(n) }

// CancelAllQueuedPrompts drops every queued prompt: /cancel all.
func (u *PlainUI) CancelAllQueuedPrompts() int { return u.capture.cancelAllQueued() }

// TopQueuedPrompt brings the n-th queued prompt to the top of the list: /top N.
func (u *PlainUI) TopQueuedPrompt(n int) bool { return u.capture.moveQueuedToFront(n) }

// MarkQueuedPromptPriority flags the n-th queued prompt to run at the next safe
// point in the current turn: /push N. The prompt stays in the queue.
func (u *PlainUI) MarkQueuedPromptPriority(n int) (string, bool) { return u.capture.markPriority(n) }

// TakePriorityQueuedPrompt pops the oldest pushed prompt. The agent calls it at
// the top of a loop iteration, after a tool call finishes.
func (u *PlainUI) TakePriorityQueuedPrompt() (string, bool) { return u.capture.takePriority() }

// TakeQueuedCommand pops the next slash command typed while the turn was
// running. The agent loop executes it at the next safe point instead of sending
// it to the model.
func (u *PlainUI) TakeQueuedCommand() (string, bool) { return u.capture.takeCommand() }

// QueuedCommands reports how many slash commands wait for the next safe point.
func (u *PlainUI) QueuedCommands() int { return len(u.capture.snapshotCommands()) }

// RunWithFooterHidden runs fn with the live footer erased and paints it back
// afterwards, so a mid-turn command writes cleanly above the input box.
func (u *PlainUI) RunWithFooterHidden(fn func()) { u.capture.withFooterHidden(fn) }

// EchoInjectedPrompt paints a pushed prompt in the transcript at the point the
// agent accepts it, so it reads as a user message even though it was typed
// while the turn was running.
func (u *PlainUI) EchoInjectedPrompt(text string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.flushPendingToolLocked()
	u.endAssistantLineLocked()
	u.capture.withFooterHidden(func() {
		fmt.Fprintf(u.out, "%s %s\n", u.renderPromptString("> "), formatScrollbackEcho(vision.Humanize(text)))
	})
}

// QueuedPrompts reports how many prompts wait for the next turn.
func (u *PlainUI) QueuedPrompts() int { return u.capture.pendingQueue() }

// HoldQueuedPrompts makes the next prompt review the queue instead of running
// it automatically. A cancelled turn uses it so Ctrl+C is not overridden.
func (u *PlainUI) HoldQueuedPrompts() { u.capture.holdNext() }

// TakeQueuedPromptsHold consumes the one-shot hold.
func (u *PlainUI) TakeQueuedPromptsHold() bool { return u.capture.takeHold() }

// setPromptQueue keeps the prompts the composer did not send.
func (u *PlainUI) setPromptQueue(queue []QueuedPrompt) {
	u.capture.setQueue(queue)
}

// SeedHistory preloads input-history entries (for example the user prompts of
// a resumed isolated session) into memory without touching the history file.
// It is not part of the UI interface: callers reach it through a type
// assertion so alternate UIs and test fakes stay untouched.
func (u *PlainUI) SeedHistory(entries []string) {
	if u == nil {
		return
	}
	u.history.seed(entries)
}

// StartTurn marks the beginning of a user-initiated turn so the "responded in"
// footer measures that turn instead of the whole session. The runtime calls it
// once per turn, before the agent starts working.
func (u *PlainUI) StartTurn() {
	u.capture.setPhase(phaseIdle, "")
	u.capture.beginTurn()
	u.mu.Lock()
	defer u.mu.Unlock()
	u.turnStart = time.Now()
}

// StartUserPrompt restarts the total clock painted on the live prompt box: the
// user just sent a prompt. Auto-continue turns and checkpoint resumes do not
// call it, so their time adds up instead of starting over.
func (u *PlainUI) StartUserPrompt() { u.capture.startUserPrompt() }

// EndTurn closes the span of the turn that just finished, so the idle gap until
// the next turn (a checkpoint resume later, for example) is not counted in the
// total clock.
func (u *PlainUI) EndTurn() { u.capture.endTurn() }

// SetPlanMode switches UI accent colors for role labels between plan/build.
func (u *PlainUI) SetPlanMode(enabled bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.planMode = enabled
}

// StartESCMonitor and StopESCMonitor are implemented in esc_monitor.go and
// the platform-specific esc_monitor_other.go / esc_monitor_windows.go files.

// Stop performs a one-time shutdown of the UI. Idempotent so signal handlers
// can call it safely. It also halts the spinner so a forced exit doesn't
// leave a half-painted Braille frame on the user's terminal.
func (u *PlainUI) Stop() {
	u.stopSpinner()
	u.StopESCMonitor()
	u.stopOnce.Do(func() {
		// A run that ends by signal or panic must not leave the terminal without
		// its cursor.
		fmt.Fprint(u.rawWriter(), cursorShow)
		if u.bracketedPaste {
			fmt.Fprint(u.out, disableBracketedPaste)
		}
		if u.restoreTerminalMode != nil {
			u.restoreTerminalMode()
		}
		u.rawMu.Lock()
		if u.rawRestore != nil {
			u.rawRestore()
			u.rawRestore = nil
		}
		u.rawMu.Unlock()
		close(u.stopCh)
	})
}

// flushPendingToolLocked closes any tool card that was left in the
// "running…" state without a matching ShowToolResult.
func (u *PlainUI) flushPendingToolLocked() {
	if !u.pendingActive {
		return
	}
	u.clearPendingLocked()
	fmt.Fprintf(u.out, "%s %s %s\n",
		u.style.BoldYellow("•"), u.pendingHeader, u.style.Yellow("interrupted"),
	)
	u.pendingActive = false
	u.pendingTool = ""
	u.pendingHeader = ""
}

func (u *PlainUI) endAssistantLineLocked() {
	if !u.streamingAssistant {
		return
	}
	fmt.Fprintln(u.out)
	u.streamingAssistant = false
}

func (u *PlainUI) closeThinkingLocked(withElapsed bool) {
	if !u.thinkingActive {
		return
	}
	if withElapsed {
		elapsed := formatElapsed(time.Since(u.thinkingStart))
		fmt.Fprintf(u.out, "\n%s %s\n",
			u.style.Gray(iconRule),
			u.style.Gray("thought for "+elapsed),
		)
	} else {
		fmt.Fprintln(u.out)
	}
	u.thinkingActive = false
	u.thinkingPendingNewline = false
}

func (u *PlainUI) streamThinkingChunkLocked(text string) {
	if text == "" {
		return
	}
	if !u.thinkingActive {
		fmt.Fprintf(u.out, "%s ", u.style.Gray(iconBar))
		u.thinkingActive = true
		u.thinkingStart = time.Now()
		u.thinkingPendingNewline = false
	}
	if u.thinkingPendingNewline {
		fmt.Fprintf(u.out, "\n%s ", u.style.Gray(iconBar))
		u.thinkingPendingNewline = false
	}

	numTrailing := 0
	for strings.HasSuffix(text, "\n") {
		numTrailing++
		text = strings.TrimSuffix(text, "\n")
	}
	if text != "" {
		indented := strings.ReplaceAll(text, "\n", "\n"+iconBar+" ")
		fmt.Fprint(u.out, u.style.Gray(indented))
	}
	if numTrailing > 0 {
		u.thinkingPendingNewline = true
	}
}

// writeThinkingChunkLocked handles in-band <thinking>...</thinking> sections that
// some models emit inside the assistant stream (e.g. when the native Ollama
// "thinking" field is unavailable).
func (u *PlainUI) writeThinkingChunkLocked(text string) {
	if u.cfg != nil && u.cfg.OllamaHideThink {
		return
	}
	u.streamThinkingChunkLocked(text)
}

// ensureMarkdownLocked lazily wires a MarkdownRenderer to the TUI. Called
// from streaming entry points so non-NewPlain constructors (tests with
// PlainUI{...}) and zero-value safety paths still get rich output without
// each test having to know to create one.
func (u *PlainUI) ensureMarkdownLocked() {
	if u.markdown == nil {
		u.markdown = NewMarkdownRenderer(u.style)
	}
}

var _ UI = (*PlainUI)(nil)
