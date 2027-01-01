package tools

import (
	"fmt"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

// virtualRootFor returns the virtual workspace root when the session was
// started with /sandbox.
func virtualRootFor(cfg *config.Config) (string, bool) {
	if cfg == nil || !cfg.VirtualSandbox {
		return "", false
	}
	root := strings.TrimSpace(cfg.VirtualRoot)
	if root == "" {
		root = strings.TrimSpace(cfg.Cwd)
	}
	if root == "" {
		return "", false
	}
	return root, true
}

// confineVirtualPath maps a path into the virtual workspace and refuses any
// lexical escape or symlink that leaves it. Relative paths resolve against the
// virtual root so every file tool behaves the same.
func confineVirtualPath(cfg *config.Config, raw string) (string, validationResult) {
	root, ok := virtualRootFor(cfg)
	if !ok {
		return raw, validationResult{}
	}
	p := strings.TrimSpace(raw)
	if p == "" {
		return p, validationResult{UserError: "PATH ERROR: path is empty."}
	}
	abs, err := ValidatePathWithinRoot(root, p)
	if err != nil {
		return "", validationResult{
			UserError: fmt.Sprintf("SANDBOX ESCAPE: %q is outside the virtual workspace.", raw),
			AssistantHints: "This is a virtual sandbox session. Only paths inside the virtual workspace are accessible; " +
				"host disks, /mnt, /media, /home, /etc, /proc and devices are not available. Use relative paths or paths inside " + root + ".",
		}
	}
	return abs, validationResult{}
}
