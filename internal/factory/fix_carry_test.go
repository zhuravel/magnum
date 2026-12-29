package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// The carry of a push someone else made to the PR while the factory held
// the fixer's commits (fix_carry.go): the factory merges the new head into
// the held commits and goes on.

const (
	theirHead   = "5858585858585858585858585858585858585858" // someone else's push
	theirHead2  = "5959595959595959595959595959595959595959"
	theirHead3  = "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
	carryMerge  = "6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d" // the factory's merge of theirHead into headB
	carryMerge2 = "6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e"
	fixerCarry  = "6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f" // the fixer's own merge of theirHead
	shopClone   = "/clones/shop"
)

// carryRig is a local fix rig with the merge of the parent and the carry's
// git wired (a fake whose base merges into the PR's head already, so the
// parent's step leaves the head as it is), the fix checkout's HEAD moving
// with each MoveFix, and the fixer's held commit headB on the PR's head
// headA: no held commit is on another head unless a test says so.
type carryRig struct {
	*localFixRig
	git *fakeMergeGit
}

func newCarryRig(t *testing.T, answers ...func(evalrun.LocalCase) evalrun.LocalResult) *carryRig {
	t.Helper()
	r := newLocalFixRig(t, answers...)
	git := newFakeMergeGit(r.gh, func() string {
		r.settleRig.mu.Lock()
		defer r.settleRig.mu.Unlock()
		return r.head
	})
	git.chains = map[string][]gitx.CommitIdentity{headA + ".." + headB: {{SHA: headB, Parents: []string{headA}}}}
	git.ancestors = map[string]bool{}
	for _, to := range []string{theirHead, theirHead2, theirHead3} {
		git.ancestors[headB+".."+to] = false
	}
	details, pushes := &fakeDetails{base: "master", tip: parentTipSHA}, &fakePushes{}
	r.e.d.MergeGit, r.e.d.Details, r.e.d.Pushes = git, details, pushes
	r.deps.MergeGit, r.deps.Details, r.deps.Pushes = git, details, pushes
	r.copies.fix.claimed.MainClone = shopClone
	r.copies.fix.onMove = func(head string) {
		r.settleRig.mu.Lock()
		defer r.settleRig.mu.Unlock()
		r.head = head
	}
	return &carryRig{localFixRig: r, git: git}
}

// start hands the shop PR over, queues its fix and runs the ticks until its
// fixer's held turn went out (the claim, the look at the parent off the
// loop); it returns the work and the turn's run.
func (r *carryRig) start() (registry.PRWork, string) {
	r.t.Helper()
	run := heldStart(r.localFixRig)
	w, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	return w, run
}

// heldTurn ends the fixer's held turn run with commit as the checkout's
// HEAD, as the local fix rig's does, and runs the lane once more: a carry
// runs off the loop, so its end, and what follows it, are later ticks'.
// The work the local fix rig's last tick started off the loop (a carry
// after its round) ends before that next pass: else a loaded machine's
// carry still ran at its first tick, and the round its end starts came at
// the pass's last tick, which nothing waits for (P3-4 of fixstart's
// review).
func (r *carryRig) heldTurn(run, commit string) {
	r.t.Helper()
	r.localFixRig.heldTurn(run, commit)
	r.e.waitBackground()
	r.fixTick()
}

// turn is PR work w's turn record.
func (r *carryRig) turn(w registry.PRWork) fixerTurn {
	r.t.Helper()
	t, ok, err := r.e.readTurn(r.work(w.ID))
	if err != nil || !ok {
		r.t.Fatalf("no turn record: %v, %v", ok, err)
	}
	return t
}

// checkoutHead is the fix checkout's HEAD as the rig's git answers it.
func (r *carryRig) checkoutHead() string {
	r.settleRig.mu.Lock()
	defer r.settleRig.mu.Unlock()
	return r.head
}

// samePatch makes the fixer's change on theirHead (theirHead..merge) the
// patch the local round reviewed (headA..headB).
func (r *carryRig) samePatch(merge string) {
	r.git.set(func(g *fakeMergeGit) {
		g.patchIDs = map[string]string{headA + ".." + headB: "p-fix", theirHead + ".." + merge: "p-fix"}
	})
}

