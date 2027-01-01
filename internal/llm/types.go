package llm

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Message represents one turn in a provider-neutral chat conversation.
type Message struct {
	Role     string `json:"role"`
	Content  string `json:"content"`
	Thinking string `json:"thinking,omitempty"`
	// Images carries base64-encoded pictures for vision-capable models.
	// Empty for text-only turns.
	Images []string `json:"images,omitempty"`
	// ToolCalls replays native function invocations on assistant turns, and
	// ToolName identifies native tool results (role "tool").
	ToolCalls []MessageToolCall `json:"tool_calls,omitempty"`
	ToolName  string            `json:"tool_name,omitempty"`
}

// MergeToolCalls accumulates streamed tool calls. Providers may emit each call
// as soon as it is complete, or repeat the full list on the final chunk, so
// clients must append while dropping exact duplicates.
func MergeToolCalls(base, incoming []MessageToolCall) []MessageToolCall {
	if len(incoming) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base)+len(incoming))
	key := func(c MessageToolCall) string {
		raw, err := json.Marshal(c.Function.Arguments)
		if err != nil {
			raw = []byte(fmt.Sprint(c.Function.Arguments))
		}
		return c.Function.Name + "\x00" + string(raw)
	}
	out := base
	for _, c := range base {
		seen[key(c)] = struct{}{}
	}
	for _, c := range incoming {
		k := key(c)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, c)
	}
	return out
}

// ChatOptions holds sampling and context-window controls for a chat request.
type ChatOptions struct {
	NumCtx      int     `json:"num_ctx,omitempty"`
	NumPredict  int     `json:"num_predict,omitempty"`
	Temperature float64 `json:"temperature"`
}

// ResponseFormat requests structured output (JSON mode or JSON Schema) from a
// model backend. When Schema is non-empty, Ollama serializes it directly as the
// JSON Schema object under "format", while OpenAI-compatible backends translate
// it to response_format={"type":"json_schema",...}. When Schema is empty,
// Ollama serializes "json" and OpenAI-compatible backends translate it to
// response_format={"type":"json_object"}.
type ResponseFormat struct {
	Name   string
	Schema map[string]any
}

func (f ResponseFormat) MarshalJSON() ([]byte, error) {
	if len(f.Schema) > 0 {
		return json.Marshal(f.Schema)
	}
	return json.Marshal("json")
}

func (f *ResponseFormat) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		f.Name = ""
		f.Schema = nil
		return nil
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		return fmt.Errorf("format must be \"json\" or a JSON Schema object: %w", err)
	}
	f.Schema = schema
	return nil
}

// ChatRequest is a provider-neutral request to generate a chat reply.
type ChatRequest struct {
	Model    string          `json:"model"`
	Messages []Message       `json:"messages"`
	Stream   bool            `json:"stream"`
	Think    *ThinkSetting   `json:"think,omitempty"`
	Tools    []ChatTool      `json:"tools,omitempty"`
	Format   *ResponseFormat `json:"format,omitempty"`
	Options  ChatOptions     `json:"options"`
	// KeepAlive is the idle window before the provider unloads the model.
	// It is omitted when zero so the provider applies its own default; -1 pins
	// the model forever and N > 0 unloads it after N idle seconds.
	KeepAlive int `json:"keep_alive,omitempty"`
}

// ChatTool declares one callable function following the OpenAI-style convention.
type ChatTool struct {
	Type     string           `json:"type"`
	Function ChatToolFunction `json:"function"`
}

type ChatToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

// MessageToolCall is one native function invocation returned by the model.
type MessageToolCall struct {
	Function MessageToolCallFunction `json:"function"`
}

type MessageToolCallFunction struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

// UnmarshalJSON accepts both object and stringified-JSON forms for arguments.
func (f *MessageToolCallFunction) UnmarshalJSON(data []byte) error {
	type rawCall struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	var raw rawCall
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	f.Name = raw.Name
	if len(raw.Arguments) == 0 || string(raw.Arguments) == "null" {
		f.Arguments = nil
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw.Arguments, &obj); err == nil {
		f.Arguments = obj
		return nil
	}
	var encoded string
	if err := json.Unmarshal(raw.Arguments, &encoded); err != nil {
		f.Arguments = map[string]any{
			ParseErrorKey: fmt.Sprintf("tool call arguments must be an object or JSON-encoded string: %s", string(raw.Arguments)),
			RawArgsKey:    string(raw.Arguments),
		}
		return nil
	}
	trimmed := strings.TrimSpace(encoded)
	if trimmed == "" || trimmed == "null" {
		f.Arguments = nil
		return nil
	}
	decoded, err := ParseToolArguments(trimmed)
	if err != nil {
		f.Arguments = map[string]any{
			ParseErrorKey: err.Error(),
			RawArgsKey:    encoded,
		}
		return nil
	}
	f.Arguments = decoded
	return nil
}

// ThinkSetting controls model reasoning/thinking. A nil *ThinkSetting omits the
// field (server default); otherwise it marshals to a boolean or a level string
// ("low", "medium", "high", "max").
type ThinkSetting struct {
	Level   string
	Enabled bool
}

// ThinkOn requests default thinking (think:true).
func ThinkOn() *ThinkSetting { return &ThinkSetting{Enabled: true} }

