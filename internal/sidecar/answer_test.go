package sidecar

import (
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

func TestExtractAnswer(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		resp llm.ChatResponse
		want string
	}{
		{"content wins", llm.ChatResponse{Content: " A cat. ", Thinking: "hmm"}, "A cat."},
		{"inline think stripped", llm.ChatResponse{Content: "<think>plan</think>\nA red car."}, "A red car."},
		{"unclosed think dropped, falls back to reasoning", llm.ChatResponse{Content: "<think>still going", Thinking: "A blue sky."}, "A blue sky."},
		{"empty content uses reasoning", llm.ChatResponse{Thinking: "<think>Two people on a beach.</think>"}, "Two people on a beach."},
		{"both empty", llm.ChatResponse{}, ""},
	}
	for _, tc := range cases {
		if got := ExtractAnswer(tc.resp); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}
