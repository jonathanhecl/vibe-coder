package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

const askUserQuestionExample = `{"questions":[{"id":"which","prompt":"Which project do you mean?","options":[{"id":"here","label":"This workspace","recommended":true},{"id":"other","label":"Another folder"}]}]}`

// AskOption is one labeled choice offered to the user. Description is an
// optional short note rendered next to the label.
type AskOption struct {
	ID          string
	Label       string
	Description string
}

// AskRequest is a single question handed to an Asker. ErrNote carries the
// reason the previous answer was rejected so an interactive UI can show it
// above the prompt instead of silently starting over.
type AskRequest struct {
	Title   string
	Prompt  string
	Options []AskOption
	ErrNote string
}

// Asker renders a question and returns the raw line the user typed, or "" for
// the default option. Answer matching and re-asking stay in the tool so every
// front end shares one implementation of the accepted formats.
type Asker interface {
	Ask(req AskRequest) (string, error)
}

// AnswerEchoer is implemented by an asker that already prints the chosen answer
// in the transcript. The tool then skips its own confirmation line: written
// straight to the terminal it would land under the live prompt box, leaving the
// painted queued prompts behind as if they were chat history.
type AnswerEchoer interface {
	EchoesAnswer() bool
}

// echoesAnswer reports whether the wired asker already showed the answer.
func (t *AskUserQuestionTool) echoesAnswer() bool {
	e, ok := t.asker.(AnswerEchoer)
	return ok && e.EchoesAnswer()
}

type AskUserQuestionTool struct {
	in    io.Reader
	out   io.Writer
	asker Asker
}

func NewAskUserQuestionTool() *AskUserQuestionTool { return &AskUserQuestionTool{} }

func NewAskUserQuestionToolWithIO(in io.Reader, out io.Writer) *AskUserQuestionTool {
	return &AskUserQuestionTool{in: in, out: out}
}

// SetAsker routes prompts through a UI that already owns stdin. Without one the
// tool reads stdin itself, which is only safe when no other reader (the TUI
// line editor or the ESC monitor) is active on the same terminal.
func (t *AskUserQuestionTool) SetAsker(a Asker) { t.asker = a }

func (t *AskUserQuestionTool) Name() string { return "AskUserQuestion" }
func (t *AskUserQuestionTool) Description() string {
	return `Ask the user to pick from labeled options when something is ambiguous. ` +
		`For a single question, provide "prompt" and "options" (strings or {"label":"...","id":"..."}). ` +
		`For multiple questions, provide "questions" as an array of objects (each with "prompt" and "options"). ` +
		`Order matters: option 1 is the DEFAULT -- an empty answer, ESC and the timeout all select it -- ` +
		`so the best answer must be option 1. If your recommendation ended up further down the list, mark it with ` +
		`{"label":"...","recommended":true} and the tool moves it to position 1 before showing the card. ` +
		`Use this instead of labeling an option "recommended" in its text: the label does not change the default. ` +
		`Each option may carry a short "description" shown beside its label. ` +
		`Example single question: {"prompt":"Which framework?","options":["React","Vue"]} ` +
		`Example multiple questions: ` + askUserQuestionExample
}
func (t *AskUserQuestionTool) Schema() Schema {
	return Schema{
		Type: "function",
		Function: FunctionSchema{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title": map[string]any{
						"type":        "string",
						"description": "Optional heading printed before the questions.",
					},
					"prompt": map[string]any{
						"type":        "string",
						"description": "The question prompt when asking a single question.",
					},
					"options": map[string]any{
						"type": "array",
						"description": `Ordered list of options when using "prompt". ` +
							`Option 1 is the default (empty answer, ESC or timeout selects it), so the best answer goes first. ` +
							`Strings or objects with {"label":"...","description":"...","id":"...","recommended":true}; ` +
							`an option with "recommended":true is moved to option 1 automatically.`,
					},
					"questions": map[string]any{
						"type":        "array",
						"description": `List of questions for multiple questions. Each item is an object: {"id":"q1","prompt":"...","options":["A","B"]}. Option 1 is the default in each question and must be the best answer in each.`,
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"id":      map[string]any{"type": "string"},
								"prompt":  map[string]any{"type": "string"},
								"options": map[string]any{"type": "array"},
							},
							"required": []string{"prompt", "options"},
						},
					},
				},
			},
		},
	}
}

