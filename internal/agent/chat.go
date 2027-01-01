package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/logger"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

// isConnectionError reports whether err means the remote model endpoint is
// unreachable or refused the connection at the transport level. It excludes
// user cancellations and our own request timeouts so those stay fatal.
func isConnectionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		switch {
		case errors.Is(e, syscall.ECONNREFUSED),
			errors.Is(e, syscall.ETIMEDOUT),
			errors.Is(e, syscall.EHOSTUNREACH),
			errors.Is(e, syscall.ENETUNREACH),
			errors.Is(e, syscall.ECONNRESET):
			return true
		}
		msg := strings.ToLower(e.Error())
		if strings.Contains(msg, "connection refused") ||
			strings.Contains(msg, "no such host") ||
			strings.Contains(msg, "i/o timeout") ||
			strings.Contains(msg, "broken pipe") ||
			strings.Contains(msg, "network is unreachable") ||
			(strings.Contains(msg, "dial") && strings.Contains(msg, "connect:")) {
			return true
		}
	}
	return false
}

func (a *Agent) chatOnce(rootCtx context.Context) (string, []ToolCall, error) {
	var lastErr error
	thinkingLoopRetries := 0
	notedEmptyReply := false
	overflowCompacted := false
	busyRetries := 0
	forceThinkOff := false

	for {
		for attempt := 0; attempt <= MaxRetries; attempt++ {
			ctx, cancel := context.WithTimeout(rootCtx, a.cfg.EffectiveChatTimeout())
			systemPrompt := a.buildSystemPrompt()
			messages, wstats := a.buildOllamaMessages(ctx, systemPrompt)
			if wstats.PromptTooLarge != "" {
				cancel()
				return "", nil, fmt.Errorf("%w: %s", ErrContextOverflow, wstats.PromptTooLarge)
			}
			// Usage belongs to the request that produced it; clear it so a
			// failed attempt never records the previous turn's counters.
			a.wire.lastUsage = nil
			if thinkingLoopRetries > 0 {
				a.ui.StartWaiting(fmt.Sprintf("restarting thinking after loop (attempt %d/%d)…", thinkingLoopRetries+1, maxThinkingLoopRetries))
			} else {
				a.ui.StartWaiting(fmt.Sprintf("waiting for %s…", shortModelName(a.cfg.Model)))
			}
			chatStart := time.Now()
			a.pauseVMemWorker()
			cli := a.getClient()
			think := llm.ResolveThinkSetting(a.cfg.OllamaThinkLevel, a.cfg.OllamaNoThink, a.cfg.ThinkingKnown, a.cfg.ThinkingSupported)
			if forceThinkOff {
				think = llm.ThinkOff()
			}
			stream, err := cli.Chat(ctx, llm.ChatRequest{
				Model:     a.cfg.Model,
				Messages:  messages,
				Stream:    true,
				Think:     think,
				Tools:     a.nativeChatTools(),
				KeepAlive: a.cfg.KeepAliveFor(config.RoleMain),
				Options: llm.ChatOptions{
					NumCtx:      a.cfg.ContextWindow,
					NumPredict:  a.cfg.MaxTokens,
					Temperature: a.cfg.Temperature,
				},
			})
			if err != nil {
				a.resumeVMemWorker()
				a.ui.StopWaiting()
				cancel()
				a.recordChatAttempt(systemPrompt, wstats, chatStart, 0, err)
				a.observeOverflowCalibration(err, systemPrompt, wstats)
				if isCancelledByUser(rootCtx, err) {
					return cancelledReply, nil, nil
				}
				if strings.Contains(strings.ToLower(err.Error()), "model not found") {
					if pulled := a.tryAutoPullModel(rootCtx); pulled {
						attempt--
						continue
					}
				}
				if fatal, retry := a.classifyChatError(rootCtx, &overflowCompacted, err); fatal != nil {
					return "", nil, fatal
				} else if retry {
					attempt--
					continue
				}
				lastErr = err
			} else if reply, toolCalls, err := a.streamAssistantResponse(rootCtx, cancel, stream); err != nil {
				a.resumeVMemWorker()
				a.recordChatAttempt(systemPrompt, wstats, chatStart, len(toolCalls), err)
				a.observeOverflowCalibration(err, systemPrompt, wstats)
				if errors.Is(err, ErrThinkingLoopRepeated) {
					cancel()
					thinkingLoopRetries++
					if thinkingLoopRetries < maxThinkingLoopRetries {
						a.sess.AddRuntimeReminder("Your reasoning kept restating the same idea in different words. Stop looping: choose one concrete next step, answer in plain text, or call one tool now.")
						lastErr = err
						break
					}
					return "", nil, &ThinkingLoopLimitError{Retries: thinkingLoopRetries}
				}
				if errors.Is(err, ErrThinkingLoopDetected) {
					cancel()
					thinkingLoopRetries++
					if thinkingLoopRetries < maxThinkingLoopRetries {
						lastErr = err
						// Re-send the operation so thinking restarts from scratch
						break
					}
					return "", nil, &ThinkingLoopLimitError{Retries: thinkingLoopRetries}
				}
				if errors.Is(err, ErrThinkingTimeoutNoDecision) {
					cancel()
					return "", nil, err
				}
				if fatal, retry := a.classifyChatError(rootCtx, &overflowCompacted, err); fatal != nil {
					cancel()
					return "", nil, fatal
				} else if retry {
					cancel()
					attempt--
					continue
				}
				lastErr = err
			} else {
				a.resumeVMemWorker()
				a.recordChatAttempt(systemPrompt, wstats, chatStart, len(toolCalls), nil)
				if reply != "" || len(toolCalls) > 0 {
					// A native-only turn (tool calls with blank visible text)
					// is a valid tool turn, not an empty response.
					cancel()
					return reply, toolCalls, nil
				}
			}
			cancel()
			if isModelBusyError(lastErr) {
				// A busy model needs a pause of tens of seconds, not three
				// rapid retries a second apart; hand it to the outer busy wait.
				break
			}
			if attempt < MaxRetries {
				// Empty assistant replies only get 1 retry inside chatOnce so
				// outer recovery does not stack 3x3 rounds on a wedged turn.
				if lastErr == nil && attempt >= 1 {
					break
				}
				// A model that just answered with nothing receives an identical
				// request on retry, which asks the same question twice. The
				// reminder changes the prompt and names what was missing, so the
				// retry has a real chance. Connection and timeout errors are
				// already retried with backoff at the HTTP layer.
				if !notedEmptyReply && (lastErr == nil || IsEmptyAssistantResponseErr(lastErr)) {
					notedEmptyReply = true
					if lastErr != nil && strings.Contains(strings.ToLower(lastErr.Error()), "only emitted thinking") {
						forceThinkOff = true
						a.sess.AddRuntimeReminder("The previous attempt spent its output on reasoning and gave no visible answer. Stop internal deliberation and reply now with a short plain-text answer or one tool call.")
					} else {
						a.sess.AddRuntimeReminder("The previous attempt returned no visible answer and no tool call. Reply with a short plain-text answer, or call one tool.")
					}
				}
				select {
				case <-rootCtx.Done():
					return "", nil, rootCtx.Err()
				case <-time.After(time.Duration(1+attempt) * time.Second):
				}
			}
		}

		if isConnectionError(lastErr) && a.side != nil && a.side.Enabled() && !a.cfg.SidecarUsesMain() {
			if reply, toolCalls, err := a.trySidecarAsMain(rootCtx); err == nil {
				if reply != "" || len(toolCalls) > 0 {
					return reply, toolCalls, nil
				}
				lastErr = fmt.Errorf("main model %s unreachable; sidecar returned empty response", shortModelName(a.cfg.Model))
			} else {
				lastErr = fmt.Errorf("main model %s unreachable (%v); sidecar fallback failed: %w", shortModelName(a.cfg.Model), lastErr, err)
			}
		}

		if thinkingLoopRetries > 0 && thinkingLoopRetries < maxThinkingLoopRetries &&
			(errors.Is(lastErr, ErrThinkingLoopDetected) || errors.Is(lastErr, ErrThinkingLoopRepeated)) {
			select {
			case <-rootCtx.Done():
				return "", nil, rootCtx.Err()
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}
		if isModelBusyError(lastErr) {
			busyRetries++
			delay := a.busyRetryDelay(busyRetries)
			logger.Infof("model busy; waiting %s before retry %d: %v", delay, busyRetries, lastErr)
			a.ui.ShowToolResult("RECOVERY", fmt.Sprintf(
				"model is busy/unavailable — retrying in %ds (retry %d; ESC twice or Ctrl+C cancels)",
				busyDelaySeconds(delay), busyRetries), false, nil)
			if !a.waitBusyRetry(rootCtx, delay) {
				if rootCtx.Err() != nil {
					return cancelledReply, nil, nil
				}
				return "", nil, lastErr
			}
			lastErr = nil
			continue
		}
		break
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("empty assistant response")
	}
	return "", nil, lastErr
}

// busyRetryDelay returns the pause before the next retry of a busy model: 30
// seconds for the first retry and one minute for the following ones.
func (a *Agent) busyRetryDelay(attempt int) time.Duration {
	if attempt <= 1 {
		if a.busyRetryFirst > 0 {
			return a.busyRetryFirst
		}
		return defaultBusyRetryFirstDelay
	}
	if a.busyRetryNext > 0 {
		return a.busyRetryNext
	}
	return defaultBusyRetryNextDelay
}

func busyDelaySeconds(delay time.Duration) int {
	secs := int((delay + time.Second - 1) / time.Second)
	if secs < 1 {
		return 1
	}
	return secs
}

// waitBusyRetry pauses before re-asking a model that reported it is busy. It
// keeps the waiting indicator alive and reports false when the turn context is
// cancelled while waiting, so ESC/Ctrl+C still stop the retry loop at once.
func (a *Agent) waitBusyRetry(ctx context.Context, delay time.Duration) bool {
	a.ui.StartWaiting("waiting for model to be free…")
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		a.ui.StopWaiting()
		return false
	case <-timer.C:
		return true
	}
}

