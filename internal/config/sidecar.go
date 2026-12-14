package config

import "strings"

// SidecarTargetModel returns the model that serves sidecar work: the bound
// sidecar model, or the main model when the sidecar role is unbound and main
// takes over its work.
func (c *Config) SidecarTargetModel() string {
	if c == nil {
		return ""
	}
	if model := strings.TrimSpace(c.SidecarModel); model != "" {
		return model
	}
	return strings.TrimSpace(c.Model)
}

// SidecarUsesMain reports whether sidecar work runs on the main model because
// the sidecar role is unbound.
func (c *Config) SidecarUsesMain() bool {
	if c == nil {
		return false
	}
	return strings.TrimSpace(c.SidecarModel) == "" && strings.TrimSpace(c.Model) != ""
}

// SidecarInUse reports whether sidecar work should run (tool summaries, query
// rewrites, path disambiguation). It is false when disabled in config or
// skipped for this session, or when neither the sidecar nor the main model is
// set. An unbound sidecar falls back to the main model.
func (c *Config) SidecarInUse() bool {
	if c == nil {
		return false
	}
	if c.SidecarDisabled || c.SidecarSkipSession {
		return false
	}
	return c.SidecarTargetModel() != ""
}

// PersistSidecarOffFromSave sets SidecarDisabled when the user runs the -save
// directive together with --no-sidecar (CLI: SidecarSkipSession).
func (c *Config) PersistSidecarOffFromSave(persist bool) {
	if c == nil || !persist {
		return
	}
	if c.SidecarSkipSession {
		c.SidecarDisabled = true
	}
}
