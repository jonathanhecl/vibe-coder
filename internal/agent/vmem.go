package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/logger"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/sidecar"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/vmem"
)

const (
	vmemAutoRecallMaxChars = 1800
	vmemQueryTimeout       = 5 * time.Second
)

// vmemRuntime holds the per-session experimental paged context graph state.
type vmemRuntime struct {
	mu                  sync.Mutex
	mode                vmem.Mode
	store               *vmem.Store
	worker              *vmem.Worker
	sessionID           string
	dbPath              string
	embedClient         llm.Client
	lastUserNodeID      string
	lastAssistantNodeID string
	tocCache            string
	tocCachedAt         time.Time

	// Per-request metrics counters drained by recordChatAttempt.
	recallCalls    int
	recallHits     int
	staleFiltered  int
	redundantReads int
}

type sidecarEpisodeSummarizer struct {
	pool *sidecar.Pool
}

func (s sidecarEpisodeSummarizer) SummarizeEpisode(ctx context.Context, transcript string) (vmem.EpisodeSummary, error) {
	if s.pool == nil || !s.pool.Enabled() {
		return vmem.EpisodeSummary{}, fmt.Errorf("sidecar disabled")
	}
	raw, err := s.pool.SummarizeEpisode(ctx, transcript)
	if err != nil {
		return vmem.EpisodeSummary{}, err
	}
	cleaned := stripJSONCodeFence(raw)
	if cleaned == "" {
		return vmem.EpisodeSummary{}, fmt.Errorf("empty episode summary")
	}
	var out vmem.EpisodeSummary
	if err := json.Unmarshal([]byte(cleaned), &out); err != nil {
		return vmem.EpisodeSummary{}, err
	}
	return out, nil
}

func stripJSONCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
	}
	return strings.TrimSpace(s)
}

// SetEmbeddingClient sets the client used to embed paged context nodes and
// queries (typically resolved via embeddingClientFor).
func (a *Agent) SetEmbeddingClient(cli llm.Client) {
	if a == nil {
		return
	}
	a.vmem.mu.Lock()
	a.vmem.embedClient = cli
	a.vmem.mu.Unlock()
}

// Close releases optional background resources owned by the Agent, including
// the experimental paged context graph worker and SQLite store.
func (a *Agent) Close() {
	if a == nil {
		return
	}
	a.closeVMem()
}

func (a *Agent) closeVMem() {
	if a == nil {
		return
	}
	a.vmem.mu.Lock()
	worker := a.vmem.worker
	store := a.vmem.store
	a.vmem.worker = nil
	a.vmem.store = nil
	a.vmem.mode = vmem.ModeOff
	a.vmem.sessionID = ""
	a.vmem.dbPath = ""
	a.vmem.lastUserNodeID = ""
	a.vmem.lastAssistantNodeID = ""
	a.vmem.mu.Unlock()

	if worker != nil {
		worker.Close()
	}
	if store != nil {
		_ = store.Close()
	}
	if a.reg != nil {
		a.reg.Unregister("ContextSearch")
		a.reg.Unregister("ContextExpand")
	}
}

func (a *Agent) resolvedEmbedder() (vmem.Embedder, string) {
	if a == nil || a.cfg == nil {
		return nil, ""
	}
	model := strings.TrimSpace(a.cfg.RoleModelName(config.RoleEmbedding))
	if model == "" {
		return nil, ""
	}
	a.vmem.mu.Lock()
	cli := a.vmem.embedClient
	a.vmem.mu.Unlock()
	if cli == nil {
		cli = a.getClient()
	}
	emb, ok := cli.(vmem.Embedder)
	if !ok {
		return nil, ""
	}
	return emb, model
}

