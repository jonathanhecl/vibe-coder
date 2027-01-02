package slash

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

var modelNameRe = regexp.MustCompile(`^[a-zA-Z0-9_.:\-/]+$`)

// runSidecarCommand toggles the sidecar on and off. The sidecar model itself is
// bound with /setmodel sidecar <number|name>, so this command only carries the
// session and config state that /setmodel cannot express.
func runSidecarCommand(c *Ctx, args []string) error {
	if len(args) == 0 {
		printSidecarStatus(c)
		printSidecarUsage(c)
		return nil
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "on", "enable":
		c.Cfg.SidecarSkipSession = false
		if c.Cfg.SidecarDisabled {
			fmt.Fprintln(c.Out, "Sidecar is still off in config (SIDECAR_DISABLED). Use /sidecar perm-on or edit vibe-coder.env.")
		} else if c.Cfg.SidecarUsesMain() {
			fmt.Fprintf(c.Out, "Sidecar enabled for this session (unbound: main model %s handles sidecar work).\n", c.Cfg.Model)
		} else {
			fmt.Fprintln(c.Out, "Sidecar enabled for this session (when a sidecar model is bound).")
		}
	case "off", "disable":
		c.Cfg.SidecarSkipSession = true
		fmt.Fprintln(c.Out, "Sidecar disabled for this session. Use /sidecar on to re-enable.")
	case "perm-off", "permanent-off", "config-off":
		c.Cfg.SidecarDisabled = true
		if err := config.SaveModelSettings(c.Cfg); err != nil {
			return err
		}
		fmt.Fprintf(c.Out, "Saved SIDECAR_DISABLED=true to %s\n", c.Cfg.ConfigFile)
	case "perm-on", "permanent-on", "config-on":
		c.Cfg.SidecarDisabled = false
		if err := config.SaveModelSettings(c.Cfg); err != nil {
			return err
		}
		fmt.Fprintf(c.Out, "Removed SIDECAR_DISABLED from %s (sidecar allowed when bound, or through the main fallback).\n", c.Cfg.ConfigFile)
	case "status":
		printSidecarStatus(c)
	default:
		fmt.Fprintf(c.Out, "Unknown /sidecar action %q.\n", sub)
		printSidecarUsage(c)
	}
	return nil
}

func printSidecarUsage(c *Ctx) {
	fmt.Fprintln(c.Out, "Usage: /sidecar on|off|status|perm-on|perm-off")
	fmt.Fprintln(c.Out, "Bind the sidecar model with /setmodel sidecar <number|name> (see /models), or leave it unbound for the main model.")
}

// sidecarModelName reads the sidecar model from the role registry, falling back
// to the legacy flat field for contexts built without a registry.
func sidecarModelName(c *Ctx) string {
	if name := c.Cfg.RoleModelName(config.RoleSidecar); name != "" {
		return name
	}
	return strings.TrimSpace(c.Cfg.SidecarModel)
}

func printSidecarStatus(c *Ctx) {
	switch {
	case c.Cfg.SidecarDisabled:
		fmt.Fprintln(c.Out, "Sidecar: permanently off in config (SIDECAR_DISABLED=true). Use /sidecar perm-on to re-enable.")
	case c.Cfg.SidecarSkipSession:
		model := sidecarModelName(c)
		if model == "" && c.Cfg.SidecarUsesMain() {
			model = c.Cfg.Model + " (main)"
		}
		fmt.Fprintln(c.Out, "Sidecar: off for this session. Model: "+model)
	case c.Cfg.SidecarUsesMain():
		fmt.Fprintln(c.Out, "Sidecar: unbound, using main model "+c.Cfg.Model+". Use /setmodel sidecar <number|name> to bind one (see /models).")
	case sidecarModelName(c) == "":
		fmt.Fprintln(c.Out, "Sidecar: no model bound. Use /setmodel sidecar <number|name> (see /models).")
	default:
		fmt.Fprintln(c.Out, "Sidecar: on ("+sidecarModelName(c)+", vision: "+visionWord(c.Cfg.SidecarVisionKnown, c.Cfg.SidecarVisionAvailable)+")")
	}
}

