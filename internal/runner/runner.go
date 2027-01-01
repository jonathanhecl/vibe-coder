// Package runner orchestrates turn execution, empty-response retries,
// autonomous /goal mission loops, and auto-continue / step-cap wrap-up
// transitions independently of terminal wiring in cmd/vibe.
package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/agent"
	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/logger"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

const (
	// DefaultAutoContinueTurnCap bounds how many automatic turns one prompt
	// may run before returning control to the user.
	DefaultAutoContinueTurnCap = 20
	// DefaultAutoContinueIdleTurns is how many consecutive automatic turns may
	// run no tool and leave the checklist unchanged before pausing.
	DefaultAutoContinueIdleTurns = 2
	// DefaultAutoContinueStallStops is how many consecutive automatic turns may
	// hit an anti-loop guard before pausing.
	DefaultAutoContinueStallStops = 2
	// DefaultMaxExternalEmptyRetries bounds explicit user-approved retries
	// after Agent's automatic retry budget is exhausted.
	DefaultMaxExternalEmptyRetries = 2
	// AutoContinueInput is sent when continuing without a durable checkpoint.
	AutoContinueInput = "continue"

	capAutoContinueTurns = agent.CapContinuationTurns
)

// Hooks connects the headless runner to terminal I/O, TTY checks, and
// interrupt signal arming. Nil fields fall back to safe defaults.
type Hooks struct {
	Out          io.Writer
	Err          io.Writer
	IsTTY        func() bool
	ArmCancel    func(context.CancelFunc)
	DisarmCancel func()
	AskRetry     func(prompt string) (string, error)
}

// Runner drives user turns, autonomous missions, auto-continue loops, and
// empty-response retries for one agent/session pair.
type Runner struct {
	Cfg                     *config.Config
	Session                 *session.Session
	Agent                   *agent.Agent
	UI                      tui.UI
	Hooks                   Hooks
	AutoContinueTurnCap     int
	MaxExternalEmptyRetries int
}

// New builds a Runner with default output streams when omitted in hooks.
func New(cfg *config.Config, sess *session.Session, ag *agent.Agent, ui tui.UI, hooks Hooks) *Runner {
	return &Runner{
		Cfg:     cfg,
		Session: sess,
		Agent:   ag,
		UI:      ui,
		Hooks:   hooks,
	}
}

func (r *Runner) out() io.Writer {
	if r != nil && r.Hooks.Out != nil {
		return r.Hooks.Out
	}
	return os.Stdout
}

func (r *Runner) errOut() io.Writer {
	if r != nil && r.Hooks.Err != nil {
		return r.Hooks.Err
	}
	return os.Stderr
}

func (r *Runner) isTTY() bool {
	if r != nil && r.Hooks.IsTTY != nil {
		return r.Hooks.IsTTY()
	}
	return false
}

func (r *Runner) autoContinueTurnCap() int {
	if r != nil && r.AutoContinueTurnCap > 0 {
		return r.AutoContinueTurnCap
	}
	return DefaultAutoContinueTurnCap
}

func (r *Runner) maxEmptyRetries() int {
	if r != nil && r.MaxExternalEmptyRetries > 0 {
		return r.MaxExternalEmptyRetries
	}
	return DefaultMaxExternalEmptyRetries
}

func (r *Runner) armCancel(cancel context.CancelFunc) {
	if r != nil && r.Hooks.ArmCancel != nil {
		r.Hooks.ArmCancel(cancel)
	}
}

func (r *Runner) disarmCancel() {
	if r != nil && r.Hooks.DisarmCancel != nil {
		r.Hooks.DisarmCancel()
	}
}

func (r *Runner) askRetry(prompt string) (string, error) {
	if r != nil && r.Hooks.AskRetry != nil {
		return r.Hooks.AskRetry(prompt)
	}
	if r != nil && r.UI != nil {
		return r.UI.GetInput(prompt)
	}
	return "", fmt.Errorf("no interactive prompt available")
}

