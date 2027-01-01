package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/logger"
)

const (
	defaultHTTPTimeout           = 0 // Context deadlines govern streaming timeouts
	defaultDialTimeout           = 10 * time.Second
	defaultTLSHandshakeTimeout   = 10 * time.Second
	defaultResponseHeaderTimeout = 60 * time.Second
	maxStreamBuffer              = 1024 * 1024
)

func defaultTransport() *http.Transport {
	return transportWithHeaderTimeout(defaultResponseHeaderTimeout)
}

func transportWithHeaderTimeout(d time.Duration) *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   defaultDialTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   defaultTLSHandshakeTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: d,
	}
}

var streamStallTimeout = 5 * time.Minute

// Option configures the Client.
type Option func(*Client)

// WithAPIKey sets the optional Authorization Bearer token.
func WithAPIKey(key string) Option {
	return func(c *Client) {
		c.apiKey = strings.TrimSpace(key)
	}
}

// WithHTTPClient overrides the default HTTP transport.
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) {
		if httpClient != nil {
			c.http = httpClient
		}
	}
}

var (
	_ llm.Client             = (*Client)(nil)
	_ llm.ToolSupportChecker = (*Client)(nil)
)

// Client implements llm.Client for OpenAI-compatible (/v1) servers.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client

	mu                  sync.Mutex
	toolsDisabledModels map[string]bool
	modelsCache         map[string]modelData
	// streamOptionsUnsupported remembers models/endpoints that answered 400
	// to stream_options so later turns skip the doomed field.
	streamOptionsUnsupported map[string]bool
	// reasoningUnsupported remembers models whose server rejected the thinking
	// fields (reasoning_effort, chat_template_kwargs), so later turns send
	// neither instead of paying the 400 round trip again.
	reasoningUnsupported map[string]bool
	// jsonSchemaUnsupported remembers models/endpoints that rejected
	// response_format.type="json_schema", downgrading them to "json_object".
	jsonSchemaUnsupported map[string]bool
	// responseFormatUnsupported remembers models/endpoints that rejected
	// response_format altogether, omitting it on future calls.
	responseFormatUnsupported map[string]bool
}

// New creates an OpenAI-compatible client.
// If baseURL does not end with /v1, /v1 is appended.
func New(baseURL string, opts ...Option) *Client {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}

	c := &Client{
		baseURL: base,
		http: &http.Client{
			Timeout:   defaultHTTPTimeout,
			Transport: defaultTransport(),
		},
		toolsDisabledModels:       make(map[string]bool),
		modelsCache:               make(map[string]modelData),
		streamOptionsUnsupported:  make(map[string]bool),
		reasoningUnsupported:      make(map[string]bool),
		jsonSchemaUnsupported:     make(map[string]bool),
		responseFormatUnsupported: make(map[string]bool),
	}

	for _, opt := range opts {
		opt(c)
	}
	return c
}

func (c *Client) markToolsUnsupported(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.toolsDisabledModels == nil {
		c.toolsDisabledModels = make(map[string]bool)
	}
	c.toolsDisabledModels[model] = true
}

func (c *Client) isToolsUnsupported(model string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.toolsDisabledModels[strings.TrimSpace(model)]
}

// ToolsUnsupported reports whether this model already rejected native tools
// in-process (a 400 tool error on a previous request), so the agent knows
// the XML envelope protocol is required.
func (c *Client) ToolsUnsupported(model string) bool {
	return c.isToolsUnsupported(model)
}

func (c *Client) markStreamOptionsUnsupported(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.streamOptionsUnsupported == nil {
		c.streamOptionsUnsupported = make(map[string]bool)
	}
	c.streamOptionsUnsupported[model] = true
}

func (c *Client) isStreamOptionsUnsupported(model string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.streamOptionsUnsupported[strings.TrimSpace(model)]
}

