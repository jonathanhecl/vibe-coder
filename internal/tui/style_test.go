package tui

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestSplitThinkingExtractsBlock(t *testing.T) {
	t.Parallel()

	visible, thinking, leftover, hasMore := splitThinking("hi <think>plan</think> done")
	if !hasMore {
		t.Fatal("expected hasMore=true for completed think block")
	}
	if visible != "hi " {
		t.Fatalf("unexpected visible: %q", visible)
	}
	if thinking != "plan" {
		t.Fatalf("unexpected thinking: %q", thinking)
	}
	if leftover != " done" {
		t.Fatalf("unexpected leftover: %q", leftover)
	}
}

func TestSplitThinkingHandlesPartialOpen(t *testing.T) {
	t.Parallel()

	visible, thinking, leftover, hasMore := splitThinking("hello <thi")
	if hasMore {
		t.Fatal("expected hasMore=false for partial tag")
	}
	if visible != "hello " {
		t.Fatalf("unexpected visible: %q", visible)
	}
	if thinking != "" {
		t.Fatalf("expected no thinking yet, got %q", thinking)
	}
	if leftover != "<thi" {
		t.Fatalf("expected partial tag held back, got %q", leftover)
	}
}

func TestSplitThinkingHandlesPartialThinkingTag(t *testing.T) {
	t.Parallel()

	visible, thinking, leftover, hasMore := splitThinking("plan <thinking>step")
	if hasMore {
		t.Fatal("did not expect hasMore for unclosed thinking")
	}
	if visible != "plan " {
		t.Fatalf("unexpected visible: %q", visible)
	}
	if thinking != "step" {
		t.Fatalf("unexpected thinking buffer: %q", thinking)
	}
	if leftover != "" {
		t.Fatalf("unexpected leftover: %q", leftover)
	}
}

func TestFormatParamsStableOrder(t *testing.T) {
	t.Parallel()

	got := formatParams(map[string]any{"path": ".", "pattern": "*.go"})
	want := "(path=., pattern=*.go)"
	if got != want {
		t.Fatalf("formatParams = %q, want %q", got, want)
	}
}

func TestSummarizeOutputTruncatesAndCounts(t *testing.T) {
	t.Parallel()

	multi := strings.Repeat("line\n", 5)
	if got := summarizeOutput(multi); !strings.Contains(got, "5 lines") {
		t.Fatalf("expected line count, got %q", got)
	}
	long := strings.Repeat("a", 500)
	if got := summarizeOutput(long); !strings.HasSuffix(got, "…") {
		t.Fatalf("expected truncated suffix, got %q", got)
	}
}

