package slash

import (
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

func TestCachedModelsExtractsNamesFromScopedKeys(t *testing.T) {
	vision := map[string]bool{}
	config.StoreCapabilityCache(vision, "http://a.test:11434", "Moondream", true)
	config.StoreCapabilityCache(vision, "http://b.test:11434", "moondream:latest", false)
	vision["legacy-tool"] = true

	ctx := &Ctx{Cfg: &config.Config{VisionByModel: vision}}
	models := ctx.cachedModels()

	seen := map[string]bool{}
	for _, m := range models {
		if strings.Contains(m.Name, "http") || strings.Contains(m.Name, "\x00") {
			t.Fatalf("scoped cache key leaked into model picker name: %q", m.Name)
		}
		seen[m.Name] = true
	}
	if !seen["moondream"] || !seen["moondream:latest"] || !seen["legacy-tool"] {
		t.Fatalf("expected model names extracted from scoped and legacy keys, got %#v", seen)
	}
}

func TestRefreshCapabilityFlagsUsesRoleEndpointScope(t *testing.T) {
	cfg := &config.Config{
		Model:         "shared",
		Providers:     map[string]config.Provider{"ollama": {Name: "ollama", Kind: config.ProviderOllama, Endpoint: "http://main.test:11434"}},
		RoleModels:    map[config.Role]config.RoleModel{config.RoleMain: {Provider: "ollama", Model: "shared"}},
		VisionByModel: map[string]bool{},
	}
	// Another server cached a false verdict for the same model name; main's own
	// endpoint says true and must win for the main role.
	config.StoreCapabilityCache(cfg.VisionByModel, "http://other.test:11434", "shared", false)
	config.StoreCapabilityCache(cfg.VisionByModel, "http://main.test:11434", "shared", true)

	ctx := &Ctx{Cfg: cfg}
	refreshCapabilityFlags(ctx, config.RoleMain, "shared")
	if !cfg.VisionKnown || !cfg.VisionAvailable {
		t.Fatalf("expected main role flags from main endpoint, got known=%t available=%t", cfg.VisionKnown, cfg.VisionAvailable)
	}
}
