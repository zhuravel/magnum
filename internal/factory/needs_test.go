package factory

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// What waits on you (needs.go): what counts in the toast's "N need you"
// and in needs.json, for how long, and from when.

// wantNeeds fails unless needs.json is this daemon's record and lists keys,
// in order; it returns its items.
func (r *alertRig) wantNeeds(why string, keys ...string) []NeedItem {
	r.t.Helper()
	rec, ok, err := ReadNeeds(r.layout)
	if err != nil || !ok || rec.PID != os.Getpid() || rec.At.IsZero() {
		r.t.Fatalf("%s: needs.json %+v (%v, %v), want this daemon's record", why, rec, ok, err)
	}
	var got []string
	for _, it := range rec.Items {
		got = append(got, it.Key)
	}
	if !slices.Equal(got, keys) {
		r.t.Fatalf("%s: needs.json's keys %q, want %q", why, got, keys)
	}
	return rec.Items
}

// shopLook is the look's raise on the shop PR of what its loops left you.
const shopLook = "fix: 1 item the fixer left needs you: " + shopURL + "#discussion_r2101"

// raiseLook has the look's record raise shopLook on the shop PR, and its
// alert say it.
func (r *fixAlertRig) raiseLook() {
	r.t.Helper()
	r.update(func(u *registry.PRWorkUpdate) {
		u.Ledger(fixwork.Ledger{Raised: []string{"thread:2101"}, RaisedMsg: shopLook})
	})
	r.e.alert(r.ctx, 0, "example/shop#7 needs you: "+strings.TrimPrefix(shopLook, "fix: "))
}

// The review of G4's P1: nothing prunes the look's raise of a PR that
// merged or closed, so its alert stood, and counted in every toast and in
// needs.json for 30 days. A wait of the fix lane counts only while magnum's
// registry does not read its PR merged or closed: the look's raise on a PR
// that merged, and a held loop's call on one that closed, leave needs.json
// and the next toast's count.
func TestAWaitOnAPRThatMergedOrClosedNoLongerCounts(t *testing.T) {
	for _, c := range []struct {
		name  string
		raise func(r *fixAlertRig)
		state string
		line  string
	}{
		{"the look's raise, merged", (*fixAlertRig).raiseLook, store.GHMerged, "example/shop#7 items left"},
		{"a held loop's call, closed", func(r *fixAlertRig) { r.e.raiseAgain(r.ctx, r.shop(), shopCall) }, store.GHClosed,
			"example/shop#7 your call"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newFixAlertRig(t)
			c.raise(r)
			r.tick()
			r.after(2 * time.Minute)
			first := shownToast{"factory: 1 needs you", c.line}
			r.wantToasts("the raise", first)
			r.wantNeeds("while the PR is open", "example/shop#7")

			r.fixes.setCI(func(ci *FixCIPR) { ci.PR.GHState = c.state })
			r.tick()
			r.wantNeeds("after the PR is " + c.state)
			task := r.needsYou("PR-12345", "3 questions before coding")
			r.tick()
			r.after(2 * time.Minute)
			r.wantToasts("a new wait after it", first, shownToast{"factory: 1 needs you", "PR-12345 questions"})
			r.wantNeeds("after the new wait", strconv.FormatInt(task.ID, 10))
		})
	}
}

// A look's raise whose PR merges before its toast (in the 2 minutes it
// waits for others, or under quiet hours) is dropped, with its event, and
// never toasts "factory: nothing needs you" beside its line (the review of
// the G4 fix round, its P3-a). An alert whose work cannot be read is still
// delivered (TestAFixLaneAlertWhoseWorkCannotBeReadIsDelivered).
func TestALooksRaiseWhosePRMergesBeforeItsToastIsDropped(t *testing.T) {
	r := newFixAlertRig(t)
	r.raiseLook()
	r.tick()
	r.clock.Add(time.Minute)
	r.fixes.setCI(func(ci *FixCIPR) { ci.PR.GHState = store.GHMerged })
	r.after(time.Minute)
	r.wantToasts("after the 2 minutes")
	if got := r.drops(0); len(got) != 1 || got[0] != "example/shop#7 items left: dropped, it no longer waits on you" {
		t.Errorf("dropped %q, want the look's raise", got)
	}
	r.wantNeeds("after the drop")
}

// A PR's item is its held loop's call, whatever alert of it came first:
// its line, short wait and words are the held alert's, and its report is
// the fixer's whose loop holds it; since when it waits is its oldest
// standing alert's time (here magnum's late review, a minute before).
func TestAPRsNeedIsItsHeldCallWithItsReportWhateverAlertCameFirst(t *testing.T) {
	r := newFixAlertRig(t)
	r.fixes.setCI(func(c *FixCIPR) { c.PR.ReviewedSHA = new(headB) })
	late := r.clock.Now().UTC()
	r.e.alert(r.ctx, 0, shopLate)
	r.clock.Add(time.Minute)
	w := r.shop()
	l := r.e.loopOf(w)
	l.Report = "/reports/fx-fixer.md"
	if err := r.e.writeLoop(w, l); err != nil {
		t.Fatal(err)
	}
	r.e.raiseAgain(r.ctx, w, shopCall)
	r.tick()
	it := r.wantNeeds("the late review, then the call", "example/shop#7")[0]
	if it.Line != "example/shop#7 your call" || it.Wait != "your call" || it.Words != "example/shop#7 needs you: "+shopCall ||
		it.Report != "/reports/fx-fixer.md" || !it.Since.Equal(late) {
		t.Fatalf("the PR's item %+v, want the call's words, the fixer's report, since %s", it, late)
	}
	r.e.liftHeld(r.ctx, r.shop())
	r.tick()
	if it := r.wantNeeds("after the call was lifted", "example/shop#7")[0]; it.Line != "example/shop#7 review late" || it.Report != "" {
		t.Fatalf("the PR's item %+v, want the late review alone, with no report", it)
	}
}

