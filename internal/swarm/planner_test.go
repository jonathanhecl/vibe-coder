package swarm

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

type noopClient struct{}

func (noopClient) Chat(context.Context, llm.ChatRequest) (<-chan llm.Chunk, error) { return nil, nil }
func (noopClient) ChatSync(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{}, nil
}
func (noopClient) Tags(context.Context) ([]llm.Model, error)            { return nil, nil }
func (noopClient) Version(context.Context) (string, error)              { return "test", nil }
func (noopClient) Pull(context.Context, string, func(llm.PullEvent)) error { return nil }

func makeProbe(host, model string, residency ResidencyKind, tokSec float64, ttft time.Duration, coResKnown, coResSafe bool) ModelProbe {
	hk := CanonicalHostKey(host)
	return ModelProbe{
		HostKey:          hk,
		Model:            model,
		Reachable:        true,
		Healthy:          true,
		Residency:        residency,
		TokensPerSec:     tokSec,
		TTFT:             ttft,
		CoResidencyKnown: coResKnown,
		CoResidencySafe:  coResSafe,
	}
}

func TestBuildPlanPhasedRoleOrderAndMerge(t *testing.T) {
	t.Parallel()
	mainEP := ModelEndpoint{Client: noopClient{}, Model: "qwen-32b", EndpointKey: "http://localhost:11434", Label: "main"}
	speedEP := ModelEndpoint{Client: noopClient{}, Model: "qwen-7b", EndpointKey: "http://127.0.0.1:11434/v1", Label: "speed"}

	probes := map[string]ModelProbe{
		ProbeKey(CanonicalHostKey(mainEP.EndpointKey), mainEP.Model):   makeProbe(mainEP.EndpointKey, mainEP.Model, ResidencyGPU, 28, 800*time.Millisecond, true, false),
		ProbeKey(CanonicalHostKey(speedEP.EndpointKey), speedEP.Model): makeProbe(speedEP.EndpointKey, speedEP.Model, ResidencyGPU, 60, 400*time.Millisecond, true, false),
	}

	specs := []TaskSpec{
		{ID: "ver-1", Role: RoleVerifier, Tier: TierAuto},
		{ID: "auth-1", Role: RoleAuthor, Tier: TierAuto},
		{ID: "read-speed-1", Role: RoleReader, Tier: TierAuto},
		{ID: "read-speed-2", Role: RoleReader, Tier: TierAuto},
		{ID: "read-main", Role: RoleReader, Tier: TierMain},
	}

	plan := BuildPlan(specs, mainEP, speedEP, probes, PlanConfig{EnvEndpointParallel: 2, MaxBatchWorkers: 4})
	if plan.Profile != ProfilePhased {
		t.Fatalf("expected ProfilePhased, got %q (note=%q)", plan.Profile, plan.PlanNote)
	}
	if len(plan.Phases) != 3 {
		t.Fatalf("expected 3 phases (readers/speed -> readers+authors/main -> verifiers/speed), got %d: %+v", len(plan.Phases), plan.Phases)
	}
	if plan.Phases[0].Label != "readers/speed" || len(plan.Phases[0].Indices) != 2 {
		t.Fatalf("unexpected phase 1: %+v", plan.Phases[0])
	}
	if plan.Phases[1].Label != "readers+authors/main" || len(plan.Phases[1].Indices) != 2 {
		t.Fatalf("expected main reader merged with main author in phase 2, got %+v", plan.Phases[1])
	}
	if plan.Phases[2].Label != "verifiers/speed" || len(plan.Phases[2].Indices) != 1 || plan.Phases[2].Indices[0] != 0 {
		t.Fatalf("expected verifier after author in phase 3, got %+v", plan.Phases[2])
	}
	// Main at 28 tok/s must NOT scale above 1.
	if got := plan.HostParallel[CanonicalHostKey(mainEP.EndpointKey)]; got != 1 {
		t.Fatalf("expected host parallel clamped to 1 at 28 tok/s, got %d", got)
	}
}

