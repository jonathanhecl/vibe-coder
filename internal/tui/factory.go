package tui

import (
	"fmt"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

// NewFromMode builds a terminal UI implementation from a user-facing mode.
// There are two: the hybrid TUI (default) and the classic CLI.
func NewFromMode(cfg *config.Config) (UI, error) {
	mode := ""
	if cfg != nil {
		mode = cfg.UI
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "tui", "hybrid":
		return NewHybrid(cfg), nil
	case "plain", "cli":
		return NewPlain(cfg), nil
	default:
		return nil, fmt.Errorf("invalid ui mode %q: expected cli or tui", mode)
	}
}
