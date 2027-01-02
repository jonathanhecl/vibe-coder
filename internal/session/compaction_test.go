package session

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

// A user prompt whose turn never got an assistant/tool response (the model
// answered "busy", the request failed, or the user moved on) must survive
// compaction verbatim even when it is neither the first nor the latest prompt,
// so the task is not lost into a summary or the static fallback summary.
func TestCompactPreservesUnansweredUserPrompt(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 8192,
		SidecarModel:  "sidecar",
	}
	s := New(cfg)
	s.SetClient(sidecarClient{})

	s.AddUser("first task")
	s.AddAssistant("done")
	s.AddUser("busy task alpha")
	// No assistant/tool response: the next user message follows the failure.
	s.AddUser("follow-up task")
	s.AddAssistant("ok")
	for i := 0; i < 20; i++ {
		s.AddAssistantToolCalls("", []llm.MessageToolCall{{
			Function: llm.MessageToolCallFunction{Name: "Read", Arguments: map[string]any{"file_path": "x.txt"}},
		}})
		s.AddToolResult("Read", strings.Repeat("r", 300))
	}

	if err := s.CompactTo(context.Background(), 250); err != nil {
		t.Fatalf("compact failed: %v", err)
	}

	found := false
	for _, m := range s.Messages() {
		if m.Archived {
			continue
		}
		if m.Role == "user" && m.Content == "busy task alpha" && m.Anchor {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("unanswered prompt was not preserved as an anchor: %#v", s.Messages())
	}
}

// TestCompactPreservesFirstUserMessage verifies that the original user task
// is never summarized away — it must survive compaction verbatim so the agent
// never loses its goal.
func TestCompactPreservesFirstUserMessage(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 32,
		SidecarModel:  "sidecar",
	}
	s := New(cfg)
	s.SetClient(sidecarClient{})

	s.AddUser("Build a REST API with Go and SQLite")
	for i := 0; i < 80; i++ {
		s.AddUser(strings.Repeat("z", 40))
	}

	if err := s.Compact(context.Background(), false); err != nil {
		t.Fatalf("compact failed: %v", err)
	}

	found := false
	for _, m := range s.Messages() {
		if m.Role == "user" && m.Content == "Build a REST API with Go and SQLite" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("original user message was not preserved verbatim after compaction")
	}
}

// TestCompactConvertsOrphanedToolResults verifies that a role:"tool" message
// whose preceding assistant tool_calls were compacted away is converted to
// a user-role observation envelope, keeping the wire history valid.
func TestCompactConvertsOrphanedToolResults(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 32,
		SidecarModel:  "sidecar",
	}
	s := New(cfg)
	s.SetClient(sidecarClient{})

	// Test the orphan case: a tool result in the kept tail whose
	// preceding assistant tool_calls was in the compacted portion.
	for i := 0; i < 35; i++ {
		s.AddUser(strings.Repeat("x", 40))
	}
	// Add a tool result WITHOUT a preceding assistant tool_calls. It lands
	// at index 35; a 300-token kept tail covers the newest ~30 messages
	// (indices 35..64), and the backward slide pulls one more message in so
	// the tail does not start on the orphaned result.
	s.AddToolResult("Read", "orphaned output")
	for i := 0; i < 29; i++ {
		s.AddUser(strings.Repeat("y", 40))
	}

	if err := s.CompactTo(context.Background(), 300); err != nil {
		t.Fatalf("compact failed: %v", err)
	}

	msgs := s.Messages()
	hasOrphanedTool := false
	for _, m := range msgs {
		if m.Role == "tool" {
			hasOrphanedTool = true
		}
	}
	if hasOrphanedTool {
		t.Fatal("orphaned role:tool message should have been converted to user envelope")
	}

	// The converted message should contain the tool result content.
	foundConverted := false
	for _, m := range msgs {
		if m.Role == "user" && strings.Contains(m.Content, "orphaned output") && strings.Contains(m.Content, "[tool_result") {
			foundConverted = true
			break
		}
	}
	if !foundConverted {
		t.Fatal("orphaned tool result was not converted to a user observation envelope")
	}
}

