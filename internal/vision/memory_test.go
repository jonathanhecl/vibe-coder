package vision

import (
	"strings"
	"testing"
)

func TestParseRefs_MixesPathsAndMemoryIDsInOrder(t *testing.T) {
	t.Parallel()
	content := "look:\n" + MarkerFor("/tmp/a.png") + "\nand " + MarkerForMemory("img7")

	refs := ParseRefs(content)

	if len(refs) != 2 {
		t.Fatalf("ParseRefs returned %d refs, want 2: %v", len(refs), refs)
	}
	if refs[0].Path != "/tmp/a.png" || refs[0].ID != "" {
		t.Errorf("refs[0] = %+v, want the path ref", refs[0])
	}
	if refs[1].ID != "img7" || refs[1].Path != "" {
		t.Errorf("refs[1] = %+v, want the memory ref", refs[1])
	}
	if refs[1].Marker() != MarkerForMemory("img7") {
		t.Errorf("refs[1].Marker() = %q, want the memory marker back", refs[1].Marker())
	}
	if CountMarkers(content) != 2 {
		t.Errorf("CountMarkers = %d, want both kinds counted", CountMarkers(content))
	}
}

func TestParseMarkers_IgnoresMemoryRefs(t *testing.T) {
	t.Parallel()
	content := MarkerForMemory("img2") + "\n" + MarkerFor("/tmp/b.png")

	paths := ParseMarkers(content)

	if len(paths) != 1 || paths[0] != "/tmp/b.png" {
		t.Fatalf("ParseMarkers = %v, want only the path", paths)
	}
	if ids := MemoryIDs(content); len(ids) != 1 || ids[0] != "img2" {
		t.Fatalf("MemoryIDs = %v, want [img2]", ids)
	}
}

func TestHumanize_HidesPathsAndIDs(t *testing.T) {
	t.Parallel()
	content := "what is this?\n" + MarkerFor("/home/someone/vibe_clipboard_1_1.png") + "\n" + MarkerForMemory("img3")

	got := Humanize(content)

	if strings.Contains(got, "vibe_clipboard") || strings.Contains(got, "img3") || strings.Contains(got, "[image") {
		t.Fatalf("Humanize leaked the marker internals: %q", got)
	}
	if !strings.Contains(got, "what is this?") {
		t.Fatalf("Humanize dropped the user text: %q", got)
	}
	if c := strings.Count(got, "(image attached)"); c != 2 {
		t.Fatalf("Humanize replaced %d markers, want 2: %q", c, got)
	}
}

func TestMemoryStore_PutGetAndEviction(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()

	var lastID string
	for i := 0; i < MaxMemoryImages+2; i++ {
		lastID = store.Put("payload-" + string(rune('a'+i%26)))
	}
	if got := store.Len(); got != MaxMemoryImages {
		t.Fatalf("Len = %d, want the cap %d", got, MaxMemoryImages)
	}
	if _, ok := store.Get(lastID); !ok {
		t.Fatalf("the newest entry %q was evicted", lastID)
	}
	if _, ok := store.Get("img1"); ok {
		t.Fatal("the oldest entry survived past the cap")
	}
	if id := store.Put(""); id != "" {
		t.Fatalf("Put(\"\") = %q, want empty", id)
	}
}

func TestMemoryStore_NilSafe(t *testing.T) {
	t.Parallel()
	var store *MemoryStore
	if id := store.Put("x"); id != "" {
		t.Errorf("nil Put = %q, want empty", id)
	}
	if _, ok := store.Get("img1"); ok {
		t.Error("nil Get reported a hit")
	}
	if store.Len() != 0 {
		t.Error("nil Len should be zero")
	}
}
