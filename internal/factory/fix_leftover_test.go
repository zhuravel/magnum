package factory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/steps"
)

// A per-PR fix checkout's path is reused by every claim of its PR's fix
// work until the checkout is removed. An add of it cut short (the live
// case's leftover: a .git file naming the admin folder git's own cleanup
// removed, and part of the files) left the checkout provisioning, and every
// later claim failed at once ("already exists"). The claim's worktree_add
// now removes the leftover, with slot.leftover_remove events of the
// checkout that name it, and adds the checkout at the PR's head.
func TestAFixCheckoutsAddCutShortNoLongerBlocksItsClaim(t *testing.T) {
	r := newFixRig(t, 1, 0)
	head := r.pushPR(r.origin, 7, "fix.txt", "v1\n")
	w := r.prWork("talkable/talkable", 7)
	cut := errors.New("the add was cut")
	ctx := steps.WithFailpoint(r.ctx, func(_, name string, at steps.Point) error {
		if name == "worktree_add" && at == steps.BeforeRun {
			return cut
		}
		return nil
	})
	if _, err := r.c.ClaimFix(ctx, w); !errors.Is(err, cut) {
		t.Fatalf("the first claim = %v, want the cut", err)
	}
	path := r.cfg.Layout.FactoryCheckout("talkable/talkable", 7)
	r.gitIn(r.main, "worktree", "add", "--quiet", "--detach", path, fixRef(7))
	r.write(filepath.Join(path, "half-written.bin"), "part of a file\n")
	if err := os.Remove(filepath.Join(path, "README")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(path, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(strings.TrimPrefix(strings.TrimSpace(string(b)), "gitdir: ")); err != nil {
		t.Fatal(err)
	}

	pc := r.claimFix(w)
	if pc.Path != path || pc.Head != head {
		t.Fatalf("the claim = %+v, want the per-PR checkout %s at %s", pc, path, head)
	}
	if got, _ := r.head(path); got != head {
		t.Fatalf("the checkout is at %s, want %s", got, head)
	}
	if fsx.Exists(filepath.Join(path, "half-written.bin")) || !fsx.Exists(filepath.Join(path, "README")) {
		t.Fatal("the checkout kept the leftover's files")
	}
	for _, say := range []string{"removing " + path + " (", "removed " + path + " ("} {
		if !r.eventsSay(pc.Name, slots.EventLeftoverRemove, say) {
			t.Fatalf("no %s event says %q", slots.EventLeftoverRemove, say)
		}
	}
}
