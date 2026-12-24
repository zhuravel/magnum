package factory

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The commits a claim's switch, a release and a stop keep under
// refs/magnum/factory-kept/<N>/<sha> are recorded on the PR's work and
// named where you look: the stop's answer, fix.stopped, a fix.kept event
// under the PR's key and the look's ledger, which `magnum factory status`
// and the PR's card read. Before, the only record was a factory.fix_kept
// event of the agents store under the checkout's slot, which no command
// printed.

// keptRig is the fix loop of example/shop#5 in its local review, cycle 1 of
// 5, on real git: its per-PR checkout (pc) claimed at the PR's head, off the
// repository's main clone (clone), and an engine on those copies.
type keptRig struct {
	r      *copiesRig
	h      *harness
	w      registry.PRWork
	pc     FixCheckout
	origin string
	clone  string
	pr     PRRef
}

func newKeptRig(t *testing.T) *keptRig {
	t.Helper()
	r := newFixRig(t, 1, 0)
	k := &keptRig{r: r, origin: r.addShop(), clone: filepath.Join(r.root, "shop"), pr: PRRef{Repo: "example/shop", Number: 5}}
	head := r.pushPR(k.origin, 5, "fix.txt", "v1\n")
	w := r.prWork("example/shop", 5)
	k.pc = r.claimFix(w)
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, registry.PRWorkLocalReview, func(u *registry.PRWorkUpdate) {
		u.Set("head", head)
		u.Set("cap", 5)
	}); err != nil {
		t.Fatal(err)
	}
	k.w = r.work(w.ID)
	k.h = newHarness(t, func(d *Deps) {
		d.Registry, d.Copies, d.Clock, d.Magnum = r.reg, r.c, r.clock.Now, &fakeMagnum{}
	})
	return k
}

// kept is the ledger's list of the rig's PR work.
func (k *keptRig) kept() []fixwork.KeptCommit {
	k.r.t.Helper()
	return k.r.work(k.w.ID).Ledger.Kept
}

// The case that failed live: a loop in its local review with one commit of
// the fixer that is on no remote. `--off` says what still runs and names
// `magnum abort`; the abort's answer names the ref, the clone, how long the
// ref stays and `cherry-pick <sha>`; fix.stopped and a fix.kept event under
// the PR's key say the same, and the ledger lists the commit.
func TestTheStopOfALoopNamesTheCommitItKeptAndTheCommandThatTakesIt(t *testing.T) {
	k := newKeptRig(t)
	mine := k.r.commit(k.pc.Path, "fix.txt", "the fixer's\n")
	off, err := k.h.e.switchFix(k.h.ctx, FixSwitchPayload{PRRef: k.pr}, true)
	if want := "the factory starts no new fix of example/shop#5; the loop at work runs on (local_review, cycle 1 of 5): its local review, " +
		"push and re-review still finish, then it ends; `magnum abort example/shop#5` stops it now, before the push, and keeps the " +
		"fixer's commits"; err != nil || off != want {
		t.Fatalf("fix --off = %q, %v\nwant %q", off, err, want)
	}
	k.r.clock.Add(time.Minute)
	answer, err := k.h.e.stopFix(k.h.ctx, k.pr)
	if err != nil {
		t.Fatal(err)
	}
	ref := fixKeptRef(5, mine)
	words := fmt.Sprintf("1 commit on no remote is kept as %s in %s until 14 days after the PR closes: `git -C %s cherry-pick %s` takes it",
		ref, k.clone, k.clone, mine)
	if !strings.HasPrefix(answer, "stopped the fix loop on example/shop#5") || !strings.HasSuffix(answer, "; "+words) {
		t.Fatalf("the stop's answer = %q\nwant it to end with %q", answer, "; "+words)
	}
	if got := k.r.ref(k.clone, ref); got != mine {
		t.Fatalf("%s in the main clone = %q, want the fixer's commit %s", ref, got, mine)
	}
	if evs := k.h.eventsWith("fix.stopped", "; "+words); len(evs) != 1 {
		t.Fatalf("fix.stopped %+v, want one that names the kept commit", k.h.events(0, "fix.stopped"))
	}
	if evs := k.h.events(0, "fix.kept"); len(evs) != 1 || evs[0].Text != "example/shop#5: "+words {
		t.Fatalf("fix.kept %+v, want one under the PR's key saying %q", evs, words)
	}
	want := fixwork.KeptCommit{Ref: ref, SHA: mine, Commits: 1, Clone: k.clone, At: k.r.clock.Now().UTC()}
	if got := k.kept(); len(got) != 1 || got[0] != want {
		t.Fatalf("the ledger's kept commits = %+v, want %+v", got, want)
	}
}

