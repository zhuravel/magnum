package stall

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock is a clock a test moves by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// watchRecord is what a watchdog said: its stalls and its recoveries.
type watchRecord struct {
	mu        sync.Mutex
	stalls    []time.Duration
	recovered []time.Duration
}

func (r *watchRecord) stalled(age time.Duration) {
	r.mu.Lock()
	r.stalls = append(r.stalls, age)
	r.mu.Unlock()
}

func (r *watchRecord) recover(gap time.Duration) {
	r.mu.Lock()
	r.recovered = append(r.recovered, gap)
	r.mu.Unlock()
}

func (r *watchRecord) counts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.stalls), len(r.recovered)
}

func newWatch(clock *fakeClock, beat *Heartbeat, rec *watchRecord) *Watchdog {
	return &Watchdog{Last: beat.Last, After: 5 * time.Minute, Now: clock.Now, Stalled: rec.stalled, Recovered: rec.recover}
}

func TestTheStallThresholdIsThreeTicksAndNeverUnderFiveMinutes(t *testing.T) {
	for _, c := range []struct{ interval, want time.Duration }{
		{30 * time.Second, 5 * time.Minute},
		{time.Minute, 5 * time.Minute},
		{2 * time.Minute, 6 * time.Minute},
		{10 * time.Minute, 30 * time.Minute},
		{0, 5 * time.Minute},
	} {
		if got := After(c.interval); got != c.want {
			t.Errorf("After(%s) = %s, want %s", c.interval, got, c.want)
		}
	}
}

func TestAWatchdogSaysAStallOnceAndTheRecoveryOnce(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 4, 5, 37, 0, 0, time.UTC)}
	var beat Heartbeat
	beat.Beat(clock.Now())
	rec := &watchRecord{}
	w := newWatch(clock, &beat, rec)

	clock.Add(5*time.Minute - time.Second)
	w.Look()
	if s, r := rec.counts(); s != 0 || r != 0 {
		t.Fatalf("a loop that ticked 4m59s ago is stalled: %d stalls, %d recoveries", s, r)
	}
	clock.Add(time.Second)
	w.Look()
	if s, _ := rec.counts(); s != 1 || rec.stalls[0] != 5*time.Minute {
		t.Fatalf("stalls after 5m without a tick = %v, want one of 5m", rec.stalls)
	}
	for range 20 { // two hours of looks while it stays stalled: no second alert
		clock.Add(6 * time.Minute)
		w.Look()
	}
	if s, r := rec.counts(); s != 1 || r != 0 {
		t.Fatalf("one stall said %d times (%d recoveries): a toast storm", s, r)
	}

	beat.Beat(clock.Now()) // the loop ticks again
	w.Look()
	w.Look()
	if s, r := rec.counts(); s != 1 || r != 1 {
		t.Fatalf("after the tick: %d stalls, %d recoveries, want 1 and 1", s, r)
	}
	if want := 5*time.Minute + 20*6*time.Minute; rec.recovered[0] != want {
		t.Fatalf("stalled for %s, want %s (from its last tick to the tick that ended the stall)", rec.recovered[0], want)
	}

	clock.Add(5 * time.Minute) // a second stall later is a stall of its own: said again, once
	w.Look()
	w.Look()
	if s, _ := rec.counts(); s != 2 {
		t.Fatalf("a second stall said %d times in all, want 2", s)
	}
}

// A tick that begins and blocks again ends no stall (2026-12-04: the review
// daemon's startup blocked 14 minutes, then its first tick began and
// blocked for three hours): the stall ends when a tick ends, said once,
// and no second stall is said for the tick that began.
func TestAStallEndsWhenATickEndsNotWhenOneBegins(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 4, 5, 37, 0, 0, time.UTC)}
	var beat Heartbeat
	beat.End(clock.Now())
	rec := &watchRecord{}
	w := beat.Watch(Watchdog{After: 5 * time.Minute, Now: clock.Now, Stalled: rec.stalled, Recovered: rec.recover}) // as the daemons build theirs
	clock.Add(5 * time.Minute)
	w.Look()
	beat.Beat(clock.Now()) // a tick begins, and blocks again
	for range 3 {
		clock.Add(10 * time.Minute)
		w.Look()
	}
	if s, r := rec.counts(); s != 1 || r != 0 {
		t.Fatalf("a tick that only began: %d stalls, %d recoveries, want 1 and 0", s, r)
	}
	beat.End(clock.Now()) // the tick ends
	w.Look()
	w.Look()
	if s, r := rec.counts(); s != 1 || r != 1 || rec.recovered[0] != 35*time.Minute {
		t.Fatalf("after the tick ended: %d stalls, recoveries %v, want 1 and one of 35m", s, rec.recovered)
	}
}

