package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/logger"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// toolOutcome reports what happened to a tool call so the run loop can decide
// whether the turn continues. A refusal from the user is not the end of the
// run: only Cancel stops the agent and hands control back to the prompt.
type toolOutcome int

const (
	// toolRan means the tool executed and its result is in the session.
	toolRan toolOutcome = iota
	// toolBlocked means agent policy (plan or review mode) kept the tool from
	// running before the user was ever asked.
	toolBlocked
	// toolDenied means the user refused this one action. The refusal is
	// recorded for the model, which must adapt and keep working without it.
	toolDenied
	// toolCancelled means the user chose Cancel: abort the run now.
	toolCancelled
)

func (o toolOutcome) ran() bool { return o == toolRan }

func (a *Agent) executeTool(ctx context.Context, tool tools.Tool, toolName string, toolParams map[string]any, mode toolExecutionMode) (tools.Result, toolOutcome, error) {
	return a.executeToolWithLock(ctx, tool, toolName, toolParams, mode, false)
}

func (a *Agent) executeToolWithLock(ctx context.Context, tool tools.Tool, toolName string, toolParams map[string]any, mode toolExecutionMode, lockDelegated bool) (tools.Result, toolOutcome, error) {
	if err := ctx.Err(); err != nil {
		return tools.Result{}, toolBlocked, err
	}
	locked := false
	lock := func() {
		if lockDelegated && !locked {
			a.delegatedMu.Lock()
			locked = true
		}
	}
	unlock := func() {
		if lockDelegated && locked {
			locked = false
			a.delegatedMu.Unlock()
		}
	}
	lock()
	defer unlock()
	toolName = tool.Name()
	logger.Infof("Tool execution request: tool=%s, params=%+v", toolName, toolParams)
	// A truncated JSON argument string (e.g. a 30KB Write cut by num_predict)
	// arrives here as __parse_error/__raw_arguments instead of silently
	// becoming {}. Fail fast BEFORE permissions, plan-mode blocks and
	// checkpoints: the user must not be prompted for a call that can never
	// run, and the raw head tells the model what actually broke.
	if rawErr, ok := toolParams[tools.ParseErrorKey].(string); ok && strings.TrimSpace(rawErr) != "" {
		raw, _ := toolParams[tools.RawArgsKey].(string)
		if !a.tryRepairToolParams(ctx, tool, toolParams, raw, rawErr) {
			note, hint := a.truncationNote(len(raw))
			msg := fmt.Sprintf("tool arguments are not valid JSON: %s%s\nraw arguments (%d bytes): %s", strings.TrimSpace(rawErr), note, len(raw), tools.TruncateRawArgs(raw))
			if hint == "" {
				hint = "The previous tool call had malformed JSON arguments (likely truncated output). Retry with smaller arguments or split the work; for large files write in chunks with append=true."
			}
			result := tools.Result{Output: msg, IsError: true, HintsForModel: hint}
			a.paths.RememberToolResult(toolName, toolParams, result.Output, true)
			if toolName != "TodoWrite" {
				a.ui.ShowToolResult(toolName, result.Output, true, toolParams)
			}
			if !mode.skipSessionRecord {
				a.recordToolObservation(ctx, toolName, result.Output, result.HintsForModel, mode.structured)
			}
			return result, toolRan, nil
		}
	}
	tools.NormalizeToolParams(toolName, toolParams)
	a.rescuePathParam(ctx, toolName, toolParams)
	if blockMsg := a.toolModeBlock(tool, toolParams); blockMsg != "" {
		logger.Errorf("%s", blockMsg)
		a.ui.ShowToolResult(toolName, blockMsg, true, toolParams)
		if !mode.skipSessionRecord {
			if mode.structured {
				a.sess.AddToolResult(toolName, blockMsg)
			} else {
				a.sess.AddSystemNote(blockMsg)
			}
		}
		return tools.Result{Output: blockMsg, IsError: true}, toolBlocked, nil
	}
	// While a mission is active the run is unattended: auto-approve Ask/Network
	// tools so it never blocks on a prompt. Dangerous commands are still denied.
	if a.perm != nil {
		a.perm.SetUnattended(a.MissionActive())
	}
	if !a.perm.Check(toolName, toolParams, a.ui) {
		deny := permissionDeniedNote(a.perm)
		outcome := toolDenied
		if a.perm.WasCancelled() {
			// Cancel is the only choice that aborts the run: the user asked for
			// the agent to stop, not to work around a single refusal.
			outcome = toolCancelled
		} else if !strings.Contains(deny, permissions.DenialGuidance) {
			// The refusal must tell the model the task is still open, otherwise
			// local models retry the same call until the iteration cap. Reasons
			// that already carry the guidance (the timeout note) are left alone.
			deny += "\n" + permissions.DenialGuidance
		}
		logger.Errorf("Tool %s execution denied by permissions (outcome=%d)", toolName, outcome)
		if mode.showPermissionDeniedResult {
			a.ui.ShowToolResult(toolName, deny, true, toolParams)
		}
		if !mode.skipSessionRecord {
			if mode.structured {
				a.sess.AddToolResult(toolName, deny)
			} else {
				a.sess.AddSystemNote(deny)
			}
		}
		if outcome == toolCancelled && mode.endAssistantOnCancel {
			a.ui.EndAssistant(a.turnUsage())
		}
		return tools.Result{Output: deny, IsError: true}, outcome, nil
	}

	var baseline editBaseline
	if toolName == "Write" || toolName == "Edit" {
		// Snapshot the file for the edit counter before it changes; the
		// checkpoint below snapshots its own copy for undo.
		baseline = newEditBaseline(asString(toolParams["file_path"]))
		// Create a checkpoint before mutating files so failed edits can be
		// inspected or rolled back by the user outside the agent loop.
		// The snapshot covers only the edited file; the working tree stays put.
		// Checkpointing is best effort: an edit outside the repository, a path
		// the snapshot refuses, or an unreadable file must never abort the run
		// and cut the assistant mid-task.
		logger.Infof("Creating checkpoint pre-edit")
		if err := a.cp.Create("pre-edit", asString(toolParams["file_path"])); err != nil {
			logger.Errorf("Skipping checkpoint for %s: %v", toolName, err)
		}
	}

	logger.Infof("Calling Tool Execute: tool=%s", toolName)
	a.noteToolExecuted()
	// Open the card before the work, not after: the "running…" line is the
	// only sign of life while a slow command runs, and printing it once the
	// tool already returned left the terminal silent for as long as the tool
	// took (a Bash timeout meant two minutes of nothing after the footer, which
	// reads exactly like a hang). TodoWrite renders its own checklist instead.
	showCard := toolName != "TodoWrite"
	if showCard {
		a.ui.ShowToolCall(toolName, toolParams)
	}
	var result tools.Result
	cacheHit := false
	if !mode.skipSessionRecord && toolName == "Read" {
		if msg, hit := a.checkRedundantRead(toolParams); hit {
			a.noteRedundantRead()
			result = tools.Result{Output: msg}
			cacheHit = true
		}
	}
	if !cacheHit {
		execParams := toolParams
		if !mode.skipSessionRecord && toolName == "TodoWrite" && a.isChecklistPaused() {
			// Starting a checklist during a new turn replaces the paused list
			// instead of merging with and resurrecting unfinished items from an
			// earlier turn.
			copied := make(map[string]any, len(toolParams)+1)
			for k, v := range toolParams {
				copied[k] = v
			}
			if merge, _ := copied["merge"].(bool); merge {
				logger.Infof("TodoWrite: coercing merge=false while previous checklist is paused")
			}
			copied["merge"] = false
			execParams = copied
		}
		// Release delegatedMu across slow non-checkpointed tool executions
		// (such as Bash or delegated calls) so concurrent workers only
		// serialize permission prompts and shared agent state.
		releaseAroundExec := lockDelegated && toolName != "Write" && toolName != "Edit"
		if releaseAroundExec {
			unlock()
		}
		result = tool.Execute(tools.WithExecutor(ctx, a.executeDelegatedTool), execParams)
		if releaseAroundExec {
			lock()
		}
	}
	if result.IsError && !strings.Contains(result.Output, "attempted args") {
		if summary := tools.AttemptedArgsSummary(toolParams); summary != "" {
			result.Output += "\n" + summary
		}
	}
	editAdded, editRemoved := 0, 0
	if toolName == "Write" || toolName == "Edit" {
		var checkpointErr error
		if result.IsError {
			checkpointErr = a.cp.Discard()
		} else {
			checkpointErr = a.cp.Complete()
		}
		if checkpointErr != nil {
			// The file was already written or the edit was already reported;
			// failing the run now would only hide that outcome from the user.
			logger.Errorf("Failed to finish file checkpoint for %s: %v", toolName, checkpointErr)
			if err := a.cp.Discard(); err != nil {
				logger.Errorf("Failed to discard unfinished checkpoint for %s: %v", toolName, err)
			}
		}
		if !result.IsError {
			// Count the change only after the tool succeeded: a rejected or
			// failed edit never touched the file.
			editAdded, editRemoved = baseline.report(a.ui)
		}
	}
	logger.Infof("Tool %s Execute completed. is_error=%t, output_len=%d", toolName, result.IsError, len(result.Output))
	if result.IsError {
		logger.Errorf("Tool %s execution returned error output: %q", toolName, result.Output)
		a.mu.RLock()
		decider := a.decider
		a.mu.RUnlock()
		if diag, ok := a.classifyToolFailure(ctx, decider, toolName, result.Output); ok {
			logger.Infof("Tool %s failure classified by the decision model: %s", toolName, diag)
			if result.HintsForModel != "" {
				result.HintsForModel += "\n"
			}
			result.HintsForModel += fmt.Sprintf("[Failure Diagnosis: %s]", diag)
		}
	}
	if result.Diff != "" {
		if toolParams == nil {
			toolParams = map[string]any{}
		}
		// Diff is for the human UI only; storing it in params keeps the render
		// path simple without sending the diff back to the model.
		toolParams["_diff"] = result.Diff
	}
	a.paths.RememberToolResult(toolName, toolParams, result.Output, result.IsError)
	if showCard {
		a.ui.ShowToolResult(toolName, result.Output, result.IsError, toolParams)
	}
	a.maybeShowTodos(toolName)
	if !mode.skipSessionRecord && !result.IsError && toolName == "TodoWrite" {
		a.setChecklistPaused(false)
	}
	if !mode.skipSessionRecord {
		obsOutput := result.Output
		if !result.IsError {
			if note := fileEditCompletionNote(toolName, toolParams); note != "" {
				if editAdded > 0 || editRemoved > 0 {
					note = strings.TrimSuffix(note, ".") + fmt.Sprintf(" (+%d -%d).", editAdded, editRemoved)
				}
				if strings.TrimSpace(obsOutput) == "" {
					obsOutput = note
				} else {
					obsOutput = strings.TrimRight(obsOutput, "\n") + "\n" + note
				}
			}
		}
		a.recordToolObservation(ctx, toolName, obsOutput, result.HintsForModel, mode.structured)
		a.vmemIngestToolResult(ctx, toolName, toolParams, result.Output, result.IsError)
		if toolName == "Read" && !result.IsError && !cacheHit {
			a.rememberReadResult(toolParams, result.Output, a.sess.MessageCount()-1)
		}
	}

	queueOrRun := func(fn func()) {
		if mode.auxiliaryNotes != nil {
			*mode.auxiliaryNotes = append(*mode.auxiliaryNotes, fn)
		} else {
			fn()
		}
	}

	// A successful SessionNotes upsert changes durable state: persist it right
	// away so notes survive even outside a mission. Sub-agents never see this
	// tool (it is not in their allow-list), so this is parent-only. A failed
	// save warns via the deferred-notes path so the runtime note never lands
	// between the role:"tool" results of a native batch.
	if !mode.skipSessionRecord && !result.IsError && toolName == "SessionNotes" &&
		strings.EqualFold(strings.TrimSpace(asString(toolParams["action"])), "upsert") {
		if warn := a.persistSessionNotes(toolParams); warn != "" {
			queueOrRun(func() {
				a.sess.AddSystemNote(warn)
			})
		}
	}

	if !result.IsError && (toolName == "Write" || toolName == "Edit") {
		a.invalidateAfterEdit(ctx, asString(toolParams["file_path"]))
		if w := a.getWatcher(); w != nil {
			w.RefreshSnapshot()
		}
		if !a.InPlanMode() {
			edited := asString(toolParams["file_path"])
			// Diagnostics first: a language server answers in milliseconds, and a
			// fresh error is a verdict the test suite cannot improve on, so it
			// skips the suite for this edit instead of paying a minute for the
			// same answer.
			postCheck := func() {
				if !a.observeEditDiagnostics(ctx, edited, mode.skipSessionRecord) {
					approve := func(args []string) bool {
						quoted := make([]string, len(args))
						for i, arg := range args {
							quoted[i] = fmt.Sprintf("%q", arg)
						}
						return a.perm.Check("Bash", map[string]any{"command": strings.Join(quoted, " "), "workdir": a.cfg.Cwd}, a.ui)
					}
					if auto, failed := a.autoTest.RunAfterEdit(ctx, edited, approve); strings.TrimSpace(auto) != "" {
						a.ui.ShowToolResult("AUTO-TEST", auto, failed, nil)
						if !mode.skipSessionRecord {
							a.recordToolObservation(ctx, "AUTO-TEST", auto, "", false)
						}
					}
				}
			}
			queueOrRun(postCheck)
		}
	}
	callSig, outputSig := toolCallSignature(toolName, toolParams), toolOutputSignature(result)
	inspection, concrete := a.classifyForProgress(tool, toolParams)
	if !mode.skipSessionRecord && a.MissionActive() {
		observeMissionTool(ctx, toolName, toolParams, result, callSig, outputSig, inspection, concrete)
	}
	if _, loop := a.guards.noProgress.observe(callSig, outputSig); loop {
		return result, toolRan, fmt.Errorf("%w: %s produced identical output %d times in a row", ErrNoProgress, toolName, noProgressLimit)
	}
	// A read-only call is evidence when it inspects something new: a file range
	// the turn has not covered, a pattern it has not run, a query it has not
	// made. Distinct evidence resets the streak; re-reading covered evidence
	// feeds it. A result the wire already elided is never "already seen": the
	// model re-fetches it because it must, not because it loops.
	newEvidence := false
	verdict, note := "", ""
	if inspection && !concrete && !result.IsError {
		if strings.EqualFold(toolName, "Bash") {
			// Varying a read-only command is the classic inspection-only stall
			// this guard exists for, so commands never count as evidence.
			verdict = inspectionVerdictCommand
		} else {
			newEvidence, verdict, note = a.noteInspection(toolName, toolParams, result.Output, cacheHit, !mode.skipSessionRecord)
		}
	}
	if concrete && !result.IsError {
		// The artifact changed: a read that was redundant before the edit may be
		// necessary now.
		a.clearInspectionEvidence()
		if !mode.skipSessionRecord {
			a.noteConcreteAction()
		}
	}
	step := a.guards.inspection.observe(inspection, concrete, !result.IsError, newEvidence)
	if inspection && !result.IsError && !mode.skipSessionRecord {
		a.countInspection(verdict)
		a.recordInspection(toolName, toolParams, verdict, note, step)
	}
	if step.Stop {
		// A hard inspection stop is the strongest anti-loop signal: keep an
		// anonymized account of what the run looked like before it stopped, and
		// show it so it can be copied out of the chat.
		reportPath, reportBody := a.writeAnomalyReport("inspection-stop",
			fmt.Sprintf("%d repetitive read-only calls in a row without a state-changing action (%d distinct inspections this turn)", step.Streak, step.Distinct))
		if !mode.skipSessionRecord {
			a.ui.ShowToolResult("RECOVERY", anomalyRecoveryMessage(
				"inspection stop: the same evidence kept being inspected", reportPath, reportBody), false, nil)
		}
		return result, toolRan, fmt.Errorf("%w: %d repetitive read-only inspections completed without a state-changing action", ErrInspectionLoop, step.Streak)
	}
	if step.Nudge == inspectionRepeatNudge && !mode.skipSessionRecord {
		queueOrRun(func() {
			reportPath, reportBody := a.writeAnomalyReport("inspection-nudge",
				fmt.Sprintf("%d repetitive read-only calls in a row (%d distinct inspections this turn; nudge at %d, stop at %d)", step.Streak, step.Distinct, inspectionNudgeAt, inspectionLimit))
			a.ui.ShowToolResult("RECOVERY", anomalyRecoveryMessage(
				"inspection streak reached; asking the model to act on the evidence", reportPath, reportBody), false, nil)
			a.sess.AddRuntimeReminder(inspectionNudgeMessage)
		})
	}
	return result, toolRan, nil
}

