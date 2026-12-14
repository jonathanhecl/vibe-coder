package onboarding

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// TestResolveServerInputRejectsUnknownNumber keeps a stray menu number from
// being read as a host name ("9" is not a URL).
func TestResolveServerInputRejectsUnknownNumber(t *testing.T) {
	w := &wizard{out: io.Discard, style: tui.NewStyleForTest(false), secretFD: -1}
	_, err := w.resolveServerInput(context.Background(), "9")
	if err == nil {
		t.Fatal("expected an error for a number outside the menu")
	}
	if !strings.Contains(err.Error(), "1 to 6") {
		t.Fatalf("error should name the valid range, got %q", err)
	}
}

// TestResolveServerInputAcceptsPastedURLs covers the two forms people paste.
func TestResolveServerInputAcceptsPastedURLs(t *testing.T) {
	w := &wizard{out: io.Discard, style: tui.NewStyleForTest(false), secretFD: -1}
	for _, raw := range []string{"http://localhost:1234", "192.168.0.33:8080"} {
		choice, err := w.resolveServerInput(context.Background(), raw)
		if err != nil {
			t.Fatalf("%q should be accepted, got %v", raw, err)
		}
		if !choice.Custom || choice.Endpoint == "" {
			t.Fatalf("%q produced %+v", raw, choice)
		}
	}
}

func TestFriendlyErrorHidesTransportNoise(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{errors.New(`openai server check: Get "http://127.0.0.1:8000/v1/models": dial tcp 127.0.0.1:8000: connect: connection refused`), "nothing is listening on that port"},
		{errors.New(`dial tcp: lookup nosuchhost.local: no such host`), "that host name could not be resolved"},
		{errors.New(`context deadline exceeded`), "no answer before the timeout"},
		{errors.New(`unexpected status 500`), "unexpected status 500"},
		{nil, "unknown error"},
	}
	for _, tc := range cases {
		if got := friendlyError(tc.err); got != tc.want {
			t.Fatalf("friendlyError(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
