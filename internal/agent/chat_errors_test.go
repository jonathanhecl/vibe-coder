package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/ollama"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

func TestIsContextOverflowError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("Context window exceeded"), true},
		{errors.New("maximum context length is 4096 tokens"), true},
		{errors.New("context_length_exceeded"), true},
		{errors.New("prompt is too long"), true},
		{errors.New("exceeds the available context size"), true},
		{errors.New("http 400: invalid request"), false},
		{errors.New("connection refused"), false},
	}
	for _, tc := range cases {
		if got := isContextOverflowError(tc.err); got != tc.want {
			t.Fatalf("isContextOverflowError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestIsNonRetryableChatError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("http 400: invalid request"), true},
		{errors.New("http 401: unauthorized"), true},
		{errors.New("http 404: model missing"), true},
		{errors.New("http 408: request timeout"), false},
		{errors.New("http 429: too many requests"), false},
		{errors.New("http 500: internal error"), false},
		{errors.New("openai chat failed (400 Bad Request): bad input"), true},
		{errors.New("openai chat failed (429 Too Many Requests): slow down"), false},
		// Overflow errors are handled by the compaction path, never here.
		{errors.New("Context window exceeded"), false},
		{errors.New("http 400: context window exceeded"), false},
		// A busy provider is retried even when wrapped in a 4xx status.
		{errors.New("http 400: Model is busy. Retry shortly."), false},
		{errors.New("connection refused"), false},
	}
	for _, tc := range cases {
		if got := isNonRetryableChatError(tc.err); got != tc.want {
			t.Fatalf("isNonRetryableChatError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestIsModelBusyError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		msg  string
		want bool
	}{
		{"Model is busy. Retry shortly.", true},
		{"The model is unavailable.", true},
		{"model unavailable", true},
		{"the model is not available right now", true},
		{`openai chat failed (503 Service Unavailable): {"error":{"message":"Model is busy. Retry shortly."}}`, true},
		{"http 503: service unavailable", true},
		{"http 529: overloaded", true},
		{"the model is overloaded, try again later", true},
		{"resource exhausted: try again shortly", true},
		{"http 400: invalid request", false},
		{"http 500: internal error", false},
		{"http 429: too many requests", false},
		{"context window exceeded", false},
		{"connection refused", false},
	}
	for _, tc := range cases {
		if got := isModelBusyError(errors.New(tc.msg)); got != tc.want {
			t.Fatalf("isModelBusyError(%q) = %v, want %v", tc.msg, got, tc.want)
		}
	}
}

// busyThenReplyClient reports the model as busy on the first call and streams a
// normal reply afterwards, so tests can assert the automatic retry path.
type busyThenReplyClient struct {
	fakeClient
	calls int32
	err   error
}

func (c *busyThenReplyClient) Chat(context.Context, ollama.ChatRequest) (<-chan ollama.Chunk, error) {
	n := atomic.AddInt32(&c.calls, 1)
	if n == 1 {
		return nil, c.err
	}
	ch := make(chan ollama.Chunk, 1)
	ch <- ollama.Chunk{Delta: "back online", Done: true}
	close(ch)
	return ch, nil
}

// A busy error arriving as a streamed chunk must use the same automatic retry
// as a dial/HTTP error.
type busyStreamThenReplyClient struct {
	fakeClient
	calls int32
}

func (c *busyStreamThenReplyClient) Chat(context.Context, ollama.ChatRequest) (<-chan ollama.Chunk, error) {
	n := atomic.AddInt32(&c.calls, 1)
	ch := make(chan ollama.Chunk, 2)
	if n == 1 {
		ch <- ollama.Chunk{Err: errors.New("Model is busy. Retry shortly."), Done: true}
	} else {
		ch <- ollama.Chunk{Delta: "stream recovered", Done: true}
	}
	close(ch)
	return ch, nil
}

func TestChatOnceRetriesBusyStreamError(t *testing.T) {
	client := &busyStreamThenReplyClient{}
	ag := newChatErrAgent(t, client, false)
	ag.busyRetryFirst = time.Millisecond

	reply, _, err := ag.chatOnce(context.Background())
	if err != nil {
		t.Fatalf("expected recovery after busy stream retry, got %v", err)
	}
	if !strings.Contains(reply, "stream recovered") {
		t.Fatalf("unexpected reply %q", reply)
	}
	if calls := atomic.LoadInt32(&client.calls); calls != 2 {
		t.Fatalf("expected exactly 2 Chat calls (busy stream + retry), got %d", calls)
	}
}

// "The model is unavailable." must use the same automatic retry as a busy
// model, keeping the same prompt until the provider answers.
func TestChatOnceRetriesUnavailableModel(t *testing.T) {
	client := &busyThenReplyClient{err: errors.New("The model is unavailable.")}
	ag := newChatErrAgent(t, client, false)
	ag.busyRetryFirst = time.Millisecond

	reply, _, err := ag.chatOnce(context.Background())
	if err != nil {
		t.Fatalf("expected recovery after unavailable retry, got %v", err)
	}
	if !strings.Contains(reply, "back online") {
		t.Fatalf("unexpected reply %q", reply)
	}
	if calls := atomic.LoadInt32(&client.calls); calls != 2 {
		t.Fatalf("expected exactly 2 Chat calls (unavailable + retry), got %d", calls)
	}
}

// A "Model is busy. Retry shortly." error must not end the turn: chatOnce
// keeps the same prompt, waits, and retries until the model answers.
func TestChatOnceRetriesBusyModelAfterWait(t *testing.T) {
	client := &busyThenReplyClient{err: errors.New(`openai chat failed (503 Service Unavailable): {"error":{"message":"Model is busy. Retry shortly."}}`)}
	ag := newChatErrAgent(t, client, false)
	ag.busyRetryFirst = time.Millisecond
	ag.busyRetryNext = time.Millisecond

	start := time.Now()
	reply, _, err := ag.chatOnce(context.Background())
	if err != nil {
		t.Fatalf("expected recovery after busy retry, got %v", err)
	}
	if !strings.Contains(reply, "back online") {
		t.Fatalf("unexpected reply %q", reply)
	}
	if calls := atomic.LoadInt32(&client.calls); calls != 2 {
		t.Fatalf("expected exactly 2 Chat calls (busy + retry), got %d", calls)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("busy error burned the quick retry sleeps instead of waiting directly: %v", elapsed)
	}
}

// ESC/Ctrl+C during the busy wait must stop the retry loop immediately and
// report a cancelled turn, never keep sleeping or surface a hard error.
func TestChatOnceBusyRetryStopsOnCancel(t *testing.T) {
	client := &alwaysChatErrClient{err: errors.New("Model is busy. Retry shortly.")}
	ag := newChatErrAgent(t, client, false)
	ag.busyRetryFirst = time.Hour

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	reply, _, err := ag.chatOnce(ctx)
	if err != nil {
		t.Fatalf("cancelled busy wait must report a cancelled turn, got %v", err)
	}
	if reply != cancelledReply {
		t.Fatalf("reply=%q, want cancelled marker %q", reply, cancelledReply)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("cancellation took too long: %v", elapsed)
	}
	if calls := atomic.LoadInt32(&client.calls); calls != 1 {
		t.Fatalf("expected no retries after cancellation, got %d calls", calls)
	}
}

// Even a hard, non-retryable model error must leave the user's prompt in the
// current session, so the task can be retried or continued later.
func TestRunPersistsPromptWhenModelErrors(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "test-model",
		ContextWindow: 4096,
		MaxTokens:     128,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	sess := session.New(cfg)
	client := &alwaysChatErrClient{err: errors.New("http 400: invalid request")}
	ag := New(cfg, client, reg, perm, sess, &fakeUI{})

	if err := ag.Run(context.Background(), "keep this prompt on failure"); err == nil {
		t.Fatal("expected the model error to end the turn")
	}
	found := false
	for _, m := range sess.Messages() {
		if m.Role == "user" && strings.Contains(m.Content, "keep this prompt on failure") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("prompt missing from the session after a failed turn: %#v", sess.Messages())
	}
	entries, err := os.ReadDir(cfg.SessionsDir)
	if err != nil {
		t.Fatalf("read sessions dir: %v", err)
	}
	foundOnDisk := false
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(cfg.SessionsDir, entry.Name()))
		if err != nil {
			t.Fatalf("read session file: %v", err)
		}
		if strings.Contains(string(data), "keep this prompt on failure") {
			foundOnDisk = true
			break
		}
	}
	if !foundOnDisk {
		t.Fatal("prompt was not persisted to the session file after the failed turn")
	}
}

// A prompt whose turn failed must remain resumable after a full close/reopen:
// loading the session restores its checkpoint, Enter (RunContinuation) answers
// the same prompt without adding a duplicate user message, and a successful
// continuation clears the checkpoint.
func TestFailedPromptResumesAfterReopen(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "test-model",
		ContextWindow: 4096,
		MaxTokens:     128,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	sess := session.New(cfg)
	client := &alwaysChatErrClient{err: errors.New("http 400: invalid request")}
	ag := New(cfg, client, reg, perm, sess, &fakeUI{})

	if err := ag.Run(context.Background(), "resume this task after reopen"); err == nil {
		t.Fatal("expected the model error to end the turn")
	}
	if !ag.CanResume() {
		t.Fatal("a failed prompt must stay resumable for Enter")
	}
	if summary := ag.PendingWorkSummary(); !strings.Contains(summary, "Press Enter") {
		t.Fatalf("pending work summary must point at Enter, got %q", summary)
	}

	// Simulate closing and reopening the app: reload the session from disk.
	reloaded := session.New(cfg)
	if err := reloaded.Load(sess.ID()); err != nil {
		t.Fatalf("load session: %v", err)
	}
	// Even a hard kill during the retry (no work-state saved) must keep the
	// unanswered transcript prompt resumable on Enter.
	agKilled := New(cfg, fakeClient{}, reg, perm, reloaded, &fakeUI{})
	agKilled.ResetWorkState()
	if !agKilled.CanResume() {
		t.Fatal("an unanswered transcript prompt must be resumable without saved work state")
	}
	ag2 := New(cfg, fakeClient{}, reg, perm, reloaded, &fakeUI{})
	ag2.RestoreWorkState(reloaded.WorkState())
	if !ag2.CanResume() {
		t.Fatal("reloaded session lost the resumable prompt")
	}
	if summary := ag2.PendingWorkSummary(); !strings.Contains(summary, "Press Enter") {
		t.Fatalf("reloaded pending summary must point at Enter, got %q", summary)
	}

	if err := ag2.RunContinuation(context.Background()); err != nil {
		t.Fatalf("continuation after reopen failed: %v", err)
	}
	userCount := 0
	for _, m := range reloaded.Messages() {
		if m.Role == "user" && m.Content == "resume this task after reopen" {
			userCount++
		}
	}
	if userCount != 1 {
		t.Fatalf("prompt must not be duplicated on resume, found %d copies", userCount)
	}
	if ag2.CanResume() {
		t.Fatal("a successful continuation must clear the resume checkpoint")
	}
}

// The user's prompt must reach the session file before the model call, so a
// long busy retry, a crash or a kill cannot lose the task.
func TestPrepareRunContextPersistsPromptImmediately(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "test-model",
		ContextWindow: 4096,
		MaxTokens:     128,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	sess := session.New(cfg)
	ag := New(cfg, fakeClient{}, reg, perm, sess, &fakeUI{})

	ag.prepareRunContext(context.Background(), "keep my task saved", "keep my task saved", true, nil)

	entries, err := os.ReadDir(cfg.SessionsDir)
	if err != nil {
		t.Fatalf("read sessions dir: %v", err)
	}
	found := false
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(cfg.SessionsDir, entry.Name()))
		if err != nil {
			t.Fatalf("read session file: %v", err)
		}
		if strings.Contains(string(data), "keep my task saved") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("user prompt was not saved to the session before the model call")
	}
}

