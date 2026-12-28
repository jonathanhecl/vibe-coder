package swarm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

type scriptedClient struct {
	mu      sync.Mutex
	handler func(req llm.ChatRequest) ([]llm.Chunk, error)
	calls   []string
}

func (c *scriptedClient) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	c.mu.Lock()
	c.calls = append(c.calls, req.Model)
	h := c.handler
	c.mu.Unlock()

	chunks, err := h(req)
	if err != nil {
		return nil, err
	}
	ch := make(chan llm.Chunk, len(chunks)+1)
	for _, chunk := range chunks {
		ch <- chunk
	}
	close(ch)
	return ch, nil
}

func (c *scriptedClient) ChatSync(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{}, nil
}
func (c *scriptedClient) Tags(ctx context.Context) ([]llm.Model, error) { return nil, nil }
func (c *scriptedClient) Version(ctx context.Context) (string, error)   { return "test", nil }
func (c *scriptedClient) Pull(ctx context.Context, model string, progress func(llm.PullEvent)) error {
	return nil
}

func TestManagerRoutesRolesIsolatesAuthorsAndPublishesOverview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initTestRepo(t)

	speedCli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			return []llm.Chunk{{Delta: "mapped base.txt", Done: true}}, nil
		},
	}
	authorStep := 0
	var authorMu sync.Mutex
	mainCli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			authorMu.Lock()
			authorStep++
			step := authorStep
			authorMu.Unlock()
			if step == 1 {
				return []llm.Chunk{{
					ToolCalls: []llm.MessageToolCall{{
						Function: llm.MessageToolCallFunction{
							Name:      "Write",
							Arguments: map[string]any{"file_path": "swarm_out.txt", "contents": "created by author\n"},
						},
					}},
					Done: true,
				}}, nil
			}
			return []llm.Chunk{{Delta: "wrote swarm_out.txt", Done: true}}, nil
		},
	}

	var snapshots []Snapshot
	var obsMu sync.Mutex
	mgr := NewManager(Config{
		AppCfg: &config.Config{Cwd: repo, ContextWindow: 8192},
		Main:   ModelEndpoint{Client: mainCli, Model: "main-model", EndpointKey: "host-main", Label: "main"},
		Speed:  ModelEndpoint{Client: speedCli, Model: "speed-model", EndpointKey: "host-speed", Label: "speed"},
		Observer: func(s Snapshot) {
			obsMu.Lock()
			snapshots = append(snapshots, s)
			obsMu.Unlock()
		},
	})

	snap, err := mgr.RunBatch(ctx, "add output file", []TaskSpec{
		{ID: "reader-1", Role: RoleReader, Title: "Map base", Prompt: "inspect repo", Tier: TierAuto},
		{ID: "author-1", Role: RoleAuthor, Title: "Write output", Prompt: "create swarm_out.txt", Tier: TierAuto},
	})
	if err != nil {
		t.Fatalf("RunBatch: %v", err)
	}
	if snap.Active || snap.DoneCount != 2 || snap.FailedCount != 0 {
		t.Fatalf("unexpected final snapshot: %+v", snap)
	}
	if len(speedCli.calls) != 1 || speedCli.calls[0] != "speed-model" {
		t.Fatalf("expected reader routed to speed model, got %v", speedCli.calls)
	}
	if len(mainCli.calls) != 2 || mainCli.calls[0] != "main-model" {
		t.Fatalf("expected author routed to main model, got %v", mainCli.calls)
	}
	if _, err := os.Stat(filepath.Join(repo, "swarm_out.txt")); err != nil {
		t.Fatalf("expected author file applied to repo: %v", err)
	}

	inspected, ok := mgr.Inspect("author-1")
	if !ok || inspected.State != StateDone || len(inspected.ChangedFiles) != 1 || inspected.ChangedFiles[0] != "swarm_out.txt" {
		t.Fatalf("unexpected inspect result: ok=%t status=%+v", ok, inspected)
	}

	obsMu.Lock()
	count := len(snapshots)
	obsMu.Unlock()
	if count < 3 {
		t.Fatalf("expected multiple overview snapshots published, got %d", count)
	}
	summary := FormatSummary(snap)
	if !strings.Contains(summary, "2/2 done") || !strings.Contains(summary, "swarm_out.txt") {
		t.Fatalf("unexpected summary:\n%s", summary)
	}
}

