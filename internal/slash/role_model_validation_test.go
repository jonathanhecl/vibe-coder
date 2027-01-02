package slash

import (
	"bytes"
	"context"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

type showCapableLister struct {
	shown map[string]llm.Model
}

func (s *showCapableLister) Tags(context.Context) ([]llm.Model, error) {
	out := make([]llm.Model, 0, len(s.shown))
	for _, m := range s.shown {
		out = append(out, m)
	}
	return out, nil
}

func (s *showCapableLister) Show(_ context.Context, name string) (llm.Model, error) {
	if m, ok := s.shown[name]; ok {
		return m, nil
	}
	return llm.Model{Name: name, Capabilities: []string{"completion"}, CapabilitiesKnown: true}, nil
}

func TestResolveModelChoiceByNameKeepsCapabilities(t *testing.T) {
	models := []llm.Model{
		{Name: "qwen3.5:4b", Capabilities: []string{"tools"}, CapabilitiesKnown: true},
		{Name: "Moondream", Capabilities: []string{"vision"}, CapabilitiesKnown: true},
	}
	m, ok := resolveModelChoice("moondream", models)
	if !ok {
		t.Fatal("expected case-insensitive name match")
	}
	if m.Name != "Moondream" || !m.CapabilitiesKnown || !m.SupportsVision() {
		t.Fatalf("expected full model metadata preserved, got %+v", m)
	}
}

func TestApplyRoleModelProbesCapabilitiesBeforeBindingVision(t *testing.T) {
	provider := config.Provider{Name: config.DefaultProviderName, Kind: config.ProviderOllama}

	cases := []struct {
		name      string
		modelName string
		caps      []string
		wantBound bool
	}{
		{
			name:      "typed text-only model is rejected for vision",
			modelName: "qwen3.5:4b",
			caps:      []string{"completion", "tools"},
			wantBound: false,
		},
		{
			name:      "typed vision model is probed and accepted",
			modelName: "llava:latest",
			caps:      []string{"completion", "vision"},
			wantBound: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Model:     "qwen3.5:4b",
				Providers: map[string]config.Provider{config.DefaultProviderName: provider},
			}
			lister := &showCapableLister{shown: map[string]llm.Model{
				tc.modelName: {Name: tc.modelName, Capabilities: tc.caps, CapabilitiesKnown: true},
			}}
			var out bytes.Buffer
			c := &Ctx{Cfg: cfg, Out: &out, DefaultLister: lister}

			// Bare name (no capabilities attached), as typed by a user.
			err := c.applyRoleModel(provider, config.RoleVision, llm.Model{Name: tc.modelName})
			if err != nil {
				t.Fatalf("applyRoleModel returned error: %v", err)
			}
			got := cfg.RoleModelName(config.RoleVision)
			if tc.wantBound && got != tc.modelName {
				t.Fatalf("expected vision role bound to %q, got %q (out=%s)", tc.modelName, got, out.String())
			}
			if !tc.wantBound {
				if got != "" {
					t.Fatalf("expected text-only model NOT bound to vision, got %q", got)
				}
				if !bytes.Contains(out.Bytes(), []byte("Nothing changed.")) {
					t.Fatalf("expected clear rejection message, got %q", out.String())
				}
			}
		})
	}
}
