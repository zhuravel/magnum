package factory

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// errStillWorks is the answer of a tell whose interrupt did not stop the
// fixer in time.
var errStillWorks = &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentNotReady, Message: "its interrupt (esc) was pressed, and it did not come to rest within 30s"}

// tellFails makes every time-up line of the fixer fail with err (nil: go).
func (h *harness) tellFails(err error) {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	h.rt.fixer.tellErr = err
}

// A fixer that its time-up line could not reach is still at work, and what it
// finishes in the grace counts: its turn goes on, and its run's end two
// minutes later is settled from its report as any other (live: the turn was
// failed at once, and the fixer's finished merge was not pushed).
func TestAFixerThatFinishesAfterAnUnheardTimeUpLineIsSettled(t *testing.T) {
	r := newSettleRig(t)
	r.fixes.handOver(shopPR)
	w := r.queueFix(shopPR, headA)
	r.fixTick()
	w, run := r.turnOf(w.ID)
	r.tellFails(errStillWorks)
	r.clock.Add(time.Hour)
	r.tick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkFixing {
		t.Fatalf("the loop is %s after a line that did not arrive, want fixing", got)
	}
	if evs := r.eventsWith("fix.time_up", "it could not be asked for its report (herdr agent.prompt: agent_not_ready"); len(evs) != 1 {
		t.Fatalf("fix.time_up %+v", r.events(0, "fix.time_up"))
	}
	r.clock.Add(2 * time.Minute)
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("fix.failed %+v, want the finished turn settled", evs)
	}
	if tn, _, _ := r.e.readTurn(r.work(w.ID)); tn.Outcome != settledPushed {
		t.Fatalf("the turn is %q (%s), want pushed", tn.Outcome, tn.Why)
	}
}

// A time-up line that did not arrive goes once more after the grace: one that
// arrives then gives the fixer the usual grace from it, and a turn that
// neither line reached fails after both waits, with why.
func TestAnUnheardTimeUpLineIsAskedOnceMore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		again error
		tells int
		why   string
	}{
		{"the second arrives", nil, 2, "wrote no report in 5 minutes more"},
		{"neither arrives", errStillWorks, 2, "could not be asked for its report twice, and did not end its turn in 10 minutes more: herdr agent.prompt: agent_not_ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, fixes := fixHarness(t)
			w, _ := h.fixerAtWork(fixes, shopPR)
			h.tellFails(errStillWorks)
			h.clock.Add(time.Hour)
			h.tick()
			h.clock.Add(pipeline.TimeUpGrace - time.Second)
			h.tick()
			if n := len(h.rt.fixer.tells); n != 1 {
				t.Fatalf("%d lines within the grace, want one", n)
			}
			h.tellFails(tc.again)
			h.clock.Add(time.Second)
			h.tick()
			h.clock.Add(pipeline.TimeUpGrace - time.Second)
			h.tick()
			if got := h.work(w.ID).Phase; got != registry.PRWorkFixing {
				t.Fatalf("the loop is %s within the second grace, want fixing", got)
			}
			h.clock.Add(time.Second)
			h.tick()
			if evs := h.eventsWith("fix.failed", tc.why); len(evs) != 1 || len(h.rt.fixer.tells) != tc.tells {
				t.Fatalf("fix.failed %+v after %d lines, want %q after %d", h.events(0, "fix.failed"), len(h.rt.fixer.tells), tc.why, tc.tells)
			}
		})
	}
}

// A turn that merges the base has two minutes more per conflicting file, at
// most its timeout again; one with no conflict has its timeout.
func TestAMergeOfTheBaseHasMoreTimeForEachConflictingFile(t *testing.T) {
	for _, tc := range []struct {
		files int
		want  time.Duration
	}{{0, time.Hour}, {13, time.Hour + 26*time.Minute}, {500, 2 * time.Hour}} {
		t.Run(fmt.Sprint(tc.files), func(t *testing.T) {
			r := newParentRig(t)
			var paths []string
			for i := range tc.files {
				paths = append(paths, fmt.Sprintf("app/%d.rb", i))
			}
			r.git.set(func(g *fakeMergeGit) { g.conflicts = paths })
			w := r.start()
			if tn, _, _ := r.e.readTurn(w); tn.Run == "" || tn.Timeout != tc.want {
				t.Fatalf("the turn %q has %s, want %s", tn.Run, tn.Timeout, tc.want)
			}
		})
	}
}