// movesDuring is a round that ends as round does after GitHub's head of
// the PR moved to head (someone else's push while it ran).
func (r *carryRig) movesDuring(head string, round func(evalrun.LocalCase) evalrun.LocalResult) func(evalrun.LocalCase) evalrun.LocalResult {
	return func(c evalrun.LocalCase) evalrun.LocalResult {
		r.setPRHead(head, nil)
		return round(c)
	}
}

// The live shape (talkable#12230, 2026-11-18): someone else pushes to the
// PR during the fixer's held turn. The factory merges the new head into the
// held commits in a repository of its own (merge-tree and commit-tree, the
// held head first, by the fixer App's bot), fetched by the PR's number into
// the fix ref of the main clone, moves the checkout to the merge, and the
// loop goes on: the local round reviews the fixer's change on the new head
// (new head to merge), the push turn's prompt names the merge and the push
// line, and the push of the merge, which the fixer's report need not list,
// is confirmed. Mutants: the carry cut (today's failTurn), and
// confirmTurnPush unchanged.
func TestAPushBySomeoneElseDuringAHeldTurnIsMergedIntoTheHeldCommits(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("fix.failed %+v: the loop ended over someone else's push", evs)
	}
	commits, pushes := r.git.made()
	if len(commits) != 1 || !strings.HasPrefix(commits[0], "/iso"+r.layout.FactoryCheckout("example/shop", 7)+":") ||
		!strings.Contains(commits[0], ":"+headB+","+theirHead+":fixer-app[bot] <"+fixerAppEmail+">:") || len(pushes) != 0 {
		t.Fatalf("merges %q, pushes %q; want one merge of the held head and theirs in a repository of the factory's own, by the bot", commits, pushes)
	}
	r.git.mu.Lock()
	fetched := slices.Clone(r.git.fetchedPRs)
	r.git.mu.Unlock()
	if !slices.Equal(fetched, []string{shopClone + ":" + fixRef(7)}) {
		t.Fatalf("the PR's head fetched %q, want once into the fix ref of the main clone", fetched)
	}
	if moves := r.copies.fixMoves(); !slices.Equal(moves, []string{carryMerge}) || r.checkoutHead() != carryMerge {
		t.Fatalf("moves %q, HEAD %s; want the checkout moved to the merge", moves, r.checkoutHead()[:7])
	}
	calls := r.review.calls()
	if len(calls) != 1 || calls[0].BaseSHA != theirHead || calls[0].HeadSHA != carryMerge || !strings.Contains(calls[0].Body, "the change from 5858585") {
		t.Fatalf("local rounds %+v, want one of the fixer's change on the new head %s..%s", calls, theirHead[:7], carryMerge[:7])
	}
	tr := r.turn(w)
	if tr.HeadBefore != theirHead || tr.Local.Base != theirHead || tr.Local.Carries != 1 || tr.Local.Carried != carryMerge || tr.Local.Carry != nil {
		t.Fatalf("the turn's record: head before %s, local %+v; want the cycle moved to the new head with one carry", tr.HeadBefore[:7], tr.Local)
	}
	if evs := r.eventsWith("fix.carried", "someone else's push moved the PR's head from aaaaaaa to 5858585 after the fixer's held turn"); len(evs) != 1 ||
		!strings.Contains(evs[0].Text, "merged it into them as 6d6d6d6") || !strings.Contains(evs[0].Text, "a local round reviews the merge") {
		t.Fatalf("fix.carried %+v", r.events(0, "fix.carried"))
	}
	conts := r.continues()
	if len(conts) != 1 || !strings.Contains(conts[0], "push once with `") || !strings.Contains(conts[0], "6d6d6d6 merges it into them") ||
		!strings.Contains(conts[0], "--from "+theirHead) {
		t.Fatalf("the cycle's later turns %q, want the push naming the merge and the fix-sync line from the new head", conts)
	}
	_, push := r.turnOf(w.ID)
	r.report(push, []string{headB[:7]}) // the fixer lists its own commit, not the factory's merge
	r.setPRHead(carryMerge, nil)
	r.rt.endFixer(push, store.RunEnded, "", false)
	r.fixTick()
	if evs := r.eventsWith("fix.pushed", "the head is "+carryMerge[:7]); len(evs) != 1 {
		t.Fatalf("fix.pushed %+v, failed %+v; want the push of the merge confirmed", r.events(0, "fix.pushed"), r.events(0, "fix.failed"))
	}
	if ask := r.reReviewAsk(); ask.FixRef == nil || ask.FixRef.Head != carryMerge || ask.LocalRound == nil || ask.LocalRound.SHA != carryMerge {
		t.Fatalf("the re-review's request %+v (local round %+v), want the merge's push with its round", ask.FixRef, ask.LocalRound)
	}
}