func TestBuildPlanCollapseHeuristicAndExplicitTierSpeed(t *testing.T) {
	t.Parallel()
	mainEP := ModelEndpoint{Client: noopClient{}, Model: "qwen-32b", EndpointKey: "http://localhost:11434", Label: "main"}
	speedEP := ModelEndpoint{Client: noopClient{}, Model: "qwen-7b", EndpointKey: "http://localhost:11434", Label: "speed"}

	mainP := makeProbe(mainEP.EndpointKey, mainEP.Model, ResidencyGPU, 26, 900*time.Millisecond, true, false)
	mainP.LoadDuration = 8 * time.Second
	speedP := makeProbe(speedEP.EndpointKey, speedEP.Model, ResidencyGPU, 45, 500*time.Millisecond, true, false)
	probes := map[string]ModelProbe{
		ProbeKey(mainP.HostKey, mainP.Model):   mainP,
		ProbeKey(speedP.HostKey, speedP.Model): speedP,
	}

	// Single auto speed task + heavy load latency collapses to single-model main.
	autoSpecs := []TaskSpec{
		{ID: "r1", Role: RoleReader, Tier: TierAuto},
		{ID: "a1", Role: RoleAuthor, Tier: TierAuto},
	}
	plan := BuildPlan(autoSpecs, mainEP, speedEP, probes, PlanConfig{})
	if plan.Profile != ProfileSingleModel {
		t.Fatalf("expected ProfileSingleModel collapse, got %q (note=%q)", plan.Profile, plan.PlanNote)
	}
	if plan.Routed[0].Model != mainEP.Model || plan.OrigTiers[0] != TierSpeed {
		t.Fatalf("expected auto reader collapsed speed->main, got model=%q origTier=%q", plan.Routed[0].Model, plan.OrigTiers[0])
	}
	if !strings.Contains(plan.PlanNote, "collapsed speed->main") {
		t.Fatalf("expected collapse note, got %q", plan.PlanNote)
	}

	// Explicit TierSpeed must NOT be collapsed when speed is healthy.
	explicitSpecs := []TaskSpec{
		{ID: "r1", Role: RoleReader, Tier: TierSpeed},
		{ID: "a1", Role: RoleAuthor, Tier: TierAuto},
	}
	plan2 := BuildPlan(explicitSpecs, mainEP, speedEP, probes, PlanConfig{})
	if plan2.Profile != ProfilePhased {
		t.Fatalf("expected explicit TierSpeed to stay phased, got %q (note=%q)", plan2.Profile, plan2.PlanNote)
	}
	if plan2.Routed[0].Model != speedEP.Model {
		t.Fatalf("expected explicit TierSpeed preserved, got %q", plan2.Routed[0].Model)
	}
}

