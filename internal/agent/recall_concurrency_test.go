package agent

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/vmem"
)

type slowQueryRAG struct {
	delay time.Duration
	text  string
}

func (s slowQueryRAG) QueryText(ctx context.Context, _ string, _ int) (string, error) {
	select {
	case <-time.After(s.delay):
		return s.text, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

type slowEmbedClient struct {
	llm.Client
	delay time.Duration
	calls atomic.Int32
}

func (c *slowEmbedClient) Embed(ctx context.Context, _ string, inputs []string) ([][]float64, error) {
	c.calls.Add(1)
	select {
	case <-time.After(c.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	out := make([][]float64, len(inputs))
	for i := range out {
		out[i] = []float64{1, 0, 0}
	}
	return out, nil
}

func TestCollectRunContextRunsRAGAndVmemConcurrently(t *testing.T) {
	ctx := context.Background()
	ag, _ := newTestAgent(t, "", fakeClient{})
	defer ag.Close()

	if err := ag.EnablePagedContext(ctx, vmem.ModeHybrid); err != nil {
		t.Fatalf("EnablePagedContext: %v", err)
	}
	_, store, _ := ag.activeVMem()
	n, err := store.AddNode(ctx, vmem.Node{
		Level:   1,
		Kind:    vmem.KindEpisode,
		Status:  vmem.StatusActive,
		Title:   "fix bug auth",
		Summary: "fix bug in auth flow",
		Content: "fix bug details",
	}, nil)
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	if err := store.UpdateNodeEmbedding(ctx, n.ID, "embed-test", []float64{1, 0, 0}); err != nil {
		t.Fatalf("UpdateNodeEmbedding: %v", err)
	}

	emb := &slowEmbedClient{delay: 250 * time.Millisecond}
	ag.vmem.mu.Lock()
	ag.vmem.embedClient = emb
	ag.vmem.mu.Unlock()
	if ag.cfg.RoleModels == nil {
		ag.cfg.RoleModels = make(map[config.Role]config.RoleModel)
	}
	ag.cfg.RoleModels[config.RoleEmbedding] = config.RoleModel{Model: "embed-test"}

	ag.cfg.RAG = true
	ag.cfg.RAGTopK = 1
	ag.cfg.ContextWindow = 32768
	ag.SetRAG(slowQueryRAG{delay: 250 * time.Millisecond, text: "[RAG Context]\nrag-hit"})

	start := time.Now()
	blocks := ag.collectRunContext(ctx, "fix bug", "fix bug", []string{"# Prefix"})
	elapsed := time.Since(start)

	// Serial execution would take >= 500ms (250ms RAG + 250ms embed + SQL).
	if elapsed > 450*time.Millisecond {
		t.Fatalf("collectRunContext took %v, expected concurrent retrieval near 250ms", elapsed)
	}
	if emb.calls.Load() < 1 {
		t.Fatal("expected vmem recall to run its embed query")
	}
	if len(blocks) < 3 || blocks[0] != "# Prefix" {
		t.Fatalf("expected prefix, RAG and vmem recall blocks, got %#v", blocks)
	}
	if !strings.HasPrefix(blocks[1], "[RAG Context]") {
		t.Fatalf("expected RAG block second, got %#v", blocks)
	}
	if !strings.HasPrefix(blocks[2], "[Paged memory recall]") {
		t.Fatalf("expected vmem recall block third (deterministic order after RAG), got %#v", blocks)
	}
}

func TestPagedMemoryTOCBlockCachesAndInvalidates(t *testing.T) {
	ctx := context.Background()
	ag, _ := newTestAgent(t, "", fakeClient{})
	defer ag.Close()

	if err := ag.EnablePagedContext(ctx, vmem.ModeHybrid); err != nil {
		t.Fatalf("EnablePagedContext: %v", err)
	}

	ag.vmem.mu.Lock()
	ag.vmem.tocCache = "CACHED_TOC_SENTINEL"
	ag.vmem.tocCachedAt = time.Now()
	ag.vmem.mu.Unlock()

	if got := ag.pagedMemoryTOCBlock(); got != "CACHED_TOC_SENTINEL" {
		t.Fatalf("expected cached TOC without SQL render, got %q", got)
	}

	ag.vmemIngestUserTurn(ctx, "hello paged world")
	ag.vmem.mu.Lock()
	staleAt := ag.vmem.tocCachedAt
	ag.vmem.mu.Unlock()
	if !staleAt.IsZero() {
		t.Fatal("expected local user ingest to invalidate cached TOC")
	}

	_ = ag.pagedMemoryTOCBlock()
	ag.vmem.mu.Lock()
	refreshedAt := ag.vmem.tocCachedAt
	ag.vmem.mu.Unlock()
	if refreshedAt.IsZero() {
		t.Fatal("expected fresh TOC render to repopulate cache timestamp")
	}
}