// Several commits of the fixer are one kept commit that carries them: the
// stop names the log that lists them and the merge that takes them.
func TestAStopThatKeptSeveralCommitsNamesTheLogAndTheMerge(t *testing.T) {
	k := newKeptRig(t)
	k.r.commit(k.pc.Path, "fix.txt", "one\n")
	k.r.commit(k.pc.Path, "fix.txt", "two\n")
	tip := k.r.commit(k.pc.Path, "fix.txt", "three\n")
	answer, err := k.h.e.stopFix(k.h.ctx, k.pr)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("; 3 commits on no remote are kept as %s in %s until 14 days after the PR closes: `git -C %s log --oneline %s --not "+
		"--remotes` lists them, `git merge %s` on the PR's branch takes them", fixKeptRef(5, tip), k.clone, k.clone, tip, tip)
	if !strings.HasSuffix(answer, want) {
		t.Fatalf("the stop's answer = %q\nwant it to end with %q", answer, want)
	}
}

// A stop of a loop whose fixer committed nothing, or pushed what it
// committed, keeps nothing and names no commit: no clause in the answer or
// in fix.stopped, no fix.kept event, an empty list.
func TestAStopThatKeptNothingNamesNoCommit(t *testing.T) {
	for name, pushed := range map[string]bool{"no commit": false, "a pushed commit": true} {
		t.Run(name, func(t *testing.T) {
			k := newKeptRig(t)
			if pushed {
				k.r.commit(k.pc.Path, "fix.txt", "the fixer's\n")
				k.r.gitIn(k.pc.Path, "push", "--quiet", "--force", "origin", "HEAD:refs/pull/5/head")
			}
			answer, err := k.h.e.stopFix(k.h.ctx, k.pr)
			if err != nil {
				t.Fatal(err)
			}
			for _, word := range []string{"kept as", "cherry-pick", "on no remote", fixKeptPrefix} {
				if strings.Contains(answer, word) {
					t.Fatalf("the stop's answer %q names a kept commit (%q), and it kept none", answer, word)
				}
			}
			if evs := k.h.eventsWith("fix.stopped", "kept as"); len(evs) != 0 {
				t.Fatalf("fix.stopped %+v names a kept commit", evs)
			}
			if evs := k.h.events(0, "fix.kept"); len(evs) != 0 {
				t.Fatalf("fix.kept %+v, want none", evs)
			}
			if got := k.kept(); len(got) != 0 {
				t.Fatalf("the ledger's kept commits = %+v, want none", got)
			}
			if got := k.r.keptRefs(k.clone); got != "" {
				t.Fatalf("the kept refs = %q, want none", got)
			}
		})
	}
}

