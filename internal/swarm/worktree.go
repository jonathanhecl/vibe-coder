package swarm

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const WorktreeRootDir = ".vibe-swarm"

// Worktree tracks one temporary git worktree created for an author worker.
type Worktree struct {
	WorkerID string
	Path     string
	Branch   string
}

// IsGitRepo reports whether root is inside a git working tree with a valid HEAD
// commit (worktrees require at least one commit).
func IsGitRepo(ctx context.Context, root string) bool {
	if strings.TrimSpace(root) == "" {
		return false
	}
	if _, err := runGit(ctx, root, "rev-parse", "--is-inside-work-tree"); err != nil {
		return false
	}
	if _, err := runGit(ctx, root, "rev-parse", "--verify", "HEAD"); err != nil {
		return false
	}
	return true
}

// CreateWorktree creates an isolated git worktree under <root>/.vibe-swarm/<workerID>
// branched from HEAD so concurrent authors never overwrite each other's files.
func CreateWorktree(ctx context.Context, root, workerID string) (*Worktree, error) {
	safeID := sanitizeWorkerID(workerID)
	wtRoot := filepath.Join(root, WorktreeRootDir)
	if err := os.MkdirAll(wtRoot, 0o755); err != nil {
		return nil, fmt.Errorf("create swarm worktree root: %w", err)
	}
	wtPath := filepath.Join(wtRoot, safeID)
	_ = os.RemoveAll(wtPath)
	branch := fmt.Sprintf("vibe-swarm/%s-%d", safeID, time.Now().UnixNano())
	if _, err := runGit(ctx, root, "worktree", "add", "-b", branch, wtPath, "HEAD"); err != nil {
		return nil, fmt.Errorf("create git worktree for %s: %w", safeID, err)
	}
	return &Worktree{
		WorkerID: safeID,
		Path:     wtPath,
		Branch:   branch,
	}, nil
}

// ApplyWorktree stages all changes inside wt, generates a binary-capable diff,
// and applies it cleanly back to root. It returns the sorted list of changed
// relative paths. Conflicting patches fail with an error without corrupting root.
func ApplyWorktree(ctx context.Context, root string, wt *Worktree) ([]string, error) {
	if wt == nil {
		return nil, nil
	}
	if _, err := runGit(ctx, wt.Path, "add", "-A"); err != nil {
		return nil, fmt.Errorf("stage worktree changes for %s: %w", wt.WorkerID, err)
	}
	namesOut, err := runGit(ctx, wt.Path, "diff", "--cached", "--name-only")
	if err != nil {
		return nil, fmt.Errorf("list worktree changes for %s: %w", wt.WorkerID, err)
	}
	files := nonEmptyLines(namesOut)
	if len(files) == 0 {
		return nil, nil
	}
	sort.Strings(files)

	patch, err := runGitBytes(ctx, wt.Path, "diff", "--cached", "--binary")
	if err != nil {
		return nil, fmt.Errorf("diff worktree for %s: %w", wt.WorkerID, err)
	}
	if len(patch) == 0 {
		return files, nil
	}

	if err := applyGitPatch(ctx, root, patch, "--3way"); err != nil {
		if err2 := applyGitPatch(ctx, root, patch); err2 != nil {
			return nil, fmt.Errorf("apply worktree patch for %s failed (conflict): %w", wt.WorkerID, err)
		}
	}
	return files, nil
}

// RemoveWorktree removes a temporary worktree and its branch on a best-effort
// basis, pruning the parent .vibe-swarm directory once empty.
func RemoveWorktree(ctx context.Context, root string, wt *Worktree) {
	if wt == nil {
		return
	}
	_, _ = runGit(ctx, root, "worktree", "remove", "--force", wt.Path)
	if wt.Branch != "" {
		_, _ = runGit(ctx, root, "branch", "-D", wt.Branch)
	}
	wtRoot := filepath.Join(root, WorktreeRootDir)
	if entries, err := os.ReadDir(wtRoot); err == nil && len(entries) == 0 {
		_ = os.Remove(wtRoot)
	}
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := runGitBytes(ctx, dir, args...)
	return strings.TrimSpace(string(out)), err
}

func runGitBytes(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmdArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

func applyGitPatch(ctx context.Context, root string, patch []byte, extraArgs ...string) error {
	args := append([]string{"-C", root, "apply"}, extraArgs...)
	args = append(args, "--whitespace=nowarn", "-")
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdin = bytes.NewReader(patch)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
