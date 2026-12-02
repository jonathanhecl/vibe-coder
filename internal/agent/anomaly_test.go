package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/ollama"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

// An anti-loop recovery must leave an account of what happened without leaking
// the task or any file name, so the report can be shared as-is.
func TestAnomalyReportIsAnonymized(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "local-model",
		ModelProvider: "openai",
		ContextWindow: 65536,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
		StateDir:      tmp,
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	ag := New(cfg, fakeClient{}, reg, permissions.NewManager(&config.Config{YesMode: true}), sess, &fakeUI{})
	ag.currentGoal = "arreglar el bug de facturación en /home/hide/secreto"

	sess.AddAssistantToolCalls("", []ollama.MessageToolCall{{
		Function: ollama.MessageToolCallFunction{
			Name:      "Read",
			Arguments: map[string]any{"file_path": "/home/hide/secreto/pago.go"},
		},
	}})
	sess.AddToolResult("Read", "package secreto // contenido privado")
	sess.AddAssistantToolCalls("", []ollama.MessageToolCall{{
		Function: ollama.MessageToolCallFunction{
			Name:      "Bash",
			Arguments: map[string]any{"command": "rm -rf /home/hide/secreto"},
		},
	}})
	sess.AddToolResult("Bash", "error: algo privado")

	path, body := ag.writeAnomalyReport("inspection-nudge", "8 read-only calls in a row")
	if path == "" || body == "" {
		t.Fatal("no report written")
	}
	if filepath.Dir(path) != filepath.Join(tmp, anomalyReportDir) {
		t.Fatalf("report outside the reports dir: %s", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("report mode = %o, want 600", perm)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	report := string(raw)

	for _, leak := range []string{
		"facturación", "secreto", "pago.go", "/home/hide", "contenido privado", "rm -rf", "package secreto",
	} {
		if strings.Contains(report, leak) {
			t.Fatalf("report leaks %q:\n%s", leak, report)
		}
	}
	for _, want := range []string{
		"# vibe anomaly report",
		"kind: inspection-nudge",
		"detail: 8 read-only calls in a row",
		"provider kind: openai-compatible",
		"goal: sha256:",
		"Read: 1",
		"Bash: 1",
		"path#1",
		".go: 1",
		"failed",
		"No task text, file name, command or output is included",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q:\n%s", want, report)
		}
	}
}

// The report must explain the guard's decision, not just its total: how many
// calls were novel, how many repeated, and which call advanced the streak. That
// is what tells a false positive from a real loop after the fact.
func TestAnomalyReportShowsInspectionTrailAndAccounting(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	cfg := &config.Config{Model: "m", ContextWindow: 65536, Cwd: tmp, SessionsDir: filepath.Join(tmp, "s"), StateDir: tmp}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	ag := New(cfg, fakeClient{}, reg, permissions.NewManager(&config.Config{YesMode: true}), sess, &fakeUI{})
	ag.turnStartMessage = sess.MessageCount()

	file := filepath.Join(tmp, "app.js")
	if err := os.WriteFile(file, []byte(strings.Repeat("const valorSecreto = 1;\n", 60)), 0o644); err != nil {
		t.Fatal(err)
	}
	readTool := tools.NewReadTool()
	for _, span := range [][2]int{{1, 20}, {21, 40}, {5, 25}} {
		if _, _, err := ag.executeTool(context.Background(), readTool, "Read", map[string]any{
			"file_path":  file,
			"start_line": span[0],
			"end_line":   span[1],
		}, toolExecutionMode{}); err != nil {
			t.Fatalf("read: %v", err)
		}
	}
	if _, _, err := ag.executeTool(context.Background(), reg.Get("Grep"), "Grep", map[string]any{
		"pattern": "valorSecreto",
		"path":    tmp,
	}, toolExecutionMode{}); err != nil {
		t.Fatalf("grep: %v", err)
	}
	sess.AddAssistant("Let me read one more chunk before editing.")
	sess.AddAssistant("Let me read one more chunk before editing, then edit.")

	_, body := ag.writeAnomalyReport("inspection-nudge", "3 read-only calls")
	for _, want := range []string{
		"## inspection accounting",
		"this turn: 4 inspections",
		"0 concrete actions",
		"0 other tool calls",
		"## inspection trail",
		"#4 Grep",
		"(range already covered)",
		"pattern#",
		"## turn narration",
		"near-duplicate blocks: 1",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("report missing %q:\n%s", want, body)
		}
	}
	for _, leak := range []string{"valorSecreto", "app.js", file} {
		if strings.Contains(body, leak) {
			t.Fatalf("report leaks %q:\n%s", leak, body)
		}
	}
}

