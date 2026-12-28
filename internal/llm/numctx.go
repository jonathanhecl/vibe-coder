package llm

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