// classifyForProgress separates reads that cannot finish a task from actions
// that change the artifact, leaving bookkeeping neutral. Every EffectRead
// counts as inspection (local files and external research alike): neither one
// modifies the working tree, so alternating them is still an inspection-only
// run. Read-only SubAgent/ParallelAgents runs also count as inspection.
// Only writes, mutating executions, write-enabled delegation, and AskUser
// count as concrete. TodoWrite and SessionNotes are neutral so a
// read-note-read loop cannot evade the guard. Plan and review modes are fully
// neutral because inspection is their intended work.
func (a *Agent) classifyForProgress(tool tools.Tool, params map[string]any) (inspection, concrete bool) {
	if a.InPlanMode() || a.InReviewMode() {
		return false, false
	}
	if tool.Name() == "Bash" {
		if permissions.IsSafeReadOnlyCommand(asString(params["command"]), a.cfg.Cwd) {
			return true, false
		}
		return false, true
	}
	switch tools.EffectOf(tool) {
	case tools.EffectRead:
		return true, false
	case tools.EffectWrite:
		return false, true
	case tools.EffectExecute:
		return false, true
	case tools.EffectState:
		// Asking the user is the sanctioned escape hatch from ambiguity:
		// treat it as a concrete attempt to move forward, not a stall.
		if tool.Name() == "AskUserQuestion" {
			return false, true
		}
		return false, false
	case tools.EffectDelegate:
		if delegateAllowsWrites(tool.Name(), params) {
			return false, true
		}
		return true, false
	default:
		return false, false
	}
}

