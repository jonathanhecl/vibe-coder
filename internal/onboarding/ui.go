package onboarding

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/ollama"
)

const (
	// optionWidth caps long model names so the list never wraps in a normal
	// terminal. Full names are still written to the config file.
	optionWidth = 74
	// ruleWidth is the width of the header underline.
	ruleWidth = 52
)

func (w *wizard) printIntro(buildVersion string) {
	version := strings.TrimSpace(buildVersion)
	if w.style.Enabled() {
		fmt.Fprintln(w.out)
		fmt.Fprintf(w.out, "  %s %s\n", w.style.BoldBrightGreen("vibe"), w.style.DimGreen(version))
		fmt.Fprintf(w.out, "  %s\n", w.style.Gray(strings.Repeat("─", ruleWidth)))
		fmt.Fprintf(w.out, "  %s\n", w.style.Bold("Two steps to your first run."))
		fmt.Fprintf(w.out, "  %s\n", w.style.Dim("Pick a model server, then pick the model vibe runs as main."))
		return
	}
	fmt.Fprintf(w.out, "\nvibe %s\n", version)
	fmt.Fprintln(w.out, "Two steps to your first run.")
	fmt.Fprintln(w.out, "Pick a model server, then pick the model vibe runs as main.")
}

// section renders a numbered step header. Pass total=0 to omit the counter.
func (w *wizard) section(step, total int, title string) {
	if w.style.Enabled() {
		counter := ""
		if total > 0 {
			counter = fmt.Sprintf("%d/%d", step, total)
		}
		fmt.Fprintf(w.out, "\n  %s %s  %s\n", w.style.BoldMagenta("▸"), w.style.BoldCyan(counter), w.style.Bold(title))
		return
	}
	if total > 0 {
		fmt.Fprintf(w.out, "\nStep %d/%d: %s\n", step, total, title)
		return
	}
	fmt.Fprintf(w.out, "\n%s\n", title)
}

// providerRow is one line of the server list: the key the user types, the
// server name, its default endpoint and a short hint.
type providerRow struct {
	Key      string
	Name     string
	Endpoint string
	Detail   string
}

// providerTable aligns the server list in three columns so the endpoints and
// the hints read as a table instead of a wall of text.
func (w *wizard) providerTable(rows []providerRow) {
	nameWidth, endpointWidth := 0, 0
	for _, r := range rows {
		nameWidth = max(nameWidth, utf8.RuneCountInString(r.Name))
		endpointWidth = max(endpointWidth, utf8.RuneCountInString(r.Endpoint))
	}
	for _, r := range rows {
		namePad := strings.Repeat(" ", nameWidth-utf8.RuneCountInString(r.Name))
		endpointPad := strings.Repeat(" ", endpointWidth-utf8.RuneCountInString(r.Endpoint))
		if w.style.Enabled() {
			fmt.Fprintf(w.out, "  %s %s%s  %s%s  %s\n",
				w.style.BoldBrightGreen("["+r.Key+"]"),
				w.style.BrightWhite(r.Name), namePad,
				w.style.Gray(r.Endpoint), endpointPad,
				w.style.Dim(r.Detail))
			continue
		}
		fmt.Fprintf(w.out, "  [%s] %s%s  %s%s  %s\n", r.Key, r.Name, namePad, r.Endpoint, endpointPad, r.Detail)
	}
}

func (w *wizard) label(text string) {
	if w.style.Enabled() {
		fmt.Fprintf(w.out, "%s %s\n", w.style.BoldCyan("•"), w.style.BoldCyan(text))
		return
	}
	fmt.Fprintln(w.out, text+":")
}

// option renders a numbered menu entry. Optional tags (for example
// "recommended" or "tools") are shown dimmed in styled output and as a plain
// parenthesized suffix otherwise, so the single model list stays informative.
func (w *wizard) option(key, text string, tags ...string) {
	text = truncateRunes(text, optionWidth)
	if w.style.Enabled() {
		line := fmt.Sprintf("  %s %s", w.style.BoldBrightGreen("["+key+"]"), text)
		if len(tags) > 0 {
			line += "  " + strings.Join(w.style.CapabilityTags(tags), w.style.Dim(" · "))
		}
		fmt.Fprintln(w.out, line)
		return
	}
	suffix := ""
	if len(tags) > 0 {
		suffix = "  (" + strings.Join(tags, " · ") + ")"
	}
	fmt.Fprintf(w.out, "  [%s] %s%s\n", key, text, suffix)
}

