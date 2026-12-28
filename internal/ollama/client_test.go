package ollama

import (
	"context"
	"fmt"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTagsVersionAndChatStream(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"llama3.2:3b","capabilities":["tools"]}]}`))
		case "/api/version":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"0.6.0"}`))
		case "/api/chat":
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"message":{"content":"hello "},"done":false}` + "\n"))
			_, _ = w.Write([]byte(`{"message":{"content":"world"},"done":true}` + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewHTTP(srv.URL)

	ctx := context.Background()
	models, err := client.Tags(ctx)
	if err != nil {
		t.Fatalf("tags failed: %v", err)
	}
	if len(models) != 1 || models[0].Name != "llama3.2:3b" {
		t.Fatalf("unexpected models: %#v", models)
	}
	if !models[0].SupportsTools() {
		t.Fatalf("expected tools capability: %#v", models[0])
	}

	version, err := client.Version(ctx)
	if err != nil {
		t.Fatalf("version failed: %v", err)
	}
	if version != "0.6.0" {
		t.Fatalf("unexpected version: %q", version)
	}

	stream, err := client.Chat(ctx, llm.ChatRequest{
		Model: "llama3.2:3b",
		Messages: []llm.Message{
			{Role: "user", Content: "hello"},
		},
		Stream: true,
	})
	if err != nil {
		t.Fatalf("chat failed: %v", err)
	}

	var b strings.Builder
	for chunk := range stream {
		if chunk.Err != nil {
			t.Fatalf("unexpected chunk error: %v", chunk.Err)
		}
		b.WriteString(chunk.Delta)
	}
	if b.String() != "hello world" {
		t.Fatalf("unexpected stream content: %q", b.String())
	}
}

func TestFilterToolCapableModels(t *testing.T) {
	t.Parallel()
	models := []llm.Model{
		{Name: "a", Capabilities: []string{"vision"}},
		{Name: "b", Capabilities: []string{"tools"}, CapabilitiesKnown: true},
		{Name: "c", Capabilities: []string{"function-calling"}, CapabilitiesKnown: true},
	}
	filtered := llm.FilterToolCapableModels(models)
	if len(filtered) != 2 {
		t.Fatalf("expected 2 tool-capable models, got %d", len(filtered))
	}
	if filtered[0].Name != "b" || filtered[1].Name != "c" {
		t.Fatalf("unexpected filter order: %#v", filtered)
	}
}

func TestShowAndResolveModelCapabilities(t *testing.T) {
	t.Parallel()
	var showCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"alpha"},{"name":"beta"}]}`))
		case "/api/show":
			showCalls++
			body, _ := io.ReadAll(r.Body)
			payload := string(body)
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.Contains(payload, `"model":"alpha"`):
				_, _ = w.Write([]byte(`{"model":"alpha","capabilities":["tools"]}`))
			case strings.Contains(payload, `"model":"beta"`):
				_, _ = w.Write([]byte(`{"model":"beta","details":{"capabilities":["vision"]}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"unknown"}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewHTTP(srv.URL)
	ctx := context.Background()
	models, err := client.Tags(ctx)
	if err != nil {
		t.Fatalf("tags failed: %v", err)
	}
	enriched := llm.ResolveModelCapabilities(ctx, client, models)
	if len(enriched) != 2 {
		t.Fatalf("unexpected model count: %d", len(enriched))
	}
	if !enriched[0].SupportsTools() {
		t.Fatalf("expected alpha tools support, got %#v", enriched[0])
	}
	if enriched[1].SupportsTools() {
		t.Fatalf("expected beta without tools support, got %#v", enriched[1])
	}
	if !enriched[1].CapabilitiesKnown {
		t.Fatalf("expected beta capabilities known from /api/show")
	}
	if showCalls != 2 {
		t.Fatalf("expected 2 /api/show calls, got %d", showCalls)
	}
}

func TestChatStreamSplitsThinkingAndContent(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"message":{"thinking":"reasoning... "},"done":false}` + "\n"))
		_, _ = w.Write([]byte(`{"message":{"thinking":"more"},"done":false}` + "\n"))
		_, _ = w.Write([]byte(`{"message":{"content":"answer"},"done":true}` + "\n"))
	}))
	defer srv.Close()

	client := NewHTTP(srv.URL)
	stream, err := client.Chat(context.Background(), llm.ChatRequest{
		Model:    "qwen3.5:9b",
		Messages: []llm.Message{{Role: "user", Content: "hi"}},
		Stream:   true,
		Think:    llm.ThinkOn(),
	})
	if err != nil {
		t.Fatalf("chat failed: %v", err)
	}

	var content, thinking strings.Builder
	for chunk := range stream {
		if chunk.Err != nil {
			t.Fatalf("unexpected stream error: %v", chunk.Err)
		}
		content.WriteString(chunk.Delta)
		thinking.WriteString(chunk.Thinking)
	}
	if content.String() != "answer" {
		t.Fatalf("unexpected content: %q", content.String())
	}
	if thinking.String() != "reasoning... more" {
		t.Fatalf("unexpected thinking: %q", thinking.String())
	}
}

