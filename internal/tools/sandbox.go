package tools

import (
	"os"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/sandbox"
)

func sandboxPolicyFromConfig(cfg *config.Config) sandbox.Policy {
	if cfg == nil {
		return sandbox.Policy{Mode: sandbox.ModeOff}
	}
	tmp := strings.TrimSpace(cfg.LocalTempDir())
	if tmp == "" {
		tmp = os.TempDir()
	}
	return sandbox.Policy{
		Mode:            sandbox.Mode(cfg.Sandbox.EffectiveMode()),
		Virtual:         cfg.VirtualSandbox,
		Workspace:       cfg.Cwd,
		TempDir:         tmp,
		ExtraWritePaths: append([]string(nil), cfg.Sandbox.WritePaths...),
		ConfigDir:       cfg.ConfigDir,
		DenyNetwork:     cfg.Offline,
	}
}