// isStreamOptionsError detects a 400 caused by the stream_options field so
// the client can retry once without it.
func isStreamOptionsError(body string) bool {
	return strings.Contains(strings.ToLower(body), "stream_options")
}

func (c *Client) markReasoningUnsupported(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reasoningUnsupported == nil {
		c.reasoningUnsupported = make(map[string]bool)
	}
	c.reasoningUnsupported[model] = true
}

func (c *Client) isReasoningUnsupported(model string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reasoningUnsupported[strings.TrimSpace(model)]
}

// isReasoningError detects a 400 caused by the thinking fields so the client
// can retry once without them. Providers that never heard of
// reasoning_effort/chat_template_kwargs (a strict OpenAI API, a small
// gateway) must keep answering, just without the thinking level.
func isReasoningError(body string) bool {
	low := strings.ToLower(body)
	return strings.Contains(low, "reasoning_effort") ||
		strings.Contains(low, "chat_template_kwargs") ||
		strings.Contains(low, "enable_thinking") ||
		strings.Contains(low, "reasoning effort")
}

// carriesThinking reports whether a built request still asks for a thinking
// level, so a rejection of those fields is worth one retry without them.
func carriesThinking(wireReq chatCompletionRequest) bool {
	return wireReq.ReasoningEffort != "" || wireReq.ChatTemplateKwargs != nil
}

// dropThinking removes the thinking fields from a request for the retry.
func dropThinking(wireReq *chatCompletionRequest) {
	wireReq.ReasoningEffort = ""
	wireReq.ChatTemplateKwargs = nil
}

func (c *Client) markJSONSchemaUnsupported(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.jsonSchemaUnsupported == nil {
		c.jsonSchemaUnsupported = make(map[string]bool)
	}
	c.jsonSchemaUnsupported[model] = true
}

func (c *Client) isJSONSchemaUnsupported(model string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.jsonSchemaUnsupported[strings.TrimSpace(model)]
}

func (c *Client) markResponseFormatUnsupported(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.responseFormatUnsupported == nil {
		c.responseFormatUnsupported = make(map[string]bool)
	}
	c.responseFormatUnsupported[model] = true
}

func (c *Client) isResponseFormatUnsupported(model string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.responseFormatUnsupported[strings.TrimSpace(model)]
}

func isResponseFormatError(body string) bool {
	low := strings.ToLower(body)
	return strings.Contains(low, "response_format") ||
		strings.Contains(low, "json_schema") ||
		strings.Contains(low, "json_object") ||
		strings.Contains(low, "structured output")
}

func (c *Client) applyResponseFormatOverrides(model string, wireReq *chatCompletionRequest) {
	if wireReq == nil || wireReq.ResponseFormat == nil {
		return
	}
	if c.isResponseFormatUnsupported(model) {
		wireReq.ResponseFormat = nil
		return
	}
	if wireReq.ResponseFormat.Type == "json_schema" && c.isJSONSchemaUnsupported(model) {
		wireReq.ResponseFormat = &chatResponseFormat{Type: "json_object"}
	}
}

func (c *Client) handleResponseFormat400(model string, wireReq chatCompletionRequest, bodyStr string) bool {
	if wireReq.ResponseFormat == nil || !isResponseFormatError(bodyStr) {
		return false
	}
	if wireReq.ResponseFormat.Type == "json_schema" {
		logger.Infof("OpenAI model %q rejected json_schema response_format; retrying with json_object", model)
		c.markJSONSchemaUnsupported(model)
	} else {
		logger.Infof("OpenAI model %q rejected response_format; retrying without it", model)
		c.markResponseFormatUnsupported(model)
	}
	return true
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	url := c.baseURL + path
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	return req, nil
}

func isToolError(body string) bool {
	low := strings.ToLower(body)
	return strings.Contains(low, "tool") || strings.Contains(low, "function")
}