func TestChatErrorMapping(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		statusCode int
		body       string
		wantErr    string
	}{
		{
			name:       "not found maps to pull hint",
			statusCode: http.StatusNotFound,
			body:       `{"error":"not found"}`,
			wantErr:    "Model not found. Run: ollama pull X",
		},
		{
			name:       "bad request tool maps to no tool support",
			statusCode: http.StatusBadRequest,
			body:       `{"error":"tool support missing"}`,
			wantErr:    "Model does not support function calling",
		},
		{
			name:       "bad request context maps to context exceeded",
			statusCode: http.StatusBadRequest,
			body:       `{"error":"context length exceeded"}`,
			wantErr:    "Context window exceeded",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/chat" {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(tc.statusCode)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()

			client := NewHTTP(srv.URL)
			_, err := client.Chat(context.Background(), llm.ChatRequest{
				Model: "llama3.2:3b",
				Messages: []llm.Message{
					{Role: "user", Content: "hello"},
				},
			})
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("unexpected error: got %q want contains %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestChatSendsToolsAndParsesToolCalls(t *testing.T) {
	t.Parallel()

	var gotTools bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		gotTools = strings.Contains(string(body), `"tools"`)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"message":{"content":""},"done":false}` + "\n"))
		_, _ = w.Write([]byte(`{"message":{"content":"","tool_calls":[{"function":{"name":"Read","arguments":{"file_path":"a.txt"}}}]},"done":true}` + "\n"))
	}))
	defer srv.Close()

	client := NewHTTP(srv.URL)
	stream, err := client.Chat(context.Background(), llm.ChatRequest{
		Model:    "qwen3.5:9b",
		Messages: []llm.Message{{Role: "user", Content: "read a"}},
		Stream:   true,
		Tools: []llm.ChatTool{
			{Type: "function", Function: llm.ChatToolFunction{Name: "Read", Description: "Read a file", Parameters: map[string]any{"type": "object"}}},
		},
	})
	if err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	var calls []llm.MessageToolCall
	for chunk := range stream {
		if chunk.Err != nil {
			t.Fatalf("unexpected stream error: %v", chunk.Err)
		}
		if len(chunk.ToolCalls) > 0 {
			calls = chunk.ToolCalls
		}
	}
	if !gotTools {
		t.Fatal("expected tools in chat request body")
	}
	if len(calls) != 1 || calls[0].Function.Name != "Read" {
		t.Fatalf("unexpected tool calls: %#v", calls)
	}
	if calls[0].Function.Arguments["file_path"] != "a.txt" {
		t.Fatalf("unexpected arguments: %#v", calls[0].Function.Arguments)
	}
}

func TestChatNonStreamingParsesToolCalls(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"content":"","tool_calls":[{"function":{"name":"Glob","arguments":{"pattern":"*.go"}}}]},"done":true}`))
	}))
	defer srv.Close()

	client := NewHTTP(srv.URL)
	resp, err := client.ChatSync(context.Background(), llm.ChatRequest{
		Model:    "qwen3.5:9b",
		Messages: []llm.Message{{Role: "user", Content: "list"}},
	})
	if err != nil {
		t.Fatalf("chatsync failed: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Name != "Glob" {
		t.Fatalf("unexpected tool calls: %#v", resp.ToolCalls)
	}
}

