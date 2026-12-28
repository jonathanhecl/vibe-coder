package config

import (
	"fmt"

	"github.com/jonathanhecl/vibe-coder/internal/sandbox"
)

// SandboxConfig controls OS-level sandboxing applied to shell commands and
// auto-tests. Precedence follows the global settings order:
// defaults < config file < env < CLI.
type SandboxConfig struct {
	// Mode is "auto" (default: use Seatbelt/bwrap when available, degrade
	// gracefully otherwise), "on" (fail closed if unavailable), or "off".
	Mode string
	// WritePaths lists extra directories/files that sandboxed commands may
	// write to beyond Workspace and TempDir.
	WritePaths []string
}

const defaultSandboxMode = string(sandbox.ModeAuto)

// EffectiveMode returns the normalized sandbox mode ("off"|"auto"|"on").
func (s SandboxConfig) EffectiveMode() string {
	if mode, ok := sandbox.NormalizeMode(s.Mode); ok {
		return string(mode)
	}
	return defaultSandboxMode
}

func parseSandboxMode(raw, source string) (string, error) {
	mode, ok := sandbox.NormalizeMode(raw)
	if !ok {
		return "", fmt.Errorf("invalid %s value %q (expected auto|on|off)", source, raw)
	}
	return string(mode), nil
}
