package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/safety"
)

// validationResult holds a user-facing error summary and optional extra hints
// for the model (assistant) that should not clutter the user-visible output.
type validationResult struct {
	UserError      string
	AssistantHints string
}

func (r validationResult) IsError() bool { return r.UserError != "" }

// validateExistingFileForRead checks path before opening an existing file (Read,
// Edit, NotebookEdit). Returns a non-empty validationResult if the path is bad.
func validateExistingFileForRead(path string) validationResult {
	return validateExistingFileForReadWithin(path, "")
}

// validateExistingFileForReadWithin is validateExistingFileForRead with the
// session workspace root. A symlinked parent directory is allowed only when it
// resolves inside that root, so projects with legitimate in-repo symlinked
// folders keep working while escapes are still refused. An empty root keeps the
// strict behavior used by standalone tool tests.
func validateExistingFileForReadWithin(path, root string) validationResult {
	path = strings.TrimSpace(path)
	if path == "" {
		return validationResult{UserError: "PATH ERROR: path is empty.", AssistantHints: assistantPathHints(path, "read", nil)}
	}
	if !filepath.IsAbs(path) {
		return validationResult{UserError: fmt.Sprintf("PATH ERROR: %q is not absolute and does not exist under the session working directory.", path), AssistantHints: assistantPathHints(path, "read", nil)}
	}
	if safety.IsProtectedPath(path) {
		return validationResult{UserError: "path is protected"}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return validationResult{UserError: fmt.Sprintf("PATH ERROR: cannot access path: %v.", err), AssistantHints: assistantPathHints(path, "read", err)}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return validationResult{UserError: "refusing to read symlink"}
	}
	if info.IsDir() {
		return validationResult{UserError: "PATH ERROR: path is a directory; expected a file.", AssistantHints: assistantPathHints(path, "read", nil)}
	}
	parent := filepath.Dir(path)
	if pst, perr := os.Lstat(parent); perr == nil && pst.Mode()&os.ModeSymlink != 0 {
		if !symlinkTargetWithinRoot(parent, root) {
			return validationResult{UserError: "refusing to read through symlink parent directory"}
		}
	} else if perr == nil && root != "" && containsSymlinkComponent(parent) && !symlinkTargetWithinRoot(parent, root) {
		return validationResult{UserError: "refusing to read through symlink parent directory"}
	}
	return validationResult{}
}

// validateWriteTargetPath checks path before Write (file may not exist yet).
func validateWriteTargetPath(path string) validationResult {
	return validateWriteTargetPathWithin(path, "")
}

// validateWriteTargetPathWithin is validateWriteTargetPath with the session
// workspace root for symlink-parent handling (see validateExistingFileForReadWithin).
func validateWriteTargetPathWithin(path, root string) validationResult {
	path = strings.TrimSpace(path)
	if path == "" {
		return validationResult{UserError: "PATH ERROR: path is empty.", AssistantHints: assistantPathHints(path, "write", nil)}
	}
	if !filepath.IsAbs(path) {
		return validationResult{UserError: fmt.Sprintf("PATH ERROR: %q is not absolute and cannot be anchored to the session working directory.", path), AssistantHints: assistantPathHints(path, "write", nil)}
	}
	if safety.IsProtectedPath(path) {
		return validationResult{UserError: "path is protected"}
	}
	if _, err := filepath.Abs(path); err != nil {
		return validationResult{UserError: fmt.Sprintf("PATH ERROR: invalid path: %v.", err), AssistantHints: assistantPathHints(path, "write", err)}
	}

	parent := filepath.Dir(path)
	pst, perr := os.Lstat(parent)
	if perr == nil {
		if pst.Mode()&os.ModeSymlink != 0 {
			if !symlinkTargetWithinRoot(parent, root) {
				return validationResult{UserError: "refusing to write through symlink parent directory"}
			}
		} else {
			if root != "" && containsSymlinkComponent(parent) && !symlinkTargetWithinRoot(parent, root) {
				return validationResult{UserError: "refusing to write through symlink parent directory"}
			}
			if !pst.IsDir() {
				return validationResult{UserError: fmt.Sprintf("PATH ERROR: parent %q is not a directory.", parent), AssistantHints: assistantPathHints(parent, "write parent", nil)}
			}
		}
	} else if !errors.Is(perr, os.ErrNotExist) {
		return validationResult{UserError: fmt.Sprintf("PATH ERROR: cannot access parent directory %q: %v.", parent, perr), AssistantHints: assistantPathHints(parent, "write parent", perr)}
	} else if root != "" && containsSymlinkComponent(parent) && !symlinkTargetWithinRoot(parent, root) {
		return validationResult{UserError: "refusing to write through symlink parent directory"}
	}

	info, err := os.Lstat(path)
	if err == nil {
		if info.IsDir() {
			return validationResult{UserError: "PATH ERROR: file_path is a directory; Write expects a regular file path.", AssistantHints: assistantPathHints(path, "write", nil)}
		}
		return validationResult{}
	}
	if !errors.Is(err, os.ErrNotExist) {
		return validationResult{UserError: fmt.Sprintf("PATH ERROR: cannot access path: %v.", err), AssistantHints: assistantPathHints(path, "write", err)}
	}
	return validationResult{}
}

