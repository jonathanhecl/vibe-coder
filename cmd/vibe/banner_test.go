package main

import (
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// bannerRowPlain returns the plain value of the row with the given label.
func bannerRowPlain(t *testing.T, rows []tui.Row, label string) string {
	t.Helper()
	for _, row := range rows {
		if row.Label == label {
			return row.Plain
		}
	}
	t.Fatalf("missing %s row: %#v", label, rows)
	return ""
}

// bannerHasRow reports whether the banner lists a role.
func bannerHasRow(rows []tui.Row, label string) bool {
	for _, row := range rows {
		if row.Label == label {
			return true
		}
	}
	return false
}

func TestBannerRowsRoleWiring(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:        "llama3.2:3b",
		SidecarModel: "qwen3.5:4b",
		OllamaHost:   "http://localhost:11434",
	}
	rows := bannerRows(cfg, "session-123", false)

	want := []struct {
		label string
		plain string
	}{
		{"Session", "session-123"},
		{"Main", "[ollama] llama3.2:3b"},
		{"Sidecar", "[ollama] qwen3.5:4b"},
		{"Rabbit/Fast", "Fallback to Sidecar  (set it with /setmodel rabbit MODEL)"},
		{"Vision", "images try vision binding, main/sidecar, then fast  (set it with /setmodel vision MODEL)"},
		{"Embedding", "text-only retrieval (no encoder)  (set it with /setmodel embedding MODEL)"},
		{"Thinking", "default"},
	}
	if len(rows) != len(want) {
		t.Fatalf("expected %d rows, got %d: %#v", len(want), len(rows), rows)
	}
	for i, expected := range want {
		if rows[i].Label != expected.label {
			t.Fatalf("row %d label = %q, want %q", i, rows[i].Label, expected.label)
		}
		if rows[i].Plain != expected.plain {
			t.Errorf("%s = %q, want %q", expected.label, rows[i].Plain, expected.plain)
		}
	}
	// The session row stands alone and the thinking level follows the models.
	if got := bannerRowPlain(t, rows, "Thinking"); got != "default" {
		t.Fatalf("thinking row = %q", got)
	}
	for _, row := range rows[1 : len(rows)-1] {
		if row.Section != tui.RoleSection {
			t.Fatalf("%s row is not grouped under %q: %#v", row.Label, tui.RoleSection, row)
		}
	}
	if rows[0].Section != "" {
		t.Fatalf("session row must not be grouped, got %#v", rows[0])
	}
}

func TestBannerRowsSessionState(t *testing.T) {
	t.Parallel()

	base := func() *config.Config {
		return &config.Config{Model: "llama3.2:3b", OllamaHost: "http://localhost:11434"}
	}

	cfg := base()
	if got := bannerRowPlain(t, bannerRows(cfg, "session-abc", true), "Session"); got != "session-abc (resumed)" {
		t.Fatalf("resumed session = %q", got)
	}

	cfg = base()
	cfg.Temporal = true
	if got := bannerRowPlain(t, bannerRows(cfg, "session-tmp", false), "Session"); got != "session-tmp (temporal)" {
		t.Fatalf("temporal session = %q", got)
	}

	cfg = base()
	cfg.Isolated = true
	if got := bannerRowPlain(t, bannerRows(cfg, "session-iso", false), "Session"); got != "session-iso (isolated)" {
		t.Fatalf("isolated session = %q", got)
	}
}

func TestBannerRowsDecisionBound(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:         "llama3.2:3b",
		SidecarModel:  "qwen3.5:4b",
		DecisionModel: "decision-v1",
		OllamaHost:    "http://localhost:11434",
	}
	rows := bannerRows(cfg, "session-123", false)
	if got := bannerRowPlain(t, rows, "Decision"); got != "[ollama] decision-v1 (run '/yes assisted' to enable)" {
		t.Fatalf("decision row = %q", got)
	}

	cfg.AssistedYes = true
	rows = bannerRows(cfg, "session-123", false)
	if got := bannerRowPlain(t, rows, "Decision"); got != "[ollama] decision-v1 (assisted enabled)" {
		t.Fatalf("assisted decision row = %q", got)
	}
}