// aMoveDuringTheRound runs a cycle whose first local round reviews the held
// commit headB while someone else pushes theirHead: the round ends clean,
// and the factory carries the move before the push turn's prompt; same
// makes the fixer's change on theirHead the patch the round reviewed.
func aMoveDuringTheRound(t *testing.T, same bool) (*carryRig, registry.PRWork) {
	t.Helper()
	var r *carryRig
	r = newCarryRig(t, func(c evalrun.LocalCase) evalrun.LocalResult { return r.movesDuring(theirHead, cleanRound)(c) }, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
	if same {
		r.samePatch(carryMerge)
	}
	w, run := r.start()
	r.heldTurn(run, headB)
	r.fixTick()
	return r, w
}

// A move while a local round ran is carried before the push turn's prompt
// goes out (GitHub's head read once there): the prompt names the merge,
// and the turn's HeadBefore is the new head. Mutant: no check before the
// push prompt.
func TestAMoveDuringALocalRoundIsCarriedBeforeThePushPrompt(t *testing.T) {
	r, w := aMoveDuringTheRound(t, true)
	if moves := r.copies.fixMoves(); !slices.Equal(moves, []string{carryMerge}) {
		t.Fatalf("moves %q, want the checkout at the merge before the push prompt", moves)
	}
	conts := r.continues()
	if len(conts) != 1 || !strings.Contains(conts[0], "push once with `") || !strings.Contains(conts[0], "moved to 5858585") {
		t.Fatalf("the cycle's later turns %q, want one push naming the move", conts)
	}
	if tr := r.turn(w); tr.HeadBefore != theirHead || tr.Local.Carried != carryMerge {
		t.Fatalf("the push turn starts from %s with %+v, want the new head and the merge", tr.HeadBefore[:7], tr.Local)
	}
}

// Someone else's push of other files leaves the fixer's patch the same on
// the new head (ChangePatchID of the reviewed change and of new head to
// merge): no round runs again for the carry, and the clean round's push
// stands. Mutant: the patch-id check always says "changed".
func TestACarryOfTheSamePatchRunsNoRoundAgain(t *testing.T) {
	r, _ := aMoveDuringTheRound(t, true)
	if n := len(r.review.calls()); n != 1 {
		t.Fatalf("%d local rounds, want the one that reviewed the held commit", n)
	}
	if evs := r.eventsWith("fix.carried", "is the same patch the local round reviewed: the fixer pushes"); len(evs) != 1 {
		t.Fatalf("fix.carried %+v", r.events(0, "fix.carried"))
	}
}

// A push that changed lines next to the fixer's merges cleanly, but the
// fixer's patch on the new head is another (its context moved): a local
// round reviews the merge (the review fixed is a P2's, which the skip rule
// never skips), then the fixer pushes. Mutant: the patch-id check always
// says "same".
func TestACarryOfAnotherPatchRunsALocalRoundOnTheMerge(t *testing.T) {
	r, _ := aMoveDuringTheRound(t, false)
	calls := r.review.calls()
	if len(calls) != 2 || calls[1].BaseSHA != theirHead || calls[1].HeadSHA != carryMerge {
		t.Fatalf("local rounds %+v, want a second of the merge from the new head", calls)
	}
	if evs := r.eventsWith("fix.carried", "is another patch than the local round reviewed: a local round reviews the merge"); len(evs) != 1 {
		t.Fatalf("fix.carried %+v", r.events(0, "fix.carried"))
	}
	if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "found them clean (its round 2)") {
		t.Fatalf("the cycle's later turns %q, want the push after round 2", conts)
	}
}

