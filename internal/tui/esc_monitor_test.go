//go:build !windows

package tui

import (
	"io"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestStopESCMonitorExitsCleanly(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()

	u := &PlainUI{
		in:  r,
		out: io.Discard,
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	u.escStop = stop
	u.escDone = done

	restored := false
	u.escRestore = func() { restored = true }

	go u.escMonitorLoop(stop, done)

	time.Sleep(20 * time.Millisecond)

	stopped := make(chan struct{})
	go func() {
		u.StopESCMonitor()
		close(stopped)
	}()

	select {
	case <-stopped:
		// success
	case <-time.After(2 * time.Second):
		t.Fatal("StopESCMonitor deadlocked waiting for escMonitorLoop")
	}

	if !restored {
		t.Fatal("expected escRestore to be called")
	}
}

func TestStopESCMonitorNilSafe(t *testing.T) {
	u := &PlainUI{}
	// Calling StopESCMonitor when monitor was never started must not panic or block.
	u.StopESCMonitor()
}

// The monitor must keep reading after it cancels a run: returning early left
// stdin unmonitored while the cancelled turn unwound, so further ESC presses
// did nothing until the run actually ended.
func TestESCMonitorStaysAliveAfterCancel(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	u := &PlainUI{in: r, out: io.Discard}
	stop := make(chan struct{})
	done := make(chan struct{})
	var calls atomic.Int32
	u.escStop = stop
	u.escDone = done
	u.escCancel = func() { calls.Add(1) }
	go u.escMonitorLoop(stop, done)

	waitCalls := func(want int32) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if calls.Load() >= want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("cancel calls=%d, want at least %d", calls.Load(), want)
	}

	if _, err := w.Write([]byte{0x1b, 0x1b}); err != nil {
		t.Fatal(err)
	}
	waitCalls(1)

	if _, err := w.Write([]byte{0x1b, 0x1b}); err != nil {
		t.Fatal(err)
	}
	waitCalls(2)

	u.StopESCMonitor()
	_ = r.Close()
}
