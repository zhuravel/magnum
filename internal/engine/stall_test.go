package engine

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/store"
)

// stallRig is the watchdog's seams for a test: its own clock, which only
// the test moves, and its looks, which the test asks for one at a time.
type stallRig struct {
	mu    sync.Mutex
	now   time.Time
	looks chan chan struct{}
}

func newStallRig() *stallRig {
	return &stallRig{now: time.Date(2026, 12, 4, 5, 37, 0, 0, time.UTC), looks: make(chan chan struct{})}
}

func (r *stallRig) Now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *stallRig) add(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

// wait is the watchdog's wait between looks: it returns when the test asks
// for a look (look).
func (r *stallRig) wait(ctx context.Context, _ time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case done := <-r.looks:
		defer close(done)
		return nil
	}
}

// look has the watchdog look once, and returns once its wait answered; the
// look itself runs right after, on the watchdog's goroutine.
func (r *stallRig) look(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	select {
	case r.looks <- done:
	case <-time.After(10 * time.Second):
		t.Fatal("the watchdog never waited for its next look")
	}
	<-done
}

// stuckGH is GitHub whose Radar blocks until released, as a tick blocked in
// an open() of a volume macOS has not let magnum into.
type stuckGH struct {
	*fakeGH
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *stuckGH) Radar(ctx context.Context, org string) ([]github.RepoRadar, github.RateLimit, error) {
	g.once.Do(func() { close(g.entered) })
	select {
	case <-g.release:
	case <-ctx.Done():
	}
	return g.fakeGH.Radar(ctx, org)
}

// eventually waits up to 10 s for ok.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
	}
}

// TestTheWatchdogToastsOnceWhileATickIsStuck is this morning's stall: the
// daemon's tick blocks (here in its GitHub poll) and nothing ticks for
// hours. The watchdog, on a goroutine of its own, toasts once with the
// cause's words and logs a WARN; looks while the stall lasts toast no
// more; the tick that ends it is logged with how long the loop stalled.
func TestTheWatchdogToastsOnceWhileATickIsStuck(t *testing.T) {
	rig := newStallRig()
	log := &syncBuffer{}
	gh := &stuckGH{entered: make(chan struct{}), release: make(chan struct{})}
	h := newHarness(t, func(h *harness) {
		gh.fakeGH = h.gh
		h.d.GitHub = func(string) GitHub { return gh }
		h.d.Logger = slog.New(slog.NewTextHandler(io.MultiWriter(log, testWriter{t}), &slog.HandlerOptions{Level: slog.LevelDebug}))
		h.d.Stall = stall.Seams{Now: rig.Now, Wait: rig.wait, Volumes: func() []string { return []string{"/Volumes/Work"} }}
	})
	h.open(prSpec{n: 1, head: "a1"})
	ctx, cancel := context.WithCancel(h.ctx)
	done := h.goRun(ctx, Options{NoSignals: true})
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("Run did not stop")
		}
	}()
	select {
	case <-gh.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the first tick never polled GitHub")
	}

	rig.add(4 * time.Minute)
	rig.look(t)
	rig.add(time.Minute + time.Second)
	rig.look(t)
	eventually(t, "a toast for the stuck loop", func() bool { return len(h.nh.titles("stalled")) == 1 })
	h.nh.mu.Lock()
	toast := strings.Join(h.nh.toasts, "\n")
	h.nh.mu.Unlock()
	for _, want := range []string{"the review daemon has not ticked in 5 minutes",
		"macOS may be waiting for you to allow magnum access to /Volumes/Work"} {
		if !strings.Contains(toast, want) {
			t.Fatalf("toast %q lacks %q", toast, want)
		}
	}
	eventually(t, "a WARN for the stuck loop", func() bool {
		return strings.Contains(log.String(), "level=WARN") && strings.Contains(log.String(), "has not ticked")
	})

	// The stuck tick began but has not ended: daemon-restart waits for an end.
	if v, ok, _ := h.st.GetKV(h.ctx, store.KVDaemonTickEnded); ok {
		t.Fatalf("daemon.tick_ended = %q while the first tick is stuck, want none", v)
	}

	for range 5 { // the stall goes on: no toast storm
		rig.add(10 * time.Minute)
		rig.look(t)
	}
	rig.look(t) // the looks before it ran
	if n := len(h.nh.titles("stalled")); n != 1 {
		t.Fatalf("%d stall toasts for one stall, want 1", n)
	}

	close(gh.release) // the open() returns: the tick goes on and ends
	eventually(t, "the loop's recovery in the log", func() bool {
		rig.look(t)
		return strings.Contains(log.String(), "stalled for 55m1s and has recovered")
	})
	eventually(t, "the tick's end in the registry", func() bool {
		_, ok, _ := h.st.GetKV(h.ctx, store.KVDaemonTickEnded)
		return ok
	})
	if n := len(h.nh.titles("stalled")); n != 1 {
		t.Fatalf("%d stall toasts after the recovery, want 1", n)
	}
}