// The fixer pushed its held commits itself: GitHub's new head holds one of
// them, and the loop ends as before, in words that no longer blame someone
// else, with no merge and no round. Mutant: the ancestor check inverted.
func TestAHeldTurnThatPushedItselfStillEndsTheLoop(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	w, run := r.start()
	r.setPRHead(headB, nil)
	r.heldTurn(run, headB)
	evs := r.eventsWith("fix.failed", "GitHub shows bbbbbbb as the PR's head after the fixer's held turn, which pushed before the factory's "+
		"local review of its commits (its prompt held the push): no round reviewed what went out")
	if len(evs) != 1 || strings.Contains(evs[0].Text, "someone pushed") {
		t.Fatalf("fix.failed %+v, want the fixer's push named alone", r.events(0, "fix.failed"))
	}
	if commits, _ := r.git.made(); len(commits) != 0 || len(r.review.calls()) != 0 || r.work(w.ID).Phase != registry.PRWorkHeld {
		t.Fatalf("merges %q, rounds %d, phase %s; want none, the loop held", commits, len(r.review.calls()), r.work(w.ID).Phase)
	}
}

// A fixer that committed nothing holds nothing (HC1): someone else's push
// is no push of its, nothing is merged, and the cycle takes the new head
// as its base and goes on to its push turn, the move counted. Mutant: the
// check on the held head itself (the base, an ancestor of any new head).
func TestNothingHeldThenSomeoneElsesPushGoesOn(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headA)
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("fix.failed %+v: a fixer that committed nothing was taken for the pusher", evs)
	}
	if commits, _ := r.git.made(); len(commits) != 0 || len(r.copies.fixMoves()) != 0 {
		t.Fatalf("merges %q, moves %q; want nothing merged", commits, r.copies.fixMoves())
	}
	tr := r.turn(w)
	if tr.HeadBefore != theirHead || tr.Local.Base != theirHead || tr.Local.Carries != 1 {
		t.Fatalf("head before %s, local %+v; want the new head as the cycle's base, one carry", tr.HeadBefore[:7], tr.Local)
	}
	if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "the fixer committed nothing") {
		t.Fatalf("the cycle's later turns %q, want the push turn", conts)
	}
	if evs := r.eventsWith("fix.carried", "the fixer had committed nothing, so nothing is merged"); len(evs) != 1 {
		t.Fatalf("fix.carried %+v", r.events(0, "fix.carried"))
	}
}

// A rewritten branch (a force-push: the new head lacks the cycle's base)
// gets no merge: the cycle ends needing you, nothing pushed, and the held
// head is kept under a ref of the factory's own in the main clone, which
// the end names.
func TestARewrittenBranchEndsTheCycleAndKeepsTheHeldHead(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.ancestors[headA+".."+theirHead] = false })
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	ref := fixKeptRef(7, headB)
	evs := r.eventsWith("fix.needs_you", "the PR's branch was rewritten while the factory held the fixer's commits")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "the held head bbbbbbb is kept as "+ref+" in "+shopClone) {
		t.Fatalf("fix.needs_you %+v, want the rewrite and the ref", r.events(0, "fix.needs_you"))
	}
	if got := r.git.heldRefs()[shopClone+" "+ref]; got != headB {
		t.Fatalf("the ref %s is at %q, want the held head", ref, got)
	}
	if commits, _ := r.git.made(); len(commits) != 0 || r.work(w.ID).Phase != registry.PRWorkHeld || len(r.continues()) != 0 {
		t.Fatalf("merges %q, phase %s, later turns %q; want none, the loop held", commits, r.work(w.ID).Phase, r.continues())
	}
}

