package engine

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// `magnum resume` lifted an infrastructure pause and kept its backoff: three
// probes failed one morning (16 minutes), the operator resumed, and one
// failed fetch a day later doubled it and paused every review for 30
// minutes. A resume by hand says the outside world answers again, as a
// probe that passes does: the backoff goes, and the next failure pauses for
// infraBackoffFirst.
func TestAHandResumeResetsTheInfraBackoff(t *testing.T) {
	var probes atomic.Int32
	h := newHarness(t, func(h *harness) {
		h.d.Probe = func(context.Context, string) error {
			probes.Add(1)
			return errors.New("ssh: connect to host github.com port 22: Operation timed out")
		}
	})
	if err := os.MkdirAll(h.cfg.Pools[0].MainClone, 0o755); err != nil { // the clone the probe asks
		t.Fatal(err)
	}
	fail := errors.New("fetch: Operation timed out")
	until := h.e.pauseInfra(h.ctx, "network timeout", fail, "")
	h.e.toastWG.Wait()
	for range 3 { // the probes of 2, 4 and 8 minutes fail: the wait is 16 minutes
		h.advance(until.Sub(h.clock.Now()))
		h.e.probeInfra(h.ctx)
		p, ok := h.e.infraPause(h.ctx)
		if !ok {
			t.Fatal("a failed probe lifted the pause")
		}
		until = p.Until
	}
	if want := h.clock.Now().Add(8 * infraBackoffFirst); probes.Load() != 3 || !until.Equal(want) {
		t.Fatalf("after %d failed probes the next comes at %s, want %s", probes.Load(), until, want)
	}

	h.advance(9 * time.Minute)
	if _, err := h.e.requestPause(h.ctx, PausePayload{}, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.e.infraPause(h.ctx); ok {
		t.Fatal("resume left the infra pause")
	}
	if v, ok := h.e.getKV(h.ctx, KVInfraBackoff); ok {
		t.Fatalf("resume kept the backoff %q", v)
	}
	h.advance(time.Minute) // well within the old wait
	until = h.e.pauseInfra(h.ctx, "network timeout", fail, "")
	h.e.toastWG.Wait()
	if want := h.clock.Now().Add(infraBackoffFirst); !until.Equal(want) {
		t.Fatalf("the failure after a resume by hand pauses until %s (%s), want %s (%s)",
			until, until.Sub(h.clock.Now()), want, infraBackoffFirst)
	}
}

// A pause that ends with nothing to probe keeps its backoff, so a failure
// right after pauses twice as long. That backoff had no age: a failure days
// later still doubled it. One whose wait ended more than infraBackoffKeep
// ago, and one an older build recorded without its time, start at
// infraBackoffFirst again; within it, also at the longest wait, the next
// pause is still the longer one.
func TestAnOldInfraBackoffStartsAtTheFirstStep(t *testing.T) {
	h := newHarness(t) // no probe: a pause lifts when its wait ends, with its backoff
	fail := errors.New("fetch: Operation timed out")
	pause := func() time.Duration {
		t.Helper()
		until := h.e.pauseInfra(h.ctx, "network timeout", fail, "")
		h.e.toastWG.Wait()
		return until.Sub(h.clock.Now())
	}
	lift := func(wait time.Duration) {
		t.Helper()
		h.advance(wait)
		h.e.probeInfra(h.ctx)
		if _, ok := h.e.infraPause(h.ctx); ok {
			t.Fatalf("the pause of %s did not lift at its end", wait)
		}
	}
	// A failure right after each pause's end: 2, 4, 8, 16, 30 and 30 minutes.
	for _, want := range []time.Duration{infraBackoffFirst, 2 * infraBackoffFirst, 4 * infraBackoffFirst, 8 * infraBackoffFirst,
		infraBackoffMax, infraBackoffMax} {
		got := pause()
		if got != want {
			t.Fatalf("a failure a minute after the last pause's end pauses for %s, want %s", got, want)
		}
		lift(got)
		h.advance(time.Minute)
	}
	// The last wait ended infraBackoffKeep ago, less the minute above and a second: still the longest.
	h.advance(infraBackoffKeep - time.Minute - time.Second)
	if got := pause(); got != infraBackoffMax {
		t.Fatalf("a failure just within %s of the last pause's end pauses for %s, want %s", infraBackoffKeep, got, infraBackoffMax)
	}
	lift(infraBackoffMax)
	// One second past infraBackoffKeep: the first step.
	h.advance(infraBackoffKeep + time.Second)
	if got := pause(); got != infraBackoffFirst {
		t.Fatalf("a failure more than %s after the last pause's end pauses for %s, want %s", infraBackoffKeep, got, infraBackoffFirst)
	}
	lift(infraBackoffFirst)

	// A backoff an older build wrote holds no time: its age is unknown, so it does not count.
	h.e.setKV(h.ctx, KVInfraBackoff, (16 * time.Minute).String())
	if got := pause(); got != infraBackoffFirst {
		t.Fatalf("a failure after a backoff with no time pauses for %s, want %s", got, infraBackoffFirst)
	}
}
