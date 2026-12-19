package tools

import (
	"github.com/jonathanhecl/vibe-coder/internal/config"
)

// webGuardEnabled reports whether the experimental web-content guard is active.
// A nil config keeps the guard enabled (the default) so tools constructed
// directly, such as in tests or embedders, are still protected.
func webGuardEnabled(cfg *config.Config) bool {
	return cfg == nil || cfg.WebGuard.Enabled
}