// A carry whose merge conflicts never touches the checkout: merge-tree runs
// in a repository of the factory's own, the checkout stays at the held head
// with a clean status, and the fixer gets one more held turn in the same
// conversation, naming the new head to merge and the held head to reset
// to; its merge (one merge of the held head and the new head) then goes
// through the local review, a round always. Mutant: the checkout not at
// the held head with a clean status after the conflict (a move).
func TestAConflictingCarryIsTheFixersHeldTurn(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	w, run := r.start()
	r.git.set(func(g *fakeMergeGit) {
		g.conflicts = []string{"app/models/offer.rb"}
		g.parents = map[string][]string{fixerCarry: {headB, theirHead}}
		g.remerge = map[string]string{fixerCarry: remergeOfFixer}
	})
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	if r.checkoutHead() != headB || len(r.copies.fixMoves()) != 0 {
		t.Fatalf("HEAD %s, moves %q after the conflict; want the checkout left at the held head", r.checkoutHead()[:7], r.copies.fixMoves())
	}
	r.git.mu.Lock()
	trees := slices.Clone(r.git.trees)
	r.git.mu.Unlock()
	if len(trees) != 1 || !strings.HasPrefix(trees[0], "/iso") {
		t.Fatalf("merge-tree ran %q, want once in a repository of the factory's own", trees)
	}
	conts := r.continues()
	if len(conts) != 1 || !strings.Contains(conts[0], "moved to 5858585 by someone else's push") ||
		!strings.Contains(conts[0], "`git merge --no-edit "+theirHead+"`") || !strings.Contains(conts[0], "`git reset --keep "+headB+"`") ||
		!strings.Contains(conts[0], "`app/models/offer.rb`") || !strings.Contains(conts[0], "push nothing") {
		t.Fatalf("the cycle's later turns %q, want the carry's held turn", conts)
	}
	if n := len(r.review.calls()); n != 0 {
		t.Fatalf("%d local rounds before the fixer's merge", n)
	}
	_, merging := r.turnOf(w.ID)
	r.heldTurn(merging, fixerCarry)
	calls := r.review.calls()
	if len(calls) != 1 || calls[0].BaseSHA != theirHead || calls[0].HeadSHA != fixerCarry || calls[0].RemergeDiff != remergeOfFixer {
		t.Fatalf("local rounds %+v, want one of the fixer's merge from the new head, with what it resolved", calls)
	}
	if evs := r.eventsWith("fix.carried", "the fixer merged it into them as 6f6f6f6: a local round reviews the merge"); len(evs) != 1 {
		t.Fatalf("fix.carried %+v", r.events(0, "fix.carried"))
	}
}

// A fixer that says its merge for the carry must not go out, but could not
// undo it, ends the cycle: no round reads it, and nothing is pushed.
func TestACarryMergeTheFixerRefusesIsNotPushed(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	w, run := r.start()
	r.git.set(func(g *fakeMergeGit) {
		g.conflicts = []string{"app/models/offer.rb"}
		g.parents = map[string][]string{fixerCarry: {headB, theirHead}}
	})
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	_, merging := r.turnOf(w.ID)
	r.settleRig.mu.Lock()
	r.head = fixerCarry
	r.settleRig.mu.Unlock()
	r.report(merging, []string{fixerCarry[:7]}, "conflict: app/models/offer.rb: its spec fails after the merge")
	r.rt.endFixer(merging, store.RunEnded, "", false)
	r.fixTick()
	if n := len(r.review.calls()); n != 0 || r.work(w.ID).Phase != registry.PRWorkHeld {
		t.Fatalf("%d local rounds, the loop %s; want it held for you", n, r.work(w.ID).Phase)
	}
}

// A fixer whose identity is no dedicated fixer App (a gh fixer: the
// factory signs no commit as you) gets the carry's held turn in place of
// the factory's merge, though the merge is clean.
func TestAGhFixerMergesTheCarryItself(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	for i := range r.cfg.Watches {
		r.cfg.Watches[i].FixIdentity = "zhuravel"
	}
	_, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	if commits, _ := r.git.made(); len(commits) != 0 || len(r.copies.fixMoves()) != 0 {
		t.Fatalf("merges %q, moves %q; want none of the factory's", commits, r.copies.fixMoves())
	}
	if evs := r.eventsWith("fix.carry_conflict", "the fix role's identity is no fixer App, so the fixer merges it in a held turn"); len(evs) != 1 {
		t.Fatalf("fix.carry_conflict %+v", r.events(0, "fix.carry_conflict"))
	}
	if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "`git merge --no-edit "+theirHead+"`") {
		t.Fatalf("the cycle's later turns %q, want the carry's held turn", conts)
	}
}

