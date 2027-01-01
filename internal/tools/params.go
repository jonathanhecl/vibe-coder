package tools

import (
	"encoding/json"
	"strings"
)

// normalizeToolNameKey folds a tool name for switch statements so canonical
// names and common model-authored variants land on the same branch.
func normalizeToolNameKey(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch r {
		case '_', '-', ' ', '.':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeToolParams rewrites common parameter aliases models use across tool
// ecosystems into the canonical names our schemas advertise. Models are trained
// on many harnesses (Claude-style content, OpenAI-style path/cmd, etc.), so
// accepting these aliases instead of returning "parameter required" is what
// makes file writes/edits work uniformly across models.
func NormalizeToolParams(toolName string, params map[string]any) {
	if params == nil {
		return
	}
	switch normalizeToolNameKey(toolName) {
	case "write":
		canonicalStringParam(params, "file_path",
			"path", "file", "filename", "filepath", "filePath", "target_file", "target_path")
		if _, isStr := params["contents"].(string); !isStr {
			canonicalAnyParam(params, "contents",
				"content", "text", "data", "body", "file_text", "fileText", "new_content")
		}
		if _, ok := params["append"]; !ok {
			if mode, ok := firstStringValue(params, "mode", "write_mode"); ok {
				switch strings.ToLower(strings.TrimSpace(mode)) {
				case "append", "a", "add":
					params["append"] = true
				}
			}
		}
	case "edit":
		canonicalStringParam(params, "file_path",
			"path", "file", "filename", "filepath", "filePath", "target_file", "target_path")
		canonicalStringParam(params, "old_string",
			"old_str", "oldString", "old_text", "oldText", "search", "find", "target_text", "before")
		canonicalStringParam(params, "new_string",
			"new_str", "newString", "new_text", "newText", "replacement", "replace_with", "content", "after")
		canonicalBoolParam(params, "replace_all", "replaceAll", "all", "global")
		canonicalIntParam(params, "start_line", "startLine", "line_start", "from_line")
		canonicalIntParam(params, "end_line", "endLine", "line_end", "to_line")
	case "read":
		canonicalStringParam(params, "file_path",
			"path", "file", "filename", "filepath", "filePath", "target_file", "target_path")
		canonicalIntParam(params, "start_line", "startLine", "line_start", "from_line")
		canonicalIntParam(params, "end_line", "endLine", "line_end", "to_line")
	case "readmany":
		canonicalStringParam(params, "file_path", "path")
	case "notebookedit":
		canonicalStringParam(params, "notebook_path",
			"file_path", "path", "file", "filename", "filepath", "filePath")
		canonicalStringParam(params, "old_string", "old_str", "oldString", "old_text", "search", "find")
		canonicalStringParam(params, "new_string", "new_str", "newString", "new_text", "content", "replacement")
	case "glob", "grep":
		if _, ok := params["path"]; !ok {
			canonicalStringParam(params, "path", "file_path", "dir", "directory", "folder", "root")
		}
	case "bash":
		canonicalStringParam(params, "command", "cmd", "script")
	case "todowrite":
		canonicalStringParam(params, "operation", "action")
	}
}

func firstStringValue(params map[string]any, keys ...string) (string, bool) {
	for _, key := range keys {
		if v, ok := params[key]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s, true
			}
		}
	}
	return "", false
}

func canonicalAnyParam(params map[string]any, canonical string, aliases ...string) {
	for _, alias := range aliases {
		if v, ok := params[alias]; ok && v != nil {
			params[canonical] = v
			return
		}
	}
}

func canonicalStringParam(params map[string]any, canonical string, aliases ...string) {
	if s, ok := params[canonical].(string); ok && strings.TrimSpace(s) != "" {
		return
	}
	if s := asStringParam(params, canonical); strings.TrimSpace(s) != "" {
		return
	}
	if s, ok := firstStringValue(params, aliases...); ok {
		params[canonical] = s
	}
}

func canonicalBoolParam(params map[string]any, canonical string, aliases ...string) {
	if _, ok := params[canonical]; ok {
		return
	}
	for _, alias := range aliases {
		if v, ok := params[alias]; ok {
			switch b := v.(type) {
			case bool:
				params[canonical] = b
				return
			case string:
				switch strings.ToLower(strings.TrimSpace(b)) {
				case "true", "yes", "1":
					params[canonical] = true
					return
				case "false", "no", "0":
					params[canonical] = false
					return
				}
			}
		}
	}
}

func canonicalIntParam(params map[string]any, canonical string, aliases ...string) {
	if _, ok := params[canonical]; ok {
		return
	}
	for _, alias := range aliases {
		if v, ok := params[alias]; ok {
			if n := asInt(v, 0); n != 0 {
				params[canonical] = n
				return
			}
		}
	}
}

// coerceTextContent accepts the primary string form plus a few convenient
// shapes models send for file contents: arrays of lines and JSON objects.
func coerceTextContent(v any) (string, bool) {
	switch val := v.(type) {
	case string:
		return val, true
	case []string:
		return strings.Join(val, "\n"), true
	case []any:
		allStrings := true
		parts := make([]string, 0, len(val))
		for _, item := range val {
			s, ok := item.(string)
			if !ok {
				allStrings = false
				break
			}
			parts = append(parts, s)
		}
		if allStrings {
			return strings.Join(parts, "\n"), true
		}
	}
	switch v.(type) {
	case map[string]any, []any:
		if raw, err := json.MarshalIndent(v, "", "  "); err == nil {
			return string(raw) + "\n", true
		}
	}
	return "", false
}
