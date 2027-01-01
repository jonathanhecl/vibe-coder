package tui

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/vision"
	"golang.org/x/term"
)

// StatusInfo carries live session telemetry displayed in HybridUI's inline status bar.
type StatusInfo struct {
	Model         string
	ContextPct    int // < 0 means unknown/omitted
	TodosDone     int
	TodosTotal    int
	MissionActive bool
	Offline       bool
	PlanMode      bool
	SessionMode   string // "", "sandbox", "temporal", or "isolated"
}

// StatusUpdater is implemented by UIs that render a live status strip.
type StatusUpdater interface {
	SetStatusInfo(info StatusInfo)
}

// SlashCommand describes one slash command for interactive autocomplete.
type SlashCommand struct {
	Name        string
	Description string
}

// SlashCommandSetter is implemented by UIs that offer slash-command autocomplete.
type SlashCommandSetter interface {
	SetSlashCommands(cmds []SlashCommand)
}

// HybridUI renders a hybrid terminal interface: completed turns, tool cards,
// diffs, and streaming output go straight to native scrollback (preserving mouse
// copy-paste and terminal search), while interactive input, permissions, and
// multi-choice prompts run inside an inline Bubble Tea + Lipgloss widget
// without AltScreen.
type HybridUI struct {
	plain *PlainUI

	mu        sync.Mutex
	status    StatusInfo
	slashCmds []SlashCommand

	// Thinking-block streaming state (guarded by plain.mu).
	thinkActive       bool
	thinkStart        time.Time
	thinkBuf          strings.Builder
	thinkRenderedRows int
	swarmRenderedRows int
	// thinkLastPaint throttles live repaints of the panel while the run-time
	// footer is on screen: repainting on every streamed token would erase and
	// redraw the footer hundreds of times per second.
	thinkLastPaint time.Time

	// Latest completed or interrupted thinking text (guarded by h.mu).
	lastThinking string

	// Optional terminal width override for deterministic tests.
	termColsOverride int
}

// NewHybrid constructs a HybridUI bound to standard streams.
func NewHybrid(cfg ...*config.Config) *HybridUI {
	base := NewPlain(cfg...)
	base.markdown = NewRichMarkdownRenderer(base.style)
	base.enablePromptCapture()
	info := StatusInfo{ContextPct: -1}
	if len(cfg) > 0 && cfg[0] != nil {
		info.Model = compactHybridModel(cfg[0].Model)
		info.Offline = cfg[0].Offline
		switch {
		case cfg[0].VirtualSandbox:
			info.SessionMode = "sandbox"
		case cfg[0].Temporal:
			info.SessionMode = "temporal"
		case cfg[0].Isolated:
			info.SessionMode = "isolated"
		}
	}
	return &HybridUI{
		plain:  base,
		status: info,
	}
}

func compactHybridModel(name string) string {
	s := strings.TrimSpace(name)
	if idx := strings.LastIndex(s, "/"); idx >= 0 && idx+1 < len(s) {
		s = s[idx+1:]
	}
	return s
}

func (h *HybridUI) terminalCols() int {
	if h != nil && h.termColsOverride > 0 {
		return h.termColsOverride
	}
	var out io.Writer
	if h != nil && h.plain != nil {
		out = h.plain.out
	}
	if cols := terminalColumns(out); cols > 0 {
		return cols
	}
	return 80
}

func (h *HybridUI) isInteractiveTTY() bool {
	if h == nil || h.plain == nil || h.plain.in == nil || !h.plain.outIsTTY {
		return false
	}
	return term.IsTerminal(int(h.plain.in.Fd()))
}

func (h *HybridUI) StartESCMonitor(interrupt func()) error {
	return h.plain.StartESCMonitor(interrupt)
}

func (h *HybridUI) StopESCMonitor() { h.plain.StopESCMonitor() }

func (h *HybridUI) StartTurn() { h.plain.StartTurn() }

// The optional surfaces below are forwarded explicitly: HybridUI holds its
// PlainUI as a named field, so embedding does not promote these methods and a
// missing wrapper would silently disable the feature in TUI mode.
func (h *HybridUI) SetImageAttacher(attach func() (string, error)) {
	h.plain.SetImageAttacher(attach)
}

func (h *HybridUI) StartUserPrompt() { h.plain.StartUserPrompt() }

func (h *HybridUI) EndTurn() { h.plain.EndTurn() }

func (h *HybridUI) SetLiveCapture(on bool) { h.plain.SetLiveCapture(on) }

func (h *HybridUI) NoteFileEdit(path string, added, removed int) {
	h.plain.NoteFileEdit(path, added, removed)
}

func (h *HybridUI) ShowEditSummary() { h.plain.ShowEditSummary() }

