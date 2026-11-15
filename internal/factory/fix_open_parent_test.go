package factory

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// The seams of the factory's look (T4d.1) with its merge of the parent
// (T4c.1), from the merge of the two branches (DECISIONS "The merge of
// T4d.1 with T4c.1: one fetch of a PR's base, and the seams").

// lookOn is the look over the parent rig's shop PR: the watch under
// autofix "open", so every fix tick looks, and magnum's facts of the PR at
// headA (lookPR: reviewed clean there). The daemon's git (Deps.Git) is the
// settle's, whose HEAD is the rig's head, and the look's too: a fetch of
// a base lands, origin/<base> is lookBaseTip, every head is in the clone,
// and its merge with the base is clean.
func (r *parentRig) lookOn() *lookRig {
	r.t.Helper()
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	git := gitx.New(&execx.Fake{Rules: []execx.Rule{{Prefix: []string{"git"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		args := c.Args
		switch {
		case slices.Contains(args, "fetch"):
			return execx.Result{}, nil
		case slices.Contains(args, "merge-tree"):
			return execx.Result{Stdout: []byte(strings.Repeat("e", 40) + "\x00")}, nil
		case slices.Contains(args, "rev-parse") && strings.HasPrefix(args[len(args)-1], "refs/remotes/origin/"):
			return execx.Result{Stdout: []byte(lookBaseTip + "\n")}, nil
		case slices.Contains(args, "rev-parse"):
			r.mu.Lock()
			defer r.mu.Unlock()
			return execx.Result{Stdout: []byte(r.head + "\n")}, nil
		}
		return execx.Result{}, errors.New("the look runs no git " + strings.Join(args, " "))
	}}}})
	r.e.d.Git, r.deps.Git = git, git
	look := &lookRig{harness: r.harness, fixes: r.fixes, threads: r.threads}
	r.fixes.mu.Lock()
	r.fixes.looks[shopPR] = look.lookPR(shopPR, headA)
	r.fixes.mu.Unlock()
	return look
}

// withFindings makes magnum's facts of the shop PR show its review
// r-review standing at head with two findings open (a P1 and a P2), as a
// push that only merges the base keeps magnum's verdict.
func (r *lookRig) withFindings(head string) {
	r.t.Helper()
	l := r.lookPR(shopPR, head)
	l.Review.Counts, l.Review.Verdict, l.Review.Event = [4]int{0, 1, 1, 0}, store.VerdictBlocking, "REQUEST_CHANGES"
	sum := l.Review
	l.Stands = &sum
	r.fixes.mu.Lock()
	r.fixes.looks[shopPR] = l
	r.fixes.mu.Unlock()
}

// W1 with T4c.1's real merge, the ledger half of the engine's
// TestADaemonsMergeOfTheParentIsNoPushOfYours, which T4d.1's
// TestTheFixersPushIsNotYourPush stood in for with a seeded pushed head:
// after the daemon's merge of the parent on a loop's first cycle, the PR
// work's pushed heads hold the merge (mergedHead), the look's fixer heads
// take it from there, and once the loop ended the verdict has no "you
// pushed" wait, though magnum's poll saw the PR's head move to the merge
// minutes ago, within hands_off_after_push: a colleague's thread that came
// after the loop's start is work.
func TestTheDaemonsMergeOfTheParentIsNoPushOfYoursToTheLook(t *testing.T) {
	r := newParentRig(t)
	look := r.lookOn()
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	w := r.start()
	look.w = w
	r.wantParentMerged(headA, "/state/gh/fixer-app")
	if !slices.ContainsFunc(w.Pushed, func(p fixwork.CIPush) bool { return p.Head == parentMerge }) {
		t.Errorf("pushed heads %+v, want the daemon's merge (W1)", w.Pushed)
	}
	if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix --stop: %s %q", q.State, q.Result)
	}
	r.threads.set(7, look.colleagueThread(4322458360)) // after the fixer's start: never handed
	r.fixes.mu.Lock()
	l := look.lookPR(shopPR, parentMerge) // magnum's poll saw the merge a minute ago
	moved := r.clock.Now().Add(-time.Minute)
	l.PR.HeadChangedAt, l.PR.ActivityAt = moved, &moved
	r.fixes.looks[shopPR] = l
	r.fixes.mu.Unlock()
	r.clock.Add(3 * time.Minute) // past the settle, within hands_off_after_push
	r.e.lookOpen(r.ctx)          // the merge's head: its base's fetch off the loop
	r.e.waitBackground()
	r.e.lookOpen(r.ctx)
	if heads := look.ledger().FixerHeads; !slices.Contains(heads, parentMerge) {
		t.Errorf("fixer heads = %v, want the daemon's merge %s", heads, parentMerge[:7])
	}
	look.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 thread of a person")
}

