package config

import "testing"

func TestNormalizeCapabilityScope(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain host and port", in: "http://localhost:11434", want: "http://localhost:11434"},
		{name: "missing scheme and trailing slash", in: "127.0.0.1:11434/", want: "http://127.0.0.1:11434"},
		{name: "uppercase host and scheme", in: "HTTP://Lab.Local:8000/v1/", want: "http://lab.local:8000/v1"},
		{name: "query and fragment stripped", in: "http://a.local:11434/?x=1#f", want: "http://a.local:11434"},
		{name: "empty stays empty", in: "  ", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeCapabilityScope(tc.in); got != tc.want {
				t.Fatalf("NormalizeCapabilityScope(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestLookupCapabilityCacheScopedVsLegacy(t *testing.T) {
	byModel := map[string]bool{}
	StoreCapabilityCache(byModel, "http://a.test:11434", "Shared", true)
	StoreCapabilityCache(byModel, "http://b.test:11434/", "shared:latest", false)

	t.Run("same model name isolated per endpoint", func(t *testing.T) {
		if got, known := LookupCapabilityCache(byModel, "http://a.test:11434", "shared:latest"); !known || !got {
			t.Fatalf("endpoint A should report vision=true, got got=%t known=%t", got, known)
		}
		if got, known := LookupCapabilityCache(byModel, "http://b.test:11434", "shared"); !known || got {
			t.Fatalf("endpoint B should report vision=false, got got=%t known=%t", got, known)
		}
	})

	t.Run("unknown endpoint falls back without cross-contaminating other scope", func(t *testing.T) {
		if _, known := LookupCapabilityCache(byModel, "http://c.test:11434", "shared"); known {
			// Bare legacy entries are absent, so an unrelated endpoint must not
			// accidentally inherit endpoint A's or B's verdict via tagless scan.
			t.Fatal("endpoint C must not match endpoint A or B scoped keys")
		}
	})

	t.Run("scoped entry beats legacy bare entry and legacy remains readable", func(t *testing.T) {
		byModel["legacyonly"] = true
		byModel["shared"] = false // legacy bare entry says false
		if got, _ := LookupCapabilityCache(byModel, "http://a.test:11434", "shared"); !got {
			t.Fatal("scoped verdict must win over legacy bare key")
		}
		if got, known := LookupCapabilityCache(byModel, "http://a.test:11434", "legacyonly"); !known || !got {
			t.Fatal("legacy bare key must still be readable")
		}
	})

	t.Run("key model extraction", func(t *testing.T) {
		k := CapabilityCacheKey("http://a.test:11434", "Moondream")
		if got := CapabilityCacheModel(k); got != "moondream" {
			t.Fatalf("CapabilityCacheModel(%q) = %q, want moondream", k, got)
		}
		if got := CapabilityCacheModel("legacy-name"); got != "legacy-name" {
			t.Fatalf("legacy key passthrough failed: %q", got)
		}
	})
}

func TestRoleEndpointScopeSeparatesProviders(t *testing.T) {
	cfg := &Config{
		Model:           "shared",
		SidecarModel:    "shared",
		VisionKnown:     true,
		VisionAvailable: false,
		Providers: map[string]Provider{
			"ollama": {Name: "ollama", Kind: ProviderOllama, Endpoint: "http://main.test:11434"},
			"lab":    {Name: "lab", Kind: ProviderOllama, Endpoint: "http://lab.test:11434"},
		},
		RoleModels: map[Role]RoleModel{
			RoleMain:    {Provider: "ollama", Model: "shared"},
			RoleSidecar: {Provider: "lab", Model: "shared"},
			RoleRabbit:  {Provider: "lab", Model: "shared"},
		},
		VisionByModel: map[string]bool{},
	}
	StoreCapabilityCache(cfg.VisionByModel, "http://main.test:11434", "shared", false)
	StoreCapabilityCache(cfg.VisionByModel, "http://lab.test:11434", "shared", true)

	if cfg.RoleEndpointScope(RoleMain) == cfg.RoleEndpointScope(RoleSidecar) {
		t.Fatal("different provider endpoints must produce different role scopes")
	}
	if cfg.ModelHasVisionForRole(RoleMain, "shared") {
		t.Fatal("main role on main endpoint must see vision=false")
	}
	if !cfg.ModelHasVisionForRole(RoleRabbit, "shared") {
		t.Fatal("rabbit role on lab endpoint must see vision=true")
	}
	if !cfg.ModelHasVisionForRole(RoleSidecar, "shared") {
		t.Fatal("sidecar role on lab endpoint must see vision=true")
	}

	// An unbound sidecar runs on the main endpoint and must share main's scope.
	cfg.SidecarModel = ""
	cfg.SidecarEndpoint = ""
	cfg.RoleModels[RoleSidecar] = RoleModel{}
	if cfg.RoleEndpointScope(RoleSidecar) != cfg.RoleEndpointScope(RoleMain) {
		t.Fatal("unbound sidecar sharing main must resolve to main's scope")
	}
}
