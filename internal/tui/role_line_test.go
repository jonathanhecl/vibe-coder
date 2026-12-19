package tui

import (
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

func TestRoleRowsBoundDecisionShowsProviderAndModel(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:      "llama3.2:3b",
		OllamaHost: "http://localhost:11434",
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
	if cfg.DecisionEndpoint != "http://127.0.0.1:11434" {
		t.Fatalf("expected syncLegacyFields to keep DecisionEndpoint for runtime, got %q", cfg.DecisionEndpoint)
	}

	var decision *Row
	for _, row := range RoleRows(cfg) {
		if row.Label == config.RoleTitle(config.RoleDecision) {
			r := row
			decision = &r
			break
		}
	}
	if decision == nil {
		t.Fatalf("expected Decision row in RoleRows")
	}
	if decision.Plain != "[local] d3:2b" {
		t.Fatalf("Decision Plain = %q, want %q", decision.Plain, "[local] d3:2b")
	}
	if strings.Contains(decision.Plain, "http://127.0.0.1:11434") {
		t.Fatalf("did not expect raw endpoint in Decision Plain, got %q", decision.Plain)
	}

	st := NewStyleForTest(true)
	wantStyled := st.ProviderModel("local", "d3:2b")
	gotStyled := decision.Render(st)
	if gotStyled != wantStyled {
		t.Fatalf("Decision Render = %q, want %q", gotStyled, wantStyled)
	}
	if strings.Contains(gotStyled, "http://127.0.0.1:11434") {
		t.Fatalf("did not expect raw endpoint in styled Decision Render, got %q", gotStyled)
	}
}

func TestRoleRowsStandaloneDecisionEndpoint(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:            "llama3.2:3b",
		DecisionEndpoint: "http://mac-mini.local:8765",
		OllamaHost:       "http://localhost:11434",
	}

	var decision *Row
	for _, row := range RoleRows(cfg) {
		if row.Label == config.RoleTitle(config.RoleDecision) {
			r := row
			decision = &r
			break
		}
	}
	if decision == nil {
		t.Fatalf("expected Decision row in RoleRows")
	}
	if decision.Plain != "http://mac-mini.local:8765" {
		t.Fatalf("Decision Plain = %q, want %q", decision.Plain, "http://mac-mini.local:8765")
	}
	st := NewStyleForTest(true)
	wantStyled := st.BrightWhite("http://mac-mini.local:8765")
	if gotStyled := decision.Render(st); gotStyled != wantStyled {
		t.Fatalf("Decision Render = %q, want %q", gotStyled, wantStyled)
	}
}
