package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/vmem"
)

func TestTodoWriteMergeDuringPausedChecklistReplacesInsteadOfResurrecting(t *testing.T) {
	client := &captureChatClient{replies: []string{
		`<invoke name="TodoWrite">{"merge":true,"todos":[{"id":"2","content":"delete desktop shortcut","status":"in_progress"}]}</invoke>`,
		`<invoke name="TodoWrite">{"merge":true,"todos":[{"id":"2","content":"delete desktop shortcut","status":"completed"}]}</invoke>`,
		"Shortcut removed.",
	}}
	ag, _, reg := newTurnAgent(t, client)
	seedChecklist(t, reg, []tools.TodoItem{
		{ID: "1", Content: "create desktop shortcut", Status: tools.TodoStatusPending},
	})
	ag.sess.AddUser("create desktop shortcut")

	if err := ag.Run(context.Background(), "delete the desktop shortcut"); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if client.calls != 3 {
		t.Fatalf("model calls = %d, want 3 (Turn-1 TODO must not block Turn-2 completion)", client.calls)
	}
	items := ag.todoWriteTool().Store().Snapshot()
	if len(items) != 1 || items[0].ID != "2" || items[0].Status != tools.TodoStatusCompleted {
		t.Fatalf("unexpected final checklist: %#v", items)
	}
}

func TestCompletedTodosClearedOnNewTurnAndHiddenFromProgressBlock(t *testing.T) {
	client := &captureChatClient{replies: []string{"done"}}
	ag, _, reg := newTurnAgent(t, client)
	seedChecklist(t, reg, []tools.TodoItem{
		{ID: "1", Content: "create desktop shortcut", Status: tools.TodoStatusCompleted},
	})

	if block := ag.progressPromptBlock(); block != "" {
		t.Fatalf("expected empty progress block for completed checklist, got %q", block)
	}
	if err := ag.Run(context.Background(), "delete the desktop shortcut"); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if items := ag.todoWriteTool().Store().Snapshot(); len(items) != 0 {
		t.Fatalf("expected completed TODOs to be reset on fresh turn, got %#v", items)
	}
}

func TestWriteAndEditRecordCompletionInsideToolObservationWithoutAssistantNote(t *testing.T) {
	ag, _, reg := newTurnAgent(t, &fakeClient{})
	target := filepath.Join(ag.cfg.Cwd, "note.txt")

	writeTool := reg.Get("Write")
	if _, _, err := ag.executeTool(context.Background(), writeTool, "Write", map[string]any{
		"file_path": target,
		"contents":  "line1\nline2\n",
	}, toolExecutionMode{structured: true}); err != nil {
		t.Fatalf("Write executeTool failed: %v", err)
	}

	editTool := reg.Get("Edit")
	if _, _, err := ag.executeTool(context.Background(), editTool, "Edit", map[string]any{
		"file_path":  target,
		"old_string": "line2",
		"new_string": "line2-updated",
	}, toolExecutionMode{structured: true}); err != nil {
		t.Fatalf("Edit executeTool failed: %v", err)
	}

	if _, err := os.Stat(target); err != nil {
		t.Fatalf("expected target file on disk: %v", err)
	}

	msgs := ag.sess.MessagesReadOnly()
	for _, m := range msgs {
		if m.Role == "assistant" && strings.HasPrefix(m.Content, "[runtime] File ") {
			t.Fatalf("must not emit synthetic assistant note after edit: %#v", m)
		}
	}
	if len(msgs) != 2 || msgs[0].Role != "tool" || msgs[1].Role != "tool" {
		t.Fatalf("expected exactly two tool messages, got %#v", msgs)
	}
	if !strings.Contains(msgs[0].Content, "File written: "+target) {
		t.Fatalf("Write tool observation missing completion note: %q", msgs[0].Content)
	}
	if !strings.Contains(msgs[1].Content, "File updated: "+target) || !strings.Contains(msgs[1].Content, "(+1 -1)") {
		t.Fatalf("Edit tool observation missing completion note with delta: %q", msgs[1].Content)
	}

	notes := ag.recentCompletedFileRuntimeNotes(3)
	if len(notes) != 2 {
		t.Fatalf("recentCompletedFileRuntimeNotes len = %d, want 2 (%#v)", len(notes), notes)
	}
	if !strings.HasPrefix(notes[0], "File written: ") || !strings.HasPrefix(notes[1], "File updated: ") {
		t.Fatalf("unexpected recent notes: %#v", notes)
	}
}

