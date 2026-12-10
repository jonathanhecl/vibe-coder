package vmem

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestIngestReadAndWriteSupersedesPreviousSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cwd := t.TempDir()
	target := filepath.Join(cwd, "handler.go")
	if err := os.WriteFile(target, []byte("package main\nfunc Handle() int { return 1 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	userNode, err := st.IngestUserTurn(ctx, "Please inspect handler.go and update Handle", 100)
	if err != nil {
		t.Fatal(err)
	}
	asstNode, err := st.IngestAssistantTurn(ctx, "Reading handler.go", []ToolCallSummary{{Name: "Read", Target: "handler.go"}}, userNode.ID, 101)
	if err != nil {
		t.Fatal(err)
	}
	readNode, err := st.IngestToolResult(ctx, "Read", map[string]any{"file_path": "handler.go"}, "func Handle() int { return 1 }", false, cwd, asstNode.ID, 102)
	if err != nil {
		t.Fatal(err)
	}
	if readNode.Kind != KindFileSnapshot || readNode.ContentHash == "" {
		t.Fatalf("expected KindFileSnapshot with hash, got %+v", readNode)
	}

	// Self-retrieval tools must be skipped.
	skipped, err := st.IngestToolResult(ctx, "ContextSearch", map[string]any{"query": "handler"}, "some result", false, cwd, asstNode.ID, 103)
	if err != nil || skipped.ID != "" {
		t.Fatalf("expected ContextSearch to be skipped, got (%+v, %v)", skipped, err)
	}

	// Edit on the same file supersedes the earlier Read snapshot.
	if err := os.WriteFile(target, []byte("package main\nfunc Handle() int { return 2 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	editNode, err := st.IngestToolResult(ctx, "Edit", map[string]any{"file_path": "handler.go"}, "Updated handler.go", false, cwd, asstNode.ID, 104)
	if err != nil {
		t.Fatal(err)
	}

	updatedRead, edges, _, err := st.GetNode(ctx, readNode.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updatedRead.Status != StatusSuperseded {
		t.Fatalf("expected old Read snapshot to become superseded, got %q", updatedRead.Status)
	}
	hasSupersedes := false
	for _, e := range edges {
		if e.Rel == RelSupersedes && e.Src == editNode.ID && e.Dst == readNode.ID {
			hasSupersedes = true
		}
	}
	if !hasSupersedes {
		t.Fatalf("expected SUPERSEDES edge %s -> %s, got %+v", editNode.ID, readNode.ID, edges)
	}
}

func TestHydrateMessagesIsIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	msgs := []MessageInput{
		{Role: "user", Content: "Fix bug in server.go", Timestamp: 10},
		{Role: "assistant", Content: "[runtime] File updated: server.go", Timestamp: 11},
		{Role: "user", Content: "[Earlier conversation summary]\nsome summary", Timestamp: 12},
		{Role: "assistant", Content: "Checking server.go", ToolCalls: []ToolCallSummary{{Name: "Read", Target: "server.go"}}, Timestamp: 13},
		{Role: "tool", ToolName: "Read", Content: "package main", Timestamp: 14},
	}

	n1, err := st.HydrateMessages(ctx, msgs, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if n1 != 3 {
		t.Fatalf("expected 3 real transcript nodes hydrated (skipping synthetic/runtime), got %d", n1)
	}

	n2, err := st.HydrateMessages(ctx, msgs, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if n2 != 0 {
		t.Fatalf("expected second HydrateMessages call to be a no-op, got %d", n2)
	}
}
