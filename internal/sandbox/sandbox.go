// Package sandbox applies OS-level execution isolation (macOS Seatbelt via
// sandbox-exec, Linux bubblewrap via bwrap) to child commands launched by the
// agent. It is intentionally decoupled from internal/config.
package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/logger"
)

// Mode controls whether OS-level sandboxing is applied to child commands.
type Mode string

const (
	ModeOff  Mode = "off"
	ModeAuto Mode = "auto"
	ModeOn   Mode = "on"
)

// Backend identifies the OS sandbox mechanism available at runtime.
type Backend string

const (
	BackendNone     Backend = "none"
	BackendSeatbelt Backend = "seatbelt"
	BackendBwrap    Backend = "bwrap"
)

// Status describes the effective sandbox state for a given mode.
type Status struct {
	Mode      Mode
	Backend   Backend
	Available bool
	Active    bool
	Reason    string
}

// Policy defines filesystem and network boundaries for a sandboxed command.
type Policy struct {
	Mode Mode
	// Virtual confines the command to an ephemeral in-memory filesystem:
	// only the virtual workspace (and minimal read-only runtime files) exist,
	// no host home, mounted disks, /sys or block devices are visible. Requires
	// bubblewrap on Linux and fails closed when unavailable.
	Virtual         bool
	Workspace       string
	TempDir         string
	ExtraWritePaths []string
	// DenyReadPaths blocks reading sensitive paths. When nil, DefaultDenyReadPaths
	// is used; pass an empty non-nil slice to deny nothing.
	DenyReadPaths []string
	ConfigDir     string
	DenyNetwork   bool
}

// NormalizeMode parses a user-supplied mode string into a canonical Mode.
// An empty string normalizes to ModeAuto.
func NormalizeMode(raw string) (Mode, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return ModeAuto, true
	case "on", "strict", "true", "enable", "enabled", "1":
		return ModeOn, true
	case "off", "false", "disable", "disabled", "0":
		return ModeOff, true
	default:
		return "", false
	}
}

// DefaultDenyReadPaths returns sensitive user and system paths that sandboxed
// commands should not read by default.
func DefaultDenyReadPaths(configDir string) []string {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		home = strings.TrimSpace(home)
		paths = append(paths,
			filepath.Join(home, ".ssh"),
			filepath.Join(home, ".aws"),
			filepath.Join(home, ".gnupg"),
			filepath.Join(home, ".kube"),
			filepath.Join(home, ".config", "gcloud"),
			filepath.Join(home, ".config", "gh"),
			filepath.Join(home, ".docker"),
			filepath.Join(home, ".netrc"),
			filepath.Join(home, ".npmrc"),
			filepath.Join(home, ".pypirc"),
		)
	}
	paths = append(paths, "/etc/shadow", "/etc/sudoers")
	if cfg := strings.TrimSpace(configDir); cfg != "" {
		paths = append(paths, cfg)
	}
	return paths
}

var (
	probeOnce    sync.Once
	probeBackend Backend
	probeReason  string
	probeBin     string

	warnOnce sync.Once

	// probeOverride lets unit tests mock backend availability deterministically.
	probeOverride func() (Backend, string)
)

// Probe detects whether a usable OS sandbox backend exists in the current
// environment. The result is cached for the lifetime of the process.
func Probe() (Backend, string) {
	if probeOverride != nil {
		return probeOverride()
	}
	probeOnce.Do(func() {
		probeBackend, probeBin, probeReason = detectBackend()
	})
	return probeBackend, probeReason
}

// VirtualSupported reports whether the host can run a full virtual-filesystem
// sandbox (bubblewrap on Linux). Unlike ordinary mode=auto, virtual sessions
// fail closed: a host without a supported backend cannot safely isolate them.
func VirtualSupported() (bool, string) {
	backend, reason := Probe()
	if backend == BackendBwrap {
		return true, ""
	}
	if reason == "" {
		reason = fmt.Sprintf("backend %q cannot hide the host filesystem", backend)
	}
	return false, reason
}

