package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		want Mode
		ok   bool
	}{
		{"", ModeAuto, true},
		{"auto", ModeAuto, true},
		{" AUTO ", ModeAuto, true},
		{"on", ModeOn, true},
		{"strict", ModeOn, true},
		{"true", ModeOn, true},
		{"enable", ModeOn, true},
		{"enabled", ModeOn, true},
		{"1", ModeOn, true},
		{"off", ModeOff, true},
		{"false", ModeOff, true},
		{"disable", ModeOff, true},
		{"disabled", ModeOff, true},
		{"0", ModeOff, true},
		{"maybe", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()
			got, ok := NormalizeMode(tc.raw)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("NormalizeMode(%q) = (%q, %t), want (%q, %t)", tc.raw, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestBuildSeatbeltProfile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	tmp := filepath.Join(root, "tmp")
	extra := filepath.Join(root, "extra")
	secretFile := filepath.Join(root, "secret.txt")
	secretDir := filepath.Join(root, "secrets")
	for _, dir := range []string{ws, tmp, extra, secretDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(secretFile, []byte("topsecret"), 0o600); err != nil {
		t.Fatal(err)
	}

	wsCanon := resolveCanonicalPath(ws)
	tmpCanon := resolveCanonicalPath(tmp)
	extraCanon := resolveCanonicalPath(extra)
	secretFileCanon := resolveCanonicalPath(secretFile)
	secretDirCanon := resolveCanonicalPath(secretDir)

	profile, err := BuildSeatbeltProfile(Policy{
		Mode:            ModeOn,
		Workspace:       ws,
		TempDir:         tmp,
		ExtraWritePaths: []string{extra},
		DenyReadPaths:   []string{secretFile, secretDir, root}, // root is ancestor of ws -> must be skipped
		DenyNetwork:     true,
	})
	if err != nil {
		t.Fatalf("BuildSeatbeltProfile: %v", err)
	}

	// Verify last-match-wins ordering.
	denyAllIdx := strings.Index(profile, "(deny file-write*)")
	allowWsIdx := strings.Index(profile, `(allow file-write* (subpath "`+wsCanon+`")`)
	denyHooksIdx := strings.Index(profile, `(deny file-write* (subpath "`+filepath.Join(wsCanon, ".git", "hooks")+`") (literal "`+filepath.Join(wsCanon, "vibe-coder.env")+`"))`)
	if denyAllIdx < 0 || allowWsIdx < 0 || denyHooksIdx < 0 {
		t.Fatalf("missing expected rules in profile:\n%s", profile)
	}
	if !(denyAllIdx < allowWsIdx && allowWsIdx < denyHooksIdx) {
		t.Fatalf("incorrect Seatbelt rule ordering:\n%s", profile)
	}
	if !strings.Contains(profile, `(subpath "`+tmpCanon+`")`) || !strings.Contains(profile, `(subpath "`+extraCanon+`")`) {
		t.Fatalf("missing temp/extra writable roots:\n%s", profile)
	}
	if !strings.Contains(profile, `(literal "`+secretFileCanon+`")`) || !strings.Contains(profile, `(subpath "`+secretDirCanon+`")`) {
		t.Fatalf("missing secret read denials:\n%s", profile)
	}
	if strings.Contains(profile, `(subpath "`+resolveCanonicalPath(root)+`")`) {
		t.Fatalf("workspace ancestor must not be denied:\n%s", profile)
	}
	if !strings.Contains(profile, "(deny network-outbound)") || !strings.Contains(profile, `localhost:*`) {
		t.Fatalf("missing offline network rules:\n%s", profile)
	}
}

func TestBuildSeatbeltProfileRejectsControlCharsAndEscapesQuotes(t *testing.T) {
	t.Parallel()
	if _, err := BuildSeatbeltProfile(Policy{Workspace: "/tmp/bad\npath"}); err == nil {
		t.Fatal("expected error for newline in path")
	}
	if _, err := BuildSeatbeltProfile(Policy{Workspace: "/tmp/bad\x00path"}); err == nil {
		t.Fatal("expected error for null byte in path")
	}
	profile, err := BuildSeatbeltProfile(Policy{Workspace: `/tmp/a"b`, DenyReadPaths: []string{}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(profile, `a\"b`) {
		t.Fatalf("expected quote to be escaped in profile:\n%s", profile)
	}
}

func TestBuildBwrapArgs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	tmp := filepath.Join(root, "tmp")
	hooksDir := filepath.Join(ws, ".git", "hooks")
	envFile := filepath.Join(ws, "vibe-coder.env")
	secretDir := filepath.Join(root, "ssh")
	secretFile := filepath.Join(root, "netrc")
	for _, d := range []string{ws, tmp, hooksDir, secretDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(envFile, []byte("MODEL=test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretFile, []byte("pw"), 0o600); err != nil {
		t.Fatal(err)
	}

	args, err := BuildBwrapArgs(Policy{
		Mode:          ModeOn,
		Workspace:     ws,
		TempDir:       tmp,
		DenyReadPaths: []string{secretDir, secretFile, root},
		DenyNetwork:   true,
	}, "sh", "-c", "echo ok")
	if err != nil {
		t.Fatalf("BuildBwrapArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	hooksCanon := resolveCanonicalPath(hooksDir)
	envCanon := resolveCanonicalPath(envFile)
	for _, want := range []string{
		"--die-with-parent",
		"--ro-bind / /",
		"--bind " + resolveCanonicalPath(ws) + " " + resolveCanonicalPath(ws),
		"--bind " + resolveCanonicalPath(tmp) + " " + resolveCanonicalPath(tmp),
		"--ro-bind " + hooksCanon + " " + hooksCanon,
		"--ro-bind " + envCanon + " " + envCanon,
		"--tmpfs " + resolveCanonicalPath(secretDir),
		"--ro-bind /dev/null " + resolveCanonicalPath(secretFile),
		"--unshare-net",
		"-- sh -c echo ok",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected %q in bwrap args: %s", want, joined)
		}
	}
	rootCanon := resolveCanonicalPath(root)
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--tmpfs" && args[i+1] == rootCanon {
			t.Fatalf("workspace ancestor must not be masked: %s", joined)
		}
	}
}

func TestAdjustEnvRedirectsGoCacheAndTemp(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	tmp := filepath.Join(root, "tmp")
	insideCache := filepath.Join(ws, "gocache")
	outsideCache := filepath.Join(root, "outside-cache")
	policy := Policy{Workspace: ws, TempDir: tmp}

	t.Run("redirects outside GOCACHE and TMPDIR", func(t *testing.T) {
		t.Parallel()
		env := AdjustEnv([]string{"PATH=/usr/bin", "GOCACHE=" + outsideCache, "TMPDIR=" + outsideCache}, policy)
		got := envMap(env)
		wantTemp := resolveCanonicalPath(tmp)
		if got["TMPDIR"] != wantTemp || got["TMP"] != wantTemp || got["TEMP"] != wantTemp {
			t.Fatalf("expected temp vars redirected to %s, got %+v", wantTemp, got)
		}
		if got["GOCACHE"] != filepath.Join(wantTemp, "vibe-gocache") {
			t.Fatalf("expected GOCACHE redirected under temp dir, got %q", got["GOCACHE"])
		}
	})

	t.Run("preserves writable GOCACHE", func(t *testing.T) {
		t.Parallel()
		env := AdjustEnv([]string{"PATH=/usr/bin", "GOCACHE=" + insideCache}, policy)
		got := envMap(env)
		if got["GOCACHE"] != insideCache {
			t.Fatalf("expected writable GOCACHE %q to be preserved, got %q", insideCache, got["GOCACHE"])
		}
	})
}

func TestCommandFallbackAndFailClosed(t *testing.T) {
	orig := probeOverride
	probeOverride = func() (Backend, string) { return BackendNone, "mock unavailable" }
	t.Cleanup(func() { probeOverride = orig })

	t.Run("mode off returns unsandboxed", func(t *testing.T) {
		cmd, sandboxed, err := Command(context.Background(), Policy{Mode: ModeOff}, "echo", "hi")
		if err != nil || sandboxed || cmd == nil {
			t.Fatalf("got (cmd=%v, sandboxed=%t, err=%v), want unsandboxed success", cmd, sandboxed, err)
		}
	})

	t.Run("mode auto degrades when unavailable", func(t *testing.T) {
		cmd, sandboxed, err := Command(context.Background(), Policy{Mode: ModeAuto}, "echo", "hi")
		if err != nil || sandboxed || cmd == nil {
			t.Fatalf("got (cmd=%v, sandboxed=%t, err=%v), want auto fallback", cmd, sandboxed, err)
		}
	})

	t.Run("mode on fails closed when unavailable", func(t *testing.T) {
		cmd, sandboxed, err := Command(context.Background(), Policy{Mode: ModeOn}, "echo", "hi")
		if err == nil || sandboxed || cmd != nil {
			t.Fatalf("got (cmd=%v, sandboxed=%t, err=%v), want fail-closed error", cmd, sandboxed, err)
		}
		if !strings.Contains(err.Error(), "mock unavailable") {
			t.Fatalf("expected reason in error, got %v", err)
		}
	})
}

func TestLiveSandboxEnforcement(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live sandbox integration test in -short mode")
	}
	backend, reason := Probe()
	if backend == BackendNone {
		t.Skipf("no OS sandbox backend available here: %s", reason)
	}
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	tmp := filepath.Join(root, "tmp")
	outside := filepath.Join(root, "outside.txt")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}

	policy := Policy{Mode: ModeOn, Workspace: ws, TempDir: tmp}

	insideFile := filepath.Join(ws, "ok.txt")
	cmd, sandboxed, err := Command(context.Background(), policy, "sh", "-c", "echo allowed > '"+insideFile+"'")
	if err != nil || !sandboxed {
		t.Fatalf("Command inside write: sandboxed=%t err=%v", sandboxed, err)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("expected inside write to succeed: %v (%s)", err, string(out))
	}

	cmd, sandboxed, err = Command(context.Background(), policy, "sh", "-c", "echo blocked > '"+outside+"'")
	if err != nil || !sandboxed {
		t.Fatalf("Command outside write: sandboxed=%t err=%v", sandboxed, err)
	}
	if err := cmd.Run(); err == nil {
		t.Fatalf("expected outside write to %s to fail under %s sandbox", outside, backend)
	}
}

func envMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, item := range env {
		if k, v, ok := strings.Cut(item, "="); ok {
			out[k] = v
		}
	}
	return out
}
