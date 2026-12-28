package swarm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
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
