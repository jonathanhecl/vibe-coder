package vmem

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	maxHashBytes        = 4 << 20
	maxToolContentRunes = 4000
	maxTurnContentRunes = 4000
	maxEntitiesPerNode  = 16
)

var (
	filePathRe   = regexp.MustCompile(`(?:[A-Za-z0-9_.\-]+/)+[A-Za-z0-9_.\-]+(?:\.[A-Za-z0-9]+)?|\b[A-Za-z0-9_\-]+\.(?:go|ts|tsx|js|jsx|py|rs|md|json|yaml|yml|toml|sql|sh|ps1|txt)\b`)
	backtickRe   = regexp.MustCompile("`([A-Za-z_][A-Za-z0-9_./:-]{1,64})`")
	errSymbolRe  = regexp.MustCompile(`\b(?:Err[A-Z][A-Za-z0-9_]+|HTTP\s+[45]\d\d|exit code\s+\d+)\b`)
	camelSnakeRe = regexp.MustCompile(`\b(?:[A-Z][a-z0-9]+[A-Z][A-Za-z0-9]+|[a-z]+_[a-z0-9_]+)\b`)
)

// HashFile computes a SHA-256 hex digest of a regular file up to 4 MiB.
func HashFile(path string) (string, bool) {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return "", false
	}
	info, err := os.Stat(clean)
	if err != nil || info.IsDir() || info.Size() > maxHashBytes {
		return "", false
	}
	f, err := os.Open(clean)
	if err != nil {
		return "", false
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, maxHashBytes+1)); err != nil {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// ExtractEntities deterministically extracts file paths, code identifiers,
// and error markers from text (capped at 16 unique entries).
func ExtractEntities(text, cwd string) []EntityRef {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]EntityRef, 0, maxEntitiesPerNode)
	add := func(ent, kind string) {
		if len(out) >= maxEntitiesPerNode {
			return
		}
		t := strings.TrimSpace(ent)
		if len(t) < 2 {
			return
		}
		if kind == "file" {
			t = resolveCleanPath(t, cwd)
		}
		if _, dup := seen[t]; dup {
			return
		}
		seen[t] = struct{}{}
		out = append(out, EntityRef{Entity: t, Kind: kind})
	}

	for _, m := range filePathRe.FindAllString(text, -1) {
		if strings.HasPrefix(m, "http://") || strings.HasPrefix(m, "https://") {
			continue
		}
		add(m, "file")
	}
	for _, m := range errSymbolRe.FindAllString(text, -1) {
		add(m, "error")
	}
	for _, sub := range backtickRe.FindAllStringSubmatch(text, -1) {
		if len(sub) > 1 {
			val := sub[1]
			if strings.Contains(val, "/") || strings.Contains(val, ".") {
				add(val, "file")
			} else {
				add(val, "symbol")
			}
		}
	}
	for _, m := range camelSnakeRe.FindAllString(text, -1) {
		add(m, "symbol")
	}
	return out
}

// IngestUserTurn records an incoming user message as a Level-0 turn node.
func (s *Store) IngestUserTurn(ctx context.Context, text string, timestamp int64) (Node, error) {
	trimmed := strings.TrimSpace(text)
	if s == nil || trimmed == "" {
		return Node{}, nil
	}
	content := clipRunes(trimmed, maxTurnContentRunes)
	return s.AddNode(ctx, Node{
		Level:     0,
		Kind:      KindTurn,
		Status:    StatusActive,
		Title:     "User: " + clipText(trimmed, 80),
		Summary:   clipText(trimmed, 240),
		Content:   "user: " + content,
		CreatedAt: timestamp,
	}, ExtractEntities(trimmed, ""))
}

// IngestAssistantTurn records an assistant response (and optional tool call
// summaries) as a Level-0 turn node linked via CAUSED_BY to parentTurnID.
func (s *Store) IngestAssistantTurn(ctx context.Context, text string, calls []ToolCallSummary, parentTurnID string, timestamp int64) (Node, error) {
	trimmed := strings.TrimSpace(text)
	if s == nil || (trimmed == "" && len(calls) == 0) {
		return Node{}, nil
	}
	var body strings.Builder
	if trimmed != "" {
		body.WriteString("assistant: ")
		body.WriteString(clipRunes(trimmed, maxTurnContentRunes))
	}
	if len(calls) > 0 {
		if body.Len() > 0 {
			body.WriteString("\n")
		}
		body.WriteString("tool_calls: ")
		parts := make([]string, 0, len(calls))
		for _, c := range calls {
			if c.Target != "" {
				parts = append(parts, fmt.Sprintf("%s(%s)", c.Name, c.Target))
			} else {
				parts = append(parts, c.Name)
			}
		}
		body.WriteString(strings.Join(parts, ", "))
	}
	full := body.String()
	title := "Assistant: " + clipText(full, 80)
	node, err := s.AddNode(ctx, Node{
		Level:     0,
		Kind:      KindTurn,
		Status:    StatusActive,
		Title:     title,
		Summary:   clipText(full, 240),
		Content:   full,
		CreatedAt: timestamp,
	}, ExtractEntities(full, ""))
	if err != nil {
		return Node{}, err
	}
	if parentTurnID != "" {
		_ = s.AddEdge(ctx, node.ID, parentTurnID, RelCausedBy, 1.0)
	}
	return node, nil
}

