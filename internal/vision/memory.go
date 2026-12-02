package vision

import (
	"fmt"
	"sync"
)

// MaxMemoryImages bounds how many in-memory attachments a session keeps. It is
// not a gallery: MaxImagesPerMessage is 5, so a few turns of headroom is all a
// conversation needs, and a bound keeps a long session from hoarding screenshots
// in RAM.
const MaxMemoryImages = 16

// MemoryStore holds encoded image payloads for attachments that must never
// touch the disk. Temporal and isolated sessions use it so a pasted screenshot
// leaves no file in the media directory, the workspace or the OS temp dir.
//
// The transcript still carries a marker with the id; the bytes live here until
// the process ends, and a marker whose id is gone resolves to an honest note.
type MemoryStore struct {
	mu      sync.Mutex
	entries map[string]string
	order   []string
	seq     uint64
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{entries: make(map[string]string)}
}

// Put stores payload and returns the id a transcript marker references. The
// oldest entry is evicted once the store is full. A nil store or an empty
// payload stores nothing and returns "".
func (s *MemoryStore) Put(payload string) string {
	if s == nil || payload == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	id := fmt.Sprintf("img%d", s.seq)
	if s.entries == nil {
		s.entries = make(map[string]string)
	}
	s.entries[id] = payload
	s.order = append(s.order, id)
	for len(s.order) > MaxMemoryImages {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.entries, oldest)
	}
	return id
}

// Get returns the payload stored under id.
func (s *MemoryStore) Get(id string) (string, bool) {
	if s == nil || id == "" {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	payload, ok := s.entries[id]
	return payload, ok
}

// Len reports how many payloads the store currently keeps.
func (s *MemoryStore) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}
