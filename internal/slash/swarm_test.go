package slash

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/swarm"
)

func TestSwarmTaskFromSlash(t *testing.T) {
	t.Parallel()
	cases := []struct {
		line string
		want string
		ok   bool
	}{
		{"/swarm refactor auth and add tests", "refactor auth and add tests", true},
		{"/swarm", "", false},
		{"/swarm status", "", false},
		{"/swarm inspect author-1", "", false},
		{"/swarm help", "", false},
		{"/goal do work", "", false},
	}
	for _, tc := range cases {
		got, ok := SwarmTaskFromSlash(tc.line)
		if ok != tc.ok || got != tc.want {
			t.Errorf("SwarmTaskFromSlash(%q) = (%q, %t), want (%q, %t)", tc.line, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSwarmStatusAndInspect(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	mgr := swarm.NewManager(swarm.Config{})
	ctx := &Ctx{Swarm: mgr, Out: &out}

	if _, _, err := Dispatch(ctx, "/swarm status"); err != nil {
		t.Fatalf("/swarm status: %v", err)
	}
	if !strings.Contains(out.String(), "No swarm run recorded yet") {
		t.Fatalf("expected empty status notice, got %q", out.String())
	}

	out.Reset()
	if _, _, err := Dispatch(ctx, "/swarm inspect missing"); err != nil {
		t.Fatalf("/swarm inspect: %v", err)
	}
	if !strings.Contains(out.String(), "not found") {
		t.Fatalf("expected not found message, got %q", out.String())
	}

	out.Reset()
	if _, _, err := Dispatch(ctx, "/swarm map the repo"); err != nil {
		t.Fatalf("/swarm start: %v", err)
	}
	if !strings.Contains(out.String(), "Planning swarm execution...") {
		t.Fatalf("expected neutral planning message, got %q", out.String())
	}
	if strings.Contains(out.String(), "Routing readers/verifiers to speed tier") {
		t.Fatalf("should not promise speed routing before planning: %q", out.String())
	}
}

func TestPrintSwarmStatusProfileAndDowngrade(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	ctx := &Ctx{Out: &out}
	snap := swarm.Snapshot{
		Goal:        "refactor auth",
		Active:      true,
		Profile:     string(swarm.ProfilePhased),
		PlanNote:    "shared GPU, phased by model",
		Phase:       1,
		TotalPhases: 2,
		DoneCount:   1,
		TotalCount:  2,
		Workers: []swarm.WorkerStatus{
			{ID: "reader-1", Role: swarm.RoleReader, OrigTier: swarm.TierSpeed, ModelName: "main", State: swarm.StateDone, Title: "Map auth"},
			{ID: "author-1", Role: swarm.RoleAuthor, ModelName: "main", State: swarm.StateQueued, Title: "Edit auth", Isolated: true},
		},
	}
	printSwarmStatus(ctx, snap)
	got := out.String()
	for _, want := range []string{
		"[phased P1/2]",
		"Plan: shared GPU, phased by model",
		"[speed->main]",
		"[main ]",
		"worktree",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expected %q in swarm status:\n%s", want, got)
		}
	}
}
