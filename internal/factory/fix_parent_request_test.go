package factory

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
)

// fixerMerge is the fixer's merge of the parent's conflict, and fixerFix a
// fix of the fixer's on top of it.
const (
	fixerMerge = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	fixerFix   = "a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9"
)

// merging is the parent rig with the shop PR handed over and its import
// done: a merge of its parent may be asked.
func merging(t *testing.T) *parentRig {
	t.Helper()
	r := newParentRig(t)
	r.fixes.handOver(shopPR)
	r.tick()
	return r
}

// wireLocal turns the fix cycles' local review on ([factory]
// fix_local_review and a local reviewer): a review fix's first turn is
// held for it.
func (r *parentRig) wireLocal() {
	r.cfg.Factory.FixLocalReview = true
	rv := &fakeReviewer{}
	r.e.d.Review, r.deps.Review = rv, rv
}

// askMerge asks a merge of the shop PR's parent (dry: its plan; asked:
// bound to it).
func (r *parentRig) askMerge(dry bool, asked *FixAsked) registry.Request {
	r.t.Helper()
	return r.ask(ReqMergeParent, MergeParentPayload{PRRef: shopPR, DryRun: dry, Asked: asked})
}

// mergePlan asks the shop PR's merge plan and returns it.
func (r *parentRig) mergePlan() FixPlan {
	r.t.Helper()
	q := r.askMerge(true, nil)
	plan, ok := ParseFixPlan(q.Result)
	if q.State != registry.RequestDone || !ok {
		r.t.Fatalf("the merge's dry run: %s %q", q.State, q.Result)
	}
	return plan
}

// untilTurn runs the ticks until the shop PR's fixer's turn went out, or
// the loop left its phase at work.
func (r *parentRig) untilTurn() {
	r.t.Helper()
	for range 4 {
		r.fixTick()
		w := r.shopWork()
		if t, ok, _ := r.e.readTurn(w); (ok && t.Run != "") || !registry.PRWorkBusy(w.Phase) {
			return
		}
	}
}

// A merge plan (the dry run of `magnum merge-parent`) fetches the base
// first, bounded, and answers the PR's head, the parent, the tip it read
// and the merge's conflicts, with the words of who merges what as whom: a
// clean merge is magnum's, a conflict the fixer's. It starts nothing. A
// head that has the base's tip already is answered "nothing to merge".
func TestAMergePlanAnswersTheHeadTheParentAndTheTipItAsksAbout(t *testing.T) {
	r := merging(t)
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	plan := r.mergePlan()
	a := plan.Asked
	if a.Head != headA || a.Base != "master" || a.Tip != parentTipSHA || a.Conflicts != 0 || a.Ref != "example/shop#7" || a.Kind != ReqMergeParent {
		t.Fatalf("the plan asks about %+v", a)
	}
	if want := "would merge the parent of example/shop#7: magnum merges master at c0c0c0c into fix-totals as fixer-app[bot], with no conflict"; plan.Text != want {
		t.Fatalf("the plan's words = %q, want %q", plan.Text, want)
	}
	if f := r.git.fetched(); len(f) != 1 || f[0] != "/clones/shop:master" {
		t.Fatalf("fetches = %v, want the plan's of master in the main clone", f)
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkIdle {
		t.Fatalf("the dry run queued a merge: %s", w.Phase)
	}
	r.git.set(func(g *fakeMergeGit) { g.behind, g.conflicts = false, []string{"app/models/offer.rb", "db/schema.rb"} })
	plan = r.mergePlan()
	if plan.Asked.Conflicts != 2 || !strings.Contains(plan.Text, "fx-fixer merges master at c0c0c0c (2 conflicting files) into fix-totals as fixer-app[bot]") {
		t.Fatalf("the conflict's plan = %+v", plan)
	}
	r.git.set(func(g *fakeMergeGit) { g.conflicts = nil })
	if q := r.askMerge(true, nil); q.State != registry.RequestFailed || q.Result != "nothing to merge: example/shop#7 has the tip of master already" {
		t.Fatalf("a head with the tip: %s %q", q.State, q.Result)
	}
}

// The plan's fetch is bounded (fixRequestFetch): a remote that does not
// answer within it is a merge that could not be checked, never a stalled
// lane.
func TestARequestFetchesTheBaseWithinItsBound(t *testing.T) {
	r := merging(t)
	r.e.requestFetch = time.Second // fixRequestFetch, shortened
	r.git.set(func(g *fakeMergeGit) { g.gates = map[string]chan struct{}{"fetch": make(chan struct{})} })
	start := time.Now()
	q := r.askMerge(true, nil)
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "its merge with master could not be checked: the fetch of master took over 1 second") {
		t.Fatalf("a slow fetch: %s %q", q.State, q.Result)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("the request waited %s", d)
	}
}

