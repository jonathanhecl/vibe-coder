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