// ThinkOff explicitly disables thinking (think:false, actually sent).
func ThinkOff() *ThinkSetting { return &ThinkSetting{Enabled: false} }

// ThinkLevel requests a thinking effort level ("low"|"medium"|"high"|"max").
func ThinkLevel(level string) *ThinkSetting { return &ThinkSetting{Level: level, Enabled: true} }

// IsActive reports whether this setting requests any thinking.
func (t *ThinkSetting) IsActive() bool {
	if t == nil {
		return false
	}
	if t.Level != "" {
		return true
	}
	return t.Enabled
}

// NormalizeThinkLevel lowercases and validates a user-supplied thinking value.
func NormalizeThinkLevel(raw string) (string, bool) {
	switch v := strings.ToLower(strings.TrimSpace(raw)); v {
	case "":
		return "", true
	case "off", "false", "no", "disable", "disabled":
		return "off", true
	case "on", "true", "yes", "enable", "enabled":
		return "on", true
	case "low", "medium", "high", "max":
		return v, true
	default:
		return "", false
	}
}

// ResolveThinkSetting maps a configured think level ("" = unset) plus the
// legacy no-think flag and detected thinking capability into the wire setting.
func ResolveThinkSetting(level string, noThink, known, supported bool) *ThinkSetting {
	if norm, ok := NormalizeThinkLevel(level); ok && norm != "" {
		switch norm {
		case "off":
			return ThinkOff()
		case "on":
			return ThinkOn()
		default:
			return ThinkLevel(norm)
		}
	}
	if noThink {
		return ThinkOff()
	}
	if known && !supported {
		return nil
	}
	return ThinkOn()
}

func (t ThinkSetting) MarshalJSON() ([]byte, error) {
	if t.Level != "" {
		return json.Marshal(t.Level)
	}
	return json.Marshal(t.Enabled)
}

// UnmarshalJSON accepts the bool|string union used for thinking settings.
func (t *ThinkSetting) UnmarshalJSON(data []byte) error {
	var b bool
	if err := json.Unmarshal(data, &b); err == nil {
		t.Level = ""
		t.Enabled = b
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("think must be a boolean or a level string: %w", err)
	}
	norm, ok := NormalizeThinkLevel(s)
	if !ok || norm == "" {
		return fmt.Errorf("invalid think level: %q", s)
	}
	switch norm {
	case "off":
		t.Level, t.Enabled = "", false
	case "on":
		t.Level, t.Enabled = "", true
	default:
		t.Level, t.Enabled = norm, true
	}
	return nil
}

// Usage carries token counts and timings reported on the final chunk of a chat turn.
type Usage struct {
	PromptTokens       int
	CompletionTokens   int
	PromptEvalDuration time.Duration
	EvalDuration       time.Duration
	LoadDuration       time.Duration
	TotalDuration      time.Duration
}

// StopReasonLength is the stop reason reported when output hit the token limit.
const StopReasonLength = "length"

// Chunk is one streamed slice of a chat reply.
type Chunk struct {
	Delta       string
	Thinking    string
	ToolCalls   []MessageToolCall
	Done        bool
	Err         error
	Usage       *Usage
	StopReason  string
	Interrupted bool
}

// Truncated reports a reply cut at the provider's output limit.
func (c Chunk) Truncated() bool {
	return strings.EqualFold(strings.TrimSpace(c.StopReason), StopReasonLength)
}

// ChatResponse is the full non-streaming reply from a model.
type ChatResponse struct {
	Content   string
	Thinking  string
	ToolCalls []MessageToolCall
}

// Model describes a model advertised by a provider.
type Model struct {
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities,omitempty"`
	// CapabilitiesKnown reports that the provider supplied enough capability
	// metadata to judge vision (the historical meaning used by the vision
	// prompt and model lists).
	CapabilitiesKnown bool `json:"-"`
	// ToolsSupportKnown and ThinkingSupportKnown are tracked separately from
	// vision metadata. OpenAI-compatible catalogs often describe modalities
	// (input_modalities, vision keywords) without declaring tool or thinking
	// support; treating that silence as a verified "no" disabled native tool
	// calling and forced the XML fallback. Only a provider that explicitly
	// declares tool/thinking capability (or Ollama's complete capability list)
	// may mark these known.
	ToolsSupportKnown    bool `json:"-"`
	ThinkingSupportKnown bool `json:"-"`
	// ContextLength is the trained context window reported by the server (0 if unknown).
	ContextLength int `json:"-"`
}

// RunningModel describes a model currently loaded in provider memory (e.g. Ollama /api/ps).
type RunningModel struct {
	Name          string    `json:"name"`
	Model         string    `json:"model"`
	SizeBytes     int64     `json:"size_bytes"`
	SizeVRAMBytes int64     `json:"size_vram_bytes"`
	ContextLength int       `json:"context_length"`
	ExpiresAt     time.Time `json:"expires_at,omitempty"`
}

// PullEvent reports progress while downloading a model.
type PullEvent struct {
	Status    string `json:"status"`
	Completed int64  `json:"completed,omitempty"`
	Total     int64  `json:"total,omitempty"`
	Error     string `json:"error,omitempty"`
}
