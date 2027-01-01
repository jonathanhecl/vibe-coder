package agent

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/logger"
)

// retryAction is the explicit next move chosen by the unified retry policy.
// Keeping the decision in one place avoids each layer (chatOnce, run, runner)
// inventing its own retry count and stacking three retry budgets.
type retryAction int

const (
	retryStop retryAction = iota
	retrySame
	retryTransient
	retryBusy
	retryCompact
	retryDisableThinking
	retryResetThinking
)

// TurnRetryAction is the exported action a completed turn error maps to for
// the interactive runner. Automatic retries already happen inside Agent; the
// runner only decides whether an exhausted empty reply may ask the user to
// retry manually.
type TurnRetryAction string

const (
	TurnRetryStop    TurnRetryAction = "stop"
	TurnRetryAskUser TurnRetryAction = "ask_user"
)

// ClassifyTurnRetry is the runner-facing half of the single retry policy.
func ClassifyTurnRetry(err error) TurnRetryAction {
	if IsEmptyAssistantResponseErr(err) {
		return TurnRetryAskUser
	}
	return TurnRetryStop
}

const (
	// maxEmptyReplyRetries bounds empty replies inside chatOnce. One retry is
	// enough to apply a reminder (and disable thinking for a reasoning-only
	// reply); stacking more retries across layers was the old bug.
	maxEmptyReplyRetries = 1
)

// retryState is the per-chat-request retry budget. Every retry class has its
// own explicit counter, so a transient HTTP failure cannot consume the empty
// reply budget and a busy wait cannot burn quick retries.
type retryState struct {
	transientUsed       int
	thinkingLoopRetries int
	emptyRetries        int
	overflowCompacted   bool
	busyRetries         int
	autoPulled          bool
}

func newRetryState() *retryState { return &retryState{} }

type retryDecision struct {
	action          retryAction
	fatal           error
	reminder        string
	disableThinking bool
	delay           time.Duration
}

// decideChatRetry classifies one failed model attempt or empty reply. Only
// explicitly recoverable failures are retried: non-retryable 4xx and generic
// stream errors stop immediately instead of sleeping through MaxRetries.
func (a *Agent) decideChatRetry(err error, st *retryState) retryDecision {
	if st == nil {
		st = newRetryState()
	}
	if err == nil {
		err = emptyAssistantResponseErr()
	}
	stop := func(fatal error) retryDecision {
		if fatal == nil {
			fatal = err
		}
		return retryDecision{action: retryStop, fatal: fatal}
	}

	if IsThinkingTimeoutNoDecisionErr(err) {
		return stop(err)
	}
	if errors.Is(err, ErrThinkingLoopRepeated) || errors.Is(err, ErrThinkingLoopDetected) {
		st.thinkingLoopRetries++
		if st.thinkingLoopRetries >= maxThinkingLoopRetries {
			return stop(&ThinkingLoopLimitError{Retries: st.thinkingLoopRetries})
		}
		d := retryDecision{action: retryResetThinking, delay: 500 * time.Millisecond}
		if errors.Is(err, ErrThinkingLoopRepeated) {
			d.reminder = "Your reasoning kept restating the same idea in different words. Stop looping: choose one concrete next step, answer in plain text, or call one tool now."
		}
		return d
	}
	if isContextOverflowError(err) {
		if st.overflowCompacted {
			return stop(contextOverflowFatalErr(a.cfg, err))
		}
		st.overflowCompacted = true
		return retryDecision{action: retryCompact}
	}
	if isNonRetryableChatError(err) {
		return stop(err)
	}
	if isModelBusyError(err) {
		st.busyRetries++
		return retryDecision{action: retryBusy, delay: a.busyRetryDelay(st.busyRetries)}
	}
	if IsEmptyAssistantResponseErr(err) {
		if st.emptyRetries >= maxEmptyReplyRetries {
			return stop(err)
		}
		st.emptyRetries++
		if strings.Contains(strings.ToLower(err.Error()), "only emitted thinking") {
			return retryDecision{
				action:          retryDisableThinking,
				disableThinking: true,
				delay:           time.Second,
				reminder:        "The previous attempt spent its output on reasoning and gave no visible answer. Stop internal deliberation and reply now with a short plain-text answer or one tool call.",
			}
		}
		return retryDecision{
			action:   retrySame,
			delay:    time.Second,
			reminder: "The previous attempt returned no visible answer and no tool call. Reply with a short plain-text answer, or call one tool.",
		}
	}
	if isConnectionError(err) || isRetryableChatFailure(err) {
		if st.transientUsed < MaxRetries {
			st.transientUsed++
			return retryDecision{action: retryTransient, delay: time.Duration(st.transientUsed) * time.Second}
		}
		return stop(err)
	}
	return stop(err)
}

// isRetryableChatFailure recognizes explicit transient transport/provider
// failures. A generic stream error ("stream failed", malformed stream line)
// is intentionally NOT retried: repeating it just delays the real error.
func isRetryableChatFailure(err error) bool {
	if err == nil || isNonRetryableChatError(err) || isContextOverflowError(err) || isModelBusyError(err) {
		return false
	}
	if isConnectionError(err) {
		return true
	}
	if m := chatStatusRe.FindStringSubmatch(err.Error()); m != nil {
		code, convErr := strconv.Atoi(m[1])
		if convErr != nil {
			return false
		}
		if code == 408 || code == 429 || code >= 500 {
			return true
		}
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"stream stalled", "timeout", "deadline exceeded", "unexpected eof",
		"connection reset", "broken pipe", "temporarily unavailable",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func (a *Agent) compactAfterOverflow(ctx context.Context) {
	a.ui.ShowToolResult("RECOVERY", "context window exceeded; compacting the conversation and retrying", false, nil)
	var gen uint64
	if a.sess != nil {
		gen = a.sess.Generation()
	}
	if cerr := a.CompactNow(ctx); cerr == nil && a.sess != nil && a.sess.Generation() != gen {
		return
	}
	// Compaction is unavailable (no sidecar, model error) or was a no-op. One
	// retry still earns its keep: the overflow calibrated the token estimate
	// from the provider's own count, so the rebuilt request is smaller.
	logger.Infof("context overflow: compaction unavailable, retrying with the calibrated estimate")
}

func waitRetryDelay(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
