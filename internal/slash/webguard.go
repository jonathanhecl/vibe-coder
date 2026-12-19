package slash

import (
	"fmt"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

func runWebGuardCommand(c *Ctx, args []string) error {
	st := tui.NewStyle(c.Out)
	sub := ""
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	if c.Cfg == nil {
		fmt.Fprintln(c.Out, st.Dim("Web guard configuration is unavailable in this session."))
		return nil
	}

	current := c.Cfg.WebGuard.Enabled
	target := false
	switch sub {
	case "status":
		if current {
			fmt.Fprintln(c.Out, st.Green("Web guard is currently ON (fetched web content is sanitized and framed as untrusted data)."))
		} else {
			fmt.Fprintln(c.Out, st.Dim("Web guard is currently OFF (fetched web content passes through unchanged)."))
		}
		return nil
	case "on", "true", "yes", "enable", "1":
		target = true
	case "off", "false", "no", "disable", "0":
		target = false
	case "":
		target = !current
	default:
		fmt.Fprintln(c.Out, "Usage: /webguard [on|off|status]")
		return nil
	}

	c.Cfg.WebGuard.Enabled = target
	if target {
		if c.Session != nil {
			c.Session.AddSystemNote("[System Note] Experimental web guard enabled: fetched web content is sanitized and framed as untrusted data.")
		}
		fmt.Fprintln(c.Out, st.Green("Web guard enabled: WebFetch, WebSearch and HTTPRequest content is sanitized and framed as untrusted data."))
	} else {
		if c.Session != nil {
			c.Session.AddSystemNote("[System Note] Experimental web guard disabled: fetched web content passes through unchanged.")
		}
		fmt.Fprintln(c.Out, st.Dim("Web guard disabled: fetched web content passes through unchanged."))
	}
	return nil
}