// alwaysChatErrClient fails every Chat call with the same error, counting
// attempts so tests can assert the retry policy.
type alwaysChatErrClient struct {
	fakeClient
	err   error
	calls int32
}

func (c *alwaysChatErrClient) Chat(context.Context, ollama.ChatRequest) (<-chan ollama.Chunk, error) {
	atomic.AddInt32(&c.calls, 1)
	return nil, c.err
}

// overflowThenReplyClient fails the first Chat call with a context-overflow
// error, then streams a normal reply so tests can assert the recovery path
// made exactly one extra attempt.
type overflowThenReplyClient struct {
	fakeClient
	calls int32
}

func (c *overflowThenReplyClient) Chat(context.Context, ollama.ChatRequest) (<-chan ollama.Chunk, error) {
	n := atomic.AddInt32(&c.calls, 1)
	if n == 1 {
		return nil, errors.New("Context window exceeded")
	}
	ch := make(chan ollama.Chunk, 1)
	ch <- ollama.Chunk{Delta: "recovered answer", Done: true}
	close(ch)
	return ch, nil
}

// overflowThenStreamErrClient fails the first Chat call with a stream chunk
// carrying a context-overflow error, then streams a normal reply. It covers
// the streamAssistantResponse error path, not just the Chat dial path.
type overflowThenStreamErrClient struct {
	fakeClient
	calls int32
}