// Chat initiates a streaming chat completion turn.
func (c *Client) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	if req.Model == "" {
		return nil, errors.New("chat model is required")
	}
	if len(req.Messages) == 0 {
		return nil, errors.New("messages list is empty")
	}

	attempt := req
	attempt.Stream = true
	if c.isToolsUnsupported(attempt.Model) {
		attempt.Tools = nil
	}

	for {
		wireReq, err := buildChatRequest(attempt)
		if err != nil {
			return nil, fmt.Errorf("build chat request: %w", err)
		}
		if c.isStreamOptionsUnsupported(attempt.Model) {
			wireReq.StreamOptions = nil
		}
		if c.isReasoningUnsupported(attempt.Model) {
			dropThinking(&wireReq)
		}
		c.applyResponseFormatOverrides(attempt.Model, &wireReq)

		payload, err := json.Marshal(wireReq)
		if err != nil {
			return nil, fmt.Errorf("marshal chat request: %w", err)
		}

		httpReq, err := c.newRequest(ctx, http.MethodPost, "/chat/completions", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}

		resp, err := c.http.Do(httpReq)
		if err != nil {
			return nil, fmt.Errorf("openai chat: %w", err)
		}

		if resp.StatusCode == http.StatusOK {
			return c.streamChatResponse(ctx, resp.Body), nil
		}

		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		_ = resp.Body.Close()
		bodyStr := string(bodyBytes)

		if resp.StatusCode == http.StatusBadRequest && wireReq.StreamOptions != nil && isStreamOptionsError(bodyStr) {
			logger.Infof("OpenAI model %q rejected stream_options; retrying without it", attempt.Model)
			c.markStreamOptionsUnsupported(attempt.Model)
			continue
		}
		if resp.StatusCode == http.StatusBadRequest && carriesThinking(wireReq) && isReasoningError(bodyStr) {
			logger.Infof("OpenAI model %q rejected the thinking fields; retrying without them", attempt.Model)
			c.markReasoningUnsupported(attempt.Model)
			continue
		}
		if resp.StatusCode == http.StatusBadRequest && len(attempt.Tools) > 0 && isToolError(bodyStr) {
			logger.Infof("OpenAI model %q does not support tools; retrying without tools", attempt.Model)
			c.markToolsUnsupported(attempt.Model)
			attempt.Tools = nil
			continue
		}
		if resp.StatusCode == http.StatusBadRequest && c.handleResponseFormat400(attempt.Model, wireReq, bodyStr) {
			continue
		}

		return nil, fmt.Errorf("openai chat failed (%s): %s", resp.Status, strings.TrimSpace(bodyStr))
	}
}

