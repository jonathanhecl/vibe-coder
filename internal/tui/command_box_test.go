package tui

import (
	"bytes"
	"testing"
)

// A non-terminal writer keeps the plain body: pipes and logs must stay
// parseable, so the border is only drawn on a real terminal.
func TestWriteCommandBoxFallsBackToPlainText(t *testing.T) {
	var out bytes.Buffer
	WriteCommandBox(&out, NewStyleForTest(false), "/save", "Saved settings\n")
	if got := out.String(); got != "Saved settings\n" {
		t.Fatalf("WriteCommandBox = %q, want the plain body", got)
	}
}

func TestWriteCommandBoxIgnoresEmptyOutput(t *testing.T) {
	var out bytes.Buffer
	WriteCommandBox(&out, NewStyleForTest(false), "/save", "\n\n")
	if out.Len() != 0 {
		t.Fatalf("empty output should not draw anything, got %q", out.String())
	}
}
