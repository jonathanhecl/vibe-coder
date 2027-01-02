package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// A single user message larger than the whole window is the case that used to
// reach the provider and come back as a 400: the window always keeps the newest
// message, so the final wire has to trim it.
func TestFitWireBudgetTruncatesOversizedUserMessage(t *testing.T) {
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionAllowOnce, true)
	ag.cfg.ContextWindow = 8192
	ag.cfg.MaxTokens = 256
	original := strings.Repeat("x", 200_000)
	ag.sess.AddUser(original)

	msgs, stats := ag.buildOllamaMessages(context.Background(), "SYS")
	if stats.PromptTooLarge != "" {
		t.Fatalf("unexpected PromptTooLarge: %s", stats.PromptTooLarge)
	}
	if stats.ContentTrimmed == 0 {
		t.Fatal("expected the oversized message to be trimmed")
	}

	found := false
	for _, m := range msgs {
		if m.Role != "user" {
			continue
		}
		found = true
		if len(m.Content) >= len(original) {
			t.Fatalf("user message was not trimmed: %d bytes", len(m.Content))
		}
		if !strings.Contains(m.Content, "omitted to fit") {
			t.Fatalf("trimmed message is missing the note: %q", m.Content[:80])
		}
	}
	if !found {
		t.Fatal("expected a user message on the wire")
	}

	budget := ag.computeBudget("SYS")
	if got, limit := ag.wireCost(msgs), wireFitLimit(promptBudgetFor(budget)); got > limit {
		t.Fatalf("wire cost %d still exceeds the prompt budget %d", got, limit)
	}
}

// A system prompt larger than the window is left to the provider: the
// system/schema estimate is heuristic (small windows and unknown models make
// it pessimistic), so the harness does not refuse a request it cannot fix by
// trimming messages. The transcript fit is what protects the wire.
func TestFitWireBudgetLeavesSystemOverageToProvider(t *testing.T) {
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionAllowOnce, true)
	ag.cfg.ContextWindow = 100
	ag.cfg.MaxTokens = 8

	msgs, stats := ag.buildOllamaMessages(context.Background(), strings.Repeat("s", 2000))
	if stats.PromptTooLarge != "" {
		t.Fatalf("system overage should not fail pre-flight: %s", stats.PromptTooLarge)
	}
	if len(msgs) == 0 || msgs[0].Role != "system" {
		t.Fatalf("messages = %#v, want the system prompt intact", msgs)
	}
}

func TestFitWireBudgetDropsImagesWhenTheyDoNotFit(t *testing.T) {
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionAllowOnce, true)
	budget := contextBudget{Window: 4096, OutputReserve: 128}
	out := []llm.Message{
		{Role: "system", Content: "SYS"},
		{Role: "user", Content: "hola", Images: []string{strings.Repeat("A", 100_000)}},
	}
	stats := windowStats{}

	got := ag.fitWireBudget(out, budget, &stats)
	if stats.ImagesDropped == 0 {
		t.Fatal("expected the image to be dropped")
	}
	if len(got[1].Images) != 0 {
		t.Fatalf("image still attached: %d payload(s)", len(got[1].Images))
	}
	if !strings.Contains(got[1].Content, "image omitted") {
		t.Fatalf("missing image note: %q", got[1].Content)
	}
}

func TestFitWireBudgetTrimsOversizedToolCallArguments(t *testing.T) {
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionAllowOnce, true)
	budget := contextBudget{Window: 4096, OutputReserve: 128}
	out := []llm.Message{
		{Role: "system", Content: "SYS"},
		{Role: "user", Content: "write a huge file"},
		{
			Role:    "assistant",
			Content: "writing",
			ToolCalls: []llm.MessageToolCall{{
				Function: llm.MessageToolCallFunction{
					Name: "Write",
					Arguments: map[string]any{
						"file_path": "big.txt",
						"content":   strings.Repeat("a", 40_000),
					},
				},
			}},
		},
		{Role: "tool", ToolName: "Write", Content: "ok"},
	}
	stats := windowStats{}

	got := ag.fitWireBudget(out, budget, &stats)
	if stats.ContentTrimmed == 0 {
		t.Fatal("expected oversized tool call arguments to be trimmed")
	}
	if _, trimmed := got[2].ToolCalls[0].Function.Arguments["_trimmed"]; !trimmed {
		t.Fatalf("expected _trimmed marker on tool call args, got %#v", got[2].ToolCalls[0].Function.Arguments)
	}
	if cost, limit := ag.wireCost(got), wireFitLimit(promptBudgetFor(budget)); cost > limit {
		t.Fatalf("wire cost %d still exceeds limit %d", cost, limit)
	}
}

func TestFitWireBudgetIncrementalCostTracksMixedMutations(t *testing.T) {
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionAllowOnce, true)
	budget := contextBudget{Window: 6000, OutputReserve: 256}

	out := []llm.Message{{Role: "system", Content: "SYS"}}
	for i := 0; i < 6; i++ {
		out = append(out,
			llm.Message{
				Role:    "assistant",
				Content: "step",
				ToolCalls: []llm.MessageToolCall{{
					Function: llm.MessageToolCallFunction{
						Name:      "Write",
						Arguments: map[string]any{"content": strings.Repeat("a", 12000)},
					},
				}},
			},
			llm.Message{
				Role:    "user",
				Content: strings.Repeat("b", 8000),
				Images:  []string{strings.Repeat("A", 60000), strings.Repeat("B", 60000)},
			},
		)
	}
	stats := windowStats{}
	got := ag.fitWireBudget(out, budget, &stats)

	if stats.ImagesDropped == 0 || stats.ContentTrimmed == 0 {
		t.Fatalf("expected both image drops and content/argument trims, got %+v", stats)
	}
	if stats.PromptTooLarge != "" {
		t.Fatalf("unexpected PromptTooLarge after incremental tracking: %s (wire cost %d, limit %d)", stats.PromptTooLarge, ag.wireCost(got), wireFitLimit(promptBudgetFor(budget)))
	}
	if cost, limit := ag.wireCost(got), wireFitLimit(promptBudgetFor(budget)); cost > limit {
		t.Fatalf("final wire cost %d exceeds limit %d", cost, limit)
	}
}
