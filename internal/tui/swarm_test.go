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
		Goal:        "refactor auth",
		Profile:     "phased",
		PlanNote:    "shared host; batching readers before authors to avoid VRAM thrashing",
		Phase:       1,
		TotalPhases: 2,
		Active:      true,
		Done:        1,
		Total:       3,
		Failed:      1,
		Elapsed:     12 * time.Second,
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
		"Swarm [phased P1/2] 1/3 done, 1 failed (12s)",
		"Plan: shared host;",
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
	if rows < 6 {
		t.Fatalf("expected rounded multi-row box including plan note, got rows=%d\n%s", rows, box)
	}
	for _, want := range []string{"Swarm", "[phased P1/2]", "Plan:", "1/3 done", "reader-1", "author-1", "verifier-1", "worktree"} {
		if !strings.Contains(box, want) {
			t.Errorf("expected %q in hybrid swarm box:\n%s", want, box)
		}
	}
}

func TestSwarmSafetyGuardsAndNonTTYBehavior(t *testing.T) {
	t.Parallel()

	// Non-TTY queued print + intermediate tick suppression + final print.
	var plainBuf bytes.Buffer
	p := &PlainUI{out: &plainBuf, style: NewStyleForTest(false), outIsTTY: false}
	p.ShowSwarm(SwarmSnapshot{
		Active: true,
		Total:  1,
		Workers: []SwarmWorkerView{
			{ID: "r1", Role: "reader", State: "queued", Title: "Initial queued"},
		},
	})
	if !strings.Contains(plainBuf.String(), "Initial queued") {
		t.Fatalf("expected non-TTY to print initial queued snapshot, got %q", plainBuf.String())
	}
	before := plainBuf.Len()
	p.ShowSwarm(SwarmSnapshot{
		Active: true,
		Total:  1,
		Workers: []SwarmWorkerView{
			{ID: "r1", Role: "reader", State: "running", Activity: "Read a.go", Title: "Tick"},
		},
	})
	if plainBuf.Len() != before {
		t.Fatalf("expected non-TTY to suppress intermediate running tick, got %q", plainBuf.String()[before:])
	}
	p.ShowSwarm(SwarmSnapshot{
		Active: false,
		Done:   1,
		Total:  1,
		Workers: []SwarmWorkerView{
			{ID: "r1", Role: "reader", State: "done", Title: "Final done"},
		},
	})
	if !strings.Contains(plainBuf.String()[before:], "Final done") {
		t.Fatalf("expected non-TTY to print final snapshot")
	}

	// Done > Total clamp must never panic strings.Repeat.
	var hybBuf bytes.Buffer
	h := &HybridUI{plain: &PlainUI{out: &hybBuf, style: NewStyleForTest(true)}}
	h.showSwarm(SwarmSnapshot{
		Active:   true,
		Done:     9,
		Total:    3,
		Profile:  "parallel",
		PlanNote: strings.Repeat("x", 200),
		Workers:  []SwarmWorkerView{{ID: "w1", Role: "reader", State: "running", Title: "Work"}},
	})
	// Interleaved pending output must prevent cursor-up erase of the flushed lines.
	h.plain.pendingActive = true
	h.plain.pendingHeader = "Read a.go"
	hybBuf.Reset()
	h.showSwarm(SwarmSnapshot{
		Active:  false,
		Done:    1,
		Total:   1,
		Workers: []SwarmWorkerView{{ID: "w1", Role: "reader", State: "done", Title: "Work"}},
	})
	if strings.Contains(hybBuf.String(), "\x1b[") && strings.Contains(hybBuf.String(), "A\r\x1b[J") {
		t.Fatalf("expected interleaved flush to suppress cursor-up overwrite, got %q", hybBuf.String())
	}
}