func (h *HybridUI) SeedHistory(entries []string) { h.plain.SeedHistory(entries) }

func (h *HybridUI) SetPlanMode(enabled bool) {
	h.plain.SetPlanMode(enabled)
	h.mu.Lock()
	h.status.PlanMode = enabled
	h.mu.Unlock()
}

func (h *HybridUI) SetStatusInfo(info StatusInfo) {
	h.mu.Lock()
	h.status = info
	h.mu.Unlock()
}

func (h *HybridUI) SetSlashCommands(cmds []SlashCommand) {
	h.mu.Lock()
	h.slashCmds = append([]SlashCommand(nil), cmds...)
	h.mu.Unlock()
}

func (h *HybridUI) StreamAssistant(text string) { h.streamAssistant(text) }

func (h *HybridUI) EndAssistant(usage TurnUsage) { h.endAssistant(usage) }

func (h *HybridUI) StreamThinking(text string) { h.streamThinking(text) }

func (h *HybridUI) EndThinking() { h.endThinking() }

func (h *HybridUI) StartWaiting(label string) { h.plain.StartWaiting(label) }

func (h *HybridUI) StopWaiting() { h.plain.StopWaiting() }

func (h *HybridUI) ShowToolCall(name string, params map[string]any) {
	h.showToolCall(name, params)
}

func (h *HybridUI) ShowToolResult(name, output string, isError bool, toolParams map[string]any) {
	h.showToolResult(name, output, isError, toolParams)
}

var _ SwarmReporter = (*HybridUI)(nil)

func (h *HybridUI) ShowSwarm(snap SwarmSnapshot) {
	h.showSwarm(snap)
}

func (h *HybridUI) ShowTodos(items []TodoItem) {
	h.showTodos(items)
}

func (h *HybridUI) CollapseAssistantOutput() { h.plain.CollapseAssistantOutput() }

func (h *HybridUI) NotifyAssisted(notice AssistedNotice) { h.plain.NotifyAssisted(notice) }

func (h *HybridUI) Stop() { h.plain.Stop() }

// HoldQueuedPrompts makes the next prompt review the queue instead of running
// it automatically (used after a cancellation).
func (h *HybridUI) HoldQueuedPrompts() { h.plain.HoldQueuedPrompts() }

// QueuedPrompts reports how many prompts typed during the last turn wait to run.
func (h *HybridUI) QueuedPrompts() int { return h.plain.QueuedPrompts() }

// CancelQueuedPrompt removes the n-th queued prompt.
func (h *HybridUI) CancelQueuedPrompt(n int) (string, bool) { return h.plain.CancelQueuedPrompt(n) }

// CancelAllQueuedPrompts drops every queued prompt: /cancel all.
func (h *HybridUI) CancelAllQueuedPrompts() int { return h.plain.CancelAllQueuedPrompts() }

// TopQueuedPrompt brings the n-th queued prompt to the top: /top N.
func (h *HybridUI) TopQueuedPrompt(n int) bool { return h.plain.TopQueuedPrompt(n) }

// MarkQueuedPromptPriority flags the n-th queued prompt to run at the next safe
// point in the current turn: /push N.
func (h *HybridUI) MarkQueuedPromptPriority(n int) (string, bool) {
	return h.plain.MarkQueuedPromptPriority(n)
}

// TakePriorityQueuedPrompt pops the oldest pushed prompt for the agent loop.
func (h *HybridUI) TakePriorityQueuedPrompt() (string, bool) {
	return h.plain.TakePriorityQueuedPrompt()
}

// TakeQueuedCommand pops the next slash command typed while the turn was
// running.
func (h *HybridUI) TakeQueuedCommand() (string, bool) {
	return h.plain.TakeQueuedCommand()
}

// RunWithFooterHidden runs fn with the live footer erased and paints it back
// afterwards, so a mid-turn command writes cleanly above the input box.
func (h *HybridUI) RunWithFooterHidden(fn func()) { h.plain.RunWithFooterHidden(fn) }

// EchoInjectedPrompt paints a pushed prompt in the transcript at the point the
// agent accepts it, so it reads as a user message even though it was typed
// while the turn was running.
func (h *HybridUI) EchoInjectedPrompt(text string) {
	h.plain.mu.Lock()
	defer h.plain.mu.Unlock()
	h.plain.flushPendingToolLocked()
	h.plain.endAssistantLineLocked()
	h.plain.capture.withFooterHidden(func() {
		fmt.Fprintln(h.plain.out, h.renderUserEcho("> ", vision.Humanize(text)))
	})
}

