package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildVirtualBwrapArgs(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	args, err := BuildVirtualBwrapArgs(Policy{Virtual: true, Workspace: ws}, "sh", "-c", "echo ok")
	if err != nil {
		t.Fatalf("BuildVirtualBwrapArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--unshare-all", "--share-net", "--tmpfs /", "--ro-bind /usr /usr",
		"--proc /proc", "--dev /dev", "--bind " + ws + " " + ws, "--chdir " + ws,
		"-- sh -c echo ok",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in virtual bwrap args: %s", want, joined)
		}
	}
	if strings.Contains(joined, "--ro-bind / /") {
		t.Fatalf("virtual sandbox must not bind the host root: %s", joined)
	}
	for _, forbidden := range []string{"/home", "/mnt", "/media", "/sys"} {
		for _, arg := range args {
			if arg == forbidden {
				t.Fatalf("virtual sandbox exposed host directory %s: %s", forbidden, joined)
			}
		}
	}

	offline, err := BuildVirtualBwrapArgs(Policy{Virtual: true, Workspace: ws, DenyNetwork: true}, "true")
	if err != nil {
		t.Fatalf("offline build: %v", err)
	}
	if strings.Contains(strings.Join(offline, " "), "--share-net") {
		t.Fatalf("offline virtual sandbox must not share network")
	}
}

func TestVirtualSandboxLiveEnforcement(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live virtual sandbox test in -short mode")
	}
	if ok, reason := VirtualSupported(); !ok {
		t.Skipf("virtual sandbox unavailable: %s", reason)
	}
	ws := t.TempDir()
	policy := Policy{Virtual: true, Mode: ModeOn, Workspace: ws, TempDir: filepath.Join(ws, ".vibe-tmp")}
	cmd, sandboxed, err := Command(context.Background(), policy, "sh", "-c",
		"test ! -e /mnt && test ! -e /sys && test ! -e /home && test ! -e /etc/passwd && cat /etc/hosts >/dev/null && echo inside > created.txt && pwd")
	if err != nil || !sandboxed {
		t.Fatalf("Command: sandboxed=%t err=%v", sandboxed, err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("virtual command failed: %v (%s)", err, string(out))
	}
	if strings.TrimSpace(string(out)) != ws {
		t.Fatalf("expected cwd %q inside sandbox, got %q", ws, string(out))
	}
	data, err := os.ReadFile(filepath.Join(ws, "created.txt"))
	if err != nil || strings.TrimSpace(string(data)) != "inside" {
		t.Fatalf("workspace file not persisted from sandbox: %q err=%v", data, err)
	}
	// The virtual /etc/hosts is readable/needed for networking, but host user
	// data and block devices are not present.
	cmd, _, err = Command(context.Background(), policy, "sh", "-c", "ls /dev | grep -E '^(sd|nvme|vd)' || true; cat /etc/passwd 2>/dev/null || true")
	if err != nil {
		t.Fatal(err)
	}
	out, _ = cmd.CombinedOutput()
	if strings.Contains(string(out), "root:") || strings.Contains(string(out), "nvme") {
		t.Fatalf("host passwd/block device leaked into virtual sandbox: %q", string(out))
	}
}
