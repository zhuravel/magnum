package factory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's guards that T4d.1's review found no row of (P3-1, P3-2, P3-4
// and P3-5 of reports/t4d1-review-02332b41.md): the code was right, and each
// row fails on the mutant its comment names.

// A check of the merge that fails at merge-tree (the head still missing
// after its fetch, say) leaves the merge unchecked: the verdict is unknown,
// never idle, and the check runs again 5 minutes later, not at the next
// look. Mutant: a merge-tree error read as a clean merge.
func TestAFailedMergeCheckLeavesTheMergeUncheckedAndIsTriedAgainSoon(t *testing.T) {
	r, git := newLookGitRig(t)
	git.mu.Lock()
	git.mergeErr = errors.New("fatal: bad object " + headA)
	git.mu.Unlock()
	r.lookAndFetch()
	r.wantOpen(fixwork.OpenUnknown, "the merge with master could not be checked")
	if c := r.ledger().Conflict; !c.Unchecked || len(c.Paths) != 0 {
		t.Errorf("conflict = %+v, want the merge unchecked", c)
	}
	git.mu.Lock()
	git.mergeErr = nil
	git.mu.Unlock()
	r.clock.Add(time.Minute)
	r.lookAndFetch()
	r.wantOpen(fixwork.OpenUnknown, "the merge with master could not be checked")
	if n := len(git.fetchesOf()); n != 1 {
		t.Errorf("%d fetches a minute after the failed check, want none more", n)
	}
	r.clock.Add(5 * time.Minute)
	r.lookAndFetch()
	r.wantOpen(fixwork.OpenIdle, "nothing open")
}

// A read GitHub cut short, and one that failed, prune no handed key: the
// key's item may be in what the read did not get. Mutant: openPrune on any
// whole read.
func TestAReadCutShortOrFailedPrunesNoHandedKey(t *testing.T) {
	const key = "thread:4322458800@4322458800"
	for _, tc := range []struct {
		name string
		edit func(r *lookRig)
	}{
		{"cut short", func(r *lookRig) {
			r.threads.mu.Lock()
			r.threads.cut = true
			r.threads.mu.Unlock()
		}},
		{"failed", func(r *lookRig) {
			r.threads.mu.Lock()
			r.threads.err = errors.New("HTTP 502")
			r.threads.mu.Unlock()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLookRig(t)
			now := r.clock.Now()
			pr := r.fixes.looks[shopPR].PR
			r.seedLedger(fixwork.Ledger{Since: now.Add(-3 * time.Hour), Handed: map[string]time.Time{key: now.Add(-2 * time.Hour)},
				Read: fixwork.LedgerRead{Print: openPrint(pr), At: now.Add(-31 * time.Minute), Head: headA}})
			tc.edit(r)
			r.look()
			if _, ok := r.ledger().Handed[key]; !ok {
				t.Errorf("handed = %v after a read %s, want %s kept", r.ledger().Handed, tc.name, key)
			}
		})
	}
}

// The factory's look seeds no waited reviewer from a loop's hand-off (its
// ledger Resolves: no change request waits by pushback), and its switch
// alone, with the waited reviewers a ledger of magnum's held dropped, marks
// no PR worked; a key handed by itself does: a CI fix's first cycle fixes
// no review, and its fixer's file hands a thread. Mutants: the look's step
// on magnum's ledger as it is (no factoryLedger), and ledgerWorked without
// its Handed clause.
func TestAHandOffSeedsNoWaitAndAHandedKeyAloneMarksThePRWorked(t *testing.T) {
	t.Run("no seeded wait", func(t *testing.T) {
		r := newLookRig(t)
		th := r.colleagueThread(4322458360)
		r.threads.set(7, th)
		key := fixwork.ThreadKey(4322458360, 4322458360)
		r.seedLedger(fixwork.Ledger{Since: r.clock.Now().Add(-3 * time.Hour), Handed: map[string]time.Time{key: r.clock.Now().Add(-2 * time.Hour)},
			Waited: map[string]time.Time{"alice": r.clock.Now().Add(-5 * time.Hour)}})
		r.look()
		l, w := r.ledger(), r.work(r.w.ID)
		if len(l.Waited) != 0 || !l.Resolves {
			t.Fatalf("waited = %v, resolves %v; want no waited reviewer in the factory's ledger, which resolves", l.Waited, l.Resolves)
		}
		if !w.WorkedAt.IsZero() {
			t.Errorf("worked_at %s after the switch alone, want unset", w.WorkedAt)
		}
	})
	t.Run("a handed key", func(t *testing.T) {
		r := newLookRig(t)
		r.tick() // the look's first look: its ledger
		if w := r.work(r.w.ID); !w.WorkedAt.IsZero() {
			t.Fatalf("worked_at %s after the first look", w.WorkedAt)
		}
		r.clock.Add(time.Minute)
		r.cycleWith("run-ci", "", r.clock.Now(), fileWith(fileThread(4322458500)))
		r.look()
		l, w := r.ledger(), r.work(r.w.ID)
		if _, ok := l.Handed["thread:4322458500@4322458500"]; !ok || len(l.Reviews) != 0 {
			t.Fatalf("handed %v, reviews %v; want the thread alone", l.Handed, l.Reviews)
		}
		if w.WorkedAt.IsZero() {
			t.Error("worked_at unset after a key handed alone")
		}
	})
}

// A last good poll older than OpenStalePolls of magnum's poll intervals is a
// poll behind, though no poll failed since. Mutant: pollBehind without its
// age.
func TestAnOldLastGoodPollIsAPollBehind(t *testing.T) {
	r := newLookRig(t)
	age := fixwork.OpenStalePolls*r.cfg.Daemon.PollInterval.Duration + time.Minute
	r.fixes.mu.Lock()
	r.fixes.polls = map[string]engine.WatchPoll{"example": {LastOK: r.clock.Now().Add(-age)}}
	r.fixes.mu.Unlock()
	r.look()
	r.wantOpen(fixwork.OpenUnknown, "the poll of GitHub is behind")
}

// A verdict that says the same is written again once magnum's row of the PR
// changed after it, so a reader does not take it as stale. Mutant:
// lookWrite's rewrite on SameAs alone.
func TestTheSameVerdictIsRewrittenOnceThePRsRowChanged(t *testing.T) {
	r := newLookRig(t)
	r.look()
	first := r.wantOpen(fixwork.OpenIdle, "nothing open")
	r.clock.Add(time.Minute)
	r.look()
	if v := r.wantOpen(fixwork.OpenIdle, "nothing open"); !v.At.Equal(first.At) {
		t.Fatalf("the verdict was rewritten at %s with the PR's row unchanged", v.At)
	}
	r.clock.Add(time.Minute)
	r.edit(shopPR, func(l *FixLook) { l.PR.UpdatedAt = r.clock.Now() }) // the row moved; GitHub's updatedAt did not
	r.look()
	if v := r.wantOpen(fixwork.OpenIdle, "nothing open"); !v.At.After(first.At) || !v.Since.Equal(first.At) {
		t.Errorf("verdict at %s since %s, want it written again after the row changed, since %s", v.At, v.Since, first.At)
	}
}

// approvedAt makes a person's approval of the shop PR at commit stand in
// magnum's row, the head having moved past it, and the fixer's last turn name
// a checkout that exists.
func (r *lookRig) approvedAt(commit string) {
	r.t.Helper()
	at := r.clock.Now().Add(-90 * time.Minute)
	r.edit(shopPR, func(l *FixLook) {
		l.PR.LatestReviews = []store.LatestReview{{Login: "rev-ann", State: "APPROVED", SubmittedAt: &at, CommitSHA: commit}}
	})
	dir := r.t.TempDir()
	if err := r.e.writeTurn(r.work(r.w.ID), fixerTurn{Work: r.w.ID, Cycle: 1, Run: "run-old", Checkout: "fix-example/shop#7", CheckoutPath: dir,
		State: turnSettled}); err != nil {
		r.t.Fatal(err)
	}
}

// The commits after an approval are counted in the checkout the PR's work
// holds, once per approved commit and head: an unchanged approval and head
// run no second count (mutant: the cache of the count dropped); and a
// checkout the work no longer holds counts nothing (-1, no git; mutant: the
// reservation not checked).
func TestTheCommitsAfterAnApprovalAreCountedOnceInTheCheckoutTheWorkHolds(t *testing.T) {
	approved := strings.Repeat("d", 40)
	t.Run("held", func(t *testing.T) {
		r, git := newLookGitRig(t)
		r.approvedAt(approved)
		git.mu.Lock()
		git.after = []string{headA + " " + approved}
		git.mu.Unlock()
		r.copies.mu.Lock()
		r.copies.fix.reserved = []FixReservation{{WorkID: r.w.ID}}
		r.copies.mu.Unlock()
		r.look()
		if a := r.ledger().Approval; a.After != 1 || a.SHA != approved {
			t.Fatalf("approval count = %+v, want 1 commit after %s", a, approved[:7])
		}
		r.clock.Add(time.Minute)
		r.look()
		git.mu.Lock()
		n := git.revLists
		git.mu.Unlock()
		if n != 1 {
			t.Errorf("%d counts of the commits after an unchanged approval and head, want one", n)
		}
	})
	t.Run("let go", func(t *testing.T) {
		r, git := newLookGitRig(t)
		r.approvedAt(approved)
		git.mu.Lock()
		git.after = []string{headA + " " + approved}
		git.mu.Unlock()
		r.look()
		git.mu.Lock()
		n := git.revLists
		git.mu.Unlock()
		if a := r.ledger().Approval; a.After != -1 || n != 0 {
			t.Errorf("approval count = %+v after %d counts in a checkout the work does not hold, want -1 and none", a, n)
		}
	})
}

// A queued new loop after one that ended hands that loop's keys, as no loop
// at work does (mutant: the queued case without lookLoopsEnded); an answered
// thread of the fixer's file is not handed (mutant: the file's answered mark
// dropped); and once a loop ran, magnum's threads and the conflict of the
// look's last read are handed with its file (mutant: lookLoopsEnded without
// them).
func TestTheLooksHandOffOfALoopThatEnded(t *testing.T) {
	r := newLookRig(t)
	now := r.clock.Now()
	mine := fixwork.MagnumThread{RootID: 5000, URL: shopPage + "#discussion_r5000", ReviewID: 1, LatestID: 5002, LatestAt: now.Add(-time.Minute),
		Rebuttal: true}
	pr := r.fixes.looks[shopPR].PR
	r.seedLedger(fixwork.Ledger{Since: now.Add(-3 * time.Hour), Read: fixwork.LedgerRead{Print: openPrint(pr), At: now.Add(-time.Minute), Head: headA,
		Mine: []fixwork.MagnumThread{mine}}, Conflict: fixwork.LedgerConflict{Head: headA, Base: "master", Tip: lookBaseTip, At: now,
		Paths: []string{"app/models/offer.rb"}}})
	answered := fileThread(4322458600)
	answered.Answered = true
	r.cycleWith("run-f1", "r-review", now.Add(-time.Minute), fileWith(fileThread(4322458500), answered))
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 1)
		u.Set("cap", 3)
		u.Set("head", headA)
	}); err != nil {
		t.Fatal(err)
	}
	r.look()
	l := r.ledger()
	for _, key := range []string{"thread:4322458500@4322458500", "mthread:5000@5002", "conflict:" + headA[:12], "review:r-review"} {
		if _, ok := l.Handed[key]; !ok {
			t.Errorf("handed = %v, want %s", l.Handed, key)
		}
	}
	if _, ok := l.Handed["thread:4322458600@4322458600"]; ok {
		t.Errorf("handed = %v: the thread the fixer answered is handed", l.Handed)
	}
}

