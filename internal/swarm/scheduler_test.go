package swarm

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestEndpointSchedulerSerializesSameEndpoint(t *testing.T) {
	t.Parallel()
	s := NewEndpointScheduler(1)

	var inFlight, maxInFlight atomic.Int32
	done := make(chan struct{}, 2)
	for i := 0; i < 2; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			rel, err := s.Acquire(context.Background(), "http://localhost:11434/")
			if err != nil {
				t.Errorf("Acquire: %v", err)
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
		}()
	}
	<-done
	<-done
	if maxInFlight.Load() != 1 {
		t.Fatalf("expected max 1 concurrent call on same endpoint, got %d", maxInFlight.Load())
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
