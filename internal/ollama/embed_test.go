package ollama

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEmbedPostsBatchAndDecodes(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotBody embedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"embeddings":[[0.1,0.2],[0.3,0.4]]}`))
	}))
	defer srv.Close()

	client := NewHTTPWithAPIKey(srv.URL, "secret").(*HTTPClient)
	vectors, err := client.Embed(context.Background(), "nomic-embed-text", []string{"alpha", "beta"})
	if err != nil {
		t.Fatalf("embed: %v", err)
	}
	if gotPath != "/api/embed" {
		t.Fatalf("expected /api/embed, got %q", gotPath)
	}
	if gotAuth != "Bearer secret" {
		t.Fatalf("expected the API key to be sent, got %q", gotAuth)
	}
	if gotBody.Model != "nomic-embed-text" || len(gotBody.Input) != 2 {
		t.Fatalf("unexpected request body: %+v", gotBody)
	}
	if len(vectors) != 2 || len(vectors[0]) != 2 {
		t.Fatalf("unexpected embeddings: %+v", vectors)
	}
	if vectors[1][0] != 0.3 {
		t.Fatalf("expected 0.3, got %v", vectors[1][0])
	}
}

func TestEmbedRequiresModel(t *testing.T) {
	client := NewHTTP("http://127.0.0.1:1").(*HTTPClient)
	if _, err := client.Embed(context.Background(), "  ", []string{"x"}); err == nil {
		t.Fatal("expected an error for an empty model")
	}
}

func TestEmbedEmptyInputsReturnsNil(t *testing.T) {
	client := NewHTTP("http://127.0.0.1:1").(*HTTPClient)
	vectors, err := client.Embed(context.Background(), "nomic-embed-text", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if vectors != nil {
		t.Fatalf("expected nil vectors, got %+v", vectors)
	}
}

func TestEmbedRejectsMismatchedVectorCount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"embeddings":[[0.1,0.2]]}`))
	}))
	defer srv.Close()

	client := NewHTTP(srv.URL).(*HTTPClient)
	if _, err := client.Embed(context.Background(), "nomic-embed-text", []string{"a", "b"}); err == nil {
		t.Fatal("expected an error when the vector count does not match the input count")
	}
}

func TestEmbedPropagatesHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}))
	defer srv.Close()

	client := NewHTTP(srv.URL).(*HTTPClient)
	if _, err := client.Embed(context.Background(), "nomic-embed-text", []string{"a"}); err == nil {
		t.Fatal("expected an error on a non-200 response")
	}
}

func TestEmbedDecodesLargeBatchResponse(t *testing.T) {
	const (
		batchSize = 32
		dims      = 768
	)
	expected := make([][]float64, batchSize)
	inputs := make([]string, batchSize)
	for i := 0; i < batchSize; i++ {
		inputs[i] = "chunk"
		vec := make([]float64, dims)
		for d := 0; d < dims; d++ {
			vec[d] = float64(i+1)*0.001 + float64(d)*0.00001
		}
		expected[i] = vec
	}
	payload, err := json.Marshal(embedResponse{Embeddings: expected})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if len(payload) <= 32*1024 {
		t.Fatalf("expected payload > 32 KiB, got %d bytes", len(payload))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	client := NewHTTP(srv.URL).(*HTTPClient)
	vectors, err := client.Embed(context.Background(), "nomic-embed-text", inputs)
	if err != nil {
		t.Fatalf("embed large batch: %v", err)
	}
	if len(vectors) != batchSize {
		t.Fatalf("expected %d vectors, got %d", batchSize, len(vectors))
	}
	if len(vectors[0]) != dims || len(vectors[batchSize-1]) != dims {
		t.Fatalf("expected %d dims, got first=%d last=%d", dims, len(vectors[0]), len(vectors[batchSize-1]))
	}
	if vectors[0][0] != expected[0][0] || vectors[batchSize-1][dims-1] != expected[batchSize-1][dims-1] {
		t.Fatalf("decoded sentinel values do not match expected: got first=%v last=%v, want first=%v last=%v",
			vectors[0][0], vectors[batchSize-1][dims-1], expected[0][0], expected[batchSize-1][dims-1])
	}
}
