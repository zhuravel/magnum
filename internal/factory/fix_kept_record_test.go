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
	"github.com/zhuravel/magnum/internal/gitx"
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

// mergeBase moves the shop's master on at its origin and merges it into the
// checkout's HEAD, as a held turn's merge of the base does; it returns the
// merge, whose two parents (the checkout's head before, the base's tip) are
// pushed.
func (k *keptRig) mergeBase() string {
	k.r.t.Helper()
	work := filepath.Join(k.r.root, "shop-work")
	k.r.write(filepath.Join(work, "base.txt"), "the base moved on\n")
	k.r.gitIn(work, "add", "-A")
	k.r.gitIn(work, "commit", "--quiet", "-m", "the base moves on")
	k.r.gitIn(work, "push", "--quiet", "origin", "master")
	k.r.gitIn(k.pc.Path, "fetch", "--quiet", "origin", "master")
	k.r.gitIn(k.pc.Path, "merge", "--quiet", "--no-ff", "--no-edit", "origin/master")
	return k.r.gitIn(k.pc.Path, "rev-parse", "HEAD")
}

// author is the PR author's own clone, on the PR's branch at its head, with
// the kept commit under ref fetched from the main clone: where you run the
// command the factory names.
func (k *keptRig) author(ref string) string {
	k.r.t.Helper()
	dir := filepath.Join(k.r.root, "author-"+filepath.Base(k.origin))
	k.r.gitIn(dir, "fetch", "--quiet", k.clone, ref)
	return dir
}

// forget drops the ledger's kept commits: the state a build that recorded
// none left (the ref in the clone, no record).
func (k *keptRig) forget() {
	k.r.t.Helper()
	l := k.r.work(k.w.ID).Ledger
	l.Kept = nil
	if err := k.r.reg.UpdatePRWork(k.r.ctx, k.w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) }); err != nil {
		k.r.t.Fatal(err)
	}
}

