package factory

import (
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// The carry's guards (P3-1 of the carry's review: thirteen of them had no
// row, and each one's mutant passed the whole package).

// headX is an older held commit, or a head the checkout should not be at;
// headC (fix_cycles_test.go) is the fixer's fix on headB of a round's
// findings here.
const headX = "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a"

// commitsWrote says, commit by commit, whether the fake's CommitTree ran
// inside IsolatedWrite.
func (r *carryRig) commitsWrote() []bool {
	r.git.mu.Lock()
	defer r.git.mu.Unlock()
	return slices.Clone(r.git.commitsWrote)
}

// The fetch of the PR's head into the main clone must find the head GitHub
// named (HC2): a fetch that finds another merges nothing, says so, and the
// next tick reads both again and merges the head both agree on. Mutant:
// the fetch's SHA not checked against GitHub's (a merge of a head the
// clone's fix ref does not hold).
func TestACarrysFetchOfAnotherHeadMergesNothing(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	fetches := 0
	r.git.set(func(g *fakeMergeGit) {
		g.merged = []string{carryMerge}
		g.prFetch = func() (string, error) {
			if fetches++; fetches == 1 {
				return theirHead2, nil
			}
			return theirHead, nil
		}
	})
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.localFixRig.heldTurn(run, headB) // the carry's first job, whose fetch finds another head
	if commits, _ := r.git.made(); len(commits) != 0 {
		t.Fatalf("merges %q after a fetch that found another head than GitHub's, want none", commits)
	}
	if evs := r.eventsWith("fix.waits", "the fetch of the PR's head found 5959595, GitHub named 5858585: the next tick reads both again"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the two heads named", r.events(0, "fix.waits"))
	}
	r.fixTick()
	if commits, _ := r.git.made(); len(commits) != 1 || !strings.Contains(commits[0], ":"+headB+","+theirHead+":") {
		t.Fatalf("merges %q, want one of the held head and GitHub's head once the fetch found it", commits)
	}
	if tr := r.turn(w); tr.Local.Carried != carryMerge {
		t.Fatalf("local %+v, want the carry ended at the merge", tr.Local)
	}
}

// A push that holds an older held commit, not the held head (the fixer
// pushed some of its held commits), is the fixer's own push (HC1: one of
// the held commits, never the held head alone): the loop ends as before,
// and nothing of its own is merged back into it. Mutant: the held head
// alone checked against the new head.
func TestAPushOfAnOlderHeldCommitIsTheFixersOwn(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) {
		g.chains[headA+".."+headB] = []gitx.CommitIdentity{{SHA: headB, Parents: []string{headX}}, {SHA: headX, Parents: []string{headA}}}
		g.ancestors[headX+".."+theirHead] = true
	})
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	if evs := r.eventsWith("fix.failed", "GitHub shows 5858585 as the PR's head after the fixer's held turn, which pushed before the factory's "+
		"local review of its commits"); len(evs) != 1 {
		t.Fatalf("fix.failed %+v, want the fixer's own push", r.events(0, "fix.failed"))
	}
	if commits, _ := r.git.made(); len(commits) != 0 || r.work(w.ID).Phase != registry.PRWorkHeld {
		t.Fatalf("merges %q, phase %s; want none, the loop held", commits, r.work(w.ID).Phase)
	}
}

// A checkout with tracked changes at the carry gets no merge (HC2): the
// cycle ends needing you, nothing pushed, the held head kept under its
// ref. Mutant: the job's check of the checkout cut.
func TestTrackedChangesAtTheCarryEndTheCycleAndKeepTheHeldHead(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
	w, run := r.start()
	r.setStatus(" M app/models/offer.rb\n")
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	ref := fixKeptRef(7, headB)
	evs := r.eventsWith("fix.needs_you", "fix: the checkout has uncommitted changes to tracked files, so the factory merges nothing into the "+
		"fixer's held commits")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "is kept as "+ref) {
		t.Fatalf("fix.needs_you %+v, want the unclean checkout and the ref", r.events(0, "fix.needs_you"))
	}
	if commits, _ := r.git.made(); len(commits) != 0 || r.git.heldRefs()[shopClone+" "+ref] != headB || r.work(w.ID).Phase != registry.PRWorkHeld {
		t.Fatalf("merges %q, refs %v, phase %s; want none, the held head kept, the loop held", commits, r.git.heldRefs(), r.work(w.ID).Phase)
	}
}

