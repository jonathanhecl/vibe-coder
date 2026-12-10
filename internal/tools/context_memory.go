package tools

import (
	"context"
	"fmt"
	"strings"
)

// ContextMemoryBackend is the session-scoped paged context graph interface
// consumed by ContextSearchTool and ContextExpandTool.
type ContextMemoryBackend interface {
	SearchFormatted(ctx context.Context, query, entity string, limit int, includeRaw bool) (output string, hits int, staleFiltered int, err error)
	ExpandFormatted(ctx context.Context, id string, includeNeighbors bool) (output string, err error)
}

// ContextSearchTool queries the session's paged context graph for prior
// episodes, decisions, and observations.
type ContextSearchTool struct {
	backend ContextMemoryBackend
}

// NewContextSearchTool creates a ContextSearch tool bound to backend.
func NewContextSearchTool(backend ContextMemoryBackend) *ContextSearchTool {
	return &ContextSearchTool{backend: backend}
}

func (t *ContextSearchTool) Name() string { return "ContextSearch" }

func (t *ContextSearchTool) Description() string {
	return "Search the session's paged context memory graph for earlier episodes, decisions, errors, and file snapshots without re-reading unchanged files."
}

func (t *ContextSearchTool) Schema() Schema {
	return Schema{
		Type: "function",
		Function: FunctionSchema{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Natural language query, identifier, error message, or topic to search in paged session memory.",
					},
					"entity": map[string]any{
						"type":        "string",
						"description": "Optional exact file path, symbol, or error token to match.",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of hits to return (default 5, max 20).",
					},
					"include_raw": map[string]any{
						"type":        "boolean",
						"description": "Include raw turn/tool nodes alongside summarized episodes (default false).",
					},
				},
				"required": []string{"query"},
			},
		},
	}
}

func (t *ContextSearchTool) Execute(ctx context.Context, params map[string]any) Result {
	if t == nil || t.backend == nil {
		return Result{Output: "Error: paged context memory is not enabled for this session.", IsError: true}
	}
	query := strings.TrimSpace(asStringParam(params, "query"))
	entity := strings.TrimSpace(asStringParam(params, "entity"))
	if query == "" && entity == "" {
		return Result{Output: "Error: query or entity is required.", IsError: true}
	}
	limit := asInt(params["limit"], 5)
	includeRaw := asBool(params["include_raw"])

	out, _, _, err := t.backend.SearchFormatted(ctx, query, entity, limit, includeRaw)
	if err != nil {
		return Result{Output: fmt.Sprintf("Error: context search failed: %v", err), IsError: true}
	}
	if strings.TrimSpace(out) == "" {
		return Result{Output: "No matching active memory pages found."}
	}
	return Result{Output: out}
}

// ContextExpandTool expands one node ID from the paged memory map or search
// results into its full details and child turns.
type ContextExpandTool struct {
	backend ContextMemoryBackend
}

// NewContextExpandTool creates a ContextExpand tool bound to backend.
func NewContextExpandTool(backend ContextMemoryBackend) *ContextExpandTool {
	return &ContextExpandTool{backend: backend}
}

func (t *ContextExpandTool) Name() string { return "ContextExpand" }

func (t *ContextExpandTool) Description() string {
	return "Expand a paged memory node ID (e.g. EP-0001, D-0002, N-0010) to inspect its full content, child steps, and related graph neighbors."
}

func (t *ContextExpandTool) Schema() Schema {
	return Schema{
		Type: "function",
		Function: FunctionSchema{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "Node ID from the Paged Memory Map or ContextSearch (e.g. EP-0001).",
					},
					"include_neighbors": map[string]any{
						"type":        "boolean",
						"description": "Include connected causal/superseding graph edges (default true).",
					},
				},
				"required": []string{"id"},
			},
		},
	}
}

func (t *ContextExpandTool) Execute(ctx context.Context, params map[string]any) Result {
	if t == nil || t.backend == nil {
		return Result{Output: "Error: paged context memory is not enabled for this session.", IsError: true}
	}
	id := strings.TrimSpace(asStringParam(params, "id"))
	if id == "" {
		return Result{Output: "Error: id is required.", IsError: true}
	}
	includeNeighbors := asBoolDefault(params["include_neighbors"], true)
	out, err := t.backend.ExpandFormatted(ctx, id, includeNeighbors)
	if err != nil {
		return Result{Output: fmt.Sprintf("Error: context expand failed: %v", err), IsError: true}
	}
	return Result{Output: out}
}

func asBoolDefault(v any, def bool) bool {
	if v == nil {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	if s, ok := v.(string); ok {
		if strings.EqualFold(strings.TrimSpace(s), "true") {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(s), "false") {
			return false
		}
	}
	return def
}
