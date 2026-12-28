package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPClientFormatFallbackOn400(t *testing.T) {
	t.Parallel()

	var formats []string
	client := NewHTTP("http://ollama.local").(*HTTPClient)
	client.http = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			var payload map[string]any
			_ = json.Unmarshal(raw, &payload)
			if f, exists := payload["format"]; exists {
				fb, _ := json.Marshal(f)
				formats = append(formats, string(fb))
			} else {
				formats = append(formats, "<omitted>")
			}
			switch len(formats) {
			case 1:
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Body:       io.NopCloser(strings.NewReader(`{"error":"invalid format schema"}`)),
				}, nil
			case 2:
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Body:       io.NopCloser(strings.NewReader(`{"error":"format json is not supported"}`)),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewBufferString(`{"message":{"content":"{\"ok\":true}"},"done":true}`)),
				}, nil
			}
		}),
	}

	resp, err := client.ChatSync(context.Background(), llm.ChatRequest{
		Model:    "qwen3:4b",
		Messages: []llm.Message{{Role: "user", Content: "hi"}},
		Format: &llm.ResponseFormat{
			Name:   "test",
			Schema: map[string]any{"type": "object"},
		},
	})
	if err != nil {
		t.Fatalf("ChatSync failed: %v", err)
	}
	if resp.Content != `{"ok":true}` {
		t.Fatalf("unexpected content: %q", resp.Content)
	}
	if len(formats) != 3 || formats[0] != `{"type":"object"}` || formats[1] != `"json"` || formats[2] != `<omitted>` {
		t.Fatalf("unexpected format fallback sequence: %v", formats)
	}
}