func (t *AskUserQuestionTool) Execute(_ context.Context, params map[string]any) Result {
	questions, errMsg := parseAskQuestions(params)
	if errMsg != "" {
		return errResult(errMsg)
	}
	title, _ := params["title"].(string)
	title = strings.TrimSpace(title)

	out := t.out
	if out == nil {
		out = os.Stdout
	}
	st := tui.NewStyle(out)
	answers := map[string]any{}
	var confirmed []string

	// With an asker the interactive UI owns stdin and echoes the answer. Only
	// the headless path reads stdin here.
	var reader *bufio.Reader
	if t.asker == nil {
		in := t.in
		if in == nil {
			in = os.Stdin
		}
		reader = bufio.NewReader(in)
	}

	for qIndex, q := range questions {
		cardTitle := ""
		if qIndex == 0 {
			cardTitle = title
		}
		pick, err := t.ask(st, out, reader, cardTitle, q)
		if err != nil {
			return errResult(err.Error())
		}

		qLabel := strings.TrimSpace(q.prompt)
		if qLabel == "" {
			qLabel = q.id
		}

		if pick.custom != "" {
			// The user answered in their own words through the card: the text
			// is the answer, not an option to validate against the list.
			answers[q.id] = pick.custom
			confirmed = append(confirmed, fmt.Sprintf("- %s: (custom) %s", qLabel, pick.custom))
			if !t.echoesAnswer() {
				fmt.Fprintf(out, "  %s %s %s\n\n",
					st.BoldBrightGreen("✓"),
					st.Dim("Selected:"),
					st.BrightWhite(pick.custom),
				)
			}
			continue
		}

		chosenIdx := pick.index
		if chosenIdx < 1 || chosenIdx > len(q.options) {
			chosenIdx = 1
		}
		sel := q.options[chosenIdx-1]
		if strings.TrimSpace(sel.id) != "" {
			answers[q.id] = sel.id
		} else {
			answers[q.id] = strconv.Itoa(chosenIdx)
		}

		desc := strings.TrimSpace(sel.description)
		if desc != "" {
			if r := []rune(desc); len(r) > 120 {
				desc = string(r[:120]) + "…"
			}
			confirmed = append(confirmed, fmt.Sprintf("- %s: [%d] %s (%s)", qLabel, chosenIdx, sel.label, desc))
		} else {
			confirmed = append(confirmed, fmt.Sprintf("- %s: [%d] %s", qLabel, chosenIdx, sel.label))
		}

		// Immediate visual feedback of the selected option, unless the asker
		// already echoed it through the live writer.
		if !t.echoesAnswer() {
			fmt.Fprintf(out, "  %s %s %s %s\n\n",
				st.BoldBrightGreen("✓"),
				st.Dim("Selected:"),
				st.BoldBrightGreen("["+strconv.Itoa(chosenIdx)+"]"),
				st.BrightWhite(sel.label),
			)
		}
	}

	raw, _ := json.Marshal(answers)
	hints := ""
	if len(confirmed) > 0 {
		hints = "User confirmed choice (do not re-ask):\n" + strings.Join(confirmed, "\n")
	}
	return Result{Output: string(raw), HintsForModel: hints}
}

// askSelection is one answer: an option index, or free text the user typed
// through the card's custom-answer row.
type askSelection struct {
	index  int
	custom string
}

