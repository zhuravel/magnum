package engine

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
)

// A comment that names the fixer does not keep that line once the loop
// ended, though the PR's last activity still settles: the line that is true
// then takes its place at the next write, stands through more activity, and
// the settled answer is the only edit after it.
func TestALineThatNamesTheFixerEndsWithItsLoop(t *testing.T) {
	h := mergeLineHarness(t)
	h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(h.pr(7))
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	h.advance(7 * time.Minute)
	h.mergeWork(db, "fixing", h.clock.Now(), statusHead, 1, 5, "", "")
	h.mergeLooked(h.clock.Now())
	h.tick()
	const works = "**Merge:** not yet. The fixer works on it now (cycle 1 of 5). 2 optional left."
	if got := mergeLineOf(t, h.statusComment(7)); got != works {
		t.Fatalf("while the fixer works: %q\nwant %q", got, works)
	}
	edits := h.statusEdits()
	look := func(after time.Duration) string {
		t.Helper()
		h.advance(after)
		h.mergeLooked(h.clock.Now())
		h.tick()
		return mergeLineOf(t, h.statusComment(7))
	}
	h.advance(2 * time.Minute)
	h.mergeWork(db, "idle", h.clock.Now(), statusHead, 1, 5, "", `{"ended":"done"}`)
	h.mergeActivity(h.clock.Now())
	h.advance(time.Second)
	h.mergeRuleVerdict("waits", "settling", h.clock.Now(), mergeNothingOpen)
	if got := look(time.Second); got != mergeSettles || h.statusEdits() != edits+1 {
		t.Fatalf("the loop ended: %q with %d edits, want %q with one", got, h.statusEdits()-edits, mergeSettles)
	}
	for range 4 {
		if got := look(30 * time.Second); got != mergeSettles || h.statusEdits() != edits+1 {
			t.Fatalf("with the same facts: %q with %d edits, want no second", got, h.statusEdits()-edits)
		}
	}
	h.mergeActivity(h.clock.Now()) // another comment, which no look counted yet
	if got := look(time.Minute); got != mergeSettles || h.statusEdits() != edits+1 {
		t.Fatalf("after another comment: %q with %d edits, want the line to stand", got, h.statusEdits()-edits)
	}
	h.mergeRuleVerdict("idle", "nothing open", h.clock.Now(), mergeNothingOpen)
	if got := look(5 * time.Minute); got != mergeLineYes || h.statusEdits() != edits+2 {
		t.Errorf("once it settled: %q with %d edits, want %q with two", got, h.statusEdits()-edits, mergeLineYes)
	}
}

// "Magnum reviews ... now" does not stand beside "Review posted": the edit
// that says the review is posted says who works on the PR now too.
func TestALineThatNamesTheReviewEndsWithIt(t *testing.T) {
	h := mergeLineHarness(t)
	h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	db := h.mergeFactory(h.pr(7))
	h.mergeWork(db, "idle", h.clock.Now(), statusHead, 0, 5, "", `{"ended":"done"}`)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	h.advance(time.Second)
	h.mergeActivity(h.clock.Now())
	h.advance(time.Second)
	h.mergeRuleVerdict("waits", "settling", h.clock.Now(), mergeNothingOpen)
	h.mergeLooked(h.clock.Now())
	h.e.setKV(h.ctx, kvPRMergeLine(h.pr(7).ID), "**Merge:** not yet. Magnum reviews `a1b2c3d` now.")
	m := h.e.statusMergeLine(h.ctx, h.repo(), h.pr(7), statusView{}, h.clock.Now())
	if m.line != mergeSettles || !m.changed() {
		t.Errorf("the line after the review: %q, want %q", m.line, mergeSettles)
	}
}
