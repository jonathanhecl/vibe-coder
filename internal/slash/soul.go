package slash

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

// runSoulCommand handles /soul: show the current persona, set a new one, or
// clear it. The soul is a system-level prompt that shapes tone, attitude, and
// approach; it never replaces the harness rules or the tool protocol.
func runSoulCommand(c *Ctx, raw string) error {
	if c.Cfg == nil {
		fmt.Fprintln(c.Out, "No configuration available.")
		return nil
	}

	text := strings.TrimSpace(raw)
	switch strings.ToLower(text) {
	case "":
		printSoul(c)
		return nil
	case "clear", "off", "reset":
		c.Cfg.Soul = ""
		if c.Session != nil {
			c.Session.Touch()
		}
		fmt.Fprintln(c.Out, "Soul cleared for this session.")
		printSoulPersistHint(c, true)
		return nil
	}

	clean := config.CleanSoul(text)
	if clean == "" {
		fmt.Fprintln(c.Out, "Soul cannot be empty. Use /soul clear to remove it.")
		return nil
	}
	if runes := utf8.RuneCountInString(clean); runes > config.MaxSoulRunes {
		fmt.Fprintf(c.Out, "Soul is too long: %d/%d characters.\n", runes, config.MaxSoulRunes)
		return nil
	}

	c.Cfg.Soul = clean
	if c.Session != nil {
		c.Session.Touch()
	}
	fmt.Fprintln(c.Out, "Soul set for this session.")
	printSoulPersistHint(c, false)
	return nil
}

func printSoul(c *Ctx) {
	soul := strings.TrimSpace(c.Cfg.Soul)
	if soul == "" {
		fmt.Fprintln(c.Out, "No soul configured. Set one with /soul <texto>.")
		return
	}
	fmt.Fprintf(c.Out, "Soul (%d/%d characters):\n%s\n", utf8.RuneCountInString(soul), config.MaxSoulRunes, soul)
}

func printSoulPersistHint(c *Ctx, cleared bool) {
	switch {
	case c.Cfg.Temporal:
		fmt.Fprintln(c.Out, "Temporal run: the soul will not be persisted.")
	case c.Cfg.Isolated:
		fmt.Fprintln(c.Out, "It will be saved with this isolated session; run /save to write it now (or /save --global to also save it as the global default).")
	default:
		if cleared {
			fmt.Fprintln(c.Out, "Run /save to remove the default from the config.")
		} else {
			fmt.Fprintln(c.Out, "Run /save to persist it as the default for new sessions.")
		}
	}
}