// IsStallStop reports whether err was emitted by an anti-loop guard.
func IsStallStop(err error) bool {
	return agent.IsNoProgressErr(err) ||
		agent.IsRepeatedReplyErr(err) ||
		agent.IsInspectionLoopErr(err) ||
		agent.IsThinkingLoopStopErr(err)
}

// AutoContinueStopReason names why a turn stop cannot be auto-continued.
// It returns "" for a normal completion with nothing left to resume.
func (r *Runner) AutoContinueStopReason(err error) string {
	ag := r.Agent
	if ag == nil {
		return "the agent is not available"
	}
	switch {
	case ag.InPlanMode() || ag.InReviewMode():
		return "plan and review modes are interactive"
	case ag.MissionSnapshot().Status == tools.MissionStatusBlocked:
		return "the goal is paused waiting for your input"
	case ag.StaleChecklist(time.Now()):
		return "the checklist needs review before it can continue"
	case ag.ChecklistPaused():
		return "an earlier checklist is paused; press Enter to resume it"
	case agent.IsTurnCancelledErr(err):
		return "the turn was cancelled"
	case err == nil && !ag.CanResume():
		return ""
	case err == nil:
		return "there is nothing resumable"
	default:
		return "the turn stopped on an error"
	}
}

// AutoContinueEligible reports whether a finished turn stopped in a state that
// an automatic continuation may pick up safely.
func (r *Runner) AutoContinueEligible(err error) bool {
	ag := r.Agent
	if ag == nil {
		return false
	}
	if ag.InPlanMode() || ag.InReviewMode() {
		return false
	}
	if m := ag.MissionSnapshot(); m.Status == tools.MissionStatusBlocked {
		return false
	}
	if ag.StaleChecklist(time.Now()) {
		return false
	}
	if ag.ChecklistPaused() {
		return false
	}
	switch {
	case err == nil:
		return ag.CanResume()
	case agent.IsIterationCapErr(err):
		return ag.CanResume() || ag.PendingTodoCount() > 0 || ag.ToolCallsThisTurn() > 0
	case IsStallStop(err):
		return ag.CanResume() || ag.PendingTodoCount() > 0
	default:
		return false
	}
}

// PrintTurnError writes an interruption or turn failure without printing the
// pending-work footer.
func (r *Runner) PrintTurnError(err error) {
	switch {
	case err == nil:
	case agent.IsTurnCancelledErr(err):
		st := tui.NewStyle(r.out())
		fmt.Fprintln(r.errOut(), st.Yellow("Turn cancelled — the session, the checklist and every tool result are intact."))
	default:
		fmt.Fprintf(r.errOut(), "error: %v\n", err)
	}
}

// ShowEditSummary prints the turn's edit summary when supported by the UI.
func (r *Runner) ShowEditSummary() {
	if r == nil || r.UI == nil {
		return
	}
	if s, ok := r.UI.(tui.EditSummary); ok {
		s.ShowEditSummary()
	}
}

// ReportPendingWork prints one line about unfinished checklist/mission state
// unless queued prompts are about to run automatically.
func (r *Runner) ReportPendingWork() {
	if r == nil || r.Agent == nil {
		return
	}
	if q, ok := r.UI.(interface{ QueuedPrompts() int }); ok && q.QueuedPrompts() > 0 {
		return
	}
	summary := r.Agent.PendingWorkSummary()
	if summary == "" {
		return
	}
	st := tui.NewStyle(r.out())
	fmt.Fprintf(r.out(), "%s %s\n", st.Yellow("⏳"), summary)
}

// FinishTurn reports a completed turn and executes any eligible auto-continue
// or step-cap wrap-up turns.
func (r *Runner) FinishTurn(rootCtx context.Context, err error) error {
	return r.FinishTurnWith(rootCtx, err, func(prompt string) error {
		if prompt != "" {
			return r.RunPrompt(rootCtx, prompt)
		}
		if r.Agent != nil && r.Agent.CanResume() {
			return r.RunContinuation(rootCtx)
		}
		return r.RunPrompt(rootCtx, AutoContinueInput)
	})
}