// lateMerge is a held conflict rig whose first loop's fixer ran past its time
// and then left kept, a commit on no remote, in the main clone; the next loop
// is queued at next.
func lateMerge(t *testing.T, chain []gitx.CommitIdentity, kept, next string) (*localFixRig, *fakeMergeGit, registry.PRWork) {
	t.Helper()
	r, git := heldConflict(t)
	r.copies.fix.onMove = func(head string) {
		r.settleRig.mu.Lock()
		defer r.settleRig.mu.Unlock()
		r.head = head
	}
	git.set(func(g *fakeMergeGit) { g.chain, g.remerge = chain, map[string]string{fixerMerge: remergeOfFixer} })
	run := heldStart(r)
	w := r.shopWork()
	r.settleRig.mu.Lock()
	r.head = headA // the fixer had committed nothing when its time ran out
	r.settleRig.mu.Unlock()
	r.clock.Add(time.Hour + fixConflictTime)
	r.tick()
	r.clock.Add(pipeline.TimeUpGrace)
	r.tick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
		t.Fatalf("the timed-out loop is %s, want held", got)
	}
	r.copies.mu.Lock()
	r.copies.fix.claimed.Head = next
	r.copies.fix.kept = []fixwork.KeptCommit{{Ref: "refs/magnum/factory-kept/7/" + kept, SHA: kept, Commits: 1, Merge: true, Clone: "/clones/shop",
		At: r.clock.Now().UTC()}}
	r.copies.mu.Unlock()
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.tick()
	if k := r.work(w.ID).Ledger.Kept; len(k) != 1 {
		t.Fatalf("the ledger keeps %+v, want the fixer's commit", k)
	}
	return r, git, w
}

// loopAfter queues the next loop of the shop PR at head and runs it to its
// fixer's turn, whose run it returns.
func (r *localFixRig) loopAfter(w registry.PRWork, head string) string {
	r.t.Helper()
	was := len(r.rt.fixerStarts())
	r.queueFix(shopPR, head)
	for range 8 {
		r.fixTick()
		if len(r.rt.fixerStarts()) > was {
			break
		}
	}
	if len(r.rt.fixerStarts()) != was+1 {
		r.t.Fatalf("no next turn went out; fix.waits %+v, fix.failed %+v", r.events(0, "fix.waits"), r.events(0, "fix.failed"))
	}
	_, run := r.turnOf(w.ID)
	return run
}

// mergeOf is the chain of one merge of headA and tip.
func mergeOf(tip string) []gitx.CommitIdentity {
	return []gitx.CommitIdentity{{SHA: fixerMerge, Parents: []string{headA, tip}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail}}
}

// The merge a fixer finished after its loop had given up is not made again:
// the next loop's checkout moves to the kept commit, its prompt names it with
// the conflict, and its turn has the role's own time. The cycle still fixes
// the PR's head on GitHub, so the local round reads the merge with its
// remerge diff as the fixer's own, and the push turn comes after it.
func TestTheNextLoopTakesUpTheMergeAnEarlierTurnLeft(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	run := r.loopAfter(w, headA)
	if moves := r.copies.fixMoves(); !slices.Equal(moves, []string{headA, fixerMerge}) {
		t.Fatalf("the checkout moved to %v, want the head and then the kept merge once", moves)
	}
	starts := r.rt.fixerStarts()
	in := starts[len(starts)-1].Input
	if in.KeptMerge != fixerMerge || in.KeptTip != parentTipSHA || in.ConflictSHA != parentTipSHA || !in.HoldPush {
		t.Fatalf("the prompt keeps %q of %q, conflict %q, held %v; want the kept merge of the tip, its push held", in.KeptMerge, in.KeptTip,
			in.ConflictSHA, in.HoldPush)
	}
	if tn, _, _ := r.e.readTurn(r.work(w.ID)); tn.HeadBefore != headA || tn.Timeout != time.Hour {
		t.Fatalf("the turn fixes %s with %s, want the PR's head with 1h", tn.HeadBefore, tn.Timeout)
	}
	if evs := r.eventsWith("fix.kept_taken", "the merge of master at c0c0c0c that an earlier turn made and did not push"); len(evs) != 1 {
		t.Fatalf("fix.kept_taken %+v", r.events(0, "fix.kept_taken"))
	}
	r.heldTurn(run, fixerMerge)
	calls := r.review.calls()
	if len(calls) != 1 || calls[0].HeadSHA != fixerMerge || calls[0].BaseSHA != headA || calls[0].RemergeDiff != remergeOfFixer ||
		!calls[0].Remerge || len(calls[0].Roles) != 1 {
		t.Fatalf("local rounds %+v, want one of the kept merge, its judge alone on the remerge diff", calls)
	}
	for range 3 {
		r.fixTick()
	}
	if c := r.continues(); len(c) != 1 {
		t.Fatalf("the fixer's later turns %q, want the push turn after the clean round", c)
	}
}

