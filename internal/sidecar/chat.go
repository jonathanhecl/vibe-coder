package sidecar

import (
	"context"
	"errors"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

// chat is the single point of contact with the sidecar model. It applies
// the worker semaphore, the per-call timeout and cancellation propagation.
func (p *Pool) chat(ctx context.Context, system, user string, numPredict int) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-p.sem }()

	messages := []llm.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}
	promptChars := len(system) + len(user)
	// Keep num_ctx stable across sidecar calls: on an unbound sidecar that
	// means the main model's exact window, so Ollama never reloads the runner
	// between a sidecar call and main chat.
	sideNumCtx := p.numCtxFor(promptChars, numPredict)

	// Thinking must be off, not merely omitted: Ollama enables it by default
	// on capable models, and the reasoning would consume the small NumPredict
	// budget, returning an empty Content for these short, structured tasks.
	doCall := func(client llm.Client, model string, keepAlive, numCtx int) (string, error) {
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		defer cancel()
		resp, err := client.ChatSync(callCtx, llm.ChatRequest{
			Model:     model,
			Messages:  messages,
			Think:     llm.ThinkOff(),
			KeepAlive: keepAlive,
			Options: llm.ChatOptions{
				Temperature: 0,
				NumPredict:  numPredict,
				NumCtx:      numCtx,
			},
		})
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(resp.Content) == "" {
			return "", errors.New("sidecar returned empty content")
		}
		return resp.Content, nil
	}

	content, err := doCall(p.client, p.targetModel(), p.cfg.KeepAliveFor(p.keepAliveRole()), sideNumCtx)
	if err != nil && p.mainClient != nil && !p.cfg.SidecarUsesMain() && ctx.Err() == nil {
		mainNumCtx := p.cfg.ContextWindow
		if mainNumCtx <= 0 {
			mainNumCtx = llm.StableNumCtxFor(promptChars, numPredict, llm.NumCtxCap(0))
		}
		if fallback, ferr := doCall(p.mainClient, p.cfg.Model, p.cfg.KeepAliveFor(config.RoleMain), mainNumCtx); ferr == nil {
			return fallback, nil
		}
	}
	return content, err
}

// numCtxFor resolves a stable context window for a sidecar request. When the
// sidecar runs on the main model (unbound sidecar), it must request the exact
// num_ctx main chat uses: a different num_ctx forces Ollama to tear down and
// reload the main model runner and its KV cache on every query rewrite or tool
// summary. A dedicated sidecar model uses coarse power-of-two buckets so short
// rewrites and long summaries do not alternate context sizes either.
func (p *Pool) numCtxFor(promptChars, numPredict int) int {
	if p == nil || p.cfg == nil {
		return 0
	}
	if p.cfg.SidecarUsesMain() && p.cfg.ContextWindow > 0 {
		return p.cfg.ContextWindow
	}
	return llm.StableNumCtxFor(promptChars, numPredict, llm.NumCtxCap(p.cfg.ContextWindow))
}
