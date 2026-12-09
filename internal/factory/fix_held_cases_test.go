package factory

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
)

// The races of a tick's look: it reads the held merges before its reads of
// magnum's registry and GitHub, and a hold or a push can come in between.
// Its drop deletes only the record it read (its bytes), and touches the ref
// and the file only then: (a) a merge pushed after the tick's read is not
// reported dropped, and the PR's attention gets no new raise; (b) a merge
// held again after the tick's read stays whole, its ref and file too; (c)
// the hold writes its record only after the attention, so a tick during
// the hold drops nothing, and "merge ready" never stands before its
// record: the next tick drops the stale merge and its words.
func TestThePollDropsOnlyTheHeldMergeItRead(t *testing.T) {
	t.Run("a push after the tick's read", func(t *testing.T) {
		r := holdMerged(t)
		read := r.e.heldMergesRead(r.ctx)
		if q := r.heldY(r.heldPlan().Asked); q.State != registry.RequestDone {
			t.Fatalf("the push: %s %q", q.State, q.Result)
		}
		asked := len(r.reqs.attentions(t))
		r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = headB }) // stale, as the tick would read it now
		r.e.dropStaleHeldMerges(r.ctx, read)
		if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
			t.Errorf("fix.held_dropped %+v after the factory's own push", evs)
		}
		if got := len(r.reqs.attentions(t)); got != asked {
			t.Errorf("attention requests = %d, want %d: the drop raised over the push", got, asked)
		}
		r.wantNoHeld()
	})
	t.Run("a merge held again after the tick's read", func(t *testing.T) {
		r := holdMerged(t)
		read := r.e.heldMergesRead(r.ctx)
		again := r.setHeld(func(h *fixwork.HeldMerge) { h.At = h.At.Add(time.Minute) }) // a new hold of the same merge
		r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = headB })
		r.e.dropStaleHeldMerges(r.ctx, read)
		if got := r.heldRaw(); got != again {
			t.Errorf("the record = %q, want the new hold's %q", got, again)
		}
		if refs := r.git.heldRefs(); refs[r.heldRefKey()] != fixerMerge {
			t.Errorf("held refs = %v, want the new hold's", refs)
		}
		if _, err := os.Stat(r.heldDiffPath()); err != nil {
			t.Errorf("held-merge.diff: %v", err)
		}
		if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
			t.Errorf("fix.held_dropped %+v", evs)
		}
	})
	t.Run("a drop during the hold", func(t *testing.T) {
		r := merging(t)
		r.heldConflicts()
		var during []heldRead
		r.git.set(func(g *fakeMergeGit) {
			g.onRef = func() { // a tick, while the step holds the merge: someone pushed meanwhile
				r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = headB })
				during = r.e.heldMergesRead(r.ctx)
			}
		})
		recorded := map[bool]int{} // whether the record was there when each attention was asked
		r.reqs.mu.Lock()
		r.reqs.onEnqueue = func(kind string) {
			if kind == fixwork.ReqFixAttention {
				recorded[r.heldRaw() != ""]++
			}
		}
		r.reqs.mu.Unlock()
		r.handHeld(nil)
		r.fixTick()
		r.fixTick()
		if len(during) != 0 {
			t.Errorf("a tick during the hold read %+v, want no record before the attention", during)
		}
		// the tick that ends the hold looks at it after the loop's end, and sees
		// the head magnum's registry has
		r.wantDropped("its head moved")
		a := r.reqs.attentions(t)
		if len(a) != 2 || !attention.MergeReady(a[0].Why) || !attention.MergeDropped(a[1].Why) {
			t.Fatalf("attentions %+v, want merge ready, then merge dropped", a)
		}
		if recorded[true] != 0 {
			t.Errorf("an attention was asked %d times with the record there, want none: merge ready before the record, the drop after it went",
				recorded[true])
		}
	})
}

// heldCall is the call cycle 1's fixer leaves you, in magnum's thread 2101.
const heldCall = "2101 P1 app/models/offer.rb:42: not fixed. Which of the two owners wins?"