// A merge of an earlier tip of the base is taken up too, and the prompt names
// both tips; a commit that merges no tip of the base, and one whose PR moved
// on since, are not: the fixer starts at the PR's head and merges itself.
func TestOnlyAKeptMergeOfTheBaseAtThePRsHeadIsTakenUp(t *testing.T) {
	const older = "0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0"
	for _, tc := range []struct {
		name  string
		chain []gitx.CommitIdentity
		next  string
		older bool // older is an ancestor of the base's tip
		tip   string
	}{
		{"an earlier tip", mergeOf(older), headA, true, older},
		{"a commit of another branch", mergeOf(older), headA, false, ""},
		{"no merge", []gitx.CommitIdentity{{SHA: fixerMerge, Parents: []string{headA}}}, headA, true, ""},
		{"a head that moved on", mergeOf(parentTipSHA), headC, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, git, w := lateMerge(t, tc.chain, fixerMerge, tc.next)
			git.set(func(g *fakeMergeGit) { g.ancestors = map[string]bool{older + ".." + parentTipSHA: tc.older} })
			if tc.next != headA { // magnum reviewed the PR's new head
				r.setPRHead(tc.next, nil)
				r.magnumReviews(tc.next, [4]int{0, 1, 1, 0})
			}
			r.loopAfter(w, tc.next)
			starts := r.rt.fixerStarts()
			in := starts[len(starts)-1].Input
			if in.KeptTip != tc.tip || (in.KeptMerge != "") != (tc.tip != "") || in.ConflictSHA != parentTipSHA {
				t.Fatalf("the prompt keeps %q of %q, want the tip %q", in.KeptMerge, in.KeptTip, tc.tip)
			}
			if moves := r.copies.fixMoves(); slices.Contains(moves, fixerMerge) != (tc.tip != "") {
				t.Fatalf("the checkout moved to %v", moves)
			}
		})
	}
}

// A checkout that cannot move to the kept merge goes back to the PR's head
// and the fixer merges the base itself; the loop does not fail for it.
func TestAKeptMergeTheCheckoutCannotMoveToIsLeft(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	r.copies.mu.Lock()
	r.copies.fix.moveErr, r.copies.fix.moveErrAt = errors.New("reset_db failed"), fixerMerge
	r.copies.mu.Unlock()
	r.loopAfter(w, headA)
	if moves := r.copies.fixMoves(); !slices.Equal(moves, []string{headA, fixerMerge, headA}) {
		t.Fatalf("the checkout moved to %v, want the merge and then back to the head", moves)
	}
	starts := r.rt.fixerStarts()
	if in := starts[len(starts)-1].Input; in.KeptMerge != "" || in.ConflictSHA != parentTipSHA {
		t.Fatalf("the prompt keeps %q (conflict %q), want the fixer's own merge", in.KeptMerge, in.ConflictSHA)
	}
	if evs := r.eventsWith("fix.kept_left", "reset_db failed"); len(evs) != 1 {
		t.Fatalf("fix.kept_left %+v", r.events(0, "fix.kept_left"))
	}
}

