package config

import "testing"

func TestLegacyRAGModeAliasesToPagedHybrid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		ragMode   string
		engine    string
		wantOn    bool
		wantStyle string
	}{
		{"legacy context maps to hybrid", "context", "", true, "hybrid"},
		{"legacy chat maps to hybrid", "chat", "", true, "hybrid"},
		{"explicit engine wins", "context", "paged-pull", true, "pull"},
		{"code mode stays classic", "code", "", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &Config{RAGMode: tc.ragMode, ContextEngine: tc.engine}
			gotOn, gotStyle := cfg.PagedContextMode()
			if gotOn != tc.wantOn || gotStyle != tc.wantStyle {
				t.Fatalf("PagedContextMode() = (%t, %q), want (%t, %q)", gotOn, gotStyle, tc.wantOn, tc.wantStyle)
			}
		})
	}
}
