package tools

import (
	"strings"
	"testing"
)

func TestSandboxFailureHint(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		sandboxed bool
		output    string
		wantHint  bool
	}{
		{"unsandboxed permission error gets no hint", false, "Operation not permitted", false},
		{"sandboxed operation not permitted", true, "sh: /etc/foo: Operation not permitted", true},
		{"sandboxed read-only filesystem", true, "touch: Read-only file system", true},
		{"sandboxed permission denied", true, "open /home/u/.ssh/id_rsa: Permission denied", true},
		{"sandboxed unrelated failure gets no hint", true, "syntax error near unexpected token", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := sandboxFailureHint(tc.sandboxed, tc.output)
			if (got != "") != tc.wantHint {
				t.Fatalf("sandboxFailureHint(%t, %q) = %q, wantHint=%t", tc.sandboxed, tc.output, got, tc.wantHint)
			}
			if tc.wantHint && !strings.Contains(got, "--sandbox-write") {
				t.Fatalf("expected --sandbox-write guidance in hint, got %q", got)
			}
		})
	}
}