func TestManagerPreservesPartialResultsOnWorkerFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	speedCli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			if strings.Contains(req.Messages[len(req.Messages)-1].Content, "fail") {
				return nil, errors.New("simulated failure")
			}
			return []llm.Chunk{{Delta: "ok result", Done: true}}, nil
		},
	}
	mgr := NewManager(Config{
		AppCfg: &config.Config{Cwd: dir, ContextWindow: 8192},
		Main:   ModelEndpoint{Client: speedCli, Model: "main-model", EndpointKey: "local", Label: "main"},
	})
	snap, err := mgr.RunBatch(ctx, "mixed outcome", []TaskSpec{
		{ID: "w-ok", Role: RoleReader, Prompt: "succeed"},
		{ID: "w-bad", Role: RoleReader, Prompt: "please fail"},
	})
	if err != nil {
		t.Fatalf("expected partial success snapshot without aborting batch, got err=%v", err)
	}
	if snap.DoneCount != 1 || snap.FailedCount != 1 {
		t.Fatalf("expected 1 done / 1 failed, got %+v", snap)
	}
}

func TestScopeWorkerParamsRejectsEscape(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, err := scopeWorkerParams("Write", map[string]any{"file_path": "../escape.txt"}, root); err == nil {
		t.Fatal("expected path escape error")
	}
	scoped, err := scopeWorkerParams("Write", map[string]any{"file_path": "sub/ok.txt"}, root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if scoped["file_path"] != filepath.Join(root, "sub", "ok.txt") {
		t.Fatalf("unexpected scoped path: %v", scoped["file_path"])
	}
}

type fakeProber struct {
	mu          sync.Mutex
	probes      map[string]ModelProbe
	invalidated []string
}

func (f *fakeProber) ProbeBatch(context.Context, []ModelEndpoint) map[string]ModelProbe {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]ModelProbe, len(f.probes))
	for k, v := range f.probes {
		out[k] = v
	}
	return out
}

func (f *fakeProber) RecordUsage(string, string, time.Duration, llm.Usage) {}

func (f *fakeProber) Invalidate(hostKey, model string) {
	f.mu.Lock()
	f.invalidated = append(f.invalidated, ProbeKey(hostKey, model))
	f.mu.Unlock()
}

func TestManagerPhasedExecutionAndPlanSummary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initTestRepo(t)

	var orderMu sync.Mutex
	var order []string
	record := func(label string) {
		orderMu.Lock()
		order = append(order, label)
		orderMu.Unlock()
	}

	speedCli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			user := req.Messages[len(req.Messages)-1].Content
			if strings.Contains(user, "read-task") {
				record("reader")
			} else {
				record("verifier")
			}
			return []llm.Chunk{{Delta: "ok", Done: true}}, nil
		},
	}
	mainCli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			record("author")
			return []llm.Chunk{{Delta: "edited", Done: true}}, nil
		},
	}

	prober := &fakeProber{
		probes: map[string]ModelProbe{
			ProbeKey(CanonicalHostKey("http://localhost:11434"), "main-m"):  makeProbe("http://localhost:11434", "main-m", ResidencyGPU, 25, 800*time.Millisecond, true, false),
			ProbeKey(CanonicalHostKey("http://localhost:11434"), "speed-m"): makeProbe("http://localhost:11434", "speed-m", ResidencyGPU, 60, 400*time.Millisecond, true, false),
		},
	}
	mgr := NewManager(Config{
		AppCfg: &config.Config{Cwd: repo, ContextWindow: 8192},
		Main:   ModelEndpoint{Client: mainCli, Model: "main-m", EndpointKey: "http://localhost:11434", Label: "main"},
		Speed:  ModelEndpoint{Client: speedCli, Model: "speed-m", EndpointKey: "http://127.0.0.1:11434/v1", Label: "speed"},
		Prober: prober,
	})

	snap, err := mgr.RunBatch(ctx, "phased run", []TaskSpec{
		{ID: "v1", Role: RoleVerifier, Prompt: "verify-task", Tier: TierAuto},
		{ID: "a1", Role: RoleAuthor, Prompt: "author-task", Tier: TierAuto},
		{ID: "r1", Role: RoleReader, Prompt: "read-task", Tier: TierAuto},
	})
	if err != nil {
		t.Fatalf("RunBatch: %v", err)
	}
	if snap.Profile != string(ProfilePhased) || snap.TotalPhases != 3 {
		t.Fatalf("expected phased 3-phase snapshot, got profile=%q phases=%d", snap.Profile, snap.TotalPhases)
	}
	if len(order) != 3 || order[0] != "reader" || order[1] != "author" || order[2] != "verifier" {
		t.Fatalf("expected reader->author->verifier phase order, got %v", order)
	}
	summary := FormatSummary(snap)
	if !strings.Contains(summary, "Plan: phased") {
		t.Fatalf("expected Plan line in summary:\n%s", summary)
	}
}

