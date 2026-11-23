package factory

import (
	"errors"
	"log/slog"
	"path/filepath"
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
	reviewed := *l.Stands // magnum reviews the merge after your stop, which held autofix off it (fix_autofix_holds.go)
	reviewed.At = r.clock.Now().Add(time.Minute)
	l.Stands = &reviewed
	r.fixes.looks[shopPR] = l
	r.fixes.mu.Unlock()
	r.clock.Add(3 * time.Minute) // past the settle, within hands_off_after_push
	r.e.lookOpen(r.ctx)          // the merge's head: its base's fetch off the loop
	r.e.waitBackground()
	r.e.lookOpen(r.ctx)
	if heads := look.ledger().FixerHeads; !slices.Contains(heads, parentMerge) {
		t.Errorf("fixer heads = %v, want the daemon's merge %s", heads, parentMerge[:7])
	}
	if evs := r.eventsWith("autofix.open", "autofix starts a fix loop on 1 thread of a person"); len(evs) != 1 { // T4d.2's start
		v, _ := look.verdictOf(shopPR)
		t.Errorf("autofix.open %+v (verdict %s: %s), want the look's start on the colleague's thread", r.events(0, "autofix.open"), v.Verdict, v.Why)
	}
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
	r.cfg.Factory.Fix = config.FactoryFixOff // the look's first look tracks the PR's loops from here on, and starts none (T4d.2's start)
	r.e.lookOpen(r.ctx)
	r.cfg.Factory.Fix = config.FactoryFixOn
	r.cfg.Pipeline.Autofix = config.AutofixNever // while the merge runs, no look starts a loop on magnum's findings beside it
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
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.clock.Add(time.Minute)
	r.e.lookOpen(r.ctx) // the merge's head: its base's fetch off the loop
	r.e.waitBackground()
	r.e.lookOpen(r.ctx)
	l := look.ledger()
	if key := fixwork.ReviewKey("r-review"); !l.Handed[key].IsZero() || slices.Contains(l.Reviews, key) {
		t.Errorf("handed %v, reviews %v: the merge's cycle handed magnum's review, which its fixer never got", l.Handed, l.Reviews)
	}
	if evs := r.eventsWith("autofix.open", "autofix starts a fix loop on 1 review of magnum's"); len(evs) != 1 { // T4d.2's start
		v, _ := look.verdictOf(shopPR)
		t.Errorf("autofix.open %+v (verdict %s: %s), want the look's start on magnum's findings", r.events(0, "autofix.open"), v.Verdict, v.Why)
	}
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

// noCloneYet is the real copies' answer for a watched repository nobody has
// cloned yet (fixPlaceOf: a wait, which only a fix's claim ends by cloning
// it).
var noCloneYet = noCopy{what: "no clone of example/shop under /clones yet (a fix's claim clones it)",
	clone: &cloneTarget{watch: config.Watch{Owner: "example", CloneRoot: "/clones"}, path: "/clones/shop"}}

// Y1 of the merge's review: the merge keeps master's copySet.FixClone (both
// branches defined one). It is the main clone a PR's fix works from (here
// the clone magnum's review made under the watch's clone_root), and for a
// watched repository with no clone yet a wait (noCopy, ErrNoCopy), which the
// conflict ask names and the look reads as nothing to check; never "" with
// no error (T4d.1's answer), which made the ask look in no checkout.
func TestTheFixCloneOfARepositoryWithNoCloneYetIsAWait(t *testing.T) {
	r := newFixRig(t, 2, 0)
	r.addShop()
	if clone, err := r.c.FixClone(r.ctx, r.prWork("example/shop", 5)); err != nil || filepath.Base(clone) != "shop" {
		t.Errorf("FixClone of a cloned repository = %q, %v; want its clone", clone, err)
	}
	r.cfg.Watches = append(r.cfg.Watches, config.Watch{Owner: "example", Include: []string{"widget"}, CloneRoot: filepath.Join(r.root, "uncloned")})
	clone, err := r.c.FixClone(r.ctx, r.prWork("example/widget", 3))
	if !errors.Is(err, ErrNoCopy) || clone != "" || !strings.Contains(err.Error(), "a fix's claim clones it") {
		t.Errorf("FixClone of a repository with no clone yet = %q, %v; want the wait", clone, err)
	}
}

// Y1 of the merge's review: both branches defined Copies.FixClone, and the
// merge keeps master's (T4c.1's), which answers a watched repository with no
// clone yet as a wait (noCopy). The look reads that as nothing to check: no
// conflict item, not unknown for it, and no log line at each tick it is due;
// another error of FixClone is logged, and checks nothing either.
func TestTheLookAtARepositoryWithNoCloneYetChecksNothingAndLogsNothing(t *testing.T) {
	log := &syncBuffer{}
	r := newLookRig(t, func(d *Deps) { d.Log = slog.New(slog.NewTextHandler(log, nil)) })
	r.copies.mu.Lock()
	r.copies.fix.cloneErr = noCloneYet
	r.copies.mu.Unlock()
	for range 2 {
		r.tick()
		r.clock.Add(openConflictEvery) // the check is due again at the next look
	}
	if c := r.ledger().Conflict; c.At.IsZero() || c.Head != headA || c.Unchecked || len(c.Paths) > 0 {
		t.Errorf("conflict = %+v, want the head looked at with nothing to check", c)
	}
	r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
	if strings.Contains(log.String(), "no clone to check") {
		t.Errorf("the look logged a repository with no clone yet:\n%s", log.String())
	}
	r.copies.mu.Lock()
	r.copies.fix.cloneErr = errors.New("no [[watch]] covers example/shop")
	r.copies.mu.Unlock()
	r.tick()
	if !strings.Contains(log.String(), "no clone to check the PR's merge in") {
		t.Errorf("another error of FixClone is not logged:\n%s", log.String())
	}
	r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
}

// noCloneManual is the parent rig's shop PR as your own PR of a manual
// repository with no clone yet (the real copies' FixClone: noCloneYet), no
// review of magnum's at its head, no other reviewer waiting, and a head that
// conflicts with master once anything looks.
func noCloneManual(t *testing.T) *parentRig {
	t.Helper()
	r := newParentRig(t)
	r.manual(nil)
	r.git.set(func(g *fakeMergeGit) { g.conflicts = []string{"app/models/offer.rb"} })
	r.copies.mu.Lock()
	r.copies.fix.cloneErr = noCloneYet
	r.copies.mu.Unlock()
	return r
}

// The conflict-only ask on a repository with no clone yet (P3-3 of
// manualclone's review, MF5): `magnum fix` on your own PR of a manual
// repository whose only possible work is a conflict with its base starts
// the loop, as an ask below the GitHub floor does: nothing is fetched or
// looked at now, the answer says the fixer merges the base if the PR
// conflicts with it when the fix starts, because the fix's claim clones the
// repository, and once the claim ran (it clones) the step looks at the base
// in the checkout and the fixer's prompt merges it. Mutant: today's
// refusal ("its merge with master could not be checked: copy: no clone …
// (a fix's claim clones it)", where no claim ever comes).
func TestAConflictOnlyFixWithNoCloneYetStartsAndItsClaimClones(t *testing.T) {
	r := noCloneManual(t)
	r.copies.mu.Lock()
	r.copies.fix.cloning = cloningAt
	r.copies.mu.Unlock()
	const words = "the fixer merges master if the PR conflicts with it when the fix starts (no clone of example/shop yet: the fix's " +
		"claim clones it): magnum has not reviewed aaaaaaa: a manual repository, which magnum reviews only when you ask"
	if q := r.askFix(true); q.State != registry.RequestDone || !strings.Contains(q.Result, words) {
		t.Fatalf("the dry run: %s %q, want %q", q.State, q.Result, words)
	}
	q := r.askFix(false)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, words) || strings.Contains(q.Result, "budget") {
		t.Fatalf("magnum fix: %s %q, want %q", q.State, q.Result, words)
	}
	if f := r.git.fetched(); len(f) != 0 {
		t.Errorf("fetches = %v at the ask, want none without a clone", f)
	}
	r.untilTurn()
	if n := r.copies.fixClaims(); n != 1 {
		t.Fatalf("%d claims, want the loop's, which clones", n)
	}
	in := r.input()
	if in.ConflictBase != "master" || in.ConflictSHA != parentTipSHA || !slices.Equal(in.ConflictPaths, []string{"app/models/offer.rb"}) || !in.NoReview {
		t.Fatalf("the prompt merges %q at %q %v (no review %v), want the conflict the step found after the claim", in.ConflictBase,
			in.ConflictSHA, in.ConflictPaths, in.NoReview)
	}
}