func TestBannerRowsSidecarDisabled(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:           "llama3.2:3b",
		SidecarModel:    "qwen3.5:4b",
		SidecarDisabled: true,
		OllamaHost:      "http://localhost:11434",
	}
	rows := bannerRows(cfg, "session-123", false)
	if got := bannerRowPlain(t, rows, "Sidecar"); got != "(disabled)" {
		t.Fatalf("disabled sidecar row = %q", got)
	}

	cfg = &config.Config{
		Model:              "llama3.2:3b",
		SidecarModel:       "qwen3.5:4b",
		SidecarSkipSession: true,
		OllamaHost:         "http://localhost:11434",
	}
	rows = bannerRows(cfg, "session-123", false)
	if got := bannerRowPlain(t, rows, "Sidecar"); got != "[ollama] qwen3.5:4b (off this session)" {
		t.Fatalf("skipped sidecar row = %q", got)
	}
}

func TestBannerRowsDecisionEndpoint(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:            "llama3.2:3b",
		DecisionEndpoint: "http://mac-mini.local:8765",
		OllamaHost:       "http://localhost:11434",
	}
	rows := bannerRows(cfg, "session-123", false)
	if got := bannerRowPlain(t, rows, "Decision"); !strings.Contains(got, "http://mac-mini.local:8765") {
		t.Fatalf("expected the decision endpoint in the banner row, got %q", got)
	}

	styled := startupBanner(cfg, "session-123", false, tui.NewStyleForTest(true), nil)
	if !strings.Contains(styled, "http://mac-mini.local:8765") {
		t.Fatalf("expected the decision endpoint in the styled banner, got:\n%s", styled)
	}
	plain := startupBanner(cfg, "session-123", false, tui.Style{}, nil)
	if !strings.Contains(plain, "http://mac-mini.local:8765") {
		t.Fatalf("expected the decision endpoint in the plain banner, got:\n%s", plain)
	}
}

func TestBannerRowsBoundDecisionOnNamedProvider(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:       "llama3.2:3b",
		AssistedYes: true,
		OllamaHost:  "http://localhost:11434",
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

	rows := bannerRows(cfg, "session-123", false)
	if got := bannerRowPlain(t, rows, "Decision"); got != "[local] d3:2b (assisted enabled)" {
		t.Fatalf("Decision row = %q, want %q", got, "[local] d3:2b (assisted enabled)")
	}

	st := tui.NewStyleForTest(true)
	styled := startupBanner(cfg, "session-123", false, st, nil)
	if !strings.Contains(styled, st.ProviderModel("local", "d3:2b")) {
		t.Fatalf("expected styled [local] d3:2b in banner, got:\n%s", styled)
	}
	if strings.Contains(styled, "http://127.0.0.1:11434") {
		t.Fatalf("did not expect raw endpoint in styled banner, got:\n%s", styled)
	}
}

func TestBannerRowsNilConfig(t *testing.T) {
	t.Parallel()

	rows := bannerRows(nil, "session-nil", false)
	// A nil config binds no role: the decision row is left out because there is
	// nothing to assist with, and the vision row stays because nothing sees.
	// The thinking row is always present, so it is counted on top of the roles.
	if len(rows) != len(config.RoleDisplayOrder)+1 {
		t.Fatalf("expected %d rows, got %d", len(config.RoleDisplayOrder)+1, len(rows))
	}
	if got := bannerRowPlain(t, rows, "Session"); got != "session-nil" {
		t.Fatalf("session row = %q", got)
	}
	if got := bannerRowPlain(t, rows, "Main"); got != "(set it with /setmodel main MODEL)" {
		t.Fatalf("main row for nil config = %q", got)
	}
}

func TestBannerRowsOffline(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:      "llama3.2:3b",
		OllamaHost: "http://localhost:11434",
		Offline:    true,
	}
	rows := bannerRows(cfg, "session-off", false)
	if got := bannerRowPlain(t, rows, "Offline"); got != "enabled (network blocked)" {
		t.Fatalf("offline row = %q", got)
	}

	plain := startupBanner(cfg, "session-off", false, tui.Style{}, nil)
	if !strings.Contains(plain, "Offline: enabled (network blocked)") {
		t.Fatalf("expected offline in plain banner, got:\n%s", plain)
	}
	styled := startupBanner(cfg, "session-off", false, tui.NewStyleForTest(true), nil)
	if !strings.Contains(styled, "enabled (network blocked)") {
		t.Fatalf("expected offline in styled banner, got:\n%s", styled)
	}
}