// EnablePagedContext activates the experimental paged context graph for the
// current session in mode ("pull" or "hybrid").
func (a *Agent) EnablePagedContext(ctx context.Context, mode vmem.Mode) error {
	if a == nil || a.sess == nil || a.cfg == nil {
		return fmt.Errorf("agent session is not initialized")
	}
	if !mode.Active() {
		return a.DisablePagedContext()
	}
	dbPath := a.sess.VMemDBPath()
	if dbPath == "" {
		return fmt.Errorf("session vmem db path is unavailable")
	}
	sessID := a.sess.ID()

	a.vmem.mu.Lock()
	alreadyOpen := a.vmem.store != nil && a.vmem.sessionID == sessID && a.vmem.dbPath == dbPath
	oldWorker := a.vmem.worker
	oldStore := a.vmem.store
	if !alreadyOpen {
		a.vmem.worker = nil
		a.vmem.store = nil
		a.vmem.lastUserNodeID = ""
		a.vmem.lastAssistantNodeID = ""
	}
	a.vmem.mu.Unlock()

	if !alreadyOpen {
		if oldWorker != nil {
			oldWorker.Close()
		}
		if oldStore != nil {
			_ = oldStore.Close()
		}
		store, err := vmem.Open(dbPath)
		if err != nil {
			return err
		}
		if _, err := store.HydrateMessages(ctx, sessionMessagesToVMemInputs(a.sess.MessagesReadOnly()), a.cfg.Cwd); err != nil {
			_ = store.Close()
			return err
		}
		worker := vmem.NewDynamicWorker(store, a.resolveVMemWorkers)

		a.vmem.mu.Lock()
		a.vmem.store = store
		a.vmem.worker = worker
		a.vmem.sessionID = sessID
		a.vmem.dbPath = dbPath
		a.vmem.mode = mode
		a.vmem.mu.Unlock()
	} else {
		a.vmem.mu.Lock()
		a.vmem.mode = mode
		store := a.vmem.store
		a.vmem.mu.Unlock()
		if store != nil {
			_ = store.SetMeta(ctx, "mode", string(mode))
		}
	}

	a.vmem.mu.Lock()
	st := a.vmem.store
	a.vmem.mu.Unlock()
	if st != nil {
		_ = st.SetMeta(ctx, "mode", string(mode))
	}
	a.sess.SetContextEngine(string(mode))

	if a.reg != nil {
		backend := &agentVMemBackend{agent: a}
		a.reg.Register(tools.NewContextSearchTool(backend))
		a.reg.Register(tools.NewContextExpandTool(backend))
	}
	return nil
}

// DisablePagedContext stops the paged context worker, closes the SQLite handle
// (leaving the DB file intact on disk), unregisters retrieval tools, and sets
// the session back to classic mode.
func (a *Agent) DisablePagedContext() error {
	if a == nil {
		return nil
	}
	a.closeVMem()
	if a.sess != nil {
		a.sess.SetContextEngine(string(vmem.ModeOff))
	}
	return nil
}

// SyncPagedContext aligns the paged context runtime with the active session's
// persisted mode (or cfg.PagedContextMode() when the session has none yet).
func (a *Agent) SyncPagedContext(ctx context.Context) error {
	if a == nil || a.sess == nil || a.cfg == nil {
		return nil
	}
	if raw := strings.TrimSpace(a.sess.ContextEngine()); raw != "" {
		if m, ok := vmem.ParseMode(raw); ok {
			if m.Active() {
				return a.EnablePagedContext(ctx, m)
			}
			a.closeVMem()
			return nil
		}
	}
	if on, sub := a.cfg.PagedContextMode(); on {
		if m, ok := vmem.ParseMode(sub); ok && m.Active() {
			return a.EnablePagedContext(ctx, m)
		}
	}
	a.closeVMem()
	return nil
}

func (a *Agent) activeVMem() (vmem.Mode, *vmem.Store, *vmem.Worker) {
	if a == nil {
		return vmem.ModeOff, nil, nil
	}
	a.vmem.mu.Lock()
	defer a.vmem.mu.Unlock()
	return a.vmem.mode, a.vmem.store, a.vmem.worker
}

func (a *Agent) pagedContextActive() bool {
	mode, store, _ := a.activeVMem()
	return mode.Active() && store != nil
}

func (a *Agent) pauseVMemWorker() {
	_, _, w := a.activeVMem()
	if w != nil {
		w.Pause()
	}
}

func (a *Agent) resumeVMemWorker() {
	_, _, w := a.activeVMem()
	if w != nil {
		w.Resume()
	}
}

func (a *Agent) vmemTriggerConsolidation() {
	_, _, w := a.activeVMem()
	if w != nil {
		w.Trigger()
	}
}

func (a *Agent) vmemConsolidateSync(ctx context.Context, force bool) (vmem.ConsolidationReport, error) {
	_, _, w := a.activeVMem()
	if w == nil {
		return vmem.ConsolidationReport{}, nil
	}
	return w.RunNow(ctx, force)
}

