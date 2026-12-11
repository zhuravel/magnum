package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// startFailOf is a backoff after run failed starts in a row of class cause
// at prHead, the first 40 minutes before the screen's now, the next try 20
// minutes after it.
func startFailOf(cause string, run int) *fixwork.StartFail {
	return &fixwork.StartFail{Head: prHead, Fails: run, Cause: cause, At: screenNow.Add(-5 * time.Minute), Next: screenNow.Add(20 * time.Minute),
		Run: run, Since: screenNow.Add(-40 * time.Minute), Line: "claim factory4 for example/talkable#4610: reset_db failed"}
}

// The factory's fix loop on your PR whose start failed three times in a row
// for one class puts the PR's row in NEEDS YOU (its verdict still says the
// backoff, which goes on), its blocker naming the count and the class, its
// card the run in words (the error's line, since when, the next try) and
// your moves with their keys and the factory's pick: for a reset of the
// copy's databases (1) f, (2) D, (3) F and the pick (2), whose key is the
// row's move; for any other class (1) f and (3) F, the pick (1). A
// published task's PR says the same on the task's card. Two failures, and
// fix off, leave the row where its verdict puts it.
func TestFailedStartsThatWaitOnYouPutTheRowInNeedsYouWithItsMoves(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	backoff := verdict(engine.OpenWaits, "the fix loop's start failed at a1b2c3d (…; 3 failures in a row): autofix starts it again at 09:25")
	r.own(81, 4610, func(v *PRState) {
		v.HasOpen, v.Open, v.StartFail = true, backoff, startFailOf(startCauseResetDB, 3)
	})
	r.own(82, 4611, func(v *PRState) {
		v.HasOpen, v.Open, v.StartFail = true, backoff, startFailOf(startCauseResetDB, 2)
	})
	r.own(83, 4612, func(v *PRState) {
		v.HasOpen, v.Open, v.StartFail, v.FixOff = true, backoff, startFailOf(startCauseResetDB, 3), true
	})
	task := r.publishedTask("PR-12340", 4613)
	r.pr(4613, func(v *PRState) {
		v.HasOpen, v.Open, v.StartFail = true, backoff, startFailOf(startCauseClaim, 4)
	})
	d := r.data(time.Time{})

	row := rowOf(t, d, "#4610")
	switch {
	case row.Group != tui.GroupNeedsYou || row.Mark != tui.MarkNeedsYou || row.Class != string(waits.ClassFixStartFails):
		t.Errorf("the row: group %v, mark %v, class %q; want NEEDS YOU, %s", row.Group, row.Mark, row.Class, waits.ClassFixStartFails)
	case len(row.WaitsOn) != 1 || !row.WaitsOn[0].OnYou ||
		row.WaitsOn[0].What != "fix of #4610 failed to start 3 times in a row ("+startCauseResetDB+")" || row.WaitsOn[0].Short != startFailsShort:
		t.Errorf("its blocker %+v", row.WaitsOn)
	case row.Move != "D recreates the copy's databases and retries" || row.MoveShort != "D":
		t.Errorf("its move %q (%q), want the pick, D", row.Move, row.MoveShort)
	case !row.Since.Equal(screenNow.Add(-40 * time.Minute)):
		t.Errorf("since %v, want the run's first failure", row.Since)
	case row.PR == nil || !row.PR.RecreateDBs:
		t.Errorf("its PR %+v, want D to recreate the copy's databases", row.PR)
	}
	card := d.Cards[-81].Task
	f := startFailOf(startCauseResetDB, 3)
	if card.WaitingFor != f.OnYouWords(screenNow, nil) || !strings.Contains(card.WaitingFor, "reset_db failed") ||
		!strings.Contains(card.WaitingFor, "autofix tries again at "+fixwork.WaitClock(f.Next, screenNow)) {
		t.Errorf("its card waits for %q", card.WaitingFor)
	}
	want := []string{"(1) f retry now", "(2) D recreate the copy's databases and retry", "(3) F stop autofix on it",
		"the factory picks (2): " + startFailPickWhy(startCauseResetDB)}
	if !slices.Equal(card.Options, want) {
		t.Errorf("its card's options %q, want %q", card.Options, want)
	}

	for _, key := range []string{"#4611", "#4612"} {
		if row := rowOf(t, d, key); row.Group == tui.GroupNeedsYou || row.Class == string(waits.ClassFixStartFails) || row.PR != nil && row.PR.RecreateDBs {
			t.Errorf("%s (two failures, or fix off) is on you: %+v", key, row)
		}
	}

	if row := rowOf(t, d, "PR-12340"); row.Group != tui.GroupNeedsYou || row.Move != "f retries now" || row.MoveShort != "f" ||
		row.PR == nil || row.PR.RecreateDBs {
		t.Errorf("a published task's PR whose claim failed 4 times: group %v, move %q (%q), PR %+v; want NEEDS YOU, f, no D", row.Group,
			row.Move, row.MoveShort, row.PR)
	}
	want = []string{"(1) f retry now", "(3) F stop autofix on it", "the factory picks (1): " + startFailPickWhy(startCauseClaim)}
	if got := d.Cards[task.ID].Task.Options; !slices.Equal(got, want) {
		t.Errorf("the task's card's options %q, want %q", got, want)
	}
}