// A claim of the next cycle switches the checkout to the PR's new head: the
// fixer's commit on no remote that HEAD carried is kept before the switch,
// and the engine records it when it takes the claim's answer, as a
// release's.
func TestAClaimsSwitchRecordsTheCommitItKept(t *testing.T) {
	k := newKeptRig(t)
	mine := k.r.commit(k.pc.Path, "fix.txt", "the fixer's\n")
	newer := k.r.pushPR(k.origin, 5, "fix.txt", "v2\n") // someone else's push: the next cycle claims it
	if err := k.r.reg.UpdatePRWork(k.r.ctx, k.w.ID, nil, registry.PRWorkFixing, func(u *registry.PRWorkUpdate) { u.Set("cycle", 2) }); err != nil {
		t.Fatal(err)
	}
	k.r.clock.Add(time.Minute)
	if _, err := k.h.e.claimFix(k.h.ctx, k.r.work(k.w.ID)); !errors.Is(err, ErrHeld) {
		t.Fatalf("claimFix = %v, want a wait while its claim runs", err)
	}
	k.h.e.waitBackground()
	if got := k.kept(); len(got) != 0 {
		t.Fatalf("the ledger's kept commits before the loop took the claim's answer = %+v, want none: only the loop writes the ledger", got)
	}
	fc, err := k.h.e.claimFix(k.h.ctx, k.r.work(k.w.ID))
	if err != nil || fc.Head != newer {
		t.Fatalf("claimFix once the claim ended = %+v, %v, want the checkout at %s", fc, err, newer)
	}
	ref := fixKeptRef(5, mine)
	want := fixwork.KeptCommit{Ref: ref, SHA: mine, Commits: 1, Clone: k.clone, At: k.r.clock.Now().UTC()}
	if got := k.kept(); len(got) != 1 || got[0] != want {
		t.Fatalf("the ledger's kept commits = %+v, want %+v", got, want)
	}
	if evs := k.h.eventsWith("fix.kept", "example/shop#5: 1 commit on no remote is kept as "+ref+" in "+k.clone); len(evs) != 1 {
		t.Fatalf("fix.kept %+v, want one that names %s", k.h.events(0, "fix.kept"), ref)
	}
	if got := k.r.ref(k.clone, ref); got != mine {
		t.Fatalf("%s = %q, want the fixer's commit", ref, got)
	}
	// The same cycle's claim answers the checkout it holds: nothing is
	// recorded twice.
	if _, err := k.h.e.claimFix(k.h.ctx, k.r.work(k.w.ID)); err != nil {
		t.Fatal(err)
	}
	if n := len(k.h.events(0, "fix.kept")); n != 1 {
		t.Fatalf("%d fix.kept events, want one", n)
	}
}

// A release that is refused after its guard kept the commit still records
// it: the next try of the release keeps nothing twice, so the first one's
// keep is the only time the copies name it.
func TestAReleaseRefusedAfterItsKeepStillRecordsTheKeptCommit(t *testing.T) {
	h := newHarness(t)
	w, err := h.reg.EnsurePRWork(h.ctx, "example/shop", 7)
	if err != nil {
		t.Fatal(err)
	}
	kept := fixwork.KeptCommit{Ref: fixKeptRef(7, headB), SHA: headB, Commits: 2, Clone: "/clones/shop", At: t0}
	h.copies.mu.Lock()
	h.copies.fix.kept, h.copies.fix.releaseErr = []fixwork.KeptCommit{kept}, errors.New("a pane is in the checkout")
	h.copies.mu.Unlock()
	got, released := h.e.releaseFixKept(h.ctx, w, "fix-example/shop#7", "its fix loop was stopped")
	if released || len(got) != 1 || got[0] != kept {
		t.Fatalf("the refused release = %+v, released %v, want the kept commit and an owed release", got, released)
	}
	cur, err := h.reg.PRWorkByID(h.ctx, w.ID)
	if err != nil || len(cur.Ledger.Kept) != 1 || cur.Ledger.Kept[0] != kept {
		t.Fatalf("the ledger's kept commits = %+v, %v, want %+v", cur.Ledger.Kept, err, kept)
	}
	h.e.releaseFix(h.ctx, w, "fix-example/shop#7", "its fix loop was stopped") // the next try keeps nothing
	if n := len(h.events(0, "fix.kept")); n != 1 {
		t.Fatalf("%d fix.kept events after the second try, want one", n)
	}
}

// A job off the loop (the carry's move of the checkout to its merge) only
// notes what its move kept: the next tick records it, since only the loop
// writes a PR's ledger.
func TestWhatAMoveOffTheLoopKeptIsRecordedAtTheNextTick(t *testing.T) {
	h := newHarness(t)
	w, err := h.reg.EnsurePRWork(h.ctx, "example/shop", 7)
	if err != nil {
		t.Fatal(err)
	}
	kept := fixwork.KeptCommit{Ref: fixKeptRef(7, headB), SHA: headB, Commits: 1, Clone: "/clones/shop", At: t0}
	h.e.keptAfter(w, []fixwork.KeptCommit{kept})
	if cur, _ := h.reg.PRWorkByID(h.ctx, w.ID); len(cur.Ledger.Kept) != 0 {
		t.Fatalf("the ledger's kept commits before the tick = %+v, want none", cur.Ledger.Kept)
	}
	h.tick()
	if cur, err := h.reg.PRWorkByID(h.ctx, w.ID); err != nil || len(cur.Ledger.Kept) != 1 || cur.Ledger.Kept[0] != kept {
		t.Fatalf("the ledger's kept commits after the tick = %+v, %v, want %+v", cur.Ledger.Kept, err, kept)
	}
	h.tick()
	if n := len(h.events(0, "fix.kept")); n != 1 {
		t.Fatalf("%d fix.kept events after two ticks, want one", n)
	}
}

