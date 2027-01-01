package slash

import (
	"fmt"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/sandbox"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

func runSandboxCommand(c *Ctx, args []string) error {
	st := tui.NewStyle(c.Out)
	if c.Cfg == nil {
		fmt.Fprintln(c.Out, st.Dim("Sandbox configuration is unavailable in this session."))
		return nil
	}
	if c.Cfg.VirtualSandbox {
		fmt.Fprintln(c.Out, st.Green("Virtual sandbox session is active and cannot be exited; close vibe to discard it."))
		fmt.Fprintf(c.Out, "Workspace: %s\n", c.Cfg.VirtualRoot)
		return nil
	}

	if len(args) == 0 {
		return startVirtualSandboxSession(c)
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	if sub == "status" {
		status := sandbox.EvaluateStatus(sandbox.Mode(c.Cfg.Sandbox.EffectiveMode()))
		line := formatSandboxStatus(status)
		switch {
		case status.Mode == sandbox.ModeOff:
			fmt.Fprintln(c.Out, st.Dim("OS sandbox: "+line))
		case status.Active:
			fmt.Fprintln(c.Out, st.Green("OS sandbox: "+line))
		default:
			fmt.Fprintln(c.Out, st.Yellow("OS sandbox: "+line))
		}
		fmt.Fprintln(c.Out, st.Dim("Use /sandbox with no arguments to start a new empty virtual sandbox session."))
		return nil
	}
	if sub == "exit" || sub == "leave" || sub == "stop" {
		fmt.Fprintln(c.Out, st.Yellow("A virtual sandbox session cannot be exited; close vibe to discard it. No virtual sandbox is active right now."))
		return nil
	}

	mode, ok := sandbox.NormalizeMode(sub)
	if !ok {
		fmt.Fprintln(c.Out, "Usage: /sandbox [auto|on|off|status] | /sandbox (start an empty virtual sandbox session)")
		return nil
	}
	c.Cfg.Sandbox.Mode = string(mode)
	status := sandbox.EvaluateStatus(mode)
	line := formatSandboxStatus(status)
	if c.Session != nil {
		c.Session.AddSystemNote("[System Note] OS sandbox mode set to " + line + ".")
	}
	switch {
	case mode == sandbox.ModeOff:
		fmt.Fprintln(c.Out, st.Dim("OS sandbox disabled: commands run without OS-level isolation."))
	case status.Active:
		fmt.Fprintln(c.Out, st.Green("OS sandbox set to "+line+"."))
	default:
		fmt.Fprintln(c.Out, st.Yellow("OS sandbox set to "+line+"."))
	}
	return nil
}

func startVirtualSandboxSession(c *Ctx) error {
	st := tui.NewStyle(c.Out)
	if c.Prompter == nil {
		fmt.Fprintln(c.Out, "Virtual sandbox requires an interactive confirmation; run this command from the interactive prompt.")
		return nil
	}
	answer, err := c.Prompter.GetInput(
		"Switch to a NEW EMPTY virtual sandbox session? The current conversation is discarded and only a one-way copy of the folder's files enters the sandbox. Host disks are hidden; internet stays available unless /offline. This mode cannot be exited except by closing vibe. [y/N]: ",
	)
	if err != nil {
		fmt.Fprintln(c.Out, "Cancelled. Staying in the current session.")
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes", "sí", "si":
	default:
		fmt.Fprintln(c.Out, "Cancelled. Staying in the current session.")
		return nil
	}

	// Save the real session before switching to the throwaway one.
	if c.Session != nil && c.Session.MessageCount() > 0 && c.Cfg != nil && !c.Cfg.Temporal {
		if err := c.Session.Save(); err != nil {
			return fmt.Errorf("save current session before sandbox: %w", err)
		}
	}
	if err := c.Cfg.StartVirtualSandbox(); err != nil {
		return err
	}
	root := c.Cfg.VirtualRoot
	if c.Session != nil {
		c.Session.Clear()
		c.Session.SetPinnedContexts(nil)
	}
	if c.Contexts != nil {
		c.Contexts.Clear()
	}
	// The virtual sandbox is disposable and cannot reach the host, so
	// auto-approve tool execution inside it instead of prompting for every
	// Bash/Write/Edit call. Dangerous shell patterns remain blocked.
	c.Cfg.YesMode = true
	if c.Perm != nil {
		c.Perm.EnterVirtualSandbox(root)
		c.Perm.SetYesMode(true)
	}
	if resetter, ok := c.Agent.(interface{ ResetWorkState() }); ok {
		resetter.ResetWorkState()
	}
	if sandboxAgent, ok := c.Agent.(interface{ EnterVirtualSandbox(string) }); ok {
		sandboxAgent.EnterVirtualSandbox(root)
	}
	if c.OnVirtualSandbox != nil {
		if err := c.OnVirtualSandbox(root); err != nil {
			fmt.Fprintf(c.Out, "warning: sandbox runtime cleanup: %v\n", err)
		}
	}

	network := "allowed (use /offline to block it)"
	if c.Cfg.Offline {
		network = "blocked by offline mode"
	}
	fmt.Fprintln(c.Out, st.Green("Virtual sandbox session started."))
	fmt.Fprintf(c.Out, "  workspace: %s\n", root)
	fmt.Fprintf(c.Out, "  snapshot: %d file(s), %d bytes copied one-way from the previous folder\n", c.Cfg.VirtualSeedFiles, c.Cfg.VirtualSeedBytes)
	if strings.TrimSpace(c.Cfg.VirtualSeedWarning) != "" {
		fmt.Fprintf(c.Out, "  warning: %s\n", c.Cfg.VirtualSeedWarning)
	}
	fmt.Fprintf(c.Out, "  filesystem: confined to the virtual workspace (host disks, /mnt, /home and devices hidden)\n")
	fmt.Fprintf(c.Out, "  network: %s\n", network)
	fmt.Fprintln(c.Out, "  session: new, empty and temporary; edits stay in the sandbox and are discarded on exit. Close vibe to end it.")
	return nil
}

func formatSandboxStatus(status sandbox.Status) string {
	mode := string(status.Mode)
	if status.Mode == sandbox.ModeOff {
		return "off"
	}
	if status.Active {
		return fmt.Sprintf("%s (%s)", mode, status.Backend)
	}
	reason := strings.TrimSpace(status.Reason)
	if reason == "" {
		return fmt.Sprintf("%s (unavailable)", mode)
	}
	return fmt.Sprintf("%s (unavailable: %s)", mode, reason)
}
