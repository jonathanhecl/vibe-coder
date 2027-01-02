package agent

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/logger"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/vision"
)

// promptBudgetFor is the room the prompt may occupy: the window minus the
// completion reserve and the same 5% safety margin computeBudget uses.
func promptBudgetFor(budget contextBudget) int {
	if budget.Window <= 0 {
		return 0
	}
	return budget.Window - budget.OutputReserve - budget.Window*5/100
}

// wireCost prices the actual request, including the system prompt, native tool
// schema, images and the additive context appended after the transcript budget
// (RAG, recalled memory, runtime state) was computed.
func (a *Agent) wireCost(msgs []llm.Message) int {
	if len(msgs) == 0 {
		return 0
	}
	raw := session.EstimateTokens(msgs[0].Content) + a.toolSchemaTokens()
	for _, m := range msgs[1:] {
		raw += messageRawWireCost(m)
	}
	return a.calibrateTokens(raw)
}

// messageRawWireCost is the uncalibrated per-message cost; fitWireBudget sums
// it incrementally so trimming one message does not re-marshal every tool call
// in the transcript on each of up to 64 iterations.
func messageRawWireCost(m llm.Message) int {
	return session.MessageTokenCost(m.Content) +
		session.ToolCallsCost(m.ToolCalls) +
		imagePayloadTokens(m.Images)
}

// imagePayloadTokens prices attached image data. Vision models count image
// tokens, not base64 characters, so the planning constant is the floor; the
// char-based fallback covers a provider that serializes the payload as text or
// an image large enough to matter on its own.
func imagePayloadTokens(images []string) int {
	total := 0
	for _, payload := range images {
		n := len(payload) / 16
		if n < vision.EstimatedTokensPerImage {
			n = vision.EstimatedTokensPerImage
		}
		total += n
	}
	return total
}

// fitWireBudget is the last line of defence before a request reaches the
// provider. computeBudget sizes the transcript before additive context and
// images are added, and windowStartForBudget always keeps the newest message
// even when that message alone is larger than the window (a pasted document,
// a huge tool result). This pass prices the real wire and cuts the excess:
// images first, then the largest message's middle, then oversized native tool
// arguments. It never mutates the session, only the outgoing copy.
// wireFitLimit is how far over the strict prompt budget the fit may stop. The
// budget already keeps a 5% safety margin, so estimator rounding at the edge
// is not worth truncating another message (and a tiny overage must not turn
// into a terminal pre-flight error).
func wireFitLimit(maxPrompt int) int {
	tolerance := maxPrompt / 10
	if tolerance > 1024 {
		tolerance = 1024
	}
	if tolerance < 256 {
		tolerance = 256
	}
	return maxPrompt + tolerance
}