func TestBuildPlanSequentialClampsAndTurnCap(t *testing.T) {
	t.Parallel()
	mainEP := ModelEndpoint{Client: noopClient{}, Model: "llama-70b", EndpointKey: "http://localhost:11434", Label: "main"}
	speedEP := ModelEndpoint{Client: noopClient{}, Model: "llama-8b", EndpointKey: "http://localhost:11434", Label: "speed"}

	cases := []struct {
		name      string
		probe     ModelProbe
		wantCap   bool
		wantSubstr string
	}{
		{
			name:       "cpu offload caps turns",
			probe:      makeProbe(mainEP.EndpointKey, mainEP.Model, ResidencyCPU, 15, time.Second, true, false),
			wantCap:    true,
			wantSubstr: "CPU offload",
		},
		{
			name: "mixed VRAM under 70%",
			probe: func() ModelProbe {
				p := makeProbe(mainEP.EndpointKey, mainEP.Model, ResidencyMixed, 18, time.Second, true, true)
				p.SizeBytes = 100
				p.SizeVRAMBytes = 60
				return p
			}(),
			wantCap:    false,
			wantSubstr: "mixed VRAM 60%",
		},
		{
			name:       "slow tok/s under 12",
			probe:      makeProbe(mainEP.EndpointKey, mainEP.Model, ResidencyGPU, 10.5, time.Second, true, true),
			wantCap:    false,
			wantSubstr: "10.5 tok/s",
		},
		{
			name:       "very slow tok/s under 8 caps turns",
			probe:      makeProbe(mainEP.EndpointKey, mainEP.Model, ResidencyGPU, 6.2, time.Second, true, true),
			wantCap:    true,
			wantSubstr: "6.2 tok/s",
		},
		{
			name:       "high TTFT over 5s",
			probe:      makeProbe(mainEP.EndpointKey, mainEP.Model, ResidencyGPU, 25, 6*time.Second, true, true),
			wantCap:    false,
			wantSubstr: "TTFT 6s",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probes := map[string]ModelProbe{ProbeKey(tc.probe.HostKey, tc.probe.Model): tc.probe}
			specs := []TaskSpec{
				{ID: "v1", Role: RoleVerifier, Tier: TierMain, MaxTurns: 6},
				{ID: "a1", Role: RoleAuthor, Tier: TierMain, MaxTurns: 6},
			}
			plan := BuildPlan(specs, mainEP, speedEP, probes, PlanConfig{EnvEndpointParallel: 4, MaxBatchWorkers: 4})
			if plan.Profile != ProfileSequential {
				t.Fatalf("expected ProfileSequential, got %q", plan.Profile)
			}
			if plan.MaxWorkers != 1 || plan.HostParallel[CanonicalHostKey(mainEP.EndpointKey)] != 1 {
				t.Fatalf("expected 1x clamp, got maxWorkers=%d hostParallel=%v", plan.MaxWorkers, plan.HostParallel)
			}
			if !strings.Contains(plan.PlanNote, tc.wantSubstr) {
				t.Fatalf("expected %q in note %q", tc.wantSubstr, plan.PlanNote)
			}
			if tc.wantCap && plan.MaxTurns[0] != 4 {
				t.Fatalf("expected turns capped to 4, got %d", plan.MaxTurns[0])
			}
			if !tc.wantCap && plan.MaxTurns[0] != 6 {
				t.Fatalf("expected turns unchanged at 6, got %d", plan.MaxTurns[0])
			}
			// Sequential phase must order author before verifier.
			if len(plan.Phases) != 1 || plan.Phases[0].Indices[0] != 1 || plan.Phases[0].Indices[1] != 0 {
				t.Fatalf("expected author before verifier in sequential phase, got %+v", plan.Phases)
			}
		})
	}
}

func TestBuildPlanScaleUpGating(t *testing.T) {
	t.Parallel()
	mainEP := ModelEndpoint{Client: noopClient{}, Model: "m", EndpointKey: "http://host-a:11434", Label: "main"}
	speedEP := ModelEndpoint{Client: noopClient{}, Model: "s", EndpointKey: "http://host-b:11434", Label: "speed"}

	// Tier 1: GPU, 40 tok/s, TTFT 800ms, envCap=4 -> capped at 2.
	probes := map[string]ModelProbe{
		ProbeKey(CanonicalHostKey(mainEP.EndpointKey), "m"):  makeProbe(mainEP.EndpointKey, "m", ResidencyGPU, 40, 800*time.Millisecond, true, true),
		ProbeKey(CanonicalHostKey(speedEP.EndpointKey), "s"): makeProbe(speedEP.EndpointKey, "s", ResidencyGPU, 85, 300*time.Millisecond, true, true),
	}
	specs := []TaskSpec{
		{ID: "r1", Role: RoleReader, Tier: TierAuto},
		{ID: "a1", Role: RoleAuthor, Tier: TierAuto},
	}
	plan := BuildPlan(specs, mainEP, speedEP, probes, PlanConfig{EnvEndpointParallel: 4, MaxBatchWorkers: 4})
	if plan.Profile != ProfileParallel {
		t.Fatalf("expected ProfileParallel, got %q", plan.Profile)
	}
	if got := plan.HostParallel[CanonicalHostKey(mainEP.EndpointKey)]; got != 2 {
		t.Fatalf("expected 40 tok/s GPU host scaled to 2, got %d", got)
	}
	if got := plan.HostParallel[CanonicalHostKey(speedEP.EndpointKey)]; got != 4 {
		t.Fatalf("expected 85 tok/s GPU host scaled to 4, got %d", got)
	}

	// TTFT > 1.5s blocks scale-up even at 85 tok/s.
	probes[ProbeKey(CanonicalHostKey(speedEP.EndpointKey), "s")] = makeProbe(speedEP.EndpointKey, "s", ResidencyGPU, 85, 2*time.Second, true, true)
	plan2 := BuildPlan(specs, mainEP, speedEP, probes, PlanConfig{EnvEndpointParallel: 4, MaxBatchWorkers: 4})
	if got := plan2.HostParallel[CanonicalHostKey(speedEP.EndpointKey)]; got != 1 {
		t.Fatalf("expected TTFT 2s to block scale-up, got %d", got)
	}
}

