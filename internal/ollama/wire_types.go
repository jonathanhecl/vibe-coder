package ollama

import (
	"net/http"
	"sync"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

const (
	// No fixed upper bound on the HTTP client: streaming /api/chat can run for a long time.
	// Per-request deadlines come from context (see config EffectiveChatTimeout).
	defaultHTTPTimeout = 0
	maxStreamBuffer    = 1024 * 1024
)

var (
	_ llm.Client             = (*HTTPClient)(nil)
	_ llm.Embedder           = (*HTTPClient)(nil)
	_ llm.ModelInspector     = (*HTTPClient)(nil)
	_ llm.ToolSupportChecker = (*HTTPClient)(nil)
	_ llm.RuntimeInspector   = (*HTTPClient)(nil)
)

// HTTPClient is the native Ollama REST adapter implementing llm.Client,
// llm.Embedder, llm.ModelInspector, and llm.ToolSupportChecker.
type HTTPClient struct {
	baseURL string
	apiKey  string
	http    *http.Client

	mu                  sync.Mutex
	thinkDisabledModels map[string]bool // by model name: Ollama rejected think for this model in-process
	toolsDisabledModels map[string]bool // by model name: Ollama rejected tools for this model in-process
}

type tagsResponse struct {
	Models []tagsModel `json:"models"`
}

type tagsModel struct {
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
	Details      struct {
		Capabilities []string `json:"capabilities"`
	} `json:"details"`
}

type showRequest struct {
	Model string `json:"model"`
}

type showResponse struct {
	Model        string   `json:"model"`
	Parameters   string   `json:"parameters,omitempty"`
	Capabilities []string `json:"capabilities"`
	Details      struct {
		Capabilities []string `json:"capabilities"`
	} `json:"details"`
	// ModelInfo carries the GGUF metadata under architecture-prefixed keys
	// ("qwen35.context_length", "llama.context_length", ...).
	ModelInfo map[string]any `json:"model_info"`
	// ProjectorInfo carries multimodal encoder flags (e.g. clip.has_vision_encoder).
	ProjectorInfo map[string]any `json:"projector_info,omitempty"`
}

type psResponse struct {
	Models []psModel `json:"models"`
}

type psModel struct {
	Name          string    `json:"name"`
	Model         string    `json:"model"`
	Size          int64     `json:"size"`
	SizeVRAM      int64     `json:"size_vram"`
	ContextLength int       `json:"context_length"`
	ExpiresAt     time.Time `json:"expires_at"`
}

type versionResponse struct {
	Version string `json:"version"`
}

type chatResponseLine struct {
	Message struct {
		Content   string                `json:"content"`
		Thinking  string                `json:"thinking"`
		ToolCalls []llm.MessageToolCall `json:"tool_calls"`
	} `json:"message"`
	Done  bool   `json:"done"`
	Error string `json:"error"`
	// DoneReason is "stop" on a normal finish and "length" when num_predict
	// cut the reply. Older Ollama versions omit it.
	DoneReason string `json:"done_reason"`

	PromptEvalCount    int   `json:"prompt_eval_count"`
	EvalCount          int   `json:"eval_count"`
	PromptEvalDuration int64 `json:"prompt_eval_duration"`
	EvalDuration       int64 `json:"eval_duration"`
	LoadDuration       int64 `json:"load_duration"`
	TotalDuration      int64 `json:"total_duration"`
}

func (l *chatResponseLine) usage() *llm.Usage {
	if l.PromptEvalCount == 0 && l.EvalCount == 0 && l.LoadDuration == 0 && l.TotalDuration == 0 {
		return nil
	}
	return &llm.Usage{
		PromptTokens:       l.PromptEvalCount,
		CompletionTokens:   l.EvalCount,
		PromptEvalDuration: time.Duration(l.PromptEvalDuration),
		EvalDuration:       time.Duration(l.EvalDuration),
		LoadDuration:       time.Duration(l.LoadDuration),
		TotalDuration:      time.Duration(l.TotalDuration),
	}
}

type pullRequest struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}
