package slash

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

func TestStatusAliases(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{Model: "llama3.2:3b", ContextWindow: 32768, Cwd: tmp, SessionsDir: tmp}
	s := session.New(cfg)

	for _, cmd := range []string{"/status", "/info"} {
		out := &bytes.Buffer{}
		ctx := &Ctx{Cfg: cfg, Session: s, Agent: &fakePlanAgent{}, Out: out}
		handled, shouldExit, err := Dispatch(ctx, cmd)
		if err != nil || !handled || shouldExit {
			t.Fatalf("%s: handled=%t exit=%t err=%v", cmd, handled, shouldExit, err)
		}
		if !strings.Contains(out.String(), "Main: [ollama] llama3.2:3b") {
			t.Fatalf("%s: expected model line, got %q", cmd, out.String())
		}
	}
}

func TestStatusStyledUsesBannerLayout(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:           "llama3.2:3b",
		OllamaHost:      "http://mac-mini.local:11434",
		UI:              "tui",
		OllamaHideThink: true,
		ContextWindow:   32768,
		Cwd:             tmp,
		SessionsDir:     tmp,
	}
	s := session.New(cfg)
	out := &bytes.Buffer{}
	ctx := &Ctx{Cfg: cfg, Session: s, Agent: &fakePlanAgent{}, Out: out}

	writeStatus(ctx, tui.NewStyleForTest(true))
	rendered := out.String()
	if !strings.Contains(rendered, "\x1b[") {
		t.Fatalf("expected ANSI styling, got %q", rendered)
	}
	for _, want := range []string{"status", "llama3.2:3b", "[ollama]", "tui", "Hide think", "on"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("expected %q in styled status, got %q", want, rendered)
		}
	}
	// The model rows are grouped under the same section as in the intro, as
	// indented bullets, so the rest of the table keeps a narrow label column.
	if !strings.Contains(rendered, tui.RoleSection) {
		t.Fatalf("expected the %q section in styled status, got %q", tui.RoleSection, rendered)
	}
	if !strings.Contains(rendered, "    \x1b[90m- \x1b[0m") {
		t.Fatalf("expected indented role bullets in styled status, got %q", rendered)
	}
	if strings.Contains(rendered, "\n  \x1b[1m\x1b[36mMain") {
		t.Fatalf("role rows must be bullets, not flat rows, got %q", rendered)
	}
	// Provider endpoints belong to /providers.
	if strings.Contains(rendered, "mac-mini.local") {
		t.Fatalf("did not expect the provider endpoint in status, got %q", rendered)
	}
}

func TestStatusAssistedReflectsEffectiveMode(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "llama3.2:3b",
		DecisionModel: "decision:v1",
		AssistedYes:   true,
		ContextWindow: 32768,
		Cwd:           tmp,
		SessionsDir:   tmp,
		PermFile:      filepath.Join(tmp, "permissions.json"),
	}
	s := session.New(cfg)
	perm := permissions.NewManager(cfg)

	// The manager starts assisted because the config enables it...
	if !perm.AssistedMode() {
		t.Fatal("expected the manager to start in assisted mode")
	}
	// ...but a decision-model failure can disable it at runtime while cfg keeps ASSISTED_YES.
	perm.SetAssistedMode(false)
	out := &bytes.Buffer{}
	ctx := &Ctx{Cfg: cfg, Session: s, Perm: perm, Agent: &fakePlanAgent{}, Out: out}
	writeStatus(ctx, tui.NewStyleForTest(false))
	if !strings.Contains(out.String(), "Assisted: off") {
		t.Fatalf("expected effective assisted off, got %q", out.String())
	}
	if strings.Contains(out.String(), "Assisted: on") {
		t.Fatalf("expected assisted not marked on, got %q", out.String())
	}

	perm.SetAssistedMode(true)
	out.Reset()
	writeStatus(ctx, tui.NewStyleForTest(false))
	if !strings.Contains(out.String(), "Assisted: on (decision model)") {
		t.Fatalf("expected effective assisted on, got %q", out.String())
	}
}