func TestBuildPlanUnknownProbeDefaults(t *testing.T) {
	t.Parallel()
	mainEP := ModelEndpoint{Client: noopClient{}, Model: "m", EndpointKey: "http://localhost:11434", Label: "main"}
	speedShared := ModelEndpoint{Client: noopClient{}, Model: "s", EndpointKey: "http://127.0.0.1:11434/v1", Label: "speed"}
	speedRemote := ModelEndpoint{Client: noopClient{}, Model: "s", EndpointKey: "http://remote:11434", Label: "speed"}
	specs := []TaskSpec{
		{ID: "r1", Role: RoleReader, Tier: TierAuto},
		{ID: "a1", Role: RoleAuthor, Tier: TierAuto},
	}

	// Shared host with no probes => conservative phased.
	sharedPlan := BuildPlan(specs, mainEP, speedShared, nil, PlanConfig{EnvEndpointParallel: 4})
	if sharedPlan.Profile != ProfilePhased {
		t.Fatalf("expected unknown shared host to default to phased, got %q", sharedPlan.Profile)
	}
	if !strings.Contains(sharedPlan.PlanNote, "unverified VRAM") {
		t.Fatalf("expected unverified VRAM note, got %q", sharedPlan.PlanNote)
	}

	// Distinct hosts with no probes => parallel with limit 1 per host.
	distinctPlan := BuildPlan(specs, mainEP, speedRemote, nil, PlanConfig{EnvEndpointParallel: 4})
	if distinctPlan.Profile != ProfileParallel {
		t.Fatalf("expected unknown distinct hosts to stay parallel, got %q", distinctPlan.Profile)
	}
	if distinctPlan.HostParallel[CanonicalHostKey(mainEP.EndpointKey)] != 1 || distinctPlan.HostParallel[CanonicalHostKey(speedRemote.EndpointKey)] != 1 {
		t.Fatalf("expected 1x per host without probes, got %v", distinctPlan.HostParallel)
	}
}

func TestBuildPlanUnhealthySpeedFallsBackToMain(t *testing.T) {
	t.Parallel()
	mainEP := ModelEndpoint{Client: noopClient{}, Model: "m", EndpointKey: "http://localhost:11434", Label: "main"}
	speedEP := ModelEndpoint{Client: noopClient{}, Model: "s", EndpointKey: "http://remote:11434", Label: "speed"}
	probes := map[string]ModelProbe{
		ProbeKey(CanonicalHostKey(speedEP.EndpointKey), "s"): {
			HostKey:   CanonicalHostKey(speedEP.EndpointKey),
			Model:     "s",
			Reachable: false,
			Healthy:   false,
		},
	}
	specs := []TaskSpec{
		{ID: "r1", Role: RoleReader, Tier: TierSpeed},
		{ID: "a1", Role: RoleAuthor, Tier: TierAuto},
	}
	plan := BuildPlan(specs, mainEP, speedEP, probes, PlanConfig{})
	if plan.Profile != ProfileSingleModel {
		t.Fatalf("expected ProfileSingleModel when speed unhealthy, got %q", plan.Profile)
	}
	if plan.Routed[0].Model != "m" || plan.OrigTiers[0] != TierSpeed {
		t.Fatalf("expected unhealthy speed task redirected to main, got %+v", plan.Routed[0])
	}
	if !strings.Contains(plan.PlanNote, "speed unavailable") {
		t.Fatalf("expected speed unavailable note, got %q", plan.PlanNote)
	}
}