func TestBuildOllamaMessagesWrapsRunContextInSingleRuntimeReminder(t *testing.T) {
	ag, _, _ := newTurnAgent(t, &fakeClient{})
	ag.sess.AddUser("remove shortcut")
	ag.mu.Lock()
	ag.work.currentGoal = "remove shortcut"
	ag.work.runContextBlocks = []string{"[RAG Context]\n// keep.go:1-2\npackage keep"}
	ag.mu.Unlock()

	msgs, _ := ag.buildOllamaMessages(context.Background(), "SYS")
	if len(msgs) != 3 {
		t.Fatalf("wire message count = %d, want 3 (system + user + single runtime_reminder): %#v", len(msgs), msgs)
	}
	tail := msgs[2]
	if tail.Role != "user" {
		t.Fatalf("tail role = %q, want user", tail.Role)
	}
	if !strings.HasPrefix(tail.Content, session.RuntimeReminderPrefix) || !strings.HasSuffix(tail.Content, "[/runtime_reminder]") {
		t.Fatalf("expected single runtime_reminder wrapper, got %q", tail.Content)
	}
	if !strings.Contains(tail.Content, "[RAG Context]") || !strings.Contains(tail.Content, "# Current user goal") {
		t.Fatalf("expected combined RAG and goal blocks in tail, got %q", tail.Content)
	}
}

func TestInvalidateRunContextAfterEditDropsMatchingRAGChunks(t *testing.T) {
	ag, _, _ := newTurnAgent(t, &fakeClient{})
	ag.mu.Lock()
	ag.work.runContextBlocks = []string{
		"[RAG Context]\n// internal/app/shortcut.go:10-20\ncreateShortcut()\n// internal/app/other.go:1-5\nkeepMe()",
	}
	ag.mu.Unlock()

	edited := filepath.Join(ag.cfg.Cwd, "internal/app/shortcut.go")
	ag.invalidateRunContextAfterEdit(edited)
	got := ag.runContextNote()
	if strings.Contains(got, "shortcut.go") {
		t.Fatalf("expected edited chunk to be removed, got %q", got)
	}
	if !strings.Contains(got, "other.go") || !strings.Contains(got, "keepMe()") {
		t.Fatalf("expected unrelated chunk to remain, got %q", got)
	}

	ag.invalidateRunContextAfterEdit(filepath.Join(ag.cfg.Cwd, "internal/app/other.go"))
	if got := ag.runContextNote(); got != "" {
		t.Fatalf("expected empty runContextNote after all RAG chunks invalidated, got %q", got)
	}
}

