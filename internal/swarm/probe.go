package swarm

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

// ResidencyKind describes how a loaded model is placed across GPU VRAM and RAM.
type ResidencyKind string

const (
	ResidencyGPU     ResidencyKind = "gpu"
	ResidencyMixed   ResidencyKind = "mixed"
	ResidencyCPU     ResidencyKind = "cpu"
	ResidencyUnknown ResidencyKind = "unknown"
)

// CapState describes the confidence level for a model capability.
type CapState string

const (
	CapConfirmed   CapState = "confirmed"
	CapInferred    CapState = "inferred"
	CapUnsupported CapState = "unsupported"
	CapUnknown     CapState = "unknown"
)

// ModelCapabilities summarizes verified and inferred capabilities plus context limits.
type ModelCapabilities struct {
	Completion       CapState
	Tools            CapState
	Thinking         CapState
	Vision           CapState
	TrainedCtxLength int
	LiveCtxLength    int
	RuntimeToolsOff  bool
}

// ModelProbe holds pre-flight readiness, residency, capability, and throughput data
// for one (host, model) pair.
type ModelProbe struct {
	HostKey          string
	Model            string
	IsOpenAI         bool
	Reachable        bool
	Healthy          bool
	Loaded           bool
	Residency        ResidencyKind
	SizeBytes        int64
	SizeVRAMBytes    int64
	Caps             ModelCapabilities
	TTFT             time.Duration
	TokensPerSec     float64
	LoadDuration     time.Duration
	CoResidencySafe  bool
	CoResidencyKnown bool
	WarmupRan        bool
	WarmupSkipped    string
	MeasuredAt       time.Time
	Err              string
}

// ProbeProvider supplies cached pre-flight probes and receives passive telemetry
// from completed worker inference turns.
type ProbeProvider interface {
	ProbeBatch(ctx context.Context, endpoints []ModelEndpoint) map[string]ModelProbe
	RecordUsage(hostKey, model string, ttft time.Duration, usage llm.Usage)
	Invalidate(hostKey, model string)
}

// ProbeKey returns the canonical cache and map key for a (hostKey, model) pair.
func ProbeKey(hostKey, model string) string {
	return hostKey + "|" + strings.ToLower(strings.TrimSpace(model))
}

const (
	defaultCapsTTL = 10 * time.Minute
	defaultPsTTL   = 15 * time.Second
	defaultPerfTTL = 5 * time.Minute
	defaultNegTTL  = 30 * time.Second

	defaultMetaTimeout           = 3 * time.Second
	defaultPsTimeout             = 2 * time.Second
	defaultWarmupLoadedTimeout   = 10 * time.Second
	defaultWarmupUnloadedTimeout = 25 * time.Second
	defaultBatchTimeout          = 30 * time.Second

	warmupNumCtx     = 2048
	warmupNumPredict = 16
	warmupPrompt     = "Reply with OK."
	gpuResidencyPct  = 95
)

// ProberOption tunes a Prober (primarily for tests).
type ProberOption func(*Prober)

// WithClock overrides time.Now for deterministic TTL testing.
func WithClock(fn func() time.Time) ProberOption {
	return func(p *Prober) {
		if fn != nil {
			p.now = fn
		}
	}
}

// WithSkipWarmup disables active warm-up chat probes.
func WithSkipWarmup(skip bool) ProberOption {
	return func(p *Prober) {
		p.skipWarmup = skip
	}
}

// WithProbeTimeouts overrides the default per-stage and batch timeouts.
func WithProbeTimeouts(meta, ps, warmupLoaded, warmupUnloaded, batch time.Duration) ProberOption {
	return func(p *Prober) {
		if meta > 0 {
			p.metaTimeout = meta
		}
		if ps > 0 {
			p.psTimeout = ps
		}
		if warmupLoaded > 0 {
			p.warmupLoadedTimeout = warmupLoaded
		}
		if warmupUnloaded > 0 {
			p.warmupUnloadedTimeout = warmupUnloaded
		}
		if batch > 0 {
			p.batchTimeout = batch
		}
	}
}

