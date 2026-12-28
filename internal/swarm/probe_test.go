package swarm

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

type fakeProbeClient struct {
	mu          sync.Mutex
	psModels    []llm.RunningModel
	psErr       error
	psCalls     atomic.Int32
	showModel   llm.Model
	showErr     error
	showDelay   time.Duration
	showCalls   atomic.Int32
	tagsModels  []llm.Model
	tagsErr     error
	chatCalls   atomic.Int32
	chatDelay   time.Duration
	chatErr     error
	lastChatReq llm.ChatRequest
	chatUsage   *llm.Usage
	toolsOff    map[string]bool
}

func (f *fakeProbeClient) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	f.chatCalls.Add(1)
	f.mu.Lock()
	f.lastChatReq = req
	delay := f.chatDelay
	err := f.chatErr
	usage := f.chatUsage
	f.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}
	ch := make(chan llm.Chunk, 2)
	ch <- llm.Chunk{Delta: "OK"}
	ch <- llm.Chunk{Done: true, Usage: usage}
	close(ch)
	return ch, nil
}

func (f *fakeProbeClient) ChatSync(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{Content: "OK"}, nil
}

func (f *fakeProbeClient) Tags(context.Context) ([]llm.Model, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tagsModels, f.tagsErr
}

func (f *fakeProbeClient) Version(context.Context) (string, error) {
	return "0.6.0", nil
}

func (f *fakeProbeClient) Pull(context.Context, string, func(llm.PullEvent)) error {
	return nil
}

func (f *fakeProbeClient) Show(ctx context.Context, model string) (llm.Model, error) {
	f.showCalls.Add(1)
	f.mu.Lock()
	delay := f.showDelay
	out := f.showModel
	err := f.showErr
	f.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return llm.Model{}, ctx.Err()
		}
	}
	if err != nil {
		return llm.Model{}, err
	}
	if out.Name == "" {
		out.Name = model
	}
	return out, nil
}

func (f *fakeProbeClient) Ps(context.Context) ([]llm.RunningModel, error) {
	f.psCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.psModels, f.psErr
}

func (f *fakeProbeClient) ToolsUnsupported(model string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.toolsOff[model]
}

func TestClassifyResidency(t *testing.T) {
	tests := []struct {
		name string
		size int64
		vram int64
		want ResidencyKind
	}{
		{"unknown zero size", 0, 0, ResidencyUnknown},
		{"cpu only", 1000, 0, ResidencyCPU},
		{"full gpu", 1000, 1000, ResidencyGPU},
		{"gpu slack 96pct", 1000, 960, ResidencyGPU},
		{"mixed 50pct", 1000, 500, ResidencyMixed},
		{"mixed 94pct", 1000, 940, ResidencyMixed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyResidency(tc.size, tc.vram); got != tc.want {
				t.Fatalf("classifyResidency(%d, %d) = %q, want %q", tc.size, tc.vram, got, tc.want)
			}
		})
	}
}

func TestProberSkipsWarmupWhenOtherModelLoaded(t *testing.T) {
	cli := &fakeProbeClient{
		psModels: []llm.RunningModel{
			{Name: "main:27b", Model: "main:27b", SizeBytes: 1000, SizeVRAMBytes: 1000, ContextLength: 32768},
		},
		showModel: llm.Model{Capabilities: []string{"completion", "tools", "thinking"}, CapabilitiesKnown: true, ContextLength: 32768},
		chatUsage: &llm.Usage{CompletionTokens: 10, EvalDuration: 200 * time.Millisecond},
	}
	p := NewProber()
	res := p.ProbeBatch(context.Background(), []ModelEndpoint{
		{Client: cli, Model: "main:27b", EndpointKey: "http://localhost:11434"},
		{Client: cli, Model: "speed:4b", EndpointKey: "http://127.0.0.1:11434"},
	})
	if cli.psCalls.Load() != 1 {
		t.Errorf("expected single /api/ps call across aliased loopback host, got %d", cli.psCalls.Load())
	}
	hk := CanonicalHostKey("http://localhost:11434")
	mainProbe := res[ProbeKey(hk, "main:27b")]
	speedProbe := res[ProbeKey(hk, "speed:4b")]

	if !mainProbe.Loaded || mainProbe.Residency != ResidencyGPU || !mainProbe.WarmupRan {
		t.Errorf("expected main loaded on GPU and warmed up, got %+v", mainProbe)
	}
	if cli.lastChatReq.Options.NumCtx != 32768 {
		t.Errorf("expected warmup to reuse live ctx 32768, got %d", cli.lastChatReq.Options.NumCtx)
	}
	if speedProbe.Loaded || speedProbe.WarmupRan || speedProbe.WarmupSkipped != "avoid-evict" {
		t.Errorf("expected speed warmup skipped with avoid-evict, got %+v", speedProbe)
	}
	if mainProbe.CoResidencyKnown || mainProbe.CoResidencySafe {
		t.Errorf("expected unknown co-residency when only one model loaded, got %+v", mainProbe)
	}
}