// TestCompactKeepsValidToolResultPair verifies that a tool result with its
// preceding assistant tool_calls in the kept tail is NOT converted.
func TestCompactKeepsValidToolResultPair(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 32,
		SidecarModel:  "sidecar",
	}
	s := New(cfg)
	s.SetClient(sidecarClient{})

	for i := 0; i < 35; i++ {
		s.AddUser(strings.Repeat("x", 40))
	}

	calls := []llm.MessageToolCall{{
		Function: llm.MessageToolCallFunction{
			Name:      "Read",
			Arguments: map[string]any{"path": "/tmp/test.go"},
		},
	}}
	s.AddAssistantToolCalls("", calls)
	s.AddToolResult("Read", "valid output")

	// Pad so the pair sits comfortably inside a 150-token kept tail
	// (~15 messages of ~10 tokens each).
	for i := 0; i < 5; i++ {
		s.AddUser(strings.Repeat("y", 40))
	}

	if err := s.CompactTo(context.Background(), 150); err != nil {
		t.Fatalf("compact failed: %v", err)
	}

	msgs := s.Messages()
	foundTool := false
	foundAssistantCalls := false
	for i, m := range msgs {
		if m.Role == "tool" && m.ToolName == "Read" && strings.Contains(m.Content, "valid output") {
			foundTool = true
			if i > 0 && msgs[i-1].Role == "assistant" && len(msgs[i-1].ToolCalls) > 0 {
				foundAssistantCalls = true
			}
		}
	}
	if !foundTool {
		t.Fatal("valid tool result was dropped from kept tail")
	}
	if !foundAssistantCalls {
		t.Fatal("valid tool result lost its preceding assistant tool_calls")
	}
}

// TestCompactThresholdSimplified verifies the simplified threshold logic
// does not compact when below the minimum message count.
func TestCompactThresholdDoesNotCompactBelowMinimum(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 32,
		SidecarModel:  "sidecar",
	}
	s := New(cfg)
	s.SetClient(sidecarClient{})

	for i := 0; i < 29; i++ {
		s.AddUser(strings.Repeat("x", 40))
	}
	before := s.MessageCount()
	_ = s.Compact(context.Background(), false)
	if s.MessageCount() != before {
		t.Fatalf("compaction should not fire below %d messages: before=%d after=%d",
			compactionKeepTail, before, s.MessageCount())
	}
}

// TestCompactSummaryPromptPreservesTask verifies the sidecar receives the
// improved summary prompt that instructs it to preserve task details.
func TestCompactSummaryPromptPreservesTask(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 32,
		SidecarModel:  "sidecar",
	}
	s := New(cfg)

	// Use a custom client that captures the system prompt.
	var capturedSystemPrompt string
	capturingClient := capturingSidecarClient{
		summary: "test summary",
		onChat:  func(req llm.ChatRequest) { capturedSystemPrompt = req.Messages[0].Content },
	}
	s.SetClient(capturingClient)

	for i := 0; i < 80; i++ {
		s.AddUser(strings.Repeat("z", 40))
	}

	if err := s.Compact(context.Background(), false); err != nil {
		t.Fatalf("compact failed: %v", err)
	}
	if !strings.Contains(capturedSystemPrompt, "original task") ||
		!strings.Contains(capturedSystemPrompt, "TODO state") ||
		!strings.Contains(capturedSystemPrompt, "File paths") {
		t.Fatalf("summary prompt does not instruct preservation of key details: %q", capturedSystemPrompt)
	}
}

// TestCompactFallsBackToMainModelWhenSidecarUnset verifies that when no sidecar
// is configured, compaction falls back to querying the main model for summary.
func TestCompactFallsBackToMainModelWhenSidecarUnset(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 32,
		Model:         "main-model:latest",
		SidecarModel:  "",
	}
	s := New(cfg)

	var capturedModel string
	client := capturingSidecarClient{
		summary: "summary from main model",
		onChat: func(req llm.ChatRequest) {
			capturedModel = req.Model
		},
	}
	s.SetClient(client)

	for i := 0; i < 80; i++ {
		s.AddUser(strings.Repeat("w", 40))
	}

	if err := s.Compact(context.Background(), false); err != nil {
		t.Fatalf("compact failed: %v", err)
	}
	if capturedModel != "main-model:latest" {
		t.Fatalf("expected compaction with main model, got %q", capturedModel)
	}
	if s.MessageCount() == 0 || !strings.Contains(s.messages[0].Content, "summary from main model") {
		t.Fatalf("expected main model summary in first message, got %#v", s.messages)
	}
}

