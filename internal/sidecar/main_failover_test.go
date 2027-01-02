package sidecar

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

func TestPoolChatFailsOverToMainClient(t *testing.T) {
	sideErr := errors.New("sidecar endpoint unreachable")

	cases := []struct {
		name            string
		sideModel       string
		sidecarDisabled bool
		cancelBefore    bool
		setMain         bool
		sideFails       bool
		wantOut         string
		wantErr         bool
		wantMainCalls   int32
	}{
		{
			name:      "dedicated sidecar failure falls back to main",
			sideModel: "moondream",
			setMain:   true, sideFails: true,
			wantOut:       "from main",
			wantMainCalls: 1,
		},
		{
			name:      "sidecar success never calls main",
			sideModel: "moondream",
			setMain:   true, sideFails: false,
			wantOut:       "from sidecar",
			wantMainCalls: 0,
		},
		{
			name:      "cancelled context does not fail over",
			sideModel: "moondream",
			setMain:   true, sideFails: true, cancelBefore: true,
			wantErr:       true,
			wantMainCalls: 0,
		},
		{
			name:      "unbound sidecar sharing main model does not self-retry",
			sideModel: "",
			setMain:   true, sideFails: true,
			wantErr:       true,
			wantMainCalls: 0,
		},
		{
			name:      "nil main client propagates sidecar error",
			sideModel: "moondream",
			setMain:   false, sideFails: true,
			wantErr:       true,
			wantMainCalls: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Model:         "main-model",
				SidecarModel:  tc.sideModel,
				ContextWindow: 24576,
			}
			var sideCalls int32
			var mainReq llm.ChatRequest
			sideClient := &fakeClient{replyFn: func(req llm.ChatRequest) (string, error) {
				atomic.AddInt32(&sideCalls, 1)
				if tc.sideFails {
					if err := ctxErrIfCancelled(context.Background()); err != nil {
						return "", err
					}
					return "", sideErr
				}
				return "from sidecar", nil
			}}
			var mainCalls int32
			mainClient := &fakeClient{replyFn: func(req llm.ChatRequest) (string, error) {
				atomic.AddInt32(&mainCalls, 1)
				mainReq = req
				return "from main", nil
			}}

			p := New(cfg, sideClient)
			if tc.setMain {
				p.SetMainClient(mainClient)
			}

			ctx := context.Background()
			if tc.cancelBefore {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				sideClient.replyFn = func(r llm.ChatRequest) (string, error) {
					atomic.AddInt32(&sideCalls, 1)
					return "", context.Canceled
				}
			}

			out, err := p.chat(ctx, "system", "user question", 64)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", out)
				}
			} else {
				if err != nil || out != tc.wantOut {
					t.Fatalf("got (%q, %v), want (%q, nil)", out, err, tc.wantOut)
				}
			}
			if got := atomic.LoadInt32(&mainCalls); got != tc.wantMainCalls {
				t.Fatalf("main calls = %d, want %d", got, tc.wantMainCalls)
			}
			if tc.wantMainCalls > 0 {
				if mainReq.Model != "main-model" {
					t.Fatalf("main failover Model = %q, want main-model", mainReq.Model)
				}
				if mainReq.Options.NumCtx != 24576 {
					t.Fatalf("main failover NumCtx = %d, want 24576", mainReq.Options.NumCtx)
				}
				if mainReq.KeepAlive != cfg.KeepAliveFor(config.RoleMain) {
					t.Fatalf("main failover KeepAlive = %d, want main keep-alive", mainReq.KeepAlive)
				}
			}
		})
	}
}

func ctxErrIfCancelled(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}
