package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

func (c *HTTPClient) Tags(ctx context.Context) ([]llm.Model, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/tags", nil)
	if err != nil {
		return nil, fmt.Errorf("build tags request: %w", err)
	}
	c.applyAuth(req)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ollama tags: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ollama tags failed: %s (%s)", resp.Status, readLimitedBody(resp.Body, 16*1024))
	}

	var out tagsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode tags response: %w", err)
	}
	models := make([]llm.Model, 0, len(out.Models))
	for _, m := range out.Models {
		unique := llm.NormalizeCapabilities(m.Capabilities, m.Details.Capabilities)
		known := len(unique) > 0
		models = append(models, llm.Model{
			Name:                 m.Name,
			Capabilities:         unique,
			CapabilitiesKnown:    known,
			ToolsSupportKnown:    known,
			ThinkingSupportKnown: known,
		})
	}
	return models, nil
}

func (c *HTTPClient) Show(ctx context.Context, model string) (llm.Model, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return llm.Model{}, errors.New("show model is required")
	}
	payload, err := json.Marshal(showRequest{Model: model})
	if err != nil {
		return llm.Model{}, fmt.Errorf("marshal show request: %w", err)
	}
	resp, err := doPOSTWithRetry(ctx, c.http, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/show", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		c.applyAuth(req)
		return req, nil
	})
	if err != nil {
		return llm.Model{}, fmt.Errorf("ollama show: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return llm.Model{}, fmt.Errorf("ollama show failed: %s (%s)", resp.Status, readLimitedBody(resp.Body, 16*1024))
	}
	var out showResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return llm.Model{}, fmt.Errorf("decode show response: %w", err)
	}
	caps := llm.NormalizeCapabilities(out.Capabilities, out.Details.Capabilities)
	name := strings.TrimSpace(out.Model)
	if name == "" {
		name = model
	}
	known := len(caps) > 0
	return llm.Model{
		Name:                 name,
		Capabilities:         caps,
		CapabilitiesKnown:    known,
		ToolsSupportKnown:    known,
		ThinkingSupportKnown: known,
		ContextLength:        contextLengthFromModelInfo(out.ModelInfo),
	}, nil
}

// contextLengthFromModelInfo reads the trained context window out of the GGUF
// metadata /api/show returns. The key is architecture-prefixed
// ("qwen35.context_length", "llama.context_length", ...), so any key ending in
// "context_length" counts; plain "context_length" is accepted too.
func contextLengthFromModelInfo(info map[string]any) int {
	if len(info) == 0 {
		return 0
	}
	for key, raw := range info {
		lower := strings.ToLower(strings.TrimSpace(key))
		if lower != "context_length" && !strings.HasSuffix(lower, ".context_length") {
			continue
		}
		switch v := raw.(type) {
		case float64:
			return int(v)
		case int:
			return v
		case int64:
			return int(v)
		case json.Number:
			if n, err := v.Int64(); err == nil {
				return int(n)
			}
		}
	}
	return 0
}

func (c *HTTPClient) Version(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/version", nil)
	if err != nil {
		return "", fmt.Errorf("build version request: %w", err)
	}
	c.applyAuth(req)

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("ollama version: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ollama version failed: %s (%s)", resp.Status, readLimitedBody(resp.Body, 16*1024))
	}

	var out versionResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("decode version response: %w", err)
	}
	return out.Version, nil
}

// Ps queries GET /api/ps to list models currently loaded in memory along with
// their VRAM footprint and active context length.
func (c *HTTPClient) Ps(ctx context.Context) ([]llm.RunningModel, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/ps", nil)
	if err != nil {
		return nil, fmt.Errorf("build ps request: %w", err)
	}
	c.applyAuth(req)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ollama ps: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ollama ps failed: %s (%s)", resp.Status, readLimitedBody(resp.Body, 16*1024))
	}

	var out psResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode ps response: %w", err)
	}

	running := make([]llm.RunningModel, 0, len(out.Models))
	for _, m := range out.Models {
		name := strings.TrimSpace(m.Name)
		model := strings.TrimSpace(m.Model)
		if name == "" {
			name = model
		}
		if model == "" {
			model = name
		}
		running = append(running, llm.RunningModel{
			Name:          name,
			Model:         model,
			SizeBytes:     m.Size,
			SizeVRAMBytes: m.SizeVRAM,
			ContextLength: m.ContextLength,
			ExpiresAt:     m.ExpiresAt,
		})
	}
	return running, nil
}

func (c *HTTPClient) Pull(ctx context.Context, model string, progress func(llm.PullEvent)) error {
	payload, err := json.Marshal(pullRequest{Model: model, Stream: true})
	if err != nil {
		return fmt.Errorf("marshal pull request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/pull", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build pull request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyAuth(req)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("ollama pull: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ollama pull failed: %s (%s)", resp.Status, readLimitedBody(resp.Body, 16*1024))
	}

	scanner := newStreamScanner(resp.Body)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev llm.PullEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return fmt.Errorf("decode pull event: %w", err)
		}
		if progress != nil {
			progress(ev)
		}
		if ev.Error != "" {
			return errors.New(ev.Error)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read pull stream: %w", err)
	}
	return nil
}