type capturingSidecarClient struct {
	summary string
	err     error
	onChat  func(llm.ChatRequest)
}

func (c capturingSidecarClient) Tags(context.Context) ([]llm.Model, error) { return nil, nil }
func (c capturingSidecarClient) Version(context.Context) (string, error)   { return "0.0.0", nil }
func (c capturingSidecarClient) Pull(context.Context, string, func(llm.PullEvent)) error {
	return nil
}
func (c capturingSidecarClient) Chat(context.Context, llm.ChatRequest) (<-chan llm.Chunk, error) {
	ch := make(chan llm.Chunk, 1)
	ch <- llm.Chunk{Done: true}
	close(ch)
	return ch, nil
}
func (c capturingSidecarClient) ChatSync(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	if c.onChat != nil {
		c.onChat(req)
	}
	if c.err != nil {
		return llm.ChatResponse{}, c.err
	}
	return llm.ChatResponse{Content: c.summary}, nil
}

// TestCompactToSelectsTailByTokens verifies the kept tail is chosen by
// cumulative token cost, not a fixed message count.
func TestCompactToSelectsTailByTokens(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Cwd: t.TempDir(), SessionsDir: t.TempDir(), ContextWindow: 32768, SidecarModel: "m"}
	s := New(cfg)
	s.SetClient(capturingSidecarClient{summary: "s"})
	for i := 0; i < 20; i++ {
		s.AddUser(strings.Repeat("x", 400)) // ~100 tokens each
	}
	genBefore := s.Generation()
	if err := s.CompactTo(context.Background(), 500); err != nil {
		t.Fatalf("CompactTo: %v", err)
	}
	if s.Generation() == genBefore {
		t.Fatal("generation should bump when the transcript is rewritten")
	}
	msgs := s.Messages()
	// summary + first user + kept tail
	tail := msgs[2:]
	tokens := 0
	for _, m := range tail {
		tokens += estimateMessageTokens(m.Content)
	}
	if len(tail) < 4 {
		t.Fatalf("tail keeps at least 4 messages, got %d", len(tail))
	}
}

// TestCompactToNoDuplicateFirstUser verifies the preserved first user message
// is not prepended again when it already sits inside the kept tail.
func TestCompactToNoDuplicateFirstUser(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Cwd: t.TempDir(), SessionsDir: t.TempDir(), ContextWindow: 32768, SidecarModel: "m"}
	s := New(cfg)
	s.SetClient(capturingSidecarClient{summary: "s"})
	// Two leading runtime notes sit in the compacted region; the first user
	// message (index 2) is inside the kept tail and must not be duplicated.
	s.AddSystemNote(strings.Repeat("n", 400))
	s.AddSystemNote(strings.Repeat("m", 400))
	s.AddUser("the original request")
	for i := 0; i < 4; i++ {
		s.AddUser(strings.Repeat("y", 400))
	}
	if err := s.CompactTo(context.Background(), 410); err != nil {
		t.Fatalf("CompactTo: %v", err)
	}
	count := 0
	for _, m := range s.Messages() {
		if m.Content == "the original request" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("first user message appears %d times, want 1", count)
	}
}

// TestCompactToKeepsAssistantForBoundaryTool verifies the cut slides back so
// a kept tool result keeps its assistant tool_calls.
func TestCompactToKeepsAssistantForBoundaryTool(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Cwd: t.TempDir(), SessionsDir: t.TempDir(), ContextWindow: 32768, SidecarModel: "m"}
	s := New(cfg)
	s.SetClient(capturingSidecarClient{summary: "s"})
	for i := 0; i < 10; i++ {
		s.AddUser(strings.Repeat("x", 400))
	}
	s.AddAssistantToolCalls("", []llm.MessageToolCall{{
		Function: llm.MessageToolCallFunction{Name: "Read", Arguments: map[string]any{}},
	}})
	s.AddToolResult("Read", strings.Repeat("r", 400))
	for i := 0; i < 4; i++ {
		s.AddUser(strings.Repeat("y", 400))
	}
	if err := s.CompactTo(context.Background(), 550); err != nil {
		t.Fatalf("CompactTo: %v", err)
	}
	msgs := s.Messages()
	// Find the tool result: it must still follow an assistant tool_calls.
	for i, m := range msgs {
		if m.Role != "tool" {
			continue
		}
		if i == 0 || msgs[i-1].Role != "assistant" || len(msgs[i-1].ToolCalls) == 0 {
			t.Fatal("kept tool result lost its assistant tool_calls at the boundary")
		}
	}
}