// FinishTurnWith is FinishTurn with the continuation executor injected for
// deterministic unit testing.
func (r *Runner) FinishTurnWith(rootCtx context.Context, err error, run func(prompt string) error) error {
	r.PrintTurnError(err)
	if r.Agent != nil {
		r.Agent.DrainQueuedCommands()
	}
	if agent.IsTurnCancelledErr(err) {
		if holder, ok := r.UI.(interface{ HoldQueuedPrompts() }); ok {
			holder.HoldQueuedPrompts()
		}
	}
	st := tui.NewStyle(r.out())
	eligible := r.AutoContinueEligible(err)
	autoOn := r.Cfg != nil && r.Cfg.AutoContinue
	capTurns := 0
	if agent.IsIterationCapErr(err) && eligible {
		capTurns = capAutoContinueTurns
	}
	if !eligible || (!autoOn && capTurns == 0) {
		if autoOn && !eligible && r.Agent != nil {
			if reason := r.AutoContinueStopReason(err); reason != "" {
				fmt.Fprintf(r.errOut(), "%s Auto-continue paused: %s.\n", st.Yellow("⏳"), reason)
			}
			logger.Infof("auto-continue stopped: err=%v canResume=%t pending=%d plan=%t review=%t stale=%t stopReason=%q",
				err, r.Agent.CanResume(), r.Agent.PendingTodoCount(), r.Agent.InPlanMode(), r.Agent.InReviewMode(),
				r.Agent.StaleChecklist(time.Now()), r.Agent.LastStopReason())
		}
		r.ShowEditSummary()
		r.ReportPendingWork()
		return err
	}
	turnCap := r.autoContinueTurnCap()
	turns, idle, stalls := 0, 0, 0
	for r.AutoContinueEligible(err) && (autoOn || capTurns > 0) {
		if rootCtx.Err() != nil {
			break
		}
		if turns >= turnCap {
			fmt.Fprintf(r.errOut(), "%s Auto-continue paused after %d turns to avoid an endless loop. Work state is saved; press Enter to continue (the mode stays on).\n", st.Yellow("⏳"), turnCap)
			break
		}
		turns++
		prompt := ""
		if capTurns > 0 {
			capTurns--
			wrapUp := capAutoContinueTurns - capTurns
			prompt = r.Agent.CapContinuationPrompt(wrapUp)
			if wrapUp == 1 {
				fmt.Fprintf(r.out(), "%s [wrap-up] step budget spent; continuing by itself to converge (turn %d/%d, Ctrl+C stops)\n", st.Dim("↻"), wrapUp, capAutoContinueTurns)
			} else {
				fmt.Fprintf(r.out(), "%s [wrap-up] asking for the handoff (turn %d/%d, no more work this turn)\n", st.Dim("↻"), wrapUp, capAutoContinueTurns)
			}
		} else {
			fmt.Fprintf(r.out(), "%s [autocontinue] continuing (turn %d/%d)\n", st.Dim("↻"), turns, turnCap)
		}
		before := r.Agent.PendingTodoCount()
		err = run(prompt)
		if r.Session != nil {
			if saveErr := r.Session.Save(); saveErr != nil {
				fmt.Fprintf(r.errOut(), "warning: failed to save session: %v\n", saveErr)
			}
		}
		r.PrintTurnError(err)
		if err == nil && r.Agent.ToolCallsThisTurn() == 0 && r.Agent.PendingTodoCount() >= before {
			idle++
		} else {
			idle = 0
		}
		if IsStallStop(err) {
			stalls++
		} else {
			stalls = 0
		}
		if stalls >= DefaultAutoContinueStallStops {
			fmt.Fprintf(r.errOut(), "%s Auto-continue paused: the model hit the same anti-loop guard %d turns in a row. Press Enter to retry, or type a correction.\n", st.Yellow("⏳"), stalls)
			break
		}
		if idle >= DefaultAutoContinueIdleTurns {
			fmt.Fprintf(r.errOut(), "%s Auto-continue paused: %d turns in a row ran no tool and left the checklist unchanged. Press Enter to retry, or type a correction.\n", st.Yellow("⏳"), idle)
			break
		}
	}
	if r.Agent != nil {
		r.Agent.DrainQueuedCommands()
	}
	r.ShowEditSummary()
	r.ReportPendingWork()
	return err
}