func (c *Client) streamChatResponse(ctx context.Context, body io.ReadCloser) <-chan llm.Chunk {
	ch := make(chan llm.Chunk, 16)

	go func() {
		defer close(ch)
		defer body.Close()

		stopWatch := context.AfterFunc(ctx, func() { _ = body.Close() })
		defer stopWatch()

		// Read lines on a separate goroutine so the consumer can enforce
		// a stall timeout and react to cancellation while Scan blocks.
		lines := make(chan string, 16)
		scanDone := make(chan error, 1)
		go func() {
			defer close(lines)
			scanner := bufio.NewScanner(body)
			scanner.Buffer(make([]byte, 0, 4096), maxStreamBuffer)
			for scanner.Scan() {
				select {
				case lines <- scanner.Text():
				case <-ctx.Done():
					return
				}
			}
			select {
			case scanDone <- scanner.Err():
			case <-ctx.Done():
			}
		}()

		accumulator := newStreamAccumulator()
		var usage *llm.Usage
		stopReason := ""
		doneEmitted := false
		emitDone := func(interrupted bool) {
			if doneEmitted {
				return
			}
			doneEmitted = true
			ch <- llm.Chunk{
				ToolCalls:   accumulator.buildToolCalls(),
				Done:        true,
				Usage:       usage,
				StopReason:  stopReason,
				Interrupted: interrupted,
			}
		}

		stall := time.NewTimer(streamStallTimeout)
		defer stall.Stop()
		resetStall := func() {
			if !stall.Stop() {
				select {
				case <-stall.C:
				default:
				}
			}
			stall.Reset(streamStallTimeout)
		}

		for {
			select {
			case <-ctx.Done():
				ch <- llm.Chunk{Err: ctx.Err(), Done: true}
				return
			case <-stall.C:
				logger.Errorf("OpenAI chat stream stalled: no data for %s", streamStallTimeout)
				_ = body.Close()
				ch <- llm.Chunk{
					Err:  fmt.Errorf("stream stalled: no data for %s", streamStallTimeout),
					Done: true,
				}
				return
			case line, ok := <-lines:
				if !ok {
					var scanErr error
					select {
					case scanErr = <-scanDone:
					default:
					}
					if scanErr != nil {
						ch <- llm.Chunk{
							Err:  fmt.Errorf("read chat stream: %w", scanErr),
							Done: true,
						}
						return
					}
					// No [DONE] and no finish reason: the connection closed
					// mid-turn, so the accumulated tool calls are partial.
					emitDone(stopReason == "")
					return
				}

				resetStall()

				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, ":") {
					continue
				}

				if !strings.HasPrefix(line, "data:") {
					continue
				}

				data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if data == "[DONE]" {
					emitDone(false)
					return
				}

				var chunk chatCompletionChunk
				if err := json.Unmarshal([]byte(data), &chunk); err != nil {
					continue
				}

				if chunk.Error != nil && chunk.Error.Message != "" {
					ch <- llm.Chunk{
						Err:  errors.New(chunk.Error.Message),
						Done: true,
					}
					return
				}

				// Usage can arrive on a trailing chunk with empty choices
				// (stream_options include_usage), so read it before the
				// choices check.
				if chunk.Usage != nil {
					usage = chunk.Usage.toUsage(chunk.Timings)
				} else if t := chunk.Timings; t != nil {
					// A server can send the timing block on its own; the token
					// counts it already carries still fill the report.
					usage = (&usageReport{PromptTokens: t.PromptN, CompletionTokens: t.PredictedN}).toUsage(t)
				}

				if len(chunk.Choices) == 0 {
					continue
				}

				choice := chunk.Choices[0]
				if r := strings.TrimSpace(choice.FinishReason); r != "" {
					stopReason = r
				}
				delta := choice.Delta
				accumulator.accumulate(delta)

				thinking := delta.ReasoningContent
				if thinking == "" {
					thinking = delta.Reasoning
				}

				// finish_reason does not end the turn anymore: emit this
				// chunk's delta as a regular (non-done) chunk and keep a
				// single terminal chunk for stream end, which carries the
				// accumulated tool calls and the usage report.
				outChunk := llm.Chunk{
					Delta:    delta.Content,
					Thinking: thinking,
				}

				select {
				case ch <- outChunk:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	return ch
}

// ChatSync performs a non-streaming chat completion request.
func (c *Client) ChatSync(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	if req.Model == "" {
		return llm.ChatResponse{}, errors.New("chat model is required")
	}

	attempt := req
	attempt.Stream = false
	if c.isToolsUnsupported(attempt.Model) {
		attempt.Tools = nil
	}

	for {
		wireReq, err := buildChatRequest(attempt)
		if err != nil {
			return llm.ChatResponse{}, fmt.Errorf("build chat sync request: %w", err)
		}
		if c.isReasoningUnsupported(attempt.Model) {
			dropThinking(&wireReq)
		}
		c.applyResponseFormatOverrides(attempt.Model, &wireReq)

		payload, err := json.Marshal(wireReq)
		if err != nil {
			return llm.ChatResponse{}, fmt.Errorf("marshal chat sync request: %w", err)
		}

		httpReq, err := c.newRequest(ctx, http.MethodPost, "/chat/completions", bytes.NewReader(payload))
		if err != nil {
			return llm.ChatResponse{}, err
		}

		resp, err := c.http.Do(httpReq)
		if err != nil {
			return llm.ChatResponse{}, fmt.Errorf("openai chat sync: %w", err)
		}

		bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
		_ = resp.Body.Close()
		if err != nil {
			return llm.ChatResponse{}, fmt.Errorf("read response body: %w", err)
		}

		if resp.StatusCode == http.StatusOK {
			var parsed chatCompletionResponse
			if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
				return llm.ChatResponse{}, fmt.Errorf("decode chat sync response: %w", err)
			}
			if len(parsed.Choices) == 0 {
				return llm.ChatResponse{}, nil
			}
			return parseResponseChoice(parsed.Choices[0]), nil
		}

		bodyStr := string(bodyBytes)
		if resp.StatusCode == http.StatusBadRequest && carriesThinking(wireReq) && isReasoningError(bodyStr) {
			logger.Infof("OpenAI model %q rejected the thinking fields; retrying without them", attempt.Model)
			c.markReasoningUnsupported(attempt.Model)
			continue
		}
		if resp.StatusCode == http.StatusBadRequest && len(attempt.Tools) > 0 && isToolError(bodyStr) {
			logger.Infof("OpenAI model %q does not support tools; retrying without tools", attempt.Model)
			c.markToolsUnsupported(attempt.Model)
			attempt.Tools = nil
			continue
		}
		if resp.StatusCode == http.StatusBadRequest && c.handleResponseFormat400(attempt.Model, wireReq, bodyStr) {
			continue
		}

		return llm.ChatResponse{}, fmt.Errorf("openai chat sync failed (%s): %s", resp.Status, strings.TrimSpace(bodyStr))
	}
}

// Tags lists available models by querying GET /v1/models.
func (c *Client) Tags(ctx context.Context) ([]llm.Model, error) {
	httpReq, err := c.newRequest(ctx, http.MethodGet, "/models", nil)
	if err != nil {
		return nil, err
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("openai list models: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("openai list models failed (%s): %s", resp.Status, strings.TrimSpace(string(body)))
	}

	var parsed modelsResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode models response: %w", err)
	}

	c.mu.Lock()
	if c.modelsCache == nil {
		c.modelsCache = make(map[string]modelData)
	}
	for _, m := range parsed.Data {
		name := strings.TrimSpace(m.ID)
		if name != "" {
			c.modelsCache[strings.ToLower(name)] = m
		}
	}
	c.mu.Unlock()

	out := make([]llm.Model, 0, len(parsed.Data))
	for _, m := range parsed.Data {
		name := strings.TrimSpace(m.ID)
		if name == "" {
			continue
		}
		caps, known := detectModelCapabilities(m)
		toolsKnown, thinkingKnown := explicitToolThinkingDeclarations(m.Capabilities)
		out = append(out, llm.Model{
			Name:                 name,
			Capabilities:         caps,
			CapabilitiesKnown:    known,
			ToolsSupportKnown:    toolsKnown,
			ThinkingSupportKnown: thinkingKnown,
			ContextLength:        modelContextLength(m),
		})
	}
	return out, nil
}

// modelContextLength reads the context window a provider publishes for one
// model. It matters beyond display: the harness adopts it when the user never
// chose a window, so a 64k server is not budgeted like a 32k one (which is what
// made the sidecar condense every tool result as if there were no room).
func modelContextLength(m modelData) int {
	candidates := []int{m.ContextLength, m.MaxModelLen, m.MaxContextLength, m.Limit.Context}
	for _, n := range candidates {
		if n > 0 {
			return n
		}
	}
	if m.Meta != nil {
		for _, key := range []string{"n_ctx", "context_length", "max_model_len", "n_ctx_train"} {
			if n := intFromAny(m.Meta[key]); n > 0 {
				return n
			}
		}
	}
	return 0
}

func intFromAny(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		if parsed, err := n.Int64(); err == nil {
			return int(parsed)
		}
	}
	return 0
}

// boolFromAny reads a JSON boolean flag, tolerating string and numeric forms
// some OpenAI-compatible catalogs emit for capability flags.
func boolFromAny(v any) (value, ok bool) {
	switch flag := v.(type) {
	case bool:
		return flag, true
	case string:
		switch strings.ToLower(strings.TrimSpace(flag)) {
		case "true", "yes", "1":
			return true, true
		case "false", "no", "0":
			return false, true
		}
	case float64:
		return flag != 0, true
	case int:
		return flag != 0, true
	}
	return false, false
}

var visionKeywords = []string{
	"vision", "vl", "omni", "4o", "llava", "bakllava", "moondream",
	"minicpm-v", "cogvlm", "internvl", "pixtral", "florence", "smolvlm",
}

// explicitToolThinkingDeclarations reports whether the catalog explicitly
// declared tool-calling or thinking support. Absence of either is NOT proof of
// lack: /v1/models catalogs routinely publish modality/vision metadata only,
// and treating that silence as "no tools" forced models that support native
// function calling into the XML fallback. Unknown stays optimistic; a server
// that genuinely rejects tools is caught by the 400 fallback per model.
func explicitToolThinkingDeclarations(declared []string) (toolsKnown, thinkingKnown bool) {
	hasTools, hasThinking := false, false
	for _, raw := range declared {
		c := strings.ToLower(strings.TrimSpace(raw))
		switch {
		case c == "tools" || c == "tool-calling" || c == "function-calling" || c == "tool_calling":
			hasTools = true
		case c == "thinking" || c == "reasoning":
			hasThinking = true
		}
	}
	return hasTools, hasThinking
}

// detectModelCapabilities checks whether a model advertises vision capability.
// It prioritizes architecture input_modalities (e.g. llama.cpp / vLLM {"input_modalities": ["text", "image"]}),
// modalities arrays, capabilities metadata, and known model name heuristics.
//
// When vision capability is explicitly verified or refuted by metadata, known is true.
// When known vision keywords match the model name, known is true.
// When no capability metadata is present and the name is unrecognized, known is false
// (unknown capability), which avoids falsely disabling vision.
func detectModelCapabilities(m modelData) (caps []string, known bool) {
	// Only include capabilities explicitly declared by /v1/models metadata.
	// Unverified tools/thinking are never assumed confirmed.
	declared := make([]string, 0, len(m.Capabilities))
	for _, cap := range m.Capabilities {
		capLower := strings.ToLower(strings.TrimSpace(cap))
		if capLower == "" {
			continue
		}
		if capLower == "vision" || strings.Contains(capLower, "vision") || strings.Contains(capLower, "image") {
			continue
		}
		declared = append(declared, capLower)
	}
	caps = llm.NormalizeCapabilities(declared)

	// 0. Explicit top-level vision flag (Refuseless, OpenRouter-style catalogs).
	// It is authoritative even when false: the catalog is declaring the model
	// does not accept images.
	if vision, ok := boolFromAny(m.Vision); ok {
		if vision {
			caps = append(caps, "vision")
		}
		return caps, true
	}

	// 1. Architecture input_modalities (llama.cpp, vLLM, etc.)
	if m.Architecture != nil {
		if len(m.Architecture.InputModalities) > 0 {
			for _, mod := range m.Architecture.InputModalities {
				modLower := strings.ToLower(strings.TrimSpace(mod))
				if modLower == "image" || modLower == "vision" || strings.Contains(modLower, "image") || strings.Contains(modLower, "vision") {
					caps = append(caps, "vision")
					return caps, true
				}
			}
			// input_modalities was explicitly provided and does not contain image/vision
			return caps, true
		}
		if m.Architecture.Modality != "" {
			modLower := strings.ToLower(strings.TrimSpace(m.Architecture.Modality))
			if strings.Contains(modLower, "vision") || strings.Contains(modLower, "image") || strings.Contains(modLower, "multimodal") {
				caps = append(caps, "vision")
				return caps, true
			}
		}
	}

	// 2. Modalities list
	if len(m.Modalities) > 0 {
		for _, mod := range m.Modalities {
			modLower := strings.ToLower(strings.TrimSpace(mod))
			if modLower == "image" || modLower == "vision" || strings.Contains(modLower, "image") || strings.Contains(modLower, "vision") {
				caps = append(caps, "vision")
				return caps, true
			}
		}
		return caps, true
	}

	// 3. Capabilities list
	if len(m.Capabilities) > 0 {
		for _, cap := range m.Capabilities {
			capLower := strings.ToLower(strings.TrimSpace(cap))
			if capLower == "vision" || strings.Contains(capLower, "vision") || strings.Contains(capLower, "image") {
				caps = append(caps, "vision")
				return caps, true
			}
		}
		if len(caps) > 0 {
			return caps, true
		}
	}

	// 4. Meta map
	if m.Meta != nil {
		if v, ok := m.Meta["vision"].(bool); ok {
			if v {
				caps = append(caps, "vision")
			}
			return caps, true
		}
	}

	// 5. Name-based heuristics for widely known vision models
	nameLower := strings.ToLower(m.ID)
	for _, kw := range visionKeywords {
		if strings.Contains(nameLower, kw) {
			caps = append(caps, "vision")
			return caps, true
		}
	}

	// 6. Unknown: no architecture or capability metadata was returned, and name is not recognized.
	// Returning known=false signals to vibe that capability could not be determined,
	// so it should not disable vision or assume tools/thinking are confirmed.
	return caps, false
}

// Show reports capability metadata for the requested model.
func (c *Client) Show(ctx context.Context, model string) (llm.Model, error) {
	name := strings.TrimSpace(model)
	if name == "" {
		return llm.Model{}, errors.New("model name is required")
	}

	key := strings.ToLower(name)
	c.mu.Lock()
	cached, ok := c.modelsCache[key]
	c.mu.Unlock()

	if !ok {
		// If name alone already determines capability (e.g. qwen-vl-max), use it immediately.
		if caps, known := detectModelCapabilities(modelData{ID: name}); known {
			return llm.Model{
				Name:              name,
				Capabilities:      caps,
				CapabilitiesKnown: known,
			}, nil
		}
		// Attempt to populate cache from Tags if empty, with a short timeout
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if tags, err := c.Tags(probeCtx); err == nil {
			for _, m := range tags {
				if strings.EqualFold(m.Name, name) {
					return m, nil
				}
			}
		}
		cached = modelData{ID: name}
	}

	caps, known := detectModelCapabilities(cached)
	toolsKnown, thinkingKnown := explicitToolThinkingDeclarations(cached.Capabilities)
	return llm.Model{
		Name:                 name,
		Capabilities:         caps,
		CapabilitiesKnown:    known,
		ToolsSupportKnown:    toolsKnown,
		ThinkingSupportKnown: thinkingKnown,
		ContextLength:        modelContextLength(cached),
	}, nil
}

// Version checks connectivity by performing a lightweight call to /v1/models.
func (c *Client) Version(ctx context.Context) (string, error) {
	httpReq, err := c.newRequest(ctx, http.MethodGet, "/models", nil)
	if err != nil {
		return "", err
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("openai server check: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		return "OpenAI-compatible (/v1)", nil
	}
	return "", fmt.Errorf("openai server responded with status %s", resp.Status)
}

// Pull is a no-op for external/remote OpenAI-compatible endpoints.
func (c *Client) Pull(_ context.Context, _ string, _ func(llm.PullEvent)) error {
	return errors.New("model pulling is not supported for OpenAI-compatible endpoints")
}