// TestRenderMessagesForSummaryClips verifies per-message clipping and that a
// prior summary is carried first, outside the newest-first budget.
func TestRenderMessagesForSummaryClips(t *testing.T) {
	t.Parallel()
	msgs := []Message{
		{Role: "user", Content: "[Earlier conversation summary]\nprior findings " + strings.Repeat("p", 9000)},
		{Role: "assistant", Content: strings.Repeat("a", 6000)},
		{Role: "user", Content: "small"},
	}
	out := renderMessagesForSummary(msgs, defaultMaxSummaryChars)
	if !strings.HasPrefix(out, "user: [Earlier conversation summary]") {
		t.Fatalf("prior summary must come first:\n%.120s", out)
	}
	// Prior summary clipped at 8000 runes.
	if strings.Contains(out, strings.Repeat("p", 8001)) {
		t.Fatal("prior summary was not clipped to 8000 runes")
	}
	// Per-message clipping at 2000 runes with marker.
	if strings.Contains(out, strings.Repeat("a", 2001)) {
		t.Fatal("message content was not clipped to 2000 runes")
	}
	if !strings.Contains(out, "…[clipped]") {
		t.Fatal("missing clipped marker")
	}
}

// TestGenerationBumpsOnRewrite verifies appends keep the generation while
// clear/compaction/rewrite bump it.
func TestGenerationBumpsOnRewrite(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Cwd: t.TempDir(), SessionsDir: t.TempDir(), ContextWindow: 32768}
	s := New(cfg)
	g0 := s.Generation()
	s.AddUser("one")
	if s.Generation() != g0 {
		t.Fatal("append must not bump generation")
	}
	s.Clear()
	if s.Generation() == g0 {
		t.Fatal("Clear must bump generation")
	}
	g1 := s.Generation()
	for i := 0; i < 10; i++ {
		s.AddUser(strings.Repeat("x", 400))
	}
	if err := s.CompactTo(context.Background(), 200); err != nil {
		t.Fatalf("CompactTo: %v", err)
	}
	if s.Generation() == g1 {
		t.Fatal("CompactTo must bump generation")
	}
}

// TestRenderMessagesForSummaryKeepsMessageLineOrder verifies that restoring
// chronological order reverses whole entries, not the lines inside them.
func TestRenderMessagesForSummaryKeepsMessageLineOrder(t *testing.T) {
	t.Parallel()
	msgs := []Message{
		{Role: "user", Content: "line1\nline2\nline3"},
		{Role: "assistant", Content: "reply one\nreply two"},
	}
	out := renderMessagesForSummary(msgs, defaultMaxSummaryChars)
	if !strings.Contains(out, "line1\nline2\nline3") {
		t.Fatalf("multi-line message content got garbled:\n%s", out)
	}
	if !strings.Contains(out, "reply one\nreply two") {
		t.Fatalf("multi-line message content got garbled:\n%s", out)
	}
	if strings.Index(out, "line1") > strings.Index(out, "reply one") {
		t.Fatalf("older message must come before newer:\n%s", out)
	}
}

