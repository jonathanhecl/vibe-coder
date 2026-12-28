package swarm

import (
	"context"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
)

const (
	defaultEndpointParallel = 1
	maxBatchDrain           = 4
)

// CanonicalHostKey normalizes an endpoint URL to a physical host key so that
// aliases targeting the same GPU (e.g. localhost vs 127.0.0.1 vs [::1], or
// /v1 vs /api/chat vs trailing slash) share one scheduling lock.
// Opaque non-URL keys (e.g. "local", "host-main") are lowercased and trimmed.
func CanonicalHostKey(endpoint string) string {
	raw := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if raw == "" {
		return "default"
	}
	if !strings.Contains(raw, "://") {
		return strings.ToLower(raw)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return strings.ToLower(raw)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	switch host {
	case "localhost", "127.0.0.1", "::1":
		host = "loopback"
	}
	hostPort := host
	if port != "" {
		hostPort = net.JoinHostPort(host, port)
	}
	path := strings.TrimRight(strings.ToLower(u.Path), "/")
	path = stripKnownAPIPath(path)
	if path != "" {
		return scheme + "://" + hostPort + path
	}
	return scheme + "://" + hostPort
}

func stripKnownAPIPath(path string) string {
	for {
		switch {
		case path == "" || path == "/":
			return ""
		case path == "/v1" || strings.HasPrefix(path, "/v1/"):
			return ""
		case path == "/api" || strings.HasPrefix(path, "/api/"):
			return ""
		case strings.HasSuffix(path, "/v1"):
			path = strings.TrimRight(strings.TrimSuffix(path, "/v1"), "/")
		default:
			if idx := strings.Index(path, "/api/"); idx >= 0 {
				path = strings.TrimRight(path[:idx], "/")
				continue
			}
			if idx := strings.Index(path, "/v1/"); idx >= 0 {
				path = strings.TrimRight(path[:idx], "/")
				continue
			}
			return path
		}
	}
}

type modelWaiter struct {
	model    string
	limit    int
	ready    chan struct{}
	granted  bool
	canceled bool
}

type hostGate struct {
	inFlight        int
	limit           int
	activeModel     string
	consecutiveSame int
	waiters         []*modelWaiter
}

func (g *hostGate) effectiveLimit(callLimit, defaultLimit int) int {
	if callLimit > 0 {
		return callLimit
	}
	if g.limit > 0 {
		return g.limit
	}
	if defaultLimit > 0 {
		return defaultLimit
	}
	return defaultEndpointParallel
}

func (g *hostGate) hasOtherModelWaiter(model string) bool {
	if model == "" {
		return false
	}
	for _, w := range g.waiters {
		if !w.canceled && w.model != "" && w.model != model {
			return true
		}
	}
	return false
}

func (g *hostGate) canAcquireNow(model string, effLimit int) bool {
	if g.inFlight >= effLimit {
		return false
	}
	if len(g.waiters) > 0 {
		return false
	}
	if model == "" || g.activeModel == "" || g.activeModel == model {
		return true
	}
	// Never overlap two distinct models on the same host gate.
	return g.inFlight == 0
}

func (g *hostGate) grantWaiter(idx int, defaultLimit int) {
	w := g.waiters[idx]
	g.waiters = append(g.waiters[:idx], g.waiters[idx+1:]...)
	w.granted = true
	if w.model != "" {
		if g.activeModel != w.model {
			g.activeModel = w.model
			g.consecutiveSame = 0
		}
		if g.hasOtherModelWaiter(w.model) {
			g.consecutiveSame++
		} else {
			g.consecutiveSame = 0
		}
	}
	g.inFlight++
	close(w.ready)
	_ = defaultLimit
}

func (g *hostGate) removeWaiter(target *modelWaiter) {
	for i, w := range g.waiters {
		if w == target {
			g.waiters = append(g.waiters[:i], g.waiters[i+1:]...)
			return
		}
	}
}

func (g *hostGate) dispatch(defaultLimit int) {
	for {
		// Prune canceled waiters first.
		kept := g.waiters[:0]
		for _, w := range g.waiters {
			if !w.canceled {
				kept = append(kept, w)
			}
		}
		g.waiters = kept
		if len(g.waiters) == 0 {
			if g.inFlight == 0 {
				g.consecutiveSame = 0
			}
			return
		}

		// Find oldest eligible waiter matching activeModel (or wildcard).
		sameIdx := -1
		otherIdx := -1
		for i, w := range g.waiters {
			if w.model == "" || g.activeModel == "" || w.model == g.activeModel {
				if sameIdx < 0 {
					sameIdx = i
				}
			} else if otherIdx < 0 {
				otherIdx = i
			}
		}

		if sameIdx >= 0 {
			// Yield to another waiting model once we have drained maxBatchDrain
			// consecutive calls for the active model.
			if otherIdx >= 0 && g.consecutiveSame >= maxBatchDrain {
				if g.inFlight > 0 {
					return
				}
				w := g.waiters[otherIdx]
				if g.inFlight < g.effectiveLimit(w.limit, defaultLimit) {
					g.grantWaiter(otherIdx, defaultLimit)
					continue
				}
				return
			}
			w := g.waiters[sameIdx]
			if g.inFlight < g.effectiveLimit(w.limit, defaultLimit) {
				g.grantWaiter(sameIdx, defaultLimit)
				continue
			}
			return
		}

		// Only waiters for a different model remain. Wait until in-flight drains
		// to zero before switching models to avoid VRAM overlap.
		if g.inFlight > 0 || otherIdx < 0 {
			return
		}
		w := g.waiters[otherIdx]
		if g.inFlight < g.effectiveLimit(w.limit, defaultLimit) {
			g.grantWaiter(otherIdx, defaultLimit)
			continue
		}
		return
	}
}

// EndpointScheduler gates concurrent model inference per canonical host key so
// a single local GPU serializes LLM calls and drains same-model waiters before
// switching models, while distinct hosts run in parallel.
type EndpointScheduler struct {
	mu           sync.Mutex
	defaultLimit int
	limits       map[string]int
	gates        map[string]*hostGate
}

// DefaultEndpointScheduler returns a scheduler defaulting to 1 concurrent
// inference call per endpoint, overridable via VIBE_SWARM_ENDPOINT_PARALLEL.
func DefaultEndpointScheduler() *EndpointScheduler {
	limit := defaultEndpointParallel
	if raw := strings.TrimSpace(os.Getenv("VIBE_SWARM_ENDPOINT_PARALLEL")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	return NewEndpointScheduler(limit)
}

// NewEndpointScheduler constructs a scheduler allowing limitPerEndpoint
// simultaneous inference requests on each distinct endpoint key.
func NewEndpointScheduler(limitPerEndpoint int) *EndpointScheduler {
	if limitPerEndpoint < 1 {
		limitPerEndpoint = defaultEndpointParallel
	}
	return &EndpointScheduler{
		defaultLimit: limitPerEndpoint,
		limits:       make(map[string]int),
		gates:        make(map[string]*hostGate),
	}
}

// SetLimit configures the concurrency limit for hostKey (canonicalized).
func (s *EndpointScheduler) SetLimit(hostKey string, limit int) {
	if s == nil {
		return
	}
	if limit < 1 {
		limit = defaultEndpointParallel
	}
	key := CanonicalHostKey(hostKey)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limits[key] = limit
	if g, ok := s.gates[key]; ok {
		g.limit = limit
		g.dispatch(s.defaultLimit)
	}
}

func (s *EndpointScheduler) gateLocked(hostKey string) *hostGate {
	key := CanonicalHostKey(hostKey)
	g, ok := s.gates[key]
	if !ok {
		lim := s.defaultLimit
		if configured, exists := s.limits[key]; exists && configured > 0 {
			lim = configured
		}
		g = &hostGate{limit: lim}
		s.gates[key] = g
	}
	return g
}

// Acquire waits for an inference slot on endpointKey (or context cancellation)
// and returns an idempotent release function.
func (s *EndpointScheduler) Acquire(ctx context.Context, endpointKey string) (func(), error) {
	return s.AcquireModel(ctx, endpointKey, "", 0)
}

// AcquireModel waits for an inference slot on hostKey with model-affinity
// batching and bounded drain anti-starvation (up to maxBatchDrain consecutive
// grants before switching to another waiting model). Passing limit > 0 enforces
// a per-call concurrency ceiling; limit <= 0 uses the host's configured limit.
func (s *EndpointScheduler) AcquireModel(ctx context.Context, hostKey, model string, limit int) (func(), error) {
	if s == nil {
		return func() {}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	normModel := strings.ToLower(strings.TrimSpace(model))

	s.mu.Lock()
	g := s.gateLocked(hostKey)
	effLimit := g.effectiveLimit(limit, s.defaultLimit)

	makeRelease := func() func() {
		var once sync.Once
		return func() {
			once.Do(func() {
				s.mu.Lock()
				if g.inFlight > 0 {
					g.inFlight--
				}
				g.dispatch(s.defaultLimit)
				s.mu.Unlock()
			})
		}
	}

	if g.canAcquireNow(normModel, effLimit) {
		if normModel != "" && g.activeModel != normModel {
			g.activeModel = normModel
			g.consecutiveSame = 0
		}
		g.inFlight++
		s.mu.Unlock()
		return makeRelease(), nil
	}

	w := &modelWaiter{
		model: normModel,
		limit: limit,
		ready: make(chan struct{}),
	}
	g.waiters = append(g.waiters, w)
	s.mu.Unlock()

	select {
	case <-w.ready:
		return makeRelease(), nil
	case <-ctx.Done():
		s.mu.Lock()
		if w.granted {
			if g.inFlight > 0 {
				g.inFlight--
			}
			g.dispatch(s.defaultLimit)
			s.mu.Unlock()
			return nil, ctx.Err()
		}
		w.canceled = true
		g.removeWaiter(w)
		g.dispatch(s.defaultLimit)
		s.mu.Unlock()
		return nil, ctx.Err()
	}
}
