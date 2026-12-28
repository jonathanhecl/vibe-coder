package swarm

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCanonicalHostKeyAliasing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{"", "default"},
		{"  LOCAL  ", "local"},
		{"host-main", "host-main"},
		{"http://localhost:11434", "http://loopback:11434"},
		{"http://localhost:11434/", "http://loopback:11434"},
		{"http://127.0.0.1:11434/v1", "http://loopback:11434"},
		{"http://127.0.0.1:11434/v1/", "http://loopback:11434"},
		{"http://[::1]:11434/api/chat", "http://loopback:11434"},
		{"HTTP://LOCALHOST:11434/api/tags", "http://loopback:11434"},
		{"http://remote-gpu:11434/v1", "http://remote-gpu:11434"},
		{"https://api.example.com/v1/", "https://api.example.com:443"},
		{"http://remote-gpu/api/ps", "http://remote-gpu:80"},
	}
	for _, tc := range cases {
		if got := CanonicalHostKey(tc.in); got != tc.want {
			t.Errorf("CanonicalHostKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestEndpointSchedulerSerializesSameEndpoint(t *testing.T) {
	t.Parallel()
	s := NewEndpointScheduler(1)

	var inFlight, maxInFlight atomic.Int32
	done := make(chan struct{}, 2)
	endpoints := []string{"http://localhost:11434/", "http://127.0.0.1:11434/v1"}
	for _, ep := range endpoints {
		go func(endpoint string) {
			defer func() { done <- struct{}{} }()
			rel, err := s.Acquire(context.Background(), endpoint)
			if err != nil {
				t.Errorf("Acquire(%s): %v", endpoint, err)
				return
			}
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(30 * time.Millisecond)
			inFlight.Add(-1)
			rel()
			rel() // idempotent
		}(ep)
	}
	<-done
	<-done
	if maxInFlight.Load() != 1 {
		t.Fatalf("expected max 1 concurrent call across aliased localhost/127.0.0.1, got %d", maxInFlight.Load())
	}
}

func TestEndpointSchedulerParallelizesDistinctEndpoints(t *testing.T) {
	t.Parallel()
	s := NewEndpointScheduler(1)
	entered := make(chan struct{}, 2)
	releaseBoth := make(chan struct{})

	for _, ep := range []string{"http://host-a:11434", "http://host-b:1234/v1"} {
		go func(endpoint string) {
			rel, err := s.Acquire(context.Background(), endpoint)
			if err != nil {
				t.Errorf("Acquire(%s): %v", endpoint, err)
				return
			}
			entered <- struct{}{}
			<-releaseBoth
			rel()
		}(ep)
	}

	timeout := time.After(time.Second)
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-timeout:
			t.Fatal("distinct endpoints should acquire concurrently")
		}
	}
	close(releaseBoth)
}

func TestEndpointSchedulerDynamicPerHostLimit(t *testing.T) {
	t.Parallel()
	s := NewEndpointScheduler(1)
	s.SetLimit("http://fast-host:11434/v1", 2)

	entered := make(chan struct{}, 2)
	releaseAll := make(chan struct{})
	for i := 0; i < 2; i++ {
		go func() {
			rel, err := s.AcquireModel(context.Background(), "http://fast-host:11434", "fast-model", 0)
			if err != nil {
				t.Errorf("AcquireModel: %v", err)
				return
			}
			entered <- struct{}{}
			<-releaseAll
			rel()
		}()
	}

	timeout := time.After(time.Second)
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-timeout:
			t.Fatal("expected SetLimit(2) host to allow 2 concurrent same-model calls")
		}
	}
	close(releaseAll)

	// Other hosts remain clamped to default limit 1.
	rel, err := s.AcquireModel(context.Background(), "http://slow-host:11434", "slow-model", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := s.AcquireModel(ctx, "http://slow-host:11434", "slow-model", 0); err == nil {
		t.Fatal("expected slow-host to stay serialized at limit 1")
	}
}

func TestEndpointSchedulerModelAffinityBoundedDrain(t *testing.T) {
	t.Parallel()
	s := NewEndpointScheduler(1)
	host := "http://localhost:11434"

	// Hold initial slot on model-a.
	relInit, err := s.AcquireModel(context.Background(), host, "model-a", 1)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup

	enqueue := func(id, model string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, err := s.AcquireModel(context.Background(), host, model, 1)
			if err != nil {
				t.Errorf("AcquireModel(%s): %v", id, err)
				return
			}
			mu.Lock()
			order = append(order, id)
			mu.Unlock()
			time.Sleep(5 * time.Millisecond)
			rel()
		}()
	}

	// Queue one model-b waiter first, then 6 model-a waiters.
	// Bounded batch-drain should grant maxBatchDrain (4) model-a waiters before
	// switching to model-b, then finish the remaining model-a waiters.
	enqueue("b1", "model-b")
	time.Sleep(15 * time.Millisecond)
	for _, id := range []string{"a1", "a2", "a3", "a4", "a5", "a6"} {
		enqueue(id, "model-a")
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	relInit()
	wg.Wait()

	if len(order) != 7 {
		t.Fatalf("expected 7 granted waiters, got %v", order)
	}
	bIdx := -1
	for i, id := range order {
		if id == "b1" {
			bIdx = i
			break
		}
	}
	if bIdx != maxBatchDrain {
		t.Fatalf("expected b1 to run right after %d drained model-a calls, got order %v (b1 at %d)", maxBatchDrain, order, bIdx)
	}
}

func TestEndpointSchedulerHonorsCancellation(t *testing.T) {
	t.Parallel()
	s := NewEndpointScheduler(1)
	rel, err := s.Acquire(context.Background(), "local")
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := s.Acquire(ctx, "local"); err == nil {
		t.Fatal("expected cancellation error while endpoint slot is held")
	}
}
