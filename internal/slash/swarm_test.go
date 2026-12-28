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
}
