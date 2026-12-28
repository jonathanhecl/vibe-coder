package slash

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

func saveConfigPath(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if path := strings.TrimSpace(cfg.ConfigFile); path != "" {
		return path
	}
	if dir := strings.TrimSpace(cfg.ConfigDir); dir != "" {
		return filepath.Join(dir, "vibe-coder.env")
	}
	return ""
}

func savePersistHint(c *Ctx) string {
	if c != nil && c.Cfg != nil && c.Cfg.Isolated {
		return "Run /save --global to persist globally (in isolated mode, /save only saves the session)."
	}
	return "Run /save to persist globally."
}

// runSaveCommand persists the model/thinking settings changed by /setmodel,
// /provider, /sidecar, /decision, /think, and /hide-think so they apply on the next run.
// It also saves the current session when it is permanent; temporal sessions
// stay ephemeral and must be kept explicitly with /promote. In an isolated
// run it writes only the folder-local session (and the soul in its metadata);
// --global is the explicit escape hatch that also writes the shared config.
func runSaveCommand(c *Ctx, args []string) error {
	if c.Cfg == nil {
		fmt.Fprintln(c.Out, "No configuration to save.")
		return nil
	}

	global := false
	for _, arg := range args {
		switch strings.ToLower(strings.TrimSpace(arg)) {
		case "global", "--global", "-g":
			global = true
		case "":
		default:
			fmt.Fprintf(c.Out, "Unknown /save option %q. Usage: /save [--global]\n", arg)
			return nil
		}
	}

	// An isolated run keeps its settings out of the shared config unless the
	// user asks for it explicitly. The transcript (and the soul riding in its
	// metadata) is saved in the folder.
	if c.Cfg.Isolated && !global {
		return saveIsolatedOnly(c)
	}

	var err error
	if global {
		err = config.SaveModelSettingsGlobal(c.Cfg)
	} else {
		err = config.SaveModelSettings(c.Cfg)
	}
	if err != nil {
		return err
	}
	cfgPath := saveConfigPath(c.Cfg)
	settingsLabel := "global settings"
	if cfgPath != "" {
		settingsLabel = fmt.Sprintf("global settings (%s)", cfgPath)
	}
	if c.Cfg.Temporal {
		fmt.Fprintf(c.Out, "Saved %s. Temporal session not saved; run /promote to keep this conversation.\n", settingsLabel)
		return nil
	}
	hasMessages := c.Session != nil && c.Session.MessageCount() > 0
	cwd := strings.TrimSpace(c.Cfg.Cwd)
	if hasMessages {
		if err := c.Session.Save(); err != nil {
			return err
		}
		switch {
		case c.Cfg.Isolated && cwd != "":
			fmt.Fprintf(c.Out, "Saved isolated session (%s) and %s (including soul) - still isolated in %s\n", c.Session.ID(), settingsLabel, cwd)
		case c.Cfg.Isolated:
			fmt.Fprintf(c.Out, "Saved isolated session (%s) and %s (including soul) - still isolated\n", c.Session.ID(), settingsLabel)
		default:
			fmt.Fprintf(c.Out, "Saved session (%s) and %s.\n", c.Session.ID(), settingsLabel)
		}
		return nil
	}
	if c.Cfg.Isolated && cwd != "" {
		fmt.Fprintf(c.Out, "Saved %s - isolated session has no messages yet, still isolated in %s\n", settingsLabel, cwd)
		return nil
	}
	fmt.Fprintf(c.Out, "Saved %s.\n", settingsLabel)
	return nil
}

// saveIsolatedOnly persists the folder-local session without touching the
// shared config. It is the default /save in isolated mode; /save --global is
// the explicit escape hatch for settings (and the soul default).
func saveIsolatedOnly(c *Ctx) error {
	hasMessages := c.Session != nil && c.Session.MessageCount() > 0
	hasSoul := strings.TrimSpace(c.Cfg.Soul) != ""
	if c.Session != nil {
		if err := c.Session.Save(); err != nil {
			return err
		}
	}
	cwd := strings.TrimSpace(c.Cfg.Cwd)
	cfgPath := saveConfigPath(c.Cfg)
	note := "Session-only save; Global settings untouched. Run /save --global to save providers, models, and settings globally."
	if cfgPath != "" {
		note = fmt.Sprintf("Session-only save; Global settings untouched. Run /save --global to save providers, models, and settings globally (%s).", cfgPath)
	}
	saved := c.Session != nil && (hasMessages || hasSoul)
	switch {
	case saved && cwd != "":
		fmt.Fprintf(c.Out, "Saved isolated session (%s) in %s. %s\n", c.Session.ID(), cwd, note)
	case saved:
		fmt.Fprintf(c.Out, "Saved isolated session (%s). %s\n", c.Session.ID(), note)
	default:
		fmt.Fprintf(c.Out, "Isolated session has no messages yet. %s\n", note)
	}
	return nil
}

// runPromoteCommand keeps the conversation: a temporal session is promoted to
// a permanent, saved session. For permanent sessions it just saves the
// transcript, matching the historical /save session behavior.
func runPromoteCommand(c *Ctx) error {
	if c.Cfg == nil || !c.Cfg.Temporal {
		if c.Session != nil && c.Session.MessageCount() > 0 {
			if err := c.Session.Save(); err != nil {
				return err
			}
			fmt.Fprintf(c.Out, "Session saved (%s)\n", c.Session.ID())
			return nil
		}
		fmt.Fprintln(c.Out, "Session is already permanent (nothing to promote).")
		return nil
	}
	c.Cfg.Temporal = false
	if c.Session != nil && c.Session.MessageCount() > 0 {
		if err := c.Session.Save(); err != nil {
			return err
		}
		syncPagedContext(c)
		fmt.Fprintf(c.Out, "Temporal session promoted to permanent and saved (%s)\n", c.Session.ID())
		return nil
	}
	syncPagedContext(c)
	fmt.Fprintln(c.Out, "Temporal session promoted to permanent (no messages to save yet)")
	return nil
}
