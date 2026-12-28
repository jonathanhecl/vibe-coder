package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

func TestToolModeBlockBlocksSwarmWritesInPlanAndReviewModes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Config{Cwd: dir, ContextWindow: 4096}
	reg := tools.NewRegistry()
	perm := permissions.NewManager(&config.Config{Cwd: dir, YesMode: true})
	sess := session.New(cfg)
	ag := New(cfg, nil, reg, perm, sess, &fakeUI{})
	swarmTool := tools.NewSwarmTool(nil)

	writerParams := map[string]any{
		"goal":  "edit code",
		"tasks": []any{map[string]any{"role": "author", "prompt": "edit a.go"}},
	}
	verifierParams := map[string]any{
		"goal":  "verify code",
		"tasks": []any{map[string]any{"role": "verifier", "prompt": "run tests"}},
	}
	readerParams := map[string]any{
		"goal":  "read code",
		"tasks": []any{map[string]any{"role": "reader", "prompt": "map files"}},
	}

	ag.EnterPlanMode()
	if msg := ag.toolModeBlock(swarmTool, writerParams); !strings.Contains(msg, "plan mode") {
		t.Fatalf("expected author swarm blocked in plan mode, got %q", msg)
	}
	if msg := ag.toolModeBlock(swarmTool, verifierParams); !strings.Contains(msg, "plan mode") {
		t.Fatalf("expected verifier swarm blocked in plan mode, got %q", msg)
	}
	if msg := ag.toolModeBlock(swarmTool, readerParams); msg != "" {
		t.Fatalf("expected reader swarm allowed in plan mode, got %q", msg)
	}
	ag.ExitPlanMode()

	ag.EnterReviewMode()
	if msg := ag.toolModeBlock(swarmTool, writerParams); !strings.Contains(msg, "review mode") {
		t.Fatalf("expected author swarm blocked in review mode, got %q", msg)
	}
	if msg := ag.toolModeBlock(swarmTool, verifierParams); !strings.Contains(msg, "review mode") {
		t.Fatalf("expected verifier swarm blocked in review mode, got %q", msg)
	}
	if msg := ag.toolModeBlock(swarmTool, readerParams); msg != "" {
		t.Fatalf("expected reader swarm allowed in review mode, got %q", msg)
	}
}

type barrierTool struct {
	name    string
	entered chan struct{}
	release chan struct{}
}

func (b *barrierTool) Name() string        { return b.name }
func (b *barrierTool) Description() string { return "barrier test tool" }
func (b *barrierTool) Schema() tools.Schema {
	return tools.Schema{Type: "function", Function: tools.FunctionSchema{Name: b.name}}
}
func (b *barrierTool) Execute(_ context.Context, _ map[string]any) tools.Result {
	b.entered <- struct{}{}
	<-b.release
	return tools.Result{Output: "ok"}
}

func TestExecuteDelegatedToolReleasesLockDuringSlowNonEditExecution(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Config{Cwd: dir, ContextWindow: 4096}
	reg := tools.NewRegistry()
	bt := &barrierTool{
		name:    "SlowCheck",
		entered: make(chan struct{}, 2),
		release: make(chan struct{}),
	}
	reg.Register(bt)
	perm := permissions.NewManager(&config.Config{Cwd: dir, YesMode: true})
	ag := New(cfg, nil, reg, perm, session.New(cfg), &fakeUI{})

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := ag.executeDelegatedTool(context.Background(), bt, map[string]any{})
			errs <- err
		}()
	}

	timeout := time.After(2 * time.Second)
	for i := 0; i < 2; i++ {
		select {
		case <-bt.entered:
		case <-timeout:
			close(bt.release)
			t.Fatal("expected concurrent delegated non-edit executions to overlap without holding delegatedMu")
		}
	}
	close(bt.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("unexpected delegated error: %v", err)
		}
	}
}