func (w *wizard) subtle(text string) {
	if w.style.Enabled() {
		fmt.Fprintln(w.out, w.style.Dim(text))
		return
	}
	fmt.Fprintln(w.out, text)
}

// hint prints a muted, indented aside next to a prompt.
func (w *wizard) hint(text string) {
	if w.style.Enabled() {
		fmt.Fprintf(w.out, "  %s\n", w.style.Gray(text))
		return
	}
	fmt.Fprintln(w.out, text)
}

func (w *wizard) warn(text string) {
	if w.style.Enabled() {
		fmt.Fprintf(w.out, "%s %s\n", w.style.BoldRed("!"), w.style.Yellow(text))
		return
	}
	fmt.Fprintln(w.out, text)
}

func (w *wizard) good(text string) {
	if w.style.Enabled() {
		fmt.Fprintf(w.out, "%s %s\n", w.style.BoldGreen("✓"), w.style.BrightGreen(text))
		return
	}
	fmt.Fprintln(w.out, text)
}

func (w *wizard) selected(text string) {
	if w.style.Enabled() {
		fmt.Fprintf(w.out, "%s %s %s\n", w.style.DimGreen("vibe"), w.style.DimGreen("›"), w.style.BrightGreen(text))
		return
	}
	fmt.Fprintln(w.out, text)
}

type kvRow struct {
	Key   string
	Value string
}

// summaryBox prints the closing summary. The styled variant draws a box sized
// to its content; plain output stays line-based for logs and pipes.
func (w *wizard) summaryBox(title string, rows []kvRow) {
	if !w.style.Enabled() {
		fmt.Fprintf(w.out, "\n--- %s ---\n", title)
		for _, r := range rows {
			fmt.Fprintf(w.out, "%s: %s\n", r.Key, r.Value)
		}
		return
	}

	keyWidth := 0
	width := utf8.RuneCountInString(title)
	for _, r := range rows {
		if l := utf8.RuneCountInString(r.Key); l > keyWidth {
			keyWidth = l
		}
	}
	for _, r := range rows {
		if l := keyWidth + 2 + utf8.RuneCountInString(r.Value); l > width {
			width = l
		}
	}
	if width < 34 {
		width = 34
	}

	border := func(s string) string { return w.style.Cyan(s) }
	hr := func(left, right string) string {
		return border(left + strings.Repeat("─", width+2) + right)
	}

	fmt.Fprintln(w.out)
	fmt.Fprintln(w.out, hr("╭", "╮"))
	titleContent := " " + title + strings.Repeat(" ", width-utf8.RuneCountInString(title)+1)
	fmt.Fprintln(w.out, border("│")+w.style.BoldBrightGreen(titleContent)+border("│"))
	fmt.Fprintln(w.out, hr("├", "┤"))
	for _, r := range rows {
		valPad := width - keyWidth - 2 - utf8.RuneCountInString(r.Value)
		content := " " + w.style.BoldCyan(r.Key) +
			strings.Repeat(" ", keyWidth-utf8.RuneCountInString(r.Key)) +
			"  " + w.style.BrightWhite(r.Value) + strings.Repeat(" ", valPad) + " "
		fmt.Fprintln(w.out, border("│")+content+border("│"))
	}
	fmt.Fprintln(w.out, hr("╰", "╯"))
}

// pullProgress redraws a single progress line for streamed downloads. It only
// runs on an interactive terminal; plain output keeps the status lines.
func (w *wizard) pullProgress(model string, ev ollama.PullEvent) {
	if !w.style.Enabled() || ev.Total <= 0 {
		return
	}
	pct := float64(ev.Completed) / float64(ev.Total)
	switch {
	case pct < 0:
		pct = 0
	case pct > 1:
		pct = 1
	}
	filled := int(pct * 20)
	bar := strings.Repeat("█", filled) + strings.Repeat("░", 20-filled)
	line := fmt.Sprintf("%s %s [%s] %3.0f%%", w.style.BoldCyan("↓"), w.style.BrightWhite(model), w.style.BoldBrightGreen(bar), pct*100)
	fmt.Fprintf(w.out, "%s%s", w.style.ClearPendingLine(), line)
}

