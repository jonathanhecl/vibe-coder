package agent

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/logger"
	"github.com/jonathanhecl/vibe-coder/internal/prompt"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/skills"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

// wirePipeline groups send-time transcript windowing, read caching, system
// prompt caching, compaction diagnostics, and last-reply provider metadata.
type wirePipeline struct {
	mu                sync.Mutex
	state             wireState
	reads             readCache
	sysPrompt         promptCache
	compactionCount   int
	lastCompactionErr string
	compactedPending  atomic.Bool
	lastUsage         *llm.Usage
	lastStop          turnStop
}

// maxUserAnchorChars bounds the re-anchored user request a trimmed window may
// prepend, so a pasted document cannot defeat the transcript character budget.
const maxUserAnchorChars = 4000

// earlierUserAnchorPrefix frames a compaction-preserved Anchor message on the
// wire when a newer substantive user message exists later in the window.
const earlierUserAnchorPrefix = "[Earlier user request — historical context; later user instructions take precedence]\n"

// windowStats describes the transcript window a request carried so metrics
// can record what was actually sent.
type windowStats struct {
	MessagesTotal       int
	MessagesSent        int
	TranscriptTokensEst int
	ToolResultsMasked   int
	WindowStart         int
	MessagesDropped     int
	// ContentTrimmed and ImagesDropped count what fitWireBudget had to cut
	// from the outgoing request to respect the model's context window.
	ContentTrimmed int
	ImagesDropped  int
	// PromptTooLarge names a request that still cannot fit after trimming
	// (normally a system prompt plus pinned context larger than the window).
	// Callers return it before the network call instead of sending a 400.
	PromptTooLarge string
}

func (a *Agent) buildOllamaMessages(ctx context.Context, systemPrompt string) ([]llm.Message, windowStats) {
	hist := a.sess.MessagesReadOnly()
	stats := windowStats{MessagesTotal: len(hist)}
	out := []llm.Message{{Role: "system", Content: systemPrompt}}
	budget := a.computeBudget(systemPrompt)
	if len(hist) == 0 {
		if combined := a.combinedRuntimeTail(); combined != "" {
			out = append(out, llm.Message{
				Role:    "user",
				Content: session.RuntimeReminderPrefix + "\n" + combined + "\n[/runtime_reminder]",
			})
		}
		out = a.fitWireBudget(out, budget, &stats)
		stats.MessagesSent = len(out) - 1
		for _, m := range out[1:] {
			stats.TranscriptTokensEst += session.MessageTokenCost(m.Content) + session.ToolCallsCost(m.ToolCalls) + imagePayloadTokens(m.Images)
		}
		return out, stats
	}
	limit := a.transcriptFullAt(budget.Transcript)
	gen := a.sess.Generation()
	a.wire.mu.Lock()
	sameGen := a.wire.state.set && a.wire.state.gen == gen
	prevStart := a.wire.state.start
	maskBefore := a.maskBeforeLocked(hist, gen, budget.Transcript)
	masked, _ := maskToolResults(hist, maskBefore)
	start := -1
	if sameGen && prevStart >= 0 && prevStart < len(masked) &&
		a.calibratedTranscriptCost(masked[prevStart:]) <= limit {
		start = prevStart
	} else {
		start = a.windowStartForBudget(masked, limit)
	}
	a.wire.state.start = start
	a.wire.mu.Unlock()
	stats.WindowStart = start
	stats.MessagesDropped = start
	for i := start; i < len(masked); i++ {
		if masked[i].Content != hist[i].Content {
			stats.ToolResultsMasked++
		}
	}
	out = append(out, windowForWire(masked, start)...)
	a.setLastImage(out)
	out = scrubPastedImagePaths(a.resolveOutgoingImages(ctx, out))
	if combined := a.combinedRuntimeTail(); combined != "" {
		out = append(out, llm.Message{
			Role:    "user",
			Content: session.RuntimeReminderPrefix + "\n" + combined + "\n[/runtime_reminder]",
		})
	}
	out = a.fitWireBudget(out, budget, &stats)
	stats.MessagesSent = len(out) - 1
	for _, m := range out[1:] {
		stats.TranscriptTokensEst += session.MessageTokenCost(m.Content) + session.ToolCallsCost(m.ToolCalls) + imagePayloadTokens(m.Images)
	}
	if stats.ContentTrimmed > 0 || stats.ImagesDropped > 0 {
		logger.Infof("context fit: trimmed %d message(s) and dropped %d image(s) to fit the %d-token window",
			stats.ContentTrimmed, stats.ImagesDropped, a.cfg.ContextWindow)
	}
	return out, stats
}

