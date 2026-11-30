package slash

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/metrics"
	"github.com/jonathanhecl/vibe-coder/internal/session"
)

type analysisAgent struct {
	fakePlanAgent
	summary metrics.Summary
	path    string
}

func (a *analysisAgent) MetricsSummary() metrics.Summary { return a.summary }
func (a *analysisAgent) MetricsPath() string             { return a.path }

func TestSessionAnalysisReportsMessagesTokensAndTools(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "llama3.2:3b",
		ContextWindow: 1000,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	s := session.New(cfg)
	s.AddUser("hola")
	s.AddAssistant("respuesta")
	s.AddToolResult("Bash", "ok")
	s.AddToolResult("Read", "file")
	s.AddToolResult("Bash", "ok again")

	var out bytes.Buffer
	ctx := &Ctx{
		Cfg:     cfg,
		Session: s,
		Agent: &analysisAgent{summary: metrics.Summary{
			Requests:         3,
			PromptTokens:     1000,
			CompletionTokens: 500,
			EvalMS:           1000,
			PromptEvalMS:     500,
			WallMS:           2000,
			Errors:           1,
			Compactions:      1,
		}},
		Out: &out,
	}

	before := s.ID()
	handled, _, err := Dispatch(ctx, "/session")
	if err != nil || !handled {
		t.Fatalf("unexpected /session result: handled=%t err=%v", handled, err)
	}
	got := out.String()
	for _, want := range []string{
		"Messages", "Tokens", "Performance", "Tools",
		"User: 1", "Assistant: 1", "Tool results: 3",
		"Prompt: 1000", "Completion: 500",
		"500.0 tok/s", "Requests: 3",
		"Bash: 2", "Read: 1",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected /session output to contain %q, got:\n%s", want, got)
		}
	}
	if s.ID() != before {
		t.Fatalf("/session must not switch sessions, got %s", s.ID())
	}
}

func TestSessionAnalysisWorksWithoutMetrics(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{Model: "m", Cwd: tmp, SessionsDir: filepath.Join(tmp, "sessions")}
	s := session.New(cfg)
	s.AddUser("hola")

	var out bytes.Buffer
	ctx := &Ctx{Cfg: cfg, Session: s, Agent: &fakePlanAgent{}, Out: &out}
	if _, _, err := Dispatch(ctx, "/session"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out.String(), "n/a (no requests yet)") {
		t.Fatalf("expected the no-metrics note, got:\n%s", out.String())
	}
}
