package vmem

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

const (
	rrfK            = 60
	minVectorCosine = 0.15
)

// sanitizeFTSQuery turns arbitrary user text or code identifiers into a safe
// FTS5 MATCH query expression by quoting every token individually and joining
// with joinOp ("AND" or "OR").
func sanitizeFTSQuery(raw, joinOp string) string {
	tokens := tokenizeFTS(raw)
	if len(tokens) == 0 {
		return ""
	}
	if joinOp != "OR" {
		joinOp = "AND"
	}
	quoted := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		escaped := strings.ReplaceAll(tok, `"`, `""`)
		quoted = append(quoted, `"`+escaped+`"`)
	}
	return strings.Join(quoted, " "+joinOp+" ")
}

func tokenizeFTS(raw string) []string {
	seen := map[string]struct{}{}
	var out []string
	var cur strings.Builder
	flush := func() {
		tok := strings.Trim(cur.String(), "_./-")
		cur.Reset()
		if len(tok) < 2 {
			return
		}
		lower := strings.ToLower(tok)
		if _, dup := seen[lower]; dup {
			return
		}
		seen[lower] = struct{}{}
		out = append(out, tok)
	}
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' || r == '/' || r == '-' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	if len(out) > 16 {
		out = out[:16]
	}
	return out
}