// prune runs the hourly pass of the kept commits an hour after the last.
func (k *keptRig) prune() {
	k.r.t.Helper()
	k.r.clock.Add(time.Hour + time.Minute)
	k.h.e.pruneKept(k.h.ctx, k.r.clock.Now())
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
	words := fmt.Sprintf("1 commit on no remote is kept as %s in %s for at least 14 days and until 14 days after the PR closes: `git -C %s cherry-pick %s` takes it",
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
	want := fmt.Sprintf("; 3 commits on no remote are kept as %s in %s for at least 14 days and until 14 days after the PR closes: `git -C %s log --oneline %s --not "+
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

// The prune of a PR's kept refs, 14 days after it merged and they were
// kept, clears the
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
	later := now.Add(fixKeptKeep)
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
	if want := fmt.Sprintf("for at least %[1]d days and until %[1]d days after the PR closes", int(fixKeptKeep.Hours()/24)); fixwork.KeptUntil != want {
		t.Fatalf("fixwork.KeptUntil = %q, want %q: the prune keeps a PR's kept refs %s", fixwork.KeptUntil, want, fixKeptKeep)
	}
}

// A kept commit that is a merge is never said with a cherry-pick, which git
// refuses ("is a merge but no -m option was given"): a loop on a conflict
// alone, stopped in its local review, whose held turn's merge of the base
// is the only commit on no remote. The stop names `git merge <sha>` on the
// PR's branch, the record says the merge, and on the PR's branch of a
// throwaway clone the cherry-pick fails where the named merge takes it.
func TestAStopThatKeptAMergeNamesTheMergeAndNoCherryPick(t *testing.T) {
	k := newKeptRig(t)
	merge := k.mergeBase()
	answer, err := k.h.e.stopFix(k.h.ctx, k.pr)
	if err != nil {
		t.Fatal(err)
	}
	ref := fixKeptRef(5, merge)
	words := fmt.Sprintf("; 1 commit on no remote is kept as %s in %s for at least 14 days and until 14 days after the PR closes: `git -C %s show %s` shows the merge, "+
		"`git merge %s` on the PR's branch takes it", ref, k.clone, k.clone, merge, merge)
	if !strings.HasSuffix(answer, words) || strings.Contains(answer, "cherry-pick") {
		t.Fatalf("the stop's answer = %q\nwant it to end with %q and to name no cherry-pick", answer, words)
	}
	want := fixwork.KeptCommit{Ref: ref, SHA: merge, Commits: 1, Merge: true, Clone: k.clone, At: k.r.clock.Now().UTC()}
	if got := k.kept(); len(got) != 1 || got[0] != want {
		t.Fatalf("the ledger's kept commits = %+v, want %+v", got, want)
	}
	if evs := k.h.eventsWith("fix.kept", "`git merge "+merge+"` on the PR's branch takes it"); len(evs) != 1 {
		t.Fatalf("fix.kept %+v, want one that names the merge", k.h.events(0, "fix.kept"))
	}
	author := k.author(ref)
	res, err := k.r.real.Run(k.r.ctx, gitCmd(author, "cherry-pick", merge))
	if err == nil || !strings.Contains(string(res.Stderr), "is a merge but no -m option was given") {
		t.Fatalf("git cherry-pick of the kept merge = %v, %q; want git's refusal of a merge", err, res.Stderr)
	}
	k.r.gitIn(k.clone, "show", "--quiet", merge)
	k.r.gitIn(author, "merge", "--quiet", merge)
	if head, _ := k.r.head(author); head != merge {
		t.Fatalf("the PR's branch after `git merge %s` is at %s, want the kept merge", merge, head)
	}
}

// One plain commit is taken by the cherry-pick the stop names, on the PR's
// branch of a throwaway clone.
func TestTheCherryPickAStopNamesTakesTheKeptCommit(t *testing.T) {
	k := newKeptRig(t)
	mine := k.r.commit(k.pc.Path, "fix.txt", "the fixer's\n")
	if _, err := k.h.e.stopFix(k.h.ctx, k.pr); err != nil {
		t.Fatal(err)
	}
	if got := k.kept(); len(got) != 1 || got[0].Merge || got[0].Take("") != "`git -C "+k.clone+" cherry-pick "+mine+"` takes it" {
		t.Fatalf("the ledger's kept commits = %+v, want the one plain commit and its cherry-pick", got)
	}
	author := k.author(fixKeptRef(5, mine))
	k.r.gitIn(author, "cherry-pick", mine)
	if got := k.r.gitIn(author, "show", "HEAD:fix.txt"); got != "the fixer's" {
		t.Fatalf("fix.txt on the PR's branch after the cherry-pick = %q, want the fixer's change", got)
	}
}

// A kept ref of the clone that has no record is adopted at the hourly pass,
// with its count and its kind read from git: the refs an older build kept,
// a keep whose daemon was killed between the ref and its note, a fix claim
// still running at the daemon's stop. Status and the card read the ledger,
// so before, their silence about such a ref read as "nothing kept". The
// record has no time of a keep (nothing says when the ref was made) and the
// pass's as when it was found, one fix.kept
// event says it, and the next pass says nothing again.
func TestAKeptRefWithNoRecordIsAdoptedWithItsCountAndKindFromGit(t *testing.T) {
	k := newKeptRig(t)
	k.r.commit(k.pc.Path, "fix.txt", "one\n")
	tip := k.r.commit(k.pc.Path, "fix.txt", "two\n")
	merge := k.mergeBase()
	plain, merged := fixKeptRef(5, tip), fixKeptRef(5, merge)
	k.r.gitIn(k.clone, "update-ref", plain, tip) // as a build that recorded nothing kept them
	k.r.gitIn(k.clone, "update-ref", merged, merge)
	k.r.gitIn(k.clone, "update-ref", fixKeptRef(6, tip), tip) // another PR's: never this PR's to adopt
	k.prune()
	want := []fixwork.KeptCommit{ // in the order the clone lists its refs: by name
		{Ref: plain, SHA: tip, Commits: 2, Clone: k.clone, Found: k.r.clock.Now().UTC()},
		{Ref: merged, SHA: merge, Commits: 3, Merge: true, Clone: k.clone, Found: k.r.clock.Now().UTC()},
	}
	if merged < plain {
		want[0], want[1] = want[1], want[0]
	}
	got := k.kept()
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("the ledger's kept commits after the pass = %+v\nwant the two refs adopted: %+v", got, want)
	}
	evs := k.h.events(0, "fix.kept")
	if len(evs) != 2 || evs[0].Text != "example/shop#5: "+want[0].Words() || evs[1].Text != "example/shop#5: "+want[1].Words() {
		t.Fatalf("fix.kept %+v, want one event for each adopted ref, in its words", evs)
	}
	if evs := k.h.eventsWith("fix.kept", "2 commits on no remote are kept as "+plain+" in "+k.clone); len(evs) != 1 {
		t.Fatalf("fix.kept %+v, want one that says the two commits and the ref", k.h.events(0, "fix.kept"))
	}
	k.prune()
	if n := len(k.h.events(0, "fix.kept")); n != 2 || len(k.kept()) != 2 {
		t.Fatalf("%d fix.kept events and %d records after the next pass, want the same two", n, len(k.kept()))
	}
}

// The keep's own note that comes after its ref was adopted (a claim's keep,
// which the loop records when it takes the claim's end) takes the record's
// place with its time and says nothing twice.
func TestAKeepsNoteAfterItsRefWasAdoptedSaysNothingTwice(t *testing.T) {
	k := newKeptRig(t)
	mine := k.r.commit(k.pc.Path, "fix.txt", "the fixer's\n")
	if _, err := k.h.e.stopFix(k.h.ctx, k.pr); err != nil {
		t.Fatal(err)
	}
	kept := k.kept()
	if len(kept) != 1 || kept[0].SHA != mine || kept[0].At.IsZero() {
		t.Fatalf("the ledger's kept commits after the stop = %+v, want the fixer's commit with its time", kept)
	}
	k.forget()
	// The release deleted the fix ref that held the PR's head in the clone:
	// the head magnum's registry names is what the count leaves out.
	k.h.deps.Magnum.(*fakeMagnum).prs = map[PRRef]PRState{k.pr: {Found: true, GHState: store.GHOpen, Head: k.w.Head}}
	k.prune()
	if got := k.kept(); len(got) != 1 || got[0].Ref != kept[0].Ref || got[0].Commits != 1 || !got[0].At.IsZero() {
		t.Fatalf("the ledger's kept commits after the pass = %+v, want the ref adopted with no time and the one commit the PR lacks", got)
	}
	k.h.e.noteKept(k.h.ctx, k.w, kept)
	if got := k.kept(); len(got) != 1 || got[0] != kept[0] {
		t.Fatalf("the ledger's kept commits after the keep's note = %+v, want the keep's record %+v", got, kept[0])
	}
	if n := len(k.h.events(0, "fix.kept")); n != 2 { // the stop's and the adoption's, none for the note
		t.Fatalf("%d fix.kept events, want two: the stop's and the adoption's", n)
	}
}

// A kept commit the PR's pushed head holds leaves the ledger at the hourly
// pass: a carry's move keeps the held head, and the factory then pushes the
// merge that holds it, so status kept saying "N commits on no remote ...
// takes it" of commits that are in the PR. The test is one of ancestry in
// the clone, with no fetch: a head the clone does not have yet says nothing,
// and the record stays. The ref stays for the prune, and is not adopted
// again while the PR holds its commit.
func TestAKeptCommitThePRsHeadHoldsLeavesTheLedger(t *testing.T) {
	k := newKeptRig(t)
	mine := k.r.commit(k.pc.Path, "fix.txt", "the fixer's\n")
	if _, err := k.h.e.stopFix(k.h.ctx, k.pr); err != nil {
		t.Fatal(err)
	}
	ref := fixKeptRef(5, mine)
	author := k.author(ref)
	k.r.gitIn(author, "merge", "--quiet", "--no-ff", "--no-edit", mine)
	k.r.gitIn(author, "push", "--quiet", "--force", "origin", "HEAD:refs/pull/5/head")
	head, _ := k.r.head(author)
	k.h.deps.Magnum.(*fakeMagnum).prs = map[PRRef]PRState{k.pr: {Found: true, GHState: store.GHOpen, Head: head}}
	k.prune()
	if got := k.kept(); len(got) != 1 || got[0].SHA != mine {
		t.Fatalf("the ledger's kept commits while the clone lacks the PR's head = %+v, want the record kept: nothing proves the PR holds it", got)
	}
	k.r.gitIn(k.clone, "fetch", "--quiet", k.origin, "refs/pull/5/head") // the object alone: no ref of the clone names it
	k.prune()
	if got := k.kept(); len(got) != 0 {
		t.Fatalf("the ledger's kept commits once the PR's head %s holds %s = %+v, want none", head, mine, got)
	}
	if got := k.r.ref(k.clone, ref); got != mine {
		t.Fatalf("%s = %q, want the ref left for the prune", ref, got)
	}
	k.prune()
	if got, n := k.kept(), len(k.h.events(0, "fix.kept")); len(got) != 0 || n != 1 {
		t.Fatalf("after the next pass: kept %+v, %d fix.kept events; want the ref of a commit the PR holds not adopted again", got, n)
	}
}

// The pass decides from what git says of each ref (the fake's): a record
// whose commit carries nothing more that nothing else holds goes, a ref
// with no record whose commit does is adopted once, and a clone that is not
// there says nothing either way.
func TestTheKeptPassDropsWhatThePRHoldsAndAdoptsWhatHasNoRecord(t *testing.T) {
	h := newHarness(t, func(d *Deps) { d.Magnum = &fakeMagnum{} })
	w, err := h.reg.EnsurePRWork(h.ctx, "example/shop", 7)
	if err != nil {
		t.Fatal(err)
	}
	pushed := fixwork.KeptCommit{Ref: fixKeptRef(7, headA), SHA: headA, Commits: 2, Clone: "/clones/shop", At: t0}
	found := fixwork.KeptCommit{Ref: fixKeptRef(7, headB), SHA: headB, Commits: 4, Merge: true, Clone: "/clones/shop"}
	held := fixwork.KeptCommit{Ref: fixKeptRef(7, headC), SHA: headC, Clone: "/clones/shop"} // a ref whose commit the PR holds: nothing left
	h.e.noteKept(h.ctx, w, []fixwork.KeptCommit{pushed})
	h.copies.mu.Lock()
	h.copies.fix.clone = "/clones/shop"
	h.copies.fix.keptRefs = map[string][]string{"/clones/shop": {pushed.Ref, found.Ref, held.Ref, fixKeptRef(8, headB)}}
	h.copies.fix.keptRead = map[string]fixwork.KeptCommit{
		pushed.Ref: {Ref: pushed.Ref, SHA: headA, Clone: "/clones/shop"}, // nothing left: the PR's head holds it now
		found.Ref:  found,
		held.Ref:   held,
	}
	h.copies.mu.Unlock()
	h.e.pruneKept(h.ctx, h.clock.Now())
	cur, err := h.reg.PRWorkByID(h.ctx, w.ID)
	found.Found = h.clock.Now().UTC() // its stay begins at the pass
	if err != nil || len(cur.Ledger.Kept) != 1 || cur.Ledger.Kept[0] != found {
		t.Fatalf("the ledger's kept commits = %+v, %v, want %+v alone", cur.Ledger.Kept, err, found)
	}
	if evs := h.eventsWith("fix.kept", found.Ref); len(evs) != 1 || evs[0].Text != "example/shop#7: "+found.Words() {
		t.Fatalf("fix.kept of the adopted ref %+v, want one in its words", evs)
	}
	if n := len(h.events(0, "fix.kept")); n != 2 { // the first keep's and the adoption's
		t.Fatalf("%d fix.kept events, want two", n)
	}
}

// One event per ref: a carry's move whose guard kept the held head and then
// failed, followed by the carry's end, which keeps the same head under the
// same ref, says the commit once, with the guard's count.
func TestAHeldHeadAMovesGuardKeptIsSaidOnceAtTheCarrysEnd(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge, carryMerge2} })
	ref := fixKeptRef(7, headB)
	guards := fixwork.KeptCommit{Ref: ref, SHA: headB, Commits: 2, Clone: shopClone, At: t0}
	r.copies.mu.Lock()
	r.copies.fix.moveErr = errors.New("reset_db: exit status 1")
	r.copies.fix.moveKept = []fixwork.KeptCommit{guards}
	r.copies.mu.Unlock()
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	for range carryMoveTries - 1 {
		r.clock.Add(r.e.poll())
		r.fixTick()
	}
	if evs := r.eventsWith("fix.needs_you", "is kept as "+ref); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want the carry ended with the held head kept", r.events(0, "fix.needs_you"))
	}
	r.tick() // what a job off the loop noted is recorded by now
	evs := r.events(0, "fix.kept")
	if len(evs) != 1 || evs[0].Text != "example/shop#7: "+guards.Words() {
		t.Fatalf("fix.kept %+v\nwant one event for %s, the guard's", evs, ref)
	}
	if got := r.work(w.ID).Ledger.Kept; len(got) != 1 || got[0] != guards {
		t.Fatalf("the ledger's kept commits = %+v, want the guard's record %+v alone", got, guards)
	}
}

