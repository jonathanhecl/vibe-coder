package tui

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// toolEnvelopeRE matches <invoke...>...</invoke>, <tool_call...>...</tool_call>,
// and <TOOLNAME>...</TOOLNAME> style envelopes so they never leak into the
// visible assistant stream.
var toolEnvelopeRE = regexp.MustCompile(`(?is)<invoke\b[^>]*>.*?</invoke>|<tool_call\b[^>]*>.*?</tool_call>|<[A-Z][A-Z0-9_]*>.*?</[A-Z][A-Z0-9_]*>`)

func stripToolEnvelopes(s string) string { return toolEnvelopeRE.ReplaceAllString(s, "") }

// StreamAssistant prints assistant tokens as they arrive. It strips
// <thinking>...</thinking> blocks from the visible reply and re-routes them to a
// dimmed thinking section so they read like Cursor's reasoning panel.
// It also strips tool-call XML envelopes so the user never sees raw <invoke>
// tags even if the upstream streaming filter misses an edge case.
func (u *PlainUI) StreamAssistant(text string) {
	u.capture.setPhase(phaseWorking, "")
	u.stopSpinner()
	u.mu.Lock()
	defer u.mu.Unlock()

	u.flushPendingToolLocked()

	u.streamBuffer.WriteString(text)
	for {
		buf := u.streamBuffer.String()
		visible, thinking, leftover, hasMore := splitThinking(buf)
		visible = stripToolEnvelopes(visible)

		if visible != "" {
			if !u.streamingAssistant {
				if u.style.Enabled() {
					icon := u.style.BrightGreen(iconAssistant)
					label := u.style.BoldGreen("assistant")
					if u.planMode {
						icon = u.style.Yellow(iconAssistant)
						label = u.style.BoldYellow("assistant")
					}
					fmt.Fprintf(u.out, "%s %s > ",
						icon,
						label,
					)
				}
				u.streamingAssistant = true
				u.assistantReplyStart = time.Now()
				u.assistantHadVisible = false
				u.assistantLines = 0
				u.ensureMarkdownLocked()
			}
			u.ensureMarkdownLocked()
			u.markdown.Write(u.out, visible)
			u.assistantHadVisible = true
			u.assistantLines += strings.Count(visible, "\n")
		}
		if thinking != "" {
			u.writeThinkingChunkLocked(thinking)
		}
		if !hasMore {
			u.streamBuffer.Reset()
			u.streamBuffer.WriteString(leftover)
			return
		}
		u.streamBuffer.Reset()
		u.streamBuffer.WriteString(leftover)
	}
}

// EndAssistant marks the end of an assistant turn: drains the markdown
// buffer (Flush already ends the last line with a newline). We intentionally
// do not emit an extra blank line here — that used to double up with Flush
// and left an empty row before the next line (e.g. a tool call).
func (u *PlainUI) EndAssistant(usage TurnUsage) {
	u.stopSpinner()
	u.mu.Lock()
	defer u.mu.Unlock()

	if rest := u.streamBuffer.String(); rest != "" {
		rest = stripToolEnvelopes(rest)
		if rest != "" {
			u.ensureMarkdownLocked()
			u.markdown.Write(u.out, rest)
			u.assistantHadVisible = true
			u.assistantLines += strings.Count(rest, "\n")
		}
		u.streamBuffer.Reset()
	}
	if u.markdown != nil {
		u.markdown.Flush(u.out)
		u.markdown.Reset()
	}
	u.closeThinkingLocked(true)
	start := u.turnStart
	if start.IsZero() {
		start = u.assistantReplyStart
	}
	if u.streamingAssistant && u.assistantHadVisible && !start.IsZero() {
		elapsed := formatElapsed(time.Since(start))
		speed := formatTokensPerSecond(usage)
		if u.style.Enabled() {
			footer := u.style.Dim("responded in " + elapsed)
			if speed != "" {
				footer += " " + u.style.Cyan("· "+speed)
			}
			fmt.Fprintf(u.out, "%s %s\n",
				u.style.Dim(iconRule),
				footer,
			)
		} else {
			footer := "responded in " + elapsed
			if speed != "" {
				footer += " · " + speed
			}
			fmt.Fprintf(u.out, "%s\n", footer)
		}
		u.assistantLines++
	}
	// If the turn produced no visible prose (only a tool call), erase the
	// assistant label line so the user sees the tool card directly.
	if u.streamingAssistant && !u.assistantHadVisible {
		u.capture.withFooterHidden(func() {
			fmt.Fprint(u.out, "\r\x1b[2K")
		})
	}
	// assistantLines belongs to the reply that printed it. A reply with no
	// visible prose must not inherit the previous reply's count, or a later
	// CollapseAssistantOutput moves the cursor up over that earlier answer.
	if !u.assistantHadVisible {
		u.assistantLines = 0
	}
	u.assistantReplyStart = time.Time{}
	u.assistantHadVisible = false
	if u.streamingAssistant {
		u.streamingAssistant = false
	}
}

