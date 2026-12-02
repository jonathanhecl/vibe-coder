package agent

import (
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/ollama"
	"github.com/jonathanhecl/vibe-coder/internal/vision"
)

// A pasted image in an ephemeral session is stored in memory: the marker must
// resolve to the stored payload and leave no path behind.
func TestResolveImageAttachments_AttachesInMemoryRef(t *testing.T) {
	t.Parallel()
	ag := newVisionTestAgent(t)
	id := ag.sess.PutImagePayload("QUJD")
	msg := ollama.Message{Role: "user", Content: "what is this?\n" + vision.MarkerForMemory(id)}

	out := ag.resolveImageAttachments([]ollama.Message{msg})

	if len(out) != 1 {
		t.Fatalf("resolveImageAttachments returned %d messages, want 1", len(out))
	}
	if len(out[0].Images) != 1 || out[0].Images[0] != "QUJD" {
		t.Fatalf("Images = %v, want the stored payload", out[0].Images)
	}
	if strings.Contains(out[0].Content, "mem=") || strings.Contains(out[0].Content, id) {
		t.Errorf("content still names the internal ref: %q", out[0].Content)
	}
	if !strings.Contains(out[0].Content, "(image attached)") {
		t.Errorf("content = %q, want the pathless attachment note", out[0].Content)
	}
}

// The memory store is bounded and dies with the process. A marker that outlived
// its payload must say so instead of silently sending a message with no image.
func TestResolveImageAttachments_ExpiredMemoryRefIsHonest(t *testing.T) {
	t.Parallel()
	ag := newVisionTestAgent(t)
	msg := ollama.Message{Role: "user", Content: "look\n" + vision.MarkerForMemory("img404")}

	out := ag.resolveImageAttachments([]ollama.Message{msg})

	if len(out[0].Images) != 0 {
		t.Fatalf("Images = %v, want none for an unknown ref", out[0].Images)
	}
	if !strings.Contains(out[0].Content, "no longer there") {
		t.Errorf("content = %q, want an explicit unavailable note", out[0].Content)
	}
}

// A memory attachment becomes "the image the user just sent": rescuing a stray
// DescribeImage with an older path image would show the model the wrong picture.
func TestSetLastImage_MemoryRefClearsThePathFallback(t *testing.T) {
	t.Parallel()
	ag := newVisionTestAgent(t)
	id := ag.sess.PutImagePayload("QUJD")

	ag.setLastImage([]ollama.Message{{Role: "user", Content: vision.MarkerFor("/tmp/old.png")}})
	if ag.newestImage() != "/tmp/old.png" {
		t.Fatalf("newestImage = %q, want the path", ag.newestImage())
	}

	ag.setLastImage([]ollama.Message{{Role: "user", Content: vision.MarkerForMemory(id)}})
	if got := ag.newestImage(); got != "" {
		t.Fatalf("newestImage = %q, want empty after an in-memory attachment", got)
	}
}

// Clipboard files now carry a sequence number in the name; the scrub must hide
// both the old and the new shape from the wire history.
func TestScrubPastedImagePaths_HidesBothNameShapes(t *testing.T) {
	t.Parallel()
	msgs := []ollama.Message{
		{Role: "user", Content: "old /tmp/vibe_clipboard_1790641130569185389.png"},
		{Role: "user", Content: "new /tmp/vibe_clipboard_1790641130569185389_2.png"},
	}

	out := scrubPastedImagePaths(msgs)

	for _, m := range out {
		if strings.Contains(m.Content, "vibe_clipboard_") {
			t.Errorf("scrub left a clipboard filename: %q", m.Content)
		}
		if !strings.Contains(m.Content, "(pasted image)") {
			t.Errorf("scrub did not mark the image: %q", m.Content)
		}
	}
}
