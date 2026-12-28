package llm

import (
	"encoding/json"
	"testing"
)

func TestModelCapabilities(t *testing.T) {
	t.Parallel()
	m := Model{
		Name:         "test:7b",
		Capabilities: NormalizeCapabilities([]string{"Completion", "TOOLS"}, []string{"vision", "tools", "Thinking", "embedding", "decision"}),
	}
	if !m.SupportsCompletion() || !m.SupportsTools() || !m.SupportsVision() || !m.SupportsThinking() || !m.SupportsEmbedding() || !m.SupportsDecision() {
		t.Fatalf("expected all capabilities true, got %+v", m.Capabilities)
	}
	if m.Supports("audio") {
		t.Fatalf("expected audio false")
	}
}

func TestLookupVision(t *testing.T) {
	t.Parallel()
	byModel := map[string]bool{
		"llama3:latest": true,
		"qwen3:8b":      false,
		"dup:1b":        true,
		"dup:3b":        false,
	}
	cases := []struct {
		name      string
		wantAvail bool
		wantKnown bool
	}{
		{"llama3", true, true},
		{"llama3:latest", true, true},
		{"qwen3:8b", false, true},
		{"qwen3:14b", false, false}, // explicit tag never borrows sibling
		{"dup", false, false},       // ambiguous across tags
		{"missing", false, false},
		{"", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			avail, known := LookupVision(byModel, tc.name)
			if avail != tc.wantAvail || known != tc.wantKnown {
				t.Fatalf("LookupVision(%q) = (%t, %t), want (%t, %t)", tc.name, avail, known, tc.wantAvail, tc.wantKnown)
			}
		})
	}
}

func TestMatchModelAndFilterTools(t *testing.T) {
	t.Parallel()
	models := []Model{
		{Name: "alpha:latest", Capabilities: []string{"completion"}},
		{Name: "beta:8b", Capabilities: []string{"completion", "tools"}},
	}
	if got := MatchModel(models, "ALPHA"); got == nil || got.Name != "alpha:latest" {
		t.Fatalf("expected alpha:latest, got %+v", got)
	}
	if got := MatchModel(models, "gamma"); got != nil {
		t.Fatalf("expected nil, got %+v", got)
	}
	toolModels := FilterToolCapableModels(models)
	if len(toolModels) != 1 || toolModels[0].Name != "beta:8b" {
		t.Fatalf("unexpected tool-capable models: %+v", toolModels)
	}
}

func TestThinkSettingRoundTripAndResolve(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		level     string
		noThink   bool
		known     bool
		supported bool
		wantJSON  string
		wantNil   bool
	}{
		{"explicit level wins", "high", true, true, false, `"high"`, false},
		{"explicit off", "off", false, true, true, `false`, false},
		{"noThink flag", "", true, true, true, `false`, false},
		{"known unsupported omitted", "", false, true, false, ``, true},
		{"default on", "", false, false, false, `true`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ResolveThinkSetting(tc.level, tc.noThink, tc.known, tc.supported)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("expected nil, got %+v", got)
				}
				return
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tc.wantJSON {
				t.Fatalf("got %s, want %s", raw, tc.wantJSON)
			}
			var decoded ThinkSetting
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("unmarshal %s: %v", raw, err)
			}
		})
	}
}