// trySidecarAsMain sends the current turn to the sidecar model as a temporary
// substitute when the main model endpoint is unreachable. It reuses the same
// system prompt and transcript, but disables tools and explicit thinking so a
// small sidecar is more likely to answer. On success the reply is returned as
// if it came from the main model; the next turn will try the main model again.
func (a *Agent) trySidecarAsMain(rootCtx context.Context) (string, []ToolCall, error) {
	sideClient := a.side.ChatClient()
	if sideClient == nil {
		return "", nil, errors.New("sidecar client not available")
	}

	ctx, cancel := context.WithTimeout(rootCtx, a.cfg.EffectiveChatTimeout())
	systemPrompt := a.buildSystemPrompt()
	messages, wstats := a.buildOllamaMessages(ctx, systemPrompt)
	if wstats.PromptTooLarge != "" {
		cancel()
		return "", nil, fmt.Errorf("%w: %s", ErrContextOverflow, wstats.PromptTooLarge)
	}
	// Usage belongs to the sidecar request; clear it so a failed sidecar
	// attempt never records the previous turn's counters.
	a.wire.lastUsage = nil
	a.ui.StartWaiting(fmt.Sprintf("%s unreachable; using sidecar %s…", shortModelName(a.cfg.Model), shortModelName(a.cfg.SidecarTargetModel())))
	chatStart := time.Now()
	a.pauseVMemWorker()
	stream, err := sideClient.Chat(ctx, llm.ChatRequest{
		Model:     a.cfg.SidecarTargetModel(),
		Messages:  messages,
		Stream:    true,
		Think:     llm.ResolveThinkSetting(a.cfg.OllamaThinkLevel, a.cfg.OllamaNoThink, false, false),
		Tools:     nil,
		KeepAlive: a.cfg.KeepAliveFor(config.RoleSidecar),
		Options: llm.ChatOptions{
			NumCtx:      a.cfg.ContextWindow,
			NumPredict:  a.cfg.MaxTokens,
			Temperature: a.cfg.Temperature,
		},
	})
	if err != nil {
		a.resumeVMemWorker()
		a.ui.StopWaiting()
		cancel()
		a.recordChatAttempt(systemPrompt, wstats, chatStart, 0, err)
		return "", nil, err
	}
	reply, toolCalls, err := a.streamAssistantResponse(rootCtx, cancel, stream)
	a.resumeVMemWorker()
	a.recordChatAttempt(systemPrompt, wstats, chatStart, len(toolCalls), err)
	return reply, toolCalls, err
}

