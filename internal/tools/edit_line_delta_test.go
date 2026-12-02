package tools

import "testing"

func TestLineDelta(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		before, after  string
		added, removed int
	}{
		{"identical", "a\nb\nc", "a\nb\nc", 0, 0},
		{"new file", "", "a\nb\n", 2, 0},
		{"append", "a\nb\n", "a\nb\nc\n", 1, 0},
		{"delete a line", "a\nb\nc\n", "a\nc\n", 0, 1},
		{"replace one line", "a\nb\nc\n", "a\nB\nc\n", 1, 1},
		{"replace a block", "a\nb\nc\nd\n", "a\nx\ny\nz\nd\n", 3, 2},
		{"truncate to empty", "a\nb\n", "", 0, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			added, removed := LineDelta(tc.before, tc.after)
			if added != tc.added || removed != tc.removed {
				t.Fatalf("LineDelta = +%d -%d, want +%d -%d", added, removed, tc.added, tc.removed)
			}
		})
	}
}