func delegateAllowsWrites(toolName string, params map[string]any) bool {
	if toolName == "SubAgent" {
		allow, _ := params["allow_writes"].(bool)
		return allow
	}
	if toolName == "ParallelAgents" {
		tasks, ok := params["tasks"].([]any)
		if !ok {
			return false
		}
		for _, item := range tasks {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if allow, _ := m["allow_writes"].(bool); allow {
				return true
			}
		}
		return false
	}
	if toolName == "Swarm" {
		tasks, ok := params["tasks"].([]any)
		if !ok {
			return false
		}
		for _, item := range tasks {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(asString(m["role"])))
			if role == "author" || role == "verifier" || role == "writer" || role == "coder" || role == "editor" || role == "tester" {
				return true
			}
		}
		return false
	}
	return false
}

// isLocalInspection reports whether a call counts toward the inspection-only
// streak. It stays as a narrow helper for tests and callers that only need
// the read side of classifyForProgress.
func (a *Agent) isLocalInspection(tool tools.Tool, params map[string]any) bool {
	inspection, _ := a.classifyForProgress(tool, params)
	return inspection
}

func (a *Agent) rescuePathParam(ctx context.Context, toolName string, params map[string]any) {
	key := pathParamKeyForTool(toolName)
	if key == "" {
		return
	}
	raw, ok := params[key].(string)
	if toolName == "DescribeImage" && (!ok || strings.TrimSpace(raw) == "" || strings.Contains(raw, pastedImagePlaceholder)) {
		if img := a.newestImage(); img != "" {
			params[key] = img
			return
		}
	}
	if !ok || strings.TrimSpace(raw) == "" {
		return
	}
	if (toolName == "DescribeImage" || toolName == "Read") && isPastedImageName(raw) {
		// The model is chasing a pasted image by name. The newest attached
		// image is what the user means; older names are stale history.
		if img := a.newestImage(); img != "" {
			if img != raw {
				params[key] = img
				a.ui.ShowToolResult(toolName, fmt.Sprintf("using the newest pasted image instead of %q", raw), false, nil)
			}
			return
		}
	}
	if abs, rescued, ok := a.paths.Resolve(raw); ok {
		if abs != raw {
			params[key] = abs
			if rescued {
				a.ui.ShowToolResult(toolName, fmt.Sprintf("rescued path %q → %s", raw, abs), false, nil)
			}
		}
		return
	}
	// A DescribeImage call on a path that resolves to nothing almost always
	// means "the image the user just sent"; look at that one.
	if toolName == "DescribeImage" {
		if img := a.newestImage(); img != "" {
			params[key] = img
			a.ui.ShowToolResult(toolName, fmt.Sprintf("using the newest pasted image instead of %q", raw), false, nil)
			return
		}
	}
	// A Write target usually does not exist yet, so Resolve declines it; still
	// anchor a relative path to the working directory instead of rejecting it
	// outright (models routinely write "report.md" or "src/new.go").
	if toolName == "Write" {
		if abs, rescued := a.paths.ResolveTarget(raw); abs != "" {
			params[key] = abs
			if rescued {
				a.ui.ShowToolResult(toolName, fmt.Sprintf("rescued path %q → %s", raw, abs), false, nil)
			}
			return
		}
	}
	// Resolve declined: try sidecar disambiguation across remembered
	// candidates. This only kicks in when there are 2+ matches under the
	// same basename, which is exactly the case where the deterministic
	// rescuer is blind on purpose.
	a.mu.RLock()
	side := a.side
	decider := a.decider
	goal := a.work.currentGoal
	a.mu.RUnlock()

	cands := a.paths.Candidates(raw)
	if len(cands) < 2 {
		return
	}
	hint := fmt.Sprintf("model wrote %q while user goal was: %s", raw, goal)

	if decider != nil && decider.Enabled() {
		a.ui.StartWaiting(fmt.Sprintf("disambiguating %q via %s…",
			raw, shortModelName(a.cfg.DecisionModel)))
		chosen, ok, err := decider.DisambiguatePath(ctx, hint, cands)
		a.ui.StopWaiting()
		if err == nil && ok && chosen != "" {
			params[key] = chosen
			a.ui.ShowToolResult(toolName, fmt.Sprintf("decision model disambiguated %q → %s", raw, chosen), false, nil)
			return
		}
	}

	if side == nil || !side.Enabled() {
		return
	}
	// Same rationale as recordToolObservation: sidecar calls are slow
	// enough on cold-start that an unannounced 5–20s pause feels like a
	// hang. A short waiting label tells the user a small model is being
	// queried and why.
	a.ui.StartWaiting(fmt.Sprintf("disambiguating %q via %s…",
		raw, shortModelName(a.cfg.SidecarTargetModel())))
	chosen, ok, err := side.DisambiguatePath(ctx, hint, cands)
	a.ui.StopWaiting()
	if err != nil || !ok {
		return
	}
	params[key] = chosen
	a.ui.ShowToolResult(toolName, fmt.Sprintf("sidecar disambiguated %q → %s", raw, chosen), false, nil)
}
func (a *Agent) maybeShowTodos(toolName string) {
	if toolName != "TodoWrite" {
		return
	}
	tw := a.todoWriteTool()
	if tw == nil {
		return
	}
	snap := tw.Store().Snapshot()
	if len(snap) == 0 {
		return
	}
	items := make([]tui.TodoItem, 0, len(snap))
	for _, it := range snap {
		if !isMeaningfulTodoContent(it.Content) {
			continue
		}
		items = append(items, tui.TodoItem{
			ID:      it.ID,
			Content: it.Content,
			Status:  it.Status,
		})
	}
	if len(items) == 0 {
		return
	}
	a.ui.ShowTodos(items)
}
func fileEditCompletionNote(toolName string, params map[string]any) string {
	if toolName != "Write" && toolName != "Edit" {
		return ""
	}
	path := strings.TrimSpace(asString(params["file_path"]))
	if path == "" {
		return ""
	}
	verb := "updated"
	if toolName == "Write" {
		verb = "written"
	}
	return fmt.Sprintf("File %s: %s.", verb, path)
}

