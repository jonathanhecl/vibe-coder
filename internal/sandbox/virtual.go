package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// BuildVirtualBwrapArgs builds a bubblewrap invocation whose root is a fresh
// tmpfs. Only read-only runtime directories/binaries, minimal network/TLS
// configuration, a fresh /proc and minimal /dev are mounted; the host home,
// mounted disks, /mnt, /media, /sys and block devices never appear. The virtual
// workspace is bind-mounted read-write at the same path so absolute paths shown
// to the model stay consistent between the Go tools and shell commands.
func BuildVirtualBwrapArgs(policy Policy, name string, args ...string) ([]string, error) {
	ws := resolveCanonicalPath(policy.Workspace)
	if ws == "" || ws == string(filepath.Separator) {
		return nil, fmt.Errorf("virtual sandbox requires a workspace directory")
	}
	if info, err := os.Stat(ws); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("virtual sandbox workspace is not a directory: %s", ws)
	}

	out := []string{"--die-with-parent", "--unshare-all"}
	if !policy.DenyNetwork {
		out = append(out, "--share-net")
	}
	// Start from an empty tmpfs root: no host disk is visible unless explicitly
	// bound below.
	out = append(out, "--tmpfs", "/")

	// Runtime binaries and shared libraries (read-only). /usr is the usr-merge
	// root on modern Linux; /bin, /sbin, /lib* are recreated as symlinks or
	// read-only binds exactly like the host so `sh`, `curl`, `git`, `go`, etc.
	// can run without exposing user data.
	for _, dir := range []string{"/usr"} {
		if _, err := os.Stat(dir); err == nil {
			out = append(out, "--ro-bind", dir, dir)
		}
	}
	for _, link := range []string{"/bin", "/sbin", "/lib", "/lib64", "/lib32"} {
		info, err := os.Lstat(link)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if target, err := os.Readlink(link); err == nil && target != "" {
				out = append(out, "--symlink", target, link)
				continue
			}
		}
		out = append(out, "--ro-bind", link, link)
	}

	// Minimal read-only system configuration needed for DNS, TLS/HTTPS and
	// localhost resolution. Nothing else from /etc is exposed.
	out = append(out, "--dir", "/etc")
	for _, dest := range []string{
		"/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf", "/etc/gai.conf",
		"/etc/localtime", "/etc/ssl", "/etc/pki", "/etc/ca-certificates",
	} {
		src, ok := bindableVirtualSource(dest)
		if !ok {
			continue
		}
		out = append(out, "--ro-bind", src, dest)
	}

	out = append(out, "--proc", "/proc", "--dev", "/dev")

	// Create parent directories for the workspace path inside the tmpfs root,
	// then bind the ephemeral workspace read-write at the same absolute path.
	for _, dir := range virtualParentDirs(ws) {
		out = append(out, "--dir", dir)
	}
	out = append(out, "--dir", ws)
	out = append(out, "--bind", ws, ws)
	// A normal /tmp path exists inside the virtual root as writable tmpfs, but
	// commands are steered to policy.TempDir under the workspace by AdjustEnv.
	if !isSameOrSubpath("/tmp", ws) && !isSameOrSubpath(ws, "/tmp") {
		out = append(out, "--dir", "/tmp")
	}
	out = append(out, "--chdir", ws)
	out = append(out, "--", name)
	out = append(out, args...)
	return out, nil
}

func bindableVirtualSource(dest string) (string, bool) {
	info, err := os.Lstat(dest)
	if err != nil {
		return "", false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(dest)
		if err != nil {
			return "", false
		}
		if _, err := os.Stat(resolved); err != nil {
			return "", false
		}
		return resolved, true
	}
	return dest, true
}

// virtualParentDirs returns the ancestor directories of ws, from just below /
// down to the parent of ws, skipping the virtual /dev and /proc mount points
// (children under them, such as /dev/shm, are still created).
func virtualParentDirs(ws string) []string {
	clean := filepath.Clean(ws)
	parent := filepath.Dir(clean)
	if parent == clean || parent == string(filepath.Separator) {
		return nil
	}
	var parts []string
	cur := parent
	for cur != string(filepath.Separator) && cur != "." && cur != "" {
		parts = append(parts, cur)
		next := filepath.Dir(cur)
		if next == cur {
			break
		}
		cur = next
	}
	var out []string
	for i := len(parts) - 1; i >= 0; i-- {
		d := parts[i]
		if d == "/dev" || d == "/proc" || d == "/sys" {
			continue
		}
		out = append(out, d)
	}
	return out
}

// VirtualWorkspaceSummary describes what is visible inside the virtual root
// for docs/status; kept beside the builder so the list stays in sync.
func VirtualWorkspaceSummary() string {
	return strings.Join([]string{"virtual tmpfs root", "read-only runtime binaries (/usr)", "ephemeral workspace", "minimal /etc networking/TLS", "isolated /proc and minimal /dev", "no host home, /mnt, disks, /sys or block devices"}, "; ")
}