// The last failed move's keep is still a note of its job when the tick
// that takes the job's end ends the carry (the fix lane runs before the
// tick records the jobs' notes): the end records the notes first, so the
// commit is said once there too, with the guard's count. The move waits
// until its tick returned, as a real move outlasts the tick that started
// it.
func TestAHeldHeadTheLastMovesGuardKeptIsSaidOnce(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge, carryMerge2} })
	ref := fixKeptRef(7, headB)
	guards := fixwork.KeptCommit{Ref: ref, SHA: headB, Commits: 2, Clone: shopClone, At: t0}
	r.copies.mu.Lock()
	r.copies.fix.moveErr = errors.New("reset_db: exit status 1")
	r.copies.mu.Unlock()
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	for range carryMoveTries - 2 {
		r.clock.Add(r.e.poll())
		r.fixTick()
	}
	r.copies.mu.Lock()
	r.copies.fix.moveKept = []fixwork.KeptCommit{guards} // the last try's guard keeps the head before its step fails
	r.copies.mu.Unlock()
	block := r.blockMoves()
	r.clock.Add(r.e.poll())
	r.tick() // starts the last try, which is still in its move when the tick records the notes
	close(block)
	r.e.waitBackground()
	r.e.d.Services.Wait()
	r.tick() // takes the job's end: the carry ends in the fix lane
	if evs := r.eventsWith("fix.needs_you", "is kept as "+ref); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want the carry ended with the held head kept", r.events(0, "fix.needs_you"))
	}
	r.tick()
	evs := r.events(0, "fix.kept")
	if len(evs) != 1 || evs[0].Text != "example/shop#7: "+guards.Words() {
		t.Fatalf("fix.kept %+v\nwant one event for %s, the guard's", evs, ref)
	}
	if got := r.work(w.ID).Ledger.Kept; len(got) != 1 || got[0] != guards {
		t.Fatalf("the ledger's kept commits = %+v, want the guard's record %+v alone", got, guards)
	}
}

