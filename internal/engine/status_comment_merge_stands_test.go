package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/waits"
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

// blockedUnread is a harness whose clients read no merge facts, with the
// operator's PR #7 reviewed, approved, green and BLOCKED by GitHub: the test
// writes what the poll would have read.
func blockedUnread(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, statusOn)
	h.mergeReviewed(blockedPR(7, statusHead), mergeResultOptional)
	return h
}

// mergeRules writes the read of the base's branch rules as the poll does.
func (h *harness) mergeRules(r RepoRules) {
	h.t.Helper()
	r.Branch, r.TriedAt = "main", h.clock.Now()
	if err := writeKVJSON(h.ctx, h.e, KVRepoRules("talkable/talkable"), "the branch rules", r); err != nil {
		h.t.Fatal(err)
	}
}

// mergePastRead writes the read of the operator's power to merge #7.
func (h *harness) mergePastRead(p MergePast) {
	h.t.Helper()
	p.TriedAt = h.clock.Now()
	if err := writeKVJSON(h.ctx, h.e, KVPRMergePast(h.pr(7).ID), "the merge past the block", p); err != nil {
		h.t.Fatal(err)
	}
}

const (
	mergeUnreadLine = "**Merge:** not known yet. Nobody works on it: Magnum cannot tell yet whether GitHub allows the merge. 2 optional left."
	mergeNoCause    = "GitHub blocks the merge and does not say why"
)

// Before magnum read the branch rules, and whether the operator can merge
// past them, a blocked merge is not known yet and the comment names no
// cause; the reads cost one edit together.
func TestABlockIsNotKnownBeforeItsRulesAreRead(t *testing.T) {
	h := blockedUnread(t)
	if got := mergeLineOf(t, h.statusComment(7)); got != mergeUnreadLine {
		t.Fatalf("before the reads: %q\nwant %q", got, mergeUnreadLine)
	}
	edits := h.statusEdits()
	h.mergeRules(RepoRules{ReadAt: h.clock.Now(), Rules: github.BranchRules{Approvals: 1}})
	h.advance(3 * time.Minute)
	h.tick()
	if got := mergeLineOf(t, h.statusComment(7)); got != mergeUnreadLine || h.statusEdits() != edits {
		t.Fatalf("with the rules alone: %q with %d edits, want no edit", got, h.statusEdits()-edits)
	}
	h.mergePastRead(MergePast{Head: statusHead, Can: true, At: h.clock.Now()})
	for range 3 {
		h.advance(3 * time.Minute)
		h.tick()
	}
	if got := mergeLineOf(t, h.statusComment(7)); got != mergeLineYours || h.statusEdits() != edits+1 {
		t.Errorf("after the reads: %q with %d edits, want %q with one", got, h.statusEdits()-edits, mergeLineYours)
	}
}

// A read that never comes, or fails, leaves no "not known yet" that stands
// for ever: the line keeps the words it had for a block nobody explains.
func TestABlockWhoseRulesCannotBeReadKeepsItsWords(t *testing.T) {
	h := blockedUnread(t)
	now := h.clock.Now()
	read := RepoRules{ReadAt: now, Rules: github.BranchRules{Approvals: 1}}
	for _, c := range []struct {
		name   string
		change func()
		unread bool
	}{
		{"the rules' read failed", func() { h.mergeRules(RepoRules{Err: "403"}) }, false},
		{"the rules read, the merge past not yet", func() { h.mergeRules(read) }, true},
		{"the merge past read at another head", func() { h.mergePastRead(MergePast{Head: statusPush, Can: true, At: now}) }, true},
		{"the merge past failed", func() { h.mergePastRead(MergePast{Head: statusHead, Err: "404"}) }, false},
		{"GitHub says no", func() { h.mergePastRead(MergePast{Head: statusHead, At: now}) }, false},
	} {
		c.change()
		got := h.mergeLineNow()
		if strings.Contains(got, mergeNoCause) == c.unread || (got == mergeUnreadLine) != c.unread {
			t.Errorf("%s: %q, want it not known: %v", c.name, got, c.unread)
		}
	}

	// Nothing reads these, so nothing would clear a "not known yet".
	pr := h.pr(7)
	facts, err := ReadMergeFacts(h.ctx, h.st, h.cfg, "talkable/talkable", pr)
	if err != nil {
		t.Fatal(err)
	}
	facts.MergePast = nil
	if !mergeReadsDue(h.cfg, "talkable/talkable", pr, facts) {
		t.Fatal("an unread merge past is not due")
	}
	for name, change := range map[string]func(*waits.MergeFacts){
		"no gh identity":     func(f *waits.MergeFacts) { f.NoOperator = true },
		"another base":       func(f *waits.MergeFacts) { f.OtherBase = "release" },
		"no review required": func(f *waits.MergeFacts) { f.Decision = "" },
		"a state of another head": func(f *waits.MergeFacts) {
			f.MergeStateHead = statusPush
		},
	} {
		f := facts
		change(&f)
		if mergeReadsDue(h.cfg, "talkable/talkable", pr, f) {
			t.Errorf("%s: a read is due that never comes", name)
		}
	}
	if mergeReadsDue(h.cfg, "example/unwatched", pr, facts) {
		t.Error("a read is due in a repository no watch covers")
	}
}

// Right after a loop ended, before the look decided again, the line says
// what holds the next one: a pause of the factory, or your stop of the head.
func TestAHoldIsSaidBeforeTheLookDecidesAgain(t *testing.T) {
	h := mergeLineHarness(t)
	h.mergeReviewed(mergeOwn(statusHead), mergeResultProblem)
	db := h.mergeFactory(h.pr(7))
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	h.mergeRuleVerdict("fixing", "fixing, cycle 1 of 5", h.clock.Now(), "")
	h.advance(5 * time.Minute)
	h.mergeWork(db, "idle", h.clock.Now(), statusHead, 1, 5, "", `{"ended":"done"}`)
	h.mergeLooked(h.clock.Now())
	if got := h.mergeLineNow(); got != mergeNobody+mergeLeft {
		t.Fatalf("nothing holds: %q\nwant %q", got, mergeNobody+mergeLeft)
	}
	h.mergePause(true)
	if got, want := h.mergeLineNow(), mergeNobody+"automatic fixes are paused, "+mergeLeft; got != want {
		t.Errorf("paused: %q\nwant %q", got, want)
	}
	h.mergeLedger(db, `{"stopped":{"head":"`+statusHead+`","at":"2027-01-01T00:00:00Z"}}`)
	if got, want := h.mergeLineNow(), mergeNobody+"the author stopped the fix loop, "+mergeLeft; got != want {
		t.Errorf("stopped: %q\nwant %q", got, want)
	}
}
