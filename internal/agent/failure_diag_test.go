package agent

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/decision"
)

type countingFailureDecider struct {
	decision.Decider
	calls  atomic.Int32
	delay  time.Duration
	result string
	err    error
	gotCtx chan error
}

func (d *countingFailureDecider) Enabled() bool { return true }
func (d *countingFailureDecider) ClassifyFailure(ctx context.Context, errorLog string) (string, error) {
	d.calls.Add(1)
	if d.gotCtx != nil {
		d.gotCtx <- ctx.Err()
	}
	if d.delay > 0 {
		select {
		case <-time.After(d.delay):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return d.result, d.err
}

func TestShouldClassifyToolFailure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		tool string
		out  string
		want bool
	}{
		{"empty output skipped", "Bash", "  \n", false},
		{"invalid json skipped", "Edit", "tool arguments are not valid JSON: unexpected EOF", false},
		{"old_string miss skipped", "Edit", "old_string not found in file", false},
		{"ambiguous edit skipped", "Edit", "old_string matched multiple times", false},
		{"permission denied skipped", "Bash", "bash: ./deploy: Permission denied", false},
		{"read missing file skipped", "Read", "open /tmp/missing.go: no such file or directory", false},
		{"edit missing file skipped", "Edit", "open /tmp/missing.go: no such file or directory", false},
		{"grep missing dir skipped", "Grep", "grep: /tmp/missing: No such file or directory", false},
		{"bash command not found still classified", "Bash", "zsh: command not found: nonexistent_command_12345", true},
		{"compile failure still classified", "Bash", "# pkg\n./main.go:10: undefined: foo", true},
		{"network failure still classified", "HTTPRequest", "dial tcp: i/o timeout", true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := shouldClassifyToolFailure(tc.tool, tc.out); got != tc.want {
				t.Fatalf("shouldClassifyToolFailure(%q, %q) = %v, want %v", tc.tool, tc.out, got, tc.want)
			}
		})
	}
}

func TestClassifyToolFailureCachesAndBoundsCalls(t *testing.T) {
	origTimeout := failureClassifyTimeout
	failureClassifyTimeout = 50 * time.Millisecond
	defer func() { failureClassifyTimeout = origTimeout }()

	t.Run("identical failures hit cache", func(t *testing.T) {
		ag := &Agent{}
		dec := &countingFailureDecider{result: "Network error, connection failure, or timeout"}
		for i := 0; i < 3; i++ {
			diag, ok := ag.classifyToolFailure(context.Background(), dec, "Bash", "curl: connection refused")
			if !ok || !strings.Contains(diag, "Network error") {
				t.Fatalf("unexpected result %q ok=%v", diag, ok)
			}
		}
		if got := dec.calls.Load(); got != 1 {
			t.Fatalf("expected 1 decider call for repeated error, got %d", got)
		}
	})

	t.Run("self-explanatory error makes zero decider calls", func(t *testing.T) {
		ag := &Agent{}
		dec := &countingFailureDecider{result: "Other or unknown cause"}
		if _, ok := ag.classifyToolFailure(context.Background(), dec, "Read", "no such file or directory"); ok {
			t.Fatal("expected skip for missing read path")
		}
		if got := dec.calls.Load(); got != 0 {
			t.Fatalf("expected 0 decider calls, got %d", got)
		}
	})

	t.Run("timeout is bounded and errors are not cached", func(t *testing.T) {
		ag := &Agent{}
		dec := &countingFailureDecider{delay: 2 * time.Second, result: "slow", err: errors.New("unreachable on timeout")}
		start := time.Now()
		if _, ok := ag.classifyToolFailure(context.Background(), dec, "Bash", "make failed"); ok {
			t.Fatal("expected timeout failure to return false")
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("classification took %v, expected bounded by 50ms timeout", elapsed)
		}
		// Second call runs again (errors not cached).
		ag.classifyToolFailure(context.Background(), dec, "Bash", "make failed")
		if got := dec.calls.Load(); got != 2 {
			t.Fatalf("expected 2 uncached error attempts, got %d", got)
		}
	})
}
