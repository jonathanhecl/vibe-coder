package agent

import (
	"os"
	"runtime"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/prompt"
	"github.com/jonathanhecl/vibe-coder/internal/skills"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

// stableSystemCacheKey fingerprints inputs that affect the stable portion of
// the system prompt (base prompt, pinned session context, vision line, tools
// block, skills block). The model name is included because the vision line
// (and therefore the stable body) depends on the active model.
func stableSystemCacheKey(cfg *config.Config, reg *tools.Registry, contextFingerprint string, xmlMode, offline bool) string {
	parts := []string{
		runtime.GOOS + "/" + runtime.GOARCH,
		shellEnvFingerprint(),
		strings.TrimSpace(contextFingerprint),
		"xml=" + boolFlag(xmlMode),
		"offline=" + boolFlag(offline),
	}
	if cfg != nil {
		parts = append(parts,
			strings.TrimSpace(cfg.Cwd),
			strings.TrimSpace(cfg.Soul),
			visionFingerprint(cfg),
			prompt.InstructionsDiskKey(cfg.Cwd),
			skills.DiskKey(cfg),
		)
	}
	if reg != nil {
		parts = append(parts, strings.Join(reg.Names(), ","))
	}
	return strings.Join(parts, "\x1e")
}

func boolFlag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func shellEnvFingerprint() string {
	sh := strings.TrimSpace(os.Getenv("SHELL"))
	cs := strings.TrimSpace(os.Getenv("COMSPEC"))
	return sh + "|" + cs
}

// visionFingerprint covers the vision line inputs so model switches and
// capability updates invalidate the cached system prompt.
func visionFingerprint(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	available, known, sideVis := "0", "0", "0"
	if cfg.VisionAvailable {
		available = "1"
	}
	if cfg.VisionKnown {
		known = "1"
	}
	if cfg.SidecarVisionAvailable {
		sideVis = "1"
	}
	visionRole := strings.TrimSpace(cfg.RoleModelName(config.RoleVision))
	sideModel := strings.TrimSpace(cfg.SidecarModel)
	sideFallback := boolFlag(cfg.SidecarUsesMain())
	return strings.TrimSpace(cfg.Model) + "|" + available + known + "|" + visionRole + "|" + sideModel + "|" + sideVis + "|" + sideFallback
}
