package swarm

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	slowTokPerSecThreshold    = 12.0
	verySlowTokPerSecLimit    = 8.0
	scaleUpTier1TokPerSec     = 35.0
	scaleUpTier2TokPerSec     = 70.0
	slowTTFTThreshold         = 5 * time.Second
	fastTTFTThreshold         = 1500 * time.Millisecond
	mixedMinVRAMFraction      = 0.70
	collapseSpeedLoadMax      = 3 * time.Second
	collapseMainLoadMax       = 5 * time.Second
	collapseSpeedRatio        = 0.80
	cappedSlowMaxTurns        = 4
	defaultPlanMaxWorkers     = 4
	phasedDefaultMaxWorkers   = 2
	maxScaleUpTier1Parallel   = 2
	maxScaleUpTier2Parallel   = 4
)

// PlanConfig tunes BuildPlan ceilings and defaults.
type PlanConfig struct {
	EnvEndpointParallel int // upper bound from VIBE_SWARM_ENDPOINT_PARALLEL (default 1)
	MaxBatchWorkers     int // upper bound on workers active within a phase (default 4)
	DefaultMaxTurns     int // baseline max turns when TaskSpec.MaxTurns <= 0
}

// ExecutionPhase is one ordered batch of spec indices inside an ExecutionPlan.
// Phases execute sequentially so model swaps and author->verifier barriers hold.
type ExecutionPhase struct {
	Index   int    // 1-based phase index
	Label   string // compact phase label (e.g. "readers/speed", "authors/main")
	HostKey string // canonical host key when pinned to one host
	Model   string // model id when pinned to one model
	Indices []int  // indices into normalized specs
}

// ExecutionPlan is the frozen, deterministic scheduling plan for one RunBatch.
type ExecutionPlan struct {
	Profile        ExecutionProfile
	HostParallel   map[string]int
	MaxWorkers     int
	MaxTurns       map[int]int // spec index -> effective max turns
	Phases         []ExecutionPhase
	Routed         []ModelEndpoint
	OrigTiers      []ModelTier // pre-downgrade tier (empty if unchanged)
	DowngradedFrom []ModelTier // alias of OrigTiers for explicit downgrade checks
	Adjustments    []string
	PlanNote       string
}

