package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

type WriteTool struct{ cfg *config.Config }

func NewWriteTool() *WriteTool                  { return &WriteTool{} }
func (t *WriteTool) SetConfig(c *config.Config) { t.cfg = c }
func (t *WriteTool) workRoot() string {
	if t != nil && t.cfg != nil {
		return strings.TrimSpace(t.cfg.Cwd)
	}
	return ""
}

func (t *WriteTool) Name() string { return "Write" }
func (t *WriteTool) Description() string {
	return "Write file contents atomically. Set append=true to add to the end of an existing file without overwriting it."
}
func (t *WriteTool) Schema() Schema {
	return Schema{
		Type: "function",
		Function: FunctionSchema{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"file_path": map[string]any{"type": "string"},
					"contents":  map[string]any{"type": "string"},
					"append": map[string]any{
						"type":        "boolean",
						"description": "Append to the end of the file instead of replacing its contents. Use this to add lines (e.g. hosts entries, JSONL records) without touching existing content.",
					},
				},
				"required": []string{"file_path", "contents"},
			},
		},
	}
}

func (t *WriteTool) Execute(_ context.Context, params map[string]any) Result {
	NormalizeToolParams(t.Name(), params)
	path, ok := params["file_path"].(string)
	if !ok || strings.TrimSpace(path) == "" {
		return MissingParamError("file_path", params)
	}
	contents, ok := coerceTextContent(params["contents"])
	if !ok {
		return InvalidParamError("contents must be a string", params)
	}
	appendMode, _ := params["append"].(bool)
	path = strings.TrimSpace(path)
	if confined, vr := confineVirtualPath(t.cfg, path); vr.IsError() {
		return Result{Output: vr.UserError, HintsForModel: vr.AssistantHints, IsError: true}
	} else {
		path = confined
	}
	vr := validateWriteTargetPathWithin(path, t.workRoot())
	if vr.IsError() {
		return Result{Output: vr.UserError, HintsForModel: vr.AssistantHints, IsError: true}
	}

	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return Result{Output: agentPathPreamble(fmt.Sprintf("create parent dir: %v", err)), HintsForModel: assistantPathHints(parent, "mkdir parent", err), IsError: true}
	}
	if appendMode {
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return errResult("refusing to append through symlink")
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return errResult(fmt.Sprintf("open file for append: %v", err))
		}
		if _, err := file.WriteString(contents); err != nil {
			_ = file.Close()
			return errResult(fmt.Sprintf("append to file: %v", err))
		}
		if err := file.Close(); err != nil {
			return errResult(fmt.Sprintf("close appended file: %v", err))
		}
		return Result{Output: "Append successful."}
	}
	tmp, err := os.CreateTemp(parent, "*.write.tmp")
	if err != nil {
		return errResult(fmt.Sprintf("create temp file: %v", err))
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(contents); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return errResult(fmt.Sprintf("write temp file: %v", err))
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return errResult(fmt.Sprintf("close temp file: %v", err))
	}
	mode := os.FileMode(0o644)
	if info, statErr := os.Lstat(path); statErr == nil && info.Mode().IsRegular() {
		// Preserve an existing file's permission bits (e.g. executable
		// scripts) instead of silently downgrading every rewrite to 0644.
		mode = info.Mode().Perm()
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		_ = os.Remove(tmpPath)
		return errResult(fmt.Sprintf("chmod temp file: %v", err))
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return errResult(fmt.Sprintf("rename temp file: %v", err))
	}
	return Result{Output: "Write successful."}
}