// A merge of the parent without a conflict is the daemon's: no agent
// starts. It merges the tip into the head (commit-tree with the head first
// and the tip second by the fixer App's bot), pushes it with a lease on the
// head as the App, notes the push, and ends with fix.ended and an alert: no
// fixer, no re-review (a push that only merges the base keeps the
// verdict), the merge among the PR work's pushed heads.
func TestAMergeOfACleanParentIsTheDaemonsAndStartsNoFixer(t *testing.T) {
	r := merging(t)
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	q := r.askMerge(false, nil)
	const what = "magnum merges master at c0c0c0c into fix-totals as fixer-app[bot], with no conflict"
	if q.State != registry.RequestDone || !strings.HasPrefix(q.Result, "merging the parent of example/shop#7: "+what+"; `magnum fix --stop example/shop#7` stops it") {
		t.Fatalf("magnum merge-parent --yes: %s %q", q.State, q.Result)
	}
	r.untilTurn()
	r.wantParentMerged(headA, "/state/gh/fixer-app")
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Fatalf("%d fixer starts for a clean merge", n)
	}
	w := r.shopWork()
	if w.Phase != registry.PRWorkIdle || !slices.ContainsFunc(w.Pushed, func(p fixwork.CIPush) bool { return p.Head == parentMerge }) {
		t.Fatalf("the merge's work is %s with pushed %+v, want idle with the merge pushed", w.Phase, w.Pushed)
	}
	if evs := r.eventsWith("fix.ended", "the merge of the parent ends: merged master at c0c0c0c with no conflict: the head is e7e7e7e"); len(evs) != 1 {
		t.Fatalf("fix.ended %+v", r.events(0, "fix.ended"))
	}
	if evs := r.eventsWith("alert", "merged the parent of example/shop#7"); len(evs) != 1 {
		t.Fatalf("alerts %+v", r.events(0, "alert"))
	}
	if reqs := r.reqs.ofKind("review"); len(reqs) != 0 {
		t.Fatalf("review requests %+v: the merge forced a review", reqs)
	}
}

