package vmem

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw    string
		want   Mode
		wantOK bool
	}{
		{"", ModeOff, true},
		{"classic", ModeOff, true},
		{"off", ModeOff, true},
		{"paged", ModeHybrid, true},
		{"paged-hybrid", ModeHybrid, true},
		{"hybrid", ModeHybrid, true},
		{"on", ModeHybrid, true},
		{"paged-pull", ModePull, true},
		{"pull", ModePull, true},
		{"bogus", ModeOff, false},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			got, ok := ParseMode(tc.raw)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("ParseMode(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestStoreOpenReopenAndMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "sub", "session.vmem.db")

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.SetMeta(ctx, "mode", "hybrid"); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	n1, err := st.AddNode(ctx, Node{
		Level:   1,
		Kind:    KindEpisode,
		Title:   "Auth refactor",
		Summary: "Switched session auth to opaque tokens",
		Content: "Detailed episode body",
		Tags:    []string{"auth", "tokens"},
	}, []EntityRef{{Entity: "internal/auth/token.go", Kind: "file"}})
	if err != nil {
		t.Fatalf("AddNode n1: %v", err)
	}
	if n1.ID != "EP-0001" {
		t.Fatalf("expected EP-0001, got %q", n1.ID)
	}
	n2, err := st.AddNode(ctx, Node{
		Level:   1,
		Kind:    KindDecision,
		Title:   "Use opaque session cookies",
		Summary: "Chosen over JWT for instant revocation",
		Content: "Use opaque session cookies",
	}, nil)
	if err != nil {
		t.Fatalf("AddNode n2: %v", err)
	}
	if n2.ID != "D-0002" {
		t.Fatalf("expected D-0002, got %q", n2.ID)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen persisted file and verify metadata, nodes, FOLLOWS edge, and TOC.
	st2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer st2.Close()

	val, err := st2.GetMeta(ctx, "mode")
	if err != nil || val != "hybrid" {
		t.Fatalf("GetMeta(mode) = (%q, %v), want hybrid", val, err)
	}
	got, edges, ents, err := st2.GetNode(ctx, n2.ID)
	if err != nil {
		t.Fatalf("GetNode: %v", err)
	}
	if got.Title != n2.Title || len(edges) == 0 || edges[0].Rel != RelFollows || edges[0].Dst != n1.ID {
		t.Fatalf("unexpected reopened node/edges: node=%+v edges=%+v ents=%+v", got, edges, ents)
	}

	toc, entries, err := st2.RenderTOC(ctx, 8, 6)
	if err != nil {
		t.Fatalf("RenderTOC: %v", err)
	}
	if len(entries) != 2 || !strings.Contains(toc, "EP-0001") || !strings.Contains(toc, "D-0002") || !strings.Contains(toc, "token.go") {
		t.Fatalf("unexpected TOC:\n%s\nentries=%+v", toc, entries)
	}

	stats, err := st2.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.NodesL1 != 2 || stats.ActiveNodes != 2 || stats.DBSizeKiB <= 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestStoreMemoryModeAndDiskStalenessOnExpand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open memory: %v", err)
	}
	defer st.Close()

	dir := t.TempDir()
	filePath := filepath.Join(dir, "sample.go")
	if err := os.WriteFile(filePath, []byte("package sample\nfunc A() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, ok := HashFile(filePath)
	if !ok || h == "" {
		t.Fatal("expected HashFile to succeed")
	}

	child, err := st.AddNode(ctx, Node{
		Level:       0,
		Kind:        KindFileSnapshot,
		Title:       "Read sample.go",
		Summary:     "Initial file contents",
		Content:     "package sample",
		EntityPath:  filePath,
		ContentHash: h,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ep, err := st.AddNode(ctx, Node{
		Level:   1,
		Kind:    KindEpisode,
		Title:   "Read sample",
		Summary: "Inspected sample.go",
		Content: "Inspected sample.go",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddEdge(ctx, ep.ID, child.ID, RelSummarizes, 1.0); err != nil {
		t.Fatal(err)
	}

	// Fresh on disk: no warning.
	gotChild, _, _, note, err := st.ExpandNode(ctx, child.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if note != "" || gotChild.Status != StatusActive {
		t.Fatalf("expected fresh node, got status=%q note=%q", gotChild.Status, note)
	}

	// Modify file externally -> ExpandNode detects mismatch and marks stale.
	if err := os.WriteFile(filePath, []byte("package sample\nfunc B() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gotChild2, _, _, note2, err := st.ExpandNode(ctx, child.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if note2 == "" || gotChild2.Status != StatusStale {
		t.Fatalf("expected stale node on disk mismatch, got status=%q note=%q", gotChild2.Status, note2)
	}

	// Expanding parent episode returns child in chronological order.
	gotEp, children, _, _, err := st.ExpandNode(ctx, ep.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if gotEp.ID != ep.ID || len(children) != 1 || children[0].ID != child.ID {
		t.Fatalf("unexpected ExpandNode on episode: ep=%+v children=%+v", gotEp, children)
	}
}

func TestStoreMarkPathStale(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	target := filepath.Join(t.TempDir(), "auth.go")
	other := filepath.Join(t.TempDir(), "other.go")

	snap, err := st.AddNode(ctx, Node{
		Level:       0,
		Kind:        KindFileSnapshot,
		Title:       "auth.go",
		Content:     "package auth",
		EntityPath:  target,
		ContentHash: "abc123",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	note, err := st.AddNode(ctx, Node{
		Level:      1,
		Kind:       KindDecision,
		Title:      "decision referencing auth.go",
		Content:    "use opaque tokens",
		EntityPath: target,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	otherSnap, err := st.AddNode(ctx, Node{
		Level:       0,
		Kind:        KindFileSnapshot,
		Title:       "other.go",
		Content:     "package other",
		EntityPath:  other,
		ContentHash: "def456",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := st.MarkPathStale(ctx, target); err != nil {
		t.Fatalf("MarkPathStale: %v", err)
	}

	gotSnap, _, _, err := st.GetNode(ctx, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotSnap.Status != StatusStale {
		t.Fatalf("expected snapshot status %q, got %q", StatusStale, gotSnap.Status)
	}
	gotNote, _, _, err := st.GetNode(ctx, note.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotNote.Status != StatusActive {
		t.Fatalf("expected non-snapshot decision to remain %q, got %q", StatusActive, gotNote.Status)
	}
	gotOther, _, _, err := st.GetNode(ctx, otherSnap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotOther.Status != StatusActive {
		t.Fatalf("expected unrelated snapshot to remain %q, got %q", StatusActive, gotOther.Status)
	}
}
