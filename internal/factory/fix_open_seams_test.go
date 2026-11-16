package factory

import (
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
)

// The seams of the look's start (T4d.2, fix_open_start.go) with its needs
// you (T4d.3, fix_open_needs.go) and its Actions batch (T4d.5,
// fix_open_runs.go), wired at T4d.2's merge: each row fails on the mutant
// its comment names (DECISIONS "The seams of the look's start").

// Every need of the verdict carries its typed reason, which your move on
// the factory's screen reads (reasonMove): the two needs of kind loop the
// look's start adds (lookQueue), a start the fix lane refused as nothing to
// fix and that refusal while it stands at the same fingerprint, carry
// fixwork.ReasonRefused, as the engine's openStart's do (fixwork's and the
// engine's tests of this name have the other rows). Mutants: either need
// with no reason.
func TestEveryNeedOfTheVerdictCarriesItsReason(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Pipeline.HandsOffAfterPush.Duration = 20 * time.Minute
	th := r.colleagueThread(4322458360)
	r.threads.set(7, th)
	r.pushedNow()
	r.tick() // the look reads the thread; hands off still
	r.threads.set(7, answered(th))
	r.clock.Add(21 * time.Minute) // past the hands-off time, before the safety read: the start's own read finds nothing
	want := func(name string) {
		t.Helper()
		v := r.wantOpen(fixwork.OpenNeedsYou, "nothing to fix")
		if i := slices.IndexFunc(v.Needs, func(n fixwork.OpenNeed) bool { return n.Kind == "loop" }); i < 0 || v.Needs[i].Reason != fixwork.ReasonRefused {
			t.Errorf("%s: needs %+v, want kind loop for %s", name, v.Needs, fixwork.ReasonRefused)
		}
	}
	r.tick()
	want("the fix lane's refusal")
	if l := r.ledger(); l.Refused == "" {
		t.Fatalf("ledger refused %q, want the refusal kept at the PR's fingerprint", l.Refused)
	}
	r.clock.Add(time.Minute)
	r.tick()
	want("the refusal that stands")
}