// The look never starts a loop for a conflict alone on a repository with
// no clone (MC3, kept by P3-3): it clones nothing and checks nothing there,
// so on the same PR it records no conflict, starts no loop, claims nothing
// and fetches nothing, whatever the head's merge with its base would show;
// only your ask starts one. Mutant: the look takes the ask's clone branch
// too (its check of the base reads no clone as a conflict of the base
// alone, which its start, lookAlone, then starts a loop for).
func TestTheLookWithNoCloneYetStartsNoLoopForAConflictAlone(t *testing.T) {
	r := noCloneManual(t)
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	for range 3 {
		r.fixTick()
		r.clock.Add(openConflictEvery) // the check is due again at the next look
	}
	r.e.waitBackground()
	r.fixTick()
	if n := r.copies.fixClaims(); n != 0 {
		t.Fatalf("%d claims: the look started a loop on a repository with no clone", n)
	}
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Fatalf("%d fixer starts, want none", n)
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkIdle {
		t.Fatalf("the PR's work is %s, want idle", w.Phase)
	}
	if f := r.git.fetched(); len(f) != 0 {
		t.Errorf("fetches = %v, want none without a clone", f)
	}
}

// A merge of the parent asked alone on a repository with no clone yet
// (P3-3): no fix's claim comes to clone it, so the refusal names the way
// that makes the clone, magnum's review of the PR (`magnum review`, r on the
// board), never "(a fix's claim clones it)". Mutant: today's words.
func TestAParentMergeAskedWithNoCloneYetNamesMagnumsReview(t *testing.T) {
	r := merging(t)
	r.copies.mu.Lock()
	r.copies.fix.cloneErr = noCloneYet
	r.copies.mu.Unlock()
	const want = "example/shop#7: its merge with master could not be checked: no clone of example/shop under /clones yet: " +
		"`magnum review example/shop#7` (r on the board) makes one, then ask again"
	for _, dry := range []bool{true, false} {
		if q := r.askMerge(dry, nil); q.State != registry.RequestFailed || q.Result != want {
			t.Errorf("merge-parent (dry run %v): %s %q, want %q", dry, q.State, q.Result, want)
		}
	}
	if f := r.git.fetched(); len(f) != 0 {
		t.Errorf("fetches = %v, want none without a clone", f)
	}
}