// A fixer that cannot resolve the carry's conflict lists it under Needs
// you and merges nothing: the cycle ends without a push, and the held head
// is kept under refs/magnum/factory-kept/ of the main clone, which the end
// names and neither held-ref sweep deletes (the factory's sweeps
// refs/magnum/factory-held/, magnum's refs/magnum/held/).
func TestAnUnresolvedCarryEndsTheCycleAndKeepsTheHeldHead(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	w, run := r.start()
	r.git.set(func(g *fakeMergeGit) { g.conflicts = []string{"app/models/offer.rb"} })
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	_, merging := r.turnOf(w.ID)
	r.settleRig.mu.Lock()
	r.head = headB
	r.settleRig.mu.Unlock()
	r.report(merging, []string{headB[:7]}, "conflict: app/models/offer.rb: which total the offer shows")
	r.rt.endFixer(merging, store.RunEnded, "", false)
	r.fixTick()
	ref := fixKeptRef(7, headB)
	evs := r.eventsWith("fix.needs_you", "the fixer did not merge 5858585, someone else's push, into its held commits")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "is kept as "+ref) {
		t.Fatalf("fix.needs_you %+v, want the unresolved carry and the ref", r.events(0, "fix.needs_you"))
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || len(r.reqs.ofKind("review")) != 0 {
		t.Fatalf("the loop is %s with requests %+v, want held, nothing pushed", got.Phase, r.reqs.reqs)
	}
	r.e.sweepHeldRefs(r.ctx, r.git, shopClone, map[int64]string{})
	if got := r.git.heldRefs()[shopClone+" "+ref]; got != headB || strings.HasPrefix(ref, factoryHeldPrefix) || strings.HasPrefix(ref, "refs/magnum/held/") {
		t.Fatalf("after the factory's sweep the ref %s is at %q, want the held head, under no swept prefix", ref, got)
	}
}

// The third move in one cycle ends it: the PR's head moved during the held
// turn and during each of two rounds after it, and the factory, which
// carried two, merges no more: the end says the PR moved 3 times and keeps
// the held head (the second merge) under its ref.
func TestTheThirdMoveInACycleEndsItAtTheCap(t *testing.T) {
	var r *carryRig
	r = newCarryRig(t,
		func(c evalrun.LocalCase) evalrun.LocalResult { return r.movesDuring(theirHead2, cleanRound)(c) },
		func(c evalrun.LocalCase) evalrun.LocalResult { return r.movesDuring(theirHead3, cleanRound)(c) })
	r.git.set(func(g *fakeMergeGit) {
		g.merged = []string{carryMerge, carryMerge2}
		g.chains[theirHead+".."+carryMerge] = []gitx.CommitIdentity{{SHA: carryMerge, Parents: []string{headB, theirHead}}, {SHA: headB, Parents: []string{headA}}}
		g.chains[theirHead2+".."+carryMerge2] = []gitx.CommitIdentity{{SHA: carryMerge2, Parents: []string{carryMerge, theirHead2}},
			{SHA: carryMerge, Parents: []string{headB, theirHead}}, {SHA: headB, Parents: []string{headA}}}
		for _, c := range []string{carryMerge, carryMerge2} {
			g.ancestors[c+".."+theirHead2], g.ancestors[c+".."+theirHead3] = false, false
		}
	})
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	for range 2 {
		r.fixTick()
	}
	ref := fixKeptRef(7, carryMerge2)
	evs := r.eventsWith("fix.needs_you", "the PR's branch moved 3 times during the fix, the last to 5a5a5a5 by someone else's push")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "at most 2 moves") || !strings.Contains(evs[0].Text, "is kept as "+ref) {
		t.Fatalf("fix.needs_you %+v, want the cap and the ref", r.events(0, "fix.needs_you"))
	}
	if commits, _ := r.git.made(); len(commits) != 2 || len(r.continues()) != 0 || r.work(w.ID).Phase != registry.PRWorkHeld {
		t.Fatalf("merges %q, later turns %q, phase %s; want two merges, no push, the loop held", commits, r.continues(), r.work(w.ID).Phase)
	}
	if got := r.git.heldRefs()[shopClone+" "+ref]; got != carryMerge2 {
		t.Fatalf("the ref %s is at %q, want the held head", ref, got)
	}
}

