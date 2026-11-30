package factory

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// A local review that stops safe at its cap (cap_go_on: no P0 or P1, a
// verdict that does not block) pushes the fixer's commits with the cap
// round's findings left, and in any other repository magnum's re-review
// reads that round. A manual repository's loop asks no re-review, so its
// end needs you and names each finding left (fix_manual.go: localLeft), for
// both causes of a stop at the cap (HY4): the last round still blocks, or
// the fixer committed nothing on the last round's findings. The fixer's
// push turn and the stop's event say that no re-review follows. Mutants:
// today's quiet end; the NoReview words of pushText and stopAtLocalCap cut.
// (The reviewer's probe of humanfix 3f27ee5c, as a row.)
func TestASafeStopInAManualRepositorysLoopNamesTheLocalReviewsFindingsAtItsEnd(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rounds int    // the local rounds the cycle ran
		second string // the fixer's commit on round 1's findings: its first commit again for none
		line   int    // the line of the finding left
		file   string // the cap round's result
	}{
		{"the last round still blocks", 2, headC, 50, "local-review-2.json"},
		{"the fixer committed nothing on its findings", 1, headB, 42, "local-review-1.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLocalFixRig(t, blockingRound("P2", 42, store.VerdictNonBlocking), blockingRound("P2", 50, store.VerdictNonBlocking))
			r.cfg.Factory.LocalReview.CapGoOn = 2
			r.manual(nil)
			r.threads.set(7, r.colleaguesMinor())
			if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				t.Fatalf("magnum fix: %s %q", q.State, q.Result)
			}
			w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
			if err != nil {
				t.Fatal(err)
			}
			r.fixTick()
			_, run := r.turnOf(w.ID)
			r.heldTurn(run, headB)
			_, run2 := r.turnOf(w.ID)
			r.heldTurn(run2, tc.second)
			if cs := r.workCycles(w.ID); len(cs) != tc.rounds || cs[len(cs)-1].Exit != registry.ExitCap {
				t.Fatalf("the work's local rounds %+v, want %d, the last at the cap", cs, tc.rounds)
			}
			if evs := r.eventsWith("fix.local_stop", "a safe stop, the fixer pushes, and no re-review of magnum's follows in a manual "+
				"repository: the round's findings are yours"); len(evs) != 1 {
				t.Errorf("fix.local_stop %+v", r.events(0, "fix.local_stop"))
			}
			if cs := r.continues(); len(cs) == 0 || !strings.Contains(cs[len(cs)-1], "push anyway; no re-review of magnum's follows in this manual "+
				"repository") {
				t.Errorf("the push turn's text %q, want it to say no re-review follows", cs)
			}
			r.pushTurn(w, tc.second)
			r.fixTick()
			if n := len(r.reqs.ofKind("review")); n != 0 {
				t.Fatalf("%d re-review requests in a manual repository", n)
			}
			finding := `P2 app/models/offer.rb:` + strconv.Itoa(tc.line) + ` "the total skips the last item"`
			want := []string{"with 1 finding of the factory's local review left at its cap, which no re-review of magnum's reads in a manual " +
				"repository: " + finding, tc.file}
			if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
				t.Fatalf("the loop is %s (fix.ended %+v), want it held for you", got.Phase, r.events(0, "fix.ended"))
			}
			for _, kind := range []string{"fix.needs_you", "alert"} {
				evs := r.events(0, kind)
				if !slices.ContainsFunc(evs, func(ev registry.Event) bool { return containsAll(ev.Text, want) }) {
					t.Errorf("%s %+v, want one naming %q", kind, evs, want)
				}
			}
			if a := r.loop(w.ID).Attention; a == nil || !containsAll(a.Why, want) || a.Kept == "" {
				t.Errorf("the loop's attention %+v, want the end's, kept", a)
			}
			r.cfg.Pipeline.Autofix = config.AutofixOpen // the factory's verdict says it
			r.clock.Add(time.Hour)
			r.editLook(func(l *FixLook) {
				now := r.clock.Now()
				l.PR.HeadSHA, l.PR.GHUpdatedAt, l.PR.UpdatedAt = tc.second, new(now), now
			})
			r.fixTick()
			// The attention magnum's ineligible row does not hold is real while
			// the head is the one the end pushed: the verdict needs you, naming
			// the findings left and your move, never "needs your attention (fix)"
			// alone, which `magnum factory status` printed with nothing to do.
			if v, ok := readOpenFile(r.e.openPath(r.work(w.ID))); !ok || v.Verdict != fixwork.OpenNeedsYou ||
				!strings.HasPrefix(v.Why, "needs your attention (fix): the fixer pushed ") || !strings.Contains(v.Why, want[0]) ||
				!strings.HasSuffix(v.Why, "; deal with it, then `magnum fix --done example/shop#7` (d on the screens) lifts it") {
				t.Errorf("verdict %+v, %v: want the end to need you, naming what it left and the move", v, ok)
			}
		})
	}
}

// containsAll reports whether s contains every one of parts.
func containsAll(s string, parts []string) bool {
	return !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(s, p) })
}
