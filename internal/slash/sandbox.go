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

	sub := "status"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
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
		return nil
	}

	mode, ok := sandbox.NormalizeMode(sub)
	if !ok {
		fmt.Fprintln(c.Out, "Usage: /sandbox [auto|on|off|status]")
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