// A merge of the parent that conflicts goes to the fixer alone, with a
// prompt of the merge (no review, no finding, no other reviewer's item,
// not your own PR's description), never held for a local round (S2), and
// its push ends the loop with no re-review: one push, no review cycle of
// the PR work.
func TestAMergeOfAConflictingParentGoesToTheFixerAlone(t *testing.T) {
	r := merging(t)
	r.wireLocal()
	r.git.set(func(g *fakeMergeGit) { g.conflicts = []string{"app/models/offer.rb"} })
	if q := r.askMerge(false, nil); q.State != registry.RequestDone {
		t.Fatalf("magnum merge-parent --yes: %s %q", q.State, q.Result)
	}
	r.untilTurn()
	in := r.input()
	if !in.MergeOnly || in.OwnPR || in.ReviewURL != "" || in.ReviewFile != "" || in.HoldPush || in.ConflictSHA != parentTipSHA {
		t.Fatalf("the merge's prompt = %+v, want the merge alone, not held", in)
	}
	if s := r.rt.fixerStarts(); len(s) != 1 || s[0].External != "" {
		t.Fatalf("the fixer starts %+v, want one with no other reviewer's file", s)
	}
	w := r.shopWork()
	_, run := r.turnOf(w.ID)
	r.mu.Lock()
	r.head = fixerMerge
	r.mu.Unlock()
	r.report(run, []string{fixerMerge[:7]})
	r.setPRHead(fixerMerge, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	r.fixTick()
	if got := r.shopWork(); got.Phase != registry.PRWorkIdle || !slices.ContainsFunc(got.Pushed, func(p fixwork.CIPush) bool { return p.Head == fixerMerge }) {
		t.Fatalf("after the push the work is %s with pushed %+v, want idle with the push", got.Phase, got.Pushed)
	}
	if evs := r.eventsWith("fix.ended", "the merge of the parent ends: fx-fixer merged the parent and pushed it: the head is d3d3d3d"); len(evs) != 1 {
		t.Fatalf("fix.ended %+v", r.events(0, "fix.ended"))
	}
	if reqs := r.reqs.ofKind("review"); len(reqs) != 0 {
		t.Fatalf("review requests %+v, want none", reqs)
	}
	if cs, err := r.reg.WorkCycles(r.ctx, w.ID); err != nil || len(cs) != 0 {
		t.Fatalf("review cycles %+v, %v; want none for a merge alone", cs, err)
	}
	if _, pushes := r.git.made(); len(pushes) != 0 {
		t.Fatalf("the daemon pushed %v; the fixer's push is the one", pushes)
	}
}

// A merge of the parent is refused where it cannot run, nothing queued: a
// PR not handed over, a fixer that is no fixer App, a fork, a PR not open
// or with a round of magnum's in flight, an unknown branch or base, a
// branch the bot never pushes to, a loop at work and a drain.
func TestAMergeOfTheParentIsRefusedWhereItCannotRun(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		edit       func(r *parentRig)
	}{
		{"a PR magnum fixes", "magnum fixes example/shop#7: hand it over first", func(r *parentRig) {
			r.fixes.mu.Lock()
			delete(r.fixes.owners, shopPR)
			r.fixes.mu.Unlock()
		}},
		{"a gh fixer", "magnum merges a PR's parent as a fixer App, and the fix role's identity zhuravel is not one", func(r *parentRig) {
			r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "zhuravel"
		}},
		{"a fork", "the head lives in a fork magnum cannot push to", func(r *parentRig) {
			r.fixes.setCI(func(c *FixCIPR) { c.PR.IsCrossRepo = true })
		}},
		{"a PR not open", "example/shop#7 is not open (GitHub MERGED): nothing to merge", func(r *parentRig) {
			r.fixes.setCI(func(c *FixCIPR) { c.PR.GHState = store.GHMerged })
		}},
		{"a round in flight", "example/shop#7: a round is already in progress (reviewing)", func(r *parentRig) {
			r.fixes.setCI(func(c *FixCIPR) { c.PR.State = store.PRReviewing })
		}},
		{"an unknown branch", "example/shop#7: its branch is not known yet", func(r *parentRig) {
			r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadRef = nil })
		}},
		{"an unknown base", "example/shop#7: no parent merge: the PR's base branch is not known yet", func(r *parentRig) {
			r.fixes.setCI(func(c *FixCIPR) { c.PR.BaseRef = nil })
		}},
		{"the default branch", "example/shop#7: magnum never pushes to main (master, main, the default branch or the PR's base)", func(r *parentRig) {
			r.onBranch("main", "main")
		}},
		{"a loop at work", "a fix loop is at work on example/shop#7", func(r *parentRig) {
			w := r.shopWork()
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, registry.PRWorkFixing, func(u *registry.PRWorkUpdate) { u.Set("cycle", 1) }); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"a drain", "the factory daemon drains for a restart: ask again after it", func(r *parentRig) { r.e.draining.Store(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := merging(t)
			r.git.set(func(g *fakeMergeGit) { g.behind = true })
			tc.edit(r)
			for _, dry := range []bool{true, false} {
				q := r.askMerge(dry, nil)
				if q.State != registry.RequestFailed || !strings.Contains(q.Result, tc.want) {
					t.Fatalf("dry %v: %s %q, want refused with %q", dry, q.State, q.Result, tc.want)
				}
			}
			if commits, pushes := r.git.made(); len(commits)+len(pushes) != 0 {
				t.Fatalf("merged %v %v", commits, pushes)
			}
		})
	}
}

