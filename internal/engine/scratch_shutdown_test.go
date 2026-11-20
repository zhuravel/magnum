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
// ended.
func TestRunReturnsOnlyOnceTheScratchSweepInFlightEnds(t *testing.T) {
	h := newHarness(t)
	gate, started := make(chan struct{}), make(chan struct{}, 4)
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release) // before the harness's cleanup, which waits for the sweep and the run
	h.ag.mu.Lock()
	h.ag.sweepGate, h.ag.sweepStarted = gate, started
	h.ag.mu.Unlock()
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
		t.Fatalf("Run returned (%v) while the scratch sweep it started was in flight", err)
	case <-time.After(500 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return once the scratch sweep ended")
	}
}