// Search performs hybrid retrieval across exact entities, FTS5 BM25, and
// optional dense embeddings, filtering superseded/stale nodes and expanding
// 1-hop graph neighbors.
func (s *Store) Search(ctx context.Context, opts SearchOptions) (SearchResult, error) {
	if s == nil || s.db == nil {
		return SearchResult{}, nil
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	candidateCap := limit * 6
	if candidateCap < 24 {
		candidateCap = 24
	}

	s.mu.Lock()
	entityRank, ftsRank, vecRank, nodesByID, maxSeq, err := s.gatherSearchCandidatesLocked(ctx, opts, candidateCap)
	s.mu.Unlock()
	if err != nil {
		return SearchResult{}, err
	}
	if len(nodesByID) == 0 {
		return SearchResult{}, nil
	}

	type fusedEntry struct {
		id        string
		score     float64
		matchedBy []string
		node      Node
	}

	scores := map[string]float64{}
	sources := map[string]map[string]bool{}
	addRank := func(ids []string, label string, weight float64) {
		for idx, id := range ids {
			scores[id] += weight / float64(rrfK+idx+1)
			if sources[id] == nil {
				sources[id] = map[string]bool{}
			}
			sources[id][label] = true
		}
	}

	addRank(entityRank, "entity", 1.5)
	addRank(ftsRank, "fts", 1.0)
	addRank(vecRank, "vector", 1.1)

	staleFiltered := 0
	var activePool []fusedEntry
	for id := range scores {
		n, ok := nodesByID[id]
		if !ok {
			continue
		}
		if opts.MinLevel > 0 && n.Level < opts.MinLevel {
			continue
		}
		if !opts.IncludeStale && n.Status != StatusActive {
			staleFiltered++
			continue
		}
		sc := scores[id]
		if n.Level >= 1 {
			sc *= 1.15
		}
		if maxSeq > 0 {
			sc += 0.002 * (float64(n.Seq) / float64(maxSeq))
		}
		var mb []string
		for _, k := range []string{"entity", "fts", "vector"} {
			if sources[id][k] {
				mb = append(mb, k)
			}
		}
		activePool = append(activePool, fusedEntry{
			id:        id,
			score:     sc,
			matchedBy: mb,
			node:      n,
		})
	}

	if len(activePool) == 0 {
		return SearchResult{StaleFiltered: staleFiltered}, nil
	}

	sort.SliceStable(activePool, func(i, j int) bool {
		if activePool[i].score != activePool[j].score {
			return activePool[i].score > activePool[j].score
		}
		return activePool[i].node.Seq > activePool[j].node.Seq
	})

	// Unless raw L0 nodes are explicitly preferred/mixed, order L1+ summaries
	// ahead of L0 raw turns and only backfill with L0 when needed.
	ordered := activePool
	if !opts.IncludeRaw {
		var high, raw []fusedEntry
		for _, entry := range activePool {
			if entry.node.Level >= 1 {
				high = append(high, entry)
			} else {
				raw = append(raw, entry)
			}
		}
		ordered = append(high, raw...)
	}

	var hits []SearchHit
	for _, entry := range ordered {
		if len(hits) >= limit {
			break
		}
		var freshnessNote string
		if opts.CheckDiskFreshness && entry.node.EntityPath != "" && entry.node.ContentHash != "" {
			currentHash, ok := HashFile(entry.node.EntityPath)
			if !ok || currentHash != entry.node.ContentHash {
				_ = s.MarkStale(ctx, entry.node.ID)
				entry.node.Status = StatusStale
				staleFiltered++
				if !opts.IncludeStale {
					continue
				}
				freshnessNote = "[stale on disk: file modified or removed since capture]"
			}
		}
		neighbors := s.activeNeighbors(ctx, entry.node.ID, 2)
		hits = append(hits, SearchHit{
			Node:          entry.node,
			Score:         entry.score,
			MatchedBy:     entry.matchedBy,
			Neighbors:     neighbors,
			FreshnessNote: freshnessNote,
		})
	}

	return SearchResult{
		Hits:          hits,
		StaleFiltered: staleFiltered,
	}, nil
}

func (s *Store) gatherSearchCandidatesLocked(ctx context.Context, opts SearchOptions, capN int) (
	entityRank, ftsRank, vecRank []string,
	nodesByID map[string]Node,
	maxSeq int64,
	err error,
) {
	nodesByID = map[string]Node{}
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM nodes`).Scan(&maxSeq)

	// 1. Exact entity lookup (explicit Entity + tokens from Query).
	entityTerms := collectEntityTerms(opts.Entity, opts.Query)
	entitySeen := map[string]bool{}
	for _, term := range entityTerms {
		cleanTerm := filepath.Clean(term)
		baseTerm := filepath.Base(cleanTerm)
		rows, qErr := s.db.QueryContext(ctx,
			`SELECT n.id, n.seq, n.level, n.kind, n.status, n.title, n.summary, n.content, n.tags, n.entity_path, n.content_hash, n.token_est, n.created_at, n.embed_model, n.embed_dim, length(COALESCE(n.embedding, x''))
			 FROM node_entities ne
			 JOIN nodes n ON n.id = ne.node_id
			 WHERE ne.entity = ? OR ne.entity = ? OR ne.entity LIKE ?
			 ORDER BY n.level DESC, n.seq DESC LIMIT ?`,
			term, cleanTerm, "%/"+baseTerm, capN,
		)
		if qErr != nil {
			continue
		}
		for rows.Next() {
			if n, sErr := scanNodeRow(rows); sErr == nil {
				nodesByID[n.ID] = n
				if !entitySeen[n.ID] {
					entitySeen[n.ID] = true
					entityRank = append(entityRank, n.ID)
				}
			}
		}
		_ = rows.Close()
	}

	// 2. FTS5 BM25 ranking (AND first, then OR backfill).
	ftsSeen := map[string]bool{}
	for _, joinOp := range []string{"AND", "OR"} {
		if len(ftsRank) >= capN {
			break
		}
		q := sanitizeFTSQuery(opts.Query, joinOp)
		if q == "" {
			break
		}
		rows, qErr := s.db.QueryContext(ctx,
			`SELECT n.id, n.seq, n.level, n.kind, n.status, n.title, n.summary, n.content, n.tags, n.entity_path, n.content_hash, n.token_est, n.created_at, n.embed_model, n.embed_dim, length(COALESCE(n.embedding, x''))
			 FROM nodes_fts f
			 JOIN nodes n ON n.id = f.node_id
			 WHERE nodes_fts MATCH ?
			 ORDER BY bm25(nodes_fts) ASC
			 LIMIT ?`,
			q, capN,
		)
		if qErr != nil {
			continue
		}
		for rows.Next() {
			if n, sErr := scanNodeRow(rows); sErr == nil {
				nodesByID[n.ID] = n
				if !ftsSeen[n.ID] {
					ftsSeen[n.ID] = true
					ftsRank = append(ftsRank, n.ID)
				}
			}
		}
		_ = rows.Close()
	}

	// 3. Dense vector cosine scan (only for matching embed_model and embed_dim).
	if len(opts.QueryVector) > 0 && strings.TrimSpace(opts.EmbedModel) != "" {
		dim := opts.EmbedDim
		if dim <= 0 {
			dim = len(opts.QueryVector)
		}
		qNorm := normalizeToFloat32(opts.QueryVector)
		if len(qNorm) > 0 {
			statusClause := ` AND status = 'active'`
			if opts.IncludeStale {
				statusClause = ``
			}
			rows, qErr := s.db.QueryContext(ctx,
				`SELECT id, seq, level, kind, status, title, summary, content, tags, entity_path, content_hash, token_est, created_at, embed_model, embed_dim, embedding
				 FROM nodes
				 WHERE embed_model = ? AND embed_dim = ? AND embedding IS NOT NULL AND length(embedding) > 0`+statusClause,
				strings.TrimSpace(opts.EmbedModel), dim,
			)
			if qErr == nil {
				type vecHit struct {
					node  Node
					score float64
				}
				var scored []vecHit
				for rows.Next() {
					var n Node
					var kind, status, rawTags string
					var blob []byte
					if sErr := rows.Scan(
						&n.ID, &n.Seq, &n.Level, &kind, &status,
						&n.Title, &n.Summary, &n.Content, &rawTags,
						&n.EntityPath, &n.ContentHash, &n.TokenEst, &n.CreatedAt,
						&n.EmbedModel, &n.EmbedDim, &blob,
					); sErr != nil {
						continue
					}
					n.Kind = NodeKind(kind)
					n.Status = NodeStatus(status)
					n.HasEmbedding = len(blob) > 0
					sim := dotFloat32Blob(qNorm, blob)
					if sim >= minVectorCosine {
						scored = append(scored, vecHit{node: n, score: sim})
					}
				}
				_ = rows.Close()
				sort.SliceStable(scored, func(i, j int) bool { return scored[i].score > scored[j].score })
				if len(scored) > capN {
					scored = scored[:capN]
				}
				for _, h := range scored {
					nodesByID[h.node.ID] = h.node
					vecRank = append(vecRank, h.node.ID)
				}
			}
		}
	}

	return entityRank, ftsRank, vecRank, nodesByID, maxSeq, nil
}

func (s *Store) activeNeighbors(ctx context.Context, id string, limit int) []Node {
	if limit <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT n.id, n.seq, n.level, n.kind, n.status, n.title, n.summary, n.content, n.tags, n.entity_path, n.content_hash, n.token_est, n.created_at, n.embed_model, n.embed_dim, length(COALESCE(n.embedding, x''))
		 FROM edges e
		 JOIN nodes n ON (n.id = CASE WHEN e.src = ? THEN e.dst ELSE e.src END)
		 WHERE (e.src = ? OR e.dst = ?)
		   AND e.rel IN (?, ?, ?)
		   AND n.id != ?
		   AND n.status = ?
		 ORDER BY n.level DESC, n.seq DESC
		 LIMIT ?`,
		id, id, id,
		string(RelCausedBy), string(RelSupersedes), string(RelSummarizes),
		id, string(StatusActive), limit,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Node
	for rows.Next() {
		if n, err := scanNodeRow(rows); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func collectEntityTerms(explicitEntity, query string) []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(v string) {
		t := strings.TrimSpace(v)
		if len(t) < 2 {
			return
		}
		if _, dup := seen[t]; dup {
			return
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	if strings.TrimSpace(explicitEntity) != "" {
		add(explicitEntity)
	}
	for _, ref := range ExtractEntities(query, "") {
		add(ref.Entity)
	}
	for _, tok := range tokenizeFTS(query) {
		if strings.ContainsAny(tok, "/._") {
			add(tok)
		}
	}
	return out
}
