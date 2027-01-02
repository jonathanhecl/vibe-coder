package agent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/vision"
	"github.com/jonathanhecl/vibe-coder/internal/visionrole"
)

func TestResolveOutgoingImagesUsesVerifiedFastWhenOthersBlind(t *testing.T) {
	a, sc := newBorrowedVisionAgent(t, true, false, true, false)
	photo := filepath.Join(t.TempDir(), "jacket.png")
	writeTestPNG(t, photo)

	a.cfg.VisionByModel = map[string]bool{"fast-vis": true}
	fastC := &stubClient{reply: "fast saw blue"}
	a.SetRabbitVision(fastC, "fast-vis")

	a.sess.AddToolObservation("Read", vision.MarkerFor(photo))
	msgs, _ := a.buildOllamaMessages(context.Background(), "SYS")
	last := msgs[len(msgs)-1]
	if !strings.Contains(last.Content, "[fast-vision]") || !strings.Contains(last.Content, "fast saw blue") {
		t.Fatalf("expected fast-vision description in content, got %q", last.Content)
	}
	if strings.Contains(last.Content, "jacket.png") {
		t.Fatalf("fast-vision block must not leak file path, got %q", last.Content)
	}
	if len(last.Images) != 0 {
		t.Fatalf("expected no raw images, got %d", len(last.Images))
	}
	if sc.calls != 0 {
		t.Fatalf("blind sidecar must not be called, got %d calls", sc.calls)
	}

	// Second turn must reuse the cached description, not re-call fast.
	_, _ = a.buildOllamaMessages(context.Background(), "SYS")
	if fastC.calls != 1 {
		t.Fatalf("expected cached fast description on second build, got %d calls", fastC.calls)
	}
}

func TestResolveOutgoingImagesIgnoresUnverifiedFast(t *testing.T) {
	a, _ := newBorrowedVisionAgent(t, true, false, true, false)
	photo := filepath.Join(t.TempDir(), "jacket.png")
	writeTestPNG(t, photo)

	fastC := &stubClient{reply: "should not run"}
	a.SetRabbitVision(fastC, "fast-text-only")

	a.sess.AddToolObservation("Read", vision.MarkerFor(photo))
	msgs, _ := a.buildOllamaMessages(context.Background(), "SYS")
	last := msgs[len(msgs)-1]
	if !strings.Contains(last.Content, "(image unavailable: neither") {
		t.Fatalf("expected honest unavailability note, got %q", last.Content)
	}
	if fastC.calls != 0 {
		t.Fatalf("unverified fast model must never be called for vision, got %d calls", fastC.calls)
	}
}

func TestResolveOutgoingImagesVisionRoleFailureFallsBackToMainAttach(t *testing.T) {
	a, _ := newBorrowedVisionAgent(t, true, true, false, false)
	photo := filepath.Join(t.TempDir(), "jacket.png")
	writeTestPNG(t, photo)

	vrC := &stubClient{err: errors.New("vision role endpoint down")}
	a.SetVisionRole(visionrole.New(vrC, "role-vis", 0))

	a.sess.AddToolObservation("Read", vision.MarkerFor(photo))
	msgs, _ := a.buildOllamaMessages(context.Background(), "SYS")
	last := msgs[len(msgs)-1]
	if len(last.Images) != 1 || !strings.Contains(last.Content, "(image attached)") {
		t.Fatalf("expected main native attach after vision-role failure, got images=%d content=%q", len(last.Images), last.Content)
	}
	if vrC.calls != 1 {
		t.Fatalf("expected one vision-role attempt, got %d", vrC.calls)
	}
}

func TestBorrowedVisionCacheIsScopedToVisionModel(t *testing.T) {
	a, _ := newBorrowedVisionAgent(t, true, false, true, false)
	photo := filepath.Join(t.TempDir(), "jacket.png")
	writeTestPNG(t, photo)

	vrC := &stubClient{reply: "model answer"}
	a.SetVisionRole(visionrole.New(vrC, "vision-a", 0))
	a.sess.AddToolObservation("Read", vision.MarkerFor(photo))

	a.buildOllamaMessages(context.Background(), "SYS")
	// Rebinding to a different vision model must not reuse the previous model's text.
	a.SetVisionRole(visionrole.New(vrC, "vision-b", 0))
	a.buildOllamaMessages(context.Background(), "SYS")
	if vrC.calls != 2 {
		t.Fatalf("expected cache miss after rebinding vision model, got %d calls (want 2)", vrC.calls)
	}
}