func (h *HybridUI) GetInput(prompt string) (string, error) {
	if !h.isInteractiveTTY() {
		return h.plain.GetInput(prompt)
	}

	h.plain.stopSpinner()
	h.plain.mu.Lock()
	h.plain.flushPendingToolLocked()
	h.plain.endAssistantLineLocked()
	h.plain.mu.Unlock()

	h.mu.Lock()
	status := h.status
	cmds := append([]SlashCommand(nil), h.slashCmds...)
	h.mu.Unlock()

	// A prompt queued while the last turn ran is a "do this next" instruction: it
	// runs immediately instead of waiting for another Enter. A cancelled turn
	// holds the queue once, so Ctrl+C is respected and the composer lists it.
	if !h.plain.TakeQueuedPromptsHold() {
		if next, ok := h.plain.DequeuePrompt(); ok {
			if strings.TrimSpace(next) != "" {
				h.plain.history.add(next)
			}
			h.plain.mu.Lock()
			echo := h.renderUserEcho(prompt, vision.Humanize(next))
			_, _ = fmt.Fprintln(h.plain.out, echo)
			h.plain.mu.Unlock()
			return next, nil
		}
	}
	// What was typed while the last turn ran becomes the starting draft; any
	// prompt that is still queued is listed under the composer.
	runDraft, runImages := h.plain.takeRunDraft()
	queued := h.plain.PromptQueue()
	var draftBuf []rune
	draftCursor := 0
	if runDraft != "" {
		draftBuf = []rune(runDraft)
		draftCursor = len(draftBuf)
	}
	attach := h.plain.imageAttacher()
	for {
		width, height := terminalDimensions(h.plain.rawWriter())
		hasThinking := strings.TrimSpace(h.lastThinkingText()) != ""
		model := newHybridInputModel(prompt, status, h.plain.history.snapshot(), cmds, width).
			withThinkingAvailable(hasThinking).
			withDraft(draftBuf, draftCursor).
			withQueue(queued).
			withAttachments(runImages).
			withAttach(attach)
		p := tea.NewProgram(model, tea.WithInput(h.plain.in), tea.WithOutput(h.plain.out))
		finalModel, err := p.Run()
		if err != nil {
			return "", err
		}
		res, ok := finalModel.(hybridInputModel)
		if !ok {
			return "", io.EOF
		}
		// Whatever the user did not send stays queued for the next prompt instead
		// of being dropped with the program.
		queued = res.queue
		h.plain.setPromptQueue(queued)
		if res.inspectThinking {
			draftBuf = append([]rune(nil), res.buf...)
			draftCursor = res.cursor
			runImages = append([]string(nil), res.attachments...)
			if raw := h.lastThinkingText(); strings.TrimSpace(raw) != "" {
				viewer := newHybridThinkingViewerModel(raw, width, height)
				vp := tea.NewProgram(viewer, tea.WithInput(h.plain.in), tea.WithOutput(h.plain.out))
				if _, verr := vp.Run(); verr != nil {
					return "", verr
				}
			}
			continue
		}
		if res.eof {
			return "", io.EOF
		}
		val := joinImageMarkers(cleanBracketedPasteMarkers(res.value()), res.attachments)
		if strings.TrimSpace(val) == "" {
			// A bare Enter asks to continue, and the REPL paints that card
			// (EchoContinuation) once it knows a checkpoint can resume. Echoing
			// here left an empty user box above the message.
			return val, nil
		}
		h.plain.history.add(val)

		h.plain.mu.Lock()
		echo := h.renderUserEcho(prompt, vision.Humanize(val))
		_, _ = fmt.Fprintln(h.plain.out, echo)
		h.plain.mu.Unlock()
		return val, nil
	}
}

func (h *HybridUI) lastThinkingText() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastThinking
}

func terminalDimensions(w io.Writer) (int, int) {
	cols := terminalColumns(w)
	if cols <= 0 {
		cols = 80
	}
	height := 24
	if fd, ok := writerFd(w); ok {
		if _, th, err := term.GetSize(fd); err == nil && th > 0 {
			height = th
		}
	}
	return cols, height
}

func formatScrollbackEcho(val string) string {
	if val == "" {
		return ""
	}
	if !strings.Contains(val, "\n") {
		return val
	}
	return strings.ReplaceAll(val, "\n", "\n  ")
}