// BuildPlan derives an anti-thrashing, probe-aware execution plan from specs,
// main/speed endpoints, and optional pre-flight probes. Missing probes fall back
// to conservative safe defaults.
func BuildPlan(specs []TaskSpec, mainEP, speedEP ModelEndpoint, probes map[string]ModelProbe, cfg PlanConfig) ExecutionPlan {
	envCap := cfg.EnvEndpointParallel
	if envCap < 1 {
		envCap = defaultEndpointParallel
	}
	maxBatch := cfg.MaxBatchWorkers
	if maxBatch < 1 {
		maxBatch = defaultPlanMaxWorkers
	}
	defaultTurns := cfg.DefaultMaxTurns
	if defaultTurns < 1 {
		defaultTurns = defaultWorkerTurns
	}

	mainHost := CanonicalHostKey(mainEP.EndpointKey)
	speedHost := CanonicalHostKey(speedEP.EndpointKey)
	mainProbe, hasMainProbe := lookupProbe(probes, mainHost, mainEP.Model)
	speedProbe, hasSpeedProbe := lookupProbe(probes, speedHost, speedEP.Model)

	speedConfigured := speedEP.Client != nil && strings.TrimSpace(speedEP.Model) != ""
	speedHealthy := speedConfigured
	if hasSpeedProbe && (!speedProbe.Reachable || !speedProbe.Healthy) {
		speedHealthy = false
	}

	sharedHost := speedConfigured && mainHost == speedHost
	sameModel := sharedHost && strings.EqualFold(strings.TrimSpace(mainEP.Model), strings.TrimSpace(speedEP.Model))

	routed := make([]ModelEndpoint, len(specs))
	origTiers := make([]ModelTier, len(specs))
	maxTurns := make(map[int]int, len(specs))
	for i, s := range specs {
		turns := s.MaxTurns
		if turns <= 0 {
			turns = defaultTurns
		}
		maxTurns[i] = turns

		ep := mainEP
		switch s.Tier {
		case TierMain:
			ep = mainEP
		case TierSpeed:
			if speedHealthy {
				ep = speedEP
			} else {
				ep = mainEP
				origTiers[i] = TierSpeed
			}
		default: // TierAuto
			if (s.Role == RoleReader || s.Role == RoleVerifier) && speedHealthy {
				ep = speedEP
			}
		}
		routed[i] = ep
	}

	plan := ExecutionPlan{
		Profile:        ProfileParallel,
		HostParallel:   make(map[string]int),
		MaxWorkers:     minInt(len(specs), maxBatch),
		MaxTurns:       maxTurns,
		Routed:         routed,
		OrigTiers:      origTiers,
		DowngradedFrom: origTiers,
	}
	if plan.MaxWorkers < 1 {
		plan.MaxWorkers = 1
	}

	var adjustments []string
	addAdj := func(msg string) {
		msg = strings.TrimSpace(msg)
		if msg == "" {
			return
		}
		for _, existing := range adjustments {
			if existing == msg {
				return
			}
		}
		adjustments = append(adjustments, msg)
	}

	usesMain, usesSpeed := countEndpointUsage(specs, routed, mainEP, speedEP)
	if !speedHealthy && speedConfigured && usesSpeed == 0 {
		for _, s := range specs {
			if s.Tier == TierSpeed || (s.Tier == TierAuto && (s.Role == RoleReader || s.Role == RoleVerifier)) {
				addAdj("speed unavailable; using main")
				break
			}
		}
	}

	// Step 1: co-residency & collapse decision when both models share a host.
	collapsed := false
	needsPhasing := false
	if sharedHost && !sameModel && usesMain > 0 && usesSpeed > 0 {
		coResKnown := (hasMainProbe && mainProbe.CoResidencyKnown) || (hasSpeedProbe && speedProbe.CoResidencyKnown)
		coResSafe := (!hasMainProbe || !mainProbe.CoResidencyKnown || mainProbe.CoResidencySafe) &&
			(!hasSpeedProbe || !speedProbe.CoResidencyKnown || speedProbe.CoResidencySafe)

		if coResKnown && !coResSafe {
			autoSpeedCount, explicitSpeedCount := 0, 0
			for i, s := range specs {
				if isSameEndpoint(routed[i], speedEP) {
					if s.Tier == TierSpeed {
						explicitSpeedCount++
					} else {
						autoSpeedCount++
					}
				}
			}
			shouldCollapse := false
			if hasMainProbe && mainProbe.Residency == ResidencyCPU {
				shouldCollapse = true
			} else if autoSpeedCount == 1 && explicitSpeedCount == 0 {
				if (hasSpeedProbe && speedProbe.LoadDuration > collapseSpeedLoadMax) ||
					(hasMainProbe && mainProbe.LoadDuration > collapseMainLoadMax) ||
					(hasMainProbe && hasSpeedProbe && mainProbe.TokensPerSec > 0 && speedProbe.TokensPerSec > 0 &&
						mainProbe.TokensPerSec >= speedProbe.TokensPerSec*collapseSpeedRatio) {
					shouldCollapse = true
				}
			}
			if shouldCollapse && autoSpeedCount > 0 {
				for i, s := range specs {
					if isSameEndpoint(routed[i], speedEP) && s.Tier != TierSpeed {
						routed[i] = mainEP
						origTiers[i] = TierSpeed
					}
				}
				usesMain, usesSpeed = countEndpointUsage(specs, routed, mainEP, speedEP)
				if usesSpeed == 0 {
					collapsed = true
					plan.Profile = ProfileSingleModel
					addAdj("collapsed speed->main (shared GPU)")
				} else {
					needsPhasing = true
					addAdj("collapsed auto speed->main; explicit speed phased")
				}
			} else {
				needsPhasing = true
				plan.Profile = ProfilePhased
				addAdj("shared GPU, phased by model")
			}
		} else if !coResKnown {
			needsPhasing = true
			plan.Profile = ProfilePhased
			addAdj("shared endpoint, phased (unverified VRAM)")
		}
	}

	if !needsPhasing && !collapsed && (usesSpeed == 0 || usesMain == 0 || sameModel) {
		plan.Profile = ProfileSingleModel
	}

	// Step 2: per-host concurrency & slow/offloaded clamp.
	activeHosts := make(map[string][]ModelProbe)
	for i := range specs {
		ep := routed[i]
		hk := CanonicalHostKey(ep.EndpointKey)
		if _, ok := plan.HostParallel[hk]; !ok {
			plan.HostParallel[hk] = defaultEndpointParallel
		}
		if p, ok := lookupProbe(probes, hk, ep.Model); ok {
			activeHosts[hk] = append(activeHosts[hk], p)
		}
	}

	forceSequential := false
	capTurns := false
	for hk, hProbes := range activeHosts {
		slowReason := ""
		allFastGPU := len(hProbes) > 0
		minTok := 0.0
		for _, p := range hProbes {
			if p.Residency == ResidencyCPU {
				slowReason = "CPU offload"
				capTurns = true
			} else if p.Residency == ResidencyMixed && p.SizeBytes > 0 && float64(p.SizeVRAMBytes)/float64(p.SizeBytes) < mixedMinVRAMFraction {
				pct := int(float64(p.SizeVRAMBytes) * 100 / float64(p.SizeBytes))
				slowReason = fmt.Sprintf("mixed VRAM %d%%", pct)
			} else if p.TokensPerSec > 0 && p.TokensPerSec < slowTokPerSecThreshold {
				slowReason = fmt.Sprintf("%.1f tok/s", p.TokensPerSec)
				if p.TokensPerSec < verySlowTokPerSecLimit {
					capTurns = true
				}
			} else if p.TTFT > slowTTFTThreshold {
				slowReason = fmt.Sprintf("TTFT %s", p.TTFT.Round(100*time.Millisecond))
			}

			if !p.Reachable || !p.Healthy || p.Residency != ResidencyGPU || p.TokensPerSec < scaleUpTier1TokPerSec || p.TTFT <= 0 || p.TTFT > fastTTFTThreshold {
				allFastGPU = false
			}
			if p.TokensPerSec > 0 && (minTok == 0 || p.TokensPerSec < minTok) {
				minTok = p.TokensPerSec
			}
		}

		if slowReason != "" {
			plan.HostParallel[hk] = 1
			forceSequential = true
			addAdj("seq 1x (" + slowReason + ")")
			continue
		}
		if allFastGPU && envCap > 1 {
			if minTok >= scaleUpTier2TokPerSec {
				plan.HostParallel[hk] = minInt(envCap, maxScaleUpTier2Parallel)
			} else {
				plan.HostParallel[hk] = minInt(envCap, maxScaleUpTier1Parallel)
			}
			continue
		}
		plan.HostParallel[hk] = 1
	}

	if capTurns {
		capped := false
		orig := 0
		for i, t := range maxTurns {
			if t > cappedSlowMaxTurns {
				if !capped {
					orig = t
				}
				maxTurns[i] = cappedSlowMaxTurns
				capped = true
			}
		}
		if capped {
			addAdj(fmt.Sprintf("turns capped %d->%d", orig, cappedSlowMaxTurns))
		}
	}

	if forceSequential {
		plan.Profile = ProfileSequential
		plan.MaxWorkers = 1
	} else if needsPhasing {
		plan.Profile = ProfilePhased
		plan.MaxWorkers = minInt(len(specs), minInt(maxBatch, phasedDefaultMaxWorkers))
	} else if len(activeHosts) == 0 && len(specs) > 1 {
		// No probes at all: keep distinct hosts parallel with conservative 1x/host.
		if !sharedHost && usesMain > 0 && usesSpeed > 0 {
			plan.Profile = ProfileParallel
		}
		plan.MaxWorkers = minInt(len(specs), maxBatch)
	} else if plan.Profile == ProfileSingleModel && len(activeHosts) > 0 {
		// Single healthy model: allow modest tool/IO overlap only up to configured limit.
		plan.MaxWorkers = minInt(len(specs), minInt(maxBatch, phasedDefaultMaxWorkers))
		for _, lim := range plan.HostParallel {
			if lim > plan.MaxWorkers {
				plan.MaxWorkers = minInt(len(specs), minInt(maxBatch, lim))
			}
		}
	}

	// Step 3: construct ordered phases honoring reader -> author -> verifier semantics.
	plan.Phases = buildPhases(specs, routed, mainEP, speedEP, plan.Profile, needsPhasing)
	plan.Adjustments = adjustments
	plan.PlanNote = strings.Join(adjustments, "; ")
	return plan
}

