package tui

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRenderTodosPlain(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	renderTodos(&buf, Style{}, []TodoItem{
		{ID: "a", Content: "Read main.go", Status: "completed"},
		{ID: "b", Content: "Run tests", Status: "in_progress"},
		{ID: "c", Content: "Open PR", Status: "pending"},
		{ID: "d", Content: "Deprecated step", Status: "cancelled"},
	})
	out := buf.String()

	if !strings.Contains(out, "To-dos 4") {
		t.Fatalf("missing header: %q", out)
	}
	for _, want := range []string{
		"✓  Read main.go",
		"◐  Run tests",
		"○  Open PR",
		"✗  Deprecated step",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

func TestShowTodosNoOpOnEmpty(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	ui := &PlainUI{out: &buf, style: Style{}, stopCh: make(chan struct{})}
	ui.ShowTodos(nil)
	ui.ShowTodos([]TodoItem{})
	if buf.Len() != 0 {
		t.Fatalf("ShowTodos must not print for empty list, got %q", buf.String())
	}
}

func TestRenderTodosFallsBackToIDWhenContentEmpty(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	renderTodos(&buf, Style{}, []TodoItem{
		{ID: "step-1", Content: "", Status: "pending"},
		{ID: "step-2", Content: "   ", Status: "in_progress"},
	})
	out := buf.String()
	if !strings.Contains(out, "○  step-1") {
		t.Fatalf("missing fallback for empty content: %q", out)
	}
	if !strings.Contains(out, "◐  step-2") {
		t.Fatalf("missing fallback for whitespace-only content: %q", out)
	}
}

func TestCurrentTaskLabel(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		items []TodoItem
		want  string
	}{
		{
			name: "in progress wins",
			items: []TodoItem{
				{Content: "done", Status: todoStatusCompleted},
				{Content: "fix the parser", Status: todoStatusInProgress},
				{Content: "run tests", Status: todoStatusPending},
			},
			want: "2/3 fix the parser",
		},
		{
			name: "first pending when none in progress",
			items: []TodoItem{
				{Content: "done", Status: todoStatusCompleted},
				{Content: "document it", Status: todoStatusPending},
				{Content: "open PR", Status: todoStatusPending},
			},
			want: "2/3 document it",
		},
		{
			name:  "all done hides the label",
			items: []TodoItem{{Content: "done", Status: todoStatusCompleted}},
			want:  "",
		},
		{
			name:  "empty",
			items: nil,
			want:  "",
		},
		{
			name:  "id fallback",
			items: []TodoItem{{ID: "step-1", Status: todoStatusPending}},
			want:  "1/1 step-1",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := currentTaskLabel(tc.items); got != tc.want {
				t.Fatalf("currentTaskLabel = %q, want %q", got, tc.want)
			}
		})
	}
}

// The current task sits on the right side of the live box and does not widen
// the top border past the terminal.
func TestCaptureShowsCurrentTaskInBoxBorder(t *testing.T) {
	t.Parallel()
	var raw bytes.Buffer
	c := newTestCapture(&raw)
	c.setTaskLabel("3/5 Investigación del problema")

	box, _ := c.footerLocked()
	if !strings.Contains(box, "3/5 Investigación del problema") {
		t.Fatalf("box border missing the current task:\n%s", box)
	}
	first := strings.SplitN(box, "\n", 2)[0]
	if got := displayWidth(first); got != 78 {
		t.Fatalf("top border width = %d, want 78:\n%s", got, first)
	}
}

