package agent

import (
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

// Without a state directory there is nowhere safe to write: the helper reports
// nothing instead of failing the turn.
func TestAnomalyReportSkipsWithoutStateDir(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Model: "m"}
	ag := New(cfg, fakeClient{}, tools.NewRegistry(), permissions.NewManager(cfg), session.New(cfg), &fakeUI{})
	if path, body := ag.writeAnomalyReport("inspection-stop", "14 calls"); path != "" || body != "" {
		t.Fatalf("expected no report, got path=%s", path)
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
