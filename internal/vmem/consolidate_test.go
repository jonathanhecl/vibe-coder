package vmem

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type fakeSummarizer struct {
	err error
	out EpisodeSummary
}

func (f fakeSummarizer) SummarizeEpisode(_ context.Context, _ string) (EpisodeSummary, error) {
	if f.err != nil {
		return EpisodeSummary{}, f.err
	}
	return f.out, nil
}

type fakeEmbedder struct {
	calls int
	err   error
	dim   int
}

func (f *fakeEmbedder) Embed(_ context.Context, _ string, inputs []string) ([][]float64, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	dim := f.dim
	if dim <= 0 {
		dim = 4
	}
	out := make([][]float64, len(inputs))
	for i := range inputs {
		vec := make([]float64, dim)
		vec[0] = 1.0
		vec[i%dim] += 0.25
		out[i] = vec
	}
	return out, nil
}

func TestConsolidateDeterministicAndSidecarWithDecisions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Populate 6 L0 turns so automatic consolidation triggers without force.
	for i := 0; i < 3; i++ {
		u, err := st.IngestUserTurn(ctx, fmt.Sprintf("Step %d: configure sqlite store", i), int64(100+i*2))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.IngestAssistantTurn(ctx, fmt.Sprintf("Done step %d", i), nil, u.ID, int64(101+i*2)); err != nil {
			t.Fatal(err)
		}
	}

	// Pre-seed an old active decision that the new episode will supersede.
	oldDec, err := st.AddNode(ctx, Node{
		Level:   1,
		Kind:    KindDecision,
		Title:   "Auth storage: use JSON flat file",
		Summary: "Auth storage uses JSON flat file",
		Content: "Auth storage uses JSON flat file",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	emb := &fakeEmbedder{dim: 4}
	sum := fakeSummarizer{
		out: EpisodeSummary{
			Title:            "Migrated auth storage to SQLite",
			Summary:          "Replaced JSON flat file with SQLite WAL store",
			Decisions:        []string{"Auth storage: use SQLite WAL"},
			Tags:             []string{"sqlite", "auth"},
			SupersedesTopics: []string{"auth storage"},
		},
	}

	rep, err := st.Consolidate(ctx, sum, emb, "nomic-embed-text", false)
	if err != nil {
		t.Fatalf("Consolidate: %v", err)
	}
	if rep.EpisodesCreated != 1 || rep.DecisionsCreated != 1 || rep.DecisionsSuperseded != 1 || !rep.UsedSummarizer || rep.NodesEmbedded == 0 {
		t.Fatalf("unexpected consolidation report: %+v", rep)
	}

	gotOld, _, _, err := st.GetNode(ctx, oldDec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotOld.Status != StatusSuperseded {
		t.Fatalf("expected old decision %s to be superseded, got %q", oldDec.ID, gotOld.Status)
	}

	// Deterministic fallback when sidecar and embedder fail.
	for i := 0; i < 2; i++ {
		if _, err := st.IngestUserTurn(ctx, fmt.Sprintf("Fallback step %d", i), int64(200+i)); err != nil {
			t.Fatal(err)
		}
	}
	rep2, err := st.Consolidate(ctx, fakeSummarizer{err: errors.New("offline")}, &fakeEmbedder{err: errors.New("offline")}, "nomic-embed-text", true)
	if err != nil {
		t.Fatalf("Consolidate fallback: %v", err)
	}
	if rep2.EpisodesCreated != 1 || rep2.UsedSummarizer {
		t.Fatalf("expected deterministic episode fallback, got %+v", rep2)
	}
}

func TestWorkerPauseResumeAndTrigger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	for i := 0; i < 6; i++ {
		if _, err := st.IngestUserTurn(ctx, fmt.Sprintf("Turn %d", i), int64(i+1)); err != nil {
			t.Fatal(err)
		}
	}

	emb := &fakeEmbedder{dim: 4}
	w := NewWorker(st, nil, emb, "nomic-embed-text")
	defer w.Close()

	w.Pause()
	w.Trigger()
	time.Sleep(40 * time.Millisecond)

	stBefore, err := st.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stBefore.NodesL1 != 0 {
		t.Fatalf("expected worker to remain paused, got %d L1 nodes", stBefore.NodesL1)
	}

	w.Resume()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		stAfter, err := st.Stats(ctx)
		if err == nil && stAfter.NodesL1 >= 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out waiting for worker consolidation after Resume")
}

func TestDynamicWorkerPicksUpLateSummarizerAndEmbedder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	for i := 0; i < 2; i++ {
		if _, err := st.IngestUserTurn(ctx, fmt.Sprintf("Early turn %d", i), int64(i+1)); err != nil {
			t.Fatal(err)
		}
	}

	var curSum Summarizer
	var curEmb Embedder
	var curModel string

	w := NewDynamicWorker(st, func() (Summarizer, Embedder, string) {
		return curSum, curEmb, curModel
	})
	defer w.Close()

	rep1, err := w.RunNow(ctx, true)
	if err != nil {
		t.Fatalf("RunNow initial: %v", err)
	}
	if rep1.UsedSummarizer || rep1.NodesEmbedded != 0 {
		t.Fatalf("expected deterministic fallback initially, got %+v", rep1)
	}

	// Enable summarizer and embedder after worker creation.
	curSum = fakeSummarizer{out: EpisodeSummary{
		Title:   "Late sidecar episode",
		Summary: "Consolidated after dynamic enable",
	}}
	curEmb = &fakeEmbedder{dim: 4}
	curModel = "nomic-embed-text"

	for i := 0; i < 2; i++ {
		if _, err := st.IngestUserTurn(ctx, fmt.Sprintf("Late turn %d", i), int64(10+i)); err != nil {
			t.Fatal(err)
		}
	}

	rep2, err := w.RunNow(ctx, true)
	if err != nil {
		t.Fatalf("RunNow dynamic: %v", err)
	}
	if !rep2.UsedSummarizer || rep2.NodesEmbedded == 0 {
		t.Fatalf("expected dynamic worker to pick up late summarizer & embedder, got %+v", rep2)
	}
}