// heldWithCalls runs a fix loop on the shop PR whose cycle 1 leaves you
// heldCall and pushes headB, and whose cycle 2's fixer merges the base and
// hands the merge over: the factory holds it, and the attention says merge
// ready, then asks the carried call.
func heldWithCalls(t *testing.T) *parentRig {
	t.Helper()
	r := newParentRig(t)
	r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, t0.Add(-time.Hour), false))
	w := r.start()
	_, run := r.turnOf(w.ID)
	r.report(run, []string{headB[:7]}, heldCall)
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	ref := r.inReview(w)
	r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = headB })
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.heldConflicts()
	r.git.set(func(g *fakeMergeGit) { g.parents = map[string][]string{fixerMerge: {headB, parentTipSHA}} })
	r.copies.mu.Lock()
	r.copies.fix.claimed.Head = headB // cycle 2's claim fetches the PR's head, the push
	r.copies.mu.Unlock()
	r.fixes.endReReview(ref, "posted", "")
	for range 4 {
		r.fixTick()
		if cur := r.work(w.ID); cur.Cycle == 2 {
			if tu, ok, _ := r.e.readTurn(cur); ok && tu.Run != "" && tu.Cycle == 2 {
				break
			}
		}
	}
	_, run = r.turnOf(w.ID)
	r.mu.Lock()
	r.head = fixerMerge
	r.mu.Unlock()
	r.report(run, []string{fixerMerge[:7]})
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	r.fixTick()
	h, ok := r.heldRecord()
	if !ok || h.Head != headB || !h.Findings {
		t.Fatalf("held = %+v, %v; want cycle 2's merge into bbbbbbb, findings waiting", h, ok)
	}
	if got := r.lastAttention().Why; !strings.HasPrefix(got, strings.TrimSuffix(h.Attention, ".")+"; ") || !strings.Contains(got, "app/models/offer.rb:42") {
		t.Fatalf("attention = %q, want merge ready, then the carried call", got)
	}
	return r
}

// A fix loop's calls stay yours when its merge is held, as at every end of
// a loop: cycle 1's fixer left you a call; cycle 2's fixer merged the base,
// and its merge is held: the attention says merge ready and asks the
// carried call. A drop keeps the call and replaces the merge's words alone;
// a push says the findings wait for the next fix (`magnum fix`, f on the
// screens) and keeps the call.
func TestAHeldMergeKeepsTheCallsTheLoopCarried(t *testing.T) {
	t.Run("dropped", func(t *testing.T) {
		r := heldWithCalls(t)
		r.details.set(func(d *fakeDetails) { d.tip = heldMovedTip })
		r.clock.Add(time.Minute)
		r.fixTick()
		r.wantDropped("master moved on GitHub")
		if got := r.lastAttention().Why; !attention.MergeDropped(got) || !strings.Contains(got, "app/models/offer.rb:42") {
			t.Errorf("attention = %q, want the drop's words and the carried call", got)
		}
		if w := r.shopWork(); w.Phase != registry.PRWorkHeld {
			t.Errorf("the work is %s, want held for you", w.Phase)
		}
	})
	t.Run("pushed", func(t *testing.T) {
		r := heldWithCalls(t)
		if q := r.heldY(r.heldPlan().Asked); q.State != registry.RequestDone {
			t.Fatalf("the push: %s %q", q.State, q.Result)
		}
		if _, pushes := r.git.made(); len(pushes) != 1 {
			t.Fatalf("pushes = %v, want the held merge's", pushes)
		}
		got := r.lastAttention().Why
		for _, want := range []string{"fix: magnum pushed fx-fixer's held merge d3d3d3d after your y",
			"the findings wait: `magnum fix example/shop#7` (f on the screens) runs fx-fixer again", "app/models/offer.rb:42"} {
			if !strings.Contains(got, want) {
				t.Errorf("attention = %q, want it to say %q", got, want)
			}
		}
		if evs := r.eventsWith("fix.needs_you", "the findings wait"); len(evs) != 1 {
			t.Errorf("fix.needs_you %+v", r.events(0, "fix.needs_you"))
		}
		if w := r.shopWork(); w.Phase != registry.PRWorkHeld {
			t.Errorf("the work is %s, want held for you", w.Phase)
		}
	})
}