// IngestToolResult records a tool execution as a Level-0 node.
// Read results become KindFileSnapshot nodes with disk sha256 hashes;
// successful Write/Edit calls automatically supersede prior Read snapshots and
// tool observations for that file path.
func (s *Store) IngestToolResult(ctx context.Context, toolName string, params map[string]any, output string, isError bool, cwd, parentTurnID string, timestamp int64) (Node, error) {
	if s == nil {
		return Node{}, nil
	}
	name := strings.TrimSpace(toolName)
	switch name {
	case "", "ContextSearch", "ContextExpand", "TodoWrite", "AskUserQuestion":
		// Skip self-retrieval and pure UI/checklist tools to avoid recursive memory noise.
		return Node{}, nil
	}

	rawPath := extractParamString(params, "file_path", "path", "notebook_path")
	absPath := resolveCleanPath(rawPath, cwd)
	target := extractTargetLabel(params)

	kind := KindToolResult
	var hash string
	if name == "Read" && !isError && absPath != "" {
		if h, ok := HashFile(absPath); ok {
			kind = KindFileSnapshot
			hash = h
		}
	}

	var title string
	if target != "" {
		title = fmt.Sprintf("tool:%s(%s)", name, target)
	} else {
		title = fmt.Sprintf("tool:%s", name)
	}
	if isError {
		title += " [error]"
	}

	trimmedOut := strings.TrimSpace(output)
	content := clipRunes(trimmedOut, maxToolContentRunes)
	if content == "" {
		content = title
	}
	entities := ExtractEntities(title+"\n"+trimmedOut, cwd)
	entities = append(entities, EntityRef{Entity: name, Kind: "tool"})

	node, err := s.AddNode(ctx, Node{
		Level:       0,
		Kind:        kind,
		Status:      StatusActive,
		Title:       title,
		Summary:     clipText(trimmedOut, 240),
		Content:     title + ": " + content,
		EntityPath:  absPath,
		ContentHash: hash,
		CreatedAt:   timestamp,
	}, entities)
	if err != nil {
		return Node{}, err
	}

	if parentTurnID != "" {
		_ = s.AddEdge(ctx, node.ID, parentTurnID, RelCausedBy, 1.0)
	}

	if !isError && (name == "Write" || name == "Edit" || name == "NotebookEdit") && absPath != "" {
		_, _ = s.SupersedeByEntity(ctx, absPath, node.ID, KindFileSnapshot, KindToolResult)
	}
	return node, nil
}

// HydrateMessages idempotently populates an empty store from an existing
// transcript when paged memory is enabled mid-session.
func (s *Store) HydrateMessages(ctx context.Context, msgs []MessageInput, cwd string) (int, error) {
	if s == nil || len(msgs) == 0 {
		return 0, nil
	}
	st, err := s.Stats(ctx)
	if err != nil {
		return 0, err
	}
	if st.NodesL0 > 0 {
		return 0, nil
	}

	added := 0
	var lastUserID string
	var lastAssistantID string
	for _, m := range msgs {
		content := strings.TrimSpace(m.Content)
		if content == "" || strings.HasPrefix(content, "[Earlier conversation summary]") ||
			strings.HasPrefix(content, "[Session memory]") ||
			strings.HasPrefix(content, "[Paged memory recall]") ||
			strings.HasPrefix(content, "[RAG Context]") {
			continue
		}
		switch m.Role {
		case "user":
			if strings.HasPrefix(content, "[tool_result") {
				n, err := s.IngestToolResult(ctx, m.ToolName, nil, content, strings.Contains(content, "Error:"), cwd, lastAssistantID, m.Timestamp)
				if err == nil && n.ID != "" {
					added++
				}
				continue
			}
			n, err := s.IngestUserTurn(ctx, content, m.Timestamp)
			if err == nil && n.ID != "" {
				lastUserID = n.ID
				added++
			}
		case "assistant":
			if strings.HasPrefix(content, "[runtime]") {
				continue
			}
			n, err := s.IngestAssistantTurn(ctx, content, m.ToolCalls, lastUserID, m.Timestamp)
			if err == nil && n.ID != "" {
				lastAssistantID = n.ID
				added++
			}
		case "tool":
			n, err := s.IngestToolResult(ctx, m.ToolName, nil, content, strings.HasPrefix(content, "Error:"), cwd, lastAssistantID, m.Timestamp)
			if err == nil && n.ID != "" {
				added++
			}
		}
	}
	return added, nil
}

func resolveCleanPath(raw, cwd string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !filepath.IsAbs(trimmed) && strings.TrimSpace(cwd) != "" {
		trimmed = filepath.Join(cwd, trimmed)
	}
	return filepath.Clean(trimmed)
}

func extractParamString(params map[string]any, keys ...string) string {
	for _, k := range keys {
		if params == nil {
			continue
		}
		if raw, ok := params[k].(string); ok && strings.TrimSpace(raw) != "" {
			return strings.TrimSpace(raw)
		}
	}
	return ""
}

func extractTargetLabel(params map[string]any) string {
	if len(params) == 0 {
		return ""
	}
	for _, k := range []string{"file_path", "path", "notebook_path", "pattern", "command", "query", "url", "task_id"} {
		if val := extractParamString(params, k); val != "" {
			return clipText(val, 80)
		}
	}
	return ""
}

func clipRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "...[clipped]"
}
