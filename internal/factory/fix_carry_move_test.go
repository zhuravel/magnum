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
// asks the runtime who of the PR's own fix sessions is at work in it
// (FixAtWork, as a task's guard asks AtWork) and lets the fixer pass while
// nobody is, so the checkout is at the merge; a run in flight holds the
// move, as any other pane in the checkout does (ErrPaneInCopy, naming the
// role), and so do you in the fixer's pane, where you may be talking to
// it: the move would switch HEAD under you (P3-2 of the carry's review).
// Mutant: fixAtWork reading the runs in flight alone (the guard of
// 44ee947f), which never asks for you.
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

	for _, at := range []struct {
		name, words string
		you         bool
	}{
		{"you in the fixer's pane", "you're in the fx-fixer pane of example/shop#5", true},
		{"a run in flight", "the fx-fixer agent works in it", false},
	} {
		r.setFixAtWork("fx-fixer", at.you)
		again := r.pushPR(shop, 5, "fix.txt", at.name+"\n")
		r.gitIn(filepath.Join(r.root, "shop"), "fetch", "--quiet", "origin", "refs/pull/5/head")
		if _, err := r.c.MoveFix(r.ctx, w, again); !errors.Is(err, ErrPaneInCopy) || !strings.Contains(err.Error(), at.words) {
			t.Fatalf("MoveFix with %s = %v, want ErrPaneInCopy saying %q", at.name, err, at.words)
		}
		if got, _ := r.head(fc.Path); got != merge {
			t.Fatalf("the move held for %s left the checkout at %s, want it still at %s", at.name, got, merge)
		}
	}
}

// SwitchFix moves the checkout to a head it was at before (fix_late.go: back
// from a kept merge, and to it again after a claim), where MoveFix and the
// claim take the switch to that head as done and leave HEAD where it is.
func TestASwitchOfAFixCheckoutGoesBackToAHeadItWasAt(t *testing.T) {
	r := newFixRig(t, 2, 0)
	shop := r.addShop()
	r.pushPR(shop, 5, "fix.txt", "v1\n")
	w := r.prWork("example/shop", 5)
	fc := r.claimFix(w)
	merge := r.mergeOnPR(shop, filepath.Join(r.root, "shop"), 5, "2026_11_18_000000")
	for i, head := range []string{merge, fc.Head, merge, fc.Head} {
		moved, err := r.c.SwitchFix(r.ctx, w, head)
		if err != nil || moved.Head != head {
			t.Fatalf("switch %d = %+v, %v; want the checkout at %s", i, moved, err, head)
		}
		if got, _ := r.head(fc.Path); got != head {
			t.Fatalf("switch %d left the checkout at %s, want %s", i, got, head)
		}
		if owner, err := r.c.fixOwnerOf(r.ctx, w.ID); err != nil || owner.HeadSHA != head {
			t.Fatalf("switch %d: the row is at %s (%v), want %s: the prompt names it", i, owner.HeadSHA, err, head)
		}
	}
}
