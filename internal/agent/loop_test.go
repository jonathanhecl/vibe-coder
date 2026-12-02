package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/ollama"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

type fakeClient struct{}

type sequenceClient struct {
	fakeClient
	replies []string
	calls   int
}

func (c *sequenceClient) Chat(context.Context, ollama.ChatRequest) (<-chan ollama.Chunk, error) {
	if c.calls >= len(c.replies) {
		return nil, context.Canceled
	}
	reply := c.replies[c.calls]
	c.calls++
	ch := make(chan ollama.Chunk, 1)
	ch <- ollama.Chunk{Delta: reply, Done: true}
	close(ch)
	return ch, nil
}

// nativeSequenceClient replays canned native tool-call turns.
type nativeSequenceClient struct {
	fakeClient
	turns []ollama.Chunk
	calls int
}

func (c *nativeSequenceClient) Chat(_ context.Context, _ ollama.ChatRequest) (<-chan ollama.Chunk, error) {
	if c.calls >= len(c.turns) {
		return nil, context.Canceled
	}
	turn := c.turns[c.calls]
	c.calls++
	ch := make(chan ollama.Chunk, 1)
	ch <- turn
	close(ch)
	return ch, nil
}

func TestFileEditCompletionNote(t *testing.T) {
	note := fileEditCompletionNote("Write", map[string]any{"file_path": "scripts/run_comfyui.bat"})
	if note != "File written: scripts/run_comfyui.bat." {
		t.Fatalf("expected written note, got %q", note)
	}
	if got := fileEditCompletionNote("Edit", map[string]any{"file_path": "a.txt"}); got != "File updated: a.txt." {
		t.Fatalf("expected updated note, got %q", got)
	}
	if got := fileEditCompletionNote("Read", map[string]any{"file_path": "a.txt"}); got != "" {
		t.Fatalf("expected empty note for non-edit tool, got %q", got)
	}
}

func (fakeClient) Tags(context.Context) ([]ollama.Model, error) { return nil, nil }
func (fakeClient) Version(context.Context) (string, error)      { return "0.0.0", nil }
func (fakeClient) ChatSync(context.Context, ollama.ChatRequest) (ollama.ChatResponse, error) {
	return ollama.ChatResponse{Content: "summary"}, nil
}
func (fakeClient) Pull(context.Context, string, func(ollama.PullEvent)) error { return nil }
func (fakeClient) Chat(_ context.Context, _ ollama.ChatRequest) (<-chan ollama.Chunk, error) {
	ch := make(chan ollama.Chunk, 1)
	ch <- ollama.Chunk{Delta: "ok", Done: true}
	close(ch)
	return ch, nil
}

type fakeUI struct {
	calls       int
	startTurns  int
	userPrompts int
	endTurns    int
}

func (f *fakeUI) StartESCMonitor(func()) error { return nil }
func (f *fakeUI) StopESCMonitor()              {}
func (f *fakeUI) StartTurn()                   { f.startTurns++ }
func (f *fakeUI) StartUserPrompt()             { f.userPrompts++ }
func (f *fakeUI) EndTurn()                     { f.endTurns++ }
func (f *fakeUI) SetPlanMode(bool)             {}
func (f *fakeUI) StreamAssistant(string)       {}
func (f *fakeUI) EndAssistant(tui.TurnUsage)   {}
func (f *fakeUI) StreamThinking(string)        {}
func (f *fakeUI) EndThinking()                 {}
func (f *fakeUI) StartWaiting(string)          {}
func (f *fakeUI) StopWaiting()                 {}
func (f *fakeUI) ShowToolCall(string, map[string]any) {
	f.calls++
}
func (f *fakeUI) ShowToolResult(string, string, bool, map[string]any) {}
func (f *fakeUI) ShowTodos([]tui.TodoItem)                            {}
func (f *fakeUI) AskPermission(string, map[string]any) tui.Decision {
	return tui.DecisionAllowOnce
}
func (f *fakeUI) GetInput(string) (string, error) { return "", nil }
func (f *fakeUI) Stop()                           {}
func (f *fakeUI) CollapseAssistantOutput()        {}