func TestManagerAuthorFailureSkipsVerifier(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initTestRepo(t)

	var verifierCalls atomic.Int32
	speedCli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			verifierCalls.Add(1)
			return []llm.Chunk{{Delta: "verified", Done: true}}, nil
		},
	}
	mainCli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			return nil, errors.New("author boom")
		},
	}
	prober := &fakeProber{
		probes: map[string]ModelProbe{
			ProbeKey(CanonicalHostKey("http://localhost:11434"), "main-m"):  makeProbe("http://localhost:11434", "main-m", ResidencyGPU, 25, 800*time.Millisecond, true, false),
			ProbeKey(CanonicalHostKey("http://localhost:11434"), "speed-m"): makeProbe("http://localhost:11434", "speed-m", ResidencyGPU, 60, 400*time.Millisecond, true, false),
		},
	}
	mgr := NewManager(Config{
		AppCfg: &config.Config{Cwd: repo, ContextWindow: 8192},
		Main:   ModelEndpoint{Client: mainCli, Model: "main-m", EndpointKey: "http://localhost:11434", Label: "main"},
		Speed:  ModelEndpoint{Client: speedCli, Model: "speed-m", EndpointKey: "http://localhost:11434", Label: "speed"},
		Prober: prober,
	})

	snap, err := mgr.RunBatch(ctx, "skip verifier", []TaskSpec{
		{ID: "a1", Role: RoleAuthor, Prompt: "edit", Tier: TierAuto},
		{ID: "v1", Role: RoleVerifier, Prompt: "test", Tier: TierAuto},
	})
	if err != nil {
		t.Fatalf("RunBatch: %v", err)
	}
	if verifierCalls.Load() != 0 {
		t.Fatalf("expected verifier skipped when all authors failed, got %d calls", verifierCalls.Load())
	}
	v, ok := mgr.Inspect("v1")
	if !ok || v.State != StateCancelled || !strings.Contains(v.Activity, "skipped (author failed)") {
		t.Fatalf("unexpected verifier status: ok=%t status=%+v (snap=%+v)", ok, v, snap)
	}
}

