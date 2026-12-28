package ollama

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

func TestPsDecodesRunningModels(t *testing.T) {
	expires := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ps" || r.Method != http.MethodGet {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"models": []map[string]any{
				{
					"name":           "qwen3:8b",
					"model":          "qwen3:8b",
					"size":           5311846400,
					"size_vram":      5311846400,
					"context_length": 32768,
					"expires_at":     expires.Format(time.RFC3339),
				},
				{
					"model":          "llama3:70b",
					"size":           40000000000,
					"size_vram":      20000000000,
					"context_length": 8192,
				},
			},
		})
	}))
	defer srv.Close()

	cli := NewHTTPWithAPIKey(srv.URL, "secret-token").(llm.RuntimeInspector)
	models, err := cli.Ps(context.Background())
	if err != nil {
		t.Fatalf("Ps failed: %v", err)
	}
	if gotAuth != "Bearer secret-token" {
		t.Errorf("Authorization header = %q, want %q", gotAuth, "Bearer secret-token")
	}
	if len(models) != 2 {
		t.Fatalf("got %d models, want 2", len(models))
	}
	if models[0].Name != "qwen3:8b" || models[0].SizeBytes != 5311846400 || models[0].SizeVRAMBytes != 5311846400 || models[0].ContextLength != 32768 {
		t.Errorf("unexpected models[0]: %+v", models[0])
	}
	if !models[0].ExpiresAt.Equal(expires) {
		t.Errorf("models[0].ExpiresAt = %v, want %v", models[0].ExpiresAt, expires)
	}
	if models[1].Name != "llama3:70b" || models[1].Model != "llama3:70b" || models[1].SizeVRAMBytes != 20000000000 || models[1].ContextLength != 8192 {
		t.Errorf("unexpected models[1]: %+v", models[1])
	}
}

func TestPsReturnsErrorOnNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer srv.Close()

	cli := NewHTTP(srv.URL).(llm.RuntimeInspector)
	if _, err := cli.Ps(context.Background()); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected 500 error, got %v", err)
	}
}

func TestUsageIncludesLoadDuration(t *testing.T) {
	line := chatResponseLine{
		PromptEvalCount:    10,
		EvalCount:          20,
		PromptEvalDuration: int64(50 * time.Millisecond),
		EvalDuration:       int64(400 * time.Millisecond),
		LoadDuration:       int64(2500 * time.Millisecond),
		TotalDuration:      int64(3 * time.Second),
	}
	u := line.usage()
	if u == nil {
		t.Fatal("expected non-nil usage")
	}
	if u.LoadDuration != 2500*time.Millisecond {
		t.Errorf("LoadDuration = %v, want 2.5s", u.LoadDuration)
	}
	if u.EvalDuration != 400*time.Millisecond {
		t.Errorf("EvalDuration = %v, want 400ms", u.EvalDuration)
	}

	loadOnly := chatResponseLine{LoadDuration: int64(120 * time.Millisecond)}
	if got := loadOnly.usage(); got == nil || got.LoadDuration != 120*time.Millisecond {
		t.Errorf("expected load-only usage to preserve LoadDuration, got %+v", got)
	}
}

func TestStreamChatForwardsLoadDuration(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"message":{"content":"OK"},"done":true,"prompt_eval_count":5,"eval_count":2,"load_duration":1500000000,"eval_duration":100000000,"total_duration":1700000000}` + "\n"))
	}))
	defer srv.Close()

	cli := NewHTTP(srv.URL)
	stream, err := cli.Chat(context.Background(), llm.ChatRequest{
		Model:    "qwen3:8b",
		Messages: []llm.Message{{Role: "user", Content: "hi"}},
		Stream:   true,
	})
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	var lastUsage *llm.Usage
	for ch := range stream {
		if ch.Err != nil {
			t.Fatalf("stream error: %v", ch.Err)
		}
		if ch.Usage != nil {
			lastUsage = ch.Usage
		}
	}
	if lastUsage == nil || lastUsage.LoadDuration != 1500*time.Millisecond {
		t.Fatalf("expected LoadDuration=1.5s, got %+v", lastUsage)
	}
}