func TestCompactToolHeaderPerTool(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		tool   string
		params map[string]any
		want   string
	}{
		{
			name:   "Read absolute path",
			tool:   "Read",
			params: map[string]any{"file_path": "/home/user/proj/internal/agent/loop.go"},
			want:   "Read agent/loop.go",
		},
		{
			name:   "Read windows path",
			tool:   "Read",
			params: map[string]any{"file_path": `C:\proj\pkg\foo.go`},
			want:   "Read pkg/foo.go",
		},
		{
			name:   "Read relative",
			tool:   "Read",
			params: map[string]any{"file_path": "AGENTS.md"},
			want:   "Read AGENTS.md",
		},
		{
			name:   "Glob with pattern only",
			tool:   "Glob",
			params: map[string]any{"pattern": "**/*.go"},
			want:   "Glob **/*.go",
		},
		{
			name:   "Glob with target dir",
			tool:   "Glob",
			params: map[string]any{"pattern": "*.go", "target_directory": "/abs/internal/tui"},
			want:   "Glob *.go in internal/tui",
		},
		{
			name:   "Grep with path",
			tool:   "Grep",
			params: map[string]any{"pattern": "TODO", "path": "/abs/foo"},
			want:   `Grep "TODO" in abs/foo`,
		},
		{
			name:   "Grep without path",
			tool:   "Grep",
			params: map[string]any{"pattern": "needle"},
			want:   `Grep "needle"`,
		},
		{
			name:   "Bash truncated",
			tool:   "Bash",
			params: map[string]any{"command": "go test ./..."},
			want:   "Shell $ go test ./...",
		},
		{
			name:   "TodoWrite count",
			tool:   "TodoWrite",
			params: map[string]any{"todos": []any{1, 2, 3}},
			want:   "TodoWrite (3 items)",
		},
		{
			name:   "WebFetch url",
			tool:   "WebFetch",
			params: map[string]any{"url": "https://example.com/path"},
			want:   "WebFetch https://example.com/path",
		},
		{
			name: "AskUserQuestion with title",
			tool: "AskUserQuestion",
			params: map[string]any{
				"title": "Negative prompts",
				"questions": []any{
					map[string]any{"prompt": "Policy"},
				},
			},
			want: "AskUserQuestion Negative prompts",
		},
		{
			name: "AskUserQuestion with prompt only",
			tool: "AskUserQuestion",
			params: map[string]any{
				"questions": []any{
					map[string]any{"prompt": "Which option?"},
				},
			},
			want: "AskUserQuestion Which option?",
		},
		{
			name: "AskUserQuestion multiple questions",
			tool: "AskUserQuestion",
			params: map[string]any{
				"questions": []any{
					map[string]any{"prompt": "Q1"},
					map[string]any{"prompt": "Q2"},
				},
			},
			want: "AskUserQuestion (2 questions)",
		},
		{
			name: "AskUserQuestion top-level prompt",
			tool: "AskUserQuestion",
			params: map[string]any{
				"prompt":  "Regla de duración para el sistema",
				"options": []any{"A", "B"},
			},
			want: "AskUserQuestion Regla de duración para el sistema",
		},
		{
			name:   "Unknown tool falls back to params",
			tool:   "Unknown",
			params: map[string]any{"foo": "bar"},
			want:   "Unknown(foo=bar)",
		},
		{
			name:   "Unknown tool no params",
			tool:   "Unknown",
			params: nil,
			want:   "Unknown",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := CompactToolHeader(tc.tool, tc.params)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCompactPathWindowsAndPosix(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"":                  "",
		"foo.go":            "foo.go",
		"./foo.go":          "./foo.go",
		"a/b/c/d.go":        "c/d.go",
		"/abs/single.go":    "abs/single.go",
		`C:\one\two\x.go`:   "two/x.go",
		`C:\proj\pkg\x.go/`: "pkg/x.go",
	}
	for in, want := range cases {
		if got := compactPath(in); got != want {
			t.Fatalf("compactPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCompactToolHeaderIsBoundedForSpinner(t *testing.T) {
	t.Parallel()
	got := CompactToolHeader("WebSearch", map[string]any{
		"query": "cómo consultar el clima de GCHQ Global Climate Change Hub con ejemplos y varias palabras extras",
	})
	if utf8.RuneCountInString(got) > 52 {
		t.Fatalf("header too long (%d runes): %q", utf8.RuneCountInString(got), got)
	}
	if !strings.HasPrefix(got, "WebSearch ") {
		t.Fatalf("unexpected header prefix: %q", got)
	}
}