// RunPrompt executes one user prompt and continues any active autonomous goal
// until completion, pause, cancellation, or hard error.
func (r *Runner) RunPrompt(rootCtx context.Context, input string) error {
	return r.runPromptWithStarter(rootCtx, func(ctx context.Context) error {
		return r.runTurnWithRetry(ctx, input, false)
	})
}

// RunContinuation resumes from the durable checkpoint and continues any active
// autonomous goal without adding a synthetic user message on the first turn.
func (r *Runner) RunContinuation(rootCtx context.Context) error {
	return r.runPromptWithStarter(rootCtx, func(ctx context.Context) error {
		return r.runTurnWithRetry(ctx, "", true)
	})
}

// RunTurnWithEmptyRetry runs one turn with outer empty-response retry handling.
func (r *Runner) RunTurnWithEmptyRetry(rootCtx context.Context, input string) error {
	return r.runTurnWithRetry(rootCtx, input, false)
}

// RunContinuationWithEmptyRetry runs one continuation turn with empty-response
// retry handling.
func (r *Runner) RunContinuationWithEmptyRetry(rootCtx context.Context) error {
	return r.runTurnWithRetry(rootCtx, "", true)
}

func (r *Runner) runPromptWithStarter(rootCtx context.Context, start func(context.Context) error) error {
	ag := r.Agent
	if ag == nil {
		return fmt.Errorf("agent is not initialized")
	}
	rootCtx, progress := ag.TrackMissionProgress(rootCtx)
	err := start(rootCtx)
	r.saveMissionProgress()
	if ag.MissionSnapshot().Status != "" {
		ag.LogMissionTurn(err)
		if logPath := ag.RunLogPath(); logPath != "" {
			fmt.Fprintf(r.out(), "[mission] run log: %s\n", logPath)
		}
	}
	emptyStreak := 0
	stalledTurns := 0
	pauseReported := false
	for ag.MissionActive() {
		if ctxErr := rootCtx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err == nil && ag.PendingTodoCount() == 0 {
			ag.CompleteMission("Completed")
			fmt.Fprintln(r.out(), "[goal] Autonomous goal completed.")
			r.saveMissionProgress()
			ag.LogMissionTurn(nil)
			break
		}
		if err != nil && !agent.IsIterationCapErr(err) && !agent.IsEmptyAssistantResponseErr(err) {
			if agent.IsNoProgressErr(err) {
				reason := "The agent repeated the same tool call with identical output; mission paused to avoid an infinite loop."
				message := "Mission paused: repeated tool call with no progress. The agent needs your input."
				if agent.IsInspectionLoopErr(err) {
					reason = "The agent kept inspecting unchanged state without taking a concrete action; mission paused to avoid an inspection-only loop."
					message = "Mission paused: repeated inspection without concrete action. The agent needs your input."
				}
				ag.BlockActiveMission(reason)
				fmt.Fprintln(r.errOut(), message)
				r.saveMissionProgress()
				ag.LogMissionTurn(err)
				pauseReported = true
				break
			}
			if agent.IsRepeatedReplyErr(err) {
				ag.BlockActiveMission("The agent kept repeating the same answer while checklist items stayed pending; mission paused to avoid an infinite loop.")
				fmt.Fprintln(r.errOut(), "Mission paused: repeated answer with no progress. The agent needs your input.")
				r.saveMissionProgress()
				ag.LogMissionTurn(err)
				pauseReported = true
				break
			}
			if agent.IsThinkingLoopStopErr(err) {
				ag.BlockActiveMission("The model's reasoning looped repeatedly without reaching an answer; mission paused.")
				fmt.Fprintln(r.errOut(), "Mission paused: the model's reasoning kept looping. The agent needs your input.")
				r.saveMissionProgress()
				ag.LogMissionTurn(err)
				pauseReported = true
				break
			}
			return err
		}
		if agent.IsEmptyAssistantResponseErr(err) {
			emptyStreak++
		} else {
			emptyStreak = 0
		}
		if emptyStreak >= 2 {
			ag.BlockActiveMission("The model returned repeated empty responses; mission paused for user input.")
			fmt.Fprintln(r.errOut(), "Mission paused: repeated empty responses. The agent needs your input.")
			r.saveMissionProgress()
			ag.LogMissionTurn(err)
			pauseReported = true
			break
		}
		if progress.Advanced(ag) {
			stalledTurns = 0
		} else {
			stalledTurns++
		}
		if stalledTurns >= 3 {
			ag.BlockActiveMission("Three consecutive turns produced no new evidence or checklist progress.")
			fmt.Fprintln(r.errOut(), "Mission paused: no new progress for three turns. Press Enter to resume, or type a correction.")
			ag.PersistWorkState()
			r.saveMissionProgress()
			ag.LogMissionTurn(err)
			pauseReported = true
			break
		}
		m := ag.MissionSnapshot()
		fmt.Fprintf(r.out(), "[mission] continuing autonomously (turn %d)\n", m.Turns+1)
		next := ag.MissionContinuationPrompt()
		if stalledTurns == 2 {
			next += " The last two turns produced no new progress. Use the evidence already gathered. Take a different concrete action, finish if the goal is satisfied, or identify the missing fact or decision; do not repeat the same checks on unchanged inputs."
		}
		err = r.runTurnWithRetry(rootCtx, next, false)
		r.saveMissionProgress()
		ag.LogMissionTurn(err)
	}
	if err != nil && !pauseReported && !(agent.IsIterationCapErr(err) && ag.MissionSnapshot().Status != "") {
		return err
	}
	return nil
}

