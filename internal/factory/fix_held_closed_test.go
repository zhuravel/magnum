package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// A PR that closed or merged needs nothing of you: the factory's fix lane
// drops what it held for it quietly (the reviewer's P3 on the switch day:
// the sandbox PR got an alert of "merge dropped … P merges the
// parent again" after its close, its work left held).

// A held merge whose PR closed or merged is dropped with fix.held_dropped,
// and nothing more: no attention raised in its place, no alert, and the
// PR's work leaves held for idle, with fix.ended.
func TestAHeldMergeWhosePRClosedOrMergedGoesQuietly(t *testing.T) {
	for _, c := range []struct{ name, state, why string }{
		{"a close", store.GHClosed, "the PR closed"},
		{"a merge", store.GHMerged, "the PR merged"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := holdMerged(t)
			alerts, raises := len(r.events(0, "alert")), len(r.reqs.attentions(t))
			r.fixes.setCI(func(ci *FixCIPR) { ci.PR.GHState = c.state })
			r.clock.Add(time.Minute)
			r.fixTick()
			r.wantDropped(c.why)
			if got := r.events(0, "alert"); len(got) != alerts {
				t.Errorf("alerts %+v, want none after the drop", got[alerts:])
			}
			if got := r.reqs.attentions(t); len(got) != raises {
				t.Errorf("attention requests %+v, want none after the drop", got[raises:])
			}
			if w := r.shopWork(); w.Phase != registry.PRWorkIdle {
				t.Errorf("the work is %s, want idle", w.Phase)
			}
			if evs := r.eventsWith("fix.ended", c.why); len(evs) != 1 {
				t.Errorf("fix.ended %+v, want one saying %q", r.events(0, "fix.ended"), c.why)
			}
		})
	}
}

// The heal of a work an older build left held on a closed PR, as
// the switch day's sandbox PR's: in phase held, its PR closed or merged in
// magnum's registry, and no held merge's record, it goes back to idle at
// the next tick, with fix.ended, and nothing is raised. A held work on an
// open PR stays held, and so does one whose held merge's record stands
// (its drop is the held merges' check's).
func TestAWorkLeftHeldOnAClosedPRGoesBackToIdle(t *testing.T) {
	dropped := attention.MergeDroppedText("magnum dropped fx-fixer's held merge d3d3d3d of master at c0c0c0c: the PR closed")
	for _, c := range []struct {
		name, state, why string
		record           bool
		held             bool // the work stays held
	}{
		{name: "closed", state: store.GHClosed, why: "the PR closed"},
		{name: "merged", state: store.GHMerged, why: "the PR merged"},
		{name: "open", state: store.GHOpen, held: true},
		{name: "a held record", state: store.GHClosed, record: true, held: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newFixAlertRig(t)
			r.e.raiseAgain(r.ctx, r.shop(), dropped)
			raises := len(r.reqs.attentions(t))
			if c.record {
				if err := r.e.writeHeld(r.shop(), fixwork.HeldMerge{Repo: shopPR.Repo, Number: shopPR.Number, Merge: fixerMerge, Head: headA,
					Base: "master", Tip: parentTipSHA}); err != nil {
					t.Fatal(err)
				}
			}
			r.fixes.setCI(func(ci *FixCIPR) { ci.PR.GHState = c.state })
			if c.record { // the held merges' check would drop it: the heal alone
				r.e.healClosedHeld(r.ctx, []registry.PRWork{r.shop()})
			} else {
				r.tick()
			}
			w := r.shop()
			if c.held {
				if w.Phase != registry.PRWorkHeld {
					t.Errorf("the work is %s, want held", w.Phase)
				}
				if evs := r.events(0, "fix.ended"); len(evs) != 0 {
					t.Errorf("fix.ended %+v", evs)
				}
				return
			}
			if w.Phase != registry.PRWorkIdle {
				t.Errorf("the work is %s, want idle", w.Phase)
			}
			if evs := r.eventsWith("fix.ended", c.why); len(evs) != 1 || !strings.HasPrefix(evs[0].Text, "example/shop#7: ") {
				t.Errorf("fix.ended %+v, want one saying %q", r.events(0, "fix.ended"), c.why)
			}
			if got := r.reqs.attentions(t); len(got) != raises {
				t.Errorf("attention requests %+v, want none from the heal", got[raises:])
			}
			r.tick()
			if evs := r.events(0, "fix.ended"); len(evs) != 1 {
				t.Errorf("fix.ended %+v, want it once", evs)
			}
		})
	}
}