func TestChatRetriesWithoutToolsOnUnsupported(t *testing.T) {
	t.Parallel()
	var n int
	var secondHasTools bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		n++
		body, _ := io.ReadAll(r.Body)
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"model does not support tools"}`))
			return
		}
		secondHasTools = strings.Contains(string(body), `"tools"`)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"message":{"content":"ok"},"done":true}` + "\n"))
	}))
	defer srv.Close()

	client := NewHTTP(srv.URL)
	ch, err := client.Chat(context.Background(), llm.ChatRequest{
		Model:    "m",
		Messages: []llm.Message{{Role: "user", Content: "hi"}},
		Stream:   true,
		Tools:    []llm.ChatTool{{Type: "function", Function: llm.ChatToolFunction{Name: "Read"}}},
	})
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	var got strings.Builder
	for c := range ch {
		if c.Err != nil {
			t.Fatal(c.Err)
		}
		got.WriteString(c.Delta)
	}
	if got.String() != "ok" {
		t.Fatalf("got %q", got.String())
	}
	if n != 2 {
		t.Fatalf("expected 2 HTTP requests, got %d", n)
	}
	if secondHasTools {
		t.Fatal("expected retry without tools")
	}

	// Cached: next turn omits tools without another 400.
	ch2, err := client.Chat(context.Background(), llm.ChatRequest{
		Model:    "m",
		Messages: []llm.Message{{Role: "user", Content: "again"}},
		Stream:   true,
		Tools:    []llm.ChatTool{{Type: "function", Function: llm.ChatToolFunction{Name: "Read"}}},
	})
	if err != nil {
		t.Fatalf("second chat: %v", err)
	}
	for range ch2 {
	}
	if n != 3 {
		t.Fatalf("expected cached override (3 requests total), got %d", n)
	}
}

func TestIsThinkingUnsupportedBody(t *testing.T) {
	t.Parallel()
	if !isThinkingUnsupportedBody(`{"error":"\"x\" does not support thinking"}`) {
		t.Fatal("expected true for Ollama thinking error")
	}
	if isThinkingUnsupportedBody(`{"error":"bad request"}`) {
		t.Fatal("expected false")
	}
}

func TestChatRetriesWithoutThinkOnUnsupported(t *testing.T) {
	t.Parallel()
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		n++
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"\"m\" does not support thinking"}`))
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"message":{"content":"ok"},"done":true}` + "\n"))
	}))
	defer srv.Close()

	client := NewHTTP(srv.URL)
	ch, err := client.Chat(context.Background(), llm.ChatRequest{
		Model: "m",
		Messages: []llm.Message{
			{Role: "user", Content: "hi"},
		},
		Stream: true,
		Think:  llm.ThinkOn(),
	})
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	var got strings.Builder
	for c := range ch {
		if c.Err != nil {
			t.Fatal(c.Err)
		}
		got.WriteString(c.Delta)
	}
	if got.String() != "ok" {
		t.Fatalf("got %q", got.String())
	}
	if n != 2 {
		t.Fatalf("expected 2 HTTP requests, got %d", n)
	}
}

func TestChatSkipsThinkAfterModelMarkedUnsupported(t *testing.T) {
	t.Parallel()
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		n++
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"\"m\" does not support thinking"}`))
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"message":{"content":"second"},"done":true}` + "\n"))
	}))
	defer srv.Close()

	client := NewHTTP(srv.URL)
	ctx := context.Background()

	ch1, err := client.Chat(ctx, llm.ChatRequest{
		Model:    "m",
		Messages: []llm.Message{{Role: "user", Content: "a"}},
		Stream:   true,
		Think:    llm.ThinkOn(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for range ch1 {
	}

	ch2, err := client.Chat(ctx, llm.ChatRequest{
		Model:    "m",
		Messages: []llm.Message{{Role: "user", Content: "b"}},
		Stream:   true,
		Think:    llm.ThinkOn(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for c := range ch2 {
		if c.Err != nil {
			t.Fatal(c.Err)
		}
		got.WriteString(c.Delta)
	}
	if got.String() != "second" {
		t.Fatalf("got %q", got.String())
	}
	if n != 3 {
		t.Fatalf("expected 3 HTTP requests (fail+ok, ok), got %d", n)
	}
}
