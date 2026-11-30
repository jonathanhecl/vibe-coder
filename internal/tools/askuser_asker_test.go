package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// recordingAsker replays scripted answers and keeps the requests it saw.
type recordingAsker struct {
	answers  []string
	requests []AskRequest
}

func (a *recordingAsker) Ask(req AskRequest) (string, error) {
	a.requests = append(a.requests, req)
	if len(a.answers) == 0 {
		return "", nil
	}
	line := a.answers[0]
	a.answers = a.answers[1:]
	return line, nil
}

func askerTestParams() map[string]any {
	return map[string]any{
		"title": "Negative prompts",
		"questions": []any{
			map[string]any{
				"id":     "negativos",
				"prompt": "Choose policy",
				"options": []any{
					map[string]any{"id": "a", "label": "Omitir por default"},
					map[string]any{"id": "b", "label": "Incluir lista corta moderna"},
					map[string]any{"id": "c", "label": "Incluir lista clásica SD"},
				},
			},
		},
	}
}

func TestAskUserQuestionUsesAskerInsteadOfStdin(t *testing.T) {
	t.Parallel()

	asker := &recordingAsker{answers: []string{"2"}}
	// The tool's own reader must never be consumed once an asker is wired up.
	reader := strings.NewReader("1\n")
	var out strings.Builder
	tool := NewAskUserQuestionToolWithIO(reader, &out)
	tool.SetAsker(asker)

	res := tool.Execute(context.Background(), askerTestParams())
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Output)
	}
	if !strings.Contains(res.Output, `"negativos":"b"`) {
		t.Fatalf("expected option id b, got %s", res.Output)
	}
	if reader.Len() != len("1\n") {
		t.Fatal("tool consumed stdin even though an asker was wired up")
	}
	if len(asker.requests) != 1 {
		t.Fatalf("expected 1 request, got %d", len(asker.requests))
	}
	got := asker.requests[0]
	if got.Title != "Negative prompts" || got.Prompt != "Choose policy" {
		t.Fatalf("unexpected request: %+v", got)
	}
	if len(got.Options) != 3 || got.Options[1].ID != "b" || got.Options[1].Label != "Incluir lista corta moderna" {
		t.Fatalf("unexpected options: %+v", got.Options)
	}
	if got.ErrNote != "" {
		t.Fatalf("first request must carry no note, got %q", got.ErrNote)
	}
}

func TestAskUserQuestionAskerReasksWithNoteOnInvalidAnswer(t *testing.T) {
	t.Parallel()

	asker := &recordingAsker{answers: []string{"99", "c"}}
	var out strings.Builder
	tool := NewAskUserQuestionToolWithIO(strings.NewReader(""), &out)
	tool.SetAsker(asker)

	res := tool.Execute(context.Background(), askerTestParams())
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Output)
	}
	if !strings.Contains(res.Output, `"negativos":"c"`) {
		t.Fatalf("expected option id c, got %s", res.Output)
	}
	if len(asker.requests) != 2 {
		t.Fatalf("expected a retry, got %d requests", len(asker.requests))
	}
	if !strings.Contains(asker.requests[1].ErrNote, "Please enter a number (1-3)") {
		t.Fatalf("retry must explain the accepted range, got %q", asker.requests[1].ErrNote)
	}
}

// A custom answer typed through the card is the user's own wording: it must
// reach the model as the answer instead of being rejected as an invalid option.
func TestAskUserQuestionAskerAcceptsCustomAnswer(t *testing.T) {
	t.Parallel()

	asker := &recordingAsker{answers: []string{tui.AskCustomAnswerPrefix + "luego te digo"}}
	var out strings.Builder
	tool := NewAskUserQuestionToolWithIO(strings.NewReader(""), &out)
	tool.SetAsker(asker)

	res := tool.Execute(context.Background(), askerTestParams())
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Output)
	}
	if !strings.Contains(res.Output, `"negativos":"luego te digo"`) {
		t.Fatalf("expected the custom answer in the result, got %s", res.Output)
	}
	if len(asker.requests) != 1 {
		t.Fatalf("a custom answer must not be re-asked, got %d requests", len(asker.requests))
	}
	if !strings.Contains(res.HintsForModel, "(custom) luego te digo") {
		t.Fatalf("custom answer must be recorded as a confirmed choice, got %q", res.HintsForModel)
	}
	if got := out.String(); !strings.Contains(got, "luego te digo") {
		t.Fatalf("expected the selected custom answer echoed, got %q", got)
	}
}

// A custom answer left blank after the prefix still falls back to the default.
func TestAskUserQuestionAskerBlankCustomFallsBackToDefault(t *testing.T) {
	t.Parallel()

	asker := &recordingAsker{answers: []string{tui.AskCustomAnswerPrefix + "   "}}
	tool := NewAskUserQuestionToolWithIO(strings.NewReader(""), &strings.Builder{})
	tool.SetAsker(asker)

	res := tool.Execute(context.Background(), askerTestParams())
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Output)
	}
	if !strings.Contains(res.Output, `"negativos":"a"`) {
		t.Fatalf("blank custom answer must select the first option, got %s", res.Output)
	}
}

func TestAskUserQuestionAskerDefaultsOnEmptyAnswer(t *testing.T) {
	t.Parallel()

	asker := &recordingAsker{answers: []string{""}}
	var out strings.Builder
	tool := NewAskUserQuestionToolWithIO(strings.NewReader(""), &out)
	tool.SetAsker(asker)

	res := tool.Execute(context.Background(), askerTestParams())
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Output)
	}
	if !strings.Contains(res.Output, `"negativos":"a"`) {
		t.Fatalf("empty answer must select the first option, got %s", res.Output)
	}
}

func TestRegistrySetAskerReachesAskUserQuestion(t *testing.T) {
	t.Parallel()

	reg := NewRegistry()
	reg.Register(NewAskUserQuestionTool())
	asker := &recordingAsker{answers: []string{"1"}}
	reg.SetAsker(asker)

	tool, ok := reg.Get("AskUserQuestion").(*AskUserQuestionTool)
	if !ok {
		t.Fatal("AskUserQuestion not registered")
	}
	if tool.asker == nil {
		t.Fatal("registry did not inject the asker")
	}
	reg.SetAsker(nil)
	if tool.asker == nil {
		t.Fatal("nil asker must not clear an existing one")
	}
}

// askerEcho records whether it claims to print the answer itself.
type askerEcho struct {
	recordingAsker
	echo bool
}

func (a *askerEcho) EchoesAnswer() bool { return a.echo }

// A UI that already echoed the answer (the hybrid card) must not receive the
// tool's own confirmation line: written straight to the terminal it lands under
// the live prompt box and leaves the queued prompts behind as chat history.
func TestAskUserQuestionSkipsOwnEchoWhenAskerPrintedIt(t *testing.T) {
	t.Parallel()

	asker := &askerEcho{recordingAsker: recordingAsker{answers: []string{"1"}}, echo: true}
	var out strings.Builder
	tool := NewAskUserQuestionToolWithIO(strings.NewReader(""), &out)
	tool.SetAsker(asker)

	res := tool.Execute(context.Background(), askerTestParams())
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Output)
	}
	if strings.Contains(out.String(), "Selected:") {
		t.Fatalf("tool wrote its own confirmation under the live writer: %q", out.String())
	}

	// An asker that does not echo keeps the confirmation for the plain UI.
	asker.echo = false
	out.Reset()
	res = tool.Execute(context.Background(), askerTestParams())
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Output)
	}
	if !strings.Contains(out.String(), "Selected:") {
		t.Fatalf("plain asker lost its confirmation: %q", out.String())
	}
}