func TestWindowForWireFramesSupersededAnchorOnly(t *testing.T) {
	hist := []session.Message{
		{Role: "user", Content: "[Earlier conversation summary]\nsummary"},
		{Role: "user", Content: "create desktop shortcut", Anchor: true},
		{Role: "user", Content: session.ConfirmedChoicesAnchorPrefix + "\n- Confirm?: yes", Anchor: true},
		{Role: "user", Content: "delete desktop shortcut"},
	}
	wire := windowForWire(hist, 0)
	if !strings.HasPrefix(wire[1].Content, earlierUserAnchorPrefix) {
		t.Fatalf("expected superseded anchor to be framed as historical context, got %q", wire[1].Content)
	}
	if hist[1].Content != "create desktop shortcut" {
		t.Fatalf("stored transcript message must not be mutated, got %q", hist[1].Content)
	}
	if strings.HasPrefix(wire[2].Content, earlierUserAnchorPrefix) {
		t.Fatalf("confirmed choices anchor must not be framed as superseded, got %q", wire[2].Content)
	}
	if wire[3].Content != "delete desktop shortcut" {
		t.Fatalf("latest user request must stay verbatim, got %q", wire[3].Content)
	}

	sole := []session.Message{
		{Role: "user", Content: "[Earlier conversation summary]\nsummary"},
		{Role: "user", Content: "finish the migration", Anchor: true},
		{Role: "assistant", Content: "working"},
	}
	soleWire := windowForWire(sole, 0)
	if soleWire[1].Content != "finish the migration" {
		t.Fatalf("sole active anchor must stay verbatim, got %q", soleWire[1].Content)
	}
}

func TestRefreshRecalledMemoryUsesPagedModeWithoutLegacySessionMemory(t *testing.T) {
	ctx := context.Background()
	ag, _ := newTestAgent(t, "", fakeClient{})
	defer ag.Close()

	if err := ag.EnablePagedContext(ctx, vmem.ModeHybrid); err != nil {
		t.Fatalf("EnablePagedContext: %v", err)
	}
	ag.vmemIngestUserTurn(ctx, "delete desktop shortcut")
	ag.vmemIngestAssistantTurn(ctx, "removed shortcut from Desktop", nil)
	if _, err := ag.PagedMemoryConsolidateText(ctx); err != nil {
		t.Fatalf("consolidate: %v", err)
	}

	ag.mu.Lock()
	ag.work.currentGoal = "desktop shortcut"
	ag.work.runContextBlocks = []string{"[Session memory]\n- stale legacy memory"}
	ag.mu.Unlock()

	ag.refreshRecalledMemory(ctx)
	got := ag.runContextNote()
	if strings.Contains(got, "[Session memory]") {
		t.Fatalf("paged mode must not keep or inject legacy [Session memory], got %q", got)
	}
	if !strings.Contains(got, "[Paged memory recall]") {
		t.Fatalf("expected refreshed [Paged memory recall] block, got %q", got)
	}
}

func TestBuildOllamaMessagesCombinedTailEmptyHist(t *testing.T) {
	ag, _, _ := newTurnAgent(t, &fakeClient{})
	ag.mu.Lock()
	ag.work.currentGoal = "resume task"
	ag.work.runContextBlocks = []string{"# Resume checkpoint\nNext action: step 2"}
	ag.mu.Unlock()

	msgs, _ := ag.buildOllamaMessages(context.Background(), "SYS")
	if len(msgs) != 2 {
		t.Fatalf("expected system + single runtime_reminder message, got %#v", msgs)
	}
	if msgs[1].Role != "user" || !strings.HasPrefix(msgs[1].Content, session.RuntimeReminderPrefix) {
		t.Fatalf("expected wrapped runtime_reminder on empty hist, got %#v", msgs[1])
	}
}

func TestWindowForWirePreservesNativeToolCalls(t *testing.T) {
	hist := []session.Message{
		{Role: "user", Content: "old ask", Anchor: true},
		{Role: "assistant", ToolCalls: []llm.MessageToolCall{{Function: llm.MessageToolCallFunction{Name: "Read"}}}},
		{Role: "tool", ToolName: "Read", Content: "data"},
		{Role: "user", Content: "new ask"},
	}
	wire := windowForWire(hist, 0)
	if len(wire) != 4 || wire[1].Role != "assistant" || wire[2].Role != "tool" {
		t.Fatalf("unexpected wire messages: %#v", wire)
	}
	if !strings.HasPrefix(wire[0].Content, earlierUserAnchorPrefix) {
		t.Fatalf("expected old anchor framed, got %q", wire[0].Content)
	}
}
