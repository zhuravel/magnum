package factory

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
)

// The carry's merge moves the checkout while the fixer's session waits in
// it between the turns of a held cycle (fix_carry.go): a move (MoveFix)
// lets the PR's own fixer session pass while no run of it is in flight, so
// the checkout is at the merge; a run in flight holds the move, as any
// other pane in the checkout does (ErrPaneInCopy, naming the role).
func TestAMoveOfAFixCheckoutPassesItsOwnFixerAtRest(t *testing.T) {
	r := newFixRig(t, 2, 0)
	shop := r.addShop()
	r.pushPR(shop, 5, "fix.txt", "v1\n")
	w := r.prWork("example/shop", 5)
	fc := r.claimFix(w)
	owner, err := r.c.fixOwnerOf(r.ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.st.CreateSession(r.ctx, store.Session{PRID: owner.ID, Role: "fx-fixer", State: store.SessionLive, Cwd: new(fc.Path)})
	if err != nil {
		t.Fatal(err)
	}
	ended, err := r.st.CreateRun(r.ctx, store.Run{PRID: owner.ID, Role: "fx-fixer", SessionID: &s.ID, Kind: "fix", TargetSHA: fc.Head,
		State: store.RunEnded})
	if err != nil || ended.ID == "" {
		t.Fatal(err)
	}
	merge := r.mergeOnPR(shop, filepath.Join(r.root, "shop"), 5, "2026_11_18_000000")
	if moved, err := r.c.MoveFix(r.ctx, w, merge); err != nil || moved.Head != merge {
		t.Fatalf("MoveFix with the fixer at rest = %+v, %v; want the checkout at the merge", moved, err)
	}
	if got, _ := r.head(fc.Path); got != merge {
		t.Fatalf("the checkout is at %s, want the merge %s", got, merge)
	}

	if _, err := r.st.CreateRun(r.ctx, store.Run{PRID: owner.ID, Role: "fx-fixer", SessionID: &s.ID, Kind: "fix", TargetSHA: merge,
		State: store.RunWorking}); err != nil {
		t.Fatal(err)
	}
	again := r.pushPR(shop, 5, "fix.txt", "v2\n")
	r.gitIn(filepath.Join(r.root, "shop"), "fetch", "--quiet", "origin", "refs/pull/5/head")
	if _, err := r.c.MoveFix(r.ctx, w, again); !errors.Is(err, ErrPaneInCopy) || !strings.Contains(err.Error(), "fx-fixer") {
		t.Fatalf("MoveFix with the fixer's run in flight = %v, want ErrPaneInCopy naming it", err)
	}
	if got, _ := r.head(fc.Path); got != merge {
		t.Fatalf("the held move left the checkout at %s, want it still at %s", got, merge)
	}
}