// A restart between the step and the turn's start claims the checkout at the
// PR's head again: the step moves it to the kept merge a second time, so the
// prompt never names a merge that is not checked out.
func TestARestartBeforeTheTurnMovesToTheKeptMergeAgain(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	r.rt.mu.Lock()
	r.rt.fixer.startErr = runtime.ErrDraining
	r.rt.mu.Unlock()
	r.queueFix(shopPR, headA)
	for range 6 {
		r.fixTick()
	}
	if moves := r.copies.fixMoves(); len(moves) != 2 {
		t.Fatalf("the checkout moved to %v before the start, want the kept merge", moves)
	}
	r.settleRig.mu.Lock()
	r.head = headA // the new daemon's claim switched the checkout back
	r.settleRig.mu.Unlock()
	r.rt.mu.Lock()
	r.rt.fixer.startErr = nil
	r.rt.mu.Unlock()
	was := len(r.rt.fixerStarts())
	for range 6 {
		r.fixTick()
	}
	if n := len(r.rt.fixerStarts()); n <= was {
		t.Fatalf("no turn went out; fix.waits %+v", r.events(0, "fix.waits"))
	}
	if moves := r.copies.fixMoves(); !slices.Equal(moves, []string{headA, fixerMerge, headA, fixerMerge}) {
		t.Fatalf("the checkout moved to %v, want the kept merge again", moves)
	}
	if tn, _, _ := r.e.readTurn(r.work(w.ID)); tn.Run == "" || strings.TrimSpace(tn.HeadBefore) != headA {
		t.Fatalf("the turn %+v", tn)
	}
}

// Only the merge is taken up: the commits a failed turn made on top of it are
// left, since the prompt, the check and the review name the merge.
func TestTheCommitsOnAKeptMergeAreLeft(t *testing.T) {
	chain := append([]gitx.CommitIdentity{{SHA: fixerFix, Parents: []string{fixerMerge}}}, mergeOf(parentTipSHA)...)
	r, _, w := lateMerge(t, chain, fixerFix, headA)
	r.loopAfter(w, headA)
	starts := r.rt.fixerStarts()
	if moves, in := r.copies.fixMoves(), starts[len(starts)-1].Input; !slices.Equal(moves, []string{headA, fixerMerge}) || in.KeptMerge != fixerMerge {
		t.Fatalf("the checkout moved to %v and the prompt keeps %q, want the merge under the fix", moves, in.KeptMerge)
	}
}

// A kept merge that answers a review of P3 findings alone, in few lines, runs
// its local round too: the small fix's skip is for a turn's own work.
func TestAKeptMergeNeverSkipsItsLocalRound(t *testing.T) {
	r, git, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	p3Review(r)
	git.set(func(g *fakeMergeGit) {
		g.lines = map[string][]gitx.FileLines{fixerMerge + ".." + fixerMerge: {{Path: "app/models/offer.rb", Status: 'M', Added: []string{"b"}}}}
	})
	run := r.loopAfter(w, headA)
	r.heldTurn(run, fixerMerge)
	if n := len(r.review.calls()); n != 1 {
		t.Fatalf("%d local rounds of a kept merge, want one; skipped %+v", n, r.events(0, "fix.local_skipped"))
	}
}

// After a kept merge of an older tip and the fixer's merge of the tip of now
// on it, the round reads what both merges resolved.
func TestARoundReadsBothMergesOfAnOlderKeptTip(t *testing.T) {
	const older = "0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0"
	r, git, w := lateMerge(t, mergeOf(older), fixerMerge, headA)
	git.set(func(g *fakeMergeGit) {
		g.ancestors = map[string]bool{older + ".." + parentTipSHA: true}
		g.chains = map[string][]gitx.CommitIdentity{headA + ".." + fixerFix: append([]gitx.CommitIdentity{
			{SHA: fixerFix, Parents: []string{fixerMerge, parentTipSHA}}}, mergeOf(older)...)}
		g.remerge[fixerFix] = "diff --git a/app/models/offer.rb b/app/models/offer.rb\n+    second\n"
	})
	run := r.loopAfter(w, headA)
	r.heldTurn(run, fixerFix)
	calls := r.review.calls()
	if len(calls) != 1 || calls[0].BaseSHA != headA || !calls[0].Remerge || !strings.HasPrefix(calls[0].RemergeDiff, remergeOfFixer) ||
		!strings.Contains(calls[0].RemergeDiff, "+    second") {
		t.Fatalf("local rounds %+v, want one with the remerge diffs of both merges; fix.local_full %+v", calls, r.events(0, "fix.local_full"))
	}
}