func (c *overflowThenStreamErrClient) Chat(context.Context, ollama.ChatRequest) (<-chan ollama.Chunk, error) {
	n := atomic.AddInt32(&c.calls, 1)
	ch := make(chan ollama.Chunk, 2)
	if n == 1 {
		ch <- ollama.Chunk{Err: errors.New("Context window exceeded")}
	} else {
		ch <- ollama.Chunk{Delta: "recovered answer", Done: true}
	}
	close(ch)
	return ch, nil
}

// newChatErrAgent builds an agent whose session is pre-filled with enough
// history that CompactNow actually rewrites the transcript (generation
// advances) instead of no-oping on a tiny conversation.
func newChatErrAgent(t *testing.T, client ollama.Client, fillHistory bool) *Agent {
	t.Helper()
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "test-model",
		ContextWindow: 4096,
		MaxTokens:     128,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	sess := session.New(cfg)
	if fillHistory {
		for i := 0; i < 30; i++ {
			sess.AddUser(strings.Repeat("filler-context-", 30))
		}
	}
	return New(cfg, client, reg, perm, sess, &fakeUI{})
}

// A first-attempt context overflow compacts the conversation and retries the
// same chatOnce call immediately: the turn survives with exactly two Chat
// calls and no retry sleeps.
func TestChatOnceContextOverflowCompactsAndRetries(t *testing.T) {
	client := &overflowThenReplyClient{}
	ag := newChatErrAgent(t, client, true)

	reply, _, err := ag.chatOnce(context.Background())
	if err != nil {
		t.Fatalf("expected recovery after compaction, got %v", err)
	}
	if !strings.Contains(reply, "recovered answer") {
		t.Fatalf("unexpected reply %q", reply)
	}
	if calls := atomic.LoadInt32(&client.calls); calls != 2 {
		t.Fatalf("expected exactly 2 Chat calls, got %d", calls)
	}
}