// A merge bound to its question merges what it asked about: the y sends
// the plan back, the request checks it against the plan now, the loop
// carries the binding to its step, which fetches again after the claim
// and merges the tip the question named.
func TestAMergeBoundToItsQuestionMergesWhatItAskedAbout(t *testing.T) {
	r := merging(t)
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	plan := r.mergePlan()
	q := r.askMerge(false, &plan.Asked)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "magnum merges master at c0c0c0c into fix-totals") {
		t.Fatalf("the bound y: %s %q", q.State, q.Result)
	}
	r.untilTurn()
	r.wantParentMerged(headA, "/state/gh/fixer-app")
}

// A merge bound to its question is refused when what it asked about moved
// before the request: the head, the base, its tip or the conflicts;
// nothing is queued and nothing merged.
func TestAMergeBoundToItsQuestionIsRefusedWhenWhatItAskedAboutMoved(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		move       func(r *parentRig)
	}{
		{"the head", "its head moved from aaaaaaa to bbbbbbb", func(r *parentRig) { r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = headB }) }},
		{"the base", "its base moved from master to release", func(r *parentRig) { r.fixes.setCI(func(c *FixCIPR) { c.PR.BaseRef = new("release") }) }},
		{"the tip", "master moved from c0c0c0c to bbbbbbb", func(r *parentRig) { r.git.set(func(g *fakeMergeGit) { g.tip = headB }) }},
		{"the conflicts", "the merge conflicts in 1 files now, and you were asked about 0", func(r *parentRig) {
			r.git.set(func(g *fakeMergeGit) { g.conflicts = []string{"app/models/offer.rb"} })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := merging(t)
			r.git.set(func(g *fakeMergeGit) { g.behind = true })
			plan := r.mergePlan()
			tc.move(r)
			q := r.askMerge(false, &plan.Asked)
			if q.State != registry.RequestFailed || !strings.Contains(q.Result, tc.want) || !strings.Contains(q.Result, "nothing was done") {
				t.Fatalf("%s %q, want refused with %q", q.State, q.Result, tc.want)
			}
			r.untilTurn()
			if commits, pushes := r.git.made(); len(commits)+len(pushes) != 0 {
				t.Fatalf("merged %v %v", commits, pushes)
			}
		})
	}
}