func TestManagerPreCancelledFastExit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var calls atomic.Int32
	cli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			calls.Add(1)
			return []llm.Chunk{{Delta: "should not run", Done: true}}, nil
		},
	}
	mgr := NewManager(Config{
		AppCfg: &config.Config{Cwd: t.TempDir()},
		Main:   ModelEndpoint{Client: cli, Model: "m", EndpointKey: "local"},
	})
	snap, err := mgr.RunBatch(ctx, "cancelled", []TaskSpec{
		{ID: "r1", Role: RoleReader, Prompt: "hi"},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if calls.Load() != 0 || snap.Active || snap.FailedCount != 1 || snap.Workers[0].State != StateCancelled {
		t.Fatalf("expected fast cancelled exit, calls=%d snap=%+v", calls.Load(), snap)
	}
}

func TestManagerMonotonicSnapshotOrdering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			time.Sleep(5 * time.Millisecond)
			return []llm.Chunk{{Delta: "ok", Done: true}}, nil
		},
	}
	var mu sync.Mutex
	var prevDone int
	var regressed bool
	mgr := NewManager(Config{
		AppCfg: &config.Config{Cwd: t.TempDir()},
		Main:   ModelEndpoint{Client: cli, Model: "m", EndpointKey: "local"},
		Observer: func(s Snapshot) {
			mu.Lock()
			if s.DoneCount < prevDone {
				regressed = true
			}
			prevDone = s.DoneCount
			mu.Unlock()
		},
	})
	_, err := mgr.RunBatch(ctx, "ordering", []TaskSpec{
		{ID: "w1", Role: RoleReader, Prompt: "1"},
		{ID: "w2", Role: RoleReader, Prompt: "2"},
		{ID: "w3", Role: RoleReader, Prompt: "3"},
		{ID: "w4", Role: RoleReader, Prompt: "4"},
	})
	if err != nil {
		t.Fatalf("RunBatch: %v", err)
	}
	if regressed {
		t.Fatal("observed snapshot DoneCount regression")
	}
}

func TestManagerCancelsRemainingPhases(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	repo := initTestRepo(t)

	speedCli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			cancel()
			return []llm.Chunk{{Delta: "mapped", Done: true}}, nil
		},
	}
	var mainCalls atomic.Int32
	mainCli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			mainCalls.Add(1)
			return []llm.Chunk{{Delta: "should not run", Done: true}}, nil
		},
	}
	prober := &fakeProber{
		probes: map[string]ModelProbe{
			ProbeKey(CanonicalHostKey("http://localhost:11434"), "main-m"):  makeProbe("http://localhost:11434", "main-m", ResidencyGPU, 25, 800*time.Millisecond, true, false),
			ProbeKey(CanonicalHostKey("http://localhost:11434"), "speed-m"): makeProbe("http://localhost:11434", "speed-m", ResidencyGPU, 60, 400*time.Millisecond, true, false),
		},
	}
	mgr := NewManager(Config{
		AppCfg: &config.Config{Cwd: repo, ContextWindow: 8192},
		Main:   ModelEndpoint{Client: mainCli, Model: "main-m", EndpointKey: "http://localhost:11434", Label: "main"},
		Speed:  ModelEndpoint{Client: speedCli, Model: "speed-m", EndpointKey: "http://localhost:11434", Label: "speed"},
		Prober: prober,
	})
	snap, err := mgr.RunBatch(ctx, "cancel mid-phases", []TaskSpec{
		{ID: "r1", Role: RoleReader, Prompt: "read", Tier: TierAuto},
		{ID: "a1", Role: RoleAuthor, Prompt: "edit", Tier: TierAuto},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if mainCalls.Load() != 0 {
		t.Fatalf("expected phase 2 author not to start after cancel, got %d calls", mainCalls.Load())
	}
	a1, ok := mgr.Inspect("a1")
	if !ok || a1.State != StateCancelled {
		t.Fatalf("expected remaining queued author swept to cancelled, got ok=%t status=%+v snap=%+v", ok, a1, snap)
	}
}

func TestManagerFailedApplyPreservesBranchAndPatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initTestRepo(t)
	basePath := filepath.Join(repo, "base.txt")

	step := 0
	var stepMu sync.Mutex
	mainCli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			stepMu.Lock()
			step++
			cur := step
			stepMu.Unlock()
			if cur == 1 {
				// Simulate a conflicting unstaged edit in root before apply.
				if err := os.WriteFile(basePath, []byte("root conflicting line\n"), 0o644); err != nil {
					return nil, err
				}
				return []llm.Chunk{{
					ToolCalls: []llm.MessageToolCall{{
						Function: llm.MessageToolCallFunction{
							Name:      "Write",
							Arguments: map[string]any{"file_path": "base.txt", "contents": "author conflicting line\n"},
						},
					}},
					Done: true,
				}}, nil
			}
			return []llm.Chunk{{Delta: "wrote conflict", Done: true}}, nil
		},
	}

	mgr := NewManager(Config{
		AppCfg: &config.Config{Cwd: repo, ContextWindow: 8192},
		Main:   ModelEndpoint{Client: mainCli, Model: "main-m", EndpointKey: "local", Label: "main"},
	})
	snap, err := mgr.RunBatch(ctx, "conflict test", []TaskSpec{
		{ID: "author-conf", Role: RoleAuthor, Prompt: "overwrite base.txt", Tier: TierMain},
	})
	if err != nil {
		t.Fatalf("RunBatch: %v", err)
	}
	if snap.FailedCount != 1 {
		t.Fatalf("expected apply conflict failure, got %+v", snap)
	}
	w, _ := mgr.Inspect("author-conf")
	if !strings.Contains(w.Err, "branch:") || !strings.Contains(w.Err, "patch:") {
		t.Fatalf("expected saved branch & patch hints in error, got %q", w.Err)
	}
	patchFile := filepath.Join(repo, WorktreeRootDir, "author-conf-conflict.patch")
	if _, err := os.Stat(patchFile); err != nil {
		t.Fatalf("expected saved conflict patch at %s: %v", patchFile, err)
	}
}