func (a *Agent) vmemIngestUserTurn(ctx context.Context, text string) {
	mode, store, _ := a.activeVMem()
	if !mode.Active() || store == nil {
		return
	}
	n, err := store.IngestUserTurn(ctx, text, time.Now().UTC().Unix())
	if err != nil {
		logger.Debugf("vmem ingest user turn failed: %v", err)
		return
	}
	a.vmem.mu.Lock()
	if n.ID != "" {
		a.vmem.lastUserNodeID = n.ID
	}
	a.vmem.tocCachedAt = time.Time{}
	a.vmem.mu.Unlock()
}

func (a *Agent) vmemIngestAssistantTurn(ctx context.Context, text string, calls []ToolCall) {
	mode, store, _ := a.activeVMem()
	if !mode.Active() || store == nil {
		return
	}
	a.vmem.mu.Lock()
	parent := a.vmem.lastUserNodeID
	a.vmem.mu.Unlock()

	summaries := make([]vmem.ToolCallSummary, 0, len(calls))
	for _, c := range calls {
		summaries = append(summaries, vmem.ToolCallSummary{
			Name:   c.Name,
			Target: extractVMemCallTarget(c.Params),
		})
	}
	n, err := store.IngestAssistantTurn(ctx, text, summaries, parent, time.Now().UTC().Unix())
	if err != nil {
		logger.Debugf("vmem ingest assistant turn failed: %v", err)
		return
	}
	a.vmem.mu.Lock()
	if n.ID != "" {
		a.vmem.lastAssistantNodeID = n.ID
	}
	a.vmem.tocCachedAt = time.Time{}
	a.vmem.mu.Unlock()
}

func (a *Agent) vmemIngestToolResult(ctx context.Context, toolName string, params map[string]any, output string, isError bool) {
	mode, store, _ := a.activeVMem()
	if !mode.Active() || store == nil {
		return
	}
	a.vmem.mu.Lock()
	parent := a.vmem.lastAssistantNodeID
	a.vmem.mu.Unlock()
	cwd := ""
	if a.cfg != nil {
		cwd = a.cfg.Cwd
	}
	if _, err := store.IngestToolResult(ctx, toolName, params, output, isError, cwd, parent, time.Now().UTC().Unix()); err != nil {
		logger.Debugf("vmem ingest tool result failed: %v", err)
		return
	}
	a.vmem.mu.Lock()
	a.vmem.tocCachedAt = time.Time{}
	a.vmem.mu.Unlock()
}

var (
	// vmemTOCCacheTTL bounds staleness from background worker writes, while
	// local ingests invalidate the cache immediately.
	vmemTOCCacheTTL = 2 * time.Second
	// vmemTOCTimeout keeps page-map SQL rendering from stalling prompt build.
	vmemTOCTimeout = 1500 * time.Millisecond
)

func (a *Agent) pagedMemoryTOCBlock() string {
	a.vmem.mu.Lock()
	mode, store := a.vmem.mode, a.vmem.store
	if mode.Active() && store != nil && !a.vmem.tocCachedAt.IsZero() && time.Since(a.vmem.tocCachedAt) < vmemTOCCacheTTL {
		toc := a.vmem.tocCache
		a.vmem.mu.Unlock()
		return toc
	}
	a.vmem.mu.Unlock()

	if !mode.Active() || store == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), vmemTOCTimeout)
	toc, _, err := store.RenderTOC(ctx, 8, 6)
	cancel()
	if err != nil {
		return ""
	}
	a.vmem.mu.Lock()
	if a.vmem.store == store {
		a.vmem.tocCache = toc
		a.vmem.tocCachedAt = time.Now()
	}
	a.vmem.mu.Unlock()
	return toc
}

func (a *Agent) resolveVMemWorkers() (vmem.Summarizer, vmem.Embedder, string) {
	if a == nil {
		return nil, nil, ""
	}
	var sum vmem.Summarizer
	a.mu.RLock()
	side := a.side
	a.mu.RUnlock()
	if side != nil && side.Enabled() {
		sum = sidecarEpisodeSummarizer{pool: side}
	}
	emb, embModel := a.resolvedEmbedder()
	return sum, emb, embModel
}

