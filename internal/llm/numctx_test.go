package llm

import "testing"

func TestNumCtxFor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		promptChars int
		numPredict  int
		capTokens   int
		want        int
	}{
		{"empty prompt floors at 2048", 0, 0, 0, 2048},
		{"small prompt floors at 2048", 100, 50, 0, 2048},
		{"rounds up to 1024 boundary", 3000, 1000, 0, 3072},
		{"larger prompt rounds up", 9000, 512, 0, 4096},
		{"caps at capTokens", 100000, 1000, 8192, 8192},
		{"cap below floor wins", 0, 0, 1024, 1024},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := NumCtxFor(tc.promptChars, tc.numPredict, tc.capTokens); got != tc.want {
				t.Fatalf("NumCtxFor(%d, %d, %d) = %d, want %d", tc.promptChars, tc.numPredict, tc.capTokens, got, tc.want)
			}
		})
	}
}

func TestStableNumCtxFor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		promptChars int
		numPredict  int
		capTokens   int
		want        int
	}{
		{"tiny rewrite lands on 4096 rung", 300, 64, 32768, 4096},
		{"medium prompt lands on 8192 rung", 12000, 512, 32768, 8192},
		{"sized summary on 8192 window stays 8192", 21030, 768, 8192, 8192},
		{"cap smaller than rung wins", 0, 0, 2048, 2048},
		{"cap above need caps rung", 200000, 1024, 32768, 32768},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := StableNumCtxFor(tc.promptChars, tc.numPredict, tc.capTokens); got != tc.want {
				t.Fatalf("StableNumCtxFor(%d, %d, %d) = %d, want %d", tc.promptChars, tc.numPredict, tc.capTokens, got, tc.want)
			}
		})
	}
}

func TestNumCtxCap(t *testing.T) {
	t.Parallel()
	if got := NumCtxCap(4096); got != 4096 {
		t.Fatalf("NumCtxCap(4096) = %d", got)
	}
	if got := NumCtxCap(0); got != defaultNumCtxCap {
		t.Fatalf("NumCtxCap(0) = %d, want %d", got, defaultNumCtxCap)
	}
	if got := NumCtxCap(-5); got != defaultNumCtxCap {
		t.Fatalf("NumCtxCap(-5) = %d, want %d", got, defaultNumCtxCap)
	}
}
