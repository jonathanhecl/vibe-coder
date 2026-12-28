package tui

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestRenderSwarmPlainAndHybrid(t *testing.T) {
	t.Parallel()
	snap := SwarmSnapshot{
		Goal:    "refactor auth",
		Active:  true,
		Done:    1,
		Total:   3,
		Failed:  1,
		Elapsed: 12 * time.Second,
		Workers: []SwarmWorkerView{
			{ID: "reader-1", Role: "reader", ModelTag: "speed", Title: "Map auth middleware", State: "done", Elapsed: 4 * time.Second},
			{ID: "author-1", Role: "author", ModelTag: "main", Title: "Refactor JWT helper", State: "running", Activity: "Edit auth.go", Isolated: true, Elapsed: 8 * time.Second},
			{ID: "verifier-1", Role: "verifier", ModelTag: "speed", Title: "Run tests", State: "failed", Elapsed: 2 * time.Second},
		},
	}

	var plainBuf bytes.Buffer
	renderSwarmPlain(&plainBuf, NewStyleForTest(false), snap)
	out := plainBuf.String()
	for _, want := range []string{
		"Swarm 1/3 done, 1 failed (12s)",
		"reader-1", "[speed]", "Map auth middleware",
		"author-1", "[main ]", "worktree", "Edit auth.go",
		"verifier-1", "Run tests",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in plain swarm output:\n%s", want, out)
		}
	}

	var hybBuf bytes.Buffer
	h := &HybridUI{plain: &PlainUI{out: &hybBuf, style: NewStyleForTest(true)}}
	box, rows := h.renderSwarmBox(snap)
	if rows < 5 {
		t.Fatalf("expected rounded multi-row box, got rows=%d\n%s", rows, box)
	}
	for _, want := range []string{"Swarm", "1/3 done", "reader-1", "author-1", "verifier-1", "worktree"} {
		if !strings.Contains(box, want) {
			t.Errorf("expected %q in hybrid swarm box:\n%s", want, box)
		}
	}
}