// The same recovery must work when the overflow arrives mid-stream instead
// of as a Chat dial error.
func TestChatOnceStreamContextOverflowCompactsAndRetries(t *testing.T) {
	client := &overflowThenStreamErrClient{}
	ag := newChatErrAgent(t, client, true)

	reply, _, err := ag.chatOnce(context.Background())
	if err != nil {
		t.Fatalf("expected recovery after compaction, got %v", err)
	}
	if !strings.Contains(reply, "recovered answer") {
		t.Fatalf("unexpected reply %q", reply)
	}
	if calls := atomic.LoadInt32(&client.calls); calls != 2 {
		t.Fatalf("expected exactly 2 Chat calls, got %d", calls)
	}
}

// When the request still does not fit after compaction, chatOnce returns the
// terminal ErrContextOverflow after exactly one compaction + one retry —
// never burning the ordinary retry sleeps.
func TestChatOncePersistentContextOverflowStops(t *testing.T) {
	client := &alwaysChatErrClient{err: errors.New("Context window exceeded")}
	ag := newChatErrAgent(t, client, true)

	start := time.Now()
	_, _, err := ag.chatOnce(context.Background())
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected context overflow error")
	}
	if !IsContextOverflowErr(err) {
		t.Fatalf("expected IsContextOverflowErr, got %v", err)
	}
	if !strings.Contains(err.Error(), "--max-tokens") || !strings.Contains(err.Error(), "--context-window") {
		t.Fatalf("expected actionable flags in error, got %v", err)
	}
	if calls := atomic.LoadInt32(&client.calls); calls != 2 {
		t.Fatalf("expected exactly 2 Chat calls (initial + post-compaction), got %d", calls)
	}
	if elapsed >= time.Second {
		t.Fatalf("expected no retry sleeps, took %v", elapsed)
	}
}

