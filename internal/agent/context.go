package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/background"
	"github.com/jonathanhecl/vibe-coder/internal/logger"
)

func (a *Agent) addRunContext(ctx context.Context, userInput string) {
	a.prepareRunContext(ctx, userInput, resolveGoalForRun(a.sess, userInput), true, nil)
}

// addContinuationContext primes a turn from the durable checkpoint. It injects
// the cursor as ephemeral wire context and never stores a user message.
func (a *Agent) addContinuationContext(ctx context.Context, cp resumeCheckpoint) {
	a.prepareRunContext(ctx, "", cp.Goal, false, []string{resumeCheckpointBlock(cp)})
}

func (a *Agent) prepareRunContext(ctx context.Context, userInput, goal string, storeUser bool, prefix []string) {
	a.mu.Lock()
	a.work.currentGoal = goal
	a.work.runContextBlocks = nil
	a.mu.Unlock()
	if storeUser {
		a.sess.AddUser(userInput)
		a.vmemIngestUserTurn(ctx, userInput)
		// Flush the prompt to the session file immediately: a long model-busy
		// retry, a crash or a kill must not leave the user's task unsaved.
		// Best effort; the turn's normal save still runs when it finishes.
		if err := a.sess.Save(); err != nil {
			logger.Infof("session save after user prompt: %v", err)
		}
	}
	// Compact before computing the wire window or recalling memory when the
	// incoming transcript already exceeds the compaction threshold (e.g. a
	// resumed or long multi-turn session), so old turns are summarized and
	// demoted instead of dropped by windowStartForBudget.
	a.compactBestEffort(ctx)

	// Experimental session-history RAG: make earlier turns recallable before
	// the first compaction, including sessions resumed from disk.
	if a.cfg != nil && a.cfg.SessionHistoryRAGEnabled() && a.sess != nil {
		a.sess.HydrateMemory(ctx)
	}

	ephemeral := append([]string(nil), prefix...)
	if rag := a.getRAG(); rag != nil && a.cfg.RAG {
		k := a.cfg.RAGTopK
		if k <= 0 {
			k = 3
		}
		// A raw request is a poor retrieval query: it carries instructions and
		// phrasing. When the sidecar is available it is rewritten into a short
		// keyword query first, in one gated call; the original request is kept
		// whenever the rewrite is unavailable or unusable.
		query := userInput
		if strings.TrimSpace(query) == "" {
			query = goal
		}
		if side := a.side; side != nil {
			if rewritten := side.RewriteQuery(ctx, query); rewritten != "" {
				query = rewritten
			}
		}
		// RAG is additive context for the active run. Keep it ephemeral on the
		// wire rather than appending to the permanent transcript so multi-turn
		// sessions do not accumulate stale retrieval blocks.
		if ctxText, err := a.retrieveContext(ctx, rag, query, k); err == nil && strings.TrimSpace(ctxText) != "" {
			ephemeral = append(ephemeral, strings.TrimSpace(ctxText))
		}
	}

	// Paged context graph (experimental per-session mode): in hybrid mode,
	// auto-recall relevant active episodes/decisions into ephemeral wire context;
	// in pull mode, only the compact TOC is shown in runtimeStateNote().
	// Legacy flat session recall is skipped while paged mode is active.
	if a.pagedContextActive() {
		if block := a.vmemAutoRecall(ctx, goal); strings.TrimSpace(block) != "" {
			ephemeral = append(ephemeral, strings.TrimSpace(block))
		}
	} else if a.recallMemoryWanted() {
		k := a.cfg.RAGTopK
		if k <= 0 {
			k = 3
		}
		if block := a.sess.Recall(ctx, goal, k); strings.TrimSpace(block) != "" {
			ephemeral = append(ephemeral, strings.TrimSpace(block))
		}
	}

	if len(ephemeral) > 0 {
		a.mu.Lock()
		a.work.runContextBlocks = ephemeral
		a.mu.Unlock()
	}

	if storeUser {
		if w := a.getWatcher(); w != nil {
			if changes := w.PendingChanges(); len(changes) > 0 {
				a.sess.AddUser(w.Format(changes))
			}
		}
	}

	a.injectCompletedBackgroundTasks()
}

func (a *Agent) runContextNote() string {
	if a == nil {
		return ""
	}
	a.mu.RLock()
	blocks := append([]string(nil), a.work.runContextBlocks...)
	a.mu.RUnlock()
	if len(blocks) == 0 {
		return ""
	}
	return strings.TrimSpace(strings.Join(blocks, "\n\n"))
}

