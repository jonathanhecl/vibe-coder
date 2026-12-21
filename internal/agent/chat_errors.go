package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/logger"
	"github.com/jonathanhecl/vibe-coder/internal/session"
)

// ErrContextOverflow marks a chat request that does not fit the model's
// context window even after the conversation was compacted. It is a terminal
// condition for the turn: retrying the same request can never succeed, so
// the run stops with advice instead of burning the retry budget.
var ErrContextOverflow = errors.New("context window exceeded")

// IsContextOverflowErr reports whether err is the terminal context-overflow
// stop.
func IsContextOverflowErr(err error) bool {
	return err != nil && errors.Is(err, ErrContextOverflow)
}

// contextOverflowNeedles are the provider error phrasings that mean the
// prompt did not fit the context window. Errors arrive as plain strings:
// Ollama's mapChatError returns "Context window exceeded" or "http %d: body",
// and the OpenAI-compatible client returns "openai chat failed (400 ...): body".
var contextOverflowNeedles = []string{
	"context window exceeded",
	"exceeds the context window",
	"request exceeds the context",
	"leaves no room to answer",
	"context length",
	"context_length_exceeded",
	"exceeds the available context size",
	"exceed_context_size",
	"maximum context length",
	"prompt is too long",
	"too many tokens",
}

// overflowPromptTokensRe extracts the provider's own prompt token count from an
// overflow message ("prompt (66173 tokens) leaves no room to answer in the
// context (65536)"). It is real tokenizer data, so it calibrates the harness
// estimate even when the provider never reports usage.
var overflowPromptTokensRe = regexp.MustCompile(`(?i)prompt \((\d+) tokens?\)`)

func overflowPromptTokens(err error) int {
	if err == nil {
		return 0
	}
	m := overflowPromptTokensRe.FindStringSubmatch(err.Error())
	if m == nil {
		return 0
	}
	n, convErr := strconv.Atoi(m[1])
	if convErr != nil || n <= 0 {
		return 0
	}
	return n
}

func isContextOverflowError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range contextOverflowNeedles {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// chatStatusRe extracts an HTTP status code from the error shapes the chat
// clients produce: "http 400: ..." (Ollama) and "failed (400 Bad Request): ..."
// (OpenAI-compatible).
var chatStatusRe = regexp.MustCompile(`(?i)(?:http |failed \()(4\d\d)\b`)

// modelBusyNeedles are provider error phrasings that mean the model is
// temporarily busy, overloaded or restarting rather than the request being
// wrong. They get an automatic long retry (chatOnce) because a busy provider
// usually recovers in tens of seconds.
var modelBusyNeedles = []string{
	"model is busy",
	"server is busy",
	"retry shortly",
	"try again shortly",
	"please retry",
	"try again later",
	"model is overloaded",
	"model overloaded",
	"currently overloaded",
	"model is unavailable",
	"model unavailable",
	"model is not available",
	"model not available",
	"no model available",
	"temporarily unavailable",
	"service unavailable",
	"is unavailable",
	"unavailable",
	"resource exhausted",
	"at capacity",
	"over capacity",
	"capacity reached",
}

// busyHTTPStatusRe matches transient server-side statuses that signal a busy
// or overloaded backend (503 Service Unavailable, 529 Overloaded).
var busyHTTPStatusRe = regexp.MustCompile(`(?i)(?:http |failed \()(503|529)\b`)

// isModelBusyError reports whether err means the provider is temporarily
// unable to serve the request because the model is busy, overloaded or
// unavailable (e.g. "Model is busy. Retry shortly." or "The model is
// unavailable."). Repeating the exact same request after a pause is the
// recovery, so chatOnce keeps the prompt and retries automatically instead of
// ending the turn with an error.
func isModelBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range modelBusyNeedles {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return busyHTTPStatusRe.MatchString(msg)
}

// isNonRetryableChatError reports whether err is a 4xx response that retrying
// cannot fix (bad request, auth, not found). 408 and 429 stay retryable:
// they are transient by definition. Context-overflow errors are handled
// separately and always return false here. A busy/overloaded message is
// retryable even if a provider wraps it in a 4xx status.
func isNonRetryableChatError(err error) bool {
	if err == nil || isContextOverflowError(err) || isModelBusyError(err) {
		return false
	}
	m := chatStatusRe.FindStringSubmatch(err.Error())
	if m == nil {
		return false
	}
	switch m[1] {
	case "408", "429":
		return false
	}
	return true
}

// contextOverflowFatalErr builds the terminal error for an overflow that
// compaction could not fix.
func contextOverflowFatalErr(cfg *config.Config, err error) error {
	window := 0
	if cfg != nil {
		window = cfg.ContextWindow
	}
	return fmt.Errorf("%w: the request does not fit the model context window (%d tokens) even after compacting the conversation; lower --max-tokens, raise --context-window, or start a fresh session with /new (%v)",
		ErrContextOverflow, window, err)
}

// observeOverflowCalibration folds the provider's real prompt token count into
// the session calibration. Without it, a local server that omits usage keeps the
// harness estimate wrong (a small-vocabulary tokenizer can count 1.5x more
// tokens than chars/4), and every long session ends in the same overflow.
func (a *Agent) observeOverflowCalibration(err error, systemPrompt string, stats windowStats) {
	if a == nil || a.sess == nil || !isContextOverflowError(err) {
		return
	}
	actual := overflowPromptTokens(err)
	if actual <= 0 {
		return
	}
	estimated := stats.TranscriptTokensEst + session.EstimateTokens(systemPrompt) + a.toolSchemaTokens()
	if estimated <= 0 {
		return
	}
	a.sess.ObservePromptUsage(estimated, actual)
	logger.Infof("context calibration: provider counted %d prompt tokens against an estimate of %d", actual, estimated)
}

// classifyChatError inspects a failed chat attempt. retry reports that the
// attempt should be re-run immediately after a successful mid-turn
// compaction; fatal is a non-nil terminal error. Anything else is an ordinary
// retryable failure the caller records as lastErr.
func (a *Agent) classifyChatError(rootCtx context.Context, overflowCompacted *bool, err error) (fatal error, retry bool) {
	if isContextOverflowError(err) {
		if *overflowCompacted {
			return contextOverflowFatalErr(a.cfg, err), false
		}
		*overflowCompacted = true
		a.ui.ShowToolResult("RECOVERY", "context window exceeded; compacting the conversation and retrying", false, nil)
		var gen uint64
		if a.sess != nil {
			gen = a.sess.Generation()
		}
		if cerr := a.CompactNow(rootCtx); cerr == nil && a.sess != nil && a.sess.Generation() != gen {
			return nil, true
		}
		// Compaction is unavailable (no sidecar, model error) or was a no-op.
		// One retry still earns its keep: the overflow calibrated the token
		// estimate from the provider's own count, so the rebuilt request is
		// smaller and can fit. A second overflow is fatal.
		logger.Infof("context overflow: compaction unavailable, retrying with the calibrated estimate")
		return nil, true
	}
	if isNonRetryableChatError(err) {
		return err, false
	}
	return nil, false
}