// A single tool output is worth a sidecar round-trip only when it would eat
// more than half of the transcript's remaining room. Anchoring on the free
// room instead of a fixed byte count makes the rule proportional to the model
// and to how full the conversation already is: with plenty of room a 20 KiB
// dump is harmless, and as the window fills the bar drops on its own until
// compaction (85% of the window) takes over. The pool's byte threshold stays
// as the fallback for a model whose window is unknown.
const (
	// condenseSharePercent is how much of the transcript room still free one
	// output may take before it is worth a sidecar round trip. Three quarters is
	// deliberately permissive: a 20 KB WebFetch is ~5k tokens, and with a real
	// 64k window that is a fraction of what is left, so condensing it just costs
	// latency and loses detail.
	condenseSharePercent = 75
	// minCondenseTokens stops a nearly full transcript from spending a
	// round-trip on trivial output: below ~2 KiB the summary costs more in
	// latency than it saves in context.
	minCondenseTokens = 512
)

// Superseded by condenseSharePercent, kept unused pending removal: this was the
// old step-pressure gate, a fixed percentage of the whole transcript budget.
const (
	condensePressurePercent = 70
	alwaysCondenseBytes     = 24 * 1024
)

// condenseLimitTokens reports how many calibrated tokens one tool output may
// take before it is worth condensing, and whether the model's window is known.
// The limit is half of the transcript's remaining room, floored at
// minCondenseTokens so a full transcript never summarises trivial output.
func (a *Agent) condenseLimitTokens() (int, bool) {
	if a == nil || a.sess == nil || a.cfg == nil || a.cfg.ContextWindow <= 0 {
		return 0, false
	}
	budget := a.computeBudget(a.buildSystemPrompt())
	if budget.Transcript <= 0 {
		return 0, false
	}
	free := budget.Transcript
	if hist := a.sess.MessagesReadOnly(); len(hist) > 0 {
		masked, _ := maskToolResults(hist, a.maskBeforeForState(hist, a.sess.Generation(), budget.Transcript))
		free -= a.calibratedTranscriptCost(masked)
	}
	limit := free * condenseSharePercent / 100
	if limit < minCondenseTokens {
		limit = minCondenseTokens
	}
	return limit, true
}

