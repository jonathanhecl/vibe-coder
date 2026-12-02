package agent

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

func newTurnClockAgent(t *testing.T) (*Agent, *fakeUI) {
	t.Helper()
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "llama3.2:3b",
		ContextWindow: 32768,
		MaxTokens:     64,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	sess := session.New(cfg)
	ui := &fakeUI{}
	ag := New(cfg, fakeClient{}, tools.NewRegistry(), permissions.NewManager(&config.Config{YesMode: true}), sess, ui)
	return ag, ui
}

// The live box counts from the user's last prompt: a new prompt restarts the
// clock, and every turn closes its own span so idle gaps are not counted.
func TestRunStartsTheTotalClockOnAUserPrompt(t *testing.T) {
	ag, ui := newTurnClockAgent(t)

	if err := ag.Run(context.Background(), "arregla el parser"); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if ui.userPrompts != 1 {
		t.Fatalf("StartUserPrompt calls = %d, want 1", ui.userPrompts)
	}
	if ui.endTurns != 1 {
		t.Fatalf("EndTurn calls = %d, want 1", ui.endTurns)
	}
}

// "continue" is the same request still working, so it must not restart the
// clock: only the turn span is added to it.
func TestRunDoesNotRestartTheClockOnContinue(t *testing.T) {
	ag, ui := newTurnClockAgent(t)

	if err := ag.Run(context.Background(), "arregla el parser"); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if err := ag.Run(context.Background(), "continue"); err != nil {
		t.Fatalf("continue Run: %v", err)
	}

	if ui.userPrompts != 1 {
		t.Fatalf("a typed continue restarted the clock (%d restarts)", ui.userPrompts)
	}
	if ui.endTurns != 2 {
		t.Fatalf("EndTurn calls = %d, want one per turn", ui.endTurns)
	}
}
