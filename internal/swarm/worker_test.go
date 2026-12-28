package swarm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

type recordingProber struct {
	mu      sync.Mutex
	records []recordedUsage
}

type recordedUsage struct {
	hostKey string
	model   string
	ttft    time.Duration
	usage   llm.Usage
}

func (r *recordingProber) ProbeBatch(_ context.Context, _ []ModelEndpoint) map[string]ModelProbe {
	return nil
}

func (r *recordingProber) RecordUsage(hostKey, model string, ttft time.Duration, usage llm.Usage) {
	r.mu.Lock()
	r.records = append(r.records, recordedUsage{hostKey: hostKey, model: model, ttft: ttft, usage: usage})
	r.mu.Unlock()
}

func (r *recordingProber) Invalidate(_, _ string) {}

type stallingClient struct{}

func (c *stallingClient) Chat(ctx context.Context, _ llm.ChatRequest) (<-chan llm.Chunk, error) {
	ch := make(chan llm.Chunk)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}
func (c *stallingClient) ChatSync(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{}, nil
}
func (c *stallingClient) Tags(context.Context) ([]llm.Model, error) { return nil, nil }
func (c *stallingClient) Version(context.Context) (string, error)   { return "test", nil }
func (c *stallingClient) Pull(context.Context, string, func(llm.PullEvent)) error {
	return nil
}

func TestParseWorkerInvokesBalancedJSONWithInnerCloseTag(t *testing.T) {
	t.Parallel()
	reply := `<invoke name="Write">{"file_path":"doc.txt","contents":"literal </invoke> inside json"}</invoke>`
	calls := parseWorkerInvokes(reply, 4)
	if len(calls) != 1 {
		t.Fatalf("expected 1 parsed call, got %d (%+v)", len(calls), calls)
	}
	if calls[0].name != "Write" {
		t.Fatalf("expected Write, got %q", calls[0].name)
	}
	got, _ := calls[0].params["contents"].(string)
	if got != "literal </invoke> inside json" {
		t.Fatalf("unexpected contents: %q", got)
	}
}

func TestScopeWorkerParamsRejectsSymlinkEscape(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := scopeWorkerParams("Write", map[string]any{"file_path": "escape/pwn.txt"}, root); err == nil {
		t.Fatal("expected symlink escape rejected for Write")
	}
	if _, err := scopeWorkerParams("Glob", map[string]any{"path": "escape"}, root); err == nil {
		t.Fatal("expected symlink escape rejected for Glob")
	}
}

func TestWorkerCapabilitiesContextThinkAndTools(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		ContextWindow:    32768,
		OllamaThinkLevel: "high",
		ToolsByModel:     map[string]bool{"no-tools-model": false},
	}
	opts := workerRunOptions{
		HasProbe: true,
		Probe: ModelProbe{
			Residency: ResidencyCPU,
			Caps: ModelCapabilities{
				LiveCtxLength:    12288,
				TrainedCtxLength: 32768,
				Thinking:         CapUnsupported,
				Tools:            CapConfirmed,
			},
		},
	}
	// Never shrink below live loaded context length even on CPU.
	if got := resolveWorkerNumCtx(cfg, RoleReader, opts); got != 12288 {
		t.Fatalf("expected live ctx preserved (12288), got %d", got)
	}
	// Without LiveCtxLength, CPU reader clamps to 4096.
	cpuOpts := workerRunOptions{HasProbe: true, Probe: ModelProbe{Residency: ResidencyCPU}}
	if got := resolveWorkerNumCtx(cfg, RoleReader, cpuOpts); got != 4096 {
		t.Fatalf("expected CPU reader ctx=4096, got %d", got)
	}
	// Reader and speed verifier always disable thinking.
	if th := resolveWorkerThink(cfg, RoleReader, ModelEndpoint{Label: "main"}, workerRunOptions{}); th == nil || th.Enabled {
		t.Fatalf("expected reader think disabled, got %+v", th)
	}
	if th := resolveWorkerThink(cfg, RoleVerifier, ModelEndpoint{Label: "speed"}, workerRunOptions{}); th == nil || th.Enabled {
		t.Fatalf("expected speed verifier think disabled, got %+v", th)
	}
	// Author respects unsupported thinking probe (omits think / clamped off).
	if th := resolveWorkerThink(cfg, RoleAuthor, ModelEndpoint{Label: "main"}, opts); th != nil && th.Enabled {
		t.Fatalf("expected unsupported author think disabled/omitted, got %+v", th)
	}
	// ToolsByModel pre-seed disables native tools.
	if workerToolsSupported(cfg, ModelEndpoint{Model: "no-tools-model"}, workerRunOptions{}) {
		t.Fatal("expected ToolsByModel=false to disable native tools")
	}
	// Speed keep_alive must never pin VRAM (-1).
	cfg.KeepAliveWorker = -1
	if ka := resolveWorkerKeepAlive(cfg, ModelEndpoint{Label: "speed"}); ka < 0 {
		t.Fatalf("expected speed keep_alive >= 0, got %d", ka)
	}
}