func (a *Agent) transcriptNearLimit() bool {
	if a == nil || a.sess == nil || a.cfg == nil || a.cfg.ContextWindow <= 0 {
		return false
	}
	budget := a.computeBudget(a.buildSystemPrompt())
	if budget.Transcript <= 0 {
		return false
	}
	hist := a.sess.MessagesReadOnly()
	if len(hist) == 0 {
		return false
	}
	gen := a.sess.Generation()
	masked, _ := maskToolResults(hist, a.maskBeforeForState(hist, gen, budget.Transcript))
	cost := a.calibratedTranscriptCost(masked)
	return cost*100 >= budget.Transcript*condensePressurePercent
}

func (a *Agent) recordToolObservation(ctx context.Context, toolName, output, hintsForModel string, structured bool) {
	a.mu.RLock()
	side := a.side
	a.mu.RUnlock()
	obs := output
	if hintsForModel != "" {
		obs = output + "\n\n[assistant-hints]\n" + hintsForModel + "\n[/assistant-hints]"
	}
	record := func(name, output string) {
		if structured {
			a.sess.AddToolResult(name, output)
			return
		}
		a.sess.AddToolObservation(name, output)
	}
	// Condense only when the output would eat more than half of the transcript
	// room still free; with plenty of room the raw output is kept. When the
	// model's window is unknown, fall back to the pool's byte threshold.
	shouldCondense := false
	minBytes := 0
	// Read, ReadMany, SessionNotes, and AskUserQuestion stay verbatim: Read resumes
	// by line number, ReadMany gathers specific files the model asked for,
	// SessionNotes are already concise memory, and AskUserQuestion carries the
	// user's confirmed choices — condensing them loses exact evidence or decisions.
	if side != nil && side.Enabled() && toolName != "Read" && toolName != "ReadMany" && toolName != "SessionNotes" && toolName != "AskUserQuestion" && toolName != "ContextSearch" && toolName != "ContextExpand" {
		if limit, ok := a.condenseLimitTokens(); ok {
			tokens := a.calibrateTokens(session.EstimateTokens(obs))
			shouldCondense = tokens > limit
			logger.Debugf("condense gate: tool=%s tokens=%d limit=%d condense=%t", toolName, tokens, limit, shouldCondense)
		} else {
			minBytes = side.Threshold()
			shouldCondense = len(obs) >= minBytes
		}
	}
	if shouldCondense {
		label := fmt.Sprintf("condensing %s output via %s…",
			toolName, shortModelName(a.cfg.SidecarTargetModel()))
		a.ui.StartWaiting(label)
		summary, used, _ := side.SummariseToolOutputAt(ctx, toolName, obs, minBytes)
		a.ui.StopWaiting()
		if used && summary != "" {
			record(toolName, summary)
			a.ui.ShowToolResult(toolName,
				fmt.Sprintf("sidecar condensed %d bytes → summary stored in context", len(obs)),
				false, nil)
			return
		}
	}
	record(toolName, obs)
}

