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
	Path     string // worktree repository root
	WorkDir  string // workspace directory inside Path (preserves monorepo subdir)
	Branch   string
}

// EffectiveWorkDir returns the scoped workspace directory inside the worktree,
// falling back to the worktree root if WorkDir is unset.
func (w *Worktree) EffectiveWorkDir() string {
	if w == nil {
		return ""
	}
	if strings.TrimSpace(w.WorkDir) != "" {
		return w.WorkDir
	}
	return w.Path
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
// When root is a subdirectory of a git repository, WorkDir preserves that
// relative subdirectory inside the created worktree.
func CreateWorktree(ctx context.Context, root, workerID string) (*Worktree, error) {
	safeID := sanitizeWorkerID(workerID)
	if safeID == "" {
		return nil, fmt.Errorf("invalid empty worktree worker id %q", workerID)
	}
	ensureGitExclude(ctx, root, WorktreeRootDir+"/")
	_, _ = runGit(ctx, root, "worktree", "prune")

	prefix, _ := runGit(ctx, root, "rev-parse", "--show-prefix")
	prefix = strings.TrimSpace(prefix)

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
	workDir := wtPath
	if prefix != "" {
		candidate := filepath.Clean(filepath.Join(wtPath, filepath.FromSlash(prefix)))
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			workDir = candidate
		}
	}
	return &Worktree{
		WorkerID: safeID,
		Path:     wtPath,
		WorkDir:  workDir,
		Branch:   branch,
	}, nil
}

// ApplyWorktree stages all changes inside wt, generates a binary-capable diff,
// validates it with `git apply --check`, and applies it unstaged to root. It
// returns the sorted list of changed relative paths. It never runs `--3way`
// against the live root index, so conflicting patches fail cleanly without
// writing conflict markers or modifying root's files or staging area.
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

	if err := applyGitPatch(ctx, root, patch, "--check"); err != nil {
		return nil, fmt.Errorf("apply worktree patch for %s failed (conflict): %w", wt.WorkerID, err)
	}
	if err := applyGitPatch(ctx, root, patch); err != nil {
		return nil, fmt.Errorf("apply worktree patch for %s failed (conflict): %w", wt.WorkerID, err)
	}
	return files, nil
}

// SaveWorktreePatch writes wt's staged/unstaged changes to a patch file under
// <root>/.vibe-swarm/<workerID>-conflict.patch so edits are recoverable after
// a conflict or cancellation.
func SaveWorktreePatch(ctx context.Context, root string, wt *Worktree) (string, error) {
	if wt == nil {
		return "", nil
	}
	if _, err := runGit(ctx, wt.Path, "add", "-A"); err != nil {
		return "", fmt.Errorf("stage worktree changes for %s: %w", wt.WorkerID, err)
	}
	patch, err := runGitBytes(ctx, wt.Path, "diff", "--cached", "--binary")
	if err != nil {
		return "", fmt.Errorf("diff worktree for %s: %w", wt.WorkerID, err)
	}
	if len(patch) == 0 {
		return "", nil
	}
	wtRoot := filepath.Join(root, WorktreeRootDir)
	if err := os.MkdirAll(wtRoot, 0o755); err != nil {
		return "", fmt.Errorf("create patch directory: %w", err)
	}
	safeID := sanitizeWorkerID(wt.WorkerID)
	if safeID == "" {
		safeID = "worker"
	}
	patchPath := filepath.Join(wtRoot, fmt.Sprintf("%s-conflict.patch", safeID))
	if err := os.WriteFile(patchPath, patch, 0o600); err != nil {
		return "", fmt.Errorf("write patch file: %w", err)
	}
	return patchPath, nil
}

// RemoveWorktree removes a temporary worktree and its branch on a best-effort
// basis, pruning the parent .vibe-swarm directory once empty.
func RemoveWorktree(ctx context.Context, root string, wt *Worktree) {
	removeWorktree(ctx, root, wt, true)
}

// RemoveWorktreeKeepBranch removes the temporary worktree directory while
// preserving its git branch (and any saved patch files) for recovery after a
// conflict or cancellation.
func RemoveWorktreeKeepBranch(ctx context.Context, root string, wt *Worktree) {
	removeWorktree(ctx, root, wt, false)
}

func removeWorktree(ctx context.Context, root string, wt *Worktree, deleteBranch bool) {
	if wt == nil {
		return
	}
	_, _ = runGit(ctx, root, "worktree", "remove", "--force", wt.Path)
	if deleteBranch && wt.Branch != "" {
		_, _ = runGit(ctx, root, "branch", "-D", wt.Branch)
	}
	wtRoot := filepath.Join(root, WorktreeRootDir)
	if entries, err := os.ReadDir(wtRoot); err == nil && len(entries) == 0 {
		_ = os.Remove(wtRoot)
	}
}

func ensureGitExclude(ctx context.Context, root, pattern string) {
	commonDir, err := runGit(ctx, root, "rev-parse", "--git-common-dir")
	if err != nil || commonDir == "" {
		return
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(root, commonDir)
	}
	excludePath := filepath.Join(commonDir, "info", "exclude")
	existing, err := os.ReadFile(excludePath)
	if err != nil && !os.IsNotExist(err) {
		return
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == strings.TrimSpace(pattern) {
			return
		}
	}
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return
	}
	var b strings.Builder
	b.Write(existing)
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(pattern)
	b.WriteByte('\n')
	_ = os.WriteFile(excludePath, []byte(b.String()), 0o644)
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
