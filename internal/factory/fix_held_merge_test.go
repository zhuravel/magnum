package factory

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
)

// The ports of the engine's fix_held_merge_test.go: the merge of the parent
// the factory holds for your y (fix_held_merge.go, fix_held_push.go).

const (
	// heldRemerge and heldPlain are held-merge.diff's two parts: how the
	// fixer resolved ci.yml's conflict, and what the push changes in the
	// workflow files against the PR's head. The PR (-race) and the base
	// (-shuffle=on) changed one step, and the fixer kept both sides, a
	// blended resolution `magnum push` hands over (the switch day's sandbox,
	// 2026-11-17).
	heldRemerge = "diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml\nremerge CONFLICT (content): Merge conflict in .github/workflows/ci.yml\n" +
		"-<<<<<<< aaaaaaa\n-      - run: go test -race ./...\n-=======\n-      - run: go test -shuffle=on ./...\n->>>>>>> c0c0c0c\n" +
		"+      - run: go test -race -shuffle=on ./...\n"
	heldPlain = "diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml\n-      - run: go test -race ./...\n" +
		"+      - run: go test -race -shuffle=on ./...\n" +
		"diff --git a/.github/workflows/pronto.yml b/.github/workflows/pronto.yml\n-on: push\n+on: pull_request\n"
	// heldHeader is held-merge.diff's first line: the merge it shows.
	heldHeader = "Held merge " + fixerMerge + ": fx-fixer's merge of master at c0c0c0c into the PR's head aaaaaaa.\n"
	// heldAttention is the shop PR's attention while fx-fixer's merge is held.
	heldAttention = "fix: merge ready: fx-fixer merged master at c0c0c0c and resolved 5 conflicts. It changes .github/workflows/ci.yml and " +
		"pronto.yml. fixer-app[bot] pushes it only after your y: P asks (e shows held-merge.diff)."
	// heldPushing is the answer to the y that pushes the shop PR's held merge.
	heldPushing = "pushing fx-fixer's merge d3d3d3d of master at c0c0c0c into fix-totals as fixer-app[bot] with the Workflows token; " +
		"`magnum fix --stop example/shop#7` stops it"
	// heldPlanWords are the plan of the push of the shop PR's held merge.
	heldPlanWords = "would merge the parent of example/shop#7: magnum pushes fx-fixer's merge d3d3d3d of master at c0c0c0c into fix-totals as " +
		"fixer-app[bot] with the Workflows token; it changes .github/workflows/ci.yml and pronto.yml (held-merge.diff)"
	// heldMovedTip is master's tip after a force-push: c0c0c0c is not on it.
	heldMovedTip = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
)

// heldConflicts makes the fixer's merge resolve five conflicts, two in
// workflow files both the base and the PR changed, and keep the PR's own
// workflow changes: pushMerge refuses it for those alone.
func (r *parentRig) heldConflicts() {
	r.git.set(func(g *fakeMergeGit) {
		g.conflicts = []string{".github/workflows/ci.yml", ".github/workflows/pronto.yml", "app/a.rb", "app/b.rb", "app/c.rb"}
		g.workflows = []string{".github/workflows/ci.yml", ".github/workflows/pronto.yml"}
		g.own = []string{".github/workflows/ci.yml"}
		g.remerge = map[string]string{fixerMerge: heldRemerge}
		g.plain = heldPlain
		g.parents = map[string][]string{fixerMerge: {headA, parentTipSHA}}
	})
}

