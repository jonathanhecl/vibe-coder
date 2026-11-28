package tui

import (
	"strings"
	"testing"
	"time"
)

// A shell card reads like a log line: the shield, the tool name, the command
// in the same gray as thinking (it is context, not a result), and the verdict
// after the arrow.
func TestShowToolResultShellCard(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	u := &PlainUI{out: &b, style: Style{}}
	cmd := "cd /mnt/store/carpeta && echo \"cookie hex:\""
	u.ShowToolCall("Bash", map[string]any{"command": cmd})
	u.ShowToolResult("Bash", "line1\nline2\nline3\nline4", false, map[string]any{"command": cmd})

	got := b.String()
	if !strings.Contains(got, iconShell+" Shell $ "+cmd) {
		t.Fatalf("expected the shell header %q, got:\n%q", iconShell+" Shell $ "+cmd, got)
	}
	if strings.Contains(got, "done") {
		t.Fatalf("a successful card must not print a done tag:\n%q", got)
	}
	if !strings.Contains(got, "→ ") || !strings.Contains(got, "4 lines, 23B") {
		t.Fatalf("expected the arrow and the output summary, got:\n%q", got)
	}
}

// A shell command is shown as it ran, up to a safety cap: a card that hides
// half the command cannot be reviewed.
func TestShellHeaderShowsTheWholeCommandUpToTheSafetyCap(t *testing.T) {
	t.Parallel()
	cmd := "cd /mnt/store/carpeta && echo \"cookie hex:\" && ls -la | head -20 && df -h | grep store"
	header := toolHeader(Style{}, "Bash", map[string]any{"command": cmd})
	if header != "Shell $ "+cmd {
		t.Fatalf("the card must show the command as it ran:\n got %q\nwant %q", header, "Shell $ "+cmd)
	}

	long := strings.Repeat("x", 400)
	if got := toolHeader(Style{}, "Bash", map[string]any{"command": long}); !strings.Contains(got, long) {
		t.Fatalf("a 400-rune command is under the safety cap and must not be clipped")
	}

	huge := strings.Repeat("y", bashCommandRunes+200)
	clipped := toolHeader(Style{}, "Bash", map[string]any{"command": huge})
	if !strings.HasSuffix(clipped, "…") {
		t.Fatalf("a command past the safety cap must be clipped: %q", clipped)
	}
	if n := len([]rune(clipped)); n > bashHeaderRunes {
		t.Fatalf("clipped header has %d runes, want at most %d", n, bashHeaderRunes)
	}
	if bashCommandRunes < 512 {
		t.Fatalf("the safety cap shrank: %d", bashCommandRunes)
	}
}

// The card reports the command's own duration, because the card opens after the
// permission prompt: the wait is not the tool's.
func TestShowToolResultShellReportsDuration(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	u := &PlainUI{out: &b, style: Style{}}
	u.ShowToolCall("Bash", map[string]any{"command": "sleep 0.3"})
	// The wall clock cannot be faked without sleeping, so pin the start.
	u.pendingStart = time.Now().Add(-300 * time.Millisecond)
	u.ShowToolResult("Bash", "out", false, map[string]any{"command": "sleep 0.3"})

	if got := b.String(); !strings.Contains(got, "0.3s,") {
		t.Fatalf("expected the duration before the summary, got:\n%q", got)
	}
}

// The name carries the tool and the path keeps its color: the tool accent
// marks what ran, the blue marks where.
func TestToolHeaderColorsTheNameAndThePath(t *testing.T) {
	t.Parallel()
	st := NewStyleForTest(true)
	header := toolHeader(st, "Edit", map[string]any{"file_path": "/home/u/proyecto/carpeta/archivo.go"})

	if !strings.HasPrefix(header, st.BoldTool("Edit")+" ") {
		t.Fatalf("the tool name must use the tool accent: %q", header)
	}
	if !strings.Contains(header, st.BoldBlue("carpeta/archivo.go")) {
		t.Fatalf("the path must stay blue: %q", header)
	}
	shell := toolHeader(st, "Bash", map[string]any{"command": "ls"})
	if !strings.HasPrefix(shell, st.BoldTool("Shell")+" ") {
		t.Fatalf("the shell name must use the tool accent: %q", shell)
	}
	if !strings.Contains(shell, st.Gray("$ ls")) {
		t.Fatalf("the command must use the thinking gray: %q", shell)
	}
}

// The diff stat reads as one number pair, the same way the label counts a
// delete: +N in lime and −N lines in red, then the byte delta in lime.
func TestEditChipIsOneNumberPair(t *testing.T) {
	t.Parallel()
	st := NewStyleForTest(true)
	chip := toolResultSummary(st, "Edit", "Write successful.", false, map[string]any{
		"old_string": strings.Repeat("a\n", 7), // 8 lines
		"new_string": strings.Repeat("b\n", 5), // 6 lines
	})
	if !strings.Contains(chip, st.BrightGreen("+6")+st.Dim("/")+st.Red("−8")+" lines") {
		t.Fatalf("unexpected edit chip: %q", chip)
	}
	write := toolResultSummary(st, "Write", "Write successful.", false, map[string]any{
		"contents": "a\nb\nc",
	})
	if !strings.Contains(write, st.BrightGreen("+3")+" lines") {
		t.Fatalf("unexpected write chip: %q", write)
	}

	// A shrink is not growth: the byte delta turns red with the removed lines.
	shrink := toolResultSummary(st, "Edit", "Write successful.", false, map[string]any{
		"old_string": strings.Repeat("a\n", 9),
		"new_string": strings.Repeat("b\n", 3),
	})
	if !strings.Contains(shrink, st.Red("−12B")) {
		t.Fatalf("a shrinking edit must report the byte delta in red: %q", shrink)
	}
}

