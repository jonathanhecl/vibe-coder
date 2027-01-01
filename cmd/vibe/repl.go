package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/agent"
	"github.com/jonathanhecl/vibe-coder/internal/background"
	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/contextfiles"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/lsp"
	"github.com/jonathanhecl/vibe-coder/internal/mcp"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/runner"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/slash"
	"github.com/jonathanhecl/vibe-coder/internal/swarm"
	"github.com/jonathanhecl/vibe-coder/internal/terminal"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

func runInitialPrompt(rootCtx context.Context, cfg *config.Config, ag *agent.Agent, sess *session.Session, ui tui.UI, resumed bool, mcpMgr *mcp.Manager, offlineModels map[config.Role]bool) (bool, error) {
	// Keep one-shot output aligned with interactive startup context so users
	// can always see which model/session/host served the answer.
	fmt.Fprint(os.Stdout, startupBanner(cfg, sess.ID(), resumed, tui.NewStyle(os.Stdout), offlineModels))
	printMCPBlock(os.Stdout, tui.NewStyle(os.Stdout), mcpMgr)
	// One-shot continuations and goal runs never approve stale work: they
	// surface ErrStaleChecklist so the user opens an interactive session.
	if cfg != nil && (agent.IsContinuationPrompt(cfg.Prompt) || cfg.Goal) && ag.StaleChecklist(time.Now()) {
		return false, agent.ErrStaleChecklist
	}
	if cfg != nil && cfg.Goal && !ag.MissionActive() && strings.TrimSpace(cfg.Prompt) != "" {
		if ag.MissionSnapshot().Status == tools.MissionStatusBlocked && agent.IsContinuationPrompt(cfg.Prompt) {
			ag.ResumeMission()
		} else {
			ag.StartMission(cfg.Prompt)
		}
	}
	if err := runPrompt(rootCtx, ag, ui, cfg.Prompt); err != nil {
		return false, err
	}
	showEditSummary(ui)
	if cfg == nil || !cfg.Temporal {
		if err := sess.Save(); err != nil {
			return false, fmt.Errorf("failed to save session: %w", err)
		}
	}
	return shouldContinueInteractiveAfterPrompt(
		cfg,
		stdinIsTTY(),
		stdoutIsTTY(),
	), nil
}

