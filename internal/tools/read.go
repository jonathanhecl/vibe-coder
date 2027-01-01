package tools

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/vision"
)

const defaultReadMaxBytes = 512 * 1024

type ReadTool struct {
	// maxOut caps reads that do not pass an explicit max_bytes parameter.
	// Zero keeps the historical 512KB default.
	maxOut int
	cfg    *config.Config
}

func NewReadTool() *ReadTool                   { return &ReadTool{} }
func (t *ReadTool) SetConfig(c *config.Config) { t.cfg = c }
func (t *ReadTool) workRoot() string {
	if t != nil && t.cfg != nil {
		return strings.TrimSpace(t.cfg.Cwd)
	}
	return ""
}

// SetMaxOutputBytes sets the default cap used when max_bytes is absent.
func (t *ReadTool) SetMaxOutputBytes(n int) { t.maxOut = n }

func (t *ReadTool) Name() string { return "Read" }
func (t *ReadTool) Description() string {
	return "Read a text file with line numbers, or attach an image file (JPEG/PNG/GIF/BMP) for vision-capable models."
}
func (t *ReadTool) Schema() Schema {
	return Schema{
		Type: "function",
		Function: FunctionSchema{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"file_path":  map[string]any{"type": "string"},
					"start_line": map[string]any{"type": "integer"},
					"end_line":   map[string]any{"type": "integer"},
					"offset":     map[string]any{"type": "integer"},
					"limit":      map[string]any{"type": "integer"},
					"max_bytes":  map[string]any{"type": "integer"},
				},
				"required": []string{"file_path"},
			},
		},
	}
}

func (t *ReadTool) Execute(ctx context.Context, params map[string]any) Result {
	NormalizeToolParams(t.Name(), params)
	path, ok := params["file_path"].(string)
	if !ok || strings.TrimSpace(path) == "" {
		return errResult("file_path is required")
	}
	path = strings.TrimSpace(path)
	if confined, vr := confineVirtualPath(t.cfg, path); vr.IsError() {
		return Result{Output: vr.UserError, HintsForModel: vr.AssistantHints, IsError: true}
	} else {
		path = confined
	}
	vr := validateExistingFileForReadWithin(path, t.workRoot())
	if vr.IsError() {
		return Result{Output: vr.UserError, HintsForModel: vr.AssistantHints, IsError: true}
	}

	// Image files are not read as text. Return a marker that the agent loop
	// resolves to real image bytes at send time (vision-capable models only).
	if vision.IsImagePath(path) {
		return readImageMarker(path)
	}

	file, err := os.Open(path)
	if err != nil {
		return errResult(fmt.Sprintf("read file: %v", err))
	}
	defer file.Close()

	startLine := asInt(params["start_line"], 0)
	if startLine <= 0 {
		offset := asInt(params["offset"], 0)
		if offset < 0 {
			offset = 0
		}
		startLine = offset + 1
	}
	endLine := asInt(params["end_line"], 0)
	limit := asInt(params["limit"], 0)
	if limit > 0 {
		limitEnd := startLine + limit - 1
		if endLine <= 0 || limitEnd < endLine {
			endLine = limitEnd
		}
	}
	// An explicit max_bytes always wins (bounded by the 512KB ceiling);
	// without one the configured output limit applies.
	maxBytes := asInt(params["max_bytes"], 0)
	if maxBytes <= 0 {
		maxBytes = t.maxOut
		if maxBytes <= 0 {
			maxBytes = defaultReadMaxBytes
		}
	}
	if maxBytes > defaultReadMaxBytes {
		maxBytes = defaultReadMaxBytes
	}

	// Default bufio.Scanner caps each line at 64KB. Godot .tscn, minified JSON,
	// and similar formats often use much longer single lines (tilemaps, embedded data).
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 8<<20) // up to 8 MiB per line
	var out strings.Builder
	lineNo := 1
	truncated := false
	for scanner.Scan() {
		if ctx.Err() != nil {
			return errResult(ctx.Err().Error())
		}
		if lineNo < startLine {
			lineNo++
			continue
		}
		if endLine > 0 && lineNo > endLine {
			truncated = true
			break
		}
		line := fmt.Sprintf("%6d|%s\n", lineNo, scanner.Text())
		if maxBytes > 0 && out.Len()+len(line) > maxBytes {
			remaining := maxBytes - out.Len()
			if remaining > 0 {
				out.WriteString(line[:remaining])
			}
			truncated = true
			break
		}
		out.WriteString(line)
		lineNo++
	}
	if err := scanner.Err(); err != nil {
		return errResult(fmt.Sprintf("scan file: %v", err))
	}
	if out.Len() == 0 && lineNo > 1 {
		return Result{Output: "No lines in requested range."}
	}
	if out.Len() == 0 {
		return Result{Output: "File is empty."}
	}
	output := strings.TrimRight(out.String(), "\n")
	if truncated {
		if lineNo > 0 {
			output += fmt.Sprintf("\n[read truncated at line %d; call Read again with start_line=%d to continue]", lineNo, lineNo)
		} else {
			output += "\n[read truncated; adjust start_line/end_line/limit/max_bytes to continue]"
		}
	}
	return Result{Output: output}
}

// readImageMarker validates an image file fail-fast and returns its attach
// marker. Heavy work (downscale, base64) happens at send time, not here.
func readImageMarker(path string) Result {
	if !vision.IsSupportedImage(path) {
		return errResult(fmt.Sprintf("unsupported image format: %s (supported formats: %s; convert the file first)", path, vision.SupportedFormats()))
	}
	info, err := os.Lstat(path)
	if err != nil {
		return errResult(fmt.Sprintf("read image: %v", err))
	}
	if info.Size() > vision.MaxInputBytes {
		return errResult(fmt.Sprintf("image too large: %s (%d bytes, max %d)", path, info.Size(), vision.MaxInputBytes))
	}
	return Result{
		Output:        vision.MarkerFor(path),
		HintsForModel: "The image is now attached and will reach the model with your next reply. Describe or use what you see; do not re-read the file.",
	}
}
