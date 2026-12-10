package vmem

import (
	"context"
	"strings"
)

// Mode selects the experimental context engine behavior for a session.
type Mode string

const (
	ModeOff    Mode = "classic"
	ModePull   Mode = "pull"
	ModeHybrid Mode = "hybrid"
)

// ParseMode parses CLI/env/slash values into a canonical Mode.
// Recognized values:
//   - "", "classic", "off" -> ModeOff
//   - "paged", "paged-hybrid", "hybrid", "on" -> ModeHybrid
//   - "paged-pull", "pull" -> ModePull
func ParseMode(raw string) (Mode, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "classic", "off":
		return ModeOff, true
	case "paged", "paged-hybrid", "hybrid", "on":
		return ModeHybrid, true
	case "paged-pull", "pull":
		return ModePull, true
	default:
		return ModeOff, false
	}
}

// Active reports whether paged context memory is enabled.
func (m Mode) Active() bool {
	return m == ModePull || m == ModeHybrid
}

// NodeKind classifies the role of a stored context node across memory tiers.
type NodeKind string

const (
	KindTurn         NodeKind = "turn"
	KindToolResult   NodeKind = "tool_result"
	KindFileSnapshot NodeKind = "file_snapshot"
	KindEpisode      NodeKind = "episode"
	KindDecision     NodeKind = "decision"
	KindErrorFix     NodeKind = "error_fix"
	KindMilestone    NodeKind = "milestone"
)

// EdgeRel defines typed causal, structural, and temporal links between nodes.
type EdgeRel string

const (
	RelFollows       EdgeRel = "FOLLOWS"
	RelCausedBy      EdgeRel = "CAUSED_BY"
	RelTouchesEntity EdgeRel = "TOUCHES_ENTITY"
	RelSupersedes    EdgeRel = "SUPERSEDES"
	RelSummarizes    EdgeRel = "SUMMARIZES"
)

// NodeStatus tracks whether a node represents current truth or has been
// invalidated by a newer edit or decision.
type NodeStatus string

const (
	StatusActive     NodeStatus = "active"
	StatusSuperseded NodeStatus = "superseded"
	StatusStale      NodeStatus = "stale"
)

// EntityRef attaches an exact entity (file path, symbol, error code, tool)
// to a node for exact lookup alongside FTS5 and vector search.
type EntityRef struct {
	Entity string `json:"entity"`
	Kind   string `json:"kind"` // file | symbol | error | tool
}

// Node is one fragment or synthesized episode in the paged context graph.
// Level 0 holds raw turns and tool observations; Level 1 holds episodes and
// decisions; Level 2 holds higher-order milestones.
type Node struct {
	ID           string     `json:"id"`
	Seq          int64      `json:"seq"`
	Level        int        `json:"level"`
	Kind         NodeKind   `json:"kind"`
	Status       NodeStatus `json:"status"`
	Title        string     `json:"title"`
	Summary      string     `json:"summary"`
	Content      string     `json:"content"`
	Tags         []string   `json:"tags,omitempty"`
	EntityPath   string     `json:"entity_path,omitempty"`
	ContentHash  string     `json:"content_hash,omitempty"`
	TokenEst     int        `json:"token_est"`
	CreatedAt    int64      `json:"created_at"`
	EmbedModel   string     `json:"embed_model,omitempty"`
	EmbedDim     int        `json:"embed_dim,omitempty"`
	HasEmbedding bool       `json:"has_embedding,omitempty"`
}

// Edge is a directed typed relationship between two nodes.
type Edge struct {
	Src       string  `json:"src"`
	Dst       string  `json:"dst"`
	Rel       EdgeRel `json:"rel"`
	Weight    float64 `json:"weight"`
	CreatedAt int64   `json:"created_at"`
}

// SearchOptions configures hybrid retrieval across exact entities, FTS5,
// dense vectors, and graph neighbors.
type SearchOptions struct {
	Query              string
	Entity             string
	Limit              int
	MinLevel           int
	IncludeRaw         bool
	IncludeStale       bool
	QueryVector        []float64
	EmbedModel         string
	EmbedDim           int
	CheckDiskFreshness bool
}

// SearchHit pairs a retrieved node with its fused ranking score, match sources,
// 1-hop graph neighbors, and an optional disk freshness warning.
type SearchHit struct {
	Node          Node     `json:"node"`
	Score         float64  `json:"score"`
	MatchedBy     []string `json:"matched_by,omitempty"`
	Neighbors     []Node   `json:"neighbors,omitempty"`
	FreshnessNote string   `json:"freshness_note,omitempty"`
}

// SearchResult wraps the ranked hits and how many obsolete/stale candidates
// were filtered out.
type SearchResult struct {
	Hits          []SearchHit `json:"hits"`
	StaleFiltered int         `json:"stale_filtered"`
}

// TOCEntry summarizes one active episode or decision for the compact page map.
type TOCEntry struct {
	ID       string     `json:"id"`
	Kind     NodeKind   `json:"kind"`
	Title    string     `json:"title"`
	Entities []string   `json:"entities,omitempty"`
	Status   NodeStatus `json:"status"`
}

// Stats reports the current structural and embedding state of the graph DB.
type Stats struct {
	DBPath          string  `json:"db_path"`
	DBSizeKiB       float64 `json:"db_size_kib"`
	NodesL0         int     `json:"nodes_l0"`
	NodesL1         int     `json:"nodes_l1"`
	NodesL2         int     `json:"nodes_l2"`
	ActiveNodes     int     `json:"active_nodes"`
	SupersededNodes int     `json:"superseded_nodes"`
	StaleNodes      int     `json:"stale_nodes"`
	Edges           int     `json:"edges"`
	EmbeddedNodes   int     `json:"embedded_nodes"`
	PendingEmbeds   int     `json:"pending_embeds"`
	EmbedModel      string  `json:"embed_model,omitempty"`
	EmbedDim        int     `json:"embed_dim,omitempty"`
}

// Embedder turns a batch of text inputs into embedding vectors.
type Embedder interface {
	Embed(ctx context.Context, model string, inputs []string) ([][]float64, error)
}

// EpisodeSummary holds structured metadata extracted from a sequence of raw
// Level-0 turns and tool calls.
type EpisodeSummary struct {
	Title            string   `json:"title"`
	Summary          string   `json:"summary"`
	Decisions        []string `json:"decisions,omitempty"`
	Tags             []string `json:"tags,omitempty"`
	SupersedesTopics []string `json:"supersedes_topics,omitempty"`
}

// Summarizer synthesizes a structured EpisodeSummary from a bounded transcript
// excerpt. Implementations should be safe to fail; callers fall back to
// deterministic consolidation.
type Summarizer interface {
	SummarizeEpisode(ctx context.Context, transcript string) (EpisodeSummary, error)
}

// ToolCallSummary captures the minimal shape of an assistant tool invocation
// needed for transcript hydration and causal graph linking.
type ToolCallSummary struct {
	Name   string
	Target string
}

// MessageInput is a decoupled transcript message used to hydrate an empty
// store from an existing session history.
type MessageInput struct {
	Role      string
	Content   string
	ToolName  string
	ToolCalls []ToolCallSummary
	Timestamp int64
}