func runInteractiveREPL(rootCtx context.Context, cfg *config.Config, client llm.Client, ag *agent.Agent, sess *session.Session, perm *permissions.Manager, reg *tools.Registry, uiBox *uiHolder, ctxStore *contextfiles.Store, mcpMgr *mcp.Manager, lspMgr *lsp.Manager, swarmMgr *swarm.Manager) {
	// Model listing (/models) should come from the default provider, not from
	// the main model's chat client, so capabilities match the provider's API.
	// The main client stays available for live capability probes.
	var defaultLister llm.Client
	if provider, ok := cfg.Provider(config.DefaultProviderName); ok {
		defaultLister = slash.ProviderClient(provider)
	}
	slashCtx := &slash.Ctx{
		Cfg:           cfg,
		Session:       sess,
		Perm:          perm,
		Agent:         ag,
		Client:        client,
		Models:        client,
		DefaultLister: defaultLister,
		Out:           os.Stdout,
		Contexts:      ctxStore,
		Prompter:      uiBox.Get(),
		MCP:           mcpMgr,
		LSP:           lspMgr,
		Swarm:         swarmMgr,
	}
	slashCtx.OnUIChange = makeUISwitcher(cfg, ag, sess, reg, uiBox, slashCtx)
	slashCtx.OnProvidersChange = makeProviderRewirer(cfg, ag, sess, perm, reg, uiBox, slashCtx, swarmMgr)
	slashCtx.OnVirtualSandbox = func(root string) error {
		// Drop every host-facing process/tool when entering the virtual sandbox:
		// background shells, MCP servers (their tools could read the host disk),
		// language servers, screenshot capture and swarm worktrees.
		background.DefaultManager().KillAll()
		terminal.DefaultManager().TerminateAll()
		if mcpMgr != nil {
			for _, report := range mcpMgr.Reports() {
				for _, name := range report.ToolNames {
					reg.Unregister(name)
				}
			}
			mcpMgr.Stop()
		}
		if lspMgr != nil {
			lspMgr.Close()
		}
		for _, name := range []string{"Swarm", "Screenshot", "Diagnostics"} {
			reg.Unregister(name)
		}
		if ui := uiBox.Get(); ui != nil {
			syncUIStatus(ui, cfg, ag, sess)
		}
		return nil
	}
	wireImageAttacher(uiBox.Get(), slashCtx)
	// Slash commands typed while the agent works are executed by the runtime
	// at the next safe point in the loop, never sent to the model as prompts.
	ag.SetCommandRunner(func(line string) error {
		if err := dispatchMidTurnCommand(slashCtx, line); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
		}
		return nil
	})

	resume := func(ui tui.UI) {
		if !ag.CanResume() {
			return
		}
		st := tui.NewStyle(os.Stdout)
		const notice = "↩ Continuing from checkpoint..."
		if echoer, ok := ui.(tui.ContinuationEchoer); ok {
			echoer.EchoContinuation(notice)
		} else {
			fmt.Fprintln(os.Stdout, st.Yellow(notice))
		}
		ui.SetPlanMode(ag.InPlanMode())
		finishTurn(rootCtx, cfg, sess, ag, ui, runContinuationPrompt(rootCtx, ag, ui))
		_ = sess.Save()
	}
	review := func(ui tui.UI) {
		asker, ok := ui.(tui.OptionAsker)
		if !ok || !stdioIsTTY() {
			fmt.Fprintln(os.Stderr, agent.ErrStaleChecklist)
			return
		}
		approved, err := reviewStaleChecklist(ag, sess, asker, time.Now)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return
		}
		if approved {
			resume(ui)
		}
	}
	var lastSessionID string

	for {
		ui := uiBox.Get()
		// A session switch (/resume, /session) can land a stale checklist:
		// ask once per entry so Later does not reprompt every turn.
		if id := sess.ID(); id != lastSessionID {
			lastSessionID = id
			if now := time.Now(); stdioIsTTY() && ag.StaleChecklist(now) {
				review(ui)
			}
		}
		ui.SetPlanMode(ag.InPlanMode())
		syncUIStatus(ui, cfg, ag, sess)
		line, err := ui.GetInput("> ")
		if err != nil {
			if cfg == nil || !cfg.Temporal {
				if sess != nil && sess.MessageCount() > 0 {
					if err := sess.Save(); err != nil {
						fmt.Fprintf(os.Stderr, "error: failed to save session: %v\n", err)
					}
				}
			}
			printByeOnInterrupt()
			return
		}
		line = strings.TrimSpace(line)
		if line == "" || agent.IsContinuationPrompt(line) {
			if now := time.Now(); ag.StaleChecklist(now) {
				review(ui)
				continue
			}
			if line == "" {
				resume(ui)
				continue
			}
		}
		if _, startsGoal := slash.GoalTaskFromSlash(line); startsGoal && ag.StaleChecklist(time.Now()) {
			fmt.Fprintln(os.Stderr, "Review the pending checklist before starting a new goal. Press Enter to continue or discard it.")
			continue
		}
		if shouldExit := handleInputLine(rootCtx, slashCtx, ag, ui, line); shouldExit {
			return
		}
	}
}

func handleInputLine(rootCtx context.Context, slashCtx *slash.Ctx, ag *agent.Agent, ui tui.UI, line string) bool {
	handled, shouldExit, err := dispatchSlashCommand(slashCtx, line)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return false
	}
	if shouldExit {
		fmt.Fprintln(os.Stdout, "Bye.")
		return true
	}
	if handled {
		ui.SetPlanMode(ag.InPlanMode())
		if task, ok := planTaskFromSlash(line); ok {
			finishTurn(rootCtx, slashCtx.Cfg, slashCtx.Session, ag, ui, runAgentWithEmptyRetry(rootCtx, ag, ui, task))
			_ = slashCtx.Session.Save()
			ui.SetPlanMode(ag.InPlanMode())
			return false
		}
		if task, ok := reviewTaskFromSlash(line); ok {
			finishTurn(rootCtx, slashCtx.Cfg, slashCtx.Session, ag, ui, runAgentWithEmptyRetry(rootCtx, ag, ui, task))
			_ = slashCtx.Session.Save()
			ag.ExitReviewMode()
			ui.SetPlanMode(ag.InPlanMode())
			return false
		}
		if task, ok := slash.PasteTaskFromSlash(slashCtx, line); ok {
			finishTurn(rootCtx, slashCtx.Cfg, slashCtx.Session, ag, ui, runAgentWithEmptyRetry(rootCtx, ag, ui, task))
			_ = slashCtx.Session.Save()
			ui.SetPlanMode(ag.InPlanMode())
			return false
		}
		if task, ok := slash.GoalTaskFromSlash(line); ok {
			if ag.MissionActive() && ag.MissionSnapshot().Goal == task {
				prompt := slash.FormatGoalPrompt(task)
				finishTurn(rootCtx, slashCtx.Cfg, slashCtx.Session, ag, ui, runPrompt(rootCtx, ag, ui, prompt))
				_ = slashCtx.Session.Save()
				return false
			}
		}
		if task, ok := slash.SwarmTaskFromSlash(line); ok {
			prompt := slash.FormatSwarmPrompt(task)
			finishTurn(rootCtx, slashCtx.Cfg, slashCtx.Session, ag, ui, runPrompt(rootCtx, ag, ui, prompt))
			_ = slashCtx.Session.Save()
			return false
		}
		return false
	}

	ui.SetPlanMode(ag.InPlanMode())
	finishTurn(rootCtx, slashCtx.Cfg, slashCtx.Session, ag, ui, runPrompt(rootCtx, ag, ui, line))
	_ = slashCtx.Session.Save()
	return false
}

