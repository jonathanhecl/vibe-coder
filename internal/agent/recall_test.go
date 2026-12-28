package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/vmem"
)

type stubRAGProvider struct {
	text string
}

func (s stubRAGProvider) QueryText(ctx context.Context, query string, k int) (string, error) {
	return s.text, nil
}

func TestRecallBudgetScalesAndClamps(t *testing.T) {
	t.Parallel()
	cases := []struct {
		window int
		want   int
	}{
		{0, defaultRecallBudgetChars},
		{2048, minRecallBudgetChars},
		{8192, 2621},
		{65536, maxRecallBudgetChars},
	}
	for _, tc := range cases {
		ag := &Agent{cfg: &config.Config{ContextWindow: tc.window}}
		if got := ag.recallBudgetChars(); got != tc.want {
			t.Errorf("recallBudgetChars(window=%d) = %d, want %d", tc.window, got, tc.want)
		}
	}
}

func TestCollectRunContextPreservesPrefixAndBoundsRecall(t *testing.T) {
	t.Parallel()
	ag, _, _ := newTurnAgent(t, &fakeClient{})
	ag.cfg.ContextWindow = 8192
	ag.cfg.RAG = true
	ag.SetRAG(stubRAGProvider{text: "[RAG Context]\n" + strings.Repeat("a", 5000)})

	prefix := []string{"# Resume checkpoint\nNext action: step 2"}
	blocks := ag.collectRunContext(context.Background(), "fix bug", "fix bug", prefix)
	if len(blocks) != 2 {
		t.Fatalf("expected prefix + clipped RAG block, got %d blocks", len(blocks))
	}
	if blocks[0] != prefix[0] {
		t.Fatalf("prefix altered: got %q, want %q", blocks[0], prefix[0])
	}
	if len(blocks[1]) > ag.recallBudgetChars() {
		t.Fatalf("additive recall exceeded budget: %d > %d", len(blocks[1]), ag.recallBudgetChars())
	}
}

func TestInvalidateAfterEditDropsStaleRAGAndKeepsUnrelated(t *testing.T) {
	t.Parallel()
	ag, _, _ := newTurnAgent(t, &fakeClient{})
	edited := filepath.Join(ag.cfg.Cwd, "internal/app/target.go")
	ag.mu.Lock()
	ag.work.runContextBlocks = []string{
		"# Resume checkpoint\nKeep me",
		"[RAG Context]\n// internal/app/target.go:1-10\nold code\n// internal/app/keep.go:1-5\nkeep code",
	}
	ag.mu.Unlock()

	ag.invalidateAfterEdit(context.Background(), edited)
	got := ag.runContextNote()
	if strings.Contains(got, "old code") {
		t.Fatalf("expected edited RAG chunk dropped, got %q", got)
	}
	if !strings.Contains(got, "keep code") || !strings.Contains(got, "Keep me") {
		t.Fatalf("expected unrelated blocks preserved, got %q", got)
	}
}

func TestClipRecallBlockPreservesUTF8(t *testing.T) {
	t.Parallel()
	// Multi-byte Spanish accents and emoji across every cut position.
	sample := strings.Repeat("acción 🚀 ", 30)
	for _, limit := range []int{1, 2, 3, 4, 5, 10, 11, 12, 13, 14, 25} {
		got := clipRecallBlock(sample, limit)
		if !utf8.ValidString(got) {
			t.Fatalf("limit=%d produced invalid UTF-8: %q", limit, got)
		}
		if len(got) > limit {
			t.Fatalf("limit=%d exceeded byte limit: len=%d", limit, len(got))
		}
	}
}

func TestInvalidateAfterEditMarksVmemFileStale(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ag, _ := newTestAgent(t, "", fakeClient{})
	defer ag.Close()

	if err := ag.EnablePagedContext(ctx, vmem.ModeHybrid); err != nil {
		t.Fatalf("EnablePagedContext: %v", err)
	}
	rel := filepath.Join("internal", "app", "auth.go")
	abs := filepath.Join(ag.cfg.Cwd, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("package app\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ag.vmemIngestToolResult(ctx, "Read", map[string]any{"file_path": abs}, "1: package app\n", false)
	ag.invalidateAfterEdit(ctx, rel)

	ag.vmem.mu.Lock()
	store := ag.vmem.store
	ag.vmem.mu.Unlock()
	if store == nil {
		t.Fatal("expected vmem store")
	}
	hits, err := store.Search(ctx, vmem.SearchOptions{Query: "auth.go", IncludeRaw: true, IncludeStale: true, Limit: 10})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	foundStale := false
	for _, h := range hits.Hits {
		if h.Node.Kind == vmem.KindFileSnapshot && h.Node.EntityPath == filepath.Clean(abs) {
			if h.Node.Status != vmem.StatusStale {
				t.Fatalf("expected file snapshot marked stale, got %q", h.Node.Status)
			}
			foundStale = true
		}
	}
	if !foundStale {
		t.Fatalf("expected file snapshot node for %s in hits: %+v", abs, hits)
	}
}
