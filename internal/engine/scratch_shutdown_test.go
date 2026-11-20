package engine

import (
	"context"
	"sync"
	"testing"
	"time"
)

// A daemon's stop waits for the scratch sweep in flight (shutdownWait
// bounds it), so a removal the sweep began ends before the process does:
// Run, stopped while its start's sweep runs, returns only once the sweep
// ended. The stop's wait (waitScratchSweep) tells a seam as it begins to
// wait and another once the wait ended, so the row needs no time: a stop
// that never waits tells neither and Run returns first, and a wait cut from
// between the two signals tells the second while the sweep is still gated.
func TestRunReturnsOnlyOnceTheScratchSweepInFlightEnds(t *testing.T) {
	h := newHarness(t)
	gate, started := make(chan struct{}), make(chan struct{}, 4)
	waiting, waited := make(chan struct{}), make(chan bool, 1)
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release) // before the harness's cleanup, which waits for the sweep and the run
	h.ag.mu.Lock()
	h.ag.sweepGate, h.ag.sweepStarted = gate, started
	h.ag.mu.Unlock()
	h.e.sweepWaiting = func() { close(waiting) }
	h.e.sweepWaited = func() { // whether the sweep's gate was open when the wait ended
		select {
		case <-gate:
			waited <- true
		default:
			waited <- false
		}
	}
	ctx, stop := context.WithCancel(h.ctx)
	defer stop()
	done := h.goRun(ctx, Options{NoSignals: true})
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("Run's start began no scratch sweep")
	}
	stop() // the daemon stops while the sweep runs
	select {
	case err := <-done:
		t.Fatalf("Run returned (%v) while the scratch sweep it started was in flight, its stop never waiting for it", err)
	case <-waiting:
	case <-time.After(shutdownWait + 10*time.Second):
		t.Fatal("the stop never began to wait for the scratch sweep, nor did Run return")
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned (%v) while the stop waited for the scratch sweep", err)
	default:
	}
	release()
	select {
	case open := <-waited:
		if !open {
			t.Fatal("the stop's wait for the scratch sweep ended while the sweep was still held at its gate")
		}
	case <-time.After(shutdownWait + 10*time.Second):
		t.Fatal("the stop's wait for the scratch sweep never ended once the sweep did")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(shutdownWait + 10*time.Second):
		t.Fatal("Run did not return once the scratch sweep ended")
	}
}