const maxConstrainedRepairBytes = 8192

// truncationNote explains a tool-argument parse failure the provider caused by
// cutting the reply, and returns the retry hint that goes with it. Both are
// empty when the turn ended normally: then the arguments really were
// malformed. The note never claims a cause it cannot see.
func (a *Agent) truncationNote(rawBytes int) (note, hint string) {
	if a == nil {
		return "", ""
	}
	if a.wire.lastStop.truncated() {
		limit := "the provider's output limit"
		if a.cfg != nil && a.cfg.MaxTokens > 0 {
			limit = fmt.Sprintf("the max_tokens budget (%d)", a.cfg.MaxTokens)
		}
		return fmt.Sprintf("\nthe reply was cut at %s in the middle of this call, so %d bytes of arguments arrived and the JSON never closed: this is truncation, not a malformed call", limit, rawBytes),
			"The previous tool call was truncated at the output limit, not malformed. Retry it split into smaller calls: for a large file write, use several Write calls with append=true, or build the file with a Bash heredoc in chunks."
	}
	if a.wire.lastStop.Interrupted {
		return fmt.Sprintf("\nthe response stream ended before the provider finished this call (%d bytes of arguments arrived): the connection was cut, so the JSON never closed", rawBytes),
			"The previous tool call was cut by an interrupted response stream, not malformed. Repeat the same call; if it keeps happening, check the provider connection."
	}
	return "", ""
}

