package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

const repeatedThinkingParagraphs = "Voy a revisar el archivo de configuracion para entender como funciona el sistema de herramientas.\n\n" +
	"Voy a revisar el archivo de configuracion para entender el funcionamiento del sistema de herramientas.\n\n" +
	"Debo revisar el archivo de configuracion y entender como funciona el sistema de herramientas.\n\n" +
	"Necesito revisar el archivo de configuracion para entender como funciona el sistema de herramientas."

func TestRepetitionDetectionSeesParaphraseLoops(t *testing.T) {
	t.Parallel()
	if !thinkingRepetitionDetected(repeatedThinkingParagraphs) {
		t.Fatal("paraphrased reasoning loop was not detected")
	}
	if !replyRepeatsItself(repeatedThinkingParagraphs) {
		t.Fatal("paraphrased visible reply loop was not detected")
	}
	distinct := "First inspect the parser module and locate the failing branch.\n\n" +
		"Then patch the off-by-one index in the loop condition.\n\n" +
		"Finally run the package tests and verify the output."
	if thinkingRepetitionDetected(distinct) {
		t.Fatal("distinct reasoning was flagged as repetition")
	}
	fenced := "```\nconst a = 1\nconst a = 1\nconst a = 1\nconst a = 1\n```"
	if replyRepeatsItself(fenced) {
		t.Fatal("repeated code inside a fenced block must not flag the reply")
	}
}

func TestStreamDetectsRepeatedThinkingWithoutDecisionModel(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Model: "thinker", ContextWindow: 4096}
	ag := New(cfg, nil, tools.NewRegistry(), permissions.NewManager(&config.Config{YesMode: true}), session.New(cfg), &fakeUI{})
	stream := make(chan llm.Chunk, 8)
	for _, p := range strings.Split(repeatedThinkingParagraphs, "\n\n") {
		stream <- llm.Chunk{Thinking: p + "\n\n"}
	}
	close(stream)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, _, err := ag.streamAssistantResponse(ctx, cancel, stream)
	if err == nil || !IsThinkingLoopRepeatedErr(err) {
		t.Fatalf("expected deterministic thinking repetition error, got %v", err)
	}
	if strings.Contains(err.Error(), "decision model") {
		t.Fatalf("error should describe the repetition, not blame a decision model: %v", err)
	}
}

type thinkProbeClient struct {
	fakeClient
	calls  int
	thinks []*llm.ThinkSetting
}

func (c *thinkProbeClient) Chat(_ context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	c.calls++
	c.thinks = append(c.thinks, req.Think)
	ch := make(chan llm.Chunk, 1)
	if c.calls == 1 {
		ch <- llm.Chunk{Thinking: "Long reasoning without an answer.", Done: true}
	} else {
		ch <- llm.Chunk{Delta: "Final answer.", Done: true}
	}
	close(ch)
	return ch, nil
}

func TestReasoningOnlyReplyRetriesWithThinkingDisabled(t *testing.T) {
	cfg := &config.Config{Model: "thinker", ContextWindow: 4096}
	client := &thinkProbeClient{}
	ag := New(cfg, client, tools.NewRegistry(), permissions.NewManager(&config.Config{YesMode: true}), session.New(cfg), &fakeUI{})

	reply, _, err := ag.chatOnce(context.Background())
	if err != nil {
		t.Fatalf("chatOnce failed: %v", err)
	}
	if !strings.Contains(reply, "Final answer") {
		t.Fatalf("unexpected reply: %q", reply)
	}
	if client.calls < 2 {
		t.Fatalf("expected a retry after reasoning-only reply, got %d call(s)", client.calls)
	}
	if len(client.thinks) < 2 || (client.thinks[1] != nil && client.thinks[1].IsActive()) {
		t.Fatalf("expected retry with thinking disabled, got %+v", client.thinks)
	}
}

func TestRunRetriesRepetitiveVisibleReply(t *testing.T) {
	client := &sequenceClient{replies: []string{repeatedThinkingParagraphs, "Done."}}
	ag := newCoverageAgent(t, client, 0, false)
	if err := ag.Run(context.Background(), "fix it"); err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if client.calls < 2 {
		t.Fatalf("expected one retry after repetitive reply, got %d call(s)", client.calls)
	}
	if !sessionHasReminder(ag, "repeated the same idea") {
		t.Fatal("expected a corrective reminder about the repeated answer")
	}
}
