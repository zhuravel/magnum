package engine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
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
	items []alertspool.Need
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

func (c *needsCounter) count(context.Context) (alertspool.Needs, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return alertspool.Needs{Count: c.n, Items: c.items}, c.err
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
// still runs, no second read starts beside it, and the slow read is warned
// once, not once for its timeout and again for each tick it still runs;
// once it returns, the next tick reads again and writes its count.
func TestASlowReadOfTheCountTimesOutAndWritesNothing(t *testing.T) {
	storetest.Serial(t) // swaps reviewNeedsTimeout
	old := reviewNeedsTimeout
	t.Cleanup(func() { reviewNeedsTimeout = old })
	reviewNeedsTimeout = 50 * time.Millisecond
	release := make(chan struct{})
	var calls atomic.Int32
	slow := func(ctx context.Context) (alertspool.Needs, error) {
		if calls.Add(1) == 1 {
			<-release // the first read ignores its context
		}
		return alertspool.Needs{Count: 3}, nil
	}
	logs := &syncBuffer{}
	h, dir := newSpoolHarness(t, func(h *harness) {
		h.d.ReviewNeeds = slow
		h.d.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	start := time.Now()
	h.tick()
	if waited := time.Since(start); waited > 30*time.Second {
		t.Fatalf("the tick waited %s for a read that did not answer", waited)
	}
	h.tick()
	h.tick()
	if got := needsCounts(t, dir); len(got) != 0 || calls.Load() != 1 {
		t.Fatalf("counts %v after %d reads; want none, and no second read beside the first", got, calls.Load())
	}
	if n := strings.Count(logs.String(), "what waits on you not read"); n != 1 {
		t.Fatalf("%d warnings of one slow read, want 1:\n%s", n, logs.String())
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

// A write of the count that keeps failing (a spool folder of the wrong
// owner, a full disk) is tried again on each tick and warned once, not on
// each tick, though each try names a new temporary file; once a write
// works its count is written and that is said once. Before, the warning
// was keyed on the error's text, so it came on every tick.
func TestAWriteOfTheCountThatKeepsFailingIsWarnedOnce(t *testing.T) {
	logs := &syncBuffer{}
	c := &needsCounter{n: 1}
	h, dir := newSpoolHarness(t, withNeeds(c), func(h *harness) {
		h.d.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	writable := readOnlySpool(t, dir)
	for range 4 {
		h.tick()
	}
	if n := strings.Count(logs.String(), "review_needs_you not written"); n != 1 {
		t.Fatalf("%d warnings of the count's write in 4 ticks, want 1:\n%s", n, logs.String())
	}
	writable()
	h.tick()
	h.tick()
	if got := needsCounts(t, dir); !slices.Equal(got, []int{1}) {
		t.Fatalf("counts %v, want [1] once the folder is writable", got)
	}
	if n := strings.Count(logs.String(), "review_needs_you written again"); n != 1 {
		t.Fatalf("%d lines of the write's recovery, want 1:\n%s", n, logs.String())
	}
}

// A record of the count whose prune failed is in place: it counts as
// written, so the same count is not written again on each tick while the
// prune fails, and the prune is warned once. Before, every error of the
// write was "not written", and the watcher got a new record every tick.
func TestACountWhosePruneFailedIsWrittenOnce(t *testing.T) {
	logs := &syncBuffer{}
	c := &needsCounter{n: 1}
	h, dir := newSpoolHarness(t, withNeeds(c), func(h *harness) {
		h.d.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	unprunable(t, dir)
	for range 4 {
		h.tick()
	}
	if got := needsCounts(t, dir); !slices.Equal(got, []int{1}) {
		t.Fatalf("counts %v, want [1]: the record whose prune failed is written", got)
	}
	if strings.Contains(logs.String(), "review_needs_you not written") {
		t.Fatalf("a record in place was warned as not written:\n%s", logs.String())
	}
	if n := strings.Count(logs.String(), "alert spool: old records not pruned"); n != 1 {
		t.Fatalf("%d warnings of the prune, want 1:\n%s", n, logs.String())
	}
}

// A read of the count that panics does not take the daemon down: the read
// runs on a goroutine of its own for its time limit, where the tick cannot
// recover it, so the read recovers itself. The panic is an error: no
// record, one warning while it keeps panicking, and the next read starts
// on the next tick; once a read works its count is written.
func TestAReadOfTheCountThatPanicsWritesNothingAndTheDaemonGoesOn(t *testing.T) {
	logs := &syncBuffer{}
	var calls atomic.Int32
	panics := atomic.Bool{}
	panics.Store(true)
	read := func(context.Context) (alertspool.Needs, error) {
		calls.Add(1)
		if panics.Load() {
			panic("runtime error: index out of range [3] with length 0")
		}
		return alertspool.Needs{Count: 2}, nil
	}
	h, dir := newSpoolHarness(t, func(h *harness) {
		h.d.ReviewNeeds = read
		h.d.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	for range 3 {
		h.tick()
	}
	if got := needsCounts(t, dir); len(got) != 0 {
		t.Fatalf("a read that panicked wrote %v", got)
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("%d reads in 3 ticks, want 3: a panic leaves no read in flight", n)
	}
	if n := strings.Count(logs.String(), "what waits on you not read"); n != 1 || !strings.Contains(logs.String(), "panic") {
		t.Fatalf("%d warnings of the read, want 1 that names the panic:\n%s", n, logs.String())
	}
	panics.Store(false)
	h.tick()
	if got := needsCounts(t, dir); !slices.Equal(got, []int{2}) {
		t.Fatalf("counts %v, want [2] once the read works", got)
	}
}

// A read that keeps to its context (as the CLI's read does) ends with the
// context's error right as its deadline fires: whichever of the two the
// tick sees first, it is the one slow read (errNeedsSlow), warned once
// however many ticks it recurs, never again at a switch between two
// texts.
func TestAReadThatEndsAtItsDeadlineIsWarnedOnce(t *testing.T) {
	storetest.Serial(t) // swaps reviewNeedsTimeout
	old := reviewNeedsTimeout
	t.Cleanup(func() { reviewNeedsTimeout = old })
	reviewNeedsTimeout = 20 * time.Millisecond
	logs := &syncBuffer{}
	h, dir := newSpoolHarness(t, func(h *harness) {
		h.d.ReviewNeeds = func(ctx context.Context) (alertspool.Needs, error) {
			<-ctx.Done()
			return alertspool.Needs{}, ctx.Err()
		}
		h.d.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	for range 8 {
		h.tick()
		deadline := time.Now().Add(10 * time.Second)
		for h.e.needsReading.Load() && time.Now().Before(deadline) {
			runtime.Gosched()
		}
	}
	if got := needsCounts(t, dir); len(got) != 0 {
		t.Fatalf("reads that ran out of time wrote %v", got)
	}
	if n := strings.Count(logs.String(), "what waits on you not read"); n != 1 {
		t.Fatalf("%d warnings of a read that keeps running out of time, want 1:\n%s", n, logs.String())
	}
}

// reviewNeedsFile is the spool's needs-review.json in dir once its writes
// ended, held to the contract.
func (h *harness) reviewNeedsFile(dir string) []byte {
	h.t.Helper()
	h.d.Alerts.WaitNeeds()
	b, err := os.ReadFile(filepath.Join(dir, alertspool.NeedsName(alertspool.Review)))
	if err != nil {
		h.t.Fatal(err)
	}
	if err := alertspool.CheckNeeds(b); err != nil {
		h.t.Fatalf("%v:\n%s", err, b)
	}
	return b
}

// Beside the count record stands what those waits are, and it follows them
// while their number holds: one PR's wait ends and another's begins.
func TestTheFileOfWhatWaitsOnYouFollowsTheWaitsWhileTheirCountHolds(t *testing.T) {
	need := func(key string) []alertspool.Need {
		return []alertspool.Need{{KeyID: key, Kind: alertspool.NeedPR, Key: key, Command: alertspool.OpenCommand(alertspool.ScreenBoard, key)}}
	}
	c := &needsCounter{n: 1, items: need("example/shop#7")}
	h, dir := newSpoolHarness(t, withNeeds(c))
	h.tick()
	if b := h.reviewNeedsFile(dir); !bytes.Contains(b, []byte(`"key_id":"example/shop#7"`)) {
		t.Fatalf("the file: %s", b)
	}
	c.mu.Lock()
	c.items = need("example/shop#8")
	c.mu.Unlock()
	h.tick()
	if b := h.reviewNeedsFile(dir); !bytes.Contains(b, []byte(`"key_id":"example/shop#8"`)) || bytes.Contains(b, []byte("shop#7")) {
		t.Fatalf("the file after the wait changed: %s", b)
	}
	if got := needsCounts(t, dir); !slices.Equal(got, []int{1}) {
		t.Fatalf("counts %v, want one record: the number did not change", got)
	}
}

// A disk that hangs on that file never holds the engine's loop: the ticks
// end and the count records and heartbeats go on.
func TestAHungWriteOfTheFileOfWhatWaitsOnYouHoldsNoTick(t *testing.T) {
	c := &needsCounter{n: 1}
	h, dir := newSpoolHarness(t, withNeeds(c))
	release, started := make(chan struct{}), make(chan string, 9)
	open := sync.OnceFunc(func() { close(release) })
	h.d.Alerts.ReplaceNeeds = func(data []byte) error { started <- string(data); <-release; return nil }
	t.Cleanup(open)
	h.tick()
	<-started
	for n := 2; n <= 4; n++ {
		c.set(n, nil)
		h.tick()
	}
	if got := needsCounts(t, dir); !slices.Equal(got, []int{1, 2, 3, 4}) || len(started) != 0 {
		t.Fatalf("counts %v and %d writers beside the hung one; want 1 to 4 and none", got, len(started))
	}
	open()
	h.d.Alerts.WaitNeeds()
	if last := <-started; !strings.Contains(last, `"count":4`) || len(started) != 0 {
		t.Fatalf("after the disk came back: %s, want the newest state alone", last)
	}
}

// A stop leaves the last state in needs-review.json, though its write still
// waits for the disk when the stop begins.
func TestAStopWritesTheLastStateOfTheReviewDaemonsNeeds(t *testing.T) {
	h, _ := newSpoolHarness(t, withNeeds(&needsCounter{n: 1}))
	release, started := make(chan struct{}), make(chan string, 9)
	h.d.Alerts.ReplaceNeeds = func(data []byte) error { started <- string(data); <-release; return nil }
	ctx, cancel := context.WithCancel(t.Context())
	done := h.goRun(ctx, Options{})
	<-started
	cancel()
	h.d.Alerts.PutNeeds(h.e.log, h.clock.Now(), func() alertspool.Needs { return alertspool.Needs{At: h.clock.Now(), Count: 7} })
	close(release)
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(started) == 0 {
		t.Fatal("the stop did not wait for the last write")
	}
	if last := <-started; !strings.Contains(last, `"count":7`) {
		t.Fatalf("the last write %s", last)
	}
}