// conflictToMerge runs a carry whose merge conflicts, so the fixer's next
// held turn merges the new head itself, and returns that turn's run; its
// merge fixerCarry has the parents given.
func (r *carryRig) conflictToMerge(w registry.PRWork, run string, parents ...string) string {
	r.t.Helper()
	r.git.set(func(g *fakeMergeGit) {
		g.conflicts = []string{"app/models/offer.rb"}
		g.parents = map[string][]string{fixerCarry: parents}
	})
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	_, merging := r.turnOf(w.ID)
	if merging == run {
		r.t.Fatal("no held turn for the fixer's merge of the carry")
	}
	return merging
}

// The fixer's merge of the carry that leaves tracked changes ends the
// cycle without a push, the held head kept. Mutant: the check of the
// checkout after the fixer's merge cut.
func TestTrackedChangesAfterTheFixersCarryMergeEndTheCycle(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	w, run := r.start()
	merging := r.conflictToMerge(w, run, headB, theirHead)
	r.setStatus(" M app/models/offer.rb\n")
	r.heldTurn(merging, fixerCarry)
	ref := fixKeptRef(7, headB)
	evs := r.eventsWith("fix.needs_you", "fix: after the fixer's merge 6f6f6f6 the checkout has uncommitted changes to tracked files, so nothing is pushed")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "is kept as "+ref) {
		t.Fatalf("fix.needs_you %+v, want the unclean checkout and the ref", r.events(0, "fix.needs_you"))
	}
	if n := len(r.review.calls()); n != 0 || r.work(w.ID).Phase != registry.PRWorkHeld {
		t.Fatalf("%d local rounds, phase %s; want none, the loop held", n, r.work(w.ID).Phase)
	}
}

// The fixer's merge of another commit than the new head the prompt named
// (its second parent) is no carry's merge (HC7): the cycle ends without a
// push. Mutant: the merge's first parent alone checked.
func TestAFixersMergeOfAnotherCommitEndsTheCycle(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	w, run := r.start()
	merging := r.conflictToMerge(w, run, headB, theirHead2)
	r.heldTurn(merging, fixerCarry)
	if evs := r.eventsWith("fix.needs_you", "fix: the fixer's turn left the checkout at 6f6f6f6, which is no merge of its held head bbbbbbb and the "+
		"PR's new head 5858585 alone, so nothing is pushed"); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want the merge of another commit named", r.events(0, "fix.needs_you"))
	}
	if n := len(r.review.calls()); n != 0 || len(r.continues()) != 1 {
		t.Fatalf("%d local rounds, later turns %q; want none after the carry's held turn", n, r.continues())
	}
}

// A push turn whose push GitHub rejected, with the checkout left at
// another head than the held one (fix-sync stopped in its replay), is
// carried no more (HC8): it ends as a failed push, the held head kept.
// Mutant: the check of the checkout's HEAD against the held head cut.
func TestARejectedPushFromAnotherHeadEndsAsAFailedPushAndKeepsTheHeldHead(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
	w, run := r.start()
	r.heldTurn(run, headB)
	_, push := r.turnOf(w.ID)
	r.report(push, []string{"push failed: ! [rejected] HEAD -> fix-totals (fetch first); fix-sync stopped in its replay"})
	r.setPRHead(theirHead, nil)
	r.settleRig.mu.Lock()
	r.head = headX
	r.settleRig.mu.Unlock()
	r.rt.endFixer(push, store.RunEnded, "", false)
	r.fixTick()
	ref := fixKeptRef(7, headB)
	evs := r.eventsWith("fix.failed", "the factory merges nothing into the held commits: the checkout is at 7a7a7a7, not the held head bbbbbbb")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "is kept as "+ref) {
		t.Fatalf("fix.failed %+v, needs you %+v; want the failed push's end with the ref", r.events(0, "fix.failed"), r.events(0, "fix.needs_you"))
	}
	if commits, _ := r.git.made(); len(commits) != 0 {
		t.Fatalf("merges %q, want none", commits)
	}
}

