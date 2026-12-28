package vmem

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Store persists a session-scoped paged context graph in SQLite with FTS5
// lexical indexing, typed causal/structural edges, and normalized float32
// vector blobs.
type Store struct {
	db     *sql.DB
	dbPath string
	mu     sync.Mutex
}

// Open opens or initializes a SQLite context graph database at dbPath.
// Pass ":memory:" for an ephemeral in-memory store.
func Open(dbPath string) (*Store, error) {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" {
		return nil, fmt.Errorf("vmem: db path is required")
	}

	isMemory := trimmed == ":memory:"
	var dsn string
	if isMemory {
		dsn = "file::memory:?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	} else {
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			return nil, fmt.Errorf("vmem: resolve db path: %w", err)
		}
		trimmed = abs
		if err := os.MkdirAll(filepath.Dir(trimmed), 0o755); err != nil {
			return nil, fmt.Errorf("vmem: create db directory: %w", err)
		}
		u := url.URL{
			Scheme: "file",
			Path:   filepath.ToSlash(trimmed),
			RawQuery: "_pragma=journal_mode(WAL)" +
				"&_pragma=synchronous(NORMAL)" +
				"&_pragma=busy_timeout(5000)" +
				"&_pragma=foreign_keys(1)",
		}
		dsn = u.String()
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("vmem: open sqlite: %w", err)
	}
	// Single connection prevents :memory: from splitting across pools and
	// serializes writes cleanly without SQLITE_BUSY under WAL.
	db.SetMaxOpenConns(1)

	s := &Store{db: db, dbPath: trimmed}
	if err := s.initSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) initSchema() error {
	const schema = `
CREATE TABLE IF NOT EXISTS meta(
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS nodes(
    id TEXT PRIMARY KEY,
    seq INTEGER NOT NULL,
    level INTEGER NOT NULL,
    kind TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active',
    title TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    content TEXT NOT NULL DEFAULT '',
    tags TEXT NOT NULL DEFAULT '',
    entity_path TEXT NOT NULL DEFAULT '',
    content_hash TEXT NOT NULL DEFAULT '',
    token_est INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    embed_model TEXT NOT NULL DEFAULT '',
    embed_dim INTEGER NOT NULL DEFAULT 0,
    embedding BLOB
);
CREATE TABLE IF NOT EXISTS edges(
    src TEXT NOT NULL,
    dst TEXT NOT NULL,
    rel TEXT NOT NULL,
    weight REAL NOT NULL DEFAULT 1.0,
    created_at INTEGER NOT NULL,
    PRIMARY KEY(src, dst, rel)
);
CREATE TABLE IF NOT EXISTS node_entities(
    node_id TEXT NOT NULL,
    entity TEXT NOT NULL,
    kind TEXT NOT NULL,
    PRIMARY KEY(node_id, entity)
);
CREATE INDEX IF NOT EXISTS idx_nodes_level_status ON nodes(level, status, seq);
CREATE INDEX IF NOT EXISTS idx_nodes_entity_path ON nodes(entity_path, status);
CREATE INDEX IF NOT EXISTS idx_edges_src ON edges(src, rel);
CREATE INDEX IF NOT EXISTS idx_edges_dst ON edges(dst, rel);
CREATE INDEX IF NOT EXISTS idx_node_entities_entity ON node_entities(entity);
CREATE VIRTUAL TABLE IF NOT EXISTS nodes_fts USING fts5(
    node_id UNINDEXED,
    title,
    summary,
    content,
    tags,
    entities,
    tokenize='unicode61 tokenchars ''_./-'''
);`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("vmem: init schema: %w", err)
	}
	return nil
}

// Close closes the underlying SQLite handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Path returns the configured database path (or ":memory:").
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.dbPath
}

// SetMeta upserts a metadata key/value pair.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		key, value,
	)
	return err
}