// A push turn whose push GitHub rejected because someone else pushed (its
// report: "push failed"; fix-sync refuses or changes nothing) is carried
// with the checkout back at the held head: the factory merges the new head
// and the push turn runs again, from the new head, counted as a carry.
func TestARejectedPushIsCarriedAndThePushTurnRunsAgain(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
	r.samePatch(carryMerge)
	w, run := r.start()
	r.heldTurn(run, headB)
	_, push := r.turnOf(w.ID)
	r.report(push, []string{"push failed: ! [rejected] HEAD -> fix-totals (fetch first); fix-sync refused: a commit that is not a merge"})
	r.setPRHead(theirHead, nil)
	r.rt.endFixer(push, store.RunEnded, "", false)
	r.fixTick()
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("fix.failed %+v: the rejected push ended the loop", evs)
	}
	conts := r.continues()
	if len(conts) != 2 || !strings.Contains(conts[1], "push once with `") || !strings.Contains(conts[1], "6d6d6d6 merges it into them") ||
		!strings.Contains(conts[1], "--from "+theirHead) {
		t.Fatalf("the cycle's later turns %q, want the push turn again naming the merge", conts)
	}
	if tr := r.turn(w); !tr.Local.Pushing || tr.HeadBefore != theirHead || tr.Local.Carries != 1 {
		t.Fatalf("the turn %s from %s, local %+v; want the push turn again from the new head, one carry", tr.State, tr.HeadBefore[:7], tr.Local)
	}
	if evs := r.eventsWith("fix.carried", "after GitHub rejected the push turn's push"); len(evs) != 1 {
		t.Fatalf("fix.carried %+v", r.events(0, "fix.carried"))
	}
}

// After a carry, GitHub's "Update branch" merges the base into the PR's
// branch: the push turn's push is rejected, fix-sync refuses (its --from is
// the new head, and the range from it holds the carry's merge, which it
// does not replay: TestFixSyncRefusesWhatIsNotABaseMergeOnTop's "a merge the
// fixer made itself"), and the fixer reports the push failed: the factory
// carries the Update branch's merge as a second move and the push turn runs
// again from it.
func TestAnUpdateBranchMergeAfterACarryIsCarriedToo(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) {
		g.merged = []string{carryMerge, carryMerge2}
		g.chains[theirHead+".."+carryMerge] = []gitx.CommitIdentity{{SHA: carryMerge, Parents: []string{headB, theirHead}}, {SHA: headB, Parents: []string{headA}}}
		g.ancestors[carryMerge+".."+theirHead2] = false
		g.patchIDs = map[string]string{theirHead + ".." + carryMerge: "p-fix", theirHead2 + ".." + carryMerge2: "p-fix"}
	})
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	_, push := r.turnOf(w.ID)
	r.report(push, []string{"push failed: ! [rejected] HEAD -> fix-totals (fetch first); fix-sync refused: your commits include the merge 6d6d6d6"})
	r.setPRHead(theirHead2, nil) // the Update branch merge of the base into theirHead
	r.rt.endFixer(push, store.RunEnded, "", false)
	r.fixTick()
	conts := r.continues()
	if len(conts) != 2 || !strings.Contains(conts[1], "moved to 5959595") || !strings.Contains(conts[1], "6e6e6e6 merges it into them") ||
		!strings.Contains(conts[1], "--from "+theirHead2) {
		t.Fatalf("the cycle's later turns %q, want the push turn again after the second carry", conts)
	}
	if tr := r.turn(w); tr.Local.Carries != 2 || tr.Local.Carried != carryMerge2 || len(r.review.calls()) != 1 {
		t.Fatalf("local %+v after %d rounds, want two carries, the same patch, no round again", tr.Local, len(r.review.calls()))
	}
}

// A round that blocked, whose findings the fixer then committed nothing on
// while someone else pushed, still ends the cycle at that round's cap
// after the carry (HC4: the check compares the held head with the round's,
// never the merge): no second round, the safe stop's push of the merge.
func TestACarryAfterABlockingRoundTheFixerCommittedNothingOnEndsAtTheCap(t *testing.T) {
	r := newCarryRig(t, blockingRound("P2", 42, store.VerdictNonBlocking))
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
	r.samePatch(carryMerge)
	w, run := r.start()
	r.heldTurn(run, headB)
	_, fixing := r.turnOf(w.ID)
	r.setPRHead(theirHead, nil)
	r.heldTurn(fixing, headB)
	if n := len(r.review.calls()); n != 1 {
		t.Fatalf("%d local rounds, want the one that blocked alone", n)
	}
	conts := r.continues()
	if len(conts) != 2 || !strings.Contains(conts[1], "the fixer committed nothing on its findings") || !strings.Contains(conts[1], "push once with `") ||
		!strings.Contains(conts[1], "6d6d6d6 merges it into them") {
		t.Fatalf("the cycle's later turns %q, want the cap's safe stop pushing the merge", conts)
	}
}