func buildPhases(specs []TaskSpec, routed []ModelEndpoint, mainEP, speedEP ModelEndpoint, profile ExecutionProfile, needsPhasing bool) []ExecutionPhase {
	if len(specs) == 0 {
		return nil
	}
	if profile == ProfileParallel && !needsPhasing {
		indices := make([]int, len(specs))
		for i := range specs {
			indices[i] = i
		}
		return []ExecutionPhase{{Index: 1, Label: "parallel", Indices: indices}}
	}

	if profile == ProfileSequential || profile == ProfileSingleModel {
		indices := make([]int, len(specs))
		for i := range specs {
			indices[i] = i
		}
		sort.SliceStable(indices, func(a, b int) bool {
			return roleOrder(specs[indices[a]].Role) < roleOrder(specs[indices[b]].Role)
		})
		label := string(profile)
		return []ExecutionPhase{{Index: 1, Label: label, Indices: indices}}
	}

	// ProfilePhased: minimize VRAM swaps while guaranteeing verifiers run after authors.
	// Order:
	//   1. readers/speed
	//   2. main readers + main authors (merged on same host+model to save a swap)
	//   3. verifiers/main (runs after authors even though same model, 0 extra swaps)
	//   4. verifiers/speed (runs after authors apply worktrees)
	var readersSpeed, readersMain, authorsMain, authorsSpeed, verifiersMain, verifiersSpeed []int
	for i, s := range specs {
		onSpeed := isSameEndpoint(routed[i], speedEP)
		switch s.Role {
		case RoleReader:
			if onSpeed {
				readersSpeed = append(readersSpeed, i)
			} else {
				readersMain = append(readersMain, i)
			}
		case RoleAuthor:
			if onSpeed {
				authorsSpeed = append(authorsSpeed, i)
			} else {
				authorsMain = append(authorsMain, i)
			}
		case RoleVerifier:
			if onSpeed {
				verifiersSpeed = append(verifiersSpeed, i)
			} else {
				verifiersMain = append(verifiersMain, i)
			}
		default:
			if onSpeed {
				readersSpeed = append(readersSpeed, i)
			} else {
				readersMain = append(readersMain, i)
			}
		}
	}

	mainHost := CanonicalHostKey(mainEP.EndpointKey)
	speedHost := CanonicalHostKey(speedEP.EndpointKey)
	var phases []ExecutionPhase
	appendPhase := func(label, hostKey, model string, idxs []int) {
		if len(idxs) == 0 {
			return
		}
		phases = append(phases, ExecutionPhase{
			Index:   len(phases) + 1,
			Label:   label,
			HostKey: hostKey,
			Model:   model,
			Indices: idxs,
		})
	}

	// When there are no authors at all, readers/speed and verifiers/speed can share one phase.
	hasAuthors := len(authorsMain) > 0 || len(authorsSpeed) > 0
	if !hasAuthors {
		speedAll := append(append([]int(nil), readersSpeed...), verifiersSpeed...)
		mainAll := append(append([]int(nil), readersMain...), verifiersMain...)
		appendPhase("readers+verifiers/speed", speedHost, speedEP.Model, speedAll)
		appendPhase("readers+verifiers/main", mainHost, mainEP.Model, mainAll)
		return phases
	}

	appendPhase("readers/speed", speedHost, speedEP.Model, readersSpeed)
	if len(readersMain) > 0 && len(authorsMain) > 0 {
		merged := append(append([]int(nil), readersMain...), authorsMain...)
		appendPhase("readers+authors/main", mainHost, mainEP.Model, merged)
	} else {
		appendPhase("readers/main", mainHost, mainEP.Model, readersMain)
		appendPhase("authors/main", mainHost, mainEP.Model, authorsMain)
	}
	appendPhase("authors/speed", speedHost, speedEP.Model, authorsSpeed)
	appendPhase("verifiers/main", mainHost, mainEP.Model, verifiersMain)
	appendPhase("verifiers/speed", speedHost, speedEP.Model, verifiersSpeed)
	return phases
}