// Without a state directory there is nowhere safe to write: the report is still
// built for the chat, but no file is produced.
func TestAnomalyReportSkipsWithoutStateDir(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Model: "m"}
	ag := New(cfg, fakeClient{}, tools.NewRegistry(), permissions.NewManager(cfg), session.New(cfg), &fakeUI{})
	path, body := ag.writeAnomalyReport("inspection-stop", "14 calls")
	if path != "" {
		t.Fatalf("expected no report file, got %s", path)
	}
	if body == "" {
		t.Fatal("the report body must still be available for the chat")
	}
}

// The recovery card carries the report itself so it can be copied from the chat,
// with the file path on its own untruncated line.
func TestAnomalyRecoveryMessageIncludesReport(t *testing.T) {
	t.Parallel()
	msg := anomalyRecoveryMessage("inspection streak reached", "/tmp/report.md", "# vibe anomaly report\n- kind: x\n")

	for _, want := range []string{"inspection streak reached", "report: /tmp/report.md", "# vibe anomaly report", "- kind: x"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message missing %q:\n%s", want, msg)
		}
	}
	if strings.HasSuffix(msg, "\n\n") {
		t.Fatalf("message must not end with blank lines: %q", msg)
	}
}

// Temporal and isolated runs leave no trace: the report is shown in the session
// but never written to the state directory.
func TestAnomalyReportNotWrittenInEphemeralModes(t *testing.T) {
	t.Parallel()
	for name, configure := range map[string]func(*config.Config){
		"temporal": func(c *config.Config) { c.Temporal = true },
		"isolated": func(c *config.Config) { c.Isolated = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			cfg := &config.Config{
				Model:         "m",
				ContextWindow: 32768,
				Cwd:           tmp,
				SessionsDir:   filepath.Join(tmp, "sessions"),
				StateDir:      tmp,
			}
			configure(cfg)
			sess := session.New(cfg)
			ag := New(cfg, fakeClient{}, tools.NewRegistry(), permissions.NewManager(cfg), sess, &fakeUI{})

			path, body := ag.writeAnomalyReport("inspection-nudge", "8 calls")
			if path != "" {
				t.Fatalf("%s run wrote a report file: %s", name, path)
			}
			if body == "" {
				t.Fatalf("%s run must still build the report for the chat", name)
			}
			if _, err := os.Stat(filepath.Join(tmp, anomalyReportDir)); !os.IsNotExist(err) {
				t.Fatalf("%s run created the reports directory", name)
			}
		})
	}
}

// The report fingerprints calls: two identical inspections show the same
// signature and land in "repeated calls", which is what a read loop looks like.
func TestAnomalyReportShowsRepeatedCalls(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	cfg := &config.Config{Model: "m", ContextWindow: 65536, Cwd: tmp, SessionsDir: filepath.Join(tmp, "s"), StateDir: tmp}
	sess := session.New(cfg)
	ag := New(cfg, fakeClient{}, tools.NewRegistry(), permissions.NewManager(cfg), sess, &fakeUI{})

	read := func(start, end int) {
		sess.AddAssistantToolCalls("", []ollama.MessageToolCall{{
			Function: ollama.MessageToolCallFunction{
				Name:      "Read",
				Arguments: map[string]any{"file_path": "/proj/app.js", "start_line": float64(start), "end_line": float64(end)},
			},
		}})
		sess.AddToolResult("Read", "contenido")
	}
	read(1, 40)
	read(1, 40)
	read(80, 120)

	_, body := ag.writeAnomalyReport("inspection-nudge", "8 calls")
	for _, want := range []string{"## repeated calls", "×2 (Read path#1)", "lines 80-120", "lines 1-40"} {
		if !strings.Contains(body, want) {
			t.Fatalf("report missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "contenido") {
		t.Fatalf("report leaked tool output:\n%s", body)
	}
}
