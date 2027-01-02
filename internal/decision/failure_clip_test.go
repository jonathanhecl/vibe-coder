package decision

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestClipFailureLog(t *testing.T) {
	t.Parallel()

	t.Run("short log unchanged", func(t *testing.T) {
		t.Parallel()
		if got := clipFailureLog("  boom  ", 100); got != "boom" {
			t.Fatalf("got %q, want boom", got)
		}
	})

	t.Run("long log keeps head and tail", func(t *testing.T) {
		t.Parallel()
		in := "HEAD_MARKER\n" + strings.Repeat("x", 50000) + "\nTAIL_MARKER"
		got := clipFailureLog(in, maxFailureLogChars)
		if len(got) > maxFailureLogChars+64 {
			t.Fatalf("clipped log len = %d, want near %d", len(got), maxFailureLogChars)
		}
		if !strings.HasPrefix(got, "HEAD_MARKER") || !strings.HasSuffix(got, "TAIL_MARKER") {
			t.Fatalf("expected head and tail preserved, got %q", got[:80])
		}
	})

	t.Run("multibyte boundaries stay valid utf8", func(t *testing.T) {
		t.Parallel()
		in := strings.Repeat("áéíóú🚀", 2000)
		got := clipFailureLog(in, 401)
		if !utf8.ValidString(got) {
			t.Fatal("clipped string is not valid UTF-8")
		}
	})
}

func TestClassifyFailureBoundsStateSize(t *testing.T) {
	var seenStateLen int
	srv := soServer(t, func(w http.ResponseWriter, req map[string]any) {
		seenStateLen = len(req["state"].(string))
		w.Write(answersBody(t, map[string]any{
			decisionQuestionID: map[string]any{
				"type":       "choice",
				"choice":     "Syntax or compile error",
				"confidence": 0.95,
			},
		}))
	})
	defer srv.Close()

	diag, err := New(srv.URL, "m").ClassifyFailure(context.Background(), strings.Repeat("e", 50000))
	if err != nil {
		t.Fatalf("ClassifyFailure: %v", err)
	}
	if diag != "Syntax or compile error" {
		t.Fatalf("unexpected diagnosis %q", diag)
	}
	if seenStateLen > maxFailureLogChars+100 {
		t.Fatalf("sent state length %d, want bounded near %d", seenStateLen, maxFailureLogChars)
	}
}

func TestScoreRelevanceSkipsSequentialOnExpiredContext(t *testing.T) {
	var calls atomic.Int32
	srv := soServer(t, func(w http.ResponseWriter, req map[string]any) {
		calls.Add(1)
		// Let the caller's short deadline expire while the batch is in flight,
		// then fail the batch so fallback would run on a dead context.
		time.Sleep(40 * time.Millisecond)
		w.WriteHeader(http.StatusBadRequest)
	})
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := New(srv.URL, "m").ScoreRelevance(ctx, "query", []string{"one", "two", "three"}); err == nil {
		t.Fatal("expected error on expired context")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected only 1 request (no sequential fallback), got %d", got)
	}
}
