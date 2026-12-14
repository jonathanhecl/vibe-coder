package onboarding

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// TestProviderTableAlignsColumns guards the server list layout: every row must
// start its endpoint column at the same offset, otherwise the table reads as
// ragged noise.
func TestProviderTableAlignsColumns(t *testing.T) {
	var buf bytes.Buffer
	w := &wizard{out: &buf, style: tui.NewStyleForTest(false), localHost: defaultOllamaHost, secretFD: -1}
	rows := w.serverRows()
	w.providerTable(rows)

	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != len(rows) {
		t.Fatalf("expected %d rows, got %d:\n%s", len(rows), len(lines), buf.String())
	}
	var endpointColumn, detailColumn int
	for i, row := range rows {
		line := lines[i]
		endpointAt := strings.Index(line, row.Endpoint)
		if endpointAt < 0 {
			t.Fatalf("row %d (%s) does not show its endpoint %q:\n%s", i, row.Name, row.Endpoint, line)
		}
		detailAt := strings.Index(line, row.Detail)
		if detailAt < 0 {
			t.Fatalf("row %d (%s) does not show its detail %q:\n%s", i, row.Name, row.Detail, line)
		}
		if i == 0 {
			endpointColumn, detailColumn = endpointAt, detailAt
			continue
		}
		if endpointAt != endpointColumn || detailAt != detailColumn {
			t.Fatalf("row %d (%s) breaks column alignment: endpoint at %d (want %d), detail at %d (want %d):\n%s",
				i, row.Name, endpointAt, endpointColumn, detailAt, detailColumn, buf.String())
		}
	}
}

// TestPrintIntroMentionsProviders keeps the welcome honest: it must not claim
// Ollama is the only option, and it must still read as a two-step setup.
func TestPrintIntroMentionsProviders(t *testing.T) {
	var buf bytes.Buffer
	w := &wizard{out: &buf, style: tui.NewStyleForTest(false), localHost: defaultOllamaHost, secretFD: -1}
	w.printIntro("1.2.3")
	out := buf.String()

	for _, want := range []string{"vibe 1.2.3", "Two steps to your first run."} {
		if !strings.Contains(out, want) {
			t.Fatalf("intro is missing %q:\n%s", want, out)
		}
	}
	for _, stale := range []string{"Works with Ollama or any Ollama-compatible host", "Host setup"} {
		if strings.Contains(out, stale) {
			t.Fatalf("intro still contains stale copy %q:\n%s", stale, out)
		}
	}
}