// With five PRs whose reads are due, the four read longest ago read GitHub
// in this tick and the newest-read one in the next. Mutant: the look's sort
// by the last read dropped.
func TestTheLookReadsThePRsReadLongestAgoFirst(t *testing.T) {
	r := newLookRig(t)
	refs := []PRRef{shopPR}
	for n := 8; n <= 11; n++ {
		ref := PRRef{Repo: "example/shop", Number: n}
		r.handedOver(ref, strings.Repeat(fmt.Sprintf("%x", n), 40))
		refs = append(refs, ref)
	}
	now := r.clock.Now()
	for i, ref := range refs { // the shop PR, the first row, was read last
		w, err := r.reg.PRWorkOf(r.ctx, ref.Repo, ref.Number)
		if err != nil {
			t.Fatal(err)
		}
		at := now.Add(-time.Duration(40+10*i) * time.Minute)
		if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
			u.Ledger(fixwork.Ledger{Since: now.Add(-3 * time.Hour), Read: fixwork.LedgerRead{Print: "old", At: at, Head: "old"}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	r.look()
	for _, ref := range refs {
		w, err := r.reg.PRWorkOf(r.ctx, ref.Repo, ref.Number)
		if err != nil {
			t.Fatal(err)
		}
		if read := w.Ledger.Read.At.Equal(now); read == (ref == shopPR) {
			t.Errorf("PR #%d read in this tick: %v; want every PR but the one read last", ref.Number, read)
		}
	}
}

// An imported start older than 24 hours leaves the day's count of the
// look's starts. Mutant: the step's prune of Starts dropped.
func TestAStartOlderThanADayIsPruned(t *testing.T) {
	r := newLookRig(t)
	now := r.clock.Now()
	r.seedLedger(fixwork.Ledger{Since: now.Add(-48 * time.Hour), Starts: []time.Time{now.Add(-25 * time.Hour), now.Add(-time.Hour)}})
	r.look()
	if got := r.ledger().Starts; len(got) != 1 || !got[0].Equal(now.Add(-time.Hour)) {
		t.Errorf("starts = %v, want the one of the last 24 hours", got)
	}
}

// hangingFetchGit runs git as lookGit does, but a fetch of a base waits for
// its context (the look's bound) and fails with its error.
type hangingFetchGit struct {
	inner *execx.Fake
	mu    sync.Mutex
	hang  bool
}

func (g *hangingFetchGit) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	g.mu.Lock()
	hang := g.hang
	g.mu.Unlock()
	if hang && slices.Contains(c.Args, "fetch") {
		<-ctx.Done()
		return execx.Result{Code: -1}, ctx.Err()
	}
	return g.inner.Run(ctx, c)
}

// The look's fetch of a base runs within its bound (lookFetchFor, which the
// engine's lookFetch shortens here): a fetch that hangs past it ends with
// an error that names the bound, the merge stays unchecked, and the check
// runs again 5 minutes later (P3-4 of T4d.1's review). Mutant: the fetch
// without its bound (the test then hangs on the fetch).
func TestTheLooksFetchEndsAtItsBound(t *testing.T) {
	git := &lookGit{missing: map[string]bool{}}
	run := &hangingFetchGit{inner: &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"git"}, Fn: git.run}}}, hang: true}
	var logs bytes.Buffer
	var logMu sync.Mutex
	r := newLookRig(t, func(d *Deps) {
		d.Git = gitx.New(run)
		d.Log = slog.New(slog.NewTextHandler(&lockedWriter{w: &logs, mu: &logMu}, nil))
	})
	r.copies.mu.Lock()
	r.copies.fix.clone = t.TempDir()
	r.copies.mu.Unlock()
	r.e.lookFetch = 50 * time.Millisecond
	r.lookAndFetch()
	r.wantOpen(fixwork.OpenUnknown, "the merge with master could not be checked")
	logMu.Lock()
	said := logs.String()
	logMu.Unlock()
	if !strings.Contains(said, "took over") {
		t.Errorf("the log does not name the fetch's bound:\n%s", said)
	}
	run.mu.Lock()
	run.hang = false
	run.mu.Unlock()
	r.clock.Add(5 * time.Minute)
	r.lookAndFetch()
	r.wantOpen(fixwork.OpenIdle, "nothing open")
}

// lockedWriter is w under mu, for a log the look's fetch writes off the
// loop.
type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// A PR whose base magnum's poll has not written yet has its merge
// unchecked, as the engine's baseConflict refuses it ("its base branch is
// not known yet"): no check against the default branch and no fetch for it
// (P3-5 of T4d.1's review). Mutant: the empty base read as the default
// branch.
func TestAPRWhoseBaseIsNotKnownHasItsMergeUnchecked(t *testing.T) {
	r, git := newLookGitRig(t)
	git.mu.Lock()
	git.conflicts = []string{"app/models/offer.rb"}
	git.mu.Unlock()
	r.edit(shopPR, func(l *FixLook) { l.PR.BaseRef = nil })
	r.lookAndFetch()
	r.wantOpen(fixwork.OpenUnknown, "the merge with master could not be checked")
	if got := git.fetchesOf(); len(got) != 0 {
		t.Errorf("fetches = %v for a PR whose base is not known, want none", got)
	}
	if c := r.ledger().Conflict; !c.Unchecked || len(c.Paths) != 0 {
		t.Errorf("conflict = %+v, want unchecked", c)
	}
}
