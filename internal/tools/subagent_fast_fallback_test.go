package tools

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

type streamChatClient struct {
	calls   int32
	reply   string
	err     error
	lastReq llm.ChatRequest
}

func (s *streamChatClient) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	atomic.AddInt32(&s.calls, 1)
	s.lastReq = req
	if s.err != nil {
		return nil, s.err
	}
	ch := make(chan llm.Chunk, 2)
	ch <- llm.Chunk{Delta: s.reply}
	ch <- llm.Chunk{Done: true}
	close(ch)
	return ch, nil
}

func (s *streamChatClient) ChatSync(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{}, errors.New("not used")
}
func (s *streamChatClient) Tags(ctx context.Context) ([]llm.Model, error) { return nil, nil }
func (s *streamChatClient) Version(ctx context.Context) (string, error)   { return "", nil }
func (s *streamChatClient) Pull(ctx context.Context, model string, p func(llm.PullEvent)) error {
	return nil
}

func TestSubAgentFastClientFallbackAndBudgets(t *testing.T) {
	cfg := &config.Config{
		Model:         "main-model",
		ContextWindow: 131072,
		MaxTokens:     2048,
		Temperature:   0.2,
	}

	cases := []struct {
		name        string
		readOnly    bool
		fastErr     error
		wantOut     string
		wantFastC   int32
		wantMainC   int32
		wantFastCtx int
	}{
		{
			name:      "fast failure falls back to main model",
			readOnly:  true,
			fastErr:   errors.New("fast model offline"),
			wantOut:   "main answer",
			wantFastC: 1, wantMainC: 1,
		},
		{
			name:      "fast success uses worker keepalive and bucketed num_ctx",
			readOnly:  true,
			wantOut:   "fast answer",
			wantFastC: 1, wantMainC: 0,
			wantFastCtx: 4096,
		},
		{
			name:      "write-enabled subagent uses main directly",
			readOnly:  false,
			wantOut:   "main answer",
			wantFastC: 0, wantMainC: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mainC := &streamChatClient{reply: "main answer"}
			fastC := &streamChatClient{reply: "fast answer", err: tc.fastErr}
			tool := NewSubAgentTool(cfg, mainC)
			tool.SetFastClient(fastC, "tiny-fast")

			msgs := []llm.Message{{Role: "user", Content: "summarize repo layout"}}
			out, _, err := tool.chat(context.Background(), msgs, tc.readOnly, nil)
			if err != nil || out != tc.wantOut {
				t.Fatalf("chat = (%q, %v), want (%q, nil)", out, err, tc.wantOut)
			}
			if fastC.calls != tc.wantFastC || mainC.calls != tc.wantMainC {
				t.Fatalf("calls fast=%d main=%d, want fast=%d main=%d", fastC.calls, mainC.calls, tc.wantFastC, tc.wantMainC)
			}
			if tc.wantFastCtx > 0 && fastC.lastReq.Options.NumCtx != tc.wantFastCtx {
				t.Fatalf("fast NumCtx = %d, want %d (not main window)", fastC.lastReq.Options.NumCtx, tc.wantFastCtx)
			}
			if tc.wantFastC == 1 && fastC.lastReq.KeepAlive != cfg.KeepAliveFor(config.RoleRabbit) {
				t.Fatalf("fast KeepAlive = %d, want worker keep-alive %d", fastC.lastReq.KeepAlive, cfg.KeepAliveFor(config.RoleRabbit))
			}
			if mainC.calls > 0 {
				if mainC.lastReq.Model != cfg.Model || mainC.lastReq.Options.NumCtx != cfg.ContextWindow {
					t.Fatalf("main fallback used model=%q numCtx=%d, want %q/%d", mainC.lastReq.Model, mainC.lastReq.Options.NumCtx, cfg.Model, cfg.ContextWindow)
				}
				if mainC.lastReq.KeepAlive != cfg.KeepAliveFor(config.RoleMain) {
					t.Fatalf("main KeepAlive = %d, want %d", mainC.lastReq.KeepAlive, cfg.KeepAliveFor(config.RoleMain))
				}
			}
		})
	}
}