type lineResult struct {
	line string
	err  error
}

func (w *wizard) prompt(ctx context.Context, label string) (string, error) {
	if w.style.Enabled() {
		fmt.Fprintf(w.out, "  %s %s", w.style.BoldCyan("›"), w.style.BoldBrightGreen(label))
	} else {
		fmt.Fprint(w.out, label)
	}
	lineCh := make(chan lineResult, 1)
	go func() {
		line, err := w.reader.ReadString('\n')
		lineCh <- lineResult{line: line, err: err}
	}()
	select {
	case <-ctx.Done():
		return "", ErrInterrupted
	case res := <-lineCh:
		if res.err != nil {
			if errors.Is(res.err, io.EOF) {
				return "", ErrInterrupted
			}
			return "", res.err
		}
		return strings.TrimRight(strings.TrimRight(res.line, "\n"), "\r"), nil
	}
}

// promptSecret reads a value without echoing it when the wizard owns a
// terminal, and falls back to a normal line read otherwise (pipes, tests).
func (w *wizard) promptSecret(ctx context.Context, label string) (string, error) {
	if w.secretFD < 0 {
		return w.prompt(ctx, label)
	}
	if w.style.Enabled() {
		fmt.Fprintf(w.out, "  %s %s", w.style.BoldCyan("›"), w.style.BoldBrightGreen(label))
	} else {
		fmt.Fprint(w.out, label)
	}
	lineCh := make(chan lineResult, 1)
	go func() {
		data, err := term.ReadPassword(w.secretFD)
		lineCh <- lineResult{line: string(data), err: err}
	}()
	select {
	case <-ctx.Done():
		return "", ErrInterrupted
	case res := <-lineCh:
		fmt.Fprintln(w.out)
		if res.err != nil {
			if errors.Is(res.err, io.EOF) {
				return "", ErrInterrupted
			}
			return "", res.err
		}
		return strings.TrimSpace(res.line), nil
	}
}

// truncateRunes shortens text to max runes, appending an ellipsis when cut.
func truncateRunes(text string, max int) string {
	if max <= 0 || utf8.RuneCountInString(text) <= max {
		return text
	}
	runes := []rune(text)
	return string(runes[:max-1]) + "…"
}

func (w *wizard) printFinal(cfg *config.Config, server serverChoice) {
	model := ""
	configFile := ""
	if cfg != nil {
		model = cfg.Model
		configFile = cfg.ConfigFile
	}

	serverName := server.Name
	if server.Provider != "" && server.Provider != config.DefaultProviderName {
		serverName += " (" + server.Provider + ")"
	}
	rows := []kvRow{
		{Key: "Server", Value: serverName},
		{Key: "Endpoint", Value: server.Endpoint},
		{Key: "Protocol", Value: server.protocol()},
		{Key: "Main model", Value: model},
	}
	if strings.TrimSpace(server.APIKey) != "" {
		rows = append(rows, kvRow{Key: "API key", Value: "stored in " + configFile})
	}
	w.summaryBox("vibe is ready", rows)

	if w.style.Enabled() {
		fmt.Fprintf(w.out, "%s %s\n", w.style.DimGreen("next"), w.style.Gray("bind the sidecar, decision, embedding and vision roles from inside vibe"))
		fmt.Fprintf(w.out, "%s %s\n", w.style.DimGreen("commands"), w.style.BoldBrightGreen("/providers")+" · "+w.style.BoldBrightGreen("/models")+" · "+w.style.BoldBrightGreen("/setmodel <role> <number|name>"))
	} else {
		fmt.Fprintln(w.out, "Next: bind the sidecar, decision, embedding and vision roles from inside vibe.")
		fmt.Fprintln(w.out, "Commands: /providers, /models, /setmodel <role> <number|name>")
	}

	if configFile != "" {
		if w.style.Enabled() {
			fmt.Fprintf(w.out, "%s %s\n", w.style.DimGreen("settings saved to"), w.style.Gray(configFile))
		} else {
			fmt.Fprintf(w.out, "Settings saved to %s\n", configFile)
		}
	}
	if w.style.Enabled() {
		fmt.Fprintf(w.out, "%s %s\n", w.style.DimGreen("start with"), w.style.BoldBrightGreen("vibe"))
	}
	fmt.Fprintln(w.out)
}