// A merge whose base moves after its request and before its step (minutes
// later, after the claim) merges nothing: the step's fetch finds another
// tip than the question named, and the loop ends quietly (fix.ended,
// "nothing was merged").
func TestAMergeWhoseBaseMovesBeforeItsJobMergesNothing(t *testing.T) {
	r := merging(t)
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	plan := r.mergePlan()
	if q := r.askMerge(false, &plan.Asked); q.State != registry.RequestDone {
		t.Fatalf("the bound y: %s %q", q.State, q.Result)
	}
	r.git.set(func(g *fakeMergeGit) { g.tip = headB })
	r.untilTurn()
	if commits, pushes := r.git.made(); len(commits)+len(pushes) != 0 {
		t.Fatalf("merged %v %v", commits, pushes)
	}
	if evs := r.eventsWith("fix.ended", "example/shop#7: master moved from c0c0c0c to bbbbbbb since you asked: nothing was merged; ask again"); len(evs) != 1 {
		t.Fatalf("fix.ended %+v", r.events(0, "fix.ended"))
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkIdle {
		t.Fatalf("the merge's work is %s, want idle", w.Phase)
	}
}

// handedConflict asks a merge of the shop PR's parent that conflicts and
// whose fixer's merge (fixerMerge) carries the base's workflow files, so
// `magnum push` hands it to magnum: GitHub stays at the head the fixer
// started from. It returns the fixer's run, its report written.
func (r *parentRig) handedConflict(asked *FixAsked) string {
	r.t.Helper()
	r.git.set(func(g *fakeMergeGit) { g.conflicts, g.workflows = []string{"app/models/offer.rb"}, ciYML })
	if q := r.askMerge(false, asked); q.State != registry.RequestDone {
		r.t.Fatalf("magnum merge-parent: %s %q", q.State, q.Result)
	}
	r.untilTurn()
	_, run := r.turnOf(r.shopWork().ID)
	r.mu.Lock()
	r.head = fixerMerge
	r.mu.Unlock()
	r.report(run, []string{fixerMerge[:7]})
	r.rt.endFixer(run, store.RunEnded, "", false)
	return run
}

// The fixer's resolved merge that `magnum push` handed over (its workflow
// files are the base's, which the pane's token may not push) is pushed by
// the daemon at the settle, off the loop: the base fetched again, the push
// with its own Workflows token and a lease on the head the fixer started
// from, released after it, fix.parent_pushed; the settle then confirms it
// as any push, and the merge's loop ends.
func TestTheFixersMergeThatMagnumPushHandedOverIsPushedByTheDaemon(t *testing.T) {
	r := merging(t)
	r.handedConflict(nil)
	fetches := len(r.git.fetched())
	r.fixTick()
	r.fixTick()
	if f := r.git.fetched(); len(f) != fetches+1 || f[len(f)-1] != "/clones/shop:master" {
		t.Errorf("fetches = %v, want the settle's fetch of master", f)
	}
	_, pushes := r.git.made()
	if want := fmt.Sprintf("example/shop:%s:fix-totals:%s:/state/gh/fixer-app+GH_TOKEN", fixerMerge, headA); !slices.Equal(pushes, []string{want}) {
		t.Fatalf("pushes = %q, want %q", pushes, want)
	}
	if r.pushes.released != 1 {
		t.Errorf("the Workflows token was released %d times, want once", r.pushes.released)
	}
	if evs := r.eventsWith("fix.parent_pushed", "magnum pushed fx-fixer's merge of master at c0c0c0c into example/shop#7 as fixer-app[bot] with Workflows"); len(evs) != 1 {
		t.Errorf("fix.parent_pushed %+v", r.events(0, "fix.parent_pushed"))
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkIdle {
		t.Errorf("the merge's loop is %s, want ended", w.Phase)
	}
}

// Without Workflows on the App the handed merge is not pushed: the loop
// needs you, with the merge by hand (GitHub offers no Update branch on a
// PR that conflicts with its base) or the grant and the merge asked again.
func TestTheFixersHandedMergeNeedsWorkflowsOnTheApp(t *testing.T) {
	r := merging(t)
	r.pushes.workflowsErr = identity.ErrWorkflowsNotGranted
	r.handedConflict(nil)
	r.fixTick()
	r.fixTick()
	if _, pushes := r.git.made(); len(pushes) != 0 {
		t.Fatalf("pushes = %v, want none", pushes)
	}
	const want = "fix: magnum did not push fx-fixer's merge of the parent of example/shop#7: the merge of master at c0c0c0c brings its workflow " +
		"changes (1 file): needs Workflows on the App (fixer-app[bot] lacks it); merge master into fix-totals by hand and resolve " +
		"app/models/offer.rb (GitHub offers no Update branch on a conflict), or grant Workflows on the App and run `magnum merge-parent " +
		"example/shop#7` again"
	if a := r.reqs.attentions(t); len(a) != 1 || a[0].Why != want {
		t.Fatalf("attention %+v, want %q", a, want)
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkHeld {
		t.Fatalf("the loop is %s, want held for you", w.Phase)
	}
}

// The settle pushes a merge a fixer handed over with the daemon's Workflows
// token, and the fixer's pane can write the checkout's git: its refs, its
// commits and who they say they are by. So the merge is checked against
// GitHub: one merge, by the bot, into the head GitHub still has, of the
// base's tip; any other merge is not pushed, and no token is minted.
func TestAHandedMergeIsCheckedAgainstTheBaseAsGitHubHasIt(t *testing.T) {
	bot := func(parents ...string) gitx.CommitIdentity {
		return gitx.CommitIdentity{SHA: fixerMerge, Parents: parents, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail}
	}
	foreign := bot(headA, parentTipSHA)
	foreign.AuthorEmail = "alice@example.com"
	committer := bot(headA, parentTipSHA)
	committer.CommitterEmail = "alice@example.com"
	for _, tc := range []struct {
		name   string
		chain  []gitx.CommitIdentity
		moved  bool
		reason string // "": not taken as a handed merge
	}{
		{name: "a branch that moved on GitHub", chain: []gitx.CommitIdentity{bot(headA, parentTipSHA)}, moved: true},
		{name: "another author", chain: []gitx.CommitIdentity{foreign}},
		{name: "another committer", chain: []gitx.CommitIdentity{committer}},
		{name: "a merge into another commit", chain: []gitx.CommitIdentity{bot(headB, parentTipSHA)}},
		{name: "a commit off the base as GitHub has it", chain: []gitx.CommitIdentity{bot(headA, headB)},
			reason: "bbbbbbb is not on master as GitHub has it (its tip is c0c0c0c)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := merging(t)
			r.handedConflict(nil)
			r.git.set(func(g *fakeMergeGit) {
				g.chain = tc.chain
				if tc.reason != "" {
					g.notOnTip = headB
				}
			})
			if tc.moved {
				r.setPRHead(headB, nil)
			}
			for range 3 {
				r.fixTick()
			}
			if _, pushes := r.git.made(); len(pushes) != 0 {
				t.Fatalf("pushes = %v, want none", pushes)
			}
			if r.pushes.released != 0 {
				t.Fatalf("Workflows tokens minted: %d", r.pushes.released)
			}
			if tc.reason != "" {
				if a := r.reqs.attentions(t); len(a) != 1 || !strings.Contains(a[0].Why, tc.reason) {
					t.Fatalf("attention %+v, want %q", a, tc.reason)
				}
			}
		})
	}
}

// A bound merge's handed merge of another tip than the question named is
// not pushed: nobody was asked about it; the loop needs you with the merge
// by hand.
func TestABoundMergesHandedMergeOfAnotherTipIsNotPushed(t *testing.T) {
	r := merging(t)
	r.git.set(func(g *fakeMergeGit) { g.conflicts, g.workflows = []string{"app/models/offer.rb"}, ciYML })
	plan := r.mergePlan()
	r.handedConflict(&plan.Asked)
	r.git.set(func(g *fakeMergeGit) {
		g.chain = []gitx.CommitIdentity{{SHA: fixerMerge, Parents: []string{headA, headB}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail}}
	})
	r.fixTick()
	r.fixTick()
	if _, pushes := r.git.made(); len(pushes) != 0 {
		t.Fatalf("pushes = %v, want none", pushes)
	}
	if a := r.reqs.attentions(t); len(a) != 1 || !strings.Contains(a[0].Why, "it merges master at bbbbbbb, not the tip c0c0c0c you were asked about") {
		t.Fatalf("attention %+v", a)
	}
}

// The daemon's Workflows token carries the merge alone (U3 of T4c.1's
// brief check): a push of the fixer's commits on top of its merge of a
// base that brings workflow changes, which `magnum push` hands over (a held
// cycle's push turn after a conflict), is no handed merge: nothing is
// pushed, no token is minted, and the loop needs you with the merge by
// hand.
func TestAHandedPushOfFixesBesideTheMergeIsNeverPushedWithTheWorkflowsToken(t *testing.T) {
	r := merging(t)
	r.handedConflict(nil)
	r.mu.Lock()
	r.head = fixerFix
	r.mu.Unlock()
	_, run := r.turnOf(r.shopWork().ID)
	r.report(run, []string{fixerFix[:7], fixerMerge[:7]})
	r.git.set(func(g *fakeMergeGit) {
		g.chain = []gitx.CommitIdentity{{SHA: fixerFix, Parents: []string{fixerMerge}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail},
			{SHA: fixerMerge, Parents: []string{headA, parentTipSHA}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail}}
	})
	r.fixTick()
	r.fixTick()
	if _, pushes := r.git.made(); len(pushes) != 0 || r.pushes.released != 0 {
		t.Fatalf("pushes %v, tokens %d; want none", pushes, r.pushes.released)
	}
	want := "its push carries 1 commit beside its merge of master, and the merge brings workflow changes (1 file), which magnum pushes " +
		"with its own Workflows token for the merge alone; merge master into fix-totals by hand"
	if a := r.reqs.attentions(t); len(a) != 1 || !strings.Contains(a[0].Why, want) {
		t.Fatalf("attention %+v, want %q", a, want)
	}
}

var _ = errors.New
