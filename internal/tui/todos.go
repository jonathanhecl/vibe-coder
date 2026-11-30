package tui

import (
	"fmt"
	"io"
	"strings"
)

// TodoItem mirrors tools.TodoItem without importing the tools package, so
// the TUI stays free of feature dependencies. The agent does the cheap
// conversion when calling ShowTodos.
type TodoItem struct {
	ID      string
	Content string
	Status  string // pending | in_progress | completed | cancelled
}

const (
	todoStatusPending    = "pending"
	todoStatusInProgress = "in_progress"
	todoStatusCompleted  = "completed"
	todoStatusCancelled  = "cancelled"
)

// currentTaskLabel names the task in progress (or the next pending task) as
// "3/5 fix the parser" for the live prompt box. It returns "" when every item
// is completed or cancelled, so the border shows nothing rather than stale work.
func currentTaskLabel(items []TodoItem) string {
	if len(items) == 0 {
		return ""
	}
	idx := -1
	for i, it := range items {
		if it.Status == todoStatusInProgress {
			idx = i
			break
		}
	}
	if idx < 0 {
		for i, it := range items {
			if it.Status == todoStatusPending {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		return ""
	}
	content := strings.Join(strings.Fields(items[idx].Content), " ")
	if content == "" {
		content = strings.TrimSpace(items[idx].ID)
	}
	if content == "" {
		content = "current task"
	}
	return fmt.Sprintf("%d/%d %s", idx+1, len(items), truncateInline(content, 80))
}

// ShowTodos paints a Cursor-style "To-dos" panel with the current list,
// using glyphs and colors that match the spinner/thinking aesthetic.
//
// The panel is single-shot: every call repaints from scratch. Cursor's UI
// updates the list in place by redrawing it after each TodoWrite call,
// and we mirror that by appending a fresh block — terminals don't let us
// move the cursor up safely once other output (assistant streaming, tool
// cards) has been printed in between.
func (u *PlainUI) ShowTodos(items []TodoItem) {
	u.capture.setTaskLabel(currentTaskLabel(items))
	if len(items) == 0 {
		return
	}
	u.stopSpinner()
	u.mu.Lock()
	defer u.mu.Unlock()

	u.flushPendingToolLocked()
	if u.streamingAssistant {
		fmt.Fprintln(u.out)
		u.streamingAssistant = false
	}
	if u.thinkingActive {
		fmt.Fprintln(u.out)
		u.thinkingActive = false
	}

	renderTodos(u.out, u.style, items)
}

// renderTodos is the pure-formatting half of ShowTodos. Pulled out so
// tests can drive it with a known writer and a disabled style.
func renderTodos(w io.Writer, st Style, items []TodoItem) {
	header := fmt.Sprintf("To-dos %d", len(items))
	if st.Enabled() {
		fmt.Fprintf(w, "\n%s %s\n", st.BoldBlue("▭"), st.BoldBlue(header))
	} else {
		fmt.Fprintf(w, "\n%s\n", header)
	}

	for _, it := range items {
		glyph, color := todoGlyph(st, it.Status)
		body := it.Content
		if strings.TrimSpace(body) == "" {
			body = it.ID
		}
		if it.Status == todoStatusCompleted && st.Enabled() {
			body = st.Dim(body)
		}
		if st.Enabled() {
			fmt.Fprintf(w, "  %s  %s\n", color(glyph), body)
		} else {
			fmt.Fprintf(w, "  %s  %s\n", glyph, body)
		}
	}
}

// todoGlyph picks the right symbol+color combo for a status. We pick
// shapes Cursor uses (○ pending, ◐ in_progress, ✓ completed, ✗ cancelled)
// so users coming from there feel at home.
func todoGlyph(st Style, status string) (string, func(string) string) {
	switch status {
	case todoStatusInProgress:
		return "◐", st.BoldYellow
	case todoStatusCompleted:
		return "✓", st.BrightGreen
	case todoStatusCancelled:
		return "✗", st.Red
	default:
		return "○", st.Dim
	}
}

// maxToolHeaderLen keeps tool cards (including the spinner card) on one
// terminal row. ShowToolResult relies on the same limit to detect when a
// Bash command was truncated and print it in full below the card.
const maxToolHeaderLen = 52

// bashCommandRunes is the safety cap on a shell command, not a display budget:
// the card shows the command as it was run, because half a command is not
// reviewable. It only stops a pathological line (a generated one-liner could be
// kilobytes) from swallowing the transcript. The animated line wraps and is
// cleared row by row, so it carries the same text.
const bashCommandRunes = 512

// bashHeaderRunes is the whole shell header budget: the label, " $ " and the
// command with room for its ellipsis.
const bashHeaderRunes = len("Shell $ ") + bashCommandRunes

// CompactToolHeader renders a Cursor-style one-line label for a tool call,
// e.g. "Read foo.go", "Glob *.go in src/", "Bash $ ls -la". Tool-specific
// formatting falls back to the generic key=value list for unknown tools.
//
// Exported so the agent loop can reuse it for non-stream paths (e.g. tool
// observation hints) without duplicating the formatting rules.
func CompactToolHeader(name string, params map[string]any) string {
	out := ""
	switch name {
	case "Read":
		if p, ok := params["file_path"].(string); ok && p != "" {
			out = name + " " + compactPath(p)
		}
	case "Write", "Edit", "NotebookEdit":
		if p, ok := params["file_path"].(string); ok && p != "" {
			out = name + " " + compactPath(p)
		}
	case "Glob":
		pattern, _ := params["pattern"].(string)
		dir, _ := params["target_directory"].(string)
		switch {
		case pattern != "" && dir != "":
			out = fmt.Sprintf("Glob %s in %s", pattern, compactPath(dir))
		case pattern != "":
			out = "Glob " + pattern
		}
	case "Grep":
		pattern, _ := params["pattern"].(string)
		path, _ := params["path"].(string)
		switch {
		case pattern != "" && path != "":
			out = fmt.Sprintf("Grep %q in %s", pattern, compactPath(path))
		case pattern != "":
			out = fmt.Sprintf("Grep %q", pattern)
		}
	case "Bash":
		if cmd, ok := params["command"].(string); ok && cmd != "" {
			out = "Shell $ " + truncateInline(strings.TrimSpace(cmd), bashCommandRunes)
		}
	case "TodoWrite":
		if todos, ok := params["todos"].([]any); ok {
			out = fmt.Sprintf("TodoWrite (%d items)", len(todos))
		} else {
			out = "TodoWrite"
		}
	case "WebFetch":
		if u, ok := params["url"].(string); ok && u != "" {
			out = "WebFetch " + truncateInline(u, 60)
		}
	case "WebSearch":
		if q, ok := params["query"].(string); ok && q != "" {
			out = "WebSearch " + truncateInline(q, 60)
		}
	case "AskUserQuestion":
		title, _ := params["title"].(string)
		title = strings.TrimSpace(title)
		if title != "" {
			out = "AskUserQuestion " + title
		} else if prompt, ok := params["prompt"].(string); ok && strings.TrimSpace(prompt) != "" {
			out = "AskUserQuestion " + strings.TrimSpace(prompt)
		} else if prompt, ok := params["question"].(string); ok && strings.TrimSpace(prompt) != "" {
			out = "AskUserQuestion " + strings.TrimSpace(prompt)
		} else if qs, ok := params["questions"].([]any); ok && len(qs) > 0 {
			if len(qs) == 1 {
				if qMap, ok := qs[0].(map[string]any); ok {
					prompt, _ := qMap["prompt"].(string)
					if prompt == "" {
						prompt, _ = qMap["question"].(string)
					}
					if strings.TrimSpace(prompt) != "" {
						out = "AskUserQuestion " + strings.TrimSpace(prompt)
					}
				}
			} else {
				out = fmt.Sprintf("AskUserQuestion (%d questions)", len(qs))
			}
			if out == "" {
				out = "AskUserQuestion"
			}
		} else {
			out = "AskUserQuestion"
		}
	}
	if out == "" {
		if extra := formatParams(params); extra != "" {
			out = name + extra
		} else {
			out = name
		}
	}
	if name == "Bash" {
		// A shell card earns the wider budget: the command is the useful part,
		// and 52 runes cut every realistic "cd … && …" into an ellipsis.
		return truncateInline(out, bashHeaderRunes)
	}
	return truncateInline(out, maxToolHeaderLen)
}

// compactPath turns "/abs/long/path/foo.go" into "path/foo.go" so tool
// cards stay readable. Both POSIX and Windows separators are normalised to
// "/" for display because that's the form Cursor uses and most users
// recognise; the underlying tool still receives the original absolute
// path. Relative paths are returned untouched.
func compactPath(p string) string {
	if p == "" {
		return p
	}
	normal := strings.ReplaceAll(strings.TrimRight(p, "/\\"), "\\", "/")
	parts := strings.Split(normal, "/")
	if len(parts) <= 2 {
		return normal
	}
	return strings.Join(parts[len(parts)-2:], "/")
}
