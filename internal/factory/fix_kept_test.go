package factory

import (
	"bytes"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/store"
)

// The fixer's commits a claim or a release kept under
// refs/magnum/factory-kept/<N>/<sha> of the main clone (no silent loss: the
// T3b rulings) go once their keep and their PR's close or merge are 14 days
// old, as the saves of its checkouts do, with an event that names them; a PR
// still open, one closed 13 days ago and another PR's refs keep theirs.
func TestTheKeptRefsOfAPRGoFourteenDaysAfterItClosed(t *testing.T) {
	r := newFixRig(t, 1, 0)
	shop := r.addShop()
	clone := filepath.Join(r.root, "shop")
	kept := func() string {
		return r.gitIn(clone, "for-each-ref", "--format=%(refname)", "refs/magnum/factory-kept/")
	}
	h := newHarness(t, func(d *Deps) { d.Registry, d.Copies, d.Clock = r.reg, r.c, r.clock.Now })
	for _, n := range []int{5, 6, 9} {
		r.pushPR(shop, n, "fix.txt", "v1\n")
		w := r.prWork("example/shop", n)
		pc := r.claimFix(w)
		r.commit(pc.Path, "fix.txt", "mine\n")
		h.e.noteKept(h.ctx, w, r.releaseFix(w))
	}
	before := kept()
	if strings.Count(before, "\n")+1 != 3 {
		t.Fatalf("kept refs %q, want one of each PR", before)
	}
	now := r.clock.Now().Add(15 * 24 * time.Hour)
	r.clock.Set(now)
	merged, closed13 := now.Add(-15*24*time.Hour), now.Add(-13*24*time.Hour)
	h.e.d.Magnum = &fakeMagnum{prs: map[PRRef]PRState{
		{Repo: "example/shop", Number: 5}: {Found: true, GHState: store.GHMerged, MergedAt: &merged},
		{Repo: "example/shop", Number: 6}: {Found: true, GHState: store.GHClosed, ClosedAt: &closed13},
		{Repo: "example/shop", Number: 9}: {Found: true, GHState: store.GHOpen},
	}}
	h.e.pruneKept(h.ctx, now)
	got := kept()
	if strings.Contains(got, "factory-kept/5/") || !strings.Contains(got, "factory-kept/6/") || !strings.Contains(got, "factory-kept/9/") {
		t.Fatalf("kept refs after the prune %q, want PR 5's gone and the others kept", got)
	}
	if evs := h.eventsWith("fix.kept_pruned", "example/shop#5: deleted its 1 kept commit ref"); len(evs) != 1 {
		t.Fatalf("fix.kept_pruned %+v", h.events(0, "fix.kept_pruned"))
	}
	h.e.pruneKept(h.ctx, now.Add(time.Minute))
	if n := len(h.events(0, "fix.kept_pruned")); n != 1 {
		t.Fatalf("%d prune events: a prune came again within its hour", n)
	}
	later := now.Add(2 * 24 * time.Hour)
	r.clock.Set(later)
	h.e.pruneKept(h.ctx, later)
	if got := kept(); strings.Contains(got, "factory-kept/6/") || !strings.Contains(got, "factory-kept/9/") {
		t.Fatalf("kept refs two days later %q, want PR 6's gone too and the open PR's kept", got)
	}
}

// The fixer's own session blocks a claim of its checkout (the T3b ruling
// for T4a): a claim of a new cycle switches the checkout's HEAD, and the
// guard cannot tell whether the fixer works there, so a live session of the
// PR's fix work in the checkout is a wait (ErrPaneInCopy), and the claim
// goes once the session is parked.
func TestTheFixersOwnSessionBlocksAClaimOfItsCheckout(t *testing.T) {
	r := newFixRig(t, 1, 0)
	shop := r.addShop()
	r.pushPR(shop, 5, "fix.txt", "v1\n")
	w := r.prWork("example/shop", 5)
	pc := r.claimFix(w)
	owner, err := r.c.fixOwnerOf(r.ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.st.CreateSession(r.ctx, store.Session{PRID: owner.ID, Role: "fx-fixer", State: store.SessionLive, Cwd: new(pc.Path)})
	if err != nil {
		t.Fatal(err)
	}
	newer := r.pushPR(shop, 5, "fix.txt", "v2\n")
	if _, err := r.c.ClaimFix(r.ctx, r.work(w.ID)); !errors.Is(err, ErrPaneInCopy) || !strings.Contains(err.Error(), "fx-fixer") {
		t.Fatalf("a claim of the checkout the PR's fixer works in = %v, want ErrPaneInCopy naming it", err)
	}
	if err := r.st.TransitionSession(r.ctx, s.ID, nil, store.SessionParked, nil); err != nil {
		t.Fatal(err)
	}
	if fc := r.claimFix(r.work(w.ID)); fc.Head != newer {
		t.Fatalf("the claim once the fixer was parked = %+v, want it at %s", fc, newer)
	}
}

// The removal of a per-PR checkout removes the folders of its repository
// and its owner under factory/checkouts once they hold nothing (the T3b
// ruling 2): a repository whose other PR still has its checkout keeps its
// folder, and the checkouts' root stays.
func TestTheRemovalOfAPerPRCheckoutRemovesItsEmptyFolders(t *testing.T) {
	r := newFixRig(t, 2, 0)
	shop := r.addShop()
	r.pushPR(shop, 5, "fix.txt", "v1\n")
	r.pushPR(shop, 6, "other.txt", "v1\n")
	checkouts := filepath.Join(r.cfg.Layout.Data(), "factory", "checkouts")
	w5, w6 := r.prWork("example/shop", 5), r.prWork("example/shop", 6)
	r.claimFix(w5)
	r.claimFix(w6)
	r.releaseFix(w5)
	if !fsx.Exists(filepath.Join(checkouts, "example", "shop")) {
		t.Fatal("the repository's folder went while PR 6's checkout is in it")
	}
	r.releaseFix(w6)
	for _, dir := range []string{filepath.Join(checkouts, "example", "shop"), filepath.Join(checkouts, "example")} {
		if fsx.Exists(dir) {
			t.Fatalf("%s is still there with no checkout in it", dir)
		}
	}
	if !fsx.Exists(checkouts) {
		t.Fatalf("the checkouts' root %s went", checkouts)
	}
}

// A prune of the kept commits that cannot read the PRs' fix work says why
// in the log (a nit of the reviewer's review of T4a.1), as its read of
// magnum's registry does, instead of returning without a word: the kept
// commits stay until a later prune reads them.
func TestAKeptPruneThatCannotReadTheFixWorkLogsWhy(t *testing.T) {
	var log bytes.Buffer
	h := newHarness(t, func(d *Deps) {
		d.Magnum = &fakeMagnum{}
		d.Log = slog.New(slog.NewTextHandler(&log, nil))
	})
	if err := h.reg.Close(); err != nil {
		t.Fatal(err)
	}
	h.e.pruneKept(h.ctx, h.clock.Now())
	if got := log.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "prune the fixers' kept commits: read the PRs' fix work") ||
		!strings.Contains(got, "database is closed") {
		t.Fatalf("the log after a prune whose read of the fix work failed: %q", got)
	}
}