func TestRunGlobOnce(t *testing.T) {
	tmp := t.TempDir()
	internalDir := filepath.Join(tmp, "internal")
	if err := os.MkdirAll(internalDir, 0o755); err != nil {
		t.Fatalf("mkdir internal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(internalDir, "a.go"), []byte("package internal"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	t.Chdir(tmp)

	cfg := &config.Config{
		Model:         "llama3.2:3b",
		ContextWindow: 32768,
		MaxTokens:     128,
		Temperature:   0.2,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	ui := &fakeUI{}
	ag := New(cfg, fakeClient{}, reg, perm, sess, ui)

	err := ag.Run(context.Background(), "list .go files in ./internal using Glob")
	if err != nil {
		t.Fatalf("run agent: %v", err)
	}
	if ui.calls != 1 {
		t.Fatalf("expected exactly one tool call, got %d", ui.calls)
	}
	if sess.MessageCount() < 2 {
		t.Fatalf("expected session messages to be appended")
	}
}

func TestRunStoresAssistantToolRequestBeforeObservation(t *testing.T) {
	tmp := t.TempDir()
	filePath := filepath.ToSlash(filepath.Join(tmp, "auto.py"))
	if err := os.WriteFile(filePath, []byte("print('hello')\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	cfg := &config.Config{
		Model:         "test-model",
		ContextWindow: 32768,
		MaxTokens:     128,
		Temperature:   0.2,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	ui := &fakeUI{}
	client := &sequenceClient{replies: []string{
		`<invoke name="Read">{"file_path":"` + filePath + `"}</invoke>`,
		"The file prints hello.",
	}}
	ag := New(cfg, client, reg, perm, sess, ui)

	if err := ag.Run(context.Background(), "analyze auto.py"); err != nil {
		t.Fatalf("run agent: %v", err)
	}
	msgs := sess.Messages()
	if len(msgs) != 4 {
		t.Fatalf("expected user, assistant tool request, tool result, assistant final; got %d messages: %#v", len(msgs), msgs)
	}
	if msgs[1].Role != "assistant" || !strings.Contains(msgs[1].Content, `<invoke name="Read">`) {
		t.Fatalf("expected assistant tool request at message 2, got %#v", msgs[1])
	}
	if msgs[2].Role != "user" || !strings.Contains(msgs[2].Content, "[tool_result name=Read]") {
		t.Fatalf("expected Read observation at message 3, got %#v", msgs[2])
	}
	if msgs[3].Role != "assistant" || msgs[3].Content != "The file prints hello." {
		t.Fatalf("expected final assistant response at message 4, got %#v", msgs[3])
	}
}

func TestRunExecutesPipeInvokeToolCall(t *testing.T) {
	tmp := t.TempDir()
	filePath := filepath.ToSlash(filepath.Join(tmp, "auto.py"))
	if err := os.WriteFile(filePath, []byte("print('hello')\n"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	cfg := &config.Config{
		Model:         "test-model",
		ContextWindow: 32768,
		MaxTokens:     128,
		Temperature:   0.2,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	ui := &fakeUI{}
	client := &sequenceClient{replies: []string{
		`<|tool_call>invoke name="Read">{"file_path":"` + filePath + `"}</invoke>`,
		"The file prints hello.",
	}}
	ag := New(cfg, client, reg, perm, sess, ui)

	if err := ag.Run(context.Background(), "analyze auto.py"); err != nil {
		t.Fatalf("run agent: %v", err)
	}
	if ui.calls != 1 {
		t.Fatalf("expected one tool call, got %d", ui.calls)
	}
	if client.calls != 2 {
		t.Fatalf("expected two client calls, got %d", client.calls)
	}
	msgs := sess.Messages()
	if len(msgs) != 4 {
		t.Fatalf("expected user, assistant tool request, tool result, assistant final; got %d messages: %#v", len(msgs), msgs)
	}
	if msgs[2].Role != "user" || !strings.Contains(msgs[2].Content, "[tool_result name=Read]") || !strings.Contains(msgs[2].Content, "print('hello')") {
		t.Fatalf("expected Read observation at message 3, got %#v", msgs[2])
	}
	if msgs[3].Role != "assistant" || msgs[3].Content != "The file prints hello." {
		t.Fatalf("expected final assistant response at message 4, got %#v", msgs[3])
	}
}

func TestRunExecutesMultipleToolsPerReply(t *testing.T) {
	tmp := t.TempDir()
	aPath := filepath.Join(tmp, "a.txt")
	bPath := filepath.Join(tmp, "b.txt")
	if err := os.WriteFile(aPath, []byte("hello a\n"), 0o644); err != nil {
		t.Fatalf("write fixture a: %v", err)
	}
	if err := os.WriteFile(bPath, []byte("hello b\n"), 0o644); err != nil {
		t.Fatalf("write fixture b: %v", err)
	}

	cfg := &config.Config{
		Model:         "test-model",
		ContextWindow: 32768,
		MaxTokens:     128,
		Temperature:   0.2,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	ui := &fakeUI{}
	client := &sequenceClient{replies: []string{
		`<invoke name="Read">{"file_path":"` + filepath.ToSlash(aPath) + `"}</invoke>` +
			`<invoke name="Read">{"file_path":"` + filepath.ToSlash(bPath) + `"}</invoke>`,
		"Both files read.",
	}}
	ag := New(cfg, client, reg, perm, sess, ui)

	if err := ag.Run(context.Background(), "read both files"); err != nil {
		t.Fatalf("run agent: %v", err)
	}
	if ui.calls != 2 {
		t.Fatalf("expected two tool calls in one reply, got %d", ui.calls)
	}
}

func TestRunExecutesNativeToolCalls(t *testing.T) {
	tmp := t.TempDir()
	aPath := filepath.Join(tmp, "a.txt")
	if err := os.WriteFile(aPath, []byte("hello a\n"), 0o644); err != nil {
		t.Fatalf("write fixture a: %v", err)
	}

	cfg := &config.Config{
		Model:         "test-model",
		ContextWindow: 32768,
		MaxTokens:     128,
		Temperature:   0.2,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	ui := &fakeUI{}
	client := &nativeSequenceClient{turns: []ollama.Chunk{
		{
			ToolCalls: []ollama.MessageToolCall{
				{Function: ollama.MessageToolCallFunction{Name: "Read", Arguments: map[string]any{"file_path": filepath.ToSlash(aPath)}}},
			},
			Done: true,
		},
		{Delta: "File read.", Done: true},
	}}
	ag := New(cfg, client, reg, perm, sess, ui)

	if err := ag.Run(context.Background(), "read the file"); err != nil {
		t.Fatalf("run agent: %v", err)
	}
	if ui.calls != 1 {
		t.Fatalf("expected one native tool call, got %d", ui.calls)
	}
	msgs := sess.Messages()
	found := false
	toolObs := false
	for _, m := range msgs {
		if m.Role == "assistant" && len(m.ToolCalls) == 1 && m.ToolCalls[0].Function.Name == "Read" {
			found = true
		}
		if m.Role == "tool" && m.ToolName == "Read" {
			toolObs = true
		}
	}
	if !found || !toolObs {
		t.Fatalf("expected structured native history, got %#v", msgs)
	}
}

func TestNativeChatToolsRespectsKnownUnsupported(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:          "tiny",
		ContextWindow:  4096,
		MaxTokens:      32,
		Cwd:            tmp,
		SessionsDir:    filepath.Join(tmp, "sessions"),
		ToolsKnown:     true,
		ToolsSupported: false,
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	ag := New(cfg, fakeClient{}, reg, perm, sess, &fakeUI{})
	if got := ag.nativeChatTools(); got != nil {
		t.Fatalf("expected no native tools for known-unsupported model, got %d", len(got))
	}
	cfg.ToolsSupported = true
	if got := ag.nativeChatTools(); len(got) == 0 {
		t.Fatal("expected native tools for supported model")
	}
}

func TestInferGlob(t *testing.T) {
	name, params, ok := inferSingleToolCall("list .go files in ./internal using Glob")
	if !ok || name != "Glob" {
		t.Fatalf("expected glob inference")
	}
	if !strings.Contains(params["pattern"].(string), "*.go") {
		t.Fatalf("unexpected pattern: %v", params["pattern"])
	}
}

func TestDetectParallelTasks(t *testing.T) {
	t.Parallel()
	tasks, ok := detectParallelTasks("1. summarize repo\n2. list TODOs")
	if !ok || len(tasks) != 2 {
		t.Fatalf("expected parallel tasks from numbered input, got ok=%t len=%d", ok, len(tasks))
	}
}

func TestPlanModeWriteGuard(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "llama3.2:3b",
		ContextWindow: 32768,
		MaxTokens:     128,
		Temperature:   0.2,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	ui := &fakeUI{}
	ag := New(cfg, fakeClient{}, reg, perm, sess, ui)
	ag.EnterPlanMode()

	if ag.isWriteAllowedInPlan(map[string]any{"file_path": filepath.Join(tmp, "notes.txt")}) {
		t.Fatalf("write outside .vibe-coder/plans should be blocked in plan mode")
	}
	allowed := filepath.Join(tmp, ".vibe-coder", "plans", "a.txt")
	if !ag.isWriteAllowedInPlan(map[string]any{"file_path": allowed}) {
		t.Fatalf("write inside .vibe-coder/plans should be allowed in plan mode")
	}
}
