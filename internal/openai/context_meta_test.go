package openai

import (
	"encoding/json"
	"testing"
)

// Providers publish the context window under different names. The harness adopts
// it when the user never chose one, so a 64k server is not budgeted like a 32k
// one (which made the sidecar condense every tool result as if there were no
// room).
func TestModelContextLengthFromProviderMetadata(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want int
	}{
		{"context_length", `{"id":"m","context_length":65536}`, 65536},
		{"max_model_len", `{"id":"m","max_model_len":131072}`, 131072},
		{"max_context_length", `{"id":"m","max_context_length":8192}`, 8192},
		{"limit.context", `{"id":"m","limit":{"context":32768}}`, 32768},
		{"meta.n_ctx", `{"id":"m","meta":{"n_ctx":65536}}`, 65536},
		{"missing", `{"id":"m"}`, 0},
	}
	for _, tc := range cases {
		var m modelData
		if err := json.Unmarshal([]byte(tc.raw), &m); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := modelContextLength(m); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}