func (h *HybridUI) AskPermission(tool string, params map[string]any) Decision {
	if !h.isInteractiveTTY() {
		return h.plain.AskPermission(tool, params)
	}
	if interrupt, paused := h.plain.pauseESCMonitor(); paused {
		defer func() { _ = h.plain.StartESCMonitor(interrupt) }()
	}

	h.plain.stopSpinner()
	h.plain.mu.Lock()
	h.plain.flushPendingToolLocked()
	h.plain.mu.Unlock()

	timeout := h.plain.cfg.EffectivePermissionTimeout()
	payload := permissionPayloadLines(tool, params)
	width := terminalColumns(h.plain.out)
	if width <= 0 {
		width = 80
	}

	m := newHybridPermissionModel(payload, timeout, width)
	p := tea.NewProgram(m, tea.WithInput(h.plain.in), tea.WithOutput(h.plain.out))
	finalModel, err := p.Run()
	if err != nil {
		return DecisionDenyOnce
	}
	res, ok := finalModel.(hybridPermissionModel)
	if !ok {
		return DecisionDenyOnce
	}

	answer := permissionDecisionLabel(res.decision)
	if res.timedOut {
		answer = fmt.Sprintf("⏳ no answer after %s — denied", formatBadgeWait(timeout))
	}
	summaryHead := compactPermissionScrollbackSummary(tool, params)
	h.plain.mu.Lock()
	if summaryHead != "" {
		_, _ = fmt.Fprintf(h.plain.out, "  %s %s\n", h.plain.style.BoldYellow("?"), h.plain.style.Dim(summaryHead))
	}
	_, _ = fmt.Fprintf(h.plain.out, "%s%s\n", optionPromptLine(h.plain.style, "", permissionInstruction), answer)
	h.plain.mu.Unlock()
	return res.decision
}

func compactPermissionScrollbackSummary(tool string, params map[string]any) string {
	header := CompactToolHeader(tool, params)
	if header == "" {
		return strings.TrimSpace(tool)
	}
	return "PERMISSION · " + header
}

func (h *HybridUI) AskOptions(card AskCard) (string, error) {
	if !h.isInteractiveTTY() {
		return h.plain.AskOptions(card)
	}
	if interrupt, paused := h.plain.pauseESCMonitor(); paused {
		defer func() { _ = h.plain.StartESCMonitor(interrupt) }()
	}

	h.plain.stopSpinner()
	h.plain.mu.Lock()
	h.plain.flushPendingToolLocked()
	h.plain.endAssistantLineLocked()
	h.plain.mu.Unlock()

	timeout := h.plain.cfg.EffectivePermissionTimeout()
	width := terminalColumns(h.plain.out)
	if width <= 0 {
		width = 80
	}

	m := newHybridAskModel(card, timeout, width)
	p := tea.NewProgram(m, tea.WithInput(h.plain.in), tea.WithOutput(h.plain.out))
	finalModel, err := p.Run()
	if err != nil {
		return "", err
	}
	res, ok := finalModel.(hybridAskModel)
	if !ok {
		return "", nil
	}
	if res.timedOut {
		h.plain.reportAskTimeout(card)
		return "", nil
	}
	if res.escaped {
		return "", nil
	}

	h.plain.mu.Lock()
	promptTitle := strings.TrimSpace(card.Title)
	if promptTitle == "" {
		promptTitle = strings.TrimSpace(card.Prompt)
	}
	if promptTitle != "" {
		_, _ = fmt.Fprintf(h.plain.out, "  %s %s\n", h.plain.style.BoldCyan("?"), h.plain.style.BrightWhite(promptTitle))
	}
	displayAns := formatAskAnswer(res.answer, card.Options)
	_, _ = fmt.Fprintf(h.plain.out, "%s%s\n", optionPromptLine(h.plain.style, "", fmt.Sprintf("Select option (1-%d) [default: 1]", len(card.Options))), displayAns)
	h.plain.mu.Unlock()
	return res.answer, nil
}

// formatAskAnswer turns a card answer into the line shown in the transcript: an
// option number becomes "[n] label" and a custom answer loses the marker the UI
// uses to tell the tool it is free text.
func formatAskAnswer(answer string, options []AskOption) string {
	if custom, ok := strings.CutPrefix(answer, AskCustomAnswerPrefix); ok {
		return custom
	}
	if n, err := strconv.Atoi(answer); err == nil && n >= 1 && n <= len(options) {
		return fmt.Sprintf("[%d] %s", n, options[n-1].Label)
	}
	return answer
}

// EchoesAnswer reports that the hybrid ask card already printed the chosen
// answer through the live writer, so AskUserQuestion must not write it again.
func (h *HybridUI) EchoesAnswer() bool { return true }

// Verify HybridUI exposes os.Stdin/Stdout cleanly even when unused directly.
var _ = os.Stdin
var (
	_ UI            = (*HybridUI)(nil)
	_ ImageAttacher = (*HybridUI)(nil)
	_ TurnClock     = (*HybridUI)(nil)
	_ LiveCapture   = (*HybridUI)(nil)
	_ EditTracker   = (*HybridUI)(nil)
	_ EditSummary   = (*HybridUI)(nil)
)
var _ OptionAsker = (*HybridUI)(nil)
var _ StatusUpdater = (*HybridUI)(nil)
var _ SlashCommandSetter = (*HybridUI)(nil)