func (a *Agent) fitWireBudget(out []llm.Message, budget contextBudget, stats *windowStats) []llm.Message {
	maxPrompt := promptBudgetFor(budget)
	if len(out) == 0 || maxPrompt <= 0 {
		return out
	}
	limit := wireFitLimit(maxPrompt)
	msgRaw := make([]int, len(out))
	msgRaw[0] = session.EstimateTokens(out[0].Content) + a.toolSchemaTokens()
	rawSum := msgRaw[0]
	for i := 1; i < len(out); i++ {
		msgRaw[i] = messageRawWireCost(out[i])
		rawSum += msgRaw[i]
	}
	total := a.calibrateTokens(rawSum)
	if total <= limit {
		return out
	}
	refreshMsg := func(idx int) {
		next := messageRawWireCost(out[idx])
		rawSum += next - msgRaw[idx]
		msgRaw[idx] = next
		total = a.calibrateTokens(rawSum)
	}

	systemCost := a.calibrateTokens(session.EstimateTokens(out[0].Content) + a.toolSchemaTokens())
	if systemCost >= limit {
		// The overage is not in the transcript, so trimming messages cannot fix
		// it. Leave the request alone: the system/schema estimate is heuristic
		// (a small test window or an unknown model can make it look worse than
		// the provider's real count), and the provider's own overflow error is
		// the honest signal. The log keeps the diagnosis available.
		logger.Errorf("context: system prompt and tool schema need %d tokens, prompt budget is %d; provider may reject the request", systemCost, maxPrompt)
		return out
	}

	for i := 0; i < 64 && total > limit; i++ {
		if idx := dropOneImage(out); idx >= 0 {
			stats.ImagesDropped++
			refreshMsg(idx)
			continue
		}
		idx := largestContentIndex(out)
		if idx < 0 {
			if tIdx := trimLargestToolCall(out); tIdx >= 0 {
				stats.ContentTrimmed++
				refreshMsg(tIdx)
				continue
			}
			break
		}
		// The estimator prices text at roughly four bytes per token, but the
		// calibrated total already includes the learned ratio. Convert the
		// excess back to bytes with that factor so a 3x tokenizer trims the
		// right amount instead of cutting the message down to nothing.
		factor := 1.0
		if a.sess != nil {
			factor = a.sess.CalibrationFactor()
			if factor < 1 {
				factor = 1
			}
		}
		removeBytes := int(float64(total-maxPrompt)*4/factor) + 256
		keep := len(out[idx].Content) - removeBytes
		if keep < 512 {
			keep = 512
		}
		next := truncateWireContent(out[idx].Content, keep)
		if next == out[idx].Content {
			if tIdx := trimLargestToolCall(out); tIdx >= 0 {
				stats.ContentTrimmed++
				refreshMsg(tIdx)
				continue
			}
			break
		}
		out[idx].Content = next
		stats.ContentTrimmed++
		refreshMsg(idx)
	}
	if total > limit {
		stats.PromptTooLarge = fmt.Sprintf(
			"the request still needs %d tokens after trimming messages, but the model context window is %d; start a new session with /new or reduce the pinned context",
			total, budget.Window)
	}
	return out
}

func largestContentIndex(msgs []llm.Message) int {
	idx := -1
	max := 0
	for i := 1; i < len(msgs); i++ {
		if len(msgs[i].Content) > max {
			max = len(msgs[i].Content)
			idx = i
		}
	}
	return idx
}

// dropOneImage removes the oldest attached image and leaves a note where it
// was: pixels are the most expensive per-request content.
func dropOneImage(msgs []llm.Message) int {
	for i := 1; i < len(msgs); i++ {
		if len(msgs[i].Images) == 0 {
			continue
		}
		msgs[i].Images = msgs[i].Images[:len(msgs[i].Images)-1]
		msgs[i].Content = strings.TrimRight(msgs[i].Content, "\n") + "\n(image omitted to fit the model context window)"
		return i
	}
	return -1
}

// trimLargestToolCall replaces the arguments of the biggest native tool call
// with a short note. A Write with a huge payload already executed; replaying
// its arguments is not worth overflowing the request.
func trimLargestToolCall(msgs []llm.Message) int {
	bestI, bestJ, bestCost := -1, -1, 0
	for i := 1; i < len(msgs); i++ {
		for j, call := range msgs[i].ToolCalls {
			cost := session.ToolCallsCost([]llm.MessageToolCall{call})
			if cost > bestCost {
				bestI, bestJ, bestCost = i, j, cost
			}
		}
	}
	if bestI < 0 || bestCost < 512 {
		return -1
	}
	msgs[bestI].ToolCalls[bestJ].Function.Arguments = map[string]any{
		"_trimmed": "arguments omitted to fit the model context window",
	}
	return bestI
}

// truncateWireContent keeps the beginning and the end of an oversized
// message. Tool results carry the headline at the top and the actual failure at
// the bottom; a pasted document carries the user's question at the bottom. The
// middle is what the note replaces.
func truncateWireContent(s string, keep int) string {
	if keep >= len(s) {
		return s
	}
	if keep < 512 {
		keep = 512
	}
	keep -= 128 // the note itself
	if keep < 512 {
		keep = 512
	}
	if keep >= len(s) {
		return s
	}
	head := keep * 3 / 5
	tail := keep - head
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	start := len(s) - tail
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	omitted := len(s) - head - (len(s) - start)
	return s[:head] +
		fmt.Sprintf("\n\n[... %d characters omitted to fit the model context window ...]\n\n", omitted) +
		s[start:]
}
