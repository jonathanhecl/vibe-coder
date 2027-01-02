package llm

import "strings"

const defaultNumCtxCap = 16384

// NumCtxCap resolves the context-window cap used for worker requests
// (sidecar summaries, compaction): the configured window when set, else a
// sane default.
func NumCtxCap(configured int) int {
	if configured > 0 {
		return configured
	}
	return defaultNumCtxCap
}

// NumCtxFor sizes num_ctx for a chat request whose prompt is promptChars
// bytes long (system + user messages) and which may emit up to numPredict
// tokens.
func NumCtxFor(promptChars, numPredict, capTokens int) int {
	need := promptChars/3 + numPredict + 256
	need = (need + 1023) / 1024 * 1024
	if need < 2048 {
		need = 2048
	}
	if capTokens > 0 && need > capTokens {
		need = capTokens
	}
	return need
}

// StableNumCtxFor sizes num_ctx like NumCtxFor but snaps the result up to
// coarse power-of-two rungs. Per-prompt num_ctx values make Ollama reload a
// runner (and drop its KV cache) whenever two requests need slightly
// different windows; snapping to rungs lets rewrites, summaries, and
// compaction share a small set of stable context sizes.
func StableNumCtxFor(promptChars, numPredict, capTokens int) int {
	need := NumCtxFor(promptChars, numPredict, capTokens)
	rung := 4096
	for rung < need {
		rung *= 2
	}
	if capTokens > 0 && rung > capTokens {
		return capTokens
	}
	return rung
}

// VisionNumCtxFor returns a stable context size for vision calls. When the
// target model is the main chat model, it must use the exact main context window
// so Ollama reuses the warm KV cache instead of reloading the runner. Dedicated
// vision or sidecar models get a bucketed context size to avoid reload churn.
func VisionNumCtxFor(targetModel, mainModel string, contextWindow, promptChars, numPredict int) int {
	if strings.TrimSpace(targetModel) != "" && strings.EqualFold(strings.TrimSpace(targetModel), strings.TrimSpace(mainModel)) && contextWindow > 0 {
		return contextWindow
	}
	return StableNumCtxFor(promptChars, numPredict, NumCtxCap(contextWindow))
}