// A hold that fails leaves nothing behind, never "fix settle failed", and
// falls back to the merge by hand: the ref git refuses, held-merge.diff
// that cannot be written (the ref goes again). The ref is the PR work's id,
// so a repository named .github makes no name git refuses.
func TestAHoldThatFailsLeavesNothingAndNeedsYouAsBefore(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(r *parentRig)
	}{
		{"the ref", func(r *parentRig) {
			r.git.set(func(g *fakeMergeGit) { g.refErr = errors.New("fatal: cannot lock ref") })
		}},
		{"the file", func(r *parentRig) { // a directory where held-merge.diff goes
			if err := os.MkdirAll(filepath.Join(r.heldDiffPath(), "x"), 0o700); err != nil {
				r.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := merging(t)
			r.heldConflicts()
			tc.fail(r)
			r.handHeld(nil)
			r.fixTick()
			r.fixTick()
			r.wantNoPush()
			if h, ok := r.heldRecord(); ok {
				t.Errorf("held: %+v", h)
			}
			if refs := r.git.heldRefs(); len(refs) != 0 {
				t.Errorf("held refs = %v", refs)
			}
			if fi, err := os.Stat(r.heldDiffPath()); err == nil && fi.Mode().IsRegular() {
				t.Error("held-merge.diff stayed")
			}
			got := r.lastAttention().Why
			if !strings.HasPrefix(got, "fix: magnum did not push fx-fixer's merge of the parent of example/shop#7: ") ||
				!strings.Contains(got, "keeps the PR's own workflow changes") || !strings.Contains(got, "merge master into fix-totals by hand") {
				t.Errorf("attention = %q, want the merge by hand", got)
			}
			if evs := r.events(0, "fix.failed"); len(evs) != 0 {
				t.Errorf("the settle failed: %+v", evs)
			}
		})
	}
	t.Run("a repository named .github", func(t *testing.T) {
		r := merging(t)
		r.heldConflicts()
		dot := PRRef{Repo: "example/.github", Number: 2}
		r.fixes.handOver(dot)
		w, err := r.reg.EnsurePRWork(r.ctx, dot.Repo, dot.Number)
		if err != nil {
			t.Fatal(err)
		}
		role, why := r.e.fixerRoleOf(r.cfg.WatchFor("example/shop"), "example/shop")
		if why != "" {
			t.Fatal(why)
		}
		id, _, _ := r.e.fixerSignature(role.Identity)
		in := parentIn{w: w, role: role, fc: FixCheckout{Path: "/checkouts/dot", MainClone: "/clones/dot"}}
		held, why := r.e.holdMerge(r.ctx, r.git, in, id, headA, fixerMerge, fixwork.Conflict{Base: "master", SHA: parentTipSHA},
			fixwork.PushRefusal{Why: "keeps the PR's own workflow changes", Own: ciYML, Files: ciYML}, false)
		if why != "" || held == nil || held.Merge != fixerMerge {
			t.Fatalf("holdMerge = %+v, %q; want it held", held, why)
		}
		if refs := r.git.heldRefs(); refs[fmt.Sprintf("/clones/dot refs/magnum/factory-held/%d", w.ID)] != fixerMerge {
			t.Errorf("held refs = %v, want refs/magnum/factory-held/%d", refs, w.ID)
		}
		if _, err := os.Stat(filepath.Join(r.layout.FactoryPRWork(dot.Repo, dot.Number), fixwork.HeldMergeFile)); err != nil {
			t.Errorf("held-merge.diff: %v", err)
		}
	})
}

