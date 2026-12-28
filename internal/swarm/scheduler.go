package swarm

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
)

const defaultEndpointParallel = 1

// EndpointScheduler gates concurrent model inference per endpoint key so a
// single local GPU serializes LLM calls without thrashing VRAM, while distinct
// providers/hosts run in true parallel and tool execution overlaps GPU work.
type EndpointScheduler struct {
	mu    sync.Mutex
	limit int
	sems  map[string]chan struct{}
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
		limit: limitPerEndpoint,
		sems:  make(map[string]chan struct{}),
	}
}

func (s *EndpointScheduler) semFor(endpointKey string) chan struct{} {
	key := strings.ToLower(strings.TrimRight(strings.TrimSpace(endpointKey), "/"))
	if key == "" {
		key = "default"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ch, ok := s.sems[key]
	if !ok {
		ch = make(chan struct{}, s.limit)
		s.sems[key] = ch
	}
	return ch
}

// Acquire waits for an inference slot on endpointKey (or context cancellation)
// and returns an idempotent release function.
func (s *EndpointScheduler) Acquire(ctx context.Context, endpointKey string) (func(), error) {
	if s == nil {
		return func() {}, nil
	}
	ch := s.semFor(endpointKey)
	select {
	case ch <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() { <-ch })
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