// WithProbeTTLs overrides the default cache TTLs.
func WithProbeTTLs(caps, ps, perf, neg time.Duration) ProberOption {
	return func(p *Prober) {
		if caps > 0 {
			p.capsTTL = caps
		}
		if ps > 0 {
			p.psTTL = ps
		}
		if perf > 0 {
			p.perfTTL = perf
		}
		if neg > 0 {
			p.negTTL = neg
		}
	}
}

type modelCacheEntry struct {
	caps     ModelCapabilities
	capsAt   time.Time
	isOpenAI bool

	ttft         time.Duration
	tokensPerSec float64
	loadDuration time.Duration
	perfAt       time.Time

	negErr string
	negAt  time.Time
}

type hostPsEntry struct {
	models []llm.RunningModel
	at     time.Time
}

// Prober runs cached, bounded, non-evicting pre-flight probes for swarm endpoints.
type Prober struct {
	mu      sync.RWMutex
	models  map[string]*modelCacheEntry
	hostPs  map[string]hostPsEntry
	sf      singleflight.Group
	now     func() time.Time

	skipWarmup bool

	capsTTL time.Duration
	psTTL   time.Duration
	perfTTL time.Duration
	negTTL  time.Duration

	metaTimeout           time.Duration
	psTimeout             time.Duration
	warmupLoadedTimeout   time.Duration
	warmupUnloadedTimeout time.Duration
	batchTimeout          time.Duration
}

var _ ProbeProvider = (*Prober)(nil)

