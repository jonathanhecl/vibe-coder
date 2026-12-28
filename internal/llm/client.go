// Package llm defines provider-neutral chat, embedding, capability, and
// streaming contracts implemented by backend adapters such as internal/ollama
// and internal/openai.
package llm

import (
	"context"
	"errors"
)

// ErrStreamInterrupted reports that a streaming chat response closed before the
// provider emitted a terminal completion event.
var ErrStreamInterrupted = errors.New("chat stream ended before the provider finished the turn")

// Client is the provider-neutral interface for chat completions, model listing,
// server checks, and optional model downloads.
type Client interface {
	Chat(ctx context.Context, req ChatRequest) (<-chan Chunk, error)
	ChatSync(ctx context.Context, req ChatRequest) (ChatResponse, error)
	Tags(ctx context.Context) ([]Model, error)
	Version(ctx context.Context) (string, error)
	Pull(ctx context.Context, model string, progress func(PullEvent)) error
}

// Embedder is an optional capability implemented by backends that can turn text
// into vector embeddings.
type Embedder interface {
	Embed(ctx context.Context, model string, inputs []string) ([][]float64, error)
}

// ModelInspector is an optional capability implemented by backends that can
// return detailed metadata and capabilities for a specific model.
type ModelInspector interface {
	Show(ctx context.Context, model string) (Model, error)
}

// ToolSupportChecker is an optional capability implemented by backends that
// track models which rejected native tool calling at runtime.
type ToolSupportChecker interface {
	ToolsUnsupported(model string) bool
}

// RuntimeInspector is an optional capability implemented by backends that can
// report models currently loaded in memory along with VRAM usage and active
// context length (native Ollama GET /api/ps).
type RuntimeInspector interface {
	Ps(ctx context.Context) ([]RunningModel, error)
}
