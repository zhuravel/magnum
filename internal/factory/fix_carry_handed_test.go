package factory

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// A cycle that carried someone else's push, whose fixer had merged a base
// that brought workflow changes (U1): its push turn's push carries those
// workflow files beside the carry's merge and the fixer's commits, which
// the pane's token may not push (`magnum push` hands it over), and which
// magnum's Workflows token pushes only for a merge of the base alone (U3).
// So GitHub keeps the head the turn started from, and the loop ends
// needing you with the merge by hand, the checkout's HEAD kept under its
// ref, never as an unconfirmed push with nothing kept (P3-6 of the carry's
// review). Mutant: handedPush skipping a carried cycle (the push left to
// the confirmation, which fails it unconfirmed).
func TestACarriedPushWithWorkflowChangesEndsNeedingYouAndKeepsItsHead(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	if conts := r.continues(); len(conts) != 1 || r.turn(w).Local.Carried != carryMerge {
		t.Fatalf("the cycle's later turns %q, local %+v; want the push turn after the carry", conts, r.turn(w).Local)
	}
	r.git.set(func(g *fakeMergeGit) { g.workflows = []string{fixwork.WorkflowsPath + "/ci.yml"} })
	_, push := r.turnOf(w.ID)
	r.report(push, []string{carryMerge[:7], headB[:7]}) // `magnum push` handed it over: GitHub still has the new head
	r.rt.endFixer(push, store.RunEnded, "", false)
	r.fixTick()
	ref := fixKeptRef(7, carryMerge)
	evs := r.eventsWith("fix.needs_you", "its push after the factory's merge 6d6d6d6 of someone else's push carries workflow changes (1 file), "+
		"which magnum pushes with its own Workflows token only for a merge of the base alone")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "is kept as "+ref) {
		t.Fatalf("fix.needs_you %+v, failed %+v; want the refusal and the ref", r.events(0, "fix.needs_you"), r.events(0, "fix.failed"))
	}
	if got := r.git.heldRefs()[shopClone+" "+ref]; got != carryMerge || r.work(w.ID).Phase != registry.PRWorkHeld || len(r.events(0, "fix.pushed")) != 0 {
		t.Fatalf("the ref %s at %q, phase %s, pushed %+v; want the head kept, the loop held, nothing pushed", ref, got, r.work(w.ID).Phase,
			r.events(0, "fix.pushed"))
	}
}