// TestCompactKeepsMultiToolBatchResults verifies that when an assistant turn
// issues multiple native tool calls in one batch, every consecutive role:"tool"
// result in the kept tail remains role:"tool" after compaction instead of
// having the 2nd+ results falsely converted to user observation envelopes.
func TestCompactKeepsMultiToolBatchResults(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 32768,
		SidecarModel:  "sidecar",
	}
	s := New(cfg)
	s.SetClient(capturingSidecarClient{summary: "summary"})

	for i := 0; i < 20; i++ {
		s.AddUser(strings.Repeat("x", 200))
	}

	calls := []llm.MessageToolCall{
		{Function: llm.MessageToolCallFunction{Name: "Read", Arguments: map[string]any{"file_path": "a.go"}}},
		{Function: llm.MessageToolCallFunction{Name: "Read", Arguments: map[string]any{"file_path": "b.go"}}},
		{Function: llm.MessageToolCallFunction{Name: "Grep", Arguments: map[string]any{"pattern": "foo"}}},
	}
	s.AddAssistantToolCalls("", calls)
	s.AddToolResult("Read", "content of a.go")
	s.AddToolResult("Read", "content of b.go")
	s.AddToolResult("Grep", "match in c.go")
	s.AddAssistant("All three tools succeeded.")

	if err := s.CompactTo(context.Background(), 200); err != nil {
		t.Fatalf("CompactTo failed: %v", err)
	}

	msgs := s.Messages()
	toolCount := 0
	for _, m := range msgs {
		if m.Role == "tool" {
			toolCount++
		}
		if m.Role == "user" && (strings.Contains(m.Content, "content of b.go") || strings.Contains(m.Content, "match in c.go")) {
			t.Fatalf("multi-tool batch result was falsely converted to user envelope: %#v", m)
		}
	}
	if toolCount != 3 {
		t.Fatalf("expected all 3 batch tool results to remain role:tool, got %d in %#v", toolCount, msgs)
	}
}

func TestCompactUsesDedicatedSidecarClientWhenSet(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 32,
		Model:         "main-model",
		SidecarModel:  "sidecar-model",
	}
	s := New(cfg)
	mainCalled := false
	sideCalled := false
	s.SetClient(capturingSidecarClient{
		summary: "from-main",
		onChat:  func(llm.ChatRequest) { mainCalled = true },
	})
	s.SetSidecarClient(capturingSidecarClient{
		summary: "from-dedicated-sidecar",
		onChat:  func(llm.ChatRequest) { sideCalled = true },
	})

	for i := 0; i < 40; i++ {
		s.AddUser(strings.Repeat("x", 40))
	}
	if err := s.Compact(context.Background(), true); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if !sideCalled || mainCalled {
		t.Fatalf("expected dedicated sidecar client to run compaction: sideCalled=%t mainCalled=%t", sideCalled, mainCalled)
	}
}

// TestCompactFallsBackToMainWhenSidecarFails verifies a sidecar that cannot be
// reached costs one failed request, not the summary: the main model retries the
// same compaction.
func TestCompactFallsBackToMainWhenSidecarFails(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 32,
		Model:         "main-model",
		SidecarModel:  "sidecar-model",
	}
	s := New(cfg)
	mainCalled := false
	var mainModel string
	s.SetClient(capturingSidecarClient{
		summary: "summary from main",
		onChat: func(req llm.ChatRequest) {
			mainCalled = true
			mainModel = req.Model
		},
	})
	s.SetSidecarClient(capturingSidecarClient{err: errors.New("sidecar unavailable")})

	for i := 0; i < 40; i++ {
		s.AddUser(strings.Repeat("x", 40))
	}
	if err := s.Compact(context.Background(), true); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if !mainCalled {
		t.Fatal("main model was never asked after the sidecar failed")
	}
	if mainModel != "main-model" {
		t.Fatalf("fallback used model %q, want main-model", mainModel)
	}
	msgs := s.Messages()
	if len(msgs) == 0 || !strings.Contains(msgs[0].Content, "summary from main") {
		t.Fatalf("expected the main model summary in the transcript, got %#v", msgs)
	}
}

// TestCompactFallsBackToMainWhenSidecarReplyIsBlank verifies an empty sidecar
// reply is treated like a failure instead of becoming the summary.
func TestCompactFallsBackToMainWhenSidecarReplyIsBlank(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 32,
		Model:         "main-model",
		SidecarModel:  "sidecar-model",
	}
	s := New(cfg)
	mainCalled := false
	s.SetClient(capturingSidecarClient{
		summary: "summary from main",
		onChat:  func(llm.ChatRequest) { mainCalled = true },
	})
	s.SetSidecarClient(capturingSidecarClient{summary: "   "})

	for i := 0; i < 40; i++ {
		s.AddUser(strings.Repeat("x", 40))
	}
	if err := s.Compact(context.Background(), true); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if !mainCalled {
		t.Fatal("blank sidecar reply should fall back to the main model")
	}
	msgs := s.Messages()
	if len(msgs) == 0 || !strings.Contains(msgs[0].Content, "summary from main") {
		t.Fatalf("expected the main model summary in the transcript, got %#v", msgs)
	}
}

