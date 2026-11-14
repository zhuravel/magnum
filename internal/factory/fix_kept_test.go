package factory

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/store"
)

// The fixer's commits a claim or a release kept under
// refs/magnum/factory-kept/<N>/<sha> of the main clone (no silent loss: the
// T3b rulings) go 14 days after their PR closed or merged, as the saves of
// its checkouts do, with an event that names them; a PR still open, one
// closed 13 days ago and another PR's refs keep theirs.
func TestTheKeptRefsOfAPRGoFourteenDaysAfterItClosed(t *testing.T) {
	r := newFixRig(t, 1, 0)
	shop := r.addShop()
	clone := filepath.Join(r.root, "shop")
	kept := func() string {
		return r.gitIn(clone, "for-each-ref", "--format=%(refname)", "refs/magnum/factory-kept/")
	}
	for _, n := range []int{5, 6, 9} {
		r.pushPR(shop, n, "fix.txt", "v1\n")
		w := r.prWork("example/shop", n)
		pc := r.claimFix(w)
		r.commit(pc.Path, "fix.txt", "mine\n")
		r.releaseFix(w)
	}
	before := kept()
	if strings.Count(before, "\n")+1 != 3 {
		t.Fatalf("kept refs %q, want one of each PR", before)
	}
	now := r.clock.Now()
	merged, closed13 := now.Add(-15*24*time.Hour), now.Add(-13*24*time.Hour)
	magnum := &fakeMagnum{prs: map[PRRef]PRState{
		{Repo: "example/shop", Number: 5}: {Found: true, GHState: store.GHMerged, MergedAt: &merged},
		{Repo: "example/shop", Number: 6}: {Found: true, GHState: store.GHClosed, ClosedAt: &closed13},
		{Repo: "example/shop", Number: 9}: {Found: true, GHState: store.GHOpen},
	}}
	h := newHarness(t, func(d *Deps) {
		d.Registry, d.Copies, d.Clock, d.Magnum = r.reg, r.c, r.clock.Now, magnum
	})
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