func TestManagerRunBatchRequestForwardsToolExec(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	step := 0
	var stepMu sync.Mutex
	var execCalled atomic.Int32
	cli := &scriptedClient{
		handler: func(req llm.ChatRequest) ([]llm.Chunk, error) {
			stepMu.Lock()
			step++
			cur := step
			stepMu.Unlock()
			if cur == 1 {
				return []llm.Chunk{{
					ToolCalls: []llm.MessageToolCall{{
						Function: llm.MessageToolCallFunction{
							Name:      "Glob",
							Arguments: map[string]any{"pattern": "*.go"},
						},
					}},
					Done: true,
				}}, nil
			}
			return []llm.Chunk{{Delta: "done", Done: true}}, nil
		},
	}
	mgr := NewManager(Config{
		AppCfg: &config.Config{Cwd: t.TempDir(), ContextWindow: 8192},
		Main:   ModelEndpoint{Client: cli, Model: "m", EndpointKey: "local", Label: "main"},
	})
	_, err := mgr.RunBatchRequest(ctx, tools.SwarmRequest{
		Goal: "forward exec",
		Tasks: []tools.SwarmTaskSpec{
			{ID: "r1", Role: "reader", Prompt: "glob files"},
		},
		ToolExec: func(ctx context.Context, name string, params map[string]any) (string, error) {
			execCalled.Add(1)
			return "delegated:" + name, nil
		},
	})
	if err != nil {
		t.Fatalf("RunBatchRequest: %v", err)
	}
	if execCalled.Load() != 1 {
		t.Fatalf("expected ToolExec callback invoked once, got %d", execCalled.Load())
	}
}

func TestManagerRewireInvalidatesProber(t *testing.T) {
	t.Parallel()
	prober := &fakeProber{}
	mgr := NewManager(Config{
		Main:   ModelEndpoint{Model: "old-main", EndpointKey: "http://localhost:11434"},
		Speed:  ModelEndpoint{Model: "old-speed", EndpointKey: "http://remote:11434"},
		Prober: prober,
	})
	mgr.Rewire(
		ModelEndpoint{Model: "new-main", EndpointKey: "http://localhost:11434"},
		ModelEndpoint{Model: "new-speed", EndpointKey: "http://remote:11434"},
	)
	if len(prober.invalidated) != 2 {
		t.Fatalf("expected 2 invalidated keys, got %v", prober.invalidated)
	}
}