func transcriptCost(msgs []session.Message) int {
	total := 0
	for _, m := range msgs {
		total += session.MessageCost(m)
	}
	return total
}

func (a *Agent) calibratedTranscriptCost(msgs []session.Message) int {
	return a.calibrateTokens(transcriptCost(msgs))
}

func (a *Agent) windowStartForBudget(hist []session.Message, limitTokens int) int {
	if limitTokens <= 0 {
		return 0
	}
	start := len(hist) - 1
	sum := 0
	for i := len(hist) - 1; i >= 0; i-- {
		cost := a.calibrateTokens(session.MessageCost(hist[i]))
		if i < len(hist)-1 && sum+cost > limitTokens {
			break
		}
		sum += cost
		start = i
	}
	if start < 0 {
		start = 0
	}
	return start
}

func (a *Agent) combinedRuntimeTail() string {
	ctxNote := a.runContextNote()
	stateNote := a.runtimeStateNote()
	switch {
	case ctxNote != "" && stateNote != "":
		return ctxNote + "\n\n" + stateNote
	case ctxNote != "":
		return ctxNote
	default:
		return stateNote
	}
}

func isSubstantiveUserWireText(c string) bool {
	c = strings.TrimSpace(c)
	if c == "" {
		return false
	}
	return !(strings.HasPrefix(c, "[tool_result") ||
		strings.HasPrefix(c, session.RuntimeReminderPrefix) ||
		strings.HasPrefix(c, "[Earlier conversation summary]") ||
		strings.HasPrefix(c, "[Earlier user request") ||
		strings.HasPrefix(c, "[RAG Context]") ||
		strings.HasPrefix(c, "[Session memory]") ||
		strings.HasPrefix(c, "[Paged memory recall]") ||
		strings.HasPrefix(c, "[System Note]") ||
		strings.HasPrefix(c, missionPromptPrefix) ||
		strings.HasPrefix(c, capPromptPrefix) ||
		strings.HasPrefix(c, session.ConfirmedChoicesAnchorPrefix) ||
		isContinuationMessage(c))
}

func lastSubstantiveUserIndex(hist []session.Message, start int) int {
	for i := len(hist) - 1; i >= start; i-- {
		if hist[i].Role == "user" && isSubstantiveUserWireText(hist[i].Content) {
			return i
		}
	}
	return -1
}

func windowForWire(hist []session.Message, start int) []llm.Message {
	latestSubstantive := lastSubstantiveUserIndex(hist, start)
	window := make([]llm.Message, 0, len(hist)-start)
	pendingToolResults := 0
	for i := start; i < len(hist); i++ {
		m := hist[i]
		content := m.Content
		switch m.Role {
		case "tool":
			if pendingToolResults <= 0 {
				window = append(window, llm.Message{
					Role:    "user",
					Content: session.ToolObservationUserContent(m.ToolName, m.Content),
				})
				continue
			}
			pendingToolResults--
		case "assistant":
			pendingToolResults = len(m.ToolCalls)
		case "user":
			pendingToolResults = 0
			if m.Anchor && latestSubstantive > i &&
				!strings.HasPrefix(strings.TrimSpace(m.Content), session.ConfirmedChoicesAnchorPrefix) {
				content = earlierUserAnchorPrefix + m.Content
			}
		default:
			continue
		}
		window = append(window, llm.Message{
			Role:      m.Role,
			Content:   content,
			ToolCalls: m.ToolCalls,
			ToolName:  m.ToolName,
		})
	}
	if !hasUserRole(window) {
		if anchor := transcriptUserAnchor(hist); anchor != "" {
			window = append([]llm.Message{{Role: "user", Content: anchor}}, window...)
		}
	}
	return window
}

func hasUserRole(msgs []llm.Message) bool {
	for _, m := range msgs {
		if m.Role == "user" {
			return true
		}
	}
	return false
}