// invalidateRunContextAfterEdit removes stale [RAG Context] chunks for a file
// the agent just modified so the trailing runtime reminder never replays
// pre-edit code back to the model during the rest of the turn.
func (a *Agent) invalidateRunContextAfterEdit(editedPath string) {
	if a == nil {
		return
	}
	raw := strings.TrimSpace(editedPath)
	if raw == "" {
		return
	}
	normEdited := filepath.ToSlash(filepath.Clean(raw))
	baseEdited := filepath.Base(normEdited)
	if baseEdited == "." || baseEdited == "/" || baseEdited == "" {
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.work.runContextBlocks) == 0 {
		return
	}
	updated := make([]string, 0, len(a.work.runContextBlocks))
	changed := false
	for _, block := range a.work.runContextBlocks {
		trimmed := strings.TrimSpace(block)
		if !strings.HasPrefix(trimmed, "[RAG Context]") {
			updated = append(updated, block)
			continue
		}
		filtered, dropped := dropEditedRAGChunks(trimmed, normEdited, baseEdited)
		if dropped {
			changed = true
		}
		if filtered != "" {
			updated = append(updated, filtered)
		}
	}
	if changed {
		if len(updated) == 0 {
			a.work.runContextBlocks = nil
		} else {
			a.work.runContextBlocks = updated
		}
	}
}

func dropEditedRAGChunks(block, normEdited, baseEdited string) (string, bool) {
	lines := strings.Split(block, "\n")
	if len(lines) <= 1 {
		return block, false
	}
	header := lines[0]
	var chunks [][]string
	var cur []string
	sawChunkHeader := false
	for _, line := range lines[1:] {
		if strings.HasPrefix(line, "// ") {
			sawChunkHeader = true
			if len(cur) > 0 {
				chunks = append(chunks, cur)
			}
			cur = []string{line}
			continue
		}
		if sawChunkHeader {
			cur = append(cur, line)
		}
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}
	if !sawChunkHeader {
		if strings.Contains(block, normEdited) || strings.Contains(block, baseEdited) {
			return "", true
		}
		return block, false
	}
	kept := make([][]string, 0, len(chunks))
	dropped := false
	for _, chunk := range chunks {
		chunkPath := parseRAGChunkPath(chunk[0])
		if ragChunkMatchesEdited(chunkPath, normEdited, baseEdited) {
			dropped = true
			continue
		}
		kept = append(kept, chunk)
	}
	if !dropped {
		return block, false
	}
	if len(kept) == 0 {
		return "", true
	}
	var b strings.Builder
	b.WriteString(header)
	for _, chunk := range kept {
		b.WriteByte('\n')
		b.WriteString(strings.Join(chunk, "\n"))
	}
	return strings.TrimSpace(b.String()), true
}