// TestCompactKeepsStaticNoteWhenEveryModelFails verifies the last-resort
// behaviour is unchanged: compaction still finishes, with a note that says the
// history was truncated.
func TestCompactKeepsStaticNoteWhenEveryModelFails(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 32,
		Model:         "main-model",
		SidecarModel:  "sidecar-model",
	}
	s := New(cfg)
	s.SetClient(capturingSidecarClient{err: errors.New("main down")})
	s.SetSidecarClient(capturingSidecarClient{err: errors.New("sidecar down")})

	for i := 0; i < 40; i++ {
		s.AddUser(strings.Repeat("x", 40))
	}
	if err := s.Compact(context.Background(), true); err != nil {
		t.Fatalf("Compact must not fail when every summarizer is down: %v", err)
	}
	msgs := s.Messages()
	if len(msgs) == 0 || !strings.Contains(msgs[0].Content, "truncated to stay within context limits") {
		t.Fatalf("expected the truncation note, got %#v", msgs)
	}
}

// TestCompactionTargetsOrderAndDedup pins the fallback chain: sidecar first,
// main model second, and no second attempt at the same model name.
func TestCompactionTargetsOrderAndDedup(t *testing.T) {
	t.Parallel()
	mainClient := capturingSidecarClient{summary: "m"}
	sideClient := capturingSidecarClient{summary: "s"}
	cases := []struct {
		name string
		cfg  *config.Config
		want []string
	}{
		{"main only without a sidecar", &config.Config{Model: "main"}, []string{"main"}},
		{"sidecar then main", &config.Config{Model: "main", SidecarModel: "side"}, []string{"side", "main"}},
		{"repeated model name is not retried", &config.Config{Model: "same", SidecarModel: "same"}, []string{"same"}},
		{"blank main model is skipped", &config.Config{Model: " ", SidecarModel: "side"}, []string{"side"}},
		{"sidecar disabled by config", &config.Config{Model: "main", SidecarModel: "side", SidecarDisabled: true}, []string{"main"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			targets := compactionTargets(tc.cfg, mainClient, sideClient)
			got := make([]string, 0, len(targets))
			for _, target := range targets {
				got = append(got, target.model)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("targets = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("targets = %v, want %v", got, tc.want)
				}
			}
		})
	}
	if got := compactionTargets(nil, mainClient, sideClient); got != nil {
		t.Fatalf("nil config should yield no targets, got %v", got)
	}
}

// TestCompactRequestCarriesNumCtx verifies the summary request sizes num_ctx
// to its prompt so Ollama does not silently truncate the transcript being
// summarized with its own default context.
func TestCompactRequestCarriesNumCtx(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 8192,
		SidecarModel:  "sidecar",
	}
	s := New(cfg)
	var captured llm.ChatRequest
	s.SetClient(capturingSidecarClient{
		summary: "summary",
		onChat:  func(req llm.ChatRequest) { captured = req },
	})

	for i := 0; i < 80; i++ {
		s.AddUser(strings.Repeat("z", 200))
	}
	if err := s.Compact(context.Background(), true); err != nil {
		t.Fatalf("compact failed: %v", err)
	}
	if captured.Options.NumCtx <= 0 {
		t.Fatalf("expected NumCtx > 0 on the compaction request, got %+v", captured.Options)
	}
	capTokens := llm.NumCtxCap(cfg.ContextWindow)
	totalChars := len(captured.Messages[0].Content) + len(captured.Messages[1].Content)
	want := llm.StableNumCtxFor(totalChars, 1024, capTokens)
	if captured.Options.NumCtx != want {
		t.Fatalf("NumCtx = %d, want %d (chars=%d cap=%d)", captured.Options.NumCtx, want, totalChars, capTokens)
	}
	if captured.Options.NumCtx > capTokens {
		t.Fatalf("NumCtx %d exceeds cap %d", captured.Options.NumCtx, capTokens)
	}
	// The rendered input must fit under the cap uncapped, otherwise Ollama
	// would truncate it even with num_ctx set.
	if uncapped := llm.NumCtxFor(totalChars, 1024, 0); uncapped > capTokens {
		t.Fatalf("compaction input needs %d tokens but cap is %d", uncapped, capTokens)
	}
}

