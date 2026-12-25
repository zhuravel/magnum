package factory

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
)

// The fix row of a PR on main carries main as its base (magnum's registry
// has it), so its agent's start compares the checkout's project config with
// origin/main: the row named no base, and the start took the shared
// repository row's master. A PR on master is as before, and a claim whose
// read of the base fails keeps the base the row has.
func TestFixRowOfAMainBasedPRComparesWithOriginMain(t *testing.T) {
	for _, base := range []string{"main", "master"} {
		t.Run(base, func(t *testing.T) {
			r := newFixRig(t, 1, 0)
			origin := r.addShop()
			fixes := newFakeMagnumFixes(r.reg)
			pr := PRRef{Repo: "example/shop", Number: 5}
			fixes.prs[pr] = FixPR{Found: true, BaseRef: base, DefaultBranch: base}
			prBase := PRBaseOf(fixes, slog.New(slog.DiscardHandler))
			r.c.prBase = prBase
			r.pushPR(origin, 5, "fix.txt", "v1\n")
			w := r.prWork(pr.Repo, pr.Number)
			r.claimFix(w)
			row, err := r.c.fixOwnerOf(r.ctx, w.ID)
			if err != nil || store.Deref(row.BaseRef) != base {
				t.Fatalf("the fix row's base is %q (%v), want %s", store.Deref(row.BaseRef), err, base)
			}
			if b, def := prBase(r.ctx, pr.Repo, pr.Number); b != base || def != base {
				t.Errorf("the runtime reads the base %q and the default branch %q, want %s for both", b, def, base)
			}
			r.c.prBase = func(context.Context, string, int) (string, string) { return "", "" }
			head := r.pushPR(origin, 5, "fix.txt", "v2\n")
			if fc := r.claimFix(w); fc.Head != head {
				t.Fatalf("the second claim is at %s, want %s", fc.Head, head)
			}
			if row, err = r.c.fixOwnerOf(r.ctx, w.ID); err != nil || store.Deref(row.BaseRef) != base {
				t.Errorf("the fix row's base after a claim that could not read it is %q (%v), want %s kept", store.Deref(row.BaseRef), err, base)
			}
		})
	}
}

// failingFixPR is magnum's registry whose read of a PR fails.
type failingFixPR struct{ MagnumFixes }

func (failingFixPR) FixPR(context.Context, PRRef) (FixPR, error) {
	return FixPR{}, errors.New("database is locked")
}

// A registry that does not read says no base, never a wrong one.
func TestAPRsBaseThatDoesNotReadIsNone(t *testing.T) {
	base, def := PRBaseOf(failingFixPR{}, slog.New(slog.DiscardHandler))(t.Context(), "example/shop", 5)
	if base != "" || def != "" {
		t.Errorf("the base of a PR that does not read = %q, %q, want none", base, def)
	}
}