// A loop you stopped leaves its commits to you, and a fix of staging QA's bugs
// alone is no place for them: neither next loop takes the merge up.
func TestAStoppedLoopAndAQAFixTakeUpNoKeptMerge(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	if late := r.e.lateOf(r.work(w.ID)); late == nil || late.Head != headA {
		t.Fatalf("the failed loop keeps %+v, want its head", late)
	}
	w = r.work(w.ID)
	l := r.e.loopOf(w)
	l.Late = r.e.lateOf(w)
	fc := FixCheckout{Head: headA}
	if got := r.e.lateKept(r.ctx, w, l, fc); len(got) != 1 || got[0].SHA != fixerMerge {
		t.Fatalf("a fix of the review may take %v, want the merge", got)
	}
	qa := l
	qa.QAHead = headA
	if got := r.e.lateKept(r.ctx, w, qa, fc); got != nil {
		t.Fatalf("a QA fix may take %v, want none", got)
	}
	l.Ended = "stopped"
	if err := r.e.writeLoop(w, l); err != nil {
		t.Fatal(err)
	}
	if late := r.e.lateOf(w); late != nil {
		t.Fatalf("a stopped loop keeps %+v, want nothing", late)
	}
}

// A move to the kept merge that something holds waits and is tried again: the
// loop neither fails nor gives the merge up.
func TestAHeldMoveToAKeptMergeWaits(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	r.copies.mu.Lock()
	r.copies.fix.moveErr = fmt.Errorf("%w: you are in it", ErrPaneInCopy)
	r.copies.mu.Unlock()
	r.queueFix(shopPR, headA)
	for range 6 {
		r.fixTick()
	}
	if got := r.work(w.ID).Phase; got != registry.PRWorkFixing {
		t.Fatalf("the loop is %s while a pane holds the checkout, want fixing", got)
	}
	if evs := r.eventsWith("fix.waits", "to the merge an earlier turn left waits: a pane runs in it"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v", r.events(0, "fix.waits"))
	}
	r.copies.mu.Lock()
	r.copies.fix.moveErr, r.copies.fix.claimed.Head = nil, headA
	r.copies.mu.Unlock()
	was := len(r.rt.fixerStarts())
	r.clock.Add(10 * time.Minute)
	for range 8 {
		r.fixTick()
	}
	starts := r.rt.fixerStarts()
	if len(starts) != was+1 || starts[was].Input.KeptMerge != fixerMerge {
		t.Fatalf("%d turns after the pane left, want one from the kept merge", len(starts)-was)
	}
}

// A line that may have arrived is never typed twice: the turn has the usual
// grace from it.
func TestATimeUpLineThatMayHaveArrivedIsNotSentAgain(t *testing.T) {
	h, fixes := fixHarness(t)
	h.fixerAtWork(fixes, shopPR)
	h.tellFails(errors.New("the send was not acknowledged"))
	h.clock.Add(time.Hour)
	h.tick()
	h.clock.Add(pipeline.TimeUpGrace)
	h.tick()
	if n := len(h.rt.fixer.tells); n != 1 {
		t.Fatalf("%d lines, want one", n)
	}
	if evs := h.eventsWith("fix.failed", "wrote no report in 5 minutes more"); len(evs) != 1 {
		t.Fatalf("fix.failed %+v", h.events(0, "fix.failed"))
	}
}

// A merge by another identity than the fixer's own is left: the push takes
// the fixer's commits alone, and nobody may amend the merge.
func TestAKeptMergeOfAnotherIdentityIsLeft(t *testing.T) {
	chain := mergeOf(parentTipSHA)
	chain[0].CommitterEmail = "9+old-app[bot]@users.noreply.github.com"
	r, _, w := lateMerge(t, chain, fixerMerge, headA)
	r.loopAfter(w, headA)
	starts := r.rt.fixerStarts()
	if in := starts[len(starts)-1].Input; in.KeptMerge != "" || in.ConflictSHA != parentTipSHA {
		t.Fatalf("the prompt keeps %q (conflict %q), want the fixer's own merge", in.KeptMerge, in.ConflictSHA)
	}
}

// Your stop of the held loop is on record before the loop goes idle: with no
// record of it, the stop fails, and no later loop takes the merge up.
func TestAStopOfAFailedLoopIsRecordedBeforeItEnds(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	w = r.work(w.ID)
	if _, err := r.e.cutLoop(r.ctx, w, loopCut{ended: "stopped", why: "you stopped it"}); err != nil {
		t.Fatal(err)
	}
	if late := r.e.lateOf(r.work(w.ID)); late != nil {
		t.Fatalf("a stopped loop keeps %+v, want nothing", late)
	}
}

