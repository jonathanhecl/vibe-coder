package llm

import "testing"

func TestVisionNumCtxFor(t *testing.T) {
	cases := []struct {
		name        string
		target      string
		main        string
		window      int
		promptChars int
		numPredict  int
		want        int
	}{
		{
			name:   "target is main model keeps exact window",
			target: "Qwen3.5:9B", main: "qwen3.5:9b",
			window: 32768, promptChars: 200, numPredict: 200,
			want: 32768,
		},
		{
			name:   "dedicated vision model uses bucketed window",
			target: "moondream", main: "qwen3.5:9b",
			window: 32768, promptChars: 400, numPredict: 300,
			want: 4096,
		},
		{
			name:   "large prompt on dedicated model steps up rung",
			target: "moondream", main: "qwen3.5:9b",
			window: 32768, promptChars: 40000, numPredict: 300,
			want: 16384,
		},
		{
			name:   "target exceeds configured cap returns cap",
			target: "moondream", main: "qwen3.5:9b",
			window: 8192, promptChars: 40000, numPredict: 300,
			want: 8192,
		},
		{
			name:   "non-positive window falls back to default cap",
			target: "moondream", main: "qwen3.5:9b",
			window: 0, promptChars: 400, numPredict: 300,
			want: 4096,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := VisionNumCtxFor(tc.target, tc.main, tc.window, tc.promptChars, tc.numPredict)
			if got != tc.want {
				t.Fatalf("VisionNumCtxFor = %d, want %d", got, tc.want)
			}
		})
	}
}
