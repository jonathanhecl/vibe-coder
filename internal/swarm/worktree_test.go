package swarm

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	run("init")
	if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte("line1\nline2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "base.txt")
	run("commit", "-m", "init")
	return dir
}

func TestWorktreeIsolationApplyAndCleanup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initTestRepo(t)
	if !IsGitRepo(ctx, repo) {
		t.Fatal("expected IsGitRepo true")
	}

	wt1, err := CreateWorktree(ctx, repo, "author-1")
	if err != nil {
		t.Fatalf("CreateWorktree 1: %v", err)
	}
	defer RemoveWorktree(ctx, repo, wt1)

	wt2, err := CreateWorktree(ctx, repo, "author-2")
	if err != nil {
		t.Fatalf("CreateWorktree 2: %v", err)
	}
	defer RemoveWorktree(ctx, repo, wt2)

	if err := os.WriteFile(filepath.Join(wt1.Path, "a.txt"), []byte("from author 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt2.Path, "b.txt"), []byte("from author 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	files1, err := ApplyWorktree(ctx, repo, wt1)
	if err != nil {
		t.Fatalf("ApplyWorktree 1: %v", err)
	}
	files2, err := ApplyWorktree(ctx, repo, wt2)
	if err != nil {
		t.Fatalf("ApplyWorktree 2: %v", err)
	}
	if len(files1) != 1 || files1[0] != "a.txt" || len(files2) != 1 || files2[0] != "b.txt" {
		t.Fatalf("unexpected applied files: %v %v", files1, files2)
	}

	RemoveWorktree(ctx, repo, wt1)
	RemoveWorktree(ctx, repo, wt2)

	if _, err := os.Stat(filepath.Join(repo, "a.txt")); err != nil {
		t.Fatalf("expected a.txt applied to repo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "b.txt")); err != nil {
		t.Fatalf("expected b.txt applied to repo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, WorktreeRootDir)); !os.IsNotExist(err) {
		t.Fatalf("expected %s cleaned up when empty, got err=%v", WorktreeRootDir, err)
	}
}

func TestWorktreeDetectsConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initTestRepo(t)

	wt1, err := CreateWorktree(ctx, repo, "author-1")
	if err != nil {
		t.Fatal(err)
	}
	defer RemoveWorktree(ctx, repo, wt1)

	wt2, err := CreateWorktree(ctx, repo, "author-2")
	if err != nil {
		t.Fatal(err)
	}
	defer RemoveWorktree(ctx, repo, wt2)

	if err := os.WriteFile(filepath.Join(wt1.Path, "base.txt"), []byte("author-1-edit\nline2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt2.Path, "base.txt"), []byte("author-2-edit\nline2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := ApplyWorktree(ctx, repo, wt1); err != nil {
		t.Fatalf("ApplyWorktree 1: %v", err)
	}
	if _, err := ApplyWorktree(ctx, repo, wt2); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("expected conflict error on overlapping edit, got %v", err)
	}
	data, err := os.ReadFile(filepath.Join(repo, "base.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "<<<<<<<") || string(data) != "author-1-edit\nline2\n" {
		t.Fatalf("root file corrupted on conflict: %q", string(data))
	}
	status, err := runGit(ctx, repo, "status", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(status, "UU ") || strings.HasPrefix(status, "M  ") {
		t.Fatalf("expected unstaged clean conflict state without UU or staged edits, got:\n%s", status)
	}
}

func TestWorktreeDirtyRootPreservedOnConflictAndStagedIndexUntouched(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initTestRepo(t)

	wt, err := CreateWorktree(ctx, repo, "author-dirty")
	if err != nil {
		t.Fatal(err)
	}
	defer RemoveWorktree(ctx, repo, wt)
	if err := os.WriteFile(filepath.Join(wt.Path, "base.txt"), []byte("worker-edit\nline2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Staged user conflict must NOT corrupt root with conflict markers or UU.
	if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("user-staged\nline2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repo, "add", "base.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyWorktree(ctx, repo, wt); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("expected conflict against staged user edit, got %v", err)
	}
	data, err := os.ReadFile(filepath.Join(repo, "base.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "user-staged\nline2\n" || strings.Contains(string(data), "<<<<<<<") {
		t.Fatalf("staged user file corrupted: %q", string(data))
	}
	status, _ := runGit(ctx, repo, "status", "--porcelain")
	if strings.Contains(status, "UU ") {
		t.Fatalf("index left unmerged on conflict: %s", status)
	}
}

func TestWorktreeMonorepoSubdirEmptyIDAndExclude(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initTestRepo(t)
	subdir := filepath.Join(repo, "services", "api")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subdir, "svc.go"), []byte("package api\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repo, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repo, "commit", "-m", "add subdir"); err != nil {
		t.Fatal(err)
	}

	if _, err := CreateWorktree(ctx, subdir, "..."); err == nil {
		t.Fatal("expected empty sanitized worker ID rejected")
	}

	wt, err := CreateWorktree(ctx, subdir, "author-sub")
	if err != nil {
		t.Fatalf("CreateWorktree subdir: %v", err)
	}
	defer RemoveWorktreeKeepBranch(ctx, subdir, wt)
	wantSuffix := filepath.Join("services", "api")
	if !strings.HasSuffix(wt.EffectiveWorkDir(), wantSuffix) {
		t.Fatalf("expected EffectiveWorkDir ending with %q, got %q", wantSuffix, wt.EffectiveWorkDir())
	}

	if err := os.WriteFile(filepath.Join(wt.EffectiveWorkDir(), "new.go"), []byte("package api\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	patchPath, err := SaveWorktreePatch(ctx, subdir, wt)
	if err != nil || patchPath == "" {
		t.Fatalf("SaveWorktreePatch failed: path=%q err=%v", patchPath, err)
	}
	if _, err := os.Stat(patchPath); err != nil {
		t.Fatalf("expected saved patch at %s: %v", patchPath, err)
	}

	exclude, err := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(exclude), WorktreeRootDir+"/") {
		t.Fatalf("expected %s/ in .git/info/exclude, got %q", WorktreeRootDir, string(exclude))
	}
	RemoveWorktreeKeepBranch(ctx, subdir, wt)
	if _, err := runGit(ctx, repo, "rev-parse", "--verify", wt.Branch); err != nil {
		t.Fatalf("expected branch %s preserved by RemoveWorktreeKeepBranch: %v", wt.Branch, err)
	}
	_, _ = runGit(ctx, repo, "branch", "-D", wt.Branch)
	_ = os.Remove(patchPath)
}

func TestIsGitRepoFalseForUnbornAndNonGit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	plain := t.TempDir()
	if IsGitRepo(ctx, plain) {
		t.Fatal("plain dir must not be reported as git repo")
	}
	unborn := t.TempDir()
	cmd := exec.Command("git", "-C", unborn, "init")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, string(out))
	}
	if IsGitRepo(ctx, unborn) {
		t.Fatal("unborn git repo (no HEAD) must return false")
	}
}