// GetMeta retrieves a metadata value, returning "" if absent.
func (s *Store) GetMeta(ctx context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return val, err
}

// AddNode inserts a node, its entity references, its FTS5 index row, and a
// FOLLOWS edge from the preceding node at the same level.
func (s *Store) AddNode(ctx context.Context, n Node, entities []EntityRef) (Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if n.Status == "" {
		n.Status = StatusActive
	}
	if n.Kind == "" {
		n.Kind = KindTurn
	}
	if n.CreatedAt == 0 {
		n.CreatedAt = time.Now().UTC().Unix()
	}
	if n.EntityPath != "" {
		n.EntityPath = filepath.Clean(n.EntityPath)
	}
	if n.TokenEst == 0 {
		n.TokenEst = estimateTokenCount(n.Title + "\n" + n.Summary + "\n" + n.Content)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Node{}, fmt.Errorf("vmem: begin add node: %w", err)
	}

	var maxSeq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM nodes`).Scan(&maxSeq); err != nil {
		_ = tx.Rollback()
		return Node{}, fmt.Errorf("vmem: query max seq: %w", err)
	}
	if n.Seq <= 0 {
		n.Seq = maxSeq + 1
	}
	if strings.TrimSpace(n.ID) == "" {
		n.ID = autoNodeID(n.Kind, n.Seq)
	}

	// Find previous node at the same level so we can link FOLLOWS.
	var prevID string
	_ = tx.QueryRowContext(ctx,
		`SELECT id FROM nodes WHERE level = ? AND id != ? ORDER BY seq DESC LIMIT 1`,
		n.Level, n.ID,
	).Scan(&prevID)

	tagsJSON, _ := json.Marshal(normalizeStringSlice(n.Tags))

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO nodes(id, seq, level, kind, status, title, summary, content, tags, entity_path, content_hash, token_est, created_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.ID, n.Seq, n.Level, string(n.Kind), string(n.Status), n.Title, n.Summary, n.Content,
		string(tagsJSON), n.EntityPath, n.ContentHash, n.TokenEst, n.CreatedAt,
	); err != nil {
		_ = tx.Rollback()
		return Node{}, fmt.Errorf("vmem: insert node: %w", err)
	}

	entityList := normalizeEntities(entities, n.EntityPath)
	entityNames := make([]string, 0, len(entityList))
	for _, ref := range entityList {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO node_entities(node_id, entity, kind) VALUES(?, ?, ?)`,
			n.ID, ref.Entity, ref.Kind,
		); err != nil {
			_ = tx.Rollback()
			return Node{}, fmt.Errorf("vmem: insert entity: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO edges(src, dst, rel, weight, created_at) VALUES(?, ?, ?, 1.0, ?)`,
			n.ID, "entity:"+ref.Entity, string(RelTouchesEntity), n.CreatedAt,
		); err != nil {
			_ = tx.Rollback()
			return Node{}, fmt.Errorf("vmem: insert entity edge: %w", err)
		}
		entityNames = append(entityNames, ref.Entity)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO nodes_fts(node_id, title, summary, content, tags, entities) VALUES(?, ?, ?, ?, ?, ?)`,
		n.ID, n.Title, n.Summary, n.Content, strings.Join(normalizeStringSlice(n.Tags), " "), strings.Join(entityNames, " "),
	); err != nil {
		_ = tx.Rollback()
		return Node{}, fmt.Errorf("vmem: insert fts: %w", err)
	}

	if prevID != "" {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO edges(src, dst, rel, weight, created_at) VALUES(?, ?, ?, 1.0, ?)`,
			n.ID, prevID, string(RelFollows), n.CreatedAt,
		); err != nil {
			_ = tx.Rollback()
			return Node{}, fmt.Errorf("vmem: insert follows edge: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return Node{}, fmt.Errorf("vmem: commit add node: %w", err)
	}
	return n, nil
}