// TestCompactOnMainModelKeepsMainNumCtx verifies compaction falling back to the
// main model keeps ContextWindow so Ollama does not reload the main runner.
func TestCompactOnMainModelKeepsMainNumCtx(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		Model:         "main-model",
		ContextWindow: 32768,
	}
	s := New(cfg)
	var captured llm.ChatRequest
	s.SetClient(capturingSidecarClient{
		summary: "summary",
		onChat:  func(req llm.ChatRequest) { captured = req },
	})
	for i := 0; i < 24; i++ {
		s.AddUser(strings.Repeat("z", 200))
	}
	// Keep only a tiny tail so the summary prompt itself stays small (~4KB):
	// a prompt-sized num_ctx would pick 8192 here, while main chat uses 32768.
	if err := s.CompactTo(context.Background(), 200); err != nil {
		t.Fatalf("CompactTo failed: %v", err)
	}
	if len(captured.Messages) == 0 || len(captured.Messages[1].Content) == 0 {
		t.Fatal("expected compaction summary request to be sent")
	}
	if captured.Options.NumCtx != 32768 {
		t.Fatalf("main-model compaction NumCtx = %d, want 32768", captured.Options.NumCtx)
	}
}

// TestRenderMessagesForSummaryBoundsWholeOutput verifies maxChars bounds the
// ENTIRE rendered text — prior-summary prefix, omission marker and body —
// even with multi-byte content, so the caller's num_ctx sizing cannot be
// exceeded by an unbudgeted prefix.
func TestRenderMessagesForSummaryBoundsWholeOutput(t *testing.T) {
	t.Parallel()
	messages := []Message{{
		Role:    "user",
		Content: "[Earlier conversation summary]\n" + strings.Repeat("\u6458", 9000),
	}}
	for i := 0; i < 60; i++ {
		messages = append(messages, Message{Role: "user", Content: strings.Repeat("\u754c", 400)})
	}
	const budget = 4096
	out := renderMessagesForSummary(messages, budget)
	if len(out) > budget {
		t.Fatalf("rendered %d bytes exceeds budget %d", len(out), budget)
	}
	if !utf8.ValidString(out) {
		t.Fatal("rendered output splits a multi-byte rune")
	}
	if !strings.Contains(out, "…[clipped]") {
		t.Fatal("expected the oversized prior summary to be clipped")
	}
}

// TestSecondCompactionRequestFitsContextCap verifies that when a second
// compaction carries the first summary as prior context, the rendered input
// still fits the configured context window: (system+user bytes)/3 + 1024 +
// 256 stays under the cap, so Ollama does not silently truncate it.
func TestSecondCompactionRequestFitsContextCap(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 4096,
		SidecarModel:  "sidecar",
	}
	var captured llm.ChatRequest
	s := New(cfg)
	s.SetClient(capturingSidecarClient{
		// A multi-byte summary makes the next compaction's prior-context
		// prefix the expensive case.
		summary: strings.Repeat("\u6458", 4000),
		onChat:  func(req llm.ChatRequest) { captured = req },
	})

	for i := 0; i < 80; i++ {
		s.AddUser(strings.Repeat("z", 200))
	}
	if err := s.CompactTo(context.Background(), 30); err != nil {
		t.Fatalf("first compact: %v", err)
	}
	for i := 0; i < 80; i++ {
		s.AddUser(strings.Repeat("y", 200))
	}
	if err := s.CompactTo(context.Background(), 30); err != nil {
		t.Fatalf("second compact: %v", err)
	}

	if len(captured.Messages) != 2 {
		t.Fatalf("expected a system+user request, got %d messages", len(captured.Messages))
	}
	sys, user := captured.Messages[0].Content, captured.Messages[1].Content
	if !strings.Contains(user, "[Earlier conversation summary]") {
		t.Fatal("second compaction did not carry the prior summary")
	}
	if got := (len(sys)+len(user))/3 + 1024 + 256; got > cfg.ContextWindow {
		t.Fatalf("compaction input needs ~%d tokens, exceeds context window %d (user prompt %d bytes)", got, cfg.ContextWindow, len(user))
	}
	if uncapped := llm.NumCtxFor(len(sys)+len(user), 1024, 0); uncapped > llm.NumCtxCap(cfg.ContextWindow) {
		t.Fatalf("NumCtxFor uncapped = %d exceeds cap %d", uncapped, llm.NumCtxCap(cfg.ContextWindow))
	}
}