func TestBannerRowsVisionTag(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:         "llama3.2:3b",
		SidecarModel:  "moondream",
		OllamaHost:    "http://localhost:11434",
		VisionByModel: map[string]bool{"moondream": true},
	}
	rows := bannerRows(cfg, "session-123", false)
	if got := bannerRowPlain(t, rows, "Sidecar"); got != "[ollama] moondream  vision" {
		t.Fatalf("sidecar row = %q", got)
	}
	if got := bannerRowPlain(t, rows, "Main"); got != "[ollama] llama3.2:3b" {
		t.Fatalf("main row must not carry the tag, got %q", got)
	}
	// Fallback targets describe where a role goes, not what it runs, so they
	// stay untagged even when the fallback model can see.
	if got := bannerRowPlain(t, rows, "Rabbit/Fast"); strings.Contains(got, "vision") {
		t.Fatalf("fallback row must not carry the vision tag, got %q", got)
	}
	// The sidecar already takes images, so an unset vision role adds nothing.
	if bannerHasRow(rows, "Vision") {
		t.Fatal("did not expect a vision row while the sidecar already sees")
	}

	styled := startupBanner(cfg, "session-123", false, tui.NewStyleForTest(true), nil)
	if !strings.Contains(styled, "\x1b[38;5;45mvision\x1b[0m") {
		t.Fatalf("expected the cyan vision tag in the styled banner, got:\n%s", styled)
	}
}

func TestBannerRowsVisionRoleListing(t *testing.T) {
	t.Parallel()

	// The main model sees: an unset vision role would only repeat the routing.
	cfg := &config.Config{
		Model:           "moondream",
		OllamaHost:      "http://localhost:11434",
		VisionKnown:     true,
		VisionAvailable: true,
	}
	if bannerHasRow(bannerRows(cfg, "session-123", false), "Vision") {
		t.Fatal("did not expect a vision row while the main model sees")
	}
	if got := bannerRowPlain(t, bannerRows(cfg, "session-123", false), "Main"); got != "[ollama] moondream  vision" {
		t.Fatalf("main row = %q", got)
	}

	// Binding the vision role is an explicit choice, so it stays listed.
	cfg.RoleModels = map[config.Role]config.RoleModel{
		config.RoleVision: {Provider: config.DefaultProviderName, Model: "moondream"},
	}
	if !bannerHasRow(bannerRows(cfg, "session-123", false), "Vision") {
		t.Fatal("expected the bound vision role to stay listed")
	}

	// Nothing sees: the vision role still has something to say.
	blind := &config.Config{Model: "llama3.2:3b", OllamaHost: "http://localhost:11434"}
	if !bannerHasRow(bannerRows(blind, "session-123", false), "Vision") {
		t.Fatal("expected the vision row when no other model sees")
	}
}

func TestBannerWordmark(t *testing.T) {

	t.Parallel()

	lines := strings.Split(bannerWordmark, "\n")
	if len(lines) != 6 {
		t.Fatalf("expected 6 wordmark lines, got %d", len(lines))
	}
	if strings.Contains(bannerWordmark, "\x1b") {
		t.Fatal("wordmark must not contain ANSI escape codes")
	}
}

func TestStartupBannerDecisionAssisted(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:         "llama3.2:3b",
		DecisionModel: "decision-2b:latest",
		AssistedYes:   true,
		OllamaHost:    "http://localhost:11434",
	}

	// Styled banner: (assisted enabled) in green (\x1b[32m)
	styled := startupBanner(cfg, "session-123", false, tui.NewStyleForTest(true), nil)
	if !strings.Contains(styled, "\x1b[32m(assisted enabled)\x1b[0m") {
		t.Fatalf("expected green '(assisted enabled)' in styled banner, got:\n%s", styled)
	}
	if !strings.Contains(styled, "decision-2b:latest") {
		t.Fatalf("expected decision model in styled banner, got:\n%s", styled)
	}

	// Plain/unstyled banner
	plain := startupBanner(cfg, "session-123", false, tui.Style{}, nil)
	if !strings.Contains(plain, "(assisted enabled)") {
		t.Fatalf("expected '(assisted enabled)' in plain banner, got:\n%s", plain)
	}
}