func parseRAGChunkPath(headerLine string) string {
	path := strings.TrimSpace(strings.TrimPrefix(headerLine, "// "))
	if idx := strings.LastIndex(path, ":"); idx > 0 {
		suffix := path[idx+1:]
		if strings.Contains(suffix, "-") || allDigits(suffix) {
			path = path[:idx]
		}
	}
	return filepath.ToSlash(filepath.Clean(path))
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func ragChunkMatchesEdited(chunkPath, normEdited, baseEdited string) bool {
	if chunkPath == "" || chunkPath == "." {
		return false
	}
	if chunkPath == normEdited {
		return true
	}
	if strings.HasSuffix(chunkPath, "/"+normEdited) || strings.HasSuffix(normEdited, "/"+chunkPath) {
		return true
	}
	// If the edited path has no directory component (relative bare filename),
	// match by basename as well.
	if !strings.Contains(normEdited, "/") && filepath.Base(chunkPath) == baseEdited {
		return true
	}
	return false
}

func (a *Agent) injectCompletedBackgroundTasks() {
	if a == nil || a.sess == nil {
		return
	}
	for _, task := range background.DefaultManager().DrainUnnotifiedCompleted() {
		status := "completed successfully"
		if task.Status == background.StatusFailed {
			status = fmt.Sprintf("failed with exit code %d", task.ExitCode)
		} else if task.Status == background.StatusKilled {
			status = "was terminated/killed"
		} else {
			status = fmt.Sprintf("completed with exit code %d", task.ExitCode)
		}
		a.sess.AddRuntimeReminder(fmt.Sprintf(
			"Background task %s (%q) %s (elapsed: %s). Use BackgroundStatus(task_id: %q) to inspect full output.",
			task.ID, task.Command, status, task.Elapsed().Round(100*time.Millisecond), task.ID,
		))
	}
}

// recallMemoryWanted reports whether recalling demoted history is worth an
// embedding call this turn: right after a compaction, or once the live
// transcript is past half the context window. It is a cheap gate (a flag and
// the session's running token estimate), so tiered memory never becomes a
// mandatory per-turn cost.
func (a *Agent) recallMemoryWanted() bool {
	if a.sess == nil || a.cfg == nil {
		return false
	}
	// Experimental RAG-for-session-history mode: always recall demoted
	// history so prior turns can be retrieved on demand. It still degrades
	// safely to empty when there is no embedder or no entries yet.
	if a.cfg.SessionHistoryRAGEnabled() {
		if a.sess.MemoryCount() > 0 {
			return true
		}
		// Allow the first recall to run once compaction has created entries.
		return a.wire.compactedPending.Load()
	}
	if a.wire.compactedPending.Load() {
		return true
	}
	return a.cfg.ContextWindow > 0 && a.sess.TokenEstimate() > a.cfg.ContextWindow/2
}

func (a *Agent) handleEmptyChatResponse(ctx context.Context, retries *int) (bool, error) {
	if a.hasActivePendingTodos() && *retries < 1 {
		*retries++
		a.sess.AddRuntimeReminder("Model returned an empty response while TODO items remain. Retrying the next pending step.")
		a.compactBestEffort(ctx)
		return false, nil
	}
	if a.hasActivePendingTodos() {
		a.sess.AddRuntimeReminder("Model returned repeated empty responses while TODO items remain; cannot complete the current run.")
		a.compactBestEffort(ctx)
		return true, fmt.Errorf("empty assistant response with pending todos")
	}
	// Nothing to fall back on: ending the run here used to be silent, so the
	// user got neither an answer nor a reason. Report it as an empty response
	// so the caller can offer a retry (interactive) or print the failure.
	a.sess.AddSystemNote("Model returned repeated empty responses; ending this run without a visible assistant message.")
	a.compactBestEffort(ctx)
	return true, emptyAssistantResponseErr()
}

func (a *Agent) compactBestEffort(ctx context.Context) {
	// Best-effort context compaction; failures should not break the active
	// turn. The trigger prices the *masked* transcript (what the wire
	// actually pays for) against the computed budget, so stale tool outputs
	// that the model no longer sees do not force early compaction.
	if a == nil || a.sess == nil || a.cfg == nil {
		return
	}
	hist := a.sess.MessagesReadOnly()
	if len(hist) == 0 {
		return
	}
	gen := a.sess.Generation()
	budget := a.computeBudget(a.buildSystemPrompt())
	masked, _ := maskToolResults(hist, a.maskBeforeForState(hist, gen, budget.Transcript))
	histLimit := 300
	if a.cfg.SessionHistoryRAGEnabled() {
		histLimit = 120
	}
	if a.calibratedTranscriptCost(masked) <= a.transcriptFullAt(budget.Transcript) && len(hist) <= histLimit {
		return
	}
	if a.pagedContextActive() {
		_, _ = a.vmemConsolidateSync(ctx, true)
	}
	keepTailTokens := budget.Transcript * 40 / 100
	if err := a.sess.CompactTo(ctx, keepTailTokens); err != nil {
		logger.Errorf("context compaction failed: %v", err)
		a.noteCompaction(err)
		return
	}
	if a.sess.Generation() == gen {
		// CompactTo was a no-op (nothing older than the kept tail).
		return
	}
	a.noteCompaction(nil)
	a.wire.compactedPending.Store(true)
	if a.metrics != nil {
		a.metrics.NoteCompaction()
	}
	a.refreshRecalledMemory(ctx)
}

// refreshRecalledMemory updates the active turn's ephemeral memory recall block
// right after a mid-turn compaction so demoted turns remain accessible during
// the remaining steps of the same Run().
func (a *Agent) refreshRecalledMemory(ctx context.Context) {
	if a == nil || a.sess == nil || a.cfg == nil {
		return
	}
	a.mu.RLock()
	goal := strings.TrimSpace(a.work.currentGoal)
	existing := append([]string(nil), a.work.runContextBlocks...)
	a.mu.RUnlock()
	if goal == "" {
		return
	}
	var prefix, block string
	if a.pagedContextActive() {
		prefix = "[Paged memory recall]"
		block = strings.TrimSpace(a.vmemAutoRecall(ctx, goal))
	} else {
		k := a.cfg.RAGTopK
		if k <= 0 {
			k = 3
		}
		prefix = "[Session memory]"
		block = strings.TrimSpace(a.sess.Recall(ctx, goal, k))
	}
	if block == "" {
		return
	}
	updated := make([]string, 0, len(existing)+1)
	for _, b := range existing {
		tb := strings.TrimSpace(b)
		if strings.HasPrefix(tb, prefix) || (a.pagedContextActive() && strings.HasPrefix(tb, "[Session memory]")) {
			continue
		}
		updated = append(updated, b)
	}
	updated = append(updated, block)
	a.mu.Lock()
	a.work.runContextBlocks = updated
	a.mu.Unlock()
}

// CompactNow forces an immediate compaction against the agent's computed
// transcript budget (accounting for system prompt and native tool schema
// overhead) and marks the session for memory recall on the next turn.
// noteCompaction records the outcome for the anomaly report. A session that
// keeps failing to compact is why old reads get elided and the model re-reads.
func (a *Agent) noteCompaction(err error) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.wire.lastCompactionErr = oneLine(err.Error())
		return
	}
	a.wire.compactionCount++
	a.wire.lastCompactionErr = ""
}