func transcriptUserAnchor(hist []session.Message) string {
	fallback := ""
	for i := len(hist) - 1; i >= 0; i-- {
		m := hist[i]
		if m.Role != "user" {
			continue
		}
		c := strings.TrimSpace(m.Content)
		if c == "" {
			continue
		}
		if fallback == "" {
			fallback = c
		}
		if !isSubstantiveUserWireText(c) {
			continue
		}
		return clipAnchor(c)
	}
	return clipAnchor(fallback)
}

func clipAnchor(s string) string {
	if len(s) <= maxUserAnchorChars {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxUserAnchorChars {
		return s
	}
	return string(runes[:maxUserAnchorChars]) + "…"
}

// xmlToolMode reports whether the model must use the XML <invoke> envelope
// instead of native function calling.
func (a *Agent) xmlToolMode() bool {
	if a == nil || a.cfg == nil {
		return false
	}
	cfg := a.cfg
	if !cfg.ToolsKnown || !cfg.ToolsSupported {
		return true
	}
	if cli := a.getClient(); cli != nil {
		if u, ok := cli.(llm.ToolSupportChecker); ok && u.ToolsUnsupported(cfg.Model) {
			return true
		}
	}
	return false
}

func (a *Agent) rebuildStableSystemPromptBody() string {
	systemPrompt := prompt.Build(a.cfg)
	if ctxBlock := a.getContextBlock(); ctxBlock != "" {
		systemPrompt = systemPrompt + "\n\n" + ctxBlock
	}
	if guidelines := tools.RenderGuidelinesBlock(a.reg, a.isOffline()); guidelines != "" {
		systemPrompt = systemPrompt + "\n\n" + guidelines
	}
	if a.xmlToolMode() {
		nativeAvailable := len(a.nativeChatTools()) > 0
		if protocol := tools.RenderToolProtocolBlockForMode(a.reg, a.InPlanMode(), a.InReviewMode(), a.isOffline(), nativeAvailable); protocol != "" {
			systemPrompt = systemPrompt + "\n\n" + protocol
		}
	}
	if catalog := skills.RenderCatalog(skills.Load(a.cfg)); catalog != "" {
		systemPrompt = systemPrompt + "\n\n" + catalog
	}
	return systemPrompt
}

func (a *Agent) buildSystemPrompt() string {
	a.mu.RLock()
	inPlanMode := a.planMode
	inReviewMode := a.reviewMode
	a.mu.RUnlock()
	offline := a.isOffline()
	xmlMode := a.xmlToolMode()

	key := stableSystemCacheKey(a.cfg, a.reg, a.contextFingerprint(), xmlMode, offline)
	if xmlMode {
		key += "\x1eplan=" + boolFlag(inPlanMode) + "\x1ereview=" + boolFlag(inReviewMode)
	}
	missionKey := a.missionCacheKey()

	sp := &a.wire.sysPrompt
	sp.mu.Lock()
	defer sp.mu.Unlock()

	stableChanged := sp.stableKey != key
	if stableChanged {
		sp.stableKey = key
		sp.stableBody = a.rebuildStableSystemPromptBody()
	}

	if !stableChanged && sp.cachePlan == inPlanMode && sp.cacheReview == inReviewMode && sp.cacheMission == missionKey && sp.cacheOffline == offline && sp.full != "" {
		return sp.full
	}

	systemPrompt := sp.stableBody
	if inPlanMode {
		systemPrompt = systemPrompt + "\n\n" + prompt.Render("plan_mode", nil)
	}
	if inReviewMode {
		systemPrompt = systemPrompt + "\n\n" + prompt.Render("review_mode", nil)
	}
	if offline {
		systemPrompt = systemPrompt + "\n\n" + prompt.Render("offline_mode", nil)
	}
	if missionBlock := a.missionPromptBlock(); missionBlock != "" {
		systemPrompt = systemPrompt + "\n\n" + missionBlock
	}
	sp.cachePlan = inPlanMode
	sp.cacheReview = inReviewMode
	sp.cacheMission = missionKey
	sp.cacheOffline = offline
	sp.full = systemPrompt
	return systemPrompt
}