// handHeld asks a merge of the shop PR's parent (bound to asked; nil:
// --yes) whose conflicts the fixer resolves (heldConflicts set them), and
// whose resolved merge fixerMerge `magnum push` hands over: GitHub stays
// at the head the fixer started from. It returns the fixer's run.
func (r *parentRig) handHeld(asked *FixAsked) string {
	r.t.Helper()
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

// holdMerged runs your merge of the shop PR's parent to its end: the fixer
// resolves the conflicts and hands its merge over, and the factory holds
// it for your y.
func holdMerged(t *testing.T) *parentRig {
	t.Helper()
	r := merging(t)
	r.heldConflicts()
	r.handHeld(nil)
	r.fixTick()
	r.fixTick()
	if _, ok := r.heldRecord(); !ok {
		t.Fatalf("no held merge; events %+v", r.events(0, ""))
	}
	return r
}

// heldRecord is the shop PR's held merge as its record reads (ok false:
// none).
func (r *parentRig) heldRecord() (fixwork.HeldMerge, bool) {
	r.t.Helper()
	read, ok := r.e.heldMergeOf(r.shopWork())
	return read.h, ok
}

// heldRaw is the shop PR's held merge's record as stored ("" for none).
func (r *parentRig) heldRaw() string {
	b, err := os.ReadFile(r.e.heldPath(r.shopWork()))
	if err != nil {
		return ""
	}
	return string(b)
}

// setHeld writes the shop PR's held merge's record as edit changes it, as
// another build or another hold would have written it.
func (r *parentRig) setHeld(edit func(*fixwork.HeldMerge)) string {
	r.t.Helper()
	h, ok := r.heldRecord()
	if !ok {
		r.t.Fatal("no held merge to change")
	}
	edit(&h)
	if err := r.e.writeHeld(r.shopWork(), h); err != nil {
		r.t.Fatal(err)
	}
	return r.heldRaw()
}

// heldDiffPath is the shop PR's held-merge.diff.
func (r *parentRig) heldDiffPath() string { return r.e.heldDiffPath(r.shopWork()) }

// heldRefKey is how the fake git names the shop PR's held ref in the main
// clone.
func (r *parentRig) heldRefKey() string { return "/clones/shop " + factoryHeldRef(r.shopWork().ID) }

// wantNoPush fails when the factory pushed anything.
func (r *parentRig) wantNoPush() {
	r.t.Helper()
	if _, pushes := r.git.made(); len(pushes) != 0 {
		r.t.Errorf("pushes = %v, want none", pushes)
	}
}

// wantNoHeld fails unless the shop PR has no held merge: no record, no
// ref, no held-merge.diff.
func (r *parentRig) wantNoHeld() {
	r.t.Helper()
	if h, ok := r.heldRecord(); ok {
		r.t.Errorf("the held merge stayed: %+v", h)
	}
	if refs := r.git.heldRefs(); len(refs) != 0 {
		r.t.Errorf("held refs = %v, want none", refs)
	}
	if _, err := os.Stat(r.heldDiffPath()); !errors.Is(err, fs.ErrNotExist) {
		r.t.Errorf("held-merge.diff stayed: %v", err)
	}
}

// wantDropped fails unless the shop PR's held merge is gone with a
// fix.held_dropped event that says why.
func (r *parentRig) wantDropped(why string) {
	r.t.Helper()
	r.wantNoHeld()
	if evs := r.eventsWith("fix.held_dropped", why); len(evs) != 1 {
		r.t.Errorf("fix.held_dropped %+v, want one that says %q", r.events(0, "fix.held_dropped"), why)
	}
}

// lastAttention is the last attention the factory asked magnum to raise
// or lift on the shop PR ("" for none).
func (r *parentRig) lastAttention() fixwork.AttentionPayload {
	r.t.Helper()
	a := r.reqs.attentions(r.t)
	if len(a) == 0 {
		return fixwork.AttentionPayload{}
	}
	return a[len(a)-1]
}

// heldPlan asks the plan of P on the shop PR and returns it.
func (r *parentRig) heldPlan() FixPlan {
	r.t.Helper()
	return r.mergePlan()
}

// heldY sends the y bound to asked and waits for the push off the loop to
// end and the loop to take it.
func (r *parentRig) heldY(asked FixAsked) registry.Request {
	r.t.Helper()
	q := r.askMerge(false, &asked)
	r.e.waitBackground()
	r.fixTick()
	return q
}

// The bug the engine had: your merge of the parent conflicted in five
// files, two of them workflow files both the base and the PR changed; the
// fixer resolved them and `magnum push` handed the merge over, which
// pushMerge refuses for the PR's own workflow changes. The factory holds
// it for your y: a ref under refs/magnum/factory-held/<pr_work id> in the
// main clone keeps it, held-merge.json records it, held-merge.diff (0600,
// in the PR work's folder) names the merge and shows how the fixer resolved
// the workflow files' conflicts, then what the push changes in them;
// nothing is pushed (the hold mints one Workflows token to see that the App
// can, and releases it); the loop ends needing you with "merge ready", the
// files, the bot and that P asks. The merge resolves one step of ci.yml
// that the PR and the base both changed by keeping both sides, the blended
// merge `magnum push` hands over since 2026-11-17 (it refused it before, so
// no such merge reached the hold): held-merge.diff shows that resolution.
func TestAHandedMergeThatKeepsThePRsOwnWorkflowChangesIsHeldForYourY(t *testing.T) {
	r := holdMerged(t)
	r.wantNoPush()
	if r.pushes.released != 1 {
		t.Errorf("Workflows tokens released %d, want the hold's one", r.pushes.released)
	}
	if refs := r.git.heldRefs(); refs[r.heldRefKey()] != fixerMerge || len(refs) != 1 {
		t.Errorf("held refs = %v, want %s at %s", refs, r.heldRefKey(), fixerMerge)
	}
	h, _ := r.heldRecord()
	switch {
	case h.Merge != fixerMerge || h.Head != headA || h.Base != "master" || h.Tip != parentTipSHA || h.Conflicts != 5:
		t.Errorf("held = %+v, want %s merging master at %s into %s, 5 conflicts", h, fixerMerge, parentTipSHA, headA)
	case !slices.Equal(h.Workflows, []string{".github/workflows/ci.yml", ".github/workflows/pronto.yml"}) || h.Findings:
		t.Errorf("held = %+v, want ci.yml and pronto.yml and no findings", h)
	case h.Repo != "example/shop" || h.Number != 7 || h.Role != "fx-fixer" || h.Login != "fixer-app[bot]" || h.Identity != "fixer-app" ||
		h.Clone != "/clones/shop" || h.Diff != r.heldDiffPath() || h.Attention != heldAttention || h.At.IsZero():
		t.Errorf("held = %+v", h)
	}
	b, err := os.ReadFile(r.heldDiffPath())
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); got != heldHeader+heldRemerge+heldPlain {
		t.Errorf("held-merge.diff = %q, want the merge's line, the remerge diff, then the push's workflow diff", got)
	}
	if fi, err := os.Stat(r.heldDiffPath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("held-merge.diff's mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
	if a := r.lastAttention(); !a.Raise || a.Why != heldAttention || a.Cause != causeNeedsYou {
		t.Errorf("attention %+v, want %q raised", a, heldAttention)
	}
	if evs := r.eventsWith("fix.merge_held", "keeps the PR's own workflow changes (.github/workflows/ci.yml)"); len(evs) != 1 {
		t.Errorf("fix.merge_held %+v", r.events(0, "fix.merge_held"))
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkHeld {
		t.Errorf("the merge's loop is %s, want held for you", w.Phase)
	}
	if rel := r.copies.fix.released; len(rel) == 0 {
		t.Error("the merge's checkout was not let go: the hold outlives it in the main clone")
	}
}

// An App without Workflows would hold a merge it could never push: the
// hold mints the Workflows token first, and when GitHub refuses it, nothing
// is held, and the PR needs you as before: merge by hand, or grant
// Workflows on the App and ask again.
func TestAnAppWithoutWorkflowsHoldsNoMergeItCannotPush(t *testing.T) {
	r := merging(t)
	r.heldConflicts()
	r.pushes.workflowsErr = identity.ErrWorkflowsNotGranted
	r.handHeld(nil)
	r.fixTick()
	r.fixTick()
	r.wantNoPush()
	r.wantNoHeld()
	got := r.lastAttention().Why
	for _, want := range []string{"fix: magnum did not push fx-fixer's merge of the parent of example/shop#7: ", "needs Workflows on the App",
		"merge master into fix-totals by hand", "or grant Workflows on the App and run `magnum merge-parent example/shop#7` again"} {
		if !strings.Contains(got, want) {
			t.Errorf("attention = %q, want it to say %q", got, want)
		}
	}
	if attention.MergeReady(got) {
		t.Errorf("attention = %q: merge ready for a merge the App cannot push", got)
	}
}

// A fix of findings' fixer merges the base before it fixes the findings,
// and `magnum push` hands that merge over alone: it is held the same way,
// and its attention says the findings wait for the next fix after the push.
func TestAFixRunsHeldMergeSaysTheFindingsWaitForTheNextFix(t *testing.T) {
	r := newParentRig(t)
	r.heldConflicts()
	w := r.start()
	if in := r.input(); in.ConflictSHA != parentTipSHA {
		t.Fatalf("the fix's prompt names no conflict: %+v", in)
	}
	_, run := r.turnOf(w.ID)
	r.mu.Lock()
	r.head = fixerMerge
	r.mu.Unlock()
	r.report(run, []string{fixerMerge[:7]})
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	r.fixTick()
	r.wantNoPush()
	if h, ok := r.heldRecord(); !ok || !h.Findings || h.Merge != fixerMerge {
		t.Fatalf("held = %+v, %v; want the merge, with findings waiting", h, ok)
	}
	if got, want := r.lastAttention().Why, heldAttention+" The findings wait for the next fix after the push."; got != want {
		t.Errorf("attention = %q, want %q", got, want)
	}
}

// The findings wait only after a fix of findings that did not start for
// the merge alone: not a merge of the parent, a CI fix's first cycle or a
// fix of a conflict alone, whose fixers merge the base too.
func TestOnlyAFixOfFindingsSaysTheFindingsWait(t *testing.T) {
	for _, c := range []struct {
		name  string
		cycle int
		l     fixLoop
		want  bool
	}{
		{"a fix of findings", 1, fixLoop{}, true},
		{"a fix of a conflict alone", 1, fixLoop{ForMerge: &fixwork.Conflict{SHA: parentTipSHA}}, false},
		{"a merge of the parent", 1, fixLoop{Mode: FixModeMerge}, false},
		{"a CI fix", 1, fixLoop{CIHead: headA}, false},
		{"a CI fix's next cycle, on the re-review's findings", 2, fixLoop{CIHead: headA}, true},
	} {
		if got := heldFindings(registry.PRWork{Cycle: c.cycle}, c.l); got != c.want {
			t.Errorf("%s: findings %v, want %v", c.name, got, c.want)
		}
	}
}

// A merge whose workflow files merged without a conflict (git's own merge
// of them is what the fixer committed) has no remerge diff there:
// held-merge.diff says so in one line after the merge's, then shows the
// push's plain workflow diff.
func TestAHeldMergeWithNoConflictInAWorkflowFileWritesOneLineThenThePlainDiff(t *testing.T) {
	r := merging(t)
	r.heldConflicts()
	r.git.set(func(g *fakeMergeGit) { g.remerge = map[string]string{fixerMerge: ""} })
	r.handHeld(nil)
	r.fixTick()
	r.fixTick()
	b, err := os.ReadFile(r.heldDiffPath())
	if err != nil {
		t.Fatal(err)
	}
	const line = "No conflict in a workflow file was resolved: the workflow changes come unchanged from master and the PR.\n"
	if got := string(b); got != heldHeader+line+heldPlain {
		t.Errorf("held-merge.diff = %q, want %q", got, heldHeader+line+heldPlain)
	}
}

// Workflow content an agent wrote reaches a pager that runs with LESS=R:
// held-merge.diff escapes every control character but tab and newline and
// the bidi and invisible format characters ("Trojan Source"), so none hides
// or reorders a line you read before the y.
func TestHeldMergeDiffEscapesTheControlsThatCouldHideALine(t *testing.T) {
	r := merging(t)
	r.heldConflicts()
	r.git.set(func(g *fakeMergeGit) {
		g.remerge = map[string]string{fixerMerge: "+run: deploy\x1b[2K\r+run: echo ok\x7f\t# tab\n+if: ${{ github.actor == 'alice' \u202e && true }}\u2066\u200b\ufeff\n" +
			"+run: curl 10.0.\u061c0.1\u061c\u2028\n"}
	})
	r.handHeld(nil)
	r.fixTick()
	r.fixTick()
	b, err := os.ReadFile(r.heldDiffPath())
	if err != nil {
		t.Fatal(err)
	}
	if want := heldHeader + "+run: deploy\\x1b[2K\\x0d+run: echo ok\\x7f\t# tab\n+if: ${{ github.actor == 'alice' \\u202e && true }}\\u2066\\u200b\\ufeff\n" +
		"+run: curl 10.0.\\u061c0.1\\u061c\\u2028\n" + heldPlain; string(b) != want {
		t.Errorf("held-merge.diff = %q, want %q", b, want)
	}
}

// P on a held merge: the dry run plans its push, naming the merge, the bot,
// the token and the workflow files, and binds it to the merge besides the
// head and the tip; the y bound to that plan starts the push off the loop
// in phase pushing and answers so. The push goes with the fixer App's own
// Workflows token (released after) and a lease on the head, from the main
// clone that holds the merge, after a fetch of the base. Then the record,
// the ref and held-merge.diff go, the PR work's head and pushed heads are
// the merge, its CI starts after the grace, fix.parent_pushed and the
// merge's fix.ended say so, and the attention is lifted.
func TestPOnAHeldMergePushesItWithTheWorkflowsTokenAfterTheBoundY(t *testing.T) {
	r := holdMerged(t)
	fetchesBefore := len(r.git.fetched())
	plan := r.heldPlan()
	a := plan.Asked
	if plan.Text != heldPlanWords {
		t.Errorf("the plan = %q, want %q", plan.Text, heldPlanWords)
	}
	if a.Merge != fixerMerge || a.Head != headA || a.Base != "master" || a.Tip != parentTipSHA || a.Conflicts != 5 || !a.At.Equal(r.clock.Now()) {
		t.Errorf("the plan asks about %+v, want the held merge %s", a, fixerMerge)
	}
	r.wantNoPush()
	r.clock.Add(9 * time.Minute)
	q := r.askMerge(false, &a)
	if q.State != registry.RequestDone || q.Result != heldPushing {
		t.Fatalf("%s %q, want done %q", q.State, q.Result, heldPushing)
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkPushing || w.LeaseHolder != r.e.fixHolder {
		t.Errorf("the push's work is %s under %q, want pushing under the factory's lease", w.Phase, w.LeaseHolder)
	}
	r.e.waitBackground()
	r.fixTick()
	_, pushes := r.git.made()
	if push := fmt.Sprintf("example/shop:%s:fix-totals:%s:/state/gh/fixer-app+GH_TOKEN", fixerMerge, headA); !slices.Equal(pushes, []string{push}) {
		t.Errorf("pushes = %q, want %q", pushes, push)
	}
	if dirs := r.git.pushDirs; !slices.Equal(dirs, []string{"/clones/shop"}) {
		t.Errorf("pushed from %q, want the main clone that holds the merge", dirs)
	}
	if r.pushes.released != 2 {
		t.Errorf("Workflows tokens released %d, want the hold's and the push's", r.pushes.released)
	}
	if f := r.git.fetched(); len(f) != fetchesBefore+1 || f[len(f)-1] != "/clones/shop:master" {
		t.Errorf("fetches = %v, want the push's of master into the main clone alone", f[fetchesBefore:])
	}
	r.wantNoHeld()
	w := r.shopWork()
	if w.Head != fixerMerge || !slices.ContainsFunc(w.Pushed, func(p fixwork.CIPush) bool { return p.Head == fixerMerge }) || w.Phase != registry.PRWorkIdle {
		t.Errorf("the work is %s at %s with pushed %+v, want idle at the merge, pushed", w.Phase, w.Head, w.Pushed)
	}
	if b, err := os.ReadFile(filepath.Join(r.layout.FactoryPRWork("example/shop", 7), ciPushedFile)); err != nil ||
		!strings.Contains(string(b), fixerMerge) || !strings.Contains(string(b), `"from":"`+headA) {
		t.Errorf("the push for its CI: %s, %v", b, err)
	}
	if evs := r.eventsWith("fix.parent_pushed", "magnum pushed fx-fixer's merge d3d3d3d of master at c0c0c0c into example/shop#7 as fixer-app[bot] "+
		"with Workflows after your y"); len(evs) != 1 {
		t.Errorf("fix.parent_pushed %+v", r.events(0, "fix.parent_pushed"))
	}
	if evs := r.eventsWith("fix.ended", "the merge of the parent ends: magnum pushed"); len(evs) != 1 {
		t.Errorf("fix.ended %+v", r.events(0, "fix.ended"))
	}
	if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
		t.Errorf("a pushed merge was reported dropped: %+v", evs)
	}
	if a := r.lastAttention(); a.Raise || a.Why != heldAttention {
		t.Errorf("the last attention request %+v, want the merge's lifted", a)
	}
}

// The y of a held merge's push is bound. A y whose question named another
// merge than the factory holds, or that is 10 minutes old, is refused and
// the merge stays held. The plan the y is checked against reads GitHub: a
// head that moved there drops the merge, and the y is refused as one that
// named a merge the factory no longer holds. The push, off the loop,
// pushes nothing when the base's tip moved so the held tip is not on the
// base as GitHub has it: the merge is dropped, and fix.failed says why.
func TestAHeldMergesPushIsRefusedWhenWhatItsYAskedAboutMoved(t *testing.T) {
	for _, tc := range []struct {
		name    string
		move    func(r *parentRig, asked *FixAsked)
		want    string // the request's refusal, or, after the push started, fix.failed's words
		started bool
		held    bool
	}{
		{name: "the head", move: func(r *parentRig, _ *FixAsked) { r.details.set(func(d *fakeDetails) { d.head = headB }) },
			want: "example/shop#7: the question named the held merge d3d3d3d, which the factory no longer holds"},
		{name: "the held merge", move: func(_ *parentRig, asked *FixAsked) { asked.Merge = "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0" },
			want: "example/shop#7: the factory holds the merge d3d3d3d now, and you were asked about f0f0f0f since you asked: nothing was done", held: true},
		{name: "the base's tip", move: func(r *parentRig, _ *FixAsked) {
			gate := make(chan struct{})
			r.git.set(func(g *fakeMergeGit) { g.gates = map[string]chan struct{}{"fetch": gate} })
			var moved sync.WaitGroup
			moved.Go(func() { // the push's fetch: master is force-pushed meanwhile
				defer close(gate)
				for {
					// Not shopWork: its Fatal is for the test's goroutine alone.
					w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
					switch {
					case r.ctx.Err() != nil: // the subtest ended first
						return
					case err != nil:
						r.t.Errorf("the shop PR's fix work: %v", err)
						return
					case w.Phase == registry.PRWorkPushing:
						r.details.set(func(d *fakeDetails) { d.tip = heldMovedTip })
						return
					}
					time.Sleep(time.Millisecond)
				}
			})
			r.t.Cleanup(moved.Wait) // the test's context has ended by then
		}, want: "example/shop#7: master moved on GitHub from c0c0c0c to d1d1d1d since magnum held the merge; magnum dropped the held merge: " +
			"nothing was pushed", started: true},
		{name: "the wait", move: func(r *parentRig, _ *FixAsked) { r.clock.Add(10 * time.Minute) },
			want: "example/shop#7: asked 10 minutes ago, longer than a y binds its plan (10 minutes): nothing was done", held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := holdMerged(t)
			asked := r.heldPlan().Asked
			tc.move(r, &asked)
			q := r.heldY(asked)
			if !tc.started {
				if q.State != registry.RequestFailed || !strings.Contains(q.Result, tc.want) {
					t.Errorf("%s %q, want failed %q", q.State, q.Result, tc.want)
				}
			} else if q.State != registry.RequestDone || q.Result != heldPushing {
				t.Errorf("%s %q, want the push started", q.State, q.Result)
			} else if evs := r.eventsWith("fix.failed", tc.want); len(evs) != 1 {
				t.Errorf("fix.failed %+v; want %q", r.events(0, "fix.failed"), tc.want)
			}
			r.wantNoPush()
			if _, held := r.heldRecord(); held != tc.held {
				t.Errorf("held = %v, want %v", held, tc.held)
			}
			if w := r.shopWork(); w.Phase == registry.PRWorkPushing {
				t.Error("the push's phase stayed")
			}
		})
	}
}

// The y could push as a bot the question did not name: a held merge whose
// fix identity is not the fixer's now (the config changed since the hold)
// is dropped when P plans, and a y bound to it pushes nothing.
func TestAHeldMergeIsNeverPushedAsAnotherBot(t *testing.T) {
	r := holdMerged(t)
	asked := r.heldPlan().Asked
	r.setHeld(func(h *fixwork.HeldMerge) { h.Identity = "other-app" })
	if q := r.heldY(asked); q.State != registry.RequestFailed || !strings.Contains(q.Result, "which the factory no longer holds") {
		t.Errorf("%s %q, want the y refused", q.State, q.Result)
	}
	r.wantNoPush()
	r.wantDropped("the fix identity is fixer-app now, not other-app")
}

// The paths of a held merge come from its PR work, never from what its
// record names: a record whose repository or number is not its PR's is
// dropped when P plans, and the plan is a new merge's.
func TestAHeldMergeWhoseRowNamesAnotherPRIsDropped(t *testing.T) {
	r := holdMerged(t)
	r.setHeld(func(h *fixwork.HeldMerge) { h.Number = 99 })
	r.git.set(func(g *fakeMergeGit) { g.conflicts = []string{"app/a.rb"} })
	if plan := r.heldPlan(); plan.Asked.Merge != "" {
		t.Errorf("the plan = %+v, want a new merge's", plan)
	}
	r.wantNoPush()
	r.wantDropped("its row names example/shop#99")
}

// A held merge needs your y on a terminal: --yes binds nothing and never
// pushes it, and neither does a merge bound to a plan that names no held
// merge (an agent's shell, a screen from before the held merge). Nothing
// is pushed, no fixer starts, and the merge stays held.
func TestYesAndAPlanThatNamesNoHeldMergeNeverPushIt(t *testing.T) {
	r := holdMerged(t)
	starts := len(r.rt.fixerStarts())
	const yes = "example/shop#7: the factory holds fx-fixer's merge d3d3d3d of master at c0c0c0c for your y on a terminal: `magnum merge-parent " +
		"example/shop#7` asks it (P on the screens); --yes binds nothing and never pushes a held merge: nothing was pushed"
	if q := r.askMerge(false, nil); q.State != registry.RequestFailed || q.Result != yes {
		t.Errorf("--yes: %s %q, want failed %q", q.State, q.Result, yes)
	}
	asked := r.heldPlan().Asked
	asked.Merge = ""
	const unnamed = "example/shop#7: the question named no held merge, and the factory holds fx-fixer's merge d3d3d3d of master at c0c0c0c " +
		"for your y: nothing was pushed; ask again (`magnum merge-parent example/shop#7`)"
	if q := r.heldY(asked); q.State != registry.RequestFailed || q.Result != unnamed {
		t.Errorf("a plan without the merge: %s %q, want failed %q", q.State, q.Result, unnamed)
	}
	r.wantNoPush()
	if r.pushes.released != 1 {
		t.Errorf("Workflows tokens released %d, want the hold's alone", r.pushes.released)
	}
	if _, ok := r.heldRecord(); !ok {
		t.Error("the held merge went")
	}
	if got := len(r.rt.fixerStarts()); got != starts {
		t.Errorf("fixer starts = %d, want %d", got, starts)
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkHeld {
		t.Errorf("the work is %s, want held for you", w.Phase)
	}
}

// heldDroppedNote is the shop PR's attention after a tick dropped its held
// merge because master's tip moved.
const heldDroppedNote = "fix: merge dropped: magnum dropped fx-fixer's held merge d3d3d3d of master at c0c0c0c: master moved on GitHub " +
	"from c0c0c0c to d1d1d1d; P merges the parent again"

// A held merge that went stale goes at the tick that sees it: the PR's
// head moved (someone pushed), its base moved (a retarget), its base's tip
// moved on GitHub (read as the poll identity no more often than magnum's
// poll), or it merged or closed. Its ref, its record and held-merge.diff
// go, fix.held_dropped says why, and the PR is told that the factory
// dropped it and that P merges the parent again, so a stale merge never
// comes back as "merge ready".
func TestAHeldMergeThatWentStaleIsDroppedAtThePoll(t *testing.T) {
	for _, tc := range []struct {
		name, why string
		move      func(r *parentRig)
		attention string // the PR's attention after the drop; "" for no check
	}{
		{name: "a push", why: "its head moved from aaaaaaa to bbbbbbb", move: func(r *parentRig) {
			r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = headB })
		}},
		{name: "a retarget", why: "its base moved from master to release", move: func(r *parentRig) {
			r.fixes.setCI(func(c *FixCIPR) { c.PR.BaseRef = new("release") })
		}},
		{name: "the base's tip", why: "master moved on GitHub from c0c0c0c to d1d1d1d", move: func(r *parentRig) {
			r.details.set(func(d *fakeDetails) { d.tip = heldMovedTip })
		}, attention: heldDroppedNote},
		{name: "a merge", why: "the PR merged", move: func(r *parentRig) { r.fixes.setCI(func(c *FixCIPR) { c.PR.GHState = store.GHMerged }) }},
		{name: "a close", why: "the PR closed", move: func(r *parentRig) { r.fixes.setCI(func(c *FixCIPR) { c.PR.GHState = store.GHClosed }) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := holdMerged(t)
			r.fixTick() // a tick that sees nothing moved keeps it
			if _, ok := r.heldRecord(); !ok {
				t.Fatal("a tick dropped a held merge that did not move")
			}
			tc.move(r)
			r.clock.Add(time.Minute) // the base's tip is due a read again
			r.fixTick()
			r.wantDropped(tc.why)
			if tc.attention == "" {
				return
			}
			if a := r.lastAttention(); !a.Raise || a.Why != tc.attention {
				t.Errorf("attention %+v, want %q raised", a, tc.attention)
			}
			if why := attention.Explain(attention.KindFix, tc.attention, "example/shop#7"); why.Fix != attention.MergeDroppedNext("example/shop#7") {
				t.Errorf("the next step = %q, want P", why.Fix)
			}
			if plan := r.heldPlan(); plan.Asked.Merge != "" || strings.Contains(plan.Text, "magnum pushes") {
				t.Errorf("a dropped merge was planned again: %+v", plan)
			}
		})
	}
}

// The base's tip is read on GitHub at the ticks no more often than magnum's
// poll interval, and not at all below the floor.
func TestAHeldMergesBaseTipIsReadNoMoreOftenThanMagnumsPoll(t *testing.T) {
	r := holdMerged(t)
	reads := func() int {
		r.details.mu.Lock()
		defer r.details.mu.Unlock()
		return len(r.details.reads)
	}
	r.clock.Add(r.cfg.Daemon.PollInterval.Duration) // the hold's ticks read it last
	before := reads()
	r.fixTick()
	r.fixTick()
	if got := reads() - before; got != 1 {
		t.Errorf("Details reads over two ticks within a poll interval = %d, want 1", got)
	}
	r.clock.Add(r.cfg.Daemon.PollInterval.Duration)
	r.fixTick()
	if got := reads() - before; got != 2 {
		t.Errorf("Details reads after a poll interval = %d, want 2", got)
	}
	r.cfg.GitHub.BudgetFloor = 500
	r.fixes.mu.Lock()
	r.fixes.lows["talkable-app"] = lowBudget(r.clock.Now())
	r.fixes.mu.Unlock()
	r.clock.Add(r.cfg.Daemon.PollInterval.Duration)
	r.fixTick()
	if got := reads() - before; got != 2 {
		t.Errorf("Details reads below the floor = %d, want none more", got)
	}
}

// lowBudget is magnum's record of the poll identity below the floor from
// now for 20 minutes.
func lowBudget(now time.Time) engine.GitHubLow {
	return engine.GitHubLow{Since: now, Remaining: 312, Limit: 5000, Floor: 500, Until: now.Add(20 * time.Minute)}
}
