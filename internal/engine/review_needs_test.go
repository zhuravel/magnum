package engine

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// needsCounter is a fake Deps.ReviewNeeds: the count it answers with or
// the error it fails with (set), and how often it was asked. A read runs
// on a goroutine of its own, so its fields are guarded.
type needsCounter struct {
	mu    sync.Mutex
	n     int
	err   error
	calls int
}

func (c *needsCounter) set(n int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n, c.err = n, err
}

func (c *needsCounter) asked() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *needsCounter) count(context.Context) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return c.n, c.err
}

func withNeeds(c *needsCounter) func(*harness) {
	return func(h *harness) { h.d.ReviewNeeds = c.count }
}

// needsCounts are the counts of the spool's review_needs_you records, in
// order, each checked against the contract (spooled).
func needsCounts(t *testing.T, dir string) []int {
	t.Helper()
	recs, _ := spooled(t, dir)
	var out []int
	for _, r := range recs {
		if r.Kind != string(alertspool.ReviewNeedsYou) {
			continue
		}
		if r.Daemon != "review" || r.Count == nil || r.PR != nil || r.Tool != nil || r.Reason != nil {
			t.Fatalf("review_needs_you record %+v, want the review daemon's count alone", r)
		}
		out = append(out, *r.Count)
	}
	return out
}

// The review daemon writes review_needs_you, the mirror of the factory's
// factory_needs_you, on the first tick after its start (a count of 0
// included, so the watcher learns that nothing waits) and again only when
// the number of what waits on the operator changes: a count that holds
// writes nothing more, however many ticks pass.
func TestReviewNeedsYouIsWrittenOnTheFirstTickAndAgainOnlyWhenTheCountChanges(t *testing.T) {
	c := &needsCounter{}
	h, dir := newSpoolHarness(t, withNeeds(c))
	h.tick()
	if got := needsCounts(t, dir); !slices.Equal(got, []int{0}) {
		t.Fatalf("after the first tick: counts %v, want [0]", got)
	}
	h.tick()
	h.tick()
	if got := needsCounts(t, dir); !slices.Equal(got, []int{0}) {
		t.Fatalf("a count that held wrote again: %v", got)
	}
	c.set(2, nil)
	h.tick()
	h.tick()
	c.set(3, nil)
	h.tick()
	c.set(0, nil)
	h.tick()
	h.tick()
	if got := needsCounts(t, dir); !slices.Equal(got, []int{0, 2, 3, 0}) {
		t.Fatalf("counts %v, want [0 2 3 0]: one record per change", got)
	}
}

// A restarted daemon writes its first count again, even when it is the
// count the last daemon wrote: the watcher keeps paging on the latest
// record, and a new daemon cannot know the spool still holds its count.
func TestARestartedDaemonWritesItsFirstCountAgain(t *testing.T) {
	c := &needsCounter{n: 1}
	h, dir := newSpoolHarness(t, withNeeds(c))
	h.tick()
	h.e = New(h.d)
	h.tick()
	if got := needsCounts(t, dir); !slices.Equal(got, []int{1, 1}) {
		t.Fatalf("counts %v, want [1 1]: the new engine's first count is written", got)
	}
}

// With the spool off (the default, and the Mac's) the daemon writes no
// record and does not even read the count: the read is a load of the
// board's rows, which only the spool needs. A dry run neither writes nor
// reads.
func TestReviewNeedsYouIsNeverWrittenOrReadWhileTheSpoolIsOff(t *testing.T) {
	c := &needsCounter{n: 2}
	h := newHarness(t, withNeeds(c), func(h *harness) { h.d.Alerts = alertspool.New("", alertspool.Review) })
	h.tick()
	h.tick()
	if n := c.asked(); n != 0 {
		t.Fatalf("the count was read %d times with the spool off", n)
	}

	dry := &needsCounter{n: 2}
	dir := filepath.Join(t.TempDir(), "alerts")
	h = newHarness(t, withNeeds(dry), func(h *harness) {
		h.d.Alerts = alertspool.New(dir, alertspool.Review)
		h.d.DryRun = true
	})
	h.tick()
	if got := needsCounts(t, dir); len(got) != 0 || dry.asked() != 0 {
		t.Fatalf("a dry run wrote %v and read the count %d times", got, dry.asked())
	}
}

