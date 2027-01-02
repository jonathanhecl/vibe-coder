package sidecar

import (
	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/decision"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"golang.org/x/sync/singleflight"
)

// DefaultSummariseThreshold is the byte length above which a tool output is
// considered "too big" and worth condensing through the sidecar before it
// hits the main model's context. It is deliberately above 32 KiB: only a
// single dump that can threaten a small local window on its own pays the
// sidecar round-trip. Anything smaller stays verbatim and is left to masking
// and compaction, which cost less and lose less detail.
const DefaultSummariseThreshold = 33 * 1024

const (
	defaultMaxParallel = 2
	defaultCacheSize   = 64
)

// Pool is the agent-facing handle. Construct one per Agent via New.
//
// The zero value is **not** usable; always go through New so the cache and
// semaphore are initialised together.
type Pool struct {
	cfg        *config.Config
	client     llm.Client
	mainClient llm.Client
	decider    decision.Decider

	sem   chan struct{}
	sf    singleflight.Group
	cache *lruCache

	threshold int
}

// SetMainClient sets the main-model client used as a failover target when a
// dedicated sidecar request fails (transport error, timeout, or missing model).
func (p *Pool) SetMainClient(c llm.Client) {
	if p == nil {
		return
	}
	p.mainClient = c
}

// SetDecider attaches a decision model decider to the sidecar pool.
func (p *Pool) SetDecider(d decision.Decider) {
	p.decider = d
}

// Decider returns the attached decision decider, if any.
func (p *Pool) Decider() decision.Decider {
	return p.decider
}

// Option lets tests tune internals without exposing them on Config.
type Option func(*Pool)

// WithMaxParallel limits how many concurrent sidecar calls are in flight.
// Local Ollama is single-GPU and serialises by default; values >2 only help
// when the sidecar lives on a CPU-only or different host.
func WithMaxParallel(n int) Option {
	return func(p *Pool) {
		if n < 1 {
			n = 1
		}
		p.sem = make(chan struct{}, n)
	}
}

// WithSummariseThreshold overrides the byte threshold for
// SummariseToolOutput. Useful for tests that want to force the path.
func WithSummariseThreshold(n int) Option {
	return func(p *Pool) {
		if n < 0 {
			n = 0
		}
		p.threshold = n
	}
}

// WithCacheSize bounds the LRU cache. <=0 disables caching.
func WithCacheSize(n int) Option {
	return func(p *Pool) {
		p.cache = newLRU(n)
	}
}

// New builds a Pool. Safe to call with a nil llm.Client or a config with
// neither a sidecar nor a main model; in those cases Enabled() returns false
// and every method short-circuits. An unbound sidecar role runs on the main
// model through the client passed here.
func New(cfg *config.Config, client llm.Client, opts ...Option) *Pool {
	p := &Pool{
		cfg:       cfg,
		client:    client,
		sem:       make(chan struct{}, defaultMaxParallel),
		cache:     newLRU(defaultCacheSize),
		threshold: DefaultSummariseThreshold,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Enabled reports whether the sidecar is wired and ready. Callers should
// check this first to avoid even computing the inputs when the user opted
// out of compaction/summarisation.
func (p *Pool) Enabled() bool {
	if p == nil || p.client == nil || p.cfg == nil {
		return false
	}
	return p.cfg.SidecarInUse()
}

// Threshold exposes the configured byte threshold so callers can decide
// whether to bother building inputs.
func (p *Pool) Threshold() int {
	if p == nil {
		return DefaultSummariseThreshold
	}
	return p.threshold
}

// ChatClient returns the underlying ollama client, or nil when the pool is not
// wired. Callers can use it as a temporary substitute for the main model's
// client when the main endpoint is unreachable.
func (p *Pool) ChatClient() llm.Client {
	if p == nil {
		return nil
	}
	return p.client
}

// targetModel is the model that answers sidecar calls: the bound sidecar
// model, or the main model when the sidecar role is unbound.
func (p *Pool) targetModel() string {
	if p == nil || p.cfg == nil {
		return ""
	}
	return p.cfg.SidecarTargetModel()
}

// keepAliveRole keeps the main model hot when it also serves sidecar work; a
// dedicated sidecar keeps the worker keep-alive.
func (p *Pool) keepAliveRole() config.Role {
	if p != nil && p.cfg != nil && p.cfg.SidecarUsesMain() {
		return config.RoleMain
	}
	return config.RoleSidecar
}
