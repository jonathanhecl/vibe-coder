package config

import "testing"

func TestRabbitFallbackSkipsDisabledSidecar(t *testing.T) {
	cases := []struct {
		name            string
		sidecarDisabled bool
		skipSession     bool
		wantLanded      Role
		wantModel       string
	}{
		{
			name:       "enabled sidecar is preferred for rabbit",
			wantLanded: RoleSidecar,
			wantModel:  "side-model",
		},
		{
			name:            "sidecar off skips sidecar and lands on main",
			sidecarDisabled: true,
			wantLanded:      RoleMain,
			wantModel:       "main-model",
		},
		{
			name:        "sidecar skip session also skips sidecar",
			skipSession: true,
			wantLanded:  RoleMain,
			wantModel:   "main-model",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{
				Model:              "main-model",
				SidecarModel:       "side-model",
				SidecarDisabled:    tc.sidecarDisabled,
				SidecarSkipSession: tc.skipSession,
			}
			_, model, landed, ok := cfg.FallbackRoleModel(RoleRabbit)
			if !ok || landed != tc.wantLanded || model != tc.wantModel {
				t.Fatalf("FallbackRoleModel(RoleRabbit) = (%q, %q, %v), want landed=%q model=%q ok=true", landed, model, ok, tc.wantLanded, tc.wantModel)
			}
		})
	}
}

func TestDecisionRoleDoesNotPromiseFallbackItDoesNotUse(t *testing.T) {
	cfg := &Config{Model: "main-model", SidecarModel: "side-model"}
	if _, _, landed, ok := cfg.FallbackRoleModel(RoleDecision); ok {
		t.Fatalf("expected unbound Decision to report no fallback model, landed on %q", landed)
	}
	st := cfg.RoleStatus(RoleDecision)
	if st.Fallback || st.Landed != "" {
		t.Fatalf("expected RoleStatus(RoleDecision) without Fallback, got %+v", st)
	}
	if st.Note != RoleBehaviorNote(RoleDecision) || st.Note == "" {
		t.Fatalf("expected explicit behavior note, got %+v", st)
	}
}