// newRunner builds the execution runner wired to this CLI process's TTY,
// output streams, and interrupt handler.
func newRunner(cfg *config.Config, sess *session.Session, ag *agent.Agent, ui tui.UI) *runner.Runner {
	r := runner.New(cfg, sess, ag, ui, runner.Hooks{
		Out:          os.Stdout,
		Err:          os.Stderr,
		IsTTY:        stdioIsTTY,
		ArmCancel:    globalInterrupter.arm,
		DisarmCancel: globalInterrupter.disarm,
	})
	r.AutoContinueTurnCap = autoContinueTurnCap
	r.MaxExternalEmptyRetries = maxExternalEmptyRetries
	return r
}

// autoContinueTurnCap bounds how many turns one prompt may continue on its
// own (kept as a package variable so existing cmd/vibe tests can lower it).
var autoContinueTurnCap = runner.DefaultAutoContinueTurnCap

const (
	autoContinueIdleTurns = runner.DefaultAutoContinueIdleTurns
	capAutoContinueTurns  = agent.CapContinuationTurns
)

func reportPendingWork(ag *agent.Agent, ui tui.UI) {
	newRunner(nil, nil, ag, ui).ReportPendingWork()
}

func autoContinueStopReason(ag *agent.Agent, err error) string {
	return newRunner(nil, nil, ag, nil).AutoContinueStopReason(err)
}

func autoContinueEligible(ag *agent.Agent, err error) bool {
	return newRunner(nil, nil, ag, nil).AutoContinueEligible(err)
}

func finishTurn(rootCtx context.Context, cfg *config.Config, sess *session.Session, ag *agent.Agent, ui tui.UI, err error) error {
	return newRunner(cfg, sess, ag, ui).FinishTurn(rootCtx, err)
}

func finishTurnWith(rootCtx context.Context, cfg *config.Config, sess *session.Session, ag *agent.Agent, ui tui.UI, err error, run func(prompt string) error) error {
	return newRunner(cfg, sess, ag, ui).FinishTurnWith(rootCtx, err, run)
}

func showEditSummary(ui tui.UI) {
	newRunner(nil, nil, nil, ui).ShowEditSummary()
}

func runPrompt(rootCtx context.Context, ag *agent.Agent, ui tui.UI, input string) error {
	return newRunner(nil, nil, ag, ui).RunPrompt(rootCtx, input)
}

func runContinuationPrompt(rootCtx context.Context, ag *agent.Agent, ui tui.UI) error {
	return newRunner(nil, nil, ag, ui).RunContinuation(rootCtx)
}

func runAgentWithEmptyRetry(rootCtx context.Context, ag *agent.Agent, ui tui.UI, input string) error {
	return newRunner(nil, nil, ag, ui).RunTurnWithEmptyRetry(rootCtx, input)
}

// planTaskFromSlash extracts an immediate planning goal from "/plan <goal>".
// Control forms like "/plan off|exit|cancel" do not return a task.
func planTaskFromSlash(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "/plan") {
		return "", false
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 2 {
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(fields[1])) {
	case "off", "exit", "cancel":
		return "", false
	}
	task := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
	if task == "" {
		return "", false
	}
	return task, true
}

// reviewTaskFromSlash extracts the prompt from "/review <prompt>".
func reviewTaskFromSlash(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "/review") {
		return "", false
	}
	task := strings.TrimSpace(strings.TrimPrefix(trimmed, "/review"))
	if task == "" {
		return "", false
	}
	return task, true
}