// probeCapabilities records capabilities reported for a model and asks the
// target provider's /api/show endpoint when available so a role switch reports
// the truth for that exact tag instead of a stale snapshot (or a sibling tag).
// For the main role it also raises ContextWindow when the model reports a
// larger context and the user did not set one explicitly.
func probeCapabilities(c *Ctx, provider config.Provider, role config.Role, model llm.Model) llm.Model {
	if c == nil || c.Cfg == nil {
		return model
	}
	name := strings.TrimSpace(model.Name)
	if name == "" {
		return model
	}
	scope := strings.TrimSpace(provider.Endpoint)
	if scope == "" {
		if p, ok := c.Cfg.Provider(provider.Name); ok {
			scope = strings.TrimSpace(p.Endpoint)
		}
	}
	if c.Cfg.VisionByModel == nil {
		c.Cfg.VisionByModel = map[string]bool{}
	}
	if c.Cfg.ThinkingByModel == nil {
		c.Cfg.ThinkingByModel = map[string]bool{}
	}
	if c.Cfg.ToolsByModel == nil {
		c.Cfg.ToolsByModel = map[string]bool{}
	}
	if model.CapabilitiesKnown {
		config.StoreCapabilityCache(c.Cfg.VisionByModel, scope, name, model.SupportsVision())
	}
	if model.ThinkingSupportKnown {
		config.StoreCapabilityCache(c.Cfg.ThinkingByModel, scope, name, model.SupportsThinking())
	}
	if model.ToolsSupportKnown {
		config.StoreCapabilityCache(c.Cfg.ToolsByModel, scope, name, model.SupportsTools())
	}

	type modelInspector interface {
		Show(context.Context, string) (llm.Model, error)
	}
	var inspector modelInspector
	if config.NormalizeProviderName(provider.Name) == config.DefaultProviderName {
		if ins, ok := c.DefaultLister.(modelInspector); ok {
			inspector = ins
		} else if ins, ok := c.Models.(modelInspector); ok {
			inspector = ins
		}
	} else {
		if ins, ok := c.providerClient(provider).(modelInspector); ok {
			inspector = ins
		}
	}
	if inspector == nil {
		return model
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	info, err := inspector.Show(ctx, name)
	if err != nil {
		return model
	}
	if info.CapabilitiesKnown {
		config.StoreCapabilityCache(c.Cfg.VisionByModel, scope, name, info.SupportsVision())
		model.Capabilities = info.Capabilities
		model.CapabilitiesKnown = true
	}
	if info.ThinkingSupportKnown {
		config.StoreCapabilityCache(c.Cfg.ThinkingByModel, scope, name, info.SupportsThinking())
		model.ThinkingSupportKnown = true
	}
	if info.ToolsSupportKnown {
		config.StoreCapabilityCache(c.Cfg.ToolsByModel, scope, name, info.SupportsTools())
		model.ToolsSupportKnown = true
	}
	if info.ContextLength > 0 {
		model.ContextLength = info.ContextLength
		if role == config.RoleMain {
			config.ApplyDetectedContextWindow(c.Cfg, info.ContextLength)
		}
	}
	return model
}

func refreshToolsFlags(c *Ctx) {
	supported, known := c.Cfg.CapabilityForRole(config.RoleMain, c.Cfg.ToolsByModel, c.Cfg.Model)
	c.Cfg.ToolsSupported, c.Cfg.ToolsKnown = supported, known
}

func visionWord(known, available bool) string {
	switch {
	case known && available:
		return "yes"
	case known && !available:
		return "no"
	default:
		return "unknown"
	}
}

func setYesMode(c *Ctx, enabled bool) {
	c.Cfg.YesMode = enabled
	if c.Perm != nil {
		c.Perm.SetYesMode(enabled)
	}
	if enabled {
		fmt.Fprintln(c.Out, "Yes mode enabled.")
	} else {
		fmt.Fprintln(c.Out, "Yes mode disabled.")
	}
}