// The end of a carry that keeps a held head which is a merge (the fixer's
// merge of an earlier new head) says the merge, not a cherry-pick.
func TestTheEndOfACarryRecordsAHeldMergeAsAMerge(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) {
		g.merged = []string{carryMerge, carryMerge2}
		g.chains[headA+".."+headB] = []gitx.CommitIdentity{{SHA: headB, Parents: []string{headA, parentTipSHA}}}
	})
	r.copies.mu.Lock()
	r.copies.fix.moveErr = errors.New("reset_db: exit status 1")
	r.copies.mu.Unlock()
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	for range carryMoveTries - 1 {
		r.clock.Add(r.e.poll())
		r.fixTick()
	}
	got := r.work(w.ID).Ledger.Kept
	if len(got) != 1 || got[0].SHA != headB || got[0].Commits != 1 || !got[0].Merge {
		t.Fatalf("the ledger's kept commits = %+v, want the held head as one commit that is a merge", got)
	}
	if evs := r.eventsWith("fix.kept", "`git merge "+headB+"` on the PR's branch takes it"); len(evs) != 1 {
		t.Fatalf("fix.kept %+v, want one that names the merge", r.events(0, "fix.kept"))
	}
}

// The moves of the daemon's merge of the PR's parent pass up what their
// guard kept, as a carry's move does: the next tick records it.
func TestWhatTheMoveToTheParentsMergeKeptIsRecorded(t *testing.T) {
	r := newParentRig(t)
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	kept := fixwork.KeptCommit{Ref: fixKeptRef(7, headB), SHA: headB, Commits: 1, Clone: "/clones/shop", At: t0}
	r.copies.mu.Lock()
	r.copies.fix.moveKept = []fixwork.KeptCommit{kept}
	r.copies.mu.Unlock()
	w := r.start()
	r.wantParentMerged(headA, "/state/gh/fixer-app")
	r.tick()
	if got := r.work(w.ID).Ledger.Kept; len(got) != 1 || got[0] != kept {
		t.Fatalf("the ledger's kept commits after the move to the parent's merge = %+v, want %+v", got, kept)
	}
	if evs := r.events(0, "fix.kept"); len(evs) != 1 || evs[0].Text != "example/shop#7: "+kept.Words() {
		t.Fatalf("fix.kept %+v, want the move's kept commit said once", evs)
	}
}

