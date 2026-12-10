package vmem

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// DefaultConsolidateMinL0 is the minimum number of unconsolidated Level-0
	// nodes before automatic episode synthesis fires between turns.
	DefaultConsolidateMinL0 = 6
	maxEpisodeGroupSize     = 20
	maxTranscriptChars      = 16 * 1024
	embedBatchSize          = 32
	maxEmbedPassNodes       = 64
)

// ConsolidationReport summarizes what one consolidation pass produced.
type ConsolidationReport struct {
	EpisodesCreated    int
	DecisionsCreated   int
	DecisionsSuperseded int
	NodesEmbedded      int
	UsedSummarizer     bool
}

// UnconsolidatedL0 returns active Level-0 nodes not yet linked to a Level-1+
// episode via SUMMARIZES, in chronological seq order.
func (s *Store) UnconsolidatedL0(ctx context.Context) ([]Node, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.QueryContext(ctx,
		`SELECT n.id, n.seq, n.level, n.kind, n.status, n.title, n.summary, n.content, n.tags, n.entity_path, n.content_hash, n.token_est, n.created_at, n.embed_model, n.embed_dim, length(COALESCE(n.embedding, x''))
		 FROM nodes n
		 WHERE n.level = 0
		   AND NOT EXISTS (
		       SELECT 1 FROM edges e WHERE e.dst = n.id AND e.rel = ?
		   )
		 ORDER BY n.seq ASC`,
		string(RelSummarizes),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Node
	for rows.Next() {
		if n, err := scanNodeRow(rows); err == nil {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// Consolidate groups unconsolidated Level-0 nodes into Level-1 episode and
// decision nodes (using summarizer when available, or deterministic fallback)
// and computes missing embeddings in batches.
func (s *Store) Consolidate(ctx context.Context, summarizer Summarizer, embedder Embedder, embedModel string, force bool) (ConsolidationReport, error) {
	var rep ConsolidationReport
	if s == nil || s.db == nil {
		return rep, nil
	}

	pending, err := s.UnconsolidatedL0(ctx)
	if err != nil {
		return rep, err
	}

	minNodes := DefaultConsolidateMinL0
	if force {
		minNodes = 2
	}

	for len(pending) >= minNodes {
		end := len(pending)
		if end > maxEpisodeGroupSize {
			end = maxEpisodeGroupSize
		}
		group := pending[:end]
		pending = pending[end:]

		var epSum EpisodeSummary
		if summarizer != nil {
			rendered := renderGroupForSummary(group)
			if got, sErr := summarizer.SummarizeEpisode(ctx, rendered); sErr == nil && strings.TrimSpace(got.Summary) != "" {
				epSum = got
				rep.UsedSummarizer = true
			}
		}
		if strings.TrimSpace(epSum.Summary) == "" {
			epSum = deterministicEpisodeSummary(group)
		}
		if strings.TrimSpace(epSum.Title) == "" {
			epSum.Title = clipText(epSum.Summary, 80)
		}

		entities := s.collectGroupEntities(ctx, group)
		epNode, err := s.AddNode(ctx, Node{
			Level:   1,
			Kind:    KindEpisode,
			Status:  StatusActive,
			Title:   clipText(epSum.Title, 120),
			Summary: clipText(epSum.Summary, 600),
			Content: epSum.Summary,
			Tags:    epSum.Tags,
		}, entities)
		if err != nil {
			return rep, err
		}
		rep.EpisodesCreated++

		for _, child := range group {
			_ = s.AddEdge(ctx, epNode.ID, child.ID, RelSummarizes, 1.0)
		}

		for _, dec := range epSum.Decisions {
			decText := strings.TrimSpace(dec)
			if decText == "" {
				continue
			}
			dNode, err := s.AddNode(ctx, Node{
				Level:   1,
				Kind:    KindDecision,
				Status:  StatusActive,
				Title:   clipText(decText, 120),
				Summary: decText,
				Content: decText,
				Tags:    epSum.Tags,
			}, entities)
			if err == nil && dNode.ID != "" {
				rep.DecisionsCreated++
				_ = s.AddEdge(ctx, dNode.ID, epNode.ID, RelCausedBy, 1.0)
				for _, topic := range epSum.SupersedesTopics {
					rep.DecisionsSuperseded += s.supersedeMatchingDecisions(ctx, dNode.ID, topic)
				}
			}
		}
	}

	if embedder != nil && strings.TrimSpace(embedModel) != "" {
		embedded := s.embedMissingNodes(ctx, embedder, strings.TrimSpace(embedModel))
		rep.NodesEmbedded = embedded
	}
	return rep, nil
}

func (s *Store) supersedeMatchingDecisions(ctx context.Context, newDecisionID, topic string) int {
	t := strings.ToLower(strings.TrimSpace(topic))
	if len(t) < 2 {
		return 0
	}
	s.mu.Lock()
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, title, summary FROM nodes WHERE kind = ? AND status = ? AND id != ?`,
		string(KindDecision), string(StatusActive), newDecisionID,
	)
	var matches []string
	if err == nil {
		for rows.Next() {
			var id, title, summary string
			if rows.Scan(&id, &title, &summary) == nil {
				combined := strings.ToLower(title + " " + summary)
				if strings.Contains(combined, t) {
					matches = append(matches, id)
				}
			}
		}
		_ = rows.Close()
	}
	s.mu.Unlock()

	count := 0
	for _, oldID := range matches {
		if err := s.SupersedeNode(ctx, newDecisionID, oldID); err == nil {
			count++
		}
	}
	return count
}

func (s *Store) collectGroupEntities(ctx context.Context, group []Node) []EntityRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]struct{}{}
	var out []EntityRef
	for _, n := range group {
		rows, err := s.db.QueryContext(ctx, `SELECT entity, kind FROM node_entities WHERE node_id = ?`, n.ID)
		if err != nil {
			continue
		}
		for rows.Next() {
			var ref EntityRef
			if rows.Scan(&ref.Entity, &ref.Kind) == nil {
				if _, dup := seen[ref.Entity]; !dup {
					seen[ref.Entity] = struct{}{}
					out = append(out, ref)
				}
			}
		}
		_ = rows.Close()
		if len(out) >= 24 {
			break
		}
	}
	return out
}

func (s *Store) embedMissingNodes(ctx context.Context, embedder Embedder, model string) int {
	s.mu.Lock()
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, title, summary, content FROM nodes
		 WHERE status = ? AND (embedding IS NULL OR length(embedding) = 0 OR embed_model != ?)
		 ORDER BY level DESC, seq DESC
		 LIMIT ?`,
		string(StatusActive), model, maxEmbedPassNodes,
	)
	type target struct {
		id   string
		text string
	}
	var targets []target
	if err == nil {
		for rows.Next() {
			var id, title, summary, content string
			if rows.Scan(&id, &title, &summary, &content) == nil {
				txt := strings.TrimSpace(title + "\n" + summary)
				if txt == "" {
					txt = strings.TrimSpace(content)
				} else if content != "" && len(txt) < 800 {
					txt += "\n" + clipRunes(content, 1200)
				}
				if txt != "" {
					targets = append(targets, target{id: id, text: txt})
				}
			}
		}
		_ = rows.Close()
	}
	s.mu.Unlock()

	if len(targets) == 0 {
		return 0
	}

	embedded := 0
	for start := 0; start < len(targets); start += embedBatchSize {
		if ctx.Err() != nil {
			break
		}
		end := start + embedBatchSize
		if end > len(targets) {
			end = len(targets)
		}
		batch := targets[start:end]
		inputs := make([]string, len(batch))
		for i, t := range batch {
			inputs[i] = t.text
		}
		vecs, err := embedder.Embed(ctx, model, inputs)
		if err != nil || len(vecs) != len(batch) {
			return embedded
		}
		for i, vec := range vecs {
			if len(vec) == 0 {
				continue
			}
			if err := s.UpdateNodeEmbedding(ctx, batch[i].id, model, vec); err == nil {
				embedded++
			}
		}
	}
	return embedded
}

func renderGroupForSummary(group []Node) string {
	var b strings.Builder
	for _, n := range group {
		line := fmt.Sprintf("[%s|%s] %s\n", n.ID, n.Kind, clipRunes(strings.TrimSpace(n.Content), 1200))
		if b.Len()+len(line) > maxTranscriptChars {
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

func deterministicEpisodeSummary(group []Node) EpisodeSummary {
	var title string
	var files []string
	fileSeen := map[string]bool{}
	var snippets []string
	var tags []string

	for _, n := range group {
		if title == "" && strings.HasPrefix(n.Content, "user: ") {
			title = clipText(strings.TrimPrefix(n.Content, "user: "), 90)
		}
		if n.EntityPath != "" {
			base := filepath.Base(n.EntityPath)
			if !fileSeen[base] {
				fileSeen[base] = true
				files = append(files, base)
			}
		}
		if len(snippets) < 4 {
			snippets = append(snippets, clipText(n.Title, 90))
		}
	}
	if title == "" {
		title = clipText(group[0].Title, 90)
	}
	var sum strings.Builder
	sum.WriteString(title)
	if len(files) > 0 {
		sum.WriteString(" | files: ")
		sum.WriteString(strings.Join(files, ", "))
		tags = append(tags, files...)
	}
	if len(snippets) > 0 {
		sum.WriteString(" | steps: ")
		sum.WriteString(strings.Join(snippets, "; "))
	}
	return EpisodeSummary{
		Title:   title,
		Summary: sum.String(),
		Tags:    tags,
	}
}

// Worker runs deferred semantic consolidation and embedding passes in a single
// serialized background goroutine, pausing whenever the main model is actively
// streaming so local single-GPU inference does not contend.
type Worker struct {
	store   *Store
	resolve func() (Summarizer, Embedder, string)

	triggerCh chan struct{}
	stopCh    chan struct{}
	doneCh    chan struct{}

	mu     sync.Mutex
	cond   *sync.Cond
	paused int
	closed bool
}

// NewWorker starts a background consolidation worker bound to store with fixed
// summarizer and embedder settings.
func NewWorker(store *Store, summarizer Summarizer, embedder Embedder, embedModel string) *Worker {
	fixedModel := strings.TrimSpace(embedModel)
	return NewDynamicWorker(store, func() (Summarizer, Embedder, string) {
		return summarizer, embedder, fixedModel
	})
}

// NewDynamicWorker starts a background consolidation worker that resolves the
// live summarizer, embedder, and embedding model on each consolidation pass.
func NewDynamicWorker(store *Store, resolve func() (Summarizer, Embedder, string)) *Worker {
	w := &Worker{
		store:     store,
		resolve:   resolve,
		triggerCh: make(chan struct{}, 1),
		stopCh:    make(chan struct{}),
		doneCh:    make(chan struct{}),
	}
	w.cond = sync.NewCond(&w.mu)
	go w.loop()
	return w
}

func (w *Worker) currentDeps() (Summarizer, Embedder, string) {
	if w == nil || w.resolve == nil {
		return nil, nil, ""
	}
	sum, emb, model := w.resolve()
	return sum, emb, strings.TrimSpace(model)
}

// Pause increments the pause counter so the background worker waits before
// starting a new sidecar/embedder pass while the main model is active.
func (w *Worker) Pause() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.paused++
	w.mu.Unlock()
}

// Resume decrements the pause counter and wakes the worker if unpaused.
func (w *Worker) Resume() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.paused > 0 {
		w.paused--
	}
	if w.paused == 0 {
		w.cond.Broadcast()
	}
	w.mu.Unlock()
}

// Trigger requests an asynchronous consolidation pass (coalesced).
func (w *Worker) Trigger() {
	if w == nil {
		return
	}
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed {
		return
	}
	select {
	case w.triggerCh <- struct{}{}:
	default:
	}
}

// RunNow executes one consolidation pass synchronously on the caller's context.
func (w *Worker) RunNow(ctx context.Context, force bool) (ConsolidationReport, error) {
	if w == nil || w.store == nil {
		return ConsolidationReport{}, nil
	}
	sum, emb, model := w.currentDeps()
	return w.store.Consolidate(ctx, sum, emb, model, force)
}

// Close stops the worker goroutine and waits for it to exit.
func (w *Worker) Close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	w.paused = 0
	close(w.stopCh)
	w.cond.Broadcast()
	w.mu.Unlock()
	<-w.doneCh
}

func (w *Worker) waitUntilUnpaused() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for w.paused > 0 && !w.closed {
		w.cond.Wait()
	}
	return !w.closed
}

func (w *Worker) loop() {
	defer close(w.doneCh)
	for {
		select {
		case <-w.stopCh:
			return
		case <-w.triggerCh:
			if !w.waitUntilUnpaused() {
				return
			}
			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				select {
				case <-w.stopCh:
					cancel()
				case <-ctx.Done():
				}
			}()
			sum, emb, model := w.currentDeps()
			_, _ = w.store.Consolidate(ctx, sum, emb, model, false)
			cancel()
		}
	}
}