// formatTokensPerSecond renders the model's generation speed as "42.5 tok/s".
// It returns "" when the provider reported no completion tokens or no eval
// duration, so the caller omits the segment instead of printing a number with
// a different meaning: OpenAI-compatible endpoints report token counts without
// timings, and wall-clock speed would fold in prompt evaluation and tool time.
func formatTokensPerSecond(usage TurnUsage) string {
	if usage.CompletionTokens <= 0 || usage.EvalDuration <= 0 {
		return ""
	}
	return fmt.Sprintf("%.1f tok/s", float64(usage.CompletionTokens)/usage.EvalDuration.Seconds())
}

// CollapseAssistantOutput erases the assistant turn from the terminal so the
// user sees only the tool card, matching Cursor's behaviour when a model
// replies with a tool call and no substantive prose.
func (u *PlainUI) CollapseAssistantOutput() {
	u.stopSpinner()
	u.mu.Lock()
	defer u.mu.Unlock()

	if !u.style.Enabled() {
		return
	}

	if u.assistantLines > 0 {
		// Move cursor up N lines and clear to the end of the screen.
		rows := u.assistantLines
		u.capture.withFooterHidden(func() {
			fmt.Fprintf(u.out, "\x1b[%dA\x1b[J", rows)
		})
	} else if u.streamingAssistant {
		// Clear current line if we streamed on a single line
		fmt.Fprint(u.out, "\r\x1b[2K")
	}

	u.assistantLines = 0
	u.streamingAssistant = false
}

// StreamThinking renders native Ollama "thinking" tokens as a dim, indented
// panel under the assistant bubble, similar to Cursor's reasoning panel.
// Each chunk is emitted live so the user can see the model reasoning in
// real time, then EndThinking closes the panel before the final answer.
func (u *PlainUI) StreamThinking(text string) {
	if text == "" {
		return
	}
	u.capture.setPhase(phaseThinking, "")
	if u.cfg != nil && u.cfg.OllamaHideThink {
		return
	}
	u.stopSpinner()
	u.mu.Lock()
	defer u.mu.Unlock()

	u.flushPendingToolLocked()
	u.endAssistantLineLocked()
	u.streamThinkingChunkLocked(text)
}

// EndThinking closes the dim thinking panel if one is open, printing a
// "thought for Xs" footer so the user can see how long the model spent
// reasoning before producing the visible answer.
func (u *PlainUI) EndThinking() {
	if u.cfg != nil && u.cfg.OllamaHideThink {
		return
	}
	u.stopSpinner()
	u.mu.Lock()
	defer u.mu.Unlock()
	u.closeThinkingLocked(true)
}

// splitThinking pulls one <thinking>...</thinking> (or <thinking>...) segment from
// the buffer if present. It returns the text outside the tag (visible), the
// inner thinking text, the unconsumed leftover, and whether it consumed a
// full tag (so the caller can keep splitting).
func splitThinking(buf string) (visible, thinking, leftover string, hasMore bool) {
	openIdx, openTag := findOpenThink(buf)
	if openIdx < 0 {
		if cut := safeFlushPoint(buf); cut > 0 {
			return buf[:cut], "", buf[cut:], false
		}
		return "", "", buf, false
	}
	visible = buf[:openIdx]
	rest := buf[openIdx+len(openTag):]

	closeTag := strings.Replace(openTag, "<", "</", 1)
	endIdx := strings.Index(rest, closeTag)
	if endIdx < 0 {
		return visible, rest, "", false
	}
	thinking = rest[:endIdx]
	leftover = rest[endIdx+len(closeTag):]
	hasMore = true
	return
}

// findOpenThink finds the first opening think-style tag.
func findOpenThink(buf string) (int, string) {
	candidates := []string{"<think>", "<thinking>"}
	bestIdx := -1
	bestTag := ""
	for _, tag := range candidates {
		if i := strings.Index(buf, tag); i >= 0 && (bestIdx < 0 || i < bestIdx) {
			bestIdx = i
			bestTag = tag
		}
	}
	return bestIdx, bestTag
}

// safeFlushPoint returns the largest index up to which buf is safe to print
// without losing the start of an in-progress tag like "<thi".
func safeFlushPoint(buf string) int {
	if len(buf) == 0 {
		return 0
	}
	if i := strings.LastIndexByte(buf, '<'); i >= 0 {
		tail := buf[i:]
		if len(tail) <= len("<thinking>") {
			for _, tag := range []string{"<think>", "<thinking>"} {
				if strings.HasPrefix(tag, tail) {
					return i
				}
			}
		}
	}
	return len(buf)
}