// The volume lookup of a stall's words is bounded: one that blocks (a path
// in a folder macOS guards, or a lookup slower than the toast must be)
// names no volume after NameWithin, and the stall is said all the same.
func TestTheVolumesOfAStallAreLookedUpWithinABound(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	s := Seams{Volumes: func() []string { <-block; return []string{"/Volumes/Work"} }, NameWithin: 20 * time.Millisecond}
	done := make(chan []string, 1)
	go func() { done <- s.Named() }()
	select {
	case got := <-done:
		if got != nil {
			t.Fatalf("a lookup that blocks named %v, want none", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Named waited for a lookup that blocks")
	}
	s = Seams{Volumes: func() []string { return []string{"/Volumes/Work"} }, NameWithin: time.Minute}
	if got := s.Named(); !slices.Equal(got, []string{"/Volumes/Work"}) {
		t.Fatalf("a lookup that answers named %v, want [/Volumes/Work]", got)
	}
}

func TestAWatchdogThatNeverSawABeatSaysNothing(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 4, 5, 37, 0, 0, time.UTC)}
	var beat Heartbeat
	rec := &watchRecord{}
	w := newWatch(clock, &beat, rec)
	clock.Add(time.Hour)
	w.Look()
	if s, _ := rec.counts(); s != 0 {
		t.Fatalf("no beat at all reads as a stall: %v", rec.stalls)
	}
}

// TestAWatchdogLooksWhileTheLoopIsBlocked runs the watchdog on its own
// goroutine while the loop blocks, as a loop stuck in an open() on a volume
// whose access macOS has not granted does: the watchdog reads the heartbeat
// alone, so the stall is said all the same.
func TestAWatchdogLooksWhileTheLoopIsBlocked(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 4, 5, 37, 0, 0, time.UTC)}
	var beat Heartbeat
	stalled := make(chan time.Duration, 4)
	looks := make(chan chan struct{})
	w := &Watchdog{Last: beat.Last, After: 5 * time.Minute, Now: clock.Now,
		Stalled:   func(age time.Duration) { stalled <- age },
		Recovered: func(time.Duration) {},
		Wait: func(ctx context.Context, _ time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case done := <-looks:
				close(done)
				return nil
			}
		}}
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan struct{})
	go func() { defer close(ran); w.Run(ctx) }()

	beat.Beat(clock.Now())
	blocked := make(chan struct{}) // the tick that never ends
	defer close(blocked)
	go func() { <-blocked; beat.Beat(clock.Now()) }()

	clock.Add(6 * time.Minute)
	done := make(chan struct{})
	looks <- done
	<-done
	select {
	case age := <-stalled:
		if age != 6*time.Minute {
			t.Fatalf("stalled age %s, want 6m", age)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the watchdog said nothing while the loop was blocked")
	}
	cancel()
	select {
	case <-ran:
	case <-time.After(10 * time.Second):
		t.Fatal("the watchdog did not stop with its context")
	}
}

func TestAWatchdogLooksEveryThirtySecondsByDefault(t *testing.T) {
	var waits []time.Duration
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := &Watchdog{Last: func() time.Time { return time.Time{} }, After: 5 * time.Minute, Now: time.Now,
		Stalled: func(time.Duration) {}, Recovered: func(time.Duration) {},
		Wait: func(ctx context.Context, d time.Duration) error {
			waits = append(waits, d)
			if len(waits) == 3 {
				cancel()
				return ctx.Err()
			}
			return nil
		}}
	w.Run(ctx)
	if len(waits) != 3 {
		t.Fatalf("waits %v, want 3", waits)
	}
	for _, d := range waits {
		if d != LookEvery {
			t.Fatalf("waits %v, want %s each", waits, LookEvery)
		}
	}
}

func TestTheWaitingWordsNameEveryVolume(t *testing.T) {
	if got := Waiting(nil); got != "" {
		t.Fatalf("Waiting(none) = %q, want none", got)
	}
	got := Waiting([]string{"/Volumes/Work"})
	want := "macOS may be waiting for you to allow magnum access to /Volumes/Work: look for a prompt, or System Settings > Privacy & Security > Files and Folders"
	if got != want {
		t.Fatalf("Waiting = %q\nwant      %q", got, want)
	}
	two := Waiting([]string{"/Volumes/Work", "/Volumes/T7"})
	if !strings.Contains(two, "/Volumes/Work and /Volumes/T7") {
		t.Fatalf("Waiting of two volumes = %q", two)
	}
	rebuild := Rebuild([]string{"/Volumes/Work"})
	if want := "each rebuild makes macOS ask again for access to /Volumes/Work; the daemons block until you allow it"; rebuild != want {
		t.Fatalf("Rebuild = %q\nwant      %q", rebuild, want)
	}
}

func TestTheStalledWordsSayHowLongAndWhy(t *testing.T) {
	got := Stalled("review", 2*time.Hour+6*time.Minute, []string{"/Volumes/Work"})
	for _, want := range []string{"the review daemon has not ticked in 2 hours 6 minutes", "allow magnum access to /Volumes/Work"} {
		if !strings.Contains(got, want) {
			t.Fatalf("Stalled = %q, want %q in it", got, want)
		}
	}
	if got := Stalled("factory", 5*time.Minute, nil); got != "the factory daemon has not ticked in 5 minutes" {
		t.Fatalf("Stalled with no volume = %q", got)
	}
}