// After a restart the delivery takes again the alerts that stand, and an
// older alert of a wait that came back stands again beside the new one: the
// wait counts from its newest alert, not from the first time it waited.
func TestAWaitThatCameBackCountsFromItsNewestAlertAfterARestart(t *testing.T) {
	r := newAlertRig(t)
	task := r.needsYou("PR-12345", "3 questions before coding")
	r.tick()
	r.after(2 * time.Minute)
	r.backToWork(task)
	r.after(time.Hour)
	r.wantNeeds("after your answer")
	back := r.clock.Now().UTC()
	r.e.toOperator(r.ctx, r.reload(task.ID), "2 questions before coding", becauseStageStopped)
	r.tick()
	r.after(2 * time.Minute)
	r.wantToasts("both waits", shownToast{"factory: 1 needs you", "PR-12345 questions"},
		shownToast{"factory: 1 needs you", "PR-12345 questions"})
	key := strconv.FormatInt(task.ID, 10)
	if it := r.wantNeeds("before the restart", key)[0]; !it.Since.Equal(back) {
		t.Fatalf("before the restart: since %s, want %s", it.Since, back)
	}
	r.restart()
	r.tick()
	if it := r.wantNeeds("after the restart", key)[0]; !it.Since.Equal(back) {
		t.Fatalf("after the restart: since %s, want %s, when the wait came back", it.Since, back)
	}
}

// A restart takes again every alert of the last 30 days that stands, not
// only those among the newest 256 alerts: a call raised before 300 alerts
// of news still counts after it.
func TestARestartTakesAgainAStandingAlertBeforeManyOthers(t *testing.T) {
	r := newFixAlertRig(t)
	r.e.raiseAgain(r.ctx, r.shop(), shopCall)
	r.tick()
	r.after(2 * time.Minute)
	for i := range 300 {
		r.e.alert(r.ctx, 0, fmt.Sprintf("factory: %scheck %d", healsAlert, i))
	}
	r.tick()
	r.after(2 * time.Minute)
	r.wantNeeds("before the restart", "example/shop#7")
	r.restart()
	r.tick()
	r.wantNeeds("after the restart", "example/shop#7")
}

// Of alerts of one task in the same words, a restart takes again the newest
// alone: they count alike, and the newest says when the wait last began.
// Mutant: every one of them taken, which kept the older alerts of the same
// words in the delivery's shown list beside the newest.
func TestARestartTakesAgainTheNewestOfAlertsInTheSameWordsAlone(t *testing.T) {
	r := newFixAlertRig(t)
	r.e.raiseAgain(r.ctx, r.shop(), shopCall)
	r.tick()
	r.after(2 * time.Minute)
	r.e.raiseAgain(r.ctx, r.shop(), shopCall)
	r.tick()
	r.after(2 * time.Minute)
	r.wantNeeds("before the restart", "example/shop#7")
	r.restart()
	r.tick()
	r.wantNeeds("after the restart", "example/shop#7")
	if n := len(r.e.alerts.shown); n != 1 {
		t.Fatalf("a restart took again %d alerts of the call in the same words, want the newest alone", n)
	}
}

// A read of the alerts after a start that fails is tried again at a later
// tick: what stood before the restart still counts.
func TestARestartsReadOfTheStandingAlertsThatFailsIsTriedAgain(t *testing.T) {
	r := newFixAlertRig(t)
	r.e.raiseAgain(r.ctx, r.shop(), shopCall)
	r.tick()
	r.after(2 * time.Minute)
	r.restart()
	failed, cancel := context.WithCancel(r.ctx)
	cancel()
	r.e.readAlerts(failed, r.clock.Now(), nil)
	if len(r.e.alerts.shown) != 0 {
		t.Fatalf("a read on a canceled context took %d alerts", len(r.e.alerts.shown))
	}
	r.tick()
	r.wantNeeds("at the next tick", "example/shop#7")
}

// A wait lifted before a restart is not taken again after it: its alert no
// longer stands.
func TestARestartAfterALiftDoesNotTakeTheLiftedAlertAgain(t *testing.T) {
	r := newFixAlertRig(t)
	r.e.raiseAgain(r.ctx, r.shop(), shopCall)
	r.tick()
	r.after(2 * time.Minute)
	r.wantNeeds("the call", "example/shop#7")
	r.e.liftHeld(r.ctx, r.shop())
	r.tick()
	r.wantNeeds("after the lift")
	r.restart()
	r.tick()
	r.wantNeeds("after a restart")
}