// AddEdge adds a directed typed edge between two nodes (idempotent).
func (s *Store) AddEdge(ctx context.Context, src, dst string, rel EdgeRel, weight float64) error {
	if strings.TrimSpace(src) == "" || strings.TrimSpace(dst) == "" || rel == "" {
		return nil
	}
	if weight <= 0 {
		weight = 1.0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO edges(src, dst, rel, weight, created_at) VALUES(?, ?, ?, ?, ?)`,
		src, dst, string(rel), weight, time.Now().UTC().Unix(),
	)
	return err
}

// UpdateNodeEmbedding stores a normalized float32 vector BLOB on node id.
func (s *Store) UpdateNodeEmbedding(ctx context.Context, id, model string, vec []float64) error {
	blob := encodeNormalizedFloat32(vec)
	if len(blob) == 0 || strings.TrimSpace(model) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx,
		`UPDATE nodes SET embed_model = ?, embed_dim = ?, embedding = ? WHERE id = ?`,
		strings.TrimSpace(model), len(vec), blob, id,
	)
	return err
}

// SupersedeByEntity marks active nodes referencing entityPath (filtered by
// optional kinds) as superseded by supersedingID, adding SUPERSEDES edges.
func (s *Store) SupersedeByEntity(ctx context.Context, entityPath, supersedingID string, kinds ...NodeKind) (int, error) {
	cleanPath := filepath.Clean(strings.TrimSpace(entityPath))
	if cleanPath == "" || cleanPath == "." {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	query := `SELECT id FROM nodes WHERE entity_path = ? AND status = ? AND id != ?`
	args := []any{cleanPath, string(StatusActive), supersedingID}
	if len(kinds) > 0 {
		placeholders := make([]string, 0, len(kinds))
		for _, k := range kinds {
			placeholders = append(placeholders, "?")
			args = append(args, string(k))
		}
		query += ` AND kind IN (` + strings.Join(placeholders, ",") + `)`
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	var oldIDs []string
	for rows.Next() {
		var oldID string
		if err := rows.Scan(&oldID); err == nil && oldID != "" {
			oldIDs = append(oldIDs, oldID)
		}
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(oldIDs) == 0 {
		return 0, nil
	}

	now := time.Now().UTC().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, oldID := range oldIDs {
		res, err := tx.ExecContext(ctx, `UPDATE nodes SET status = ? WHERE id = ? AND status = ?`,
			string(StatusSuperseded), oldID, string(StatusActive))
		if err != nil {
			_ = tx.Rollback()
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			count++
		}
		if strings.TrimSpace(supersedingID) != "" {
			if _, err := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO edges(src, dst, rel, weight, created_at) VALUES(?, ?, ?, 1.0, ?)`,
				supersedingID, oldID, string(RelSupersedes), now,
			); err != nil {
				_ = tx.Rollback()
				return 0, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

// SupersedeNode marks oldID as superseded by newID and links a SUPERSEDES edge.
func (s *Store) SupersedeNode(ctx context.Context, newID, oldID string) error {
	if strings.TrimSpace(oldID) == "" || newID == oldID {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE nodes SET status = ? WHERE id = ?`, string(StatusSuperseded), oldID); err != nil {
		_ = tx.Rollback()
		return err
	}
	if strings.TrimSpace(newID) != "" {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO edges(src, dst, rel, weight, created_at) VALUES(?, ?, ?, 1.0, ?)`,
			newID, oldID, string(RelSupersedes), time.Now().UTC().Unix(),
		); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// MarkStale transitions a node's status to stale (e.g., when a file snapshot
// no longer matches disk).
func (s *Store) MarkStale(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `UPDATE nodes SET status = ? WHERE id = ? AND status = ?`,
		string(StatusStale), id, string(StatusActive))
	return err
}

// MarkPathStale marks active file-snapshot nodes matching entityPath as stale
// immediately after an edit or write so recall never serves pre-edit content.
func (s *Store) MarkPathStale(ctx context.Context, entityPath string) error {
	trimmed := strings.TrimSpace(entityPath)
	if trimmed == "" {
		return nil
	}
	clean := filepath.Clean(trimmed)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx,
		`UPDATE nodes SET status = ? WHERE entity_path = ? AND status = ? AND content_hash != ''`,
		string(StatusStale), clean, string(StatusActive))
	return err
}

// GetNode fetches one node along with its incident edges and entity refs.
func (s *Store) GetNode(ctx context.Context, id string) (Node, []Edge, []EntityRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getNodeLocked(ctx, id)
}

func (s *Store) getNodeLocked(ctx context.Context, id string) (Node, []Edge, []EntityRef, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, seq, level, kind, status, title, summary, content, tags, entity_path, content_hash, token_est, created_at, embed_model, embed_dim, length(COALESCE(embedding, x''))
		 FROM nodes WHERE id = ?`, id)
	n, err := scanNodeRow(row)
	if err != nil {
		return Node{}, nil, nil, err
	}

	edgeRows, err := s.db.QueryContext(ctx,
		`SELECT src, dst, rel, weight, created_at FROM edges WHERE src = ? OR dst = ? ORDER BY created_at ASC`,
		id, id)
	if err != nil {
		return Node{}, nil, nil, err
	}
	var edges []Edge
	for edgeRows.Next() {
		var e Edge
		var rel string
		if err := edgeRows.Scan(&e.Src, &e.Dst, &rel, &e.Weight, &e.CreatedAt); err == nil {
			e.Rel = EdgeRel(rel)
			edges = append(edges, e)
		}
	}
	_ = edgeRows.Close()

	entRows, err := s.db.QueryContext(ctx,
		`SELECT entity, kind FROM node_entities WHERE node_id = ? ORDER BY entity ASC`, id)
	if err != nil {
		return Node{}, nil, nil, err
	}
	var entities []EntityRef
	for entRows.Next() {
		var ref EntityRef
		if err := entRows.Scan(&ref.Entity, &ref.Kind); err == nil {
			entities = append(entities, ref)
		}
	}
	_ = entRows.Close()

	return n, edges, entities, nil
}

// Neighbors returns nodes reachable within depth hops (clamped 1..2) from id.
func (s *Store) Neighbors(ctx context.Context, id string, depth int) ([]Node, []Edge, error) {
	if depth < 1 {
		depth = 1
	}
	if depth > 2 {
		depth = 2
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.neighborsLocked(ctx, id, depth)
}

func (s *Store) neighborsLocked(ctx context.Context, id string, depth int) ([]Node, []Edge, error) {
	visited := map[string]bool{id: true}
	frontier := []string{id}
	edgeSeen := map[string]bool{}
	var collectedEdges []Edge
	var neighborIDs []string

	for hop := 0; hop < depth && len(frontier) > 0; hop++ {
		var nextFrontier []string
		for _, cur := range frontier {
			rows, err := s.db.QueryContext(ctx,
				`SELECT src, dst, rel, weight, created_at FROM edges WHERE src = ? OR dst = ?`, cur, cur)
			if err != nil {
				return nil, nil, err
			}
			for rows.Next() {
				var e Edge
				var rel string
				if err := rows.Scan(&e.Src, &e.Dst, &rel, &e.Weight, &e.CreatedAt); err != nil {
					continue
				}
				e.Rel = EdgeRel(rel)
				if strings.HasPrefix(e.Dst, "entity:") {
					continue
				}
				ek := e.Src + "->" + e.Dst + ":" + string(e.Rel)
				if !edgeSeen[ek] {
					edgeSeen[ek] = true
					collectedEdges = append(collectedEdges, e)
				}
				other := e.Dst
				if other == cur {
					other = e.Src
				}
				if !visited[other] {
					visited[other] = true
					neighborIDs = append(neighborIDs, other)
					nextFrontier = append(nextFrontier, other)
				}
			}
			_ = rows.Close()
		}
		frontier = nextFrontier
	}

	nodes := make([]Node, 0, len(neighborIDs))
	for _, nid := range neighborIDs {
		row := s.db.QueryRowContext(ctx,
			`SELECT id, seq, level, kind, status, title, summary, content, tags, entity_path, content_hash, token_est, created_at, embed_model, embed_dim, length(COALESCE(embedding, x''))
			 FROM nodes WHERE id = ?`, nid)
		if n, err := scanNodeRow(row); err == nil {
			nodes = append(nodes, n)
		}
	}
	return nodes, collectedEdges, nil
}

// ExpandNode retrieves node id, its SUMMARIZES child pages (chronological),
// and direct incident edges, validating disk sha256 freshness if requested.
func (s *Store) ExpandNode(ctx context.Context, id string, checkDiskFreshness bool) (Node, []Node, []Edge, string, error) {
	s.mu.Lock()
	node, edges, _, err := s.getNodeLocked(ctx, id)
	if err != nil {
		s.mu.Unlock()
		return Node{}, nil, nil, "", err
	}

	childRows, err := s.db.QueryContext(ctx,
		`SELECT n.id, n.seq, n.level, n.kind, n.status, n.title, n.summary, n.content, n.tags, n.entity_path, n.content_hash, n.token_est, n.created_at, n.embed_model, n.embed_dim, length(COALESCE(n.embedding, x''))
		 FROM edges e
		 JOIN nodes n ON n.id = e.dst
		 WHERE e.src = ? AND e.rel = ?
		 ORDER BY n.seq ASC`,
		id, string(RelSummarizes),
	)
	var children []Node
	if err == nil {
		for childRows.Next() {
			if c, err := scanNodeRow(childRows); err == nil {
				children = append(children, c)
			}
		}
		_ = childRows.Close()
	}
	s.mu.Unlock()

	var freshnessNote string
	if checkDiskFreshness && node.EntityPath != "" && node.ContentHash != "" {
		currentHash, ok := HashFile(node.EntityPath)
		if !ok || currentHash != node.ContentHash {
			_ = s.MarkStale(ctx, node.ID)
			node.Status = StatusStale
			freshnessNote = "[stale on disk: file modified or removed since capture; re-read required]"
		}
	}
	return node, children, edges, freshnessNote, nil
}

// RenderTOC builds a compact page map of active episodes (L1/L2) and active
// decisions suitable for tail prompt injection without invalidating KV cache.
func (s *Store) RenderTOC(ctx context.Context, maxEpisodes, maxDecisions int) (string, []TOCEntry, error) {
	if maxEpisodes <= 0 {
		maxEpisodes = 8
	}
	if maxDecisions <= 0 {
		maxDecisions = 6
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var entries []TOCEntry

	epRows, err := s.db.QueryContext(ctx,
		`SELECT id, kind, title, status FROM nodes
		 WHERE level >= 1 AND kind IN (?, ?) AND status = ?
		 ORDER BY seq DESC LIMIT ?`,
		string(KindEpisode), string(KindMilestone), string(StatusActive), maxEpisodes,
	)
	if err != nil {
		return "", nil, err
	}
	var epList []TOCEntry
	for epRows.Next() {
		var e TOCEntry
		var kind, status string
		if err := epRows.Scan(&e.ID, &kind, &e.Title, &status); err == nil {
			e.Kind = NodeKind(kind)
			e.Status = NodeStatus(status)
			epList = append(epList, e)
		}
	}
	_ = epRows.Close()
	// Reverse episodes into chronological order for readability.
	for i, j := 0, len(epList)-1; i < j; i, j = i+1, j-1 {
		epList[i], epList[j] = epList[j], epList[i]
	}

	decRows, err := s.db.QueryContext(ctx,
		`SELECT id, kind, title, status FROM nodes
		 WHERE level >= 1 AND kind = ? AND status = ?
		 ORDER BY seq DESC LIMIT ?`,
		string(KindDecision), string(StatusActive), maxDecisions,
	)
	if err != nil {
		return "", nil, err
	}
	var decList []TOCEntry
	for decRows.Next() {
		var e TOCEntry
		var kind, status string
		if err := decRows.Scan(&e.ID, &kind, &e.Title, &status); err == nil {
			e.Kind = NodeKind(kind)
			e.Status = NodeStatus(status)
			decList = append(decList, e)
		}
	}
	_ = decRows.Close()
	for i, j := 0, len(decList)-1; i < j; i, j = i+1, j-1 {
		decList[i], decList[j] = decList[j], decList[i]
	}

	attachEntities := func(list []TOCEntry) {
		for idx := range list {
			r, err := s.db.QueryContext(ctx,
				`SELECT entity FROM node_entities WHERE node_id = ? AND kind = 'file' ORDER BY entity ASC LIMIT 3`,
				list[idx].ID,
			)
			if err != nil {
				continue
			}
			for r.Next() {
				var ent string
				if err := r.Scan(&ent); err == nil {
					list[idx].Entities = append(list[idx].Entities, filepath.Base(ent))
				}
			}
			_ = r.Close()
		}
	}
	attachEntities(epList)
	attachEntities(decList)

	entries = append(entries, epList...)
	entries = append(entries, decList...)
	if len(entries) == 0 {
		return "", nil, nil
	}

	var b strings.Builder
	b.WriteString("[Paged Memory Map — use ContextSearch / ContextExpand(id) for details]\n")
	if len(epList) > 0 {
		b.WriteString("Episodes:\n")
		for _, ep := range epList {
			b.WriteString("- [")
			b.WriteString(ep.ID)
			b.WriteString("] ")
			b.WriteString(clipText(ep.Title, 90))
			if len(ep.Entities) > 0 {
				b.WriteString(" (files: ")
				b.WriteString(strings.Join(ep.Entities, ", "))
				b.WriteString(")")
			}
			b.WriteString("\n")
		}
	}
	if len(decList) > 0 {
		b.WriteString("Active decisions:\n")
		for _, d := range decList {
			b.WriteString("- [")
			b.WriteString(d.ID)
			b.WriteString("] ")
			b.WriteString(clipText(d.Title, 110))
			b.WriteString("\n")
		}
	}
	return strings.TrimSpace(b.String()), entries, nil
}

// HasConsolidated reports whether the store holds at least one active
// consolidated node (level >= 1).
func (s *Store) HasConsolidated(ctx context.Context) bool {
	if s == nil || s.db == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM nodes WHERE level >= 1 AND status = ? LIMIT 1`,
		string(StatusActive),
	).Scan(&one)
	return err == nil
}