func TestCompactPreservesLatestUserChoiceAndAskUserAnswers(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Cwd:           t.TempDir(),
		SessionsDir:   t.TempDir(),
		ContextWindow: 8192,
		SidecarModel:  "sidecar",
	}
	s := New(cfg)
	s.SetClient(capturingSidecarClient{summary: "Earlier search found mirrors A, B, C."})

	s.AddUser("download dataset X")
	s.AddAssistant("I found three options: mirror A, mirror B, mirror C. How would you like to download it?")
	s.AddUser("I want option B saved in ./data")
	s.AddAssistantToolCalls("", []llm.MessageToolCall{{
		Function: llm.MessageToolCallFunction{
			Name:      "AskUserQuestion",
			Arguments: map[string]any{"prompt": "Archive format?"},
		},
	}})
	s.AddToolResult("AskUserQuestion", "{\"q1\":\"2\"}\n\n[assistant-hints]\nUser confirmed choice (do not re-ask):\n- Archive format?: [2] TAR.GZ\n[/assistant-hints]")

	for i := 0; i < 16; i++ {
		s.AddAssistantToolCalls("", []llm.MessageToolCall{{
			Function: llm.MessageToolCallFunction{Name: "Read", Arguments: map[string]any{"file_path": "step.txt"}},
		}})
		s.AddToolResult("Read", strings.Repeat("r", 300))
	}

	if err := s.CompactTo(context.Background(), 250); err != nil {
		t.Fatalf("first CompactTo failed: %v", err)
	}

	assertChoicesVisible := func(msgs []Message, stage string) {
		t.Helper()
		var hasFirst, hasChoice, hasAskAnswer bool
		for _, m := range msgs {
			if m.Role != "user" {
				continue
			}
			if m.Content == "download dataset X" && m.Anchor {
				hasFirst = true
			}
			if m.Content == "I want option B saved in ./data" && m.Anchor {
				hasChoice = true
			}
			if strings.HasPrefix(m.Content, ConfirmedChoicesAnchorPrefix) &&
				strings.Contains(m.Content, "Archive format?: [2] TAR.GZ") && m.Anchor {
				hasAskAnswer = true
			}
		}
		if !hasFirst || !hasChoice || !hasAskAnswer {
			t.Fatalf("%s missing preserved anchors (first=%t choice=%t ask=%t) in %#v",
				stage, hasFirst, hasChoice, hasAskAnswer, msgs)
		}
	}

	assertChoicesVisible(s.Messages(), "after first compaction")

	if err := s.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	reloaded := New(cfg)
	if err := reloaded.Load(s.ID()); err != nil {
		t.Fatalf("load: %v", err)
	}
	assertChoicesVisible(reloaded.Messages(), "after save/load")

	// Append more tool-only turns and compact a second time; anchors must stay
	// intact and never be archived twice.
	for i := 0; i < 16; i++ {
		reloaded.AddAssistantToolCalls("", []llm.MessageToolCall{{
			Function: llm.MessageToolCallFunction{Name: "Read", Arguments: map[string]any{"file_path": "more.txt"}},
		}})
		reloaded.AddToolResult("Read", strings.Repeat("y", 300))
	}
	if err := reloaded.CompactTo(context.Background(), 250); err != nil {
		t.Fatalf("second CompactTo failed: %v", err)
	}
	assertChoicesVisible(reloaded.Messages(), "after second compaction")
	for _, m := range reloaded.FullTranscript() {
		if m.Archived && m.Anchor {
			t.Fatalf("anchor message must never enter archive: %#v", m)
		}
	}
}