// While autofix tries the loop again (its fix queued and claiming), the
// row of failed starts that wait on you stays in NEEDS YOU, as needs.json
// keeps it (the reviewer's P3 on W0.5): the loop at work does not move it
// to the fixer's group for the minutes its claim takes. Its move waits for
// that claim, and it offers no D, which the factory refuses while a loop
// is at work (the reviewer's P3-2 on 8ef4cf3f); its card says that f and
// D wait for the claim, and F and K act at once.
func TestFailedStartsThatWaitOnYouKeepTheRowInNeedsYouWhileAutofixRetries(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	backoff := verdict(engine.OpenWaits, "the fix loop's start failed at a1b2c3d (…; 3 failures in a row): autofix starts it again at 09:25")
	r.own(81, 4610, func(v *PRState) {
		v.HasOpen, v.Open, v.StartFail = true, backoff, startFailOf(startCauseResetDB, 3)
		v.Fixing, v.Fix = true, engine.FixState{Cycle: 1, Cap: 3, Phase: "queued", Head: prHead}
	})
	d := r.data(time.Time{})
	row := rowOf(t, d, "#4610")
	switch {
	case row.Group != tui.GroupNeedsYou || row.Class != string(waits.ClassFixStartFails):
		t.Errorf("the row while autofix retries: group %v, class %q; want NEEDS YOU, %s", row.Group, row.Class, waits.ClassFixStartFails)
	case row.MoveShort != "wait" || !strings.Contains(row.Move, "after the claim autofix runs now"):
		t.Errorf("its move %q (%q), want a wait for the claim", row.Move, row.MoveShort)
	case row.PR == nil || row.PR.RecreateDBs:
		t.Errorf("its PR %+v, want no D while the claim runs", row.PR)
	}
	if opts := d.Cards[-81].Task.Options; len(opts) == 0 || opts[0] != startFailClaimRuns {
		t.Errorf("its card's options %q, want first that f and D wait for the claim", opts)
	}
}

// While your stop holds autofix off the head its starts failed at, the
// wait's words say so in place of a next try (the reviewer's P3-3 on
// 8ef4cf3f), on the card as in needs.json.
func TestFailedStartsThatWaitOnYouSayYourStop(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	backoff := verdict(engine.OpenWaits, "the fix loop's start failed at a1b2c3d (…; 3 failures in a row): autofix starts it again at 09:25")
	r.own(81, 4610, func(v *PRState) {
		v.HasOpen, v.Open, v.StartFail = true, backoff, startFailOf(startCauseResetDB, 3)
		v.StopHold = &fixwork.StopHold{Head: prHead, At: screenNow.Add(-time.Minute)}
	})
	d := r.data(time.Time{})
	if card := d.Cards[-81].Task; !strings.Contains(card.WaitingFor, "your stop holds autofix off") || strings.Contains(card.WaitingFor, "tries again at") {
		t.Errorf("its card waits for %q, want your stop named and no next try", card.WaitingFor)
	}
}

// The factory screen reads a PR's failed starts and your stop's hold from the
// ledger of the factory's registry (PRStates: StartFail, StopHold), which
// its row and card say; a PR you took out of the factory's fixes (fix off)
// reads neither (the reviewer's P3-3 on 8ef4cf3f).
func TestPRStatesReadTheFailedStartsAndYourStopOfAPRTheFactoryFixes(t *testing.T) {
	l, st := magnumLayout(t)
	now := time.Now().UTC()
	head := strings.Repeat("ab", 20)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	ledger := fixwork.Ledger{
		StartFail: &fixwork.StartFail{Head: head, Fails: 3, Cause: startCauseResetDB, At: now, Next: now.Add(20 * time.Minute), Run: 3,
			Since: now.Add(-40 * time.Minute), Line: "claim factory4: reset_db failed"},
		Stopped: &fixwork.StopHold{Head: head, At: now},
	}
	var refs []PRRef
	for n := 1; n <= 2; n++ {
		pr := magnumPR(t, st, n, head, nil)
		setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: now.Add(-time.Hour), By: "magnum fix --handover"})
		factoryWork(t, reg, n, registry.PRWorkIdle, 0, func(u *registry.PRWorkUpdate) {
			u.Ledger(ledger)
			if n == 2 {
				u.FixOff(&fixwork.FixOff{Since: now, By: "magnum fix --off"})
			}
		})
		refs = append(refs, PRRef{"example/shop", n})
	}
	views, err := NewMagnum(l, selfConfig()).PRStates(t.Context(), refs)
	if err != nil {
		t.Fatal(err)
	}
	if v := views[refs[0]]; v.StartFail == nil || v.StartFail.Run != 3 || v.StopHold == nil || v.StopHold.Head != head {
		t.Errorf("#1: failed starts %+v, stop %+v; want the ledger's run of 3 and your stop's hold", v.StartFail, v.StopHold)
	}
	if v := views[refs[1]]; v.StartFail != nil || v.StopHold != nil {
		t.Errorf("#2, fix off: failed starts %+v, stop %+v; want none", v.StartFail, v.StopHold)
	}
}