// A loop that went back in line before its fixer started keeps what the loop
// before it left.
func TestALoopBackInLineKeepsTheLateWork(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	w = r.work(w.ID)
	want := r.e.lateOf(w)
	for range 2 { // a start, then its start again
		if err := r.e.beginLoop(w, "you", nil); err != nil {
			t.Fatal(err)
		}
		if l := r.e.loopOf(w); l.Late == nil || *l.Late != *want {
			t.Fatalf("the loop keeps %+v, want %+v", l.Late, want)
		}
	}
}

// A move back that waits is what the next try finishes: the merge the
// checkout could not move to is not tried again.
func TestAHeldMoveBackDoesNotTryTheMergeAgain(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	r.copies.mu.Lock()
	r.copies.fix.moveErr, r.copies.fix.moveErrAt = errors.New("reset_db failed"), fixerMerge
	r.copies.mu.Unlock()
	r.e.claimMu.Lock()
	r.e.keptLeft[fixerMerge] = true
	r.e.claimMu.Unlock()
	r.loopAfter(w, headA)
	if moves := r.copies.fixMoves(); slices.Contains(moves, fixerMerge) {
		t.Fatalf("the checkout moved to %v, want no second try of the merge", moves)
	}
}

// The ask is on record before the line goes out: a daemon that stops right
// after the send types it no second time.
func TestATimeUpLineIsRecordedBeforeItIsSent(t *testing.T) {
	h, fixes := fixHarness(t)
	w, _ := h.fixerAtWork(fixes, shopPR)
	var sent []fixerTurn
	h.rt.mu.Lock()
	h.rt.fixer.onTell = func() {
		tn, _, err := h.e.readTurn(w)
		if err != nil {
			t.Error(err)
		}
		sent = append(sent, tn)
	}
	h.rt.mu.Unlock()
	h.clock.Add(time.Hour)
	h.tick()
	if len(sent) != 1 || sent[0].TimeUp.IsZero() {
		t.Fatalf("the record at the send: %+v, want its time-up", sent)
	}
}

// A push turn has its own time: the grace of a report the turn before it
// rewrote is that turn's.
func TestAPushTurnDropsTheRepairOfTheTurnBefore(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	run := r.loopAfter(w, headA)
	tn, _, err := r.e.readTurn(r.work(w.ID))
	if err != nil {
		t.Fatal(err)
	}
	tn.Repair = r.clock.Now()
	if err := r.e.writeTurn(r.work(w.ID), tn); err != nil {
		t.Fatal(err)
	}
	r.heldTurn(run, fixerMerge)
	for range 3 {
		r.fixTick()
	}
	if tn, _, _ := r.e.readTurn(r.work(w.ID)); len(r.continues()) != 1 || !tn.Repair.IsZero() {
		t.Fatalf("%d later turns, the repair at %s; want the push turn with none", len(r.continues()), tn.Repair)
	}
}

// A kept commit whose ref you deleted, and a merge whose resolution git
// cannot show a reviewer, are left: the fixer merges the base itself.
func TestAKeptMergeYouDeletedOrNobodyCanReadIsLeft(t *testing.T) {
	for name, set := range map[string]func(g *fakeMergeGit){
		"deleted": func(g *fakeMergeGit) { g.keptGone = true },
		"no diff": func(g *fakeMergeGit) { g.diffErr = errors.New("the output is past 8 MiB") },
	} {
		t.Run(name, func(t *testing.T) {
			r, git, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
			git.set(set)
			r.loopAfter(w, headA)
			starts := r.rt.fixerStarts()
			if in := starts[len(starts)-1].Input; in.KeptMerge != "" || in.ConflictSHA != parentTipSHA {
				t.Fatalf("the prompt keeps %q (conflict %q), want the fixer's own merge", in.KeptMerge, in.ConflictSHA)
			}
		})
	}
}