// containsSymlinkComponent reports whether any component of path below the
// filesystem root is a symlink. Missing tail components stop the check.
func containsSymlinkComponent(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	clean := filepath.Clean(abs)
	vol := filepath.VolumeName(clean)
	rest := strings.TrimPrefix(clean[len(vol):], string(os.PathSeparator))
	cur := vol + string(os.PathSeparator)
	for _, part := range strings.Split(rest, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// symlinkTargetWithinRoot reports whether path (possibly containing a symlink)
// resolves to a location inside root. Empty root means not allowed, preserving
// the strict standalone-tool behavior.
func symlinkTargetWithinRoot(path, root string) bool {
	root = strings.TrimSpace(root)
	if root == "" {
		return false
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil || rootReal == "" {
		rootReal = filepath.Clean(rootAbs)
	}
	probe := path
	for {
		if resolved, err := filepath.EvalSymlinks(probe); err == nil {
			resolved = filepath.Clean(resolved)
			rel, rerr := filepath.Rel(rootReal, resolved)
			if rerr != nil {
				return false
			}
			return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return false
		}
		probe = parent
	}
}

// ValidatePathWithinRoot resolves raw against root and rejects lexical escapes
// and any symlink component strictly below root (avoiding false positives on
// platform root symlinks such as /var -> /private/var).
func ValidatePathWithinRoot(root, raw string) (string, error) {
	rootAbs, err := filepath.Abs(strings.TrimSpace(root))
	if err != nil {
		return "", err
	}
	rootAbs = filepath.Clean(rootAbs)
	rootCanon := rootAbs
	if eval, err := filepath.EvalSymlinks(rootAbs); err == nil && eval != "" {
		rootCanon = filepath.Clean(eval)
	}
	p := strings.TrimSpace(raw)
	if p == "" {
		return rootAbs, nil
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(rootAbs, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	rel, err := filepath.Rel(rootAbs, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		// Allow paths already given using the canonicalized root prefix.
		relCanon, cerr := filepath.Rel(rootCanon, abs)
		if cerr != nil || relCanon == ".." || strings.HasPrefix(relCanon, ".."+string(os.PathSeparator)) {
			return "", fmt.Errorf("path %q escapes workspace %s", raw, rootAbs)
		}
		rel = relCanon
		abs = filepath.Join(rootAbs, rel)
	}
	if rel != "." {
		cur := rootAbs
		for _, part := range strings.Split(rel, string(os.PathSeparator)) {
			if part == "" || part == "." {
				continue
			}
			cur = filepath.Join(cur, part)
			info, lerr := os.Lstat(cur)
			if lerr != nil {
				if errors.Is(lerr, os.ErrNotExist) {
					break
				}
				return "", lerr
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("path %q traverses symlink %s", raw, cur)
			}
		}
	}
	return abs, nil
}

func agentPathPreamble(summary string) string {
	return "PATH ERROR: " + summary + ".\n\n"
}

// assistantPathHints adds stable guidance for the model when paths are wrong,
// without assuming a specific stack (Godot, Unity, etc.).
func assistantPathHints(path string, ctx string, osErr error) string {
	var b strings.Builder
	b.WriteString("For the assistant (fix the path and retry):\n")
	b.WriteString("- Paths resolve against the session working directory: pass a relative path\n")
	b.WriteString("  (e.g. src/main.go) for files inside the session, and a full path only for\n")
	b.WriteString("  files outside it (from Glob, Grep, or earlier tool output).\n")
	if strings.Contains(path, "://") {
		b.WriteString("- The path contains \"://\" (URL or engine resource scheme). Those are not OS paths here; resolve to the actual file path on disk.\n")
	}
	if osErr != nil && errors.Is(osErr, os.ErrNotExist) {
		b.WriteString("- Nothing exists at this location; re-check spelling, directory, and drive letter.\n")
	}
	if ctx != "" {
		b.WriteString(fmt.Sprintf("- Context: %s.\n", ctx))
	}
	b.WriteString("- If unsure, run Glob with a pattern such as **/filename before Read or Edit.\n")
	return b.String()
}