// A stop whose release is owed (a pane in the checkout, a claim still
// running) kept nothing yet: its answer says that the keep comes with the
// release and where the commit is named then, instead of a silence that
// reads as "nothing to keep".
func TestAStopWhoseReleaseIsOwedSaysTheKeepComesWithTheRelease(t *testing.T) {
	h := newHarness(t)
	w, err := h.reg.EnsurePRWork(h.ctx, "example/shop", 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.reg.UpdatePRWork(h.ctx, w.ID, nil, registry.PRWorkLocalReview, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 1)
		u.Set("cap", 5)
	}); err != nil {
		t.Fatal(err)
	}
	h.copies.mu.Lock()
	h.copies.fix.releaseErr = errors.New("a pane is in the checkout")
	h.copies.mu.Unlock()
	answer, err := h.e.stopFix(h.ctx, PRRef{Repo: "example/shop", Number: 7})
	if err != nil {
		t.Fatal(err)
	}
	want := "; its checkout goes once nothing holds it: what its fixer committed and did not push is kept under a ref then, and " +
		"`magnum status example/shop#7` names it"
	if !strings.Contains(answer, want) {
		t.Fatalf("the stop's answer = %q\nwant it to say %q", answer, want)
	}
	if evs := h.eventsWith("fix.stopped", "is kept under a ref then"); len(evs) != 1 {
		t.Fatalf("fix.stopped %+v, want it to say that the keep comes with the release", h.events(0, "fix.stopped"))
	}
	// A refused release that kept the commit before it was refused names it
	// now, and promises nothing more.
	w2, err := h.reg.EnsurePRWork(h.ctx, "example/shop", 8)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.reg.UpdatePRWork(h.ctx, w2.ID, nil, registry.PRWorkLocalReview, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 1)
		u.Set("cap", 5)
	}); err != nil {
		t.Fatal(err)
	}
	kept := fixwork.KeptCommit{Ref: fixKeptRef(8, headB), SHA: headB, Commits: 1, Clone: "/clones/shop", At: t0}
	h.copies.mu.Lock()
	h.copies.fix.kept = []fixwork.KeptCommit{kept}
	h.copies.mu.Unlock()
	answer, err = h.e.stopFix(h.ctx, PRRef{Repo: "example/shop", Number: 8})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(answer, "; its checkout goes once nothing holds it; "+kept.Words()) || strings.Contains(answer, "is kept under a ref then") {
		t.Fatalf("the stop's answer = %q\nwant the kept commit named and no promise of a later keep", answer)
	}
}
