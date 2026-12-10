package tools

import (
	"context"
	"strings"
	"testing"
)

type stubContextBackend struct {
	searchOut string
	expandOut string
	lastQuery string
	lastID    string
}

func (s *stubContextBackend) SearchFormatted(_ context.Context, query, _ string, _ int, _ bool) (string, int, int, error) {
	s.lastQuery = query
	return s.searchOut, 1, 0, nil
}

func (s *stubContextBackend) ExpandFormatted(_ context.Context, id string, _ bool) (string, error) {
	s.lastID = id
	return s.expandOut, nil
}

func TestContextMemoryToolsAndRegistryUnregister(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	backend := &stubContextBackend{
		searchOut: "[EP-0001] Auth fix",
		expandOut: "Node EP-0001 details",
	}
	searchTool := NewContextSearchTool(backend)
	expandTool := NewContextExpandTool(backend)

	if EffectOf(searchTool) != EffectRead || EffectOf(expandTool) != EffectRead {
		t.Fatalf("expected EffectRead for context memory tools")
	}

	reg := NewRegistry()
	reg.RegisterDefaults()
	if reg.Get("ContextSearch") != nil || reg.Get("ContextExpand") != nil {
		t.Fatalf("context memory tools must not be in RegisterDefaults")
	}
	reg.Register(searchTool)
	reg.Register(expandTool)
	if reg.Get("ContextSearch") == nil || reg.Get("ContextExpand") == nil {
		t.Fatalf("expected tools to be registered")
	}

	res := searchTool.Execute(ctx, map[string]any{"query": "auth"})
	if res.IsError || !strings.Contains(res.Output, "EP-0001") || backend.lastQuery != "auth" {
		t.Fatalf("unexpected search result: %+v", res)
	}
	resExp := expandTool.Execute(ctx, map[string]any{"id": "EP-0001"})
	if resExp.IsError || !strings.Contains(resExp.Output, "EP-0001") || backend.lastID != "EP-0001" {
		t.Fatalf("unexpected expand result: %+v", resExp)
	}

	reg.Unregister("ContextSearch")
	reg.Unregister("ContextExpand")
	if reg.Get("ContextSearch") != nil || reg.Get("ContextExpand") != nil {
		t.Fatalf("expected tools to be unregistered")
	}
}