func TestStartupBannerDecisionWithoutAssisted(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:         "llama3.2:3b",
		DecisionModel: "decision-2b:latest",
		AssistedYes:   false,
		OllamaHost:    "http://localhost:11434",
	}

	styled := startupBanner(cfg, "session-123", false, tui.NewStyleForTest(true), nil)
	if strings.Contains(styled, "(assisted enabled)") {
		t.Fatalf("did not expect '(assisted enabled)' in styled banner when AssistedYes is false, got:\n%s", styled)
	}
	if !strings.Contains(styled, "\x1b[97m(run '/yes assisted' to enable)\x1b[0m") {
		t.Fatalf("expected white '(run '/yes assisted' to enable)' in styled banner, got:\n%s", styled)
	}

	plain := startupBanner(cfg, "session-123", false, tui.Style{}, nil)
	if strings.Contains(plain, "(assisted enabled)") {
		t.Fatalf("did not expect '(assisted enabled)' in plain banner when AssistedYes is false, got:\n%s", plain)
	}
	if !strings.Contains(plain, "(run '/yes assisted' to enable)") {
		t.Fatalf("expected '(run '/yes assisted' to enable)' in plain banner, got:\n%s", plain)
	}
}

func TestStartupBannerOfflineModels(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:            "main-model",
		SidecarModel:     "helper",
		DecisionEndpoint: "http://decision.local",
		AssistedYes:      true,
	}
	offline := map[config.Role]bool{
		config.RoleMain:     true,
		config.RoleDecision: true,
	}
	style := tui.NewStyleForTest(true)
	styled := startupBanner(cfg, "session-offline", false, style, offline)

	if !strings.Contains(styled, style.Red("[ollama] main-model (offline)")) {
		t.Fatalf("expected the main model in red with an (offline) suffix, got:\n%s", styled)
	}
	// The offline marker wraps the whole value, so the assisted hint baked
	// into the decision row's plain text stays inside the red span.
	if !strings.Contains(styled, style.Red("http://decision.local (assisted enabled) (offline)")) {
		t.Fatalf("expected the decision endpoint in red with an (offline) suffix, got:\n%s", styled)
	}
	if strings.Contains(styled, style.Red("[ollama] helper")) {
		t.Fatalf("did not expect the sidecar to be marked offline, got:\n%s", styled)
	}

	plain := startupBanner(cfg, "session-offline", false, tui.Style{}, offline)
	if !strings.Contains(plain, "- Main: [ollama] main-model (offline)\n") {
		t.Fatalf("expected (offline) on the main row without color, got:\n%s", plain)
	}
	if !strings.Contains(plain, "- Decision: http://decision.local (assisted enabled) (offline)\n") {
		t.Fatalf("expected (offline) on the decision row without color, got:\n%s", plain)
	}
	if !strings.Contains(plain, "- Sidecar: [ollama] helper\n") {
		t.Fatalf("expected the sidecar row to stay unchanged, got:\n%s", plain)
	}
}

func TestStartupBannerStylesRoleValues(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:        "llama3.2:3b",
		SidecarModel: "qwen3.5:4b",
		OllamaHost:   "http://localhost:11434",
	}
	styled := startupBanner(cfg, "session-123", false, tui.NewStyleForTest(true), nil)

	// Provider stays gray while the model stays bright white.
	if !strings.Contains(styled, "\x1b[90m[ollama]\x1b[0m \x1b[97mllama3.2:3b\x1b[0m") {
		t.Fatalf("expected a gray provider and white model in the styled banner, got:\n%s", styled)
	}
	// The unset-role hint is highlighted in green.
	if !strings.Contains(styled, "\x1b[32m(set it with /setmodel rabbit MODEL)\x1b[0m") {
		t.Fatalf("expected a green hint for the rabbit role, got:\n%s", styled)
	}
}