func roleOrder(r Role) int {
	switch r {
	case RoleReader:
		return 0
	case RoleAuthor:
		return 1
	case RoleVerifier:
		return 2
	default:
		return 0
	}
}

func lookupProbe(probes map[string]ModelProbe, hostKey, model string) (ModelProbe, bool) {
	if len(probes) == 0 || strings.TrimSpace(model) == "" {
		return ModelProbe{}, false
	}
	if p, ok := probes[ProbeKey(hostKey, model)]; ok {
		return p, true
	}
	return ModelProbe{}, false
}

func isSameEndpoint(a, b ModelEndpoint) bool {
	ma := strings.TrimSpace(a.Model)
	mb := strings.TrimSpace(b.Model)
	if ma == "" || mb == "" {
		return false
	}
	return CanonicalHostKey(a.EndpointKey) == CanonicalHostKey(b.EndpointKey) &&
		strings.EqualFold(ma, mb)
}

func countEndpointUsage(specs []TaskSpec, routed []ModelEndpoint, mainEP, speedEP ModelEndpoint) (mainCount, speedCount int) {
	for i := range specs {
		if isSameEndpoint(routed[i], speedEP) {
			speedCount++
		} else if isSameEndpoint(routed[i], mainEP) {
			mainCount++
		}
	}
	return mainCount, speedCount
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