// compactionSnapshot returns the recorded compaction outcome.
func (a *Agent) compactionSnapshot() (count int, lastErr string) {
	if a == nil {
		return 0, ""
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.wire.compactionCount, a.wire.lastCompactionErr
}

func (a *Agent) CompactNow(ctx context.Context) error {
	if a == nil || a.sess == nil || a.cfg == nil {
		return nil
	}
	gen := a.sess.Generation()
	budget := a.computeBudget(a.buildSystemPrompt())
	if a.pagedContextActive() {
		_, _ = a.vmemConsolidateSync(ctx, true)
	}
	keepTailTokens := budget.Transcript * 40 / 100
	if err := a.sess.CompactTo(ctx, keepTailTokens); err != nil {
		a.noteCompaction(err)
		return err
	}
	if a.sess.Generation() != gen {
		a.noteCompaction(nil)
		a.wire.compactedPending.Store(true)
		if a.metrics != nil {
			a.metrics.NoteCompaction()
		}
	}
	return nil
}
func (a *Agent) BuildEmptyResponseRetryInput(baseInput string, repeatedState bool) string {
	baseInput = strings.TrimSpace(baseInput)
	var b strings.Builder
	b.WriteString(baseInput)
	b.WriteString("\n\n[retry_context]\n")
	b.WriteString("Previous attempt returned an empty assistant response. Continue from existing progress; do not restart solved steps.\n")

	// A stale pending checklist awaits an explicit review decision, so an
	// unrelated retry must not inject its contents or push the model toward it.
	stale := a.StaleChecklist(time.Now())
	if !stale {
		if note := a.todoProgressNote(); note != "" {
			b.WriteString(note)
			b.WriteString("\n")
		}
	}

	if completed := a.recentCompletedFileRuntimeNotes(3); len(completed) > 0 {
		b.WriteString("Recently completed file steps:\n")
		for _, item := range completed {
			b.WriteString("- ")
			b.WriteString(item)
			b.WriteString("\n")
		}
	}

	if repeatedState && !stale {
		b.WriteString("State appears unchanged across retries. Pick the next pending TODO and call one concrete tool now.\n")
	}
	b.WriteString("[/retry_context]")
	return b.String()
}

func (a *Agent) recentCompletedFileRuntimeNotes(limit int) []string {
	if limit <= 0 {
		return nil
	}
	msgs := a.sess.MessagesReadOnly()
	out := make([]string, 0, limit)
	for i := len(msgs) - 1; i >= 0 && len(out) < limit; i-- {
		m := msgs[i]
		if m.Role == "assistant" {
			text := strings.TrimSpace(m.Content)
			if !strings.HasPrefix(text, "[runtime] File written:") && !strings.HasPrefix(text, "[runtime] File updated:") {
				continue
			}
			text = strings.TrimSpace(strings.TrimPrefix(text, "[runtime] "))
			out = append(out, text)
			continue
		}
		if m.Role == "tool" && (m.ToolName == "Write" || m.ToolName == "Edit") {
			if note := extractFileEditCompletionLine(m.Content); note != "" {
				out = append(out, note)
			}
			continue
		}
		if m.Role == "user" && (strings.HasPrefix(m.Content, "[tool_result name=Write]") || strings.HasPrefix(m.Content, "[tool_result name=Edit]")) {
			if note := extractFileEditCompletionLine(m.Content); note != "" {
				out = append(out, note)
			}
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func extractFileEditCompletionLine(content string) string {
	for _, line := range strings.Split(content, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "File written:") || strings.HasPrefix(t, "File updated:") {
			return t
		}
	}
	return ""
}