// A non-retryable 4xx returns immediately: one Chat call, no sleeps, no
// sidecar fallback.
func TestChatOnceNonRetryable4xxReturnsImmediately(t *testing.T) {
	client := &alwaysChatErrClient{err: errors.New("http 400: invalid request")}
	ag := newChatErrAgent(t, client, false)

	_, _, err := ag.chatOnce(context.Background())
	if err == nil || !strings.Contains(err.Error(), "invalid request") {
		t.Fatalf("expected the 400 error, got %v", err)
	}
	if calls := atomic.LoadInt32(&client.calls); calls != 1 {
		t.Fatalf("expected exactly 1 Chat call, got %d", calls)
	}
}

// 429 and 500 stay retryable: they exhaust the normal attempt budget.
func TestChatOnceRetryableHTTPStatusesStillRetry(t *testing.T) {
	for _, statusErr := range []string{"http 429: too many requests", "http 500: internal error"} {
		statusErr := statusErr
		t.Run(statusErr, func(t *testing.T) {
			client := &alwaysChatErrClient{err: errors.New(statusErr)}
			ag := newChatErrAgent(t, client, false)

			_, _, err := ag.chatOnce(context.Background())
			if err == nil {
				t.Fatal("expected the HTTP error to be returned")
			}
			if calls := atomic.LoadInt32(&client.calls); calls != MaxRetries+1 {
				t.Fatalf("expected %d Chat calls for %s, got %d", MaxRetries+1, statusErr, calls)
			}
		})
	}
}

// The local OpenAI-compatible server (llama.cpp style) phrases the overflow
// differently from every other provider; it must still count as one so the turn
// compacts and retries instead of dying on a 400.
func TestOverflowErrorLocalServerPhrasing(t *testing.T) {
	t.Parallel()
	err := errors.New(`openai chat failed (400 Bad Request): {"error": {"type": "invalid_request_error", "message": "request exceeds the context window: prompt (66173 tokens) leaves no room to answer in the context (65536); requests are never truncated"}}`)

	if !isContextOverflowError(err) {
		t.Fatal("the local server overflow must be detected")
	}
	if got := overflowPromptTokens(err); got != 66173 {
		t.Fatalf("prompt tokens = %d, want 66173", got)
	}

	other := errors.New(`openai chat failed (400 Bad Request): {"error": {"message": "invalid api key"}}`)
	if isContextOverflowError(other) {
		t.Fatal("an auth error is not an overflow")
	}
}

// The provider's own token count corrects the harness estimate: a small
// vocabulary tokenizer can count far more tokens than chars/4, and without this
// the next request overflows again.
func TestOverflowCalibratesTheTokenEstimate(t *testing.T) {
	t.Parallel()
	ag, sess := newWireTestAgent(t, 32768, 6)
	err := errors.New(`openai chat failed (400 Bad Request): prompt (66173 tokens) leaves no room to answer in the context (65536)`)

	before := sess.CalibrateTokens(1000)
	ag.observeOverflowCalibration(err, "SYS", windowStats{TranscriptTokensEst: 40000})
	after := sess.CalibrateTokens(1000)

	if after <= before {
		t.Fatalf("calibration did not grow: before=%d after=%d", before, after)
	}
	// A non-overflow failure must not move the calibration.
	mid := sess.CalibrateTokens(1000)
	ag.observeOverflowCalibration(errors.New("connection reset"), "SYS", windowStats{TranscriptTokensEst: 40000})
	if got := sess.CalibrateTokens(1000); got != mid {
		t.Fatalf("a transport error changed the calibration: %d -> %d", mid, got)
	}
}