func (r *Runner) saveMissionProgress() {
	if r.Agent == nil {
		return
	}
	if err := r.Agent.SaveSession(); err != nil {
		fmt.Fprintf(r.errOut(), "warning: failed to save mission progress: %v\n", err)
	}
}

func (r *Runner) runTurnWithRetry(rootCtx context.Context, input string, continuation bool) error {
	retryCount := 0
	repeatedState := false
	currentInput := strings.TrimSpace(input)
	maxRetries := r.maxEmptyRetries()
	for {
		opCtx, opCancel := context.WithCancel(rootCtx)
		r.armCancel(opCancel)
		var err error
		if continuation {
			err = r.Agent.RunContinuation(opCtx)
		} else {
			err = r.Agent.Run(opCtx, currentInput)
		}
		opCancel()
		r.disarmCancel()
		if err == nil {
			return nil
		}
		// Automatic retries live in the Agent's single retry policy; the
		// runner only maps the exhausted result to its interactive ask action.
		if agent.ClassifyTurnRetry(err) != agent.TurnRetryAskUser {
			return err
		}
		if !r.isTTY() {
			return err
		}
		unattended := r.Agent.MissionActive()
		retryCount++
		repeatedState = retryCount > 1
		if retryCount >= maxRetries {
			return fmt.Errorf("empty assistant response persisted after %d retries; pending TODO state may be stuck", retryCount)
		}
		if unattended {
			if !continuation {
				currentInput = r.Agent.BuildEmptyResponseRetryInput(input, repeatedState)
			}
			continue
		}
		ans, askErr := r.askRetry("Model returned an empty response. Retry this step? [Y/n]: ")
		if askErr != nil {
			return err
		}
		a := strings.ToLower(strings.TrimSpace(ans))
		if a == "" || a == "y" || a == "yes" {
			if !continuation {
				currentInput = r.Agent.BuildEmptyResponseRetryInput(input, repeatedState)
			}
			continue
		}
		fmt.Fprintln(r.out(), "No retry requested; this turn ended without an answer.")
		return nil
	}
}