// nativeChatTools converts the registry schemas to Ollama function
// declarations. It returns nil when the model is known-unsupported so no
// doomed 400 round trip is attempted; unknown models get tools
// optimistically (the client falls back per session on a 400 tool error).
// Native turns persist structured history (assistant tool_calls + role
// "tool" results); the XML fallback keeps envelope-based text so models
// without native function calling keep working.
func (a *Agent) nativeChatTools() []llm.ChatTool {
	if a.cfg != nil && a.cfg.ToolsKnown && !a.cfg.ToolsSupported {
		return nil
	}
	if cli := a.getClient(); a.cfg != nil && cli != nil {
		if u, ok := cli.(llm.ToolSupportChecker); ok && u.ToolsUnsupported(a.cfg.Model) {
			return nil
		}
	}
	if a.reg == nil {
		return nil
	}
	schemas := a.reg.Schemas()
	if len(schemas) == 0 {
		return nil
	}
	planMode := a.InPlanMode()
	reviewMode := a.InReviewMode()
	offline := a.isOffline()
	out := make([]llm.ChatTool, 0, len(schemas))
	for _, s := range schemas {
		name := strings.TrimSpace(s.Function.Name)
		if name == "" {
			continue
		}
		if t := a.reg.Get(name); !tools.IsAllowedInMode(t, planMode, reviewMode, offline) {
			continue
		}
		out = append(out, llm.ChatTool{
			Type: "function",
			Function: llm.ChatToolFunction{
				Name:        name,
				Description: s.Function.Description,
				Parameters:  s.Function.Parameters,
			},
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// nativeCallsToToolCalls maps Ollama function invocations onto the agent's
// internal ToolCall shape (nil arguments become an empty params map).
func nativeCallsToToolCalls(calls []llm.MessageToolCall) []ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]ToolCall, 0, len(calls))
	for _, c := range calls {
		name := strings.TrimSpace(c.Function.Name)
		if name == "" {
			continue
		}
		params := map[string]any{}
		for k, v := range c.Function.Arguments {
			params[k] = v
		}
		out = append(out, ToolCall{Name: name, Params: params})
	}
	return out
}

// nativeCallNames renders tool names for transcript notes and logs.
func nativeCallNames(calls []ToolCall) string {
	names := make([]string, 0, len(calls))
	for _, c := range calls {
		names = append(names, c.Name)
	}
	return strings.Join(names, ", ")
}

// streamIdleProgressInterval controls how often a silent stream re-shows the
// waiting spinner. The spinner stops once the first tokens arrive, so a model
// that goes quiet mid-turn would otherwise look frozen with no elapsed time
// advancing. Re-showing it proves the agent is still waiting.
var streamIdleProgressInterval = 20 * time.Second

func (a *Agent) streamAssistantResponse(rootCtx context.Context, cancel context.CancelFunc, stream <-chan llm.Chunk) (string, []ToolCall, error) {
	var buf []byte
	var toolCalls []llm.MessageToolCall
	var thinkingBuf strings.Builder
	thinkingSeen := false
	thinkingActive := false
	inBandThinking := false
	var thinkingTimer *time.Timer
	lastShown := 0 // bytes of assistant text already streamed to the terminal (hides tool XML)
	// Each stream is a fresh reply: the previous turn's stop reason must not
	// label this turn's tool calls.
	a.wire.lastStop = turnStop{}

	stopThinkingTimer := func() {
		if thinkingTimer != nil {
			if !thinkingTimer.Stop() {
				select {
				case <-thinkingTimer.C:
				default:
				}
			}
			thinkingTimer = nil
		}
	}
	defer stopThinkingTimer()

	startThinkingTimer := func() {
		if thinkingTimer != nil {
			return
		}
		if a.decider != nil && a.decider.Enabled() {
			thinkingTimer = time.NewTimer(thinkingCheckInterval)
		} else {
			thinkingTimer = time.NewTimer(thinkingNoDecisionTimeout)
		}
	}

	endThinking := func() {
		if thinkingSeen {
			a.ui.EndThinking()
			thinkingSeen = false
		}
		if thinkingActive {
			thinkingActive = false
			stopThinkingTimer()
		}
	}
	finishAssistant := func() {
		a.ui.StopWaiting()
		endThinking()
		cancel()
		a.ui.EndAssistant(a.turnUsage())
	}
	flushTailAfterTool := func(full string) {
		tail := assistantTextAfterFirstClosedTool(full)
		for strings.HasPrefix(strings.ToLower(tail), pipeInvokePrefix) {
			tail = assistantTextAfterFirstClosedTool(tail)
		}
		if next := indexFold(tail, pipeInvokePrefix); next >= 0 {
			tail = tail[:next]
		}
		if next := indexFold(tail, "<|tool_call"); next >= 0 {
			tail = tail[:next]
		}
		if strings.TrimSpace(tail) != "" {
			a.ui.StreamAssistant(tail)
		}
	}
	flushUnprinted := func(full string) {
		rel := toolEnvelopeByteIndex(full)
		var textToPrint string
		if rel >= 0 {
			if rel > lastShown {
				textToPrint = full[lastShown:rel]
			}
		} else {
			if idx, ok := HasPotentialToolStart(full); ok {
				if idx > lastShown {
					textToPrint = full[lastShown:idx]
				}
			} else if len(full) > lastShown {
				textToPrint = full[lastShown:]
			}
		}
		if strings.TrimSpace(textToPrint) != "" {
			a.ui.StreamAssistant(textToPrint)
		}
	}

	waitingLabel := fmt.Sprintf("waiting for %s.", shortModelName(a.cfg.Model))
	idle := time.NewTimer(streamIdleProgressInterval)
	defer idle.Stop()
	resetIdle := func() {
		if !idle.Stop() {
			select {
			case <-idle.C:
			default:
			}
		}
		idle.Reset(streamIdleProgressInterval)
	}
	for {
		var timerChan <-chan time.Time
		if thinkingTimer != nil {
			timerChan = thinkingTimer.C
		}

		select {
		case <-timerChan:
			if thinkingActive {
				if a.decider != nil && a.decider.Enabled() {
					lastParas := extractLastParagraphs(thinkingBuf.String(), thinkingParagraphCount)
					checkCtx, checkCancel := context.WithTimeout(rootCtx, 30*time.Second)
					isLoop, err := a.decider.CheckThinkingLoop(checkCtx, lastParas)
					checkCancel()
					if err == nil && isLoop {
						finishAssistant()
						return "", nil, ErrThinkingLoopDetected
					}
					// Decision model missed it (or failed): fall back to the
					// deterministic paraphrase detector before waiting another interval.
					if thinkingRepetitionDetected(thinkingBuf.String()) {
						finishAssistant()
						return "", nil, ErrThinkingLoopRepeated
					}
					// Not a loop or decision check failure: continue thinking and check again after interval
					thinkingTimer.Reset(thinkingCheckInterval)
				} else {
					// 15 minutes of continuous thinking exceeded without the decision model: cancel operation without retries
					finishAssistant()
					return "", nil, ErrThinkingTimeoutNoDecision
				}
			}
		case <-idle.C:
			// Silence mid-turn: re-show the spinner with its elapsed
			// counter so the wait is visibly alive. Skipped while a
			// thinking panel is open to avoid garbling its line.
			if !thinkingSeen {
				a.ui.StartWaiting(waitingLabel)
			}
			idle.Reset(streamIdleProgressInterval)
		case chunk, ok := <-stream:
			if !ok {
				a.ui.StopWaiting()
				endThinking()
				if len(buf) == 0 && len(toolCalls) == 0 {
					cancel()
					a.ui.EndAssistant(a.turnUsage())
					return "", nil, nil
				}
				full := string(buf)
				flushUnprinted(full)
				flushTailAfterTool(full)
				cancel()
				a.ui.EndAssistant(a.turnUsage())
				return full, nativeCallsToToolCalls(toolCalls), nil
			}
			resetIdle()
			if chunk.Err != nil {
				if isCancelledByUser(rootCtx, chunk.Err) {
					finishAssistant()
					return cancelledReply, nil, nil
				}
				a.ui.StopWaiting()
				endThinking()
				a.ui.EndAssistant(a.turnUsage())
				return "", nil, chunk.Err
			}
			// Tool calls may arrive split across chunks (or repeated in the final
			// one): accumulate them instead of keeping only the last chunk.
			toolCalls = llm.MergeToolCalls(toolCalls, chunk.ToolCalls)
			if chunk.Usage != nil {
				a.wire.lastUsage = chunk.Usage
			}
			if chunk.StopReason != "" {
				a.wire.lastStop.Reason = chunk.StopReason
			}
			if chunk.Interrupted {
				a.wire.lastStop.Interrupted = true
			}
			if chunk.Thinking != "" {
				thinkingSeen = true
				thinkingBuf.WriteString(chunk.Thinking)
				if !thinkingActive {
					thinkingActive = true
					startThinkingTimer()
				}
				a.ui.StreamThinking(chunk.Thinking)
				if !(a.decider != nil && a.decider.Enabled()) && thinkingRepetitionDetected(thinkingBuf.String()) {
					finishAssistant()
					return "", nil, ErrThinkingLoopRepeated
				}
			}
			if chunk.Delta != "" {
				if inBandThinking {
					closeIdx := -1
					for _, tag := range []string{"</think>", "</thinking>"} {
						if idx := strings.Index(strings.ToLower(chunk.Delta), tag); idx >= 0 {
							if closeIdx < 0 || idx < closeIdx {
								closeIdx = idx + len(tag)
							}
						}
					}
					if closeIdx >= 0 {
						thinkingBuf.WriteString(chunk.Delta[:closeIdx])
						inBandThinking = false
						endThinking()
						a.ui.StopWaiting()
						buf = append(buf, chunk.Delta[closeIdx:]...)
					} else {
						thinkingBuf.WriteString(chunk.Delta)
					}
				} else {
					openIdx := -1
					for _, tag := range []string{"<think>", "<thinking>"} {
						if idx := strings.Index(strings.ToLower(chunk.Delta), tag); idx >= 0 {
							if openIdx < 0 || idx < openIdx {
								openIdx = idx
							}
						}
					}
					if openIdx >= 0 && !strings.Contains(strings.ToLower(chunk.Delta[openIdx:]), "</think>") && !strings.Contains(strings.ToLower(chunk.Delta[openIdx:]), "</thinking>") {
						inBandThinking = true
						if !thinkingActive {
							thinkingActive = true
							startThinkingTimer()
						}
						thinkingBuf.WriteString(chunk.Delta[openIdx:])
						buf = append(buf, chunk.Delta[:openIdx]...)
					} else {
						endThinking()
						a.ui.StopWaiting()
						buf = append(buf, chunk.Delta...)
					}
				}

				// Tool XML is parsed after the stream completes. Until then, show
				// only the natural-language prefix so users do not see raw envelopes.
				rel := toolEnvelopeByteIndex(string(buf))
				end := len(buf)
				if rel >= 0 {
					end = rel
				} else {
					if idx, ok := HasPotentialToolStart(string(buf)); ok {
						end = idx
					}
				}
				if end > lastShown {
					segment := string(buf[lastShown:end])
					if strings.TrimSpace(segment) != "" {
						a.ui.StreamAssistant(segment)
						lastShown = end
					}
					// Whitespace-only deltas (common when a model streams one
					// character at a time) must not advance lastShown: dropping
					// them here would permanently delete the spaces and newlines
					// that separate words and lines, collapsing the answer. They
					// ride along with the next non-whitespace segment instead.
				}
			}
			if chunk.Done {
				full := string(buf)
				if a.wire.lastStop.truncated() {
					logger.Infof("chat reply truncated at the output limit (stop_reason=%q): a tool call in it may be incomplete", a.wire.lastStop.Reason)
				} else if a.wire.lastStop.Interrupted {
					logger.Errorf("chat reply interrupted before the provider finished: content and tool calls may be incomplete")
				}
				flushUnprinted(full)
				flushTailAfterTool(full)
				finishAssistant()
				native := nativeCallsToToolCalls(toolCalls)
				// Native thinking often arrives only in chunk.Thinking; delta can be empty.
				// A native-only tool turn is valid work, not an empty response.
				// Treat that as retryable instead of ending the run with no visible work.
				if strings.TrimSpace(full) == "" && len(native) == 0 {
					return "", nil, fmt.Errorf("empty assistant response (no assistant text or tool call; model may have only emitted thinking)")
				}
				return full, native, nil
			}
		}
	}
}

func (a *Agent) tryAutoPullModel(ctx context.Context) bool {
	allow := a.perm.Check("Bash", map[string]any{
		"command": "ollama pull " + a.cfg.Model,
	}, a.ui)
	if !allow {
		return false
	}
	short := shortModelName(a.cfg.Model)
	a.ui.StartWaiting("pulling " + short + "…")
	defer a.ui.StopWaiting()
	cli := a.getClient()
	pullErr := cli.Pull(ctx, a.cfg.Model, func(ev llm.PullEvent) {
		progress := ev.Status
		if ev.Total > 0 {
			progress = fmt.Sprintf("%s (%d/%d)", ev.Status, ev.Completed, ev.Total)
		}
		a.ui.StartWaiting("pulling " + short + " — " + progress)
	})
	return pullErr == nil
}