// A merge of the parent on a PR magnum never reviewed (a baseline) is held
// all the same, but magnum refuses the factory's raise of its attention for
// the PR's state: the factory's alert says merge ready, and the merge stays
// held for P.
func TestAHeldMergeOnAPRMagnumNeverReviewedToastsMergeReady(t *testing.T) {
	r := merging(t)
	r.fixes.setCI(func(c *FixCIPR) { c.PR.State = store.PRBaseline }) // as magnum's refusal says: the factory asks no second time
	r.reqs.attention = func(fixwork.AttentionPayload) (string, string) {
		return store.RequestFailed, "example/shop#7 is baseline: the factory raises the attention of a reviewed PR alone"
	}
	r.heldConflicts()
	r.handHeld(nil)
	r.fixTick()
	r.fixTick()
	r.fixTick() // the raise's answer
	if _, ok := r.heldRecord(); !ok {
		t.Fatal("no held merge")
	}
	if evs := r.eventsWith("alert", "needs you: fix: merge ready: fx-fixer merged master"); len(evs) != 1 {
		t.Errorf("alerts %+v, want one that says merge ready", r.events(0, "alert"))
	}
	if evs := r.eventsWith("fix.attention", "magnum refused to raise the PR's attention"); len(evs) != 1 {
		t.Errorf("fix.attention %+v, want magnum's refusal said", r.events(0, "fix.attention"))
	}
	if plan := r.heldPlan(); plan.Asked.Merge != fixerMerge {
		t.Errorf("the plan = %+v, want the held merge's push", plan)
	}
}

// Magnum never deletes a PR's row, but a held merge whose PR magnum's
// registry no longer has is dropped at the tick all the same, its ref with
// it.
func TestAHeldMergeOfAPRRowThatIsGoneIsDropped(t *testing.T) {
	r := holdMerged(t)
	r.fixes.setCI(func(c *FixCIPR) { c.Found = false })
	r.fixTick()
	r.wantDropped("magnum's registry has no row of the PR")
}

// Only the refusal for the PR's own workflow changes, of the tip GitHub
// names, holds a merge: every other refusal of a handed merge goes to you
// as before (merge it by hand), with no ref, no record and no
// held-merge.diff: an App without Workflows; a merge of a tip the head
// lacks though GitHub's base tip is another (its workflow files then
// differ from a tip that moved); a tip that is not on the base as GitHub
// has it.
func TestTheOtherRefusalsOfAHandedMergeStillNeedYouAsBefore(t *testing.T) {
	const older = "0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b" // an older commit of master the head lacks
	for _, tc := range []struct {
		name string
		set  func(r *parentRig)
		want string
	}{
		{name: "an App without Workflows", set: func(r *parentRig) {
			r.pushes.workflowsErr = identity.ErrWorkflowsNotGranted
			r.git.set(func(g *fakeMergeGit) { g.own = nil })
		}, want: "needs Workflows on the App"},
		{name: "workflow files that differ from a tip that moved", set: func(r *parentRig) {
			r.git.set(func(g *fakeMergeGit) {
				g.chain = []gitx.CommitIdentity{{SHA: fixerMerge, Parents: []string{headA, older}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail}}
				g.ancestors = map[string]bool{older + ".." + headA: false}
			})
		}, want: "has workflow files that are not as the tip c0c0c0c of master on GitHub has them (.github/workflows/ci.yml)"},
		{name: "a tip that is not on the base as GitHub has it", set: func(r *parentRig) {
			r.details.set(func(d *fakeDetails) { d.tip = heldMovedTip })
			r.git.set(func(g *fakeMergeGit) { g.ancestors = map[string]bool{parentTipSHA + ".." + heldMovedTip: false} })
		}, want: "c0c0c0c is not on master as GitHub has it (its tip is d1d1d1d)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := merging(t)
			r.heldConflicts()
			r.handHeld(nil)
			tc.set(r)
			r.fixTick()
			r.fixTick()
			r.wantNoPush()
			r.wantNoHeld()
			got := r.lastAttention().Why
			if !strings.HasPrefix(got, "fix: magnum did not push fx-fixer's merge of the parent of example/shop#7: ") || !strings.Contains(got, tc.want) ||
				!strings.Contains(got, "merge master into fix-totals by hand") {
				t.Errorf("attention = %q, want the merge by hand for %q", got, tc.want)
			}
		})
	}
}