// A restart between the move and the merge carries once, not twice: a
// fetch that failed leaves the carry recorded with no merge, and a fresh
// Engine on the same files merges once; a move that failed after the merge
// leaves the merge recorded, and the next Engine moves to it, making none
// again; a HEAD that already is a merge of the held head and the new head
// (a restart after the move and before its record) is taken as the carry's.
func TestARestartBetweenTheMoveAndTheMergeCarriesOnce(t *testing.T) {
	t.Run("a cut fetch, then a cut move", func(t *testing.T) {
		r := newCarryRig(t, cleanRound)
		r.git.set(func(g *fakeMergeGit) {
			g.merged = []string{carryMerge, carryMerge2}
			g.prFetch = func() (string, error) { return "", errFetchCut }
		})
		w, run := r.start()
		r.setPRHead(theirHead, nil)
		r.heldTurn(run, headB)
		if tr := r.turn(w); tr.Local.Carry == nil || tr.Local.Carry.To != theirHead {
			t.Fatalf("after the cut fetch the turn's carry is %+v, want it recorded before its merge", tr.Local.Carry)
		} else if rec, ok := r.e.readCarry(r.work(w.ID), *tr.Local.Carry); ok && rec.Merge != "" {
			t.Fatalf("after the cut fetch the carry's record is %+v, want no merge in it", rec)
		}
		r.copies.mu.Lock()
		r.copies.fix.moveErr = errFetchCut
		r.copies.mu.Unlock()
		r.git.set(func(g *fakeMergeGit) { g.prFetch = nil })
		r.restart()
		r.clock.Add(r.e.fixLeaseFor() + time.Minute)
		r.fixTick()
		tr := r.turn(w)
		if rec, ok := r.e.readCarry(r.work(w.ID), *tr.Local.Carry); tr.Local.Carry == nil || !ok || rec.Merge != carryMerge || rec.Moved {
			t.Fatalf("after the cut move the turn's carry is %+v, its record %+v (%v); want its merge recorded, not moved", tr.Local.Carry, rec, ok)
		}
		r.copies.mu.Lock()
		r.copies.fix.moveErr = nil
		r.copies.mu.Unlock()
		r.restart()
		r.clock.Add(r.e.fixLeaseFor() + time.Minute)
		r.fixTick()
		if commits, _ := r.git.made(); len(commits) != 1 {
			t.Fatalf("merges %q, want one across the restarts", commits)
		}
		if evs := r.events(0, "fix.carried"); len(evs) != 1 || r.checkoutHead() != carryMerge {
			t.Fatalf("fix.carried %+v, HEAD %s; want one carry, the checkout at the merge", evs, r.checkoutHead()[:7])
		}
		r.e.waitBackground() // the carry's end launched the round
		if calls := r.review.calls(); len(calls) != 1 || calls[0].HeadSHA != carryMerge {
			t.Fatalf("local rounds %+v, want one of the merge", calls)
		}
	})
	t.Run("a merge already checked out", func(t *testing.T) {
		r := newCarryRig(t, cleanRound)
		r.git.set(func(g *fakeMergeGit) {
			g.prFetch = func() (string, error) { return "", errFetchCut }
			g.parents = map[string][]string{carryMerge: {headB, theirHead}}
		})
		w, run := r.start()
		r.setPRHead(theirHead, nil)
		r.heldTurn(run, headB)
		r.settleRig.mu.Lock()
		r.head = carryMerge
		r.settleRig.mu.Unlock()
		r.restart()
		r.clock.Add(r.e.fixLeaseFor() + time.Minute)
		r.fixTick()
		if commits, _ := r.git.made(); len(commits) != 0 {
			t.Fatalf("merges %q, want the checked-out merge taken", commits)
		}
		if tr := r.turn(w); tr.Local.Carried != carryMerge || tr.Local.Carries != 1 || tr.HeadBefore != theirHead {
			t.Fatalf("local %+v from %s, want the merge as the carry's", tr.Local, tr.HeadBefore[:7])
		}
	})
}

// errFetchCut is a fetch or a move a restart cut.
var errFetchCut = errorString("signal: killed")

// errorString is an error of its words.
type errorString string

func (e errorString) Error() string { return string(e) }