// A round that reviews from the cycle's base, since the fixer gave up the
// merge of the newer tip, still reads what the kept merge under it resolved;
// one that cannot read that ends the loop with nothing pushed.
func TestAWholeRoundOnAKeptMergeReadsItsResolution(t *testing.T) {
	const older = "0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0"
	for _, unread := range []bool{false, true} {
		t.Run(fmt.Sprint("unread ", unread), func(t *testing.T) {
			r, git, w := lateMerge(t, mergeOf(older), fixerMerge, headA)
			git.set(func(g *fakeMergeGit) {
				g.ancestors = map[string]bool{older + ".." + parentTipSHA: true, fixerMerge + ".." + fixerFix: true}
				g.chains = map[string][]gitx.CommitIdentity{headA + ".." + fixerFix: append([]gitx.CommitIdentity{
					{SHA: fixerFix, Parents: []string{fixerMerge}}}, mergeOf(older)...)}
			})
			run := r.loopAfter(w, headA)
			if unread {
				git.set(func(g *fakeMergeGit) { g.diffErr = errors.New("the output is past 8 MiB") })
			}
			r.heldTurn(run, fixerFix)
			calls := r.review.calls()
			if unread {
				if len(calls) != 0 || len(r.continues()) != 0 || r.work(w.ID).Phase != registry.PRWorkHeld {
					t.Fatalf("%d rounds, %d later turns, %s; want the loop held for you", len(calls), len(r.continues()), r.work(w.ID).Phase)
				}
				return
			}
			if len(calls) != 1 || calls[0].BaseSHA != headA || calls[0].Remerge || calls[0].RemergeDiff != remergeOfFixer {
				t.Fatalf("local rounds %+v, want one from the PR's head with the kept merge's remerge diff", calls)
			}
		})
	}
}

// A fixer that finishes while the next loop is already in line leaves its
// merge in the checkout that loop goes on with: the move back to the head is
// what keeps it, and the step takes it up at once.
func TestAMergeKeptByTheMoveBackIsTakenUp(t *testing.T) {
	r, git, w := lateMerge(t, mergeOf(parentTipSHA), fixerFix, headA)
	git.set(func(g *fakeMergeGit) {
		g.chains = map[string][]gitx.CommitIdentity{headA + ".." + fixerFix: {{SHA: fixerFix, Parents: []string{headA}}}}
	})
	r.queueFix(shopPR, headA)
	r.copies.mu.Lock()
	r.copies.fix.moveKept = []fixwork.KeptCommit{{Ref: "refs/magnum/factory-kept/7/" + fixerMerge, SHA: fixerMerge, Commits: 1, Merge: true,
		Clone: "/clones/shop", At: r.clock.Now().UTC()}}
	r.copies.mu.Unlock()
	was := len(r.rt.fixerStarts())
	for range 8 {
		r.fixTick()
	}
	starts := r.rt.fixerStarts()
	if len(starts) != was+1 || starts[was].Input.KeptMerge != fixerMerge {
		t.Fatalf("%d turns, want one from the merge that the move back kept; moves %v", len(starts)-was, r.copies.fixMoves())
	}
	if got := r.work(w.ID).Phase; got != registry.PRWorkFixing {
		t.Fatalf("the loop is %s", got)
	}
}