// A carry in a cycle whose prompt named a conflict and whose fixer merged
// the base (U1): the new head lacks that merge, so the change from it holds
// the base's side. With no round yet (a small P3 fix the skip rule would
// skip), the round after the carry reviews from the new head with no
// remerge diff, Full is set, and nothing is skipped; after a clean round
// of the fixer's change from its merge, the carry compares the patch that
// round reviewed (from the fixer's merge), never the cycle's change from
// its base, so a round runs again. Mutants: the fixer's merge kept after
// the carry (the round from the old merge), no Full for a cycle that named
// a conflict (the skip rule skips), the cycle's base in place of the
// reviewed round's (the same patch, no round).
func TestACarryAfterTheFixersMergeOfTheBaseReviewsFromTheNewHead(t *testing.T) {
	u1 := func(t *testing.T, p3 bool, answers ...func(evalrun.LocalCase) evalrun.LocalResult) (*carryRig, registry.PRWork, string) {
		t.Helper()
		r := newCarryRig(t, answers...)
		if p3 {
			p3Review(r.localFixRig)
		}
		r.git.set(func(g *fakeMergeGit) {
			g.conflicts = []string{"app/models/offer.rb"} // the parent's look: the cycle's prompt names it
			g.merged = []string{carryMerge}
			g.chains[headA+".."+fixerFix] = []gitx.CommitIdentity{
				{SHA: fixerFix, Parents: []string{fixerMerge}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail},
				{SHA: fixerMerge, Parents: []string{headA, parentTipSHA}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail}}
			g.remerge = map[string]string{fixerMerge: remergeOfFixer}
			g.ancestors[fixerMerge+".."+carryMerge] = true
			g.ancestors[fixerFix+".."+theirHead], g.ancestors[fixerMerge+".."+theirHead] = false, false
			g.lines = map[string][]gitx.FileLines{theirHead + ".." + carryMerge: {{Path: "app/models/offer.rb", Status: 'M', Added: []string{"b"}}}}
		})
		w, run := r.start()
		if c := r.e.cycleConflict(r.work(w.ID)); c.SHA == "" {
			t.Fatal("the cycle's prompt names no conflict")
		}
		r.git.set(func(g *fakeMergeGit) { g.conflicts = nil }) // the carry's merge is clean
		return r, w, run
	}
	t.Run("no round yet", func(t *testing.T) {
		r, w, run := u1(t, true, cleanRound)
		r.setPRHead(theirHead, nil)
		r.heldTurn(run, fixerFix)
		calls := r.review.calls()
		if len(calls) != 1 || calls[0].BaseSHA != theirHead || calls[0].HeadSHA != carryMerge || calls[0].RemergeDiff != remergeOfFixer || calls[0].Remerge {
			t.Fatalf("local rounds %+v, want one from the new head to the merge, with what the fixer's merge under it resolved", calls)
		}
		if tr := r.turn(w); !strings.Contains(tr.Local.Full, "lacks the fixer's merge of master") || tr.Local.Merge != "" || tr.Local.Skipped != "" {
			t.Fatalf("local %+v, want Full set, the fixer's merge dropped, nothing skipped", tr.Local)
		}
	})
	t.Run("after a round of the fixer's change from its merge", func(t *testing.T) {
		var r *carryRig
		r, w, run := u1(t, false, func(c evalrun.LocalCase) evalrun.LocalResult { return r.movesDuring(theirHead, cleanRound)(c) }, cleanRound)
		r.git.set(func(g *fakeMergeGit) {
			g.patchIDs = map[string]string{headA + ".." + fixerFix: "p-cycle", theirHead + ".." + carryMerge: "p-cycle"}
		})
		r.heldTurn(run, fixerFix)
		calls := r.review.calls()
		if len(calls) != 2 || calls[0].BaseSHA != fixerMerge || calls[1].BaseSHA != theirHead || calls[1].HeadSHA != carryMerge {
			t.Fatalf("local rounds %+v, want the fixer's change from its merge, then the merge from the new head", calls)
		}
		if tr := r.turn(w); tr.Local.Carried != carryMerge {
			t.Fatalf("local %+v, want the carry's merge", tr.Local)
		}
	})
}

