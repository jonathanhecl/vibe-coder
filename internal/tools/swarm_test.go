package tools

import (
	"context"
	"testing"
)

type fakeSwarmRequestExec struct {
	gotReq SwarmRequest
}

func (f *fakeSwarmRequestExec) RunBatchSummary(_ context.Context, _ string, _ []SwarmTaskSpec) (string, error) {
	return "fallback", nil
}

func (f *fakeSwarmRequestExec) RunBatchRequest(ctx context.Context, req SwarmRequest) (string, error) {
	f.gotReq = req
	if req.ToolExec != nil {
		return req.ToolExec(ctx, "Read", map[string]any{"file_path": "a.go"})
	}
	return "no-exec", nil
}

type fakeSwarmLegacyExec struct {
	gotTurns int
}

func (f *fakeSwarmLegacyExec) RunBatchSummary(_ context.Context, _ string, specs []SwarmTaskSpec) (string, error) {
	if len(specs) > 0 {
		f.gotTurns = specs[0].MaxTurns
	}
	return "legacy-ok", nil
}

func TestSwarmToolBridgesToolExecAndAcceptsInt64MaxTurns(t *testing.T) {
	t.Parallel()
	exec := &fakeSwarmRequestExec{}
	st := NewSwarmTool(exec)

	var seenTool string
	ctx := WithExecutor(context.Background(), func(_ context.Context, tool Tool, _ map[string]any) (Result, error) {
		seenTool = tool.Name()
		return Result{Output: "authorized-read"}, nil
	})
	res := st.Execute(ctx, map[string]any{
		"goal": "inspect",
		"tasks": []any{
			map[string]any{"role": "reader", "prompt": "read a.go", "max_turns": int64(4)},
		},
	})
	if res.IsError || res.Output != "authorized-read" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if seenTool != "Read" {
		t.Fatalf("expected delegated tool Read, got %q", seenTool)
	}
	if len(exec.gotReq.Tasks) != 1 || exec.gotReq.Tasks[0].MaxTurns != 4 {
		t.Fatalf("expected int64 max_turns=4 preserved, got %+v", exec.gotReq.Tasks)
	}
}

func TestSwarmToolFallsBackToLegacyExecutor(t *testing.T) {
	t.Parallel()
	exec := &fakeSwarmLegacyExec{}
	st := NewSwarmTool(exec)
	res := st.Execute(context.Background(), map[string]any{
		"goal": "inspect",
		"tasks": []any{
			map[string]any{"role": "reader", "prompt": "read b.go", "max_turns": int64(3)},
		},
	})
	if res.IsError || res.Output != "legacy-ok" {
		t.Fatalf("unexpected legacy result: %+v", res)
	}
	if exec.gotTurns != 3 {
		t.Fatalf("expected max_turns=3, got %d", exec.gotTurns)
	}
}