// Your stop of a loop that went back in line takes its claim on the kept
// merge away too.
func TestAStopOfALoopBackInLineLeavesTheMerge(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	if err := r.e.beginLoop(r.work(w.ID), "you", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.e.reg.UpdatePRWork(r.ctx, w.ID, []string{registry.PRWorkHeld}, registry.PRWorkQueued, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.cutLoop(r.ctx, r.work(w.ID), loopCut{ended: "stopped", why: "you stopped it"}); err != nil {
		t.Fatal(err)
	}
	if late := r.e.lateOf(r.work(w.ID)); late != nil {
		t.Fatalf("the stopped loop keeps %+v, want nothing", late)
	}
}

// A kept merge of an older tip is left when the base changed a workflow
// since: `magnum push` hands over such a change as one lone merge only.
func TestAnOlderKeptMergeIsLeftWhenAWorkflowChangedSince(t *testing.T) {
	const older = "0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0"
	r, git, w := lateMerge(t, mergeOf(older), fixerMerge, headA)
	git.set(func(g *fakeMergeGit) {
		g.ancestors, g.workflows = map[string]bool{older + ".." + parentTipSHA: true}, []string{".github/workflows/ci.yml"}
	})
	r.loopAfter(w, headA)
	starts := r.rt.fixerStarts()
	if in := starts[len(starts)-1].Input; in.KeptMerge != "" {
		t.Fatalf("the prompt keeps %q, want the fixer's own merge", in.KeptMerge)
	}
}

// A fixer that says a conflict needs you while its checkout still holds the
// kept merge (it could not drop it) sends nothing out: the loop is held.
func TestAKeptMergeTheFixerRefusesIsNotPushed(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	r.loopAfter(w, headA)
	lc := cycleLocal{Kept: fixerMerge}
	for _, tc := range []struct {
		needs string
		want  bool
	}{{"conflict: app/models/offer.rb: which cap wins", true}, {"12 P2 app/models/offer.rb:3: why", false}} {
		if got := r.e.keptRefused(r.ctx, "", lc, fixwork.FixReport{NeedsYou: []string{tc.needs}}, fixerMerge); got != tc.want {
			t.Errorf("%q: refused %v, want %v", tc.needs, got, tc.want)
		}
	}
}

// Your stop of a retry that never began counts too: the failed turn's merge
// is yours from then on.
func TestAStopOfAQueuedRetryLeavesTheMerge(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	r.queueFix(shopPR, headA)
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued {
		t.Fatalf("precondition: %s", got.Phase)
	}
	if _, err := r.e.cutLoop(r.ctx, r.work(w.ID), loopCut{ended: "stopped", why: "you stopped it"}); err != nil {
		t.Fatal(err)
	}
	if late := r.e.lateOf(r.work(w.ID)); late != nil {
		t.Fatalf("the stopped retry keeps %+v, want nothing", late)
	}
}

// The fixer's merge of the tip of now on an older kept merge, whose
// resolution git cannot show, goes to no round and is not pushed.
func TestAnUnreadableMergeOnAKeptOneIsNotPushed(t *testing.T) {
	const older = "0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0"
	r, git, w := lateMerge(t, mergeOf(older), fixerMerge, headA)
	git.set(func(g *fakeMergeGit) {
		g.ancestors = map[string]bool{older + ".." + parentTipSHA: true, parentTipSHA + ".." + fixerFix: true, fixerMerge + ".." + fixerFix: true}
		g.chains = map[string][]gitx.CommitIdentity{headA + ".." + fixerFix: append([]gitx.CommitIdentity{
			{SHA: fixerFix, Parents: []string{fixerMerge, parentTipSHA}}}, mergeOf(older)...)}
		g.remerge[fixerFix] = "diff --git a/app/models/offer.rb b/app/models/offer.rb\n+    second\n"
	})
	run := r.loopAfter(w, headA)
	git.set(func(g *fakeMergeGit) { g.diffErr = errors.New("the output is past 8 MiB") })
	r.heldTurn(run, fixerFix)
	if n := len(r.review.calls()); n != 0 || len(r.continues()) != 0 || r.work(w.ID).Phase != registry.PRWorkHeld {
		t.Fatalf("%d rounds, %d later turns, %s; want the loop held for you", n, len(r.continues()), r.work(w.ID).Phase)
	}
}

// A loop you stopped at a kept merge, whose checkout stayed, leaves nothing to
// the next loop but its place: that one goes back to the head it fixes.
func TestALoopAfterAStopAtAKeptMergeStartsAtTheHead(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	if _, err := r.e.cutLoop(r.ctx, r.work(w.ID), loopCut{ended: "stopped", why: "you stopped it"}); err != nil {
		t.Fatal(err)
	}
	r.settleRig.mu.Lock()
	r.head = fixerMerge // where the stopped loop had moved it
	r.settleRig.mu.Unlock()
	r.loopAfter(w, headA)
	starts := r.rt.fixerStarts()
	if in := starts[len(starts)-1].Input; in.KeptMerge != "" || !slices.Equal(r.copies.fixMoves(), []string{headA}) {
		t.Fatalf("the prompt keeps %q after the moves %v, want the fixer's own merge at the head", in.KeptMerge, r.copies.fixMoves())
	}
}

// A loop that started from a kept merge and ended needing you may leave its
// checkout there too: every loop after it first goes back to the head.
func TestEveryLoopAfterAKeptMergeStartsAtTheHead(t *testing.T) {
	r, _, w := lateMerge(t, mergeOf(parentTipSHA), fixerMerge, headA)
	r.loopAfter(w, headA)
	for i := range 2 {
		w = r.work(w.ID)
		l := r.e.loopOf(w)
		l.Ended, l.Unstarted = causeNeedsYou, false
		if err := r.e.writeLoop(w, l); err != nil {
			t.Fatal(err)
		}
		if err := r.e.beginLoop(w, "you", nil); err != nil {
			t.Fatal(err)
		}
		if l := r.e.loopOf(w); !l.Stray || l.Late != nil {
			t.Fatalf("loop %d after the kept merge: stray %v, late %+v; want its first step at the head and no merge taken up", i+1, l.Stray, l.Late)
		}
	}
}