// Stats returns node, edge, embedding, and DB size counts.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	st := Stats{DBPath: s.dbPath}
	if s.dbPath != "" && s.dbPath != ":memory:" {
		if info, err := os.Stat(s.dbPath); err == nil {
			st.DBSizeKiB = float64(info.Size()) / 1024.0
		}
	}
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM nodes WHERE level = 0`).Scan(&st.NodesL0)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM nodes WHERE level = 1`).Scan(&st.NodesL1)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM nodes WHERE level >= 2`).Scan(&st.NodesL2)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM nodes WHERE status = ?`, string(StatusActive)).Scan(&st.ActiveNodes)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM nodes WHERE status = ?`, string(StatusSuperseded)).Scan(&st.SupersededNodes)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM nodes WHERE status = ?`, string(StatusStale)).Scan(&st.StaleNodes)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM edges`).Scan(&st.Edges)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM nodes WHERE embedding IS NOT NULL AND length(embedding) > 0`).Scan(&st.EmbeddedNodes)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM nodes WHERE status = ? AND (embedding IS NULL OR length(embedding) = 0)`, string(StatusActive)).Scan(&st.PendingEmbeds)
	_ = s.db.QueryRowContext(ctx, `SELECT embed_model, embed_dim FROM nodes WHERE embedding IS NOT NULL AND length(embedding) > 0 ORDER BY seq DESC LIMIT 1`).Scan(&st.EmbedModel, &st.EmbedDim)
	return st, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanNodeRow(r rowScanner) (Node, error) {
	var n Node
	var kind, status, rawTags string
	var embedBytes int
	if err := r.Scan(
		&n.ID, &n.Seq, &n.Level, &kind, &status,
		&n.Title, &n.Summary, &n.Content, &rawTags,
		&n.EntityPath, &n.ContentHash, &n.TokenEst, &n.CreatedAt,
		&n.EmbedModel, &n.EmbedDim, &embedBytes,
	); err != nil {
		return Node{}, err
	}
	n.Kind = NodeKind(kind)
	n.Status = NodeStatus(status)
	n.HasEmbedding = embedBytes > 0
	if strings.TrimSpace(rawTags) != "" {
		_ = json.Unmarshal([]byte(rawTags), &n.Tags)
	}
	return n, nil
}

func autoNodeID(kind NodeKind, seq int64) string {
	switch kind {
	case KindEpisode:
		return fmt.Sprintf("EP-%04d", seq)
	case KindDecision:
		return fmt.Sprintf("D-%04d", seq)
	case KindMilestone:
		return fmt.Sprintf("M-%04d", seq)
	default:
		return fmt.Sprintf("N-%04d", seq)
	}
}

func encodeNormalizedFloat32(vec []float64) []byte {
	f32 := normalizeToFloat32(vec)
	if len(f32) == 0 {
		return nil
	}
	buf := make([]byte, len(f32)*4)
	for i, v := range f32 {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	return buf
}

func normalizeToFloat32(vec []float64) []float32 {
	if len(vec) == 0 {
		return nil
	}
	var normSq float64
	for _, v := range vec {
		normSq += v * v
	}
	if normSq == 0 || math.IsNaN(normSq) || math.IsInf(normSq, 0) {
		return nil
	}
	invNorm := 1.0 / math.Sqrt(normSq)
	out := make([]float32, len(vec))
	for i, v := range vec {
		out[i] = float32(v * invNorm)
	}
	return out
}

func dotFloat32Blob(queryNorm []float32, blob []byte) float64 {
	if len(queryNorm) == 0 || len(blob) != len(queryNorm)*4 {
		return 0
	}
	var sum float64
	for i, q := range queryNorm {
		bits := binary.LittleEndian.Uint32(blob[i*4:])
		v := math.Float32frombits(bits)
		sum += float64(q) * float64(v)
	}
	return sum
}

func normalizeStringSlice(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out
}

func normalizeEntities(entities []EntityRef, entityPath string) []EntityRef {
	seen := make(map[string]struct{}, len(entities)+1)
	out := make([]EntityRef, 0, len(entities)+1)
	if strings.TrimSpace(entityPath) != "" {
		clean := filepath.Clean(strings.TrimSpace(entityPath))
		seen[clean] = struct{}{}
		out = append(out, EntityRef{Entity: clean, Kind: "file"})
	}
	for _, e := range entities {
		ent := strings.TrimSpace(e.Entity)
		if ent == "" {
			continue
		}
		if e.Kind == "file" {
			ent = filepath.Clean(ent)
		}
		if _, ok := seen[ent]; ok {
			continue
		}
		seen[ent] = struct{}{}
		kind := strings.TrimSpace(e.Kind)
		if kind == "" {
			kind = "symbol"
		}
		out = append(out, EntityRef{Entity: ent, Kind: kind})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Entity < out[j].Entity })
	return out
}

func estimateTokenCount(text string) int {
	if text == "" {
		return 0
	}
	return (len(text) + 3) / 4
}

func clipText(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}