// A read of the count that fails writes nothing that tick, never a 0, and
// keeps the last count written: the next read that works writes only if it
// differs, so a failed read never pages and never ends a page. The failure
// is warned once until its error changes.
func TestAFailedReadOfTheCountWritesNothingAndWarnsOnce(t *testing.T) {
	logs := &syncBuffer{}
	c := &needsCounter{}
	c.set(4, errors.New("magnum's registry was not read"))
	h, dir := newSpoolHarness(t, withNeeds(c), func(h *harness) {
		h.d.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	h.tick()
	h.tick()
	if got := needsCounts(t, dir); len(got) != 0 {
		t.Fatalf("a failed first read wrote %v", got)
	}
	c.set(4, nil)
	h.tick()
	c.set(0, errors.New("magnum's registry was not read"))
	h.tick()
	h.tick()
	c.set(0, errors.New("database is locked"))
	h.tick()
	c.set(4, nil)
	h.tick()
	if got := needsCounts(t, dir); !slices.Equal(got, []int{4}) {
		t.Fatalf("counts %v, want [4]: the failed reads wrote nothing, not even their 0", got)
	}
	if n := strings.Count(logs.String(), "what waits on you not read"); n != 3 {
		t.Fatalf("%d warnings of a failed read, want 3: one per run of one error\n%s", n, logs.String())
	}
}

// A read that does not answer within reviewNeedsTimeout writes nothing, and
// the tick does not wait for it. While a read that ignores its context
// still runs, no second read starts beside it; once it returns, the next
// tick reads again and writes its count.
func TestASlowReadOfTheCountTimesOutAndWritesNothing(t *testing.T) {
	storetest.Serial(t) // swaps reviewNeedsTimeout
	old := reviewNeedsTimeout
	t.Cleanup(func() { reviewNeedsTimeout = old })
	reviewNeedsTimeout = 50 * time.Millisecond
	release := make(chan struct{})
	var calls atomic.Int32
	slow := func(ctx context.Context) (int, error) {
		if calls.Add(1) == 1 {
			<-release // the first read ignores its context
		}
		return 3, nil
	}
	h, dir := newSpoolHarness(t, func(h *harness) { h.d.ReviewNeeds = slow })
	start := time.Now()
	h.tick()
	if waited := time.Since(start); waited > 30*time.Second {
		t.Fatalf("the tick waited %s for a read that did not answer", waited)
	}
	h.tick()
	if got := needsCounts(t, dir); len(got) != 0 || calls.Load() != 1 {
		t.Fatalf("counts %v after %d reads; want none, and no second read beside the first", got, calls.Load())
	}
	close(release)
	deadline := time.Now().Add(10 * time.Second)
	for h.e.needsReading.Load() && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	h.tick()
	if got := needsCounts(t, dir); !slices.Equal(got, []int{3}) {
		t.Fatalf("counts %v, want [3] once the slow read ended", got)
	}
}

// The count is held to the contract's 10000, as the factory's is: a
// record over it would be refused, and the watcher would see nothing.
func TestTheCountIsHeldToTheContractsCeiling(t *testing.T) {
	c := &needsCounter{n: 12000}
	h, dir := newSpoolHarness(t, withNeeds(c))
	h.tick()
	c.set(11000, nil)
	h.tick()
	if got := needsCounts(t, dir); !slices.Equal(got, []int{10000}) {
		t.Fatalf("counts %v, want [10000] once: both counts read 10000", got)
	}
}
