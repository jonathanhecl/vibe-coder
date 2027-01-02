package agent

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	minRecallBudgetChars     = 1800
	maxRecallBudgetChars     = 6000
	defaultRecallBudgetChars = 3600
)

// recallBudgetChars returns the shared character budget for additive retrieval
// blocks ([RAG Context] + [Paged memory recall]) riding in [runtime_reminder].
// It scales to 8% of the configured context window (in approximate chars) and
// is clamped so small 4B-9B models are never flooded by overlapping retrievers.
func (a *Agent) recallBudgetChars() int {
	if a == nil || a.cfg == nil || a.cfg.ContextWindow <= 0 {
		return defaultRecallBudgetChars
	}
	budget := a.cfg.ContextWindow * 4 * 8 / 100
	if budget < minRecallBudgetChars {
		return minRecallBudgetChars
	}
	if budget > maxRecallBudgetChars {
		return maxRecallBudgetChars
	}
	return budget
}

// collectRunContext gathers the durable prefix (e.g. resume checkpoint) plus
// additive retrieval blocks (workspace RAG and vmem session recall), bounding
// only the additive portion to recallBudgetChars so checkpoints are never cut.
func (a *Agent) collectRunContext(ctx context.Context, userInput, goal string, prefix []string) []string {
	out := append([]string(nil), prefix...)
	remaining := a.recallBudgetChars()

	appendBounded := func(block string) {
		trimmed := strings.TrimSpace(block)
		if trimmed == "" || remaining <= 0 {
			return
		}
		if len(trimmed) > remaining {
			trimmed = clipRecallBlock(trimmed, remaining)
		}
		if trimmed == "" {
			return
		}
		out = append(out, trimmed)
		remaining -= len(trimmed)
	}

	// Workspace RAG (rewrite + retrieve + rerank) and paged-memory recall are
	// independent retrievers with separate models/stores. Run them concurrently
	// so turn latency is max(rag, vmem) instead of rag+vmem, while assembling
	// blocks in a fixed order (RAG before vmem) regardless of completion order.
	var (
		wg       sync.WaitGroup
		ragText  string
		vmemText string
	)
	if rag := a.getRAG(); rag != nil && a.cfg != nil && a.cfg.RAG {
		k := a.cfg.RAGTopK
		if k <= 0 {
			k = 3
		}
		query := userInput
		if strings.TrimSpace(query) == "" {
			query = goal
		}
		side := a.side
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := query
			if side != nil {
				if rewritten := side.RewriteQuery(ctx, q); rewritten != "" {
					q = rewritten
				}
			}
			if ctxText, err := a.retrieveContext(ctx, rag, q, k); err == nil {
				ragText = ctxText
			}
		}()
	}

	if a.pagedContextActive() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			vmemText = a.vmemAutoRecall(ctx, goal)
		}()
	}
	wg.Wait()

	appendBounded(ragText)
	appendBounded(vmemText)

	return out
}

func clipRecallBlock(s string, maxChars int) string {
	const ellipsis = "…"
	if maxChars <= 0 {
		return ""
	}
	if len(s) <= maxChars {
		return s
	}
	if maxChars <= len(ellipsis) {
		cut := maxChars
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	cut := maxChars - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if nl := strings.LastIndexByte(s[:cut], '\n'); nl > cut/2 {
		cut = nl
	}
	return strings.TrimSpace(s[:cut]) + ellipsis
}

// invalidateAfterEdit is the single post-Write/Edit invalidation hook across
// read caching, workspace RAG chunks, and paged session memory snapshots.
func (a *Agent) invalidateAfterEdit(ctx context.Context, editedPath string) {
	if a == nil {
		return
	}
	a.invalidateReadCache(editedPath)
	a.invalidateRunContextAfterEdit(editedPath)
	a.vmemMarkFileStale(ctx, editedPath)
}

func (a *Agent) vmemMarkFileStale(ctx context.Context, editedPath string) {
	raw := strings.TrimSpace(editedPath)
	if raw == "" {
		return
	}
	a.vmem.mu.Lock()
	store := a.vmem.store
	a.vmem.mu.Unlock()
	if store == nil {
		return
	}
	target := raw
	if !filepath.IsAbs(target) && a.cfg != nil && strings.TrimSpace(a.cfg.Cwd) != "" {
		target = filepath.Join(a.cfg.Cwd, target)
	}
	if abs, err := filepath.Abs(target); err == nil {
		target = abs
	}
	target = filepath.Clean(target)
	_ = store.MarkPathStale(ctx, target)
}