// A web card shows its whole target: a truncated URL cannot be checked or
// re-opened, and the query is the only thing that says what was searched.
func TestWebCardsShowTheWholeTarget(t *testing.T) {
	t.Parallel()
	st := NewStyleForTest(true)
	url := "https://example.com/docs/" + strings.Repeat("segmento/", 20) + "?page=2&q=" + strings.Repeat("x", 40)
	header := toolHeader(st, "WebFetch", map[string]any{"url": url})
	if !strings.HasPrefix(header, st.BoldTool("WebFetch")+" ") {
		t.Fatalf("the tool name must use the tool accent: %q", header)
	}
	if !strings.Contains(header, st.Gray(url)) {
		t.Fatalf("the whole URL must be shown in gray: %q", header)
	}
	if strings.Contains(header, "…") {
		t.Fatalf("a URL must not be clipped on the final card: %q", header)
	}

	query := "cómo consultar el clima de GCHQ Global Climate Change Hub con ejemplos y varias palabras"
	search := toolHeader(st, "WebSearch", map[string]any{"query": query})
	if !strings.Contains(search, st.Gray(query)) {
		t.Fatalf("the whole query must be shown in gray: %q", search)
	}

	// The animated line carries the same text; the painter counts its rows.
	label := pendingLabel(NewStyleForTest(false), "WebFetch", map[string]any{"url": url})
	if !strings.Contains(label, url) {
		t.Fatalf("the running line must show the whole URL too: %q", label)
	}
}

// Grep and Glob follow the same design: the tool in the tool accent, the pattern in gray
// and the directory in blue. All blue made them read like the old cards.
func TestSearchCardsAreStyled(t *testing.T) {
	t.Parallel()
	st := NewStyleForTest(true)

	grep := toolHeader(st, "Grep", map[string]any{"pattern": "TODO", "path": "/home/u/proyecto/abs/foo"})
	want := st.BoldTool("Grep") + " " + st.Gray(`"TODO"`) + st.Dim(" in ") + st.BoldBlue("abs/foo")
	if grep != want {
		t.Fatalf("grep header =\n%q\nwant\n%q", grep, want)
	}

	bare := toolHeader(st, "Grep", map[string]any{"pattern": "needle"})
	if bare != st.BoldTool("Grep")+" "+st.Gray(`"needle"`) {
		t.Fatalf("grep without a path = %q", bare)
	}

	glob := toolHeader(st, "Glob", map[string]any{"pattern": "**/*.go", "target_directory": "/home/u/proyecto"})
	if !strings.HasPrefix(glob, st.BoldTool("Glob")+" "+st.Gray("**/*.go")) {
		t.Fatalf("glob header must keep the pattern unquoted: %q", glob)
	}
	if !strings.Contains(glob, st.BoldBlue("u/proyecto")) {
		t.Fatalf("glob directory must be blue: %q", glob)
	}

	if got := toolHeader(st, "Grep", nil); got != st.BoldBlue("Grep") {
		t.Fatalf("a Grep without params falls back to its name: %q", got)
	}
}

// The tool accent must not be the green the user's own messages use: the whole
// point of the split is scanning a transcript for "what I typed", and two
// identical colors defeat it.
func TestToolAccentIsNotTheUserGreen(t *testing.T) {
	t.Parallel()
	st := NewStyleForTest(true)
	tool := st.BoldTool("Shell")
	if tool == st.BoldGreen("Shell") {
		t.Fatalf("the tool accent must differ from the user green: %q", tool)
	}
	if !strings.Contains(tool, "38;5;74") {
		t.Fatalf("the tool accent must be xterm 74: %q", tool)
	}
	if !strings.Contains(st.DimTool("→ "), "38;5;74") {
		t.Fatal("the tool arrow must use the same accent")
	}
}

// A recovery card is a warning: amber, with the report path in the same color,
// so it does not pass as another successful tool.
func TestRecoveryCardIsYellow(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	u := &PlainUI{out: &b, style: NewStyleForTest(true)}
	u.ShowToolResult("RECOVERY", "inspection streak reached · report: /tmp/report.md", false, nil)

	out := b.String()
	if !strings.Contains(out, "\x1b[1m\x1b[33mRECOVERY") {
		t.Fatalf("recovery header must be bold yellow: %q", out)
	}
	if !strings.Contains(out, "\x1b[33m") || !strings.Contains(out, "/tmp/report.md") {
		t.Fatalf("recovery text must be yellow: %q", out)
	}
	if strings.Contains(out, "\x1b[31m") {
		t.Fatalf("a recovery is not an error: %q", out)
	}
}

// The recovery card prints the whole report under its first line, so the user can
// copy it from the chat instead of chasing a clipped path.
func TestRecoveryCardPrintsTheReport(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	u := &PlainUI{out: &b, style: NewStyleForTest(true)}
	u.ShowToolResult("RECOVERY",
		"inspection streak reached\nreport: /tmp/report.md\n# vibe anomaly report\n- kind: inspection-nudge", false, nil)

	out := b.String()
	for _, want := range []string{"inspection streak reached", "report: /tmp/report.md", "# vibe anomaly report", "- kind: inspection-nudge"} {
		if !strings.Contains(out, want) {
			t.Fatalf("card missing %q:\n%s", want, out)
		}
	}
}