func TestProberCoResidencyDetection(t *testing.T) {
	cli := &fakeProbeClient{
		psModels: []llm.RunningModel{
			{Name: "main:8b", SizeBytes: 1000, SizeVRAMBytes: 1000, ContextLength: 16384},
			{Name: "speed:2b", SizeBytes: 500, SizeVRAMBytes: 500, ContextLength: 8192},
		},
		showModel: llm.Model{Capabilities: []string{"completion", "tools"}, CapabilitiesKnown: true},
	}
	p := NewProber(WithSkipWarmup(true))
	res := p.ProbeBatch(context.Background(), []ModelEndpoint{
		{Client: cli, Model: "main:8b", EndpointKey: "http://localhost:11434"},
		{Client: cli, Model: "speed:2b", EndpointKey: "http://localhost:11434"},
	})
	hk := CanonicalHostKey("http://localhost:11434")
	if !res[ProbeKey(hk, "main:8b")].CoResidencyKnown || !res[ProbeKey(hk, "main:8b")].CoResidencySafe {
		t.Fatalf("expected co-residency safe when both loaded on GPU, got %+v", res[ProbeKey(hk, "main:8b")])
	}

	// Switch speed to mixed -> co-residency unsafe.
	cli.psModels[1].SizeVRAMBytes = 250
	p.Invalidate(hk, "")
	res = p.ProbeBatch(context.Background(), []ModelEndpoint{
		{Client: cli, Model: "main:8b", EndpointKey: "http://localhost:11434"},
		{Client: cli, Model: "speed:2b", EndpointKey: "http://localhost:11434"},
	})
	pr := res[ProbeKey(hk, "main:8b")]
	if !pr.CoResidencyKnown || pr.CoResidencySafe {
		t.Fatalf("expected co-residency known=true safe=false when mixed, got %+v", pr)
	}
}

