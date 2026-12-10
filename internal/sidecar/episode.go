package sidecar

import (
	"context"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/ollama"
)

const episodeSummarySystem = "You summarize a coding-agent conversation episode into compact JSON. " +
	"Return ONLY valid JSON with exact keys: " +
	`{"title":"short title","summary":"2-4 dense sentences preserving file paths, symbols, errors, outcomes","decisions":["explicit decision"],"tags":["keyword"],"supersedes_topics":["short topic replaced by a new decision"]}. ` +
	"Do not wrap in markdown fences or add prose."

const episodeNumPredict = 512

// SummarizeEpisode condenses a raw transcript excerpt into compact JSON for
// the experimental paged context graph. Returns ("", nil) when the sidecar is
// disabled so callers can fall back cleanly to deterministic summarization.
func (p *Pool) SummarizeEpisode(ctx context.Context, transcript string) (string, error) {
	if !p.Enabled() {
		return "", nil
	}
	trimmed := strings.TrimSpace(transcript)
	if trimmed == "" {
		return "", nil
	}
	excerpt := clipExcerptToContextCap(trimmed, ollama.NumCtxCap(p.cfg.ContextWindow))
	if len(excerpt) > maxSummaryInputBytes {
		excerpt = excerpt[:maxSummaryInputBytes]
	}
	return p.chat(ctx, episodeSummarySystem, excerpt, episodeNumPredict)
}
