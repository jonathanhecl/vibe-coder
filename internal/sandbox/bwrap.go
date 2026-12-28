package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// BuildBwrapArgs builds the bubblewrap argument list enforcing the provided
// Policy on Linux.
func BuildBwrapArgs(policy Policy, name string, args ...string) ([]string, error) {
	out := []string{
		"--die-with-parent",
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
	}

	for _, root := range writableRoots(policy) {
		if err := validateBwrapPath(root); err != nil {
			return nil, err
		}
		if _, err := os.Stat(root); err != nil {
			continue
		}
		out = append(out, "--bind", root, root)
	}

	wsCanon := resolveCanonicalPath(policy.Workspace)
	// Protect sensitive workspace files even inside a writable workspace mount,
	// matching macOS Seatbelt's last-match-wins write denials.
	if wsCanon != "" {
		for _, protected := range []string{
			filepath.Join(wsCanon, ".git", "hooks"),
			filepath.Join(wsCanon, "vibe-coder.env"),
		} {
			if err := validateBwrapPath(protected); err != nil {
				return nil, err
			}
			if _, err := os.Stat(protected); err == nil {
				out = append(out, "--ro-bind", protected, protected)
			}
		}
	}
	seenDeny := map[string]struct{}{}
	for _, raw := range effectiveDenyReadPaths(policy) {
		canon := resolveCanonicalPath(raw)
		if canon == "" {
			continue
		}
		if _, dup := seenDeny[canon]; dup {
			continue
		}
		if wsCanon != "" && isSameOrSubpath(wsCanon, canon) {
			continue
		}
		if err := validateBwrapPath(canon); err != nil {
			return nil, err
		}
		info, err := os.Stat(canon)
		if err != nil {
			continue
		}
		seenDeny[canon] = struct{}{}
		if info.IsDir() {
			out = append(out, "--tmpfs", canon)
		} else {
			out = append(out, "--ro-bind", "/dev/null", canon)
		}
	}

	if policy.DenyNetwork {
		out = append(out, "--unshare-net")
	}

	out = append(out, "--", name)
	out = append(out, args...)
	return out, nil
}

func validateBwrapPath(p string) error {
	if strings.ContainsRune(p, '\x00') {
		return fmt.Errorf("sandbox path contains null byte: %q", p)
	}
	return nil
}