// ask resolves one question through the interactive asker when one is wired up,
// and otherwise by printing the card and reading stdin.
func (t *AskUserQuestionTool) ask(st tui.Style, out io.Writer, reader *bufio.Reader, title string, q askQuestion) (askSelection, error) {
	if t.asker != nil {
		return t.askWithUI(title, q)
	}
	return matchOnStdin(st, out, reader, title, q), nil
}

// askWithUI lets the UI own stdin: it renders the card and returns the line it
// read with echo enabled. Matching stays here, so a rejected answer is
// re-asked with the reason attached instead of restarting the card. A line the
// UI marked as a custom answer skips matching: it is the user's own wording.
func (t *AskUserQuestionTool) askWithUI(title string, q askQuestion) (askSelection, error) {
	opts := make([]AskOption, len(q.options))
	for i, opt := range q.options {
		opts[i] = AskOption{ID: opt.id, Label: opt.label, Description: opt.description}
	}
	note := ""
	for {
		line, err := t.asker.Ask(AskRequest{Title: title, Prompt: q.prompt, Options: opts, ErrNote: note})
		if err != nil {
			return askSelection{}, fmt.Errorf("question cancelled: %w", err)
		}
		if custom, ok := strings.CutPrefix(line, tui.AskCustomAnswerPrefix); ok {
			if custom = strings.TrimSpace(custom); custom != "" {
				return askSelection{custom: custom}, nil
			}
			return askSelection{index: 1}, nil
		}
		if idx, ok := matchAskAnswer(line, q.options); ok {
			return askSelection{index: idx}, nil
		}
		note = fmt.Sprintf("Invalid option %q. Please enter a number (1-%d):", strings.TrimSpace(line), len(q.options))
	}
}

// matchOnStdin prints the card and reads answers from the given reader.
func matchOnStdin(st tui.Style, out io.Writer, reader *bufio.Reader, title string, q askQuestion) askSelection {
	printAskCard(st, out, title, q)
	for {
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			return askSelection{index: 1}
		}
		if idx, ok := matchAskAnswer(line, q.options); ok {
			return askSelection{index: idx}
		}
		if err != nil {
			return askSelection{index: 1}
		}
		fmt.Fprintf(out, "  %s\n  %s %s",
			st.DimYellow(fmt.Sprintf("Invalid option %q. Please enter a number (1-%d):", strings.TrimSpace(line), len(q.options))),
			st.BoldCyan("▸"),
			st.Dim("Select option: "),
		)
	}
}

func printAskCard(st tui.Style, out io.Writer, title string, q askQuestion) {
	if title != "" {
		fmt.Fprintf(out, "\n  %s %s\n    %s\n\n", st.BoldCyan("?"), st.Bold(title), st.BrightWhite(q.prompt))
	} else {
		fmt.Fprintf(out, "\n  %s %s\n\n", st.BoldCyan("?"), st.Bold(q.prompt))
	}
	for i, opt := range q.options {
		fmt.Fprintf(out, "    %s %s", st.BoldCyan("["+strconv.Itoa(i+1)+"]"), st.BrightWhite(opt.label))
		if opt.description != "" {
			fmt.Fprintf(out, "  %s", st.Dim(opt.description))
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "\n  %s %s", st.BoldCyan("▸"), st.Dim(fmt.Sprintf("Select option (1-%d) [default: 1]: ", len(q.options))))
}

// matchAskAnswer maps a typed line to a 1-based option index. An index, an
// option id, or a label prefix (case-insensitive) all select an option; an
// empty line takes the default first option.
func matchAskAnswer(line string, options []askOption) (int, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return 1, true
	}
	if n, err := strconv.Atoi(line); err == nil && n >= 1 && n <= len(options) {
		return n, true
	}
	for i, opt := range options {
		if opt.id != "" && strings.EqualFold(opt.id, line) {
			return i + 1, true
		}
	}
	lower := strings.ToLower(line)
	for i, opt := range options {
		optLower := strings.ToLower(opt.label)
		if optLower == lower || strings.HasPrefix(optLower, lower) {
			return i + 1, true
		}
	}
	return 0, false
}