// NewProber creates a Prober with safe defaults for local and remote LLMs.
func NewProber(opts ...ProberOption) *Prober {
	p := &Prober{
		models:                make(map[string]*modelCacheEntry),
		hostPs:                make(map[string]hostPsEntry),
		now:                   time.Now,
		capsTTL:               defaultCapsTTL,
		psTTL:                 defaultPsTTL,
		perfTTL:               defaultPerfTTL,
		negTTL:                defaultNegTTL,
		metaTimeout:           defaultMetaTimeout,
		psTimeout:             defaultPsTimeout,
		warmupLoadedTimeout:   defaultWarmupLoadedTimeout,
		warmupUnloadedTimeout: defaultWarmupUnloadedTimeout,
		batchTimeout:          defaultBatchTimeout,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// RecordUsage refreshes cached throughput/load metrics from a completed real
// worker turn so future batches skip redundant warm-up probes.
func (p *Prober) RecordUsage(hostKey, model string, ttft time.Duration, usage llm.Usage) {
	if p == nil || strings.TrimSpace(model) == "" {
		return
	}
	hk := CanonicalHostKey(hostKey)
	key := ProbeKey(hk, model)
	now := p.now()

	var tps float64
	if usage.EvalDuration > 0 && usage.CompletionTokens > 0 {
		tps = float64(usage.CompletionTokens) / usage.EvalDuration.Seconds()
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.ensureEntryLocked(key)
	if ttft > 0 {
		effectiveTTFT := ttft
		if usage.LoadDuration > 0 && usage.LoadDuration < ttft {
			effectiveTTFT = ttft - usage.LoadDuration
		}
		e.ttft = effectiveTTFT
	}
	if tps > 0 {
		e.tokensPerSec = tps
	}
	if usage.LoadDuration > 0 {
		e.loadDuration = usage.LoadDuration
	}
	if ttft > 0 || tps > 0 || usage.LoadDuration > 0 {
		e.perfAt = now
		e.negErr = ""
		e.negAt = time.Time{}
	}
}

// Invalidate clears cached probe state. When model is empty, all entries for
// hostKey (including cached /api/ps state) are removed.
func (p *Prober) Invalidate(hostKey, model string) {
	if p == nil {
		return
	}
	hk := CanonicalHostKey(hostKey)
	p.mu.Lock()
	defer p.mu.Unlock()
	if strings.TrimSpace(model) == "" {
		prefix := hk + "|"
		for k := range p.models {
			if strings.HasPrefix(k, prefix) {
				delete(p.models, k)
			}
		}
		delete(p.hostPs, hk)
		return
	}
	delete(p.models, ProbeKey(hk, model))
	delete(p.hostPs, hk)
}

// ProbeBatch probes all unique (HostKey, model) endpoints within a bounded budget.
// Partial results are returned if the batch deadline expires; if ctx itself is
// canceled, probing stops immediately.
func (p *Prober) ProbeBatch(ctx context.Context, endpoints []ModelEndpoint) map[string]ModelProbe {
	results := make(map[string]ModelProbe)
	if p == nil || len(endpoints) == 0 {
		return results
	}
	if ctx == nil {
		ctx = context.Background()
	}

	batchCtx, cancel := context.WithTimeout(ctx, p.batchTimeout)
	defer cancel()

	// Deduplicate endpoints by ProbeKey while preserving order.
	seen := make(map[string]bool, len(endpoints))
	unique := make([]ModelEndpoint, 0, len(endpoints))
	hostModels := make(map[string][]string)
	hostClient := make(map[string]llm.Client)

	for _, ep := range endpoints {
		model := strings.TrimSpace(ep.Model)
		if ep.Client == nil || model == "" {
			continue
		}
		hk := CanonicalHostKey(ep.EndpointKey)
		pk := ProbeKey(hk, model)
		if seen[pk] {
			continue
		}
		seen[pk] = true
		epCopy := ep
		epCopy.Model = model
		unique = append(unique, epCopy)
		hostModels[hk] = append(hostModels[hk], model)
		if _, exists := hostClient[hk]; !exists {
			hostClient[hk] = ep.Client
		}
	}

	// Stage 1: fetch /api/ps once per host (for backends implementing RuntimeInspector).
	psByHost := make(map[string][]llm.RunningModel, len(hostClient))
	psOKByHost := make(map[string]bool, len(hostClient))
	for hk, cli := range hostClient {
		if ctx.Err() != nil {
			break
		}
		if _, ok := cli.(llm.RuntimeInspector); !ok {
			continue
		}
		if batchCtx.Err() != nil {
			break
		}
		running, ok := p.fetchHostPs(batchCtx, hk, cli)
		if ok {
			psByHost[hk] = running
			psOKByHost[hk] = true
		}
	}

	// Stage 2 & 3: metadata + residency + guarded warm-up for each unique endpoint.
	for _, ep := range unique {
		hk := CanonicalHostKey(ep.EndpointKey)
		pk := ProbeKey(hk, ep.Model)
		if errors.Is(ctx.Err(), context.Canceled) {
			results[pk] = ModelProbe{
				HostKey:       hk,
				Model:         ep.Model,
				IsOpenAI:      isOpenAIEndpointURL(ep.EndpointKey),
				Residency:     ResidencyUnknown,
				WarmupSkipped: "canceled",
				MeasuredAt:    p.now(),
				Err:           ctx.Err().Error(),
			}
			continue
		}
		probe := p.probeOne(ctx, batchCtx, hk, ep, psByHost[hk], psOKByHost[hk])
		results[pk] = probe
	}

	// Populate co-residency flags across models sharing the same host when /api/ps succeeded.
	for hk, models := range hostModels {
		if len(models) < 2 || !psOKByHost[hk] {
			continue
		}
		allLoaded := true
		allGPU := true
		anyMixedOrCPU := false
		for _, m := range models {
			pr := results[ProbeKey(hk, m)]
			if !pr.Loaded {
				allLoaded = false
				continue
			}
			switch pr.Residency {
			case ResidencyGPU:
			case ResidencyMixed, ResidencyCPU:
				allGPU = false
				anyMixedOrCPU = true
			default:
				allGPU = false
			}
		}
		known := allLoaded && (allGPU || anyMixedOrCPU)
		safe := known && allGPU
		for _, m := range models {
			pk := ProbeKey(hk, m)
			pr := results[pk]
			pr.CoResidencyKnown = known
			pr.CoResidencySafe = safe
			results[pk] = pr
		}
	}

	return results
}

func (p *Prober) fetchHostPs(parent context.Context, hk string, cli llm.Client) ([]llm.RunningModel, bool) {
	now := p.now()
	p.mu.RLock()
	cached, ok := p.hostPs[hk]
	p.mu.RUnlock()
	if ok && now.Sub(cached.at) < p.psTTL {
		return cached.models, true
	}

	ins, ok := cli.(llm.RuntimeInspector)
	if !ok {
		return nil, false
	}
	v, err, _ := p.sf.Do("ps|"+hk, func() (any, error) {
		psCtx, cancel := context.WithTimeout(parent, p.psTimeout)
		defer cancel()
		return ins.Ps(psCtx)
	})
	if err != nil {
		return nil, false
	}
	running := v.([]llm.RunningModel)
	p.mu.Lock()
	p.hostPs[hk] = hostPsEntry{models: running, at: p.now()}
	p.mu.Unlock()
	return running, true
}

func (p *Prober) probeOne(
	rootCtx, batchCtx context.Context,
	hk string,
	ep ModelEndpoint,
	running []llm.RunningModel,
	psOK bool,
) ModelProbe {
	pk := ProbeKey(hk, ep.Model)
	now := p.now()
	isOpenAI := isOpenAIEndpointURL(ep.EndpointKey)

	probe := ModelProbe{
		HostKey:    hk,
		Model:      ep.Model,
		IsOpenAI:   isOpenAI,
		Residency:  ResidencyUnknown,
		Caps:       defaultUnknownCaps(),
		MeasuredAt: now,
	}

	// Fast negative cache check avoids hammering dead remote hosts.
	p.mu.RLock()
	entry, hasEntry := p.models[pk]
	var negErr string
	var negFresh, capsFresh, perfFresh bool
	var cachedCaps ModelCapabilities
	var cachedTTFT, cachedLoad time.Duration
	var cachedTPS float64
	if hasEntry {
		if entry.negErr != "" && now.Sub(entry.negAt) < p.negTTL {
			negFresh = true
			negErr = entry.negErr
		}
		if !entry.capsAt.IsZero() && now.Sub(entry.capsAt) < p.capsTTL {
			capsFresh = true
			cachedCaps = entry.caps
		}
		if !entry.perfAt.IsZero() && now.Sub(entry.perfAt) < p.perfTTL {
			perfFresh = true
			cachedTTFT = entry.ttft
			cachedTPS = entry.tokensPerSec
			cachedLoad = entry.loadDuration
		}
	}
	p.mu.RUnlock()

	if negFresh {
		probe.Reachable = false
		probe.Healthy = false
		probe.Err = negErr
		probe.WarmupSkipped = "negative-cache"
		return probe
	}

	// Apply live /api/ps state if available.
	var matchedRunning *llm.RunningModel
	if psOK {
		probe.Reachable = true
		matchedRunning = matchRunningModel(running, ep.Model)
		if matchedRunning != nil {
			probe.Loaded = true
			probe.SizeBytes = matchedRunning.SizeBytes
			probe.SizeVRAMBytes = matchedRunning.SizeVRAMBytes
			probe.Residency = classifyResidency(matchedRunning.SizeBytes, matchedRunning.SizeVRAMBytes)
		}
	}

	// Stage 2: Metadata (Show / Tags).
	if capsFresh {
		probe.Caps = cachedCaps
		probe.Reachable = true
		probe.Healthy = cachedCaps.Completion != CapUnsupported
	} else if batchCtx.Err() != nil {
		probe.Reachable = probe.Reachable || psOK
		probe.Healthy = true
		probe.WarmupSkipped = "timeout"
		if errors.Is(rootCtx.Err(), context.Canceled) {
			probe.WarmupSkipped = "canceled"
			probe.Err = rootCtx.Err().Error()
		}
		return probe
	} else {
		metaProbe, err := p.fetchMetadata(batchCtx, hk, ep, isOpenAI)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && rootCtx.Err() == nil {
				// Partial fallback: slow metadata probe must never stall the swarm.
				probe.Reachable = probe.Reachable || psOK
				probe.Healthy = true
				probe.WarmupSkipped = "timeout"
				return probe
			}
			probe.Reachable = false
			probe.Healthy = false
			probe.Err = err.Error()
			probe.WarmupSkipped = "unhealthy"
			p.recordNegative(pk, err.Error())
			return probe
		}
		probe.Caps = metaProbe.Caps
		probe.Reachable = metaProbe.Reachable
		probe.Healthy = metaProbe.Healthy
		probe.Err = metaProbe.Err
	}

	// Live /api/ps context length overrides or supplements trained context length.
	if matchedRunning != nil && matchedRunning.ContextLength > 0 {
		probe.Caps.LiveCtxLength = matchedRunning.ContextLength
	}
	if checker, ok := ep.Client.(llm.ToolSupportChecker); ok && checker.ToolsUnsupported(ep.Model) {
		probe.Caps.RuntimeToolsOff = true
		probe.Caps.Tools = CapUnsupported
	}

	// Restore fresh passive/cached perf telemetry.
	if perfFresh {
		probe.TTFT = cachedTTFT
		probe.TokensPerSec = cachedTPS
		probe.LoadDuration = cachedLoad
		if probe.Loaded {
			probe.WarmupSkipped = "already-loaded-fresh"
		} else {
			probe.WarmupSkipped = "perf-fresh"
		}
		return probe
	}

	// Stage 3: Guarded warm-up benchmark.
	if p.skipWarmup || isEnvSkipProbe() {
		probe.WarmupSkipped = "disabled"
		return probe
	}
	if !probe.Reachable || !probe.Healthy || probe.Caps.Completion == CapUnsupported {
		probe.WarmupSkipped = "unhealthy"
		return probe
	}
	// Never warm up an unloaded model on a host that already has a different model
	// loaded in memory: doing so would evict the loaded model before planning runs.
	if psOK && !probe.Loaded && hasOtherLoadedModel(running, ep.Model) {
		probe.WarmupSkipped = "avoid-evict"
		return probe
	}
	if batchCtx.Err() != nil {
		if errors.Is(rootCtx.Err(), context.Canceled) {
			probe.WarmupSkipped = "canceled"
		} else {
			probe.WarmupSkipped = "timeout"
		}
		return probe
	}

	ttft, tps, loadDur, err := p.runWarmup(batchCtx, hk, ep, probe.Loaded, probe.Caps.LiveCtxLength)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && rootCtx.Err() == nil {
			probe.WarmupSkipped = "timeout"
			return probe
		}
		if errors.Is(err, context.Canceled) && rootCtx.Err() != nil {
			probe.WarmupSkipped = "canceled"
			return probe
		}
		probe.WarmupSkipped = "error"
		probe.Err = err.Error()
		// Keep Healthy=true if metadata succeeded on an optional warmup error
		// unless the model clearly cannot complete requests.
		p.recordNegative(pk, err.Error())
		probe.Healthy = false
		return probe
	}
	probe.WarmupRan = true
	probe.TTFT = ttft
	probe.TokensPerSec = tps
	probe.LoadDuration = loadDur
	return probe
}

type metaResult struct {
	Caps      ModelCapabilities
	Reachable bool
	Healthy   bool
	Err       string
}

func (p *Prober) fetchMetadata(parent context.Context, hk string, ep ModelEndpoint, isOpenAI bool) (metaResult, error) {
	pk := ProbeKey(hk, ep.Model)
	v, err, _ := p.sf.Do("meta|"+pk, func() (any, error) {
		metaCtx, cancel := context.WithTimeout(parent, p.metaTimeout)
		defer cancel()

		caps := defaultUnknownCaps()
		if isOpenAI {
			tags, err := ep.Client.Tags(metaCtx)
			if err != nil {
				return metaResult{}, err
			}
			if len(tags) > 0 {
				matched := matchLLMModel(tags, ep.Model)
				if matched == nil {
					return metaResult{
						Caps:      caps,
						Reachable: true,
						Healthy:   false,
						Err:       "model not found in /v1/models",
					}, nil
				}
				caps.TrainedCtxLength = matched.ContextLength
				caps = applyOpenAIDeclaredCaps(caps, *matched)
			}
			p.saveCaps(pk, caps, true)
			return metaResult{Caps: caps, Reachable: true, Healthy: true}, nil
		}

		// Native Ollama (or Inspector-capable backend).
		if inspector, ok := ep.Client.(llm.ModelInspector); ok {
			info, err := inspector.Show(metaCtx, ep.Model)
			if err != nil {
				return metaResult{}, err
			}
			caps = capsFromShow(info)
			p.saveCaps(pk, caps, false)
			return metaResult{Caps: caps, Reachable: true, Healthy: caps.Completion != CapUnsupported}, nil
		}

		// Minimal fallback when client exposes neither Ps nor Show.
		if _, err := ep.Client.Version(metaCtx); err != nil {
			return metaResult{}, err
		}
		p.saveCaps(pk, caps, false)
		return metaResult{Caps: caps, Reachable: true, Healthy: true}, nil
	})
	if err != nil {
		return metaResult{}, err
	}
	return v.(metaResult), nil
}

type warmupResult struct {
	ttft         time.Duration
	tokensPerSec float64
	loadDuration time.Duration
}

func (p *Prober) runWarmup(
	parent context.Context,
	hk string,
	ep ModelEndpoint,
	loaded bool,
	liveCtx int,
) (time.Duration, float64, time.Duration, error) {
	pk := ProbeKey(hk, ep.Model)
	timeout := p.warmupUnloadedTimeout
	if loaded {
		timeout = p.warmupLoadedTimeout
	}
	v, err, _ := p.sf.Do("warmup|"+pk, func() (any, error) {
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()

		numCtx := warmupNumCtx
		if loaded && liveCtx > 0 {
			// Reuse the live context length so warm-up never forces Ollama to
			// reallocate the KV cache and reload the model.
			numCtx = liveCtx
		}
		start := p.now()
		stream, err := ep.Client.Chat(ctx, llm.ChatRequest{
			Model:     ep.Model,
			Messages:  []llm.Message{{Role: "user", Content: warmupPrompt}},
			Stream:    true,
			Think:     llm.ThinkOff(),
			KeepAlive: 0,
			Options: llm.ChatOptions{
				NumCtx:      numCtx,
				NumPredict:  warmupNumPredict,
				Temperature: 0,
			},
		})
		if err != nil {
			return warmupResult{}, err
		}

		var firstTokenAt time.Time
		var lastUsage *llm.Usage
		chunkCount := 0
		for chunk := range stream {
			if chunk.Err != nil {
				return warmupResult{}, chunk.Err
			}
			if firstTokenAt.IsZero() && (chunk.Delta != "" || chunk.Thinking != "") {
				firstTokenAt = p.now()
			}
			if chunk.Delta != "" || chunk.Thinking != "" {
				chunkCount++
			}
			if chunk.Usage != nil {
				lastUsage = chunk.Usage
			}
			if chunk.Done {
				break
			}
		}
		end := p.now()

		var loadDur time.Duration
		var tps float64
		if lastUsage != nil {
			loadDur = lastUsage.LoadDuration
			if lastUsage.EvalDuration > 0 && lastUsage.CompletionTokens > 0 {
				tps = float64(lastUsage.CompletionTokens) / lastUsage.EvalDuration.Seconds()
			}
		}
		var rawTTFT time.Duration
		if !firstTokenAt.IsZero() {
			rawTTFT = firstTokenAt.Sub(start)
		}
		ttft := rawTTFT
		if loadDur > 0 && loadDur < rawTTFT {
			ttft = rawTTFT - loadDur
		}
		if tps == 0 && chunkCount > 0 && !firstTokenAt.IsZero() {
			if genDur := end.Sub(firstTokenAt); genDur > 0 {
				tps = float64(chunkCount) / genDur.Seconds()
			}
		}

		p.mu.Lock()
		e := p.ensureEntryLocked(pk)
		e.ttft = ttft
		e.tokensPerSec = tps
		e.loadDuration = loadDur
		e.perfAt = end
		e.negErr = ""
		e.negAt = time.Time{}
		p.mu.Unlock()

		return warmupResult{ttft: ttft, tokensPerSec: tps, loadDuration: loadDur}, nil
	})
	if err != nil {
		return 0, 0, 0, err
	}
	res := v.(warmupResult)
	return res.ttft, res.tokensPerSec, res.loadDuration, nil
}

func (p *Prober) ensureEntryLocked(key string) *modelCacheEntry {
	e, ok := p.models[key]
	if !ok {
		e = &modelCacheEntry{caps: defaultUnknownCaps()}
		p.models[key] = e
	}
	return e
}

func (p *Prober) saveCaps(key string, caps ModelCapabilities, isOpenAI bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.ensureEntryLocked(key)
	e.caps = caps
	e.isOpenAI = isOpenAI
	e.capsAt = p.now()
	e.negErr = ""
	e.negAt = time.Time{}
}

func (p *Prober) recordNegative(key, errMsg string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.ensureEntryLocked(key)
	e.negErr = errMsg
	e.negAt = p.now()
}

func defaultUnknownCaps() ModelCapabilities {
	return ModelCapabilities{
		Completion: CapUnknown,
		Tools:      CapUnknown,
		Thinking:   CapUnknown,
		Vision:     CapUnknown,
	}
}

func capsFromShow(info llm.Model) ModelCapabilities {
	caps := defaultUnknownCaps()
	caps.TrainedCtxLength = info.ContextLength
	if !info.CapabilitiesKnown {
		return caps
	}
	if info.SupportsCompletion() {
		caps.Completion = CapConfirmed
	} else {
		caps.Completion = CapUnsupported
	}
	if info.SupportsTools() {
		caps.Tools = CapConfirmed
	} else {
		caps.Tools = CapUnsupported
	}
	if info.SupportsThinking() {
		caps.Thinking = CapConfirmed
	} else {
		caps.Thinking = CapUnsupported
	}
	if info.SupportsVision() {
		caps.Vision = CapConfirmed
	} else {
		caps.Vision = CapUnsupported
	}
	return caps
}

func applyOpenAIDeclaredCaps(caps ModelCapabilities, info llm.Model) ModelCapabilities {
	// For OpenAI-compatible servers, only treat explicitly advertised entries as confirmed.
	// Missing entries stay CapUnknown instead of CapUnsupported.
	if info.SupportsCompletion() {
		caps.Completion = CapConfirmed
	}
	if info.SupportsTools() {
		caps.Tools = CapConfirmed
	}
	if info.SupportsThinking() {
		caps.Thinking = CapConfirmed
	}
	if info.SupportsVision() {
		caps.Vision = CapConfirmed
	}
	return caps
}

func classifyResidency(sizeBytes, sizeVRAMBytes int64) ResidencyKind {
	if sizeBytes <= 0 {
		return ResidencyUnknown
	}
	if sizeVRAMBytes <= 0 {
		return ResidencyCPU
	}
	if sizeVRAMBytes*100 >= sizeBytes*gpuResidencyPct {
		return ResidencyGPU
	}
	return ResidencyMixed
}

func matchRunningModel(models []llm.RunningModel, want string) *llm.RunningModel {
	target := normalizeModelTag(want)
	if target == "" {
		return nil
	}
	for i := range models {
		name := normalizeModelTag(models[i].Name)
		model := normalizeModelTag(models[i].Model)
		if name == target || model == target {
			return &models[i]
		}
	}
	return nil
}

func hasOtherLoadedModel(models []llm.RunningModel, want string) bool {
	target := normalizeModelTag(want)
	for _, m := range models {
		name := normalizeModelTag(m.Name)
		model := normalizeModelTag(m.Model)
		if name == "" && model == "" {
			continue
		}
		if name != target && model != target {
			return true
		}
	}
	return false
}

func normalizeModelTag(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	return strings.TrimSuffix(s, ":latest")
}

func matchLLMModel(models []llm.Model, want string) *llm.Model {
	target := strings.ToLower(strings.TrimSpace(want))
	for i := range models {
		if strings.ToLower(strings.TrimSpace(models[i].Name)) == target {
			return &models[i]
		}
	}
	return nil
}

func isOpenAIEndpointURL(raw string) bool {
	trimmed := strings.TrimRight(strings.ToLower(strings.TrimSpace(raw)), "/")
	return strings.HasSuffix(trimmed, "/v1")
}

func isEnvSkipProbe() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("VIBE_SWARM_SKIP_PROBE")))
	return v == "1" || v == "true" || v == "yes"
}