// After a round that blocked, the fixer commits fixes on its findings
// while someone pushes: the carry's round reviewed the held head no more
// (its head is the round's, never the fixer's fixes), so a round reviews
// the merge, though the cycle's change from its base is the same patch on
// the new head; the cap's "committed nothing on its findings" stays for a
// held head the round reviewed. Mutant: the reviewed round's head not
// checked against the held head (the cycle stops at its cap).
func TestACarryAfterFixesOnABlockingRoundRunsARoundOnTheMerge(t *testing.T) {
	r := newCarryRig(t, blockingRound("P2", 42, store.VerdictNonBlocking), cleanRound)
	r.git.set(func(g *fakeMergeGit) {
		g.merged = []string{carryMerge}
		g.chains[headA+".."+headC] = []gitx.CommitIdentity{{SHA: headC, Parents: []string{headB}}, {SHA: headB, Parents: []string{headA}}}
		g.ancestors[headC+".."+theirHead] = false
		g.patchIDs = map[string]string{headA + ".." + headC: "p-fixes", theirHead + ".." + carryMerge: "p-fixes"}
	})
	w, run := r.start()
	r.heldTurn(run, headB)
	_, fixing := r.turnOf(w.ID)
	r.setPRHead(theirHead, nil)
	r.heldTurn(fixing, headC)
	calls := r.review.calls()
	if len(calls) != 2 || calls[1].BaseSHA != theirHead || calls[1].HeadSHA != carryMerge {
		t.Fatalf("local rounds %+v, want a second of the merge from the new head", calls)
	}
	if conts := r.continues(); len(conts) != 2 || strings.Contains(conts[1], "committed nothing") || !strings.Contains(conts[1], "found them clean (its round 2)") {
		t.Fatalf("the cycle's later turns %q, want the push after round 2", conts)
	}
}

// A push turn after a carry whose HEAD is neither the carry's merge nor a
// commit the fixer's report lists is no push the settle confirms (HC5):
// it fails as before. Mutant: any HEAD confirmed in a cycle that carried.
func TestAPushAfterACarryOfAnUnlistedHeadFailsItsSettle(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	_, push := r.turnOf(w.ID)
	r.report(push, []string{headB[:7]})
	r.settleRig.mu.Lock()
	r.head = headX
	r.settleRig.mu.Unlock()
	r.setPRHead(headX, nil)
	r.rt.endFixer(push, store.RunEnded, "", false)
	r.fixTick()
	if evs := r.eventsWith("fix.failed", "fix settle failed: the checkout's HEAD 7a7a7a7 is none of the 1 commit the report lists"); len(evs) != 1 {
		t.Fatalf("fix.failed %+v, pushed %+v; want the unlisted HEAD failed", r.events(0, "fix.failed"), r.events(0, "fix.pushed"))
	}
	if evs := r.events(0, "fix.pushed"); len(evs) != 0 {
		t.Fatalf("fix.pushed %+v, want none", evs)
	}
}

// GitHub back at the cycle's base when the carry's job reads it again (the
// push was taken back) is no move: nothing is merged, and the cycle takes
// the step it had, a round of the held commits. Mutant: no check of the
// head read again against the base (a merge of the held head with the old
// base).
func TestACarryOfAHeadBackAtTheBaseMergesNothing(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) {
		g.merged = []string{carryMerge}
		g.ancestors[headB+".."+headA] = false
	})
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	views := 0
	r.gh.mu.Lock()
	r.gh.onView = func() { // the held turn's end reads the push, the carry's job the head taken back
		r.gh.mu.Lock()
		defer r.gh.mu.Unlock()
		if views++; views == 2 {
			r.gh.head = headA
		}
	}
	r.gh.mu.Unlock()
	r.heldTurn(run, headB)
	if commits, _ := r.git.made(); len(commits) != 0 {
		t.Fatalf("merges %q, want none: GitHub is back at the cycle's base", commits)
	}
	calls := r.review.calls()
	if len(calls) != 1 || calls[0].BaseSHA != headA || calls[0].HeadSHA != headB {
		t.Fatalf("local rounds %+v, want the round the cycle had, of the held commits", calls)
	}
	if tr := r.turn(w); tr.Local.Carries != 0 || tr.HeadBefore != headA {
		t.Fatalf("local %+v from %s, want no carry, the cycle at its base", tr.Local, tr.HeadBefore[:7])
	}
}

// The carry's merge commit is made in the repository whose objects are the
// clone's (IsolatedWrite), so the checkout's move finds it: one made in a
// repository of its own (Isolated) would be gone with it. Mutant: the look
// and the merge run in Isolated.
func TestTheCarrysMergeIsWrittenIntoTheClonesObjects(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
	_, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	if wrote := r.commitsWrote(); !slices.Equal(wrote, []bool{true}) {
		t.Fatalf("the merges were made inside IsolatedWrite: %v, want the one merge there", wrote)
	}
}
