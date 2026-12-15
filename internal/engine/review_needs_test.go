package engine

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/alertspool"
)

// needsCounter is a fake Deps.ReviewNeeds: the count it answers with, ok
// false to fail the read, and how often it was asked.
type needsCounter struct {
	n     int
	fail  bool
	calls int
}

func (c *needsCounter) count(context.Context) (int, bool) {
	c.calls++
	return c.n, !c.fail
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
	c.n = 2
	h.tick()
	h.tick()
	c.n = 3
	h.tick()
	c.n = 0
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
	if c.calls != 0 {
		t.Fatalf("the count was read %d times with the spool off", c.calls)
	}

	dry := &needsCounter{n: 2}
	dir := filepath.Join(t.TempDir(), "alerts")
	h = newHarness(t, withNeeds(dry), func(h *harness) {
		h.d.Alerts = alertspool.New(dir, alertspool.Review)
		h.d.DryRun = true
	})
	h.tick()
	if got := needsCounts(t, dir); len(got) != 0 || dry.calls != 0 {
		t.Fatalf("a dry run wrote %v and read the count %d times", got, dry.calls)
	}
}

// A read of the count that fails writes nothing and keeps the last count
// written: the next read that works writes only if it differs, so a
// failed read never pages and never ends a page.
func TestAFailedReadOfTheCountWritesNothing(t *testing.T) {
	c := &needsCounter{fail: true, n: 4}
	h, dir := newSpoolHarness(t, withNeeds(c))
	h.tick()
	if got := needsCounts(t, dir); len(got) != 0 {
		t.Fatalf("a failed first read wrote %v", got)
	}
	c.fail = false
	h.tick()
	c.fail, c.n = true, 0
	h.tick()
	c.fail, c.n = false, 4
	h.tick()
	if got := needsCounts(t, dir); !slices.Equal(got, []int{4}) {
		t.Fatalf("counts %v, want [4]: the failed reads changed nothing", got)
	}
}

// The count is held to the contract's 10000, as the factory's is: a
// record over it would be refused, and the watcher would see nothing.
func TestTheCountIsHeldToTheContractsCeiling(t *testing.T) {
	c := &needsCounter{n: 12000}
	h, dir := newSpoolHarness(t, withNeeds(c))
	h.tick()
	c.n = 11000
	h.tick()
	if got := needsCounts(t, dir); !slices.Equal(got, []int{10000}) {
		t.Fatalf("counts %v, want [10000] once: both counts read 10000", got)
	}
}