// tryRepairToolParams attempts a one-shot schema-constrained repair via
// Format / response_format json_schema when a small tool-call JSON payload
// arrived malformed. Oversized payloads (e.g. truncated 30KB Writes) are
// skipped so they fail fast with chunking advice.
func (a *Agent) tryRepairToolParams(ctx context.Context, tool tools.Tool, toolParams map[string]any, rawArgs, parseErr string) bool {
	cli := a.getClient()
	if a == nil || cli == nil || a.cfg == nil || tool == nil || ctx.Err() != nil {
		return false
	}
	if strings.TrimSpace(a.cfg.Model) == "" || strings.TrimSpace(rawArgs) == "" || len(rawArgs) > maxConstrainedRepairBytes {
		return false
	}
	schemaParams := tool.Schema().Function.Parameters
	if len(schemaParams) == 0 {
		return false
	}
	schemaBytes, err := json.Marshal(schemaParams)
	if err != nil {
		return false
	}

	const systemPrompt = "You are a JSON repair engine for tool calls. Return ONLY a single valid JSON object conforming to the tool's parameter schema. Do not wrap in markdown or add prose."
	userPrompt := fmt.Sprintf(
		"Tool: %s\nDescription: %s\nParameter schema:\n%s\n\nParse error: %s\nMalformed arguments:\n%s\n\nReturn only a valid JSON object matching the schema.",
		tool.Name(),
		strings.TrimSpace(tool.Description()),
		string(schemaBytes),
		strings.TrimSpace(parseErr),
		rawArgs,
	)

	numPredict := a.cfg.MaxTokens
	if numPredict < 1024 {
		numPredict = 1024
	}
	if numPredict > 4096 {
		numPredict = 4096
	}
	// Repair runs on the main model: keep the exact main-chat num_ctx so
	// Ollama does not reload the runner and discard its KV cache mid-turn.
	numCtx := a.cfg.ContextWindow
	if numCtx <= 0 {
		numCtx = llm.StableNumCtxFor(len(systemPrompt)+len(userPrompt), numPredict, llm.NumCtxCap(a.cfg.ContextWindow))
	}

	repairCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	a.ui.StartWaiting(fmt.Sprintf("repairing %s arguments with schema…", tool.Name()))
	resp, err := cli.ChatSync(repairCtx, llm.ChatRequest{
		Model: a.cfg.Model,
		Messages: []llm.Message{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userPrompt},
		},
		Think: llm.ThinkOff(),
		Format: &llm.ResponseFormat{
			Name:   tool.Name() + "_arguments",
			Schema: schemaParams,
		},
		KeepAlive: a.cfg.KeepAliveFor(config.RoleMain),
		Options: llm.ChatOptions{
			NumCtx:      numCtx,
			NumPredict:  numPredict,
			Temperature: 0,
		},
	})
	a.ui.StopWaiting()
	if err != nil {
		logger.Infof("Constrained schema repair failed for %s: %v", tool.Name(), err)
		return false
	}

	repaired, err := llm.ParseToolArguments(resp.Content)
	if err != nil || len(repaired) == 0 {
		logger.Infof("Constrained schema repair returned invalid JSON for %s: %v", tool.Name(), err)
		return false
	}
	for _, reqKey := range schemaRequiredKeys(schemaParams) {
		val, exists := repaired[reqKey]
		if !exists || val == nil {
			logger.Infof("Constrained schema repair missing required field %q for %s", reqKey, tool.Name())
			return false
		}
	}

	delete(toolParams, tools.ParseErrorKey)
	delete(toolParams, tools.RawArgsKey)
	for k, v := range repaired {
		toolParams[k] = v
	}
	logger.Infof("Constrained schema repair succeeded for tool=%s", tool.Name())
	return true
}

func schemaRequiredKeys(schema map[string]any) []string {
	switch req := schema["required"].(type) {
	case []string:
		return req
	case []any:
		out := make([]string, 0, len(req))
		for _, item := range req {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}