func (a *Agent) vmemAutoRecall(ctx context.Context, query string) string {
	mode, store, _ := a.activeVMem()
	if mode != vmem.ModeHybrid || store == nil || strings.TrimSpace(query) == "" {
		return ""
	}
	if !store.HasConsolidated(ctx) {
		return ""
	}
	res, err := a.searchVMem(ctx, store, query, "", 3, 1, false, false)
	if err != nil {
		return ""
	}
	a.noteRecallMetrics(1, len(res.Hits), res.StaleFiltered)
	if len(res.Hits) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[Paged memory recall]\n")
	b.WriteString("(Relevant active memory pages from earlier turns; verify mutable code before editing.)\n")
	for _, h := range res.Hits {
		line := fmt.Sprintf("- [%s|%s] %s", h.Node.ID, h.Node.Kind, firstNonEmpty(h.Node.Summary, h.Node.Title))
		if b.Len()+len(line) > vmemAutoRecallMaxChars {
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

func (a *Agent) searchVMem(ctx context.Context, store *vmem.Store, query, entity string, limit, minLevel int, includeRaw, includeStale bool) (vmem.SearchResult, error) {
	var qVec []float64
	var embModel string
	var embDim int
	if emb, model := a.resolvedEmbedder(); emb != nil && model != "" && strings.TrimSpace(query) != "" {
		qCtx, cancel := context.WithTimeout(ctx, vmemQueryTimeout)
		vecs, err := emb.Embed(qCtx, model, []string{query})
		cancel()
		if err == nil && len(vecs) == 1 && len(vecs[0]) > 0 {
			qVec = vecs[0]
			embModel = model
			embDim = len(vecs[0])
		}
	}
	return store.Search(ctx, vmem.SearchOptions{
		Query:              query,
		Entity:             entity,
		Limit:              limit,
		MinLevel:           minLevel,
		IncludeRaw:         includeRaw,
		IncludeStale:       includeStale,
		QueryVector:        qVec,
		EmbedModel:         embModel,
		EmbedDim:           embDim,
		CheckDiskFreshness: true,
	})
}

func (a *Agent) noteRecallMetrics(calls, hits, staleFiltered int) {
	if a == nil {
		return
	}
	a.vmem.mu.Lock()
	a.vmem.recallCalls += calls
	a.vmem.recallHits += hits
	a.vmem.staleFiltered += staleFiltered
	a.vmem.mu.Unlock()
}

func (a *Agent) noteRedundantRead() {
	if a == nil {
		return
	}
	a.vmem.mu.Lock()
	a.vmem.redundantReads++
	a.vmem.mu.Unlock()
}

func (a *Agent) drainVMemMetrics() (engine string, recallCalls, recallHits, staleFiltered, redundantReads int) {
	if a == nil {
		return "", 0, 0, 0, 0
	}
	a.vmem.mu.Lock()
	defer a.vmem.mu.Unlock()
	if a.vmem.mode.Active() {
		engine = string(a.vmem.mode)
	} else {
		engine = string(vmem.ModeOff)
	}
	recallCalls = a.vmem.recallCalls
	recallHits = a.vmem.recallHits
	staleFiltered = a.vmem.staleFiltered
	redundantReads = a.vmem.redundantReads
	a.vmem.recallCalls = 0
	a.vmem.recallHits = 0
	a.vmem.staleFiltered = 0
	a.vmem.redundantReads = 0
	return
}

// agentVMemBackend implements tools.ContextMemoryBackend.
type agentVMemBackend struct {
	agent *Agent
}

func (b *agentVMemBackend) SearchFormatted(ctx context.Context, query, entity string, limit int, includeRaw bool) (string, int, int, error) {
	mode, store, _ := b.agent.activeVMem()
	if !mode.Active() || store == nil {
		return "", 0, 0, fmt.Errorf("paged memory is disabled")
	}
	res, err := b.agent.searchVMem(ctx, store, query, entity, limit, 0, includeRaw, false)
	if err != nil {
		return "", 0, 0, err
	}
	b.agent.noteRecallMetrics(1, len(res.Hits), res.StaleFiltered)
	return formatVMemSearchResult(res, false), len(res.Hits), res.StaleFiltered, nil
}

func (b *agentVMemBackend) ExpandFormatted(ctx context.Context, id string, includeNeighbors bool) (string, error) {
	mode, store, _ := b.agent.activeVMem()
	if !mode.Active() || store == nil {
		return "", fmt.Errorf("paged memory is disabled")
	}
	node, children, edges, freshnessNote, err := store.ExpandNode(ctx, id, true)
	if err != nil {
		return "", err
	}
	return formatVMemNodeExpansion(node, children, edges, freshnessNote, includeNeighbors), nil
}

// Slash-facing methods (pure stdlib types so internal/slash avoids importing agent).

// SetPagedMemoryMode enables ("pull" or "hybrid") or disables ("classic"/"off")
// paged memory for the active session.
func (a *Agent) SetPagedMemoryMode(ctx context.Context, rawMode string) error {
	mode, ok := vmem.ParseMode(rawMode)
	if !ok {
		return fmt.Errorf("unknown memory mode %q (expected pull, hybrid, or off)", rawMode)
	}
	if !mode.Active() {
		return a.DisablePagedContext()
	}
	return a.EnablePagedContext(ctx, mode)
}

// PagedMemoryMode returns the active mode string ("classic", "pull", or "hybrid").
func (a *Agent) PagedMemoryMode() string {
	mode, _, _ := a.activeVMem()
	if !mode.Active() {
		return string(vmem.ModeOff)
	}
	return string(mode)
}

// PagedMemoryStatusText returns a human-readable status report for /memory status.
func (a *Agent) PagedMemoryStatusText(ctx context.Context) (string, error) {
	mode, store, _ := a.activeVMem()
	if !mode.Active() || store == nil {
		return "Context engine: classic (paged memory is off for this session; run `/memory on` to enable).", nil
	}
	st, err := store.Stats(ctx)
	if err != nil {
		return "", err
	}
	_, embModel := a.resolvedEmbedder()
	if embModel == "" {
		embModel = st.EmbedModel
	}
	if embModel == "" {
		embModel = "none (lexical + graph only)"
	}
	return fmt.Sprintf(
		"Context engine: paged (%s)\nDB: %s (%.1f KiB)\nNodes: L0=%d L1=%d L2=%d (active=%d superseded=%d stale=%d)\nEdges: %d | Embeddings: %d embedded, %d pending (model=%s dim=%d)",
		mode, st.DBPath, st.DBSizeKiB,
		st.NodesL0, st.NodesL1, st.NodesL2,
		st.ActiveNodes, st.SupersededNodes, st.StaleNodes,
		st.Edges, st.EmbeddedNodes, st.PendingEmbeds, embModel, st.EmbedDim,
	), nil
}

// PagedMemoryMapText returns the active TOC page map for /memory map.
func (a *Agent) PagedMemoryMapText(ctx context.Context) (string, error) {
	mode, store, _ := a.activeVMem()
	if !mode.Active() || store == nil {
		return "", fmt.Errorf("paged memory is off for this session")
	}
	toc, _, err := store.RenderTOC(ctx, 12, 8)
	if err != nil {
		return "", err
	}
	if toc == "" {
		return "Paged memory map is empty (no consolidated episodes or decisions yet; run `/memory consolidate` or continue chatting).", nil
	}
	return toc, nil
}

// PagedMemorySearchText runs a diagnostic search for /memory search.
func (a *Agent) PagedMemorySearchText(ctx context.Context, query string, includeStale bool) (string, error) {
	mode, store, _ := a.activeVMem()
	if !mode.Active() || store == nil {
		return "", fmt.Errorf("paged memory is off for this session")
	}
	res, err := a.searchVMem(ctx, store, query, "", 8, 0, true, includeStale)
	if err != nil {
		return "", err
	}
	if len(res.Hits) == 0 {
		return fmt.Sprintf("No hits for %q (stale/superseded filtered: %d).", query, res.StaleFiltered), nil
	}
	return formatVMemSearchResult(res, true), nil
}

// PagedMemoryInspectText returns full node details for /memory inspect <id>.
func (a *Agent) PagedMemoryInspectText(ctx context.Context, id string) (string, error) {
	mode, store, _ := a.activeVMem()
	if !mode.Active() || store == nil {
		return "", fmt.Errorf("paged memory is off for this session")
	}
	node, children, edges, freshnessNote, err := store.ExpandNode(ctx, strings.TrimSpace(id), true)
	if err != nil {
		return "", err
	}
	return formatVMemNodeExpansion(node, children, edges, freshnessNote, true), nil
}

// PagedMemoryConsolidateText triggers synchronous episode consolidation for /memory consolidate.
func (a *Agent) PagedMemoryConsolidateText(ctx context.Context) (string, error) {
	mode, store, _ := a.activeVMem()
	if !mode.Active() || store == nil {
		return "", fmt.Errorf("paged memory is off for this session")
	}
	rep, err := a.vmemConsolidateSync(ctx, true)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Consolidated: episodes=%d decisions=%d superseded=%d embedded=%d sidecar=%t",
		rep.EpisodesCreated, rep.DecisionsCreated, rep.DecisionsSuperseded, rep.NodesEmbedded, rep.UsedSummarizer), nil
}

func formatVMemSearchResult(res vmem.SearchResult, includeScores bool) string {
	var b strings.Builder
	for _, h := range res.Hits {
		fmt.Fprintf(&b, "- [%s] (%s, L%d, %s", h.Node.ID, h.Node.Kind, h.Node.Level, h.Node.Status)
		if includeScores {
			fmt.Fprintf(&b, ", score=%.4f", h.Score)
		}
		if len(h.MatchedBy) > 0 {
			fmt.Fprintf(&b, ", via=%s", strings.Join(h.MatchedBy, "+"))
		}
		b.WriteString("): ")
		b.WriteString(firstNonEmpty(h.Node.Summary, h.Node.Title))
		if h.Node.EntityPath != "" {
			fmt.Fprintf(&b, " | path=%s", h.Node.EntityPath)
		}
		if h.FreshnessNote != "" {
			b.WriteString(" ")
			b.WriteString(h.FreshnessNote)
		}
		b.WriteByte('\n')
		for _, nb := range h.Neighbors {
			fmt.Fprintf(&b, "    neighbor [%s|%s]: %s\n", nb.ID, nb.Kind, firstNonEmpty(nb.Title, nb.Summary))
		}
	}
	if res.StaleFiltered > 0 {
		fmt.Fprintf(&b, "(filtered %d superseded/stale nodes)", res.StaleFiltered)
	}
	return strings.TrimSpace(b.String())
}

func formatVMemNodeExpansion(node vmem.Node, children []vmem.Node, edges []vmem.Edge, freshnessNote string, includeNeighbors bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%s] kind=%s level=L%d status=%s", node.ID, node.Kind, node.Level, node.Status)
	if node.EntityPath != "" {
		fmt.Fprintf(&b, " path=%s", node.EntityPath)
	}
	if freshnessNote != "" {
		b.WriteByte(' ')
		b.WriteString(freshnessNote)
	}
	b.WriteByte('\n')
	if node.Title != "" {
		fmt.Fprintf(&b, "Title: %s\n", node.Title)
	}
	if len(node.Tags) > 0 {
		fmt.Fprintf(&b, "Tags: %s\n", strings.Join(node.Tags, ", "))
	}
	if node.Content != "" {
		fmt.Fprintf(&b, "Content:\n%s\n", node.Content)
	}
	if len(children) > 0 {
		b.WriteString("Children:\n")
		for _, c := range children {
			fmt.Fprintf(&b, "- [%s|%s|%s] %s\n", c.ID, c.Kind, c.Status, firstNonEmpty(c.Summary, c.Title))
		}
	}
	if includeNeighbors && len(edges) > 0 {
		b.WriteString("Edges:\n")
		for _, e := range edges {
			fmt.Fprintf(&b, "- %s -[%s]-> %s\n", e.Src, e.Rel, e.Dst)
		}
	}
	return strings.TrimSpace(b.String())
}

func sessionMessagesToVMemInputs(msgs []session.Message) []vmem.MessageInput {
	out := make([]vmem.MessageInput, 0, len(msgs))
	for _, m := range msgs {
		var calls []vmem.ToolCallSummary
		for _, tc := range m.ToolCalls {
			calls = append(calls, vmem.ToolCallSummary{
				Name:   tc.Function.Name,
				Target: extractVMemCallTarget(tc.Function.Arguments),
			})
		}
		out = append(out, vmem.MessageInput{
			Role:      m.Role,
			Content:   m.Content,
			ToolName:  m.ToolName,
			ToolCalls: calls,
			Timestamp: m.Timestamp.UTC().Unix(),
		})
	}
	return out
}

func extractVMemCallTarget(params map[string]any) string {
	for _, k := range []string{"file_path", "path", "pattern", "command", "query", "url", "task_id"} {
		if raw, ok := params[k].(string); ok && strings.TrimSpace(raw) != "" {
			v := strings.TrimSpace(raw)
			if len(v) > 80 {
				return v[:80] + "..."
			}
			return v
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