// X1 of the merge's brief: a cycle of a merge of the parent by request
// (FixModeMerge) fixes no review of magnum's. Its fixer's prompt is the
// merge alone (MergeOnly: no review, no finding), though the loop's run
// still holds magnum's last posted review, so its cycle hands the look no
// review, as the engine's merge-mode jobs carry none (their fix.start has
// no review_run). After the loop's conflict cycle ends, the look's ledger
// has no handed review key and no new entry in Reviews, and magnum's
// findings open at the head are still work: the verdict starts a loop on
// them.
func TestAMergeOfTheParentByRequestHandsTheLookNoReview(t *testing.T) {
	r := merging(t)
	look := r.lookOn()
	look.withFindings(headA)
	r.git.set(func(g *fakeMergeGit) { g.conflicts = []string{"app/models/offer.rb"} })
	r.e.lookOpen(r.ctx) // the look's first look: it tracks the PR's loops from here on
	look.w = r.shopWork()
	if q := r.askMerge(false, nil); q.State != registry.RequestDone {
		t.Fatalf("magnum merge-parent --yes: %s %q", q.State, q.Result)
	}
	r.untilTurn()
	if in := r.input(); !in.MergeOnly || in.ReviewURL != "" {
		t.Fatalf("the merge's prompt = %+v, want the merge alone", in)
	}
	w := r.shopWork()
	_, run := r.turnOf(w.ID)
	rec, err := readCycles(r.e.cyclesPath(w))
	if err != nil || len(rec.Cycles) != 1 || rec.Cycles[0].Run != run || rec.Cycles[0].Review != "" {
		t.Errorf("the PR's cycles = %+v (%v), want the merge's cycle with no review", rec, err)
	}
	r.mu.Lock()
	r.head = fixerMerge
	r.mu.Unlock()
	r.report(run, []string{fixerMerge[:7]})
	r.setPRHead(fixerMerge, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	r.fixTick()
	if got := r.shopWork(); got.Phase != registry.PRWorkIdle {
		t.Fatalf("after the merge's push the work is %s, want idle", got.Phase)
	}
	look.withFindings(fixerMerge)
	r.clock.Add(time.Minute)
	r.e.lookOpen(r.ctx) // the merge's head: its base's fetch off the loop
	r.e.waitBackground()
	r.e.lookOpen(r.ctx)
	l := look.ledger()
	if key := fixwork.ReviewKey("r-review"); !l.Handed[key].IsZero() || slices.Contains(l.Reviews, key) {
		t.Errorf("handed %v, reviews %v: the merge's cycle handed magnum's review, which its fixer never got", l.Handed, l.Reviews)
	}
	look.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 review of magnum's")
}

// X1's other half: a fix for a conflict alone (ForMerge: magnum's review
// found nothing, and the PR conflicts with its base) keeps its review in
// the look's record of the cycle, as the engine's othersWaiting merge
// branch hands it. That review found nothing, so handing it changes no
// item; only a merge of the parent by request fixes no review.
func TestAFixForAConflictAloneKeepsItsReviewForTheLook(t *testing.T) {
	r := conflicting(t)
	if q := r.askFix(false); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	r.untilTurn()
	if in := r.input(); !in.NoFindings || in.ConflictSHA != parentTipSHA {
		t.Fatalf("the prompt = %+v, want the conflict alone", in)
	}
	w := r.shopWork()
	_, run := r.turnOf(w.ID)
	rec, err := readCycles(r.e.cyclesPath(w))
	if err != nil || len(rec.Cycles) != 1 || rec.Cycles[0].Run != run || rec.Cycles[0].Review != "r-rereview-aaaa" {
		t.Fatalf("the PR's cycles = %+v (%v), want the conflict's cycle with the review that found nothing", rec, err)
	}
}