func TestFormatElapsedBuckets(t *testing.T) {
	t.Parallel()

	cases := map[time.Duration]string{
		500 * time.Millisecond: "0s",
		5 * time.Second:        "5s",
		59 * time.Second:       "59s",
		90 * time.Second:       "1m30s",
		2 * time.Hour:          "2h00m",
	}
	for d, want := range cases {
		if got := formatElapsed(d); got != want {
			t.Fatalf("formatElapsed(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestStreamThinkingNoHeaderAndFooterReplacesIt(t *testing.T) {
	t.Parallel()

	// Build a PlainUI by hand against a buffer so we can inspect the
	// raw bytes produced by the streaming thinking panel. ANSI is
	// disabled (zero-value Style) which makes string assertions stable.
	var buf bytes.Buffer
	u := &PlainUI{out: &buf, style: Style{}}
	u.StreamThinking("first line\nsecond line")
	u.EndThinking()

	out := buf.String()
	// Regression: the old behavior printed a "┄ thinking" header at the
	// top of the panel. The new contract is that nothing announces the
	// panel until it closes — only the bar prefix on each line — and
	// then a single "┄ thought for Xs" footer takes its place.
	if strings.Contains(out, "thinking") {
		t.Fatalf("did not expect 'thinking' header anywhere, got:\n%s", out)
	}
	if !strings.Contains(out, "thought for ") {
		t.Fatalf("expected closing 'thought for' footer, got:\n%s", out)
	}
	if !strings.Contains(out, "💭 first line") {
		t.Fatalf("expected first thinking line prefixed with bar, got:\n%s", out)
	}
	if !strings.Contains(out, "💭 second line") {
		t.Fatalf("expected wrapped lines to keep bar prefix, got:\n%s", out)
	}
}

func TestStyleDisabledWhenNotTTY(t *testing.T) {
	t.Parallel()

	s := NewStyle(&bytes.Buffer{})
	if s.Enabled() {
		t.Fatal("expected style disabled when writer is not a TTY")
	}
	if got := s.Bold("x"); got != "x" {
		t.Fatalf("expected raw text when disabled, got %q", got)
	}
}

func TestStreamThinkingTrailingNewlineNoOrphanBar(t *testing.T) {
	var buf bytes.Buffer
	u := &PlainUI{out: &buf, style: Style{}}
	u.StreamThinking("thinking paragraph with trailing newline.\n")
	u.EndThinking()

	out := buf.String()
	if strings.Contains(out, "💭 \n") {
		t.Fatalf("did not expect orphan thinking bar, got:\n%s", out)
	}
	expected := "💭 thinking paragraph with trailing newline.\n"
	if !strings.HasPrefix(out, expected) {
		t.Fatalf("expected prefix %q, got:\n%s", expected, out)
	}
}

func TestAssistantRespondedInNoExtraBlankLine(t *testing.T) {
	var buf bytes.Buffer
	u := &PlainUI{out: &buf, style: Style{}}
	u.StreamAssistant("Hello user!")
	u.EndAssistant(TurnUsage{})

	out := buf.String()
	if strings.Contains(out, "\n\nresponded in") {
		t.Fatalf("expected no blank line before 'responded in', got:\n%s", out)
	}
	if !strings.Contains(out, "Hello user!\nresponded in") {
		t.Fatalf("expected 'Hello user!\\nresponded in', got:\n%s", out)
	}
}

func TestFormatTokensPerSecondBuckets(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   TurnUsage
		want string
	}{
		{"no completion tokens", TurnUsage{EvalDuration: time.Second}, ""},
		{"no eval duration", TurnUsage{CompletionTokens: 40}, ""},
		{"non-positive guard", TurnUsage{CompletionTokens: -1, EvalDuration: -time.Second}, ""},
		{"fractional", TurnUsage{CompletionTokens: 85, EvalDuration: 2 * time.Second}, "42.5 tok/s"},
		{"fast local model", TurnUsage{CompletionTokens: 1000, EvalDuration: 10 * time.Second}, "100.0 tok/s"},
	}
	for _, tc := range cases {
		if got := formatTokensPerSecond(tc.in); got != tc.want {
			t.Fatalf("%s: formatTokensPerSecond(%+v) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestAssistantFooterIncludesTokenSpeedInDistinctColor(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	u := &PlainUI{out: &buf, style: NewStyleForTest(true)}
	u.StreamAssistant("Hello user!")
	u.EndAssistant(TurnUsage{CompletionTokens: 85, EvalDuration: 2 * time.Second})

	out := buf.String()
	if !strings.Contains(out, "\x1b[36m· 42.5 tok/s\x1b[0m") {
		t.Fatalf("expected cyan token speed segment in footer, got:\n%q", out)
	}
}

func TestAssistantFooterOmitsTokenSpeedWithoutTimings(t *testing.T) {
	t.Parallel()

	// OpenAI-compatible endpoints report token counts without durations. The
	// footer must stay silent rather than print a wall-clock speed with a
	// different meaning.
	var buf bytes.Buffer
	u := &PlainUI{out: &buf, style: NewStyleForTest(true)}
	u.StreamAssistant("Hello user!")
	u.EndAssistant(TurnUsage{CompletionTokens: 85})

	out := buf.String()
	if strings.Contains(out, "tok/s") {
		t.Fatalf("expected no token speed without eval duration, got:\n%q", out)
	}
	if !strings.Contains(out, "responded in") {
		t.Fatalf("expected the elapsed footer to survive, got:\n%q", out)
	}
}

func TestStyleGray(t *testing.T) {
	t.Parallel()

	sEnabled := NewStyleForTest(true)
	if got := sEnabled.Gray("reasoning"); got != "\x1b[90mreasoning\x1b[0m" {
		t.Fatalf("expected gray ANSI codes, got %q", got)
	}

	sDisabled := NewStyleForTest(false)
	if got := sDisabled.Gray("reasoning"); got != "reasoning" {
		t.Fatalf("expected plain text when disabled, got %q", got)
	}
}

func TestStreamThinkingUsesGrayColor(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	u := &PlainUI{out: &buf, style: NewStyleForTest(true)}
	u.StreamThinking("pondering line")
	u.EndThinking()

	out := buf.String()
	// Thinking bar prefix and content must use readable gray (\x1b[90m) without faint dimming
	if !strings.Contains(out, "\x1b[90m💭\x1b[0m") {
		t.Fatalf("expected thinking bar to be styled in gray, got:\n%q", out)
	}
	if !strings.Contains(out, "\x1b[90mpondering line\x1b[0m") {
		t.Fatalf("expected thinking content to be styled in gray, got:\n%q", out)
	}
	if !strings.Contains(out, "\x1b[90mthought for ") {
		t.Fatalf("expected thought for footer in gray, got:\n%q", out)
	}
}

// The user prompt label is lime and bold, so it stands out from the assistant.
func TestBoldLime(t *testing.T) {
	t.Parallel()
	got := NewStyleForTest(true).BoldLime("user")
	if got != "\x1b[1;38;5;154muser\x1b[0m" {
		t.Fatalf("BoldLime = %q", got)
	}
	if plain := NewStyleForTest(false).BoldLime("user"); plain != "user" {
		t.Fatalf("no-color BoldLime = %q", plain)
	}
}