// A merge into a PR that is not yours (magnum's owner row no longer names
// the factory when the step would hold it) is never held: the refusal goes
// to you as before, and no token is minted.
func TestAMergeIntoAPRThatIsNotYoursIsNeverHeld(t *testing.T) {
	r := merging(t)
	r.heldConflicts()
	r.handHeld(nil)
	r.fixes.mu.Lock()
	r.fixes.owners[shopPR] = fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: flipAt, By: "magnum fix --handover back"}
	r.fixes.mu.Unlock()
	r.fixTick()
	r.fixTick()
	r.wantNoPush()
	r.wantNoHeld()
	if r.pushes.released != 0 {
		t.Errorf("Workflows tokens minted: %d", r.pushes.released)
	}
	const why = "keeps the PR's own workflow changes (.github/workflows/ci.yml), which fixer-app[bot] never pushes"
	if got := r.lastAttention().Why; !strings.Contains(got, why) || !strings.Contains(got, "by hand") {
		t.Errorf("attention = %q, want the refusal %q and the merge by hand", got, why)
	}
}

// The step writes the ref and held-merge.diff before the loop writes the
// record: a record that cannot be written lets go of both, and the PR needs
// you with the merge by hand in the place of "merge ready".
func TestAFailedSettleLeavesNoHeldRefOrFile(t *testing.T) {
	r := merging(t)
	r.heldConflicts()
	if err := os.MkdirAll(filepath.Join(r.e.heldPath(r.shopWork()), "x"), 0o700); err != nil { // a directory where the record goes
		t.Fatal(err)
	}
	r.handHeld(nil)
	r.fixTick()
	r.fixTick()
	if refs := r.git.heldRefs(); len(refs) != 0 {
		t.Errorf("held refs = %v, want none", refs)
	}
	if _, err := os.Stat(r.heldDiffPath()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("held-merge.diff stayed: %v", err)
	}
	a := r.reqs.attentions(t)
	if len(a) != 2 || !attention.MergeReady(a[0].Why) || !strings.Contains(a[1].Why, "merge master into fix-totals by hand") {
		t.Errorf("attentions %+v, want merge ready, then the merge by hand in its place", a)
	}
}

// A crash between the hold and its record (or a record that went while its
// files stayed) leaves a ref under refs/magnum/factory-held/ and a
// held-merge.diff that no record names: the start removes them, and leaves
// those a record names.
func TestTheStartRemovesHeldRefsAndFilesNoRowNames(t *testing.T) {
	r := holdMerged(t)
	if err := r.git.UpdateRef(r.ctx, "/clones/shop", factoryHeldRef(77), fixerMerge); err != nil {
		t.Fatal(err)
	}
	other, err := r.reg.EnsurePRWork(r.ctx, "example/shop", 8)
	if err != nil {
		t.Fatal(err)
	}
	orphan := r.e.heldDiffPath(other)
	if err := fixwork.WriteHeldDiff(filepath.Dir(orphan), orphan, []byte("Held merge …\n")); err != nil {
		t.Fatal(err)
	}
	r.e.sweepHeldMerges(r.ctx)
	if refs := r.git.heldRefs(); len(refs) != 1 || refs[r.heldRefKey()] != fixerMerge {
		t.Errorf("held refs = %v, want the shop PR's alone", refs)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the orphan held-merge.diff stayed: %v", err)
	}
	if _, err := os.Stat(r.heldDiffPath()); err != nil {
		t.Errorf("the shop PR's held-merge.diff: %v", err)
	}
	if err := os.Remove(r.e.heldPath(r.shopWork())); err != nil { // the crash: the files and no record
		t.Fatal(err)
	}
	r.e.sweepHeldMerges(r.ctx)
	r.wantNoHeld()
}