func detectBackend() (Backend, string, string) {
	switch runtime.GOOS {
	case "darwin":
		bin := "/usr/bin/sandbox-exec"
		if _, err := os.Stat(bin); err != nil {
			found, lookErr := exec.LookPath("sandbox-exec")
			if lookErr != nil {
				return BackendNone, "", "sandbox-exec not found"
			}
			bin = found
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "-p", "(version 1)(allow default)", "/usr/bin/true")
		out, err := cmd.CombinedOutput()
		if err != nil {
			detail := strings.TrimSpace(string(out))
			if detail == "" {
				detail = err.Error()
			}
			return BackendNone, "", fmt.Sprintf("sandbox-exec unavailable in current environment: %s", detail)
		}
		return BackendSeatbelt, bin, ""

	case "linux":
		bin, err := exec.LookPath("bwrap")
		if err != nil {
			return BackendNone, "", "bwrap not found"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "--ro-bind", "/", "/", "--dev", "/dev", "/bin/true")
		out, err := cmd.CombinedOutput()
		if err != nil {
			detail := strings.TrimSpace(string(out))
			if detail == "" {
				detail = err.Error()
			}
			return BackendNone, "", fmt.Sprintf("bwrap unavailable in current environment: %s", detail)
		}
		return BackendBwrap, bin, ""

	default:
		return BackendNone, "", fmt.Sprintf("no native OS sandbox backend on %s", runtime.GOOS)
	}
}

// EvaluateStatus reports the effective sandbox status for mode.
func EvaluateStatus(mode Mode) Status {
	if mode == "" {
		mode = ModeAuto
	}
	backend, reason := Probe()
	avail := backend != BackendNone
	return Status{
		Mode:      mode,
		Backend:   backend,
		Available: avail,
		Active:    mode != ModeOff && avail,
		Reason:    reason,
	}
}

// Command builds an exec.Cmd wrapped with the active OS sandbox backend when
// required by policy. The returned boolean reports whether OS sandboxing was
// applied. In ModeOn, an unavailable backend returns an error (fail closed).
func Command(ctx context.Context, policy Policy, name string, args ...string) (*exec.Cmd, bool, error) {
	if policy.Virtual {
		backend, reason := Probe()
		if backend != BackendBwrap {
			if reason == "" {
				reason = fmt.Sprintf("backend %q cannot hide the host filesystem", backend)
			}
			return nil, false, fmt.Errorf("virtual sandbox unavailable: %s", reason)
		}
		argsOut, err := BuildVirtualBwrapArgs(policy, name, args...)
		if err != nil {
			return nil, false, fmt.Errorf("build virtual bwrap args: %w", err)
		}
		bin := probeBin
		if bin == "" {
			bin = "bwrap"
		}
		return plainCommand(ctx, bin, argsOut...), true, nil
	}
	mode := policy.Mode
	if mode == "" || mode == ModeOff {
		return plainCommand(ctx, name, args...), false, nil
	}
	backend, reason := Probe()
	if backend == BackendNone {
		if mode == ModeOn {
			return nil, false, fmt.Errorf("OS sandbox required (mode=on) but unavailable: %s", reason)
		}
		warnOnce.Do(func() {
			logger.Infof("OS sandbox unavailable in auto mode (%s); running commands unsandboxed", reason)
		})
		return plainCommand(ctx, name, args...), false, nil
	}

	switch backend {
	case BackendSeatbelt:
		profile, err := BuildSeatbeltProfile(policy)
		if err != nil {
			return nil, false, fmt.Errorf("build seatbelt profile: %w", err)
		}
		bin := probeBin
		if bin == "" {
			bin = "/usr/bin/sandbox-exec"
		}
		wrappedArgs := make([]string, 0, 3+len(args))
		wrappedArgs = append(wrappedArgs, "-p", profile, name)
		wrappedArgs = append(wrappedArgs, args...)
		return plainCommand(ctx, bin, wrappedArgs...), true, nil

	case BackendBwrap:
		bwrapArgs, err := BuildBwrapArgs(policy, name, args...)
		if err != nil {
			return nil, false, fmt.Errorf("build bwrap args: %w", err)
		}
		bin := probeBin
		if bin == "" {
			bin = "bwrap"
		}
		return plainCommand(ctx, bin, bwrapArgs...), true, nil

	default:
		if mode == ModeOn {
			return nil, false, fmt.Errorf("OS sandbox required (mode=on) but backend %q is unsupported", backend)
		}
		return plainCommand(ctx, name, args...), false, nil
	}
}

func plainCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	if ctx != nil {
		return exec.CommandContext(ctx, name, args...)
	}
	return exec.Command(name, args...)
}

// AdjustEnv adapts a sanitized environment slice for a sandboxed command so
// temporary directories and Go's build cache stay within writable roots.
func AdjustEnv(env []string, policy Policy) []string {
	tempDir := strings.TrimSpace(policy.TempDir)
	if tempDir == "" {
		tempDir = os.TempDir()
	}
	tempDir = resolveCanonicalPath(tempDir)
	if tempDir == "" {
		return env
	}
	writable := writableRoots(policy)
	out := make([]string, len(env), len(env)+4)
	copy(out, env)

	seenTemp := map[string]bool{}
	seenGoCache := false
	for i, item := range out {
		key, val, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		switch key {
		case "TMPDIR", "TMP", "TEMP":
			seenTemp[key] = true
			if !isWithinAny(val, writable) {
				out[i] = key + "=" + tempDir
			}
		case "GOCACHE":
			seenGoCache = true
			if !isWithinAny(val, writable) {
				out[i] = "GOCACHE=" + filepath.Join(tempDir, "vibe-gocache")
			}
		}
	}
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		if !seenTemp[key] {
			out = append(out, key+"="+tempDir)
		}
	}
	if !seenGoCache {
		out = append(out, "GOCACHE="+filepath.Join(tempDir, "vibe-gocache"))
	}
	if policy.Virtual {
		ws := writableRoots(policy)
		home := ""
		if len(ws) > 0 {
			home = ws[0]
		}
		if home != "" {
			out = setEnvValue(out, "HOME", home)
			out = setEnvValue(out, "XDG_CONFIG_HOME", filepath.Join(home, ".config"))
			out = setEnvValue(out, "XDG_CACHE_HOME", filepath.Join(home, ".cache"))
			out = setEnvValue(out, "XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
			out = setEnvValue(out, "XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
			out = setEnvValue(out, "GOPATH", filepath.Join(home, "go"))
			out = setEnvValue(out, "GOMODCACHE", filepath.Join(home, "go", "pkg", "mod"))
		}
		out = setEnvValue(out, "GOCACHE", filepath.Join(tempDir, "vibe-gocache"))
		out = setEnvValue(out, "VIBE_SANDBOX_TMPDIR", tempDir)
	}
	return out
}

func setEnvValue(env []string, key, value string) []string {
	prefix := key + "="
	for i, item := range env {
		if strings.HasPrefix(item, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func effectiveDenyReadPaths(policy Policy) []string {
	if policy.DenyReadPaths != nil {
		return policy.DenyReadPaths
	}
	return DefaultDenyReadPaths(policy.ConfigDir)
}

func writableRoots(policy Policy) []string {
	var candidates []string
	if ws := strings.TrimSpace(policy.Workspace); ws != "" {
		candidates = append(candidates, ws)
	}
	tmp := strings.TrimSpace(policy.TempDir)
	if tmp == "" {
		tmp = os.TempDir()
	}
	if tmp != "" {
		candidates = append(candidates, tmp)
	}
	candidates = append(candidates, policy.ExtraWritePaths...)

	seen := map[string]struct{}{}
	out := make([]string, 0, len(candidates))
	for _, c := range candidates {
		canon := resolveCanonicalPath(c)
		if canon == "" {
			continue
		}
		if _, dup := seen[canon]; dup {
			continue
		}
		seen[canon] = struct{}{}
		out = append(out, canon)
	}
	return out
}

func isWithinAny(target string, roots []string) bool {
	target = resolveCanonicalPath(target)
	if target == "" {
		return false
	}
	for _, root := range roots {
		if isSameOrSubpath(target, root) {
			return true
		}
	}
	return false
}

// isSameOrSubpath reports whether child equals parent or resides beneath it.
func isSameOrSubpath(child, parent string) bool {
	if child == "" || parent == "" {
		return false
	}
	child = filepath.Clean(child)
	parent = filepath.Clean(parent)
	if child == parent {
		return true
	}
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// resolveCanonicalPath expands a leading ~, cleans the path, and resolves
// symlinks. For paths that do not exist yet, it resolves the deepest existing
// ancestor and re-appends the remaining suffix so macOS links like
// /var -> /private/var and /tmp -> /private/tmp are canonicalized properly.
func resolveCanonicalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs)
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}
