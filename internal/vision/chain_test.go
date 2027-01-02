package vision

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestRunChain(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name       string
		sources    []ChainSource
		wantModel  string
		wantDesc   string
		wantErrSub string
		wantCalled []string
	}{
		{
			name: "first success wins",
			sources: []ChainSource{
				{Name: "a", Describe: func(context.Context, string) (string, error) { return "  desc a  ", nil }},
				{Name: "b", Describe: func(context.Context, string) (string, error) { return "desc b", nil }},
			},
			wantModel: "a", wantDesc: "desc a", wantCalled: []string{"a"},
		},
		{
			name: "error and empty output fall through in order",
			sources: []ChainSource{
				{Name: "a", Describe: func(context.Context, string) (string, error) { return "", boom }},
				{Name: "b", Describe: func(context.Context, string) (string, error) { return "   ", nil }},
				{Name: "c", Describe: nil},
				{Name: "d", Describe: func(context.Context, string) (string, error) { return "desc d", nil }},
			},
			wantModel: "d", wantDesc: "desc d", wantCalled: []string{"a", "b", "d"},
		},
		{
			name: "all fail",
			sources: []ChainSource{
				{Name: "a", Describe: func(context.Context, string) (string, error) { return "", boom }},
			},
			wantErrSub: "all vision candidates failed", wantCalled: []string{"a"},
		},
		{
			name:       "empty chain",
			sources:    nil,
			wantErrSub: "no vision-capable model",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var called []string
			for i := range tc.sources {
				s := &tc.sources[i]
				orig := s.Describe
				if orig != nil {
					s.Describe = func(ctx context.Context, q string) (string, error) {
						called = append(called, s.Name)
						return orig(ctx, q)
					}
				}
			}
			model, desc, err := RunChain(context.Background(), "q", tc.sources)
			if model != tc.wantModel || desc != tc.wantDesc {
				t.Fatalf("got (%q, %q), want (%q, %q)", model, desc, tc.wantModel, tc.wantDesc)
			}
			if tc.wantErrSub != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErrSub)) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErrSub)
			}
			if len(called) != len(tc.wantCalled) {
				t.Fatalf("called %v, want %v", called, tc.wantCalled)
			}
		})
	}
}

func TestRunChainStopsOnContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	called := 0
	_, _, err := RunChain(ctx, "q", []ChainSource{
		{Name: "a", Describe: func(context.Context, string) (string, error) {
			called++
			cancel()
			return "", errors.New("cancelled")
		}},
		{Name: "b", Describe: func(context.Context, string) (string, error) {
			called++
			return "b", nil
		}},
	})
	if !errors.Is(err, context.Canceled) || called != 1 {
		t.Fatalf("err=%v called=%d, want context.Canceled and called=1", err, called)
	}
}