func TestProberTTLCachingAndNegativeCache(t *testing.T) {
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	cli := &fakeProbeClient{
		showModel: llm.Model{Capabilities: []string{"completion", "tools"}, CapabilitiesKnown: true},
		chatUsage: &llm.Usage{CompletionTokens: 20, EvalDuration: 500 * time.Millisecond},
	}
	p := NewProber(WithClock(func() time.Time { return now }))
	eps := []ModelEndpoint{{Client: cli, Model: "qwen3:8b", EndpointKey: "http://localhost:11434"}}

	p.ProbeBatch(context.Background(), eps)
	if cli.showCalls.Load() != 1 || cli.chatCalls.Load() != 1 {
		t.Fatalf("expected 1 show and 1 warmup, got show=%d chat=%d", cli.showCalls.Load(), cli.chatCalls.Load())
	}

	// Within TTLs: neither show nor warmup repeats.
	now = now.Add(2 * time.Minute)
	p.ProbeBatch(context.Background(), eps)
	if cli.showCalls.Load() != 1 || cli.chatCalls.Load() != 1 {
		t.Fatalf("expected cached show/perf, got show=%d chat=%d", cli.showCalls.Load(), cli.chatCalls.Load())
	}

	// After perfTTL (5m) but within capsTTL (10m): only warmup repeats.
	now = now.Add(4 * time.Minute)
	p.ProbeBatch(context.Background(), eps)
	if cli.showCalls.Load() != 1 || cli.chatCalls.Load() != 2 {
		t.Fatalf("expected perf refresh only, got show=%d chat=%d", cli.showCalls.Load(), cli.chatCalls.Load())
	}

	// Negative cache test.
	dead := &fakeProbeClient{showErr: errors.New("connection refused")}
	deadEps := []ModelEndpoint{{Client: dead, Model: "bad:1b", EndpointKey: "http://remote:11434"}}
	p.ProbeBatch(context.Background(), deadEps)
	p.ProbeBatch(context.Background(), deadEps)
	if dead.showCalls.Load() != 1 {
		t.Fatalf("expected negative cache to suppress repeat probe, got %d calls", dead.showCalls.Load())
	}
	now = now.Add(31 * time.Second)
	p.ProbeBatch(context.Background(), deadEps)
	if dead.showCalls.Load() != 2 {
		t.Fatalf("expected negative cache expiry after 30s, got %d calls", dead.showCalls.Load())
	}
}

func TestProberSingleflightCoalescesConcurrentCalls(t *testing.T) {
	cli := &fakeProbeClient{
		showDelay: 30 * time.Millisecond,
		showModel: llm.Model{Capabilities: []string{"completion"}, CapabilitiesKnown: true},
	}
	p := NewProber(WithSkipWarmup(true))
	eps := []ModelEndpoint{{Client: cli, Model: "qwen3:8b", EndpointKey: "http://localhost:11434"}}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.ProbeBatch(context.Background(), eps)
		}()
	}
	wg.Wait()
	if got := cli.showCalls.Load(); got != 1 {
		t.Fatalf("expected singleflight to coalesce show calls to 1, got %d", got)
	}
}

func TestProberTimeoutReturnsPartialResult(t *testing.T) {
	cli := &fakeProbeClient{
		showDelay: 250 * time.Millisecond,
		showModel: llm.Model{Capabilities: []string{"completion"}, CapabilitiesKnown: true},
	}
	p := NewProber(WithProbeTimeouts(50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond))
	res := p.ProbeBatch(context.Background(), []ModelEndpoint{{Client: cli, Model: "slow:70b", EndpointKey: "http://remote:11434"}})
	pr := res[ProbeKey(CanonicalHostKey("http://remote:11434"), "slow:70b")]
	if !pr.Healthy || pr.WarmupSkipped != "timeout" {
		t.Fatalf("expected non-blocking healthy timeout fallback, got %+v", pr)
	}
}

func TestProberRecordUsageRefreshesPerfAndSkipsWarmup(t *testing.T) {
	cli := &fakeProbeClient{
		showModel: llm.Model{Capabilities: []string{"completion", "tools"}, CapabilitiesKnown: true},
	}
	p := NewProber()
	p.RecordUsage("http://localhost:11434", "qwen3:8b", 1200*time.Millisecond, llm.Usage{
		CompletionTokens: 50,
		EvalDuration:     1 * time.Second,
		LoadDuration:     400 * time.Millisecond,
	})
	res := p.ProbeBatch(context.Background(), []ModelEndpoint{{Client: cli, Model: "qwen3:8b", EndpointKey: "http://localhost:11434"}})
	pr := res[ProbeKey(CanonicalHostKey("http://localhost:11434"), "qwen3:8b")]
	if cli.chatCalls.Load() != 0 {
		t.Errorf("expected RecordUsage to skip active warmup, got %d chat calls", cli.chatCalls.Load())
	}
	if pr.TokensPerSec != 50 || pr.TTFT != 800*time.Millisecond || pr.LoadDuration != 400*time.Millisecond {
		t.Errorf("unexpected passive perf metrics: %+v", pr)
	}
}
