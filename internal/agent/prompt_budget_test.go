package agent

import (
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/prompt"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

func newPromptBudgetAgent(t *testing.T, toolsKnown, toolsSupported bool) *Agent {
	t.Helper()
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:          "m",
		ContextWindow:  8000,
		Cwd:            tmp,
		SessionsDir:    tmp,
		ToolsKnown:     toolsKnown,
		ToolsSupported: toolsSupported,
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(&config.Config{YesMode: true})
	ag := New(cfg, fakeClient{}, reg, perm, sess, &fakeUI{})
	ag.work.currentGoal = "fix the failing test"
	return ag
}

func TestSystemPromptNativeModeHasNoXMLProtocol(t *testing.T) {
	t.Parallel()
	ag := newPromptBudgetAgent(t, true, true)
	p := ag.buildSystemPrompt()
	if strings.Contains(p, `<invoke name=`) {
		t.Fatalf("native-mode system prompt must not carry the XML protocol:\n%s", p)
	}
	if !strings.Contains(p, "# Tool use") {
		t.Fatal("native-mode system prompt should keep the tool guidelines")
	}
}

func TestSystemPromptXMLModeListsTools(t *testing.T) {
	t.Parallel()
	ag := newPromptBudgetAgent(t, true, false)
	p := ag.buildSystemPrompt()
	if !strings.Contains(p, `<invoke name="ToolName">`) {
		t.Fatalf("xml-mode system prompt must teach the invoke envelope:\n%s", p)
	}
	if !strings.Contains(p, "Read(") {
		t.Fatalf("xml-mode system prompt must list the tool catalogue:\n%s", p)
	}
}

func TestSystemPromptXMLModeWhenToolsUnknown(t *testing.T) {
	t.Parallel()
	ag := newPromptBudgetAgent(t, false, false)
	if !ag.xmlToolMode() {
		t.Fatal("unknown tool support should still offer the XML fallback")
	}
	p := ag.buildSystemPrompt()
	if !strings.Contains(p, `<invoke name="ToolName">`) {
		t.Fatal("unknown tool support should render the XML fallback protocol")
	}
	if !strings.Contains(p, "Native function calling is available and preferred") {
		t.Fatal("unknown tool support must keep native tools primary, not force XML-only")
	}
	if strings.Contains(p, "Use ONLY this") {
		t.Fatal("unknown tool support must not contradict native tools with XML-only wording")
	}
	if len(ag.nativeChatTools()) == 0 {
		t.Fatal("unknown tool support should send native tools optimistically")
	}
}

func TestSystemPromptOfflineDropsInternetClaim(t *testing.T) {
	t.Parallel()
	ag := newPromptBudgetAgent(t, true, true)
	ag.perm.SetOfflineMode(true)
	p := ag.buildSystemPrompt()
	if !strings.Contains(p, "# Offline Mode") {
		t.Fatalf("offline system prompt must include the offline block:\n%s", p)
	}
	if strings.Contains(p, "internet access") {
		t.Fatalf("offline system prompt must not claim internet access:\n%s", p)
	}
}

func TestGoalBlockHasNoInvokeSyntax(t *testing.T) {
	t.Parallel()
	out := prompt.Render("goal", struct{ Goal string }{Goal: "fix the failing test"})
	if strings.Contains(out, "<invoke") {
		t.Fatalf("goal block must not contain invoke syntax:\n%s", out)
	}
	if !strings.Contains(out, "fix the failing test") {
		t.Fatalf("goal block must carry the user goal:\n%s", out)
	}
}

func TestSystemPromptStableAcrossGoalChanges(t *testing.T) {
	t.Parallel()
	ag := newPromptBudgetAgent(t, true, true)
	ag.work.currentGoal = "first user request"
	p1 := ag.buildSystemPrompt()
	ag.work.currentGoal = "second user request"
	p2 := ag.buildSystemPrompt()
	if p1 != p2 {
		t.Fatal("system prompt must stay byte-identical across user goal changes to preserve prefix KV cache")
	}
	if strings.Contains(p1, "<<<USER_GOAL>>>") {
		t.Fatal("system prompt must not embed the per-turn goal")
	}
}

func TestGoalAnchoredInRuntimeStateNoteOnMultiStepTurn(t *testing.T) {
	t.Parallel()
	ag := newPromptBudgetAgent(t, true, true)
	ag.work.currentGoal = "fix the failing test"

	// Single-shot turn before any tool call: no duplicate goal reminder.
	if note := ag.runtimeStateNote(); note != "" {
		t.Fatalf("expected empty runtimeStateNote on fresh single-shot turn, got %q", note)
	}
	// Continuation prompt ("continua"): goal anchor appears immediately so the
	// resolved earlier ask is visible even before the first tool call.
	ag.sess.AddUser("continua")
	if note := ag.runtimeStateNote(); !strings.Contains(note, "fix the failing test") {
		t.Fatalf("expected goal anchor on continuation prompt, got %q", note)
	}
	ag.sess.Clear()
	// Short tool turn below threshold: no trailing user goal reminder yet so the
	// model does not re-open the turn with a repeated preamble.
	for i := 0; i < 3; i++ {
		ag.noteToolExecuted()
	}
	if note := ag.runtimeStateNote(); note != "" {
		t.Fatalf("expected empty runtimeStateNote on short tool turn, got %q", note)
	}
	// Long tool turn reaching threshold: goal is anchored at the tail.
	for i := 3; i < goalAnchorToolCallThreshold; i++ {
		ag.noteToolExecuted()
	}
	note := ag.runtimeStateNote()
	if !strings.Contains(note, "<<<USER_GOAL>>>") || !strings.Contains(note, "fix the failing test") {
		t.Fatalf("expected goal anchor in runtimeStateNote after reaching threshold, got %q", note)
	}
	// Compressed wire (masked or trimmed): goal is anchored even on a fresh turn.
	ag.resetTurnToolCalls()
	gen := ag.sess.Generation()
	ag.wire.mu.Lock()
	ag.wire.state = wireState{set: true, gen: gen, maskBefore: 2}
	ag.wire.mu.Unlock()
	if note := ag.runtimeStateNote(); !strings.Contains(note, "<<<USER_GOAL>>>") {
		t.Fatalf("expected goal anchor when wire masking is active, got %q", note)
	}
	ag.wire.mu.Lock()
	ag.wire.state = wireState{set: true, gen: gen, start: 1}
	ag.wire.mu.Unlock()
	if note := ag.runtimeStateNote(); !strings.Contains(note, "<<<USER_GOAL>>>") {
		t.Fatalf("expected goal anchor when wire window start > 0, got %q", note)
	}
}

// nativeSystemPromptTokenCeiling guards the prompt-size win from regressing.
// Measured after slimming base.md / tool_guidelines.md and removing redundant
// mission/task guidance at 745 estimated tokens; ceiling is +10%.
const nativeSystemPromptTokenCeiling = 820

func TestNativeSystemPromptWithinTokenBudget(t *testing.T) {
	t.Parallel()
	ag := newPromptBudgetAgent(t, true, true)
	est := session.EstimateTokens(ag.buildSystemPrompt())
	if est > nativeSystemPromptTokenCeiling {
		t.Fatalf("native system prompt estimate %d exceeds ceiling %d", est, nativeSystemPromptTokenCeiling)
	}
}

func TestSystemPromptInvalidatesOnVisionRoleAndSidecarVisionChanges(t *testing.T) {
	t.Parallel()
	ag := newPromptBudgetAgent(t, true, true)
	ag.cfg.VisionKnown = true
	ag.cfg.VisionAvailable = false

	p1 := ag.buildSystemPrompt()
	if !strings.Contains(p1, "Vision: NOT available") {
		t.Fatalf("expected NOT available vision prompt initially, got:\n%s", p1)
	}

	ag.cfg.SidecarModel = "moondream:latest"
	ag.cfg.SidecarVisionAvailable = true
	p2 := ag.buildSystemPrompt()
	if p2 == p1 || !strings.Contains(p2, "Vision: via SIDECAR") {
		t.Fatalf("expected system prompt cache to invalidate when sidecar vision changes:\n%s", p2)
	}

	if ag.cfg.RoleModels == nil {
		ag.cfg.RoleModels = make(map[config.Role]config.RoleModel)
	}
	ag.cfg.RoleModels[config.RoleVision] = config.RoleModel{Model: "qwen2-vl:7b"}
	p3 := ag.buildSystemPrompt()
	if p3 == p2 || !strings.Contains(p3, "Vision: via VISION MODEL") || !strings.Contains(p3, "qwen2-vl:7b") {
		t.Fatalf("expected system prompt cache to invalidate when vision role changes:\n%s", p3)
	}
}