func TestWorkerEmptyReplyRetriesAndFailsWhenStillEmpty(t *testing.T) {
	t.Parallel()
	attempts := 0
	cli := &scriptedClient{
		handler: func(_ llm.ChatRequest) ([]llm.Chunk, error) {
			attempts++
			return []llm.Chunk{{Delta: "", Done: true}}, nil
		},
	}
	mgr := NewManager(Config{
		AppCfg: &config.Config{Cwd: t.TempDir()},
		Main:   ModelEndpoint{Client: cli, Model: "m", EndpointKey: "local", Label: "main"},
	})
	_, err := mgr.runWorker(context.Background(), TaskSpec{ID: "e1", Role: RoleReader, Prompt: "hi", MaxTurns: 2}, mgr.cfg.Main, t.TempDir(), workerRunOptions{}, nil)
	if err == nil || !strings.Contains(err.Error(), "empty response") {
		t.Fatalf("expected empty response error after retry, got err=%v", err)
	}
	if attempts != 2 {
		t.Fatalf("expected 1 retry (2 attempts), got %d", attempts)
	}
}

func TestWorkerNoProgressGuardAndToolExecAndRootLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cli := &scriptedClient{
		handler: func(_ llm.ChatRequest) ([]llm.Chunk, error) {
			return []llm.Chunk{{
				ToolCalls: []llm.MessageToolCall{{
					Function: llm.MessageToolCallFunction{
						Name:      "Bash",
						Arguments: map[string]any{"command": "echo hi"},
					},
				}},
				Done: true,
			}}, nil
		},
	}
	var rootLock sync.RWMutex
	execCalls := 0
	prober := &recordingProber{}
	mgr := NewManager(Config{
		AppCfg: &config.Config{Cwd: dir},
		Main:   ModelEndpoint{Client: cli, Model: "m", EndpointKey: "http://localhost:11434", Label: "main"},
	})
	opts := workerRunOptions{
		Prober:   prober,
		RootLock: &rootLock,
		ToolExec: func(_ context.Context, name string, _ map[string]any) (string, error) {
			execCalls++
			if name != "Bash" {
				return "", errors.New("unexpected tool")
			}
			// Verify RLock is held by trying TryLock (must fail while RLocked).
			if rootLock.TryLock() {
				rootLock.Unlock()
				return "", errors.New("expected RootLock RLock held around verifier Bash")
			}
			return "same-output", nil
		},
	}
	_, err := mgr.runWorker(context.Background(), TaskSpec{ID: "v1", Role: RoleVerifier, Prompt: "check", MaxTurns: 6}, mgr.cfg.Main, dir, opts, nil)
	if err == nil || !strings.Contains(err.Error(), "no progress") {
		t.Fatalf("expected no progress stop, got err=%v", err)
	}
	if execCalls != workerNoProgressLimit {
		t.Fatalf("expected %d tool calls before loop stop, got %d", workerNoProgressLimit, execCalls)
	}
}

func TestWorkerTurnTimeoutReleasesSchedulerSlotAndRecordsUsage(t *testing.T) {
	prevTurn := workerTurnTimeoutOverride
	workerTurnTimeoutOverride = 40 * time.Millisecond
	t.Cleanup(func() { workerTurnTimeoutOverride = prevTurn })

	sched := NewEndpointScheduler(1)
	mgr := NewManager(Config{
		AppCfg:    &config.Config{Cwd: t.TempDir()},
		Scheduler: sched,
		Main:      ModelEndpoint{Client: &stallingClient{}, Model: "stall", EndpointKey: "http://127.0.0.1:11434", Label: "main"},
	})
	_, err := mgr.runWorker(context.Background(), TaskSpec{ID: "s1", Role: RoleReader, Prompt: "stall", MaxTurns: 1}, mgr.cfg.Main, t.TempDir(), workerRunOptions{}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded on stall, got %v", err)
	}
	// Scheduler slot must be released immediately after timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	rel, err := sched.AcquireModel(ctx, CanonicalHostKey("http://127.0.0.1:11434"), "stall", 1)
	if err != nil {
		t.Fatalf("expected scheduler slot released after timeout: %v", err)
	}
	rel()

	// Verify passive RecordUsage fires on normal turn with Usage.
	prober := &recordingProber{}
	okCli := &scriptedClient{
		handler: func(_ llm.ChatRequest) ([]llm.Chunk, error) {
			return []llm.Chunk{{
				Delta: "ok",
				Done:  true,
				Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 5},
			}}, nil
		},
	}
	mgr.Rewire(ModelEndpoint{Client: okCli, Model: "okm", EndpointKey: "http://localhost:11434", Label: "main"}, ModelEndpoint{})
	_, err = mgr.runWorker(context.Background(), TaskSpec{ID: "u1", Role: RoleReader, Prompt: "ok", MaxTurns: 1}, mgr.cfg.Main, t.TempDir(), workerRunOptions{Prober: prober}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	prober.mu.Lock()
	got := len(prober.records)
	prober.mu.Unlock()
	if got != 1 {
		t.Fatalf("expected 1 passive RecordUsage call, got %d", got)
	}
}

func TestTruncateWorkerOutputAndActivityPreserveUTF8(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", maxWorkerObsChars+20)
	got := truncateWorkerOutput(long)
	if !utf8.ValidString(got) {
		t.Fatal("truncateWorkerOutput split a multi-byte UTF-8 rune")
	}
	act := formatWorkerActivity("Read", map[string]any{"file_path": strings.Repeat("日", 60)})
	if !utf8.ValidString(act) {
		t.Fatal("formatWorkerActivity split a multi-byte UTF-8 rune")
	}
}