// A diff past execx's cap would come back cut, and the y would push
// workflow content past the cut that nobody read (H1): a diff that cannot
// be read whole holds nothing, and the PR needs you as before, to merge by
// hand.
func TestADiffThatCannotBeReadWholeHoldsNothing(t *testing.T) {
	r := merging(t)
	r.heldConflicts()
	r.git.set(func(g *fakeMergeGit) { g.diffErr = errors.New("gitx: show --remerge-diff: more than 8388608 bytes") })
	r.handHeld(nil)
	r.fixTick()
	r.fixTick()
	r.wantNoPush()
	r.wantNoHeld()
	if got := r.lastAttention().Why; !strings.Contains(got, "keeps the PR's own workflow changes") || !strings.Contains(got, "merge master into fix-totals by hand") {
		t.Errorf("attention = %q, want the merge by hand", got)
	}
}

// The workflow files' names come from the fixer's merge, and reach the
// y/N, the attention and the alert (H3): their words escape their control
// and format characters, as held-merge.diff does.
func TestTheWorkflowFilesNamesAreEscapedInTheWords(t *testing.T) {
	r := merging(t)
	r.heldConflicts()
	r.git.set(func(g *fakeMergeGit) {
		g.workflows = []string{".github/workflows/ci.yml", ".github/workflows/\u202elmy.yrotsih"}
	})
	r.handHeld(nil)
	r.fixTick()
	r.fixTick()
	attn := r.lastAttention().Why
	plan := r.heldPlan().Text
	for what, words := range map[string]string{"attention": attn, "plan": plan} {
		if strings.ContainsRune(words, '\u202e') || !strings.Contains(words, "and \\u202elmy.yrotsih") {
			t.Errorf("the %s = %q, want the file's U+202E escaped", what, words)
		}
	}
}

// A fix on a PR whose merge the factory holds would merge the base again
// over it (H8): a fix is refused while a merge is held, with P to push it
// first (or a push to the branch to drop it).
func TestAFixIsRefusedWhileAMergeIsHeld(t *testing.T) {
	r := holdMerged(t)
	starts := len(r.rt.fixerStarts())
	q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "the factory holds fx-fixer's merge d3d3d3d") ||
		!strings.Contains(q.Result, "merge-parent") {
		t.Errorf("the fix: %s %q, want it refused while the merge is held", q.State, q.Result)
	}
	r.fixTick()
	if got := len(r.rt.fixerStarts()); got != starts {
		t.Errorf("fixer starts = %d, want %d", got, starts)
	}
	if refs := r.git.heldRefs(); refs[r.heldRefKey()] != fixerMerge {
		t.Errorf("held refs = %v, want the hold's", refs)
	}
}

// A fix's refusal while a merge is held fired on a record magnum's
// registry already shows stale (J3), and an autofix refused so is never
// tried again: a fix now drops a stale held merge, as P does, and goes on.
func TestAFixDropsAStaleHeldMergeAndGoesOn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale func(*fixwork.HeldMerge)
		why   string
	}{
		{"head moved", func(h *fixwork.HeldMerge) { h.Head = strings.Repeat("e", 40) }, "its head moved from eeeeeee"},
		{"another PR", func(h *fixwork.HeldMerge) { h.Number = 99 }, "its row names example/shop#99"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := heldWithCalls(t)
			r.setHeld(tc.stale)
			q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
			if q.State != registry.RequestDone || strings.Contains(q.Result, "the factory holds") {
				t.Errorf("the fix: %s %q, want it queued over the stale held merge", q.State, q.Result)
			}
			if evs := r.eventsWith("fix.held_dropped", tc.why); len(evs) != 1 {
				t.Errorf("fix.held_dropped %+v; want %q in it", r.events(0, "fix.held_dropped"), tc.why)
			}
			if w := r.shopWork(); w.Phase != registry.PRWorkQueued {
				t.Errorf("the work is %s, want the fix queued", w.Phase)
			}
		})
	}
}
