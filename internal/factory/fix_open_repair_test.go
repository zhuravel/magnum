package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
)

// workRound records a local round of the shop PR's work that begins now
// and ends after took with exit (a review cycle of the PR work).
func (r *lookRig) workRound(exit string, took time.Duration) {
	r.t.Helper()
	c, err := r.reg.BeginWorkCycle(r.ctx, r.w.ID, headA, "skill")
	if err != nil {
		r.t.Fatal(err)
	}
	r.clock.Add(took)
	if err := r.reg.EndCycle(r.ctx, c.ID, headA, "", exit, 0); err != nil {
		r.t.Fatal(err)
	}
}

// rowThreads are n of rev-ann's threads on the shop PR from id on, each
// with its one comment, and their keys.
func rowThreads(id int64, n int, at time.Time) ([]github.Thread, []string) {
	var ths []github.Thread
	var keys []string
	for i := range n {
		tid := id + int64(10*i)
		ths = append(ths, thread(tid, "app/models/offer.rb", 40+i, at, []string{"rev-ann"}, "Rename this"))
		keys = append(keys, fixwork.ThreadKey(tid, tid))
	}
	return ths, keys
}

// The repair of an earlier build's hand-offs (RR7): the look's first step
// on a PR's work in this build re-opens, once, the other reviewers' items
// a loop of the factory's handed at an end for a cause, and says so. The
// live shape: six threads and a change request handed after a local round
// that did not finish, with no push since the cycle began, are work again
// (mutant: no repair); magnum's review handed with them stays handed
// (mutant: every key); four keys handed at your stop after the cycle
// pushed stay (mutant: the evidence without the push check); and two
// handed 15 days before the look stay (mutant: no bound).
func TestTheFirstLookReopensWhatALoopHandedAtAnEndForACause(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Factory.Fix = config.FactoryFixOff // the look decides, and starts nothing
	old := r.clock.Now()
	cThreads, cKeys := rowThreads(4322459200, 2, old.Add(-time.Hour))
	r.cycleWith("run-c", "r-review-c", old, nil) // 15 days before the look: a round that did not finish, two keys handed
	r.clock.Add(time.Minute)
	r.workRound(registry.ExitUnavailable, 4*time.Minute)
	cAt := r.clock.Now().Add(time.Minute)

	r.clock.Add(15 * 24 * time.Hour)
	bThreads, bKeys := rowThreads(4322459100, 4, r.clock.Now().Add(-time.Hour))
	bCycle := r.clock.Now()
	r.cycleWith("run-b", "r-review-b", bCycle, nil) // a cycle that pushed, then your stop: four keys handed
	r.pushed(bCycle.Add(10*time.Minute), headB)
	r.clock.Add(20 * time.Minute)
	if err := r.reg.AppendEvent(r.ctx, 0, "fix.stopped", registry.PhaseInfo, "example/shop#7: you stopped its fix loop (fixing, cycle 2)"); err != nil {
		t.Fatal(err)
	}
	bAt := r.clock.Now().Add(time.Minute)

	r.clock.Add(time.Hour)
	aThreads, aKeys := rowThreads(4322459000, 6, r.clock.Now().Add(-time.Hour))
	cr := lookChangeRequest(9001, r.clock.Now().Add(-time.Hour))
	aKeys = append(aKeys, "remark:9001")
	r.cycleWith("run-a", "r-review-a", r.clock.Now(), nil) // the live shape: its local round did not finish, nothing pushed
	r.clock.Add(time.Minute)
	r.workRound(registry.ExitUnavailable, 4*time.Minute)
	aAt := r.clock.Now().Add(time.Minute)
	r.clock.Add(time.Hour) // the new build's first look

	r.findings(1) // magnum's review at the head, handed with the live shape's items, stays open on GitHub
	handed := map[string]time.Time{fixwork.ReviewKey("r-review"): aAt}
	for _, g := range []struct {
		keys []string
		at   time.Time
	}{{aKeys, aAt}, {bKeys, bAt}, {cKeys, cAt}} {
		for _, k := range g.keys {
			handed[k] = g.at
		}
	}
	r.seedLedger(fixwork.Ledger{Since: old.Add(-time.Hour), Handed: handed, Cycles: 3})
	r.threads.set(7, append(append(aThreads, bThreads...), cThreads...)...)
	r.reviewsAre(cr)
	r.look()
	l := r.ledger()
	for _, k := range aKeys {
		if _, ok := l.Handed[k]; ok {
			t.Errorf("handed = %v: %s, handed after a round that did not finish with nothing pushed, is not re-opened", l.Handed, k)
		}
	}
	for what, keys := range map[string][]string{"magnum's review": {fixwork.ReviewKey("r-review")}, "a stop after a push": bKeys,
		"15 days before": cKeys} {
		for _, k := range keys {
			if _, ok := l.Handed[k]; !ok {
				t.Errorf("handed = %v: %s (%s) was re-opened", l.Handed, k, what)
			}
		}
	}
	if !l.Repaired {
		t.Error("the ledger's repair mark is unset after the repair")
	}
	evs := r.events(0, "fix.reopened")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "re-opens 7 items of other reviewers") || !strings.Contains(evs[0].Text, "a local round that did not finish") {
		t.Fatalf("fix.reopened %+v, want the seven items and their cause", evs)
	}
	r.clock.Add(time.Minute)
	r.seedLedger(func() fixwork.Ledger { c := r.ledger(); c.Handed[aKeys[0]] = aAt; return c }()) // handed again, as a final end would
	r.look()
	if _, ok := r.ledger().Handed[aKeys[0]]; !ok || len(r.events(0, "fix.reopened")) != 1 {
		t.Errorf("the repair ran again: handed %v, events %+v", r.ledger().Handed, r.events(0, "fix.reopened"))
	}
}