func TestStatusAssistedFallsBackToConfigWithoutManager(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "llama3.2:3b",
		DecisionModel: "decision:v1",
		AssistedYes:   true,
		ContextWindow: 32768,
		Cwd:           tmp,
		SessionsDir:   tmp,
	}
	s := session.New(cfg)
	out := &bytes.Buffer{}
	ctx := &Ctx{Cfg: cfg, Session: s, Agent: &fakePlanAgent{}, Out: out}

	writeStatus(ctx, tui.NewStyleForTest(false))
	if !strings.Contains(out.String(), "Assisted: on (decision model)") {
		t.Fatalf("expected assisted on from config, got %q", out.String())
	}
}

func TestStatusShowsDecisionEndpoint(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:            "llama3.2:3b",
		DecisionEndpoint: "http://mac-mini.local:8765",
		AssistedYes:      true,
		ContextWindow:    32768,
		Cwd:              tmp,
		SessionsDir:      tmp,
	}
	s := session.New(cfg)
	out := &bytes.Buffer{}
	ctx := &Ctx{Cfg: cfg, Session: s, Agent: &fakePlanAgent{}, Out: out}

	writeStatus(ctx, tui.NewStyleForTest(false))
	rendered := out.String()
	if !strings.Contains(rendered, "Decision: http://mac-mini.local:8765") {
		t.Fatalf("expected endpoint in status, got %q", rendered)
	}
	if !strings.Contains(rendered, "Assisted: on") {
		t.Fatalf("expected assisted on with endpoint configured, got %q", rendered)
	}
}

func TestStatusMarksVisionRoleModel(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "llama3.2:3b",
		ContextWindow: 32768,
		Cwd:           tmp,
		SessionsDir:   tmp,
		VisionByModel: map[string]bool{"moondream": true},
		RoleModels: map[config.Role]config.RoleModel{
			config.RoleMain:   {Provider: "ollama", Model: "llama3.2:3b"},
			config.RoleVision: {Provider: "ollama", Model: "moondream"},
		},
	}
	s := session.New(cfg)
	out := &bytes.Buffer{}
	ctx := &Ctx{Cfg: cfg, Session: s, Agent: &fakePlanAgent{}, Out: out}

	writeStatus(ctx, tui.NewStyleForTest(false))
	rendered := out.String()
	if !strings.Contains(rendered, "Vision: [ollama] moondream  vision") {
		t.Fatalf("expected the vision role row to carry the tag, got %q", rendered)
	}
	if !strings.Contains(rendered, "Sidecar: Fallback to Main") {
		t.Fatalf("expected the unset sidecar row to show its fallback, got %q", rendered)
	}
}

func TestStatusShowsHiddenThinkingAndUI(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:           "llama3.2:3b",
		UI:              "tui",
		OllamaHideThink: true,
		ContextWindow:   32768,
		Cwd:             tmp,
		SessionsDir:     tmp,
	}
	s := session.New(cfg)
	out := &bytes.Buffer{}
	ctx := &Ctx{Cfg: cfg, Session: s, Agent: &fakePlanAgent{}, Out: out}

	writeStatus(ctx, tui.NewStyleForTest(false))
	rendered := out.String()
	if !strings.Contains(rendered, "UI: tui") {
		t.Fatalf("expected UI line, got %q", rendered)
	}
	if !strings.Contains(rendered, "Hide think: on") {
		t.Fatalf("expected hidden-thinking line, got %q", rendered)
	}
}

func TestStatusShowsBoundDecisionProviderAndModel(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "llama3.2:3b",
		ContextWindow: 32768,
		Cwd:           tmp,
		SessionsDir:   tmp,
	}
	if err := cfg.AddProvider(config.Provider{
		Name:     "local",
		Kind:     config.ProviderOllama,
		Endpoint: "http://127.0.0.1:11434",
	}); err != nil {
		t.Fatalf("AddProvider: %v", err)
	}
	if err := cfg.SetRoleModel(config.RoleDecision, "local", "d3:2b"); err != nil {
		t.Fatalf("SetRoleModel: %v", err)
	}
	s := session.New(cfg)
	out := &bytes.Buffer{}
	ctx := &Ctx{Cfg: cfg, Session: s, Agent: &fakePlanAgent{}, Out: out}

	writeStatus(ctx, tui.NewStyleForTest(false))
	rendered := out.String()
	if !strings.Contains(rendered, "Decision: [local] d3:2b") {
		t.Fatalf("expected bound decision provider and model in status, got %q", rendered)
	}
	if strings.Contains(rendered, "http://127.0.0.1:11434") {
		t.Fatalf("did not expect raw decision endpoint in status, got %q", rendered)
	}
}
