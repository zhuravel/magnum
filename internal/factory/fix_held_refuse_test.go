package factory

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// J3, the stale check before a refusal (the engine's heldBlocksFix, its
// fourth review round): every path that refuses for a held merge first
// settles a landed one as pushed and drops a stale one, then goes on. The
// paths are the ask of a fix, of a CI fix and of a decide's loop, and a
// queued fix's start. Only a held merge that is neither refuses: "the
// factory holds fx-fixer's merge … for your y: … pushes it first, and a
// push of yours to the branch drops it".
func TestAStaleHeldMergeDropsBeforeARefusal(t *testing.T) {
	type path struct {
		name string
		run  func(r *parentRig) string // the path's words: its answer, or the start's fix.refused
	}
	ask := func(kind string, p any) func(r *parentRig) string {
		return func(r *parentRig) string { return r.ask(kind, p).Result }
	}
	paths := []path{
		{"the ask of a fix", ask(ReqFix, FixPayload{PRRef: shopPR})},
		{"the ask of a CI fix", ask(ReqFixCI, FixCIPayload{PRRef: shopPR})},
		{"the ask of a decide's loop", ask(ReqFixDecide, FixDecidePayload{PRRef: shopPR, DryRun: true,
			Decide: []FixDecision{{Thread: 2101, Reply: "Keep the cache."}}})},
		{"a queued fix's start", func(r *parentRig) string {
			r.queueFix(shopPR, headA)
			r.fixTick()
			var words []string
			for _, ev := range r.events(0, "fix.refused") {
				words = append(words, ev.Text)
			}
			return strings.Join(words, "\n")
		}},
	}
	for _, p := range paths {
		t.Run(p.name, func(t *testing.T) {
			t.Run("live", func(t *testing.T) {
				r := holdMerged(t)
				got := p.run(r)
				if !strings.Contains(got, "the factory holds fx-fixer's merge d3d3d3d of master at c0c0c0c for your y") ||
					!strings.Contains(got, "a push of yours to the branch drops it") {
					t.Errorf("%s = %q, want it refused for the held merge", p.name, got)
				}
				if _, ok := r.heldRecord(); !ok {
					t.Error("the held merge went")
				}
			})
			t.Run("stale", func(t *testing.T) {
				r := holdMerged(t)
				r.setHeld(func(h *fixwork.HeldMerge) { h.Head = strings.Repeat("e", 40) })
				if got := p.run(r); strings.Contains(got, "the factory holds") {
					t.Errorf("%s = %q, refused over a stale held merge", p.name, got)
				}
				r.wantDropped("its head moved from eeeeeee")
			})
			t.Run("landed", func(t *testing.T) {
				r := holdMerged(t)
				r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = fixerMerge })
				if got := p.run(r); strings.Contains(got, "the factory holds") {
					t.Errorf("%s = %q, refused over a merge on GitHub", p.name, got)
				}
				r.wantNoHeld()
				if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
					t.Errorf("fix.held_dropped %+v over a merge on GitHub", evs)
				}
				if evs := r.eventsWith("fix.parent_pushed", "found it on GitHub"); len(evs) != 1 {
					t.Errorf("fix.parent_pushed %+v", r.events(0, "fix.parent_pushed"))
				}
			})
		})
	}
	// the queued start's refusal is for good: the work goes back to idle
	r := holdMerged(t)
	r.queueFix(shopPR, headA)
	r.fixTick()
	if w := r.shopWork(); w.Phase != registry.PRWorkIdle || len(r.rt.fixerStarts()) != 1 {
		t.Errorf("the refused start's work is %s with %d fixer starts, want idle and none new", w.Phase, len(r.rt.fixerStarts()))
	}
}