// The prune of a PR's kept refs, 14 days after it merged, clears the
// ledger's kept commits with them, so nothing names a ref that is gone.
func TestTheKeptPruneClearsTheLedgersKeptCommits(t *testing.T) {
	k := newKeptRig(t)
	mine := k.r.commit(k.pc.Path, "fix.txt", "the fixer's\n")
	if _, err := k.h.e.stopFix(k.h.ctx, k.pr); err != nil {
		t.Fatal(err)
	}
	if got := k.kept(); len(got) != 1 || got[0].SHA != mine {
		t.Fatalf("the ledger's kept commits after the stop = %+v, want the fixer's commit", got)
	}
	now := k.r.clock.Now()
	k.h.e.pruneKept(k.h.ctx, now) // the PR is open: the ref and its record stay
	if got := k.kept(); len(got) != 1 {
		t.Fatalf("the ledger's kept commits while the PR is open = %+v, want the one", got)
	}
	merged := now.Add(-15 * 24 * time.Hour)
	k.h.deps.Magnum.(*fakeMagnum).prs = map[PRRef]PRState{k.pr: {Found: true, GHState: store.GHMerged, MergedAt: &merged}}
	later := now.Add(2 * time.Hour)
	k.r.clock.Set(later)
	k.h.e.pruneKept(k.h.ctx, later)
	if got := k.r.keptRefs(k.clone); got != "" {
		t.Fatalf("the kept refs after the prune = %q, want none", got)
	}
	if got := k.kept(); len(got) != 0 {
		t.Fatalf("the ledger's kept commits after the prune = %+v, want none", got)
	}
}

// A kept commit whose ref you deleted once you took it (`git update-ref
// -d`) leaves the ledger at the next prune pass, while the PR is open, so
// the status lists only commits that are still there; one in a clone that
// is not there (a drive unplugged) stays recorded.
func TestAKeptCommitWhoseRefIsGoneLeavesTheLedgerAndOneOfAnAbsentCloneStays(t *testing.T) {
	h := newHarness(t, func(d *Deps) { d.Magnum = &fakeMagnum{} })
	w, err := h.reg.EnsurePRWork(h.ctx, "example/shop", 7)
	if err != nil {
		t.Fatal(err)
	}
	taken := fixwork.KeptCommit{Ref: fixKeptRef(7, headA), SHA: headA, Commits: 1, Clone: "/clones/shop", At: t0}
	there := fixwork.KeptCommit{Ref: fixKeptRef(7, headB), SHA: headB, Commits: 1, Clone: "/clones/shop", At: t0}
	away := fixwork.KeptCommit{Ref: fixKeptRef(7, headC), SHA: headC, Commits: 1, Clone: "/Volumes/Away/shop", At: t0}
	h.e.noteKept(h.ctx, w, []fixwork.KeptCommit{taken, there, away})
	h.copies.mu.Lock()
	h.copies.fix.keptRefs = map[string][]string{"/clones/shop": {there.Ref}}
	h.copies.mu.Unlock()
	h.e.pruneKept(h.ctx, h.clock.Now())
	cur, err := h.reg.PRWorkByID(h.ctx, w.ID)
	if err != nil || len(cur.Ledger.Kept) != 2 || cur.Ledger.Kept[0] != there || cur.Ledger.Kept[1] != away {
		t.Fatalf("the ledger's kept commits = %+v, %v, want %+v and %+v", cur.Ledger.Kept, err, there, away)
	}
}

// The words say the days the prune keeps a PR's kept refs for: they are one
// constant in fixwork and one duration here.
func TestTheKeptWordsSayThePrunesDays(t *testing.T) {
	if want := fmt.Sprintf("until %d days after the PR closes", int(fixKeptKeep.Hours()/24)); fixwork.KeptUntil != want {
		t.Fatalf("fixwork.KeptUntil = %q, want %q: the prune keeps a PR's kept refs %s", fixwork.KeptUntil, want, fixKeptKeep)
	}
}
