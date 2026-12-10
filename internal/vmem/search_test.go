package vmem

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSearchFTSSanitizationAndHybridRanking(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	n1, err := st.AddNode(ctx, Node{
		Level:   1,
		Kind:    KindEpisode,
		Title:   "Fixed fitWireBudget overflow",
		Summary: "Adjusted wireFitLimit tolerance for HTTP 400 context errors",
		Content: "Updated internal/agent/wire_budget.go to clamp tolerance",
		Tags:    []string{"budget", "wire"},
	}, []EntityRef{{Entity: "internal/agent/wire_budget.go", Kind: "file"}, {Entity: "fitWireBudget", Kind: "symbol"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateNodeEmbedding(ctx, n1.ID, "embed-v1", []float64{0.9, 0.1, 0.0}); err != nil {
		t.Fatal(err)
	}

	n2, err := st.AddNode(ctx, Node{
		Level:   1,
		Kind:    KindEpisode,
		Title:   "Unrelated UI color tweak",
		Summary: "Adjusted lipgloss border padding",
		Content: "Changed TUI border color",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateNodeEmbedding(ctx, n2.ID, "embed-v1", []float64{0.0, 0.1, 0.9}); err != nil {
		t.Fatal(err)
	}

	// Punctuation-heavy query must not break FTS5 MATCH.
	res, err := st.Search(ctx, SearchOptions{
		Query:       `fitWireBudget(out) -> "HTTP: 400" * OR NOT?`,
		Limit:       3,
		QueryVector: []float64{0.85, 0.15, 0.0},
		EmbedModel:  "embed-v1",
		EmbedDim:    3,
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(res.Hits) == 0 || res.Hits[0].Node.ID != n1.ID {
		t.Fatalf("expected %s first, got %+v", n1.ID, res.Hits)
	}
	if len(res.Hits[0].MatchedBy) < 2 {
		t.Fatalf("expected multi-signal match sources, got %v", res.Hits[0].MatchedBy)
	}

	// Different embedding model/dimension must degrade safely to lexical/entity without error.
	resDiffModel, err := st.Search(ctx, SearchOptions{
		Query:       "wire_budget.go",
		Limit:       3,
		QueryVector: []float64{0.1, 0.2, 0.3, 0.4},
		EmbedModel:  "other-model",
		EmbedDim:    4,
	})
	if err != nil {
		t.Fatalf("Search with different embed model failed: %v", err)
	}
	if len(resDiffModel.Hits) == 0 || resDiffModel.Hits[0].Node.ID != n1.ID {
		t.Fatalf("expected lexical/entity fallback to find %s, got %+v", n1.ID, resDiffModel.Hits)
	}
}

func TestSearchFiltersSupersededAndStaleDiskSnapshots(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	dir := t.TempDir()
	fp := filepath.Join(dir, "auth.go")
	if err := os.WriteFile(fp, []byte("package auth\n// v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h1, _ := HashFile(fp)

	oldSnap, err := st.AddNode(ctx, Node{
		Level:       0,
		Kind:        KindFileSnapshot,
		Title:       "Read auth.go v1",
		Summary:     "JWT validation v1",
		Content:     "package auth v1 JWT",
		EntityPath:  fp,
		ContentHash: h1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	newDec, err := st.AddNode(ctx, Node{
		Level:   1,
		Kind:    KindDecision,
		Title:   "Auth decision v2",
		Summary: "Replaced JWT with opaque cookies in auth.go",
		Content: "Auth decision v2 opaque cookies",
	}, []EntityRef{{Entity: fp, Kind: "file"}})
	if err != nil {
		t.Fatal(err)
	}
	oldDec, err := st.AddNode(ctx, Node{
		Level:   1,
		Kind:    KindDecision,
		Title:   "Auth decision v1",
		Summary: "Use JWT for auth.go",
		Content: "Auth decision v1 JWT",
	}, []EntityRef{{Entity: fp, Kind: "file"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SupersedeNode(ctx, newDec.ID, oldDec.ID); err != nil {
		t.Fatal(err)
	}

	// Mutate auth.go on disk so oldSnap is stale on disk too.
	if err := os.WriteFile(fp, []byte("package auth\n// v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := st.Search(ctx, SearchOptions{
		Query:              "auth.go JWT opaque",
		Limit:              5,
		IncludeRaw:         true,
		IncludeStale:       false,
		CheckDiskFreshness: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.StaleFiltered < 2 {
		t.Fatalf("expected at least 2 filtered nodes (superseded decision + stale snapshot), got %d", res.StaleFiltered)
	}
	if len(res.Hits) != 1 || res.Hits[0].Node.ID != newDec.ID {
		t.Fatalf("expected only %s active hit, got %+v", newDec.ID, res.Hits)
	}

	// With IncludeStale=true, the old decision and stale snapshot are discoverable.
	resAll, err := st.Search(ctx, SearchOptions{
		Query:        "auth.go",
		Limit:        5,
		IncludeRaw:   true,
		IncludeStale: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resAll.Hits) < 3 {
		t.Fatalf("expected all 3 nodes with IncludeStale=true, got %d (oldSnap=%s)", len(resAll.Hits), oldSnap.ID)
	}
}

func TestSearchMinLevelExcludesL0RawTurns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if st.HasConsolidated(ctx) {
		t.Fatal("expected HasConsolidated to be false before any L1+ node exists")
	}
	l0, err := st.IngestUserTurn(ctx, "Inspect token refresh logic in oauth.go", 1)
	if err != nil {
		t.Fatal(err)
	}
	if l0.ID == "" || st.HasConsolidated(ctx) {
		t.Fatal("expected L0 node not to count as consolidated")
	}

	res, err := st.Search(ctx, SearchOptions{
		Query:    "oauth.go token refresh",
		Limit:    5,
		MinLevel: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 0 {
		t.Fatalf("expected MinLevel=1 to return 0 hits when only L0 nodes exist, got %+v", res.Hits)
	}

	ep, err := st.AddNode(ctx, Node{
		Level:   1,
		Kind:    KindEpisode,
		Title:   "OAuth refresh refactor",
		Summary: "Updated token refresh logic in oauth.go",
		Content: "Updated oauth.go",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !st.HasConsolidated(ctx) {
		t.Fatal("expected HasConsolidated to be true after adding L1 episode")
	}

	resAfter, err := st.Search(ctx, SearchOptions{
		Query:    "oauth.go token refresh",
		Limit:    5,
		MinLevel: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resAfter.Hits) != 1 || resAfter.Hits[0].Node.ID != ep.ID {
		t.Fatalf("expected only L1 hit %s, got %+v", ep.ID, resAfter.Hits)
	}
}
