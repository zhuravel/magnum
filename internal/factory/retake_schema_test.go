package factory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/slots"
)

// The words of a retake's reload in fix1: the check's before its server
// starts (setGap("fix1", 3, "20261021113000")), and the net's.
const (
	retakeGapWords = "fix1's development database lacked 3 of the code's migrations (newest 20261021113000): reset_db before its server starts"
	retakeNetWords = "fix1's server refused to boot with pending migrations: reset_db, then its server starts once more"
)

// newSchemaRetakeRig is the retake rig whose repository reloads its copies'
// databases with reset_db, as a Rails repository's does.
func newSchemaRetakeRig(t *testing.T) *retakeRig {
	t.Helper()
	r := newRetakeRig(t)
	r.shopRepo().ResetDB = []string{"bin/rails db:schema:load"}
	r.copies.resetDBs = qaDBs
	return r
}

// begun is the shop PR's work whose loop ended with one stale screenshot:
// its retake begins with the next tick.
func (r *retakeRig) begun() registry.PRWork {
	r.t.Helper()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.endsClean(w)
	return w
}

// starts is how many servers the copies started so far.
func (r *retakeRig) starts() int { return len(r.copies.log().started) }

// A fix copy whose development database lacks some of the code's migrations
// is reloaded before the retake starts its server, as a task's copy is
// before QA: the reload runs first, for the PR's work (whose owner and guard
// the copy has), is said, and the walk goes on to its end. Mutant: the
// server started on the databases as they were.
func TestARetakeReloadsACopyBehindTheCodesMigrationsBeforeItsServerStarts(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.copies.setGap("fix1", 3, "20261021113000")
	var order []string
	r.copies.onReset = func(Copy) { order = append(order, "reset_db") }
	r.copies.onStart = func(Copy) { order = append(order, "server") }
	w := r.begun()
	if !r.doneBy(w, 8) {
		t.Fatalf("the retake %+v, want done", r.retake(w))
	}
	if got := r.copies.reloads(); !slices.Equal(got, []string{"fix1: " + retakeGapWords}) || !slices.Equal(r.copies.fix.resets, []int64{w.ID}) {
		t.Fatalf("reloads %q for the works %v, want one for the PR's, saying why", got, r.copies.fix.resets)
	}
	if !slices.Equal(order, []string{"reset_db", "server"}) {
		t.Fatalf("order %q, want reset_db before the server's one start", order)
	}
	for _, want := range []string{retakeGapWords, "reset_db loaded " + strings.Join(qaDBs, ", ") + " in fix1"} {
		if evs := r.retakeEvents(want); len(evs) != 1 {
			t.Errorf("the events of %q: %+v, want one", want, evs)
		}
	}
	if evs := r.eventsWith("fix.retake", "failed"); len(evs) != 0 {
		t.Errorf("failures %+v, want none", evs)
	}
}

// The bug: Rails refused every boot of every pass because the reporting
// database lacked migrations, which the check (the development database
// alone) does not see. The boot that fails so asks for one reload, after
// which the server boots and the walk goes on. A read of the check that
// failed ended nothing. The reload's minutes (here 55) count toward neither
// the boot's 5 minutes nor the walk's cap of 30. Mutant: no reload, so both
// boots of the pass met the same databases.
func TestARetakesBootThatMeetsPendingMigrationsReloadsOnceAndBootsAgain(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.copies.gapErr = fmt.Errorf("the migrations of shop_development__fix1: %w", context.DeadlineExceeded)
	r.staleDatabases(false)
	fresh := r.copies.onReset
	r.copies.onReset = func(c Copy) {
		fresh(c)
		r.clock.Add(55 * time.Minute)
	}
	w := r.begun()
	if !r.doneBy(w, 10) {
		t.Fatalf("the retake %+v, want done", r.retake(w))
	}
	if got := r.copies.reloads(); !slices.Equal(got, []string{"fix1: " + retakeNetWords}) {
		t.Fatalf("reloads %q, want one after the failed boot", got)
	}
	if rec := r.retake(w); r.starts() != 2 || rec.Passes != 0 || rec.Walks != 0 || len(r.askFixes()) != 1 {
		t.Fatalf("%d servers started, the retake %+v: want the failed boot, the one after the reload and one walk", r.starts(), rec)
	}
	if evs := r.retakeEvents("the server's boot 1 failed"); len(evs) != 1 || !strings.HasSuffix(evs[0].Text, retakeNetWords) {
		t.Fatalf("the failed boot's words %+v, want the reload named", evs)
	}
	if evs := r.retakeEvents("the migrations of fix1's development database could not be read"); len(evs) == 0 {
		t.Fatal("the failed read is not said")
	}
}

// The boot after the pass's reload is not one of its two: a pass whose
// second boot met the pending migrations still boots after the reload, and
// has a boot more there when that one fails for another cause. Mutant: the
// reload after the last boot ended the pass.
func TestTheReloadAfterAPassesLastBootGivesItsBootsBack(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.copies.onStart = func(c Copy) { // under the fake's lock
		n := len(r.copies.started)
		if n == 2 {
			r.appendLog(c.Name, railsPending)
		}
		if n <= 3 { // 1: another cause; 2: pending migrations; 3, after the reload: another cause
			r.copies.endAtStart++
		}
	}
	w := r.begun()
	if !r.doneBy(w, 12) {
		t.Fatalf("the retake %+v, want done", r.retake(w))
	}
	if rl := r.copies.reloads(); len(rl) != 1 || r.starts() != 4 || r.retake(w).Passes != 0 {
		t.Fatalf("reloads %q, %d servers started, %d passes failed: want one reload and four boots in one pass", rl, r.starts(),
			r.retake(w).Passes)
	}
}

// A server that still refuses to boot after the pass's reload fails the
// retake at once: every later pass would load the same schema files. The
// alert names the reload, its databases, the log and what a reload cannot
// load, quotes no word of the log, and stays the factory's own wait; the
// copy goes. Mutant: two more passes, or a second reload.
func TestARetakeThatMeetsPendingMigrationsAfterItsReloadFailsAtOnce(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.staleDatabases(true)
	w := r.begun()
	if !r.tickUntil(8, r.stepIs(w, retakeFailed)) {
		t.Fatalf("the retake %+v, want failed with no pass to wait for", r.retake(w))
	}
	if rl := r.copies.reloads(); len(rl) != 1 || r.starts() != 2 || r.released(w) != 1 {
		t.Fatalf("reloads %q, %d servers started, the copy released %d times: want one reload, a boot on each side, the copy let go",
			rl, r.starts(), r.released(w))
	}
	alerts := r.alertsOf(w)
	if len(alerts) != 1 {
		t.Fatalf("the alerts %+v, want one", alerts)
	}
	for _, want := range []string{
		"the factory could not retake 1 screenshot its fix made stale: fix1's server still refused to boot with pending migrations " +
			"after reset_db loaded " + strings.Join(qaDBs, ", "),
		"its log is " + serverLogIn(r.layout.Logs(), "fix1"),
		"A migration the code adds without its schema dump stays pending after a reload",
		"the end of the PR's next fix loop retakes the images",
	} {
		if !strings.Contains(alerts[0].Text, want) {
			t.Errorf("the alert %q, want %q in it", alerts[0].Text, want)
		}
	}
	if strings.Contains(alerts[0].Text, "PendingMigrationError") || strings.Contains(alerts[0].Text, "AddCreditsToUsers") {
		t.Errorf("the alert %q quotes the server's log", alerts[0].Text)
	}
	if items := r.needItems(); len(items) != 1 || items[0].Kind != NeedFactory {
		t.Errorf("what waits %+v, want the retake as the factory's own wait", items)
	}
	if got := r.e.carriedShots(w); len(got) != 1 || got[0].URL != loginShot {
		t.Errorf("the next loop's end takes %+v on, want the image", got)
	}
}

// A boot reads its own bytes of the server's log alone, which keeps every
// boot: an earlier boot's words of pending migrations reload nothing for a
// boot that failed otherwise, nor for one that started no server (another
// one holds the port).
func TestAnEarlierBootsPendingWordsReloadNothingForARetake(t *testing.T) {
	for name, c := range map[string]struct {
		set   func(r *retakeRig)
		words string
	}{
		"the server ends for another cause": {func(r *retakeRig) { r.copies.endAtStart = 2 },
			"pass 1 of the retake failed: " + qaServerEndedWords},
		"no server starts": {func(r *retakeRig) {
			r.e.qaProbe = func(context.Context, string, string) (int, error) { return 200, nil }
		}, "port 3001 already answers"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSchemaRetakeRig(t)
			r.appendLog("fix1", "=> Booting Puma\n"+railsPending+"Exiting\n") // a boot before this retake's
			c.set(r)
			r.begun()
			if !r.tickUntil(6, func() bool { return len(r.retakeEvents(c.words)) > 0 }) {
				t.Fatalf("the retake's events %+v, want %q", r.eventsWith("fix.retake", "example/shop#7"), c.words)
			}
			for range 3 { // a reload that is due runs on the ticks after
				r.fixTick()
			}
			if rl := r.copies.reloads(); len(rl) != 0 {
				t.Fatalf("reloads %q, want none: the words were an earlier boot's", rl)
			}
		})
	}
}

// A port that another server answers is a boot that failed, as any other: it
// counts, so the pass ends after its boots and the next one waits, and the
// retake never tries again on every tick without an end.
func TestARetakeWhosePortIsTakenEndsItsPass(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.e.qaProbe = func(context.Context, string, string) (int, error) { return 200, nil }
	r.begun()
	if !r.tickUntil(8, func() bool { return len(r.retakeEvents("pass 1 of the retake failed: port 3001 already answers")) == 1 }) {
		t.Fatalf("the retake's events %+v, want its pass failed", r.eventsWith("fix.retake", "example/shop#7"))
	}
	if n := len(r.retakeEvents("the server's boot 1 failed (port 3001 already answers")); n != retakeBoots-1 || r.starts() != 0 {
		t.Errorf("%d boots failed before the pass did and %d servers started, want %d and none", n, r.starts(), retakeBoots-1)
	}
}

// A repository with no reset_db retakes as before: nothing reads its
// databases, a boot that meets pending migrations is a failed boot, and the
// passes go on.
func TestARetakeWithNoResetDBGoesOnAsBefore(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.shopRepo().ResetDB = nil
	r.copies.setGap("fix1", 3, "20261021113000")
	r.staleDatabases(true)
	w := r.begun()
	if !r.tickUntil(6, func() bool { return r.retake(w).Passes == 1 }) {
		t.Fatalf("the retake %+v, want its first pass failed", r.retake(w))
	}
	if rl := r.copies.reloads(); len(rl) != 0 || r.copies.reads() != 0 || r.starts() != 2 {
		t.Fatalf("reloads %q, %d reads, %d servers started: want no reload, no read and the pass's two boots", rl, r.copies.reads(), r.starts())
	}
	if rec := r.retake(w); rec.Step != retakeWalk || !rec.Next.After(r.clock.Now()) {
		t.Fatalf("the retake %+v, want its next pass due later", rec)
	}
}

// Your console in the fix copy holds the retake's reload: it is a wait said
// once, never a failed pass. Nothing of the walk is held meanwhile (no
// server, the QA lock free), the reload is tried again after the walk's
// waits, and runs once you left. Mutant: the hold failed the pass.
func TestYourConsoleInTheFixCopyHoldsTheRetakesReload(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.copies.setGap("fix1", 3, "20261021113000")
	hold := slots.ErrHold{Reason: slots.HoldForegroundProcess, Detail: "pane yours:w1:p2 runs bin/rails console"}
	r.copies.resetErrs = []error{hold, hold}
	w := r.begun()
	for try := range 2 {
		if !r.tickUntil(4, func() bool { return len(r.copies.reloads()) == try+1 && r.e.retakeSessionOf(w.ID) == nil }) {
			t.Fatalf("the retake %+v, reloads %q: want try %d held", r.retake(w), r.copies.reloads(), try+1)
		}
		if rec := r.retake(w); rec.Step != retakeWalk || rec.Passes != 0 || !rec.Next.After(r.clock.Now()) || r.starts() != 0 {
			t.Fatalf("the retake %+v, %d servers started: want it waiting, no pass failed, no server", rec, r.starts())
		}
		unlock, held, err := engine.AcquireLock(r.layout.FactoryQALock())
		if err != nil || held {
			t.Fatalf("the QA lock while your console holds the reload: held %v, %v", held, err)
		}
		unlock()
		r.fixTick() // before the wait is over: no try
		if n := len(r.copies.reloads()); n != try+1 {
			t.Fatalf("%d reloads within the wait, want %d", n, try+1)
		}
		r.clock.Add(retakeHoldWait)
	}
	if evs := r.eventsWith("fix.waits", "held: "+slots.HoldForegroundProcess+": pane yours:w1:p2 runs bin/rails console"); len(evs) != 1 {
		t.Fatalf("the hold's words %+v, want them once", evs)
	}
	if !r.doneBy(w, 8) {
		t.Fatalf("the retake %+v, want done once you left", r.retake(w))
	}
	if n := len(r.copies.reloads()); n != 3 {
		t.Fatalf("%d tries of the reload, want it run at the third", n)
	}
}

// After a hold the retake looks again: what you did in the copy meanwhile
// (its migrations run, rows of yours) is never wiped by a reload that was
// due before you came.
func TestAReloadYourConsoleHeldIsNoLongerDueOnceYouRanTheMigrations(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.copies.setGap("fix1", 3, "20261021113000")
	r.copies.resetErrs = []error{slots.ErrHold{Reason: slots.HoldForegroundProcess, Detail: "pane yours:w1:p2 runs bin/rails console"}}
	w := r.begun()
	if !r.tickUntil(4, func() bool { return !r.retake(w).Next.IsZero() }) {
		t.Fatalf("the retake %+v, want it held", r.retake(w))
	}
	r.copies.setGap("fix1", 0, "")
	r.clock.Add(retakeHoldWait)
	if !r.doneBy(w, 8) || len(r.copies.reloads()) != 1 {
		t.Fatalf("the retake %+v, tries of the reload %q; want the held one alone, and the retake done", r.retake(w), r.copies.reloads())
	}
}

// reloading runs the shop PR's retake until its reload is at work, which
// holds until the test closes resetBlock or the reload's context ends.
func (r *retakeRig) reloading() registry.PRWork {
	r.t.Helper()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.reviewedClean(w)
	r.copies.resetBlock = make(chan struct{})
	for range 6 { // a tick that starts the reload leaves it at work: no wait for the engine's work off the loop
		if r.e.retakeAtWork(w) {
			break
		}
		r.tick()
		if !r.e.retakeAtWork(w) {
			r.e.waitBackground()
		}
	}
	for start := time.Now(); len(r.copies.reloads()) == 0 && time.Since(start) < 10*time.Second; {
		time.Sleep(time.Millisecond)
	}
	r.tick()
	if n := len(r.copies.reloads()); n != 1 || r.starts() != 0 || !r.e.retakeAtWork(w) || !r.e.retakeHoldsCopy(w) {
		r.t.Fatalf("%d reloads, %d servers started: want the reload at work, the copy held for it and no server", n, r.starts())
	}
	return w
}

// A daemon stop while the reload runs ends the reset_db with the walk's
// session and keeps the reload due in the record, so the next start runs it
// again before the server, though the check finds nothing any more: a load
// cut short may have done the development database alone. Mutant: the
// record took the cut reload for done, or forgot it.
func TestADaemonStopDuringARetakesReloadRunsItAgainAtTheStart(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.copies.setGap("fix1", 3, "20261021113000")
	w := r.reloading()
	r.e.stopRetakes(context.WithoutCancel(r.ctx))
	if rec := r.retake(w); rec.Step != retakeWalk || rec.ResetDB != nil || rec.ResetDBDue != retakeGapWords || rec.Passes != 0 {
		t.Fatalf("the record after the stop %+v, want the walk kept with its reload due", rec)
	}
	unlock, held, err := engine.AcquireLock(r.layout.FactoryQALock())
	if err != nil || held {
		t.Fatalf("the QA lock after the stop: held %v, %v", held, err)
	}
	unlock()
	r.copies.mu.Lock()
	r.copies.gaps, r.copies.resetBlock = nil, nil
	r.copies.mu.Unlock()
	r.restart()
	r.seams()
	if !r.doneBy(w, 8) {
		t.Fatalf("the retake %+v after the start, want done", r.retake(w))
	}
	if n := len(r.copies.reloads()); n != 2 || r.starts() != 1 {
		t.Fatalf("%d reloads and %d servers started, want the cut reload run again, then the server", n, r.starts())
	}
}

// A drain that begins while the reload runs waits for no session once it
// ended: the QA lock and the heavy slot go, no server starts, and once the
// drain is lifted the server boots with no second reload. Mutant: the
// session stayed for its server, and `install --drain` waited for it
// without end.
func TestADrainDuringARetakesReloadLeavesNoSession(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.copies.setGap("fix1", 3, "20261021113000")
	w := r.reloading()
	r.e.drainerAlive = func(Drain) bool { return true }
	r.installDrain(4242)
	close(r.copies.resetBlock)
	r.fixTick()
	if rec := r.retake(w); r.e.retakeAtWork(w) || r.starts() != 0 || rec.ResetDB == nil || rec.ResetDBDue != "" {
		t.Fatalf("the retake %+v, %d servers started: want its reload recorded, no session and no server", rec, r.starts())
	}
	if err := LiftDrain(r.layout, r.e.heldDrain()); err != nil {
		t.Fatal(err)
	}
	if !r.doneBy(w, 8) {
		t.Fatalf("the retake %+v, want done after the drain", r.retake(w))
	}
	if n := len(r.copies.reloads()); n != 1 || r.starts() != 1 {
		t.Fatalf("%d reloads and %d servers started, want the one reload and one boot", n, r.starts())
	}
}

// A walk that a hold of launches stopped after its reload reads the copy
// again when it starts again: the release sweep may have let the copy go
// meanwhile, and another PR's fix may have loaded its own schema. Mutant:
// the reload before the wait counted, and the retake failed for good on
// databases it never reloaded.
func TestAWalkHeldAfterItsReloadReloadsAgainWhenItsCopyNeedsIt(t *testing.T) {
	r := newSchemaRetakeRig(t)
	stale := r.staleDatabases(false)
	r.rt.mu.Lock()
	r.rt.askFixErr = &runtime.WaitError{Who: "memory", What: "the machine's memory is short"}
	r.rt.mu.Unlock()
	w := r.begun()
	if !r.tickUntil(6, func() bool { return !r.retake(w).Next.IsZero() }) || len(r.copies.reloads()) != 1 {
		t.Fatalf("the retake %+v, reloads %q: want its walk held after the reload", r.retake(w), r.copies.reloads())
	}
	r.rt.mu.Lock()
	r.rt.askFixErr = nil
	r.rt.mu.Unlock()
	stale.Store(true) // another PR's fix loaded its own schema there
	r.clock.Add(retakeHoldWait)
	if !r.doneBy(w, 10) || len(r.copies.reloads()) != 2 {
		t.Fatalf("the retake %+v, reloads %q: want a second reload and the end", r.retake(w), r.copies.reloads())
	}
}

// A reset_db that fails fails the pass, naming it and its databases, with no
// server started; the next pass, after its wait, reads the databases again
// and reloads them.
func TestAResetDBThatFailsFailsTheRetakesPass(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.copies.setGap("fix1", 3, "20261021113000")
	r.copies.resetErrs = []error{errors.New("bin/rails db:schema:load in fix1: exit status 1")}
	w := r.begun()
	if !r.tickUntil(6, func() bool { return r.retake(w).Passes == 1 }) {
		t.Fatalf("the retake %+v, want its first pass failed", r.retake(w))
	}
	want := "pass 1 of the retake failed: reset_db of " + strings.Join(qaDBs, ", ") +
		" in fix1 failed before its server started: bin/rails db:schema:load in fix1: exit status 1; the next pass in 15 minutes"
	if evs := r.retakeEvents(want); len(evs) != 1 || r.starts() != 0 || r.released(w) != 1 {
		t.Fatalf("pass 1's words %+v, %d servers started, the copy released %d times; want %q, no server, the copy let go",
			r.eventsWith("fix.retake", "example/shop#7"), r.starts(), r.released(w), want)
	}
	if rec := r.retake(w); rec.ResetDB != nil || rec.ResetDBDue != "" {
		t.Fatalf("the retake %+v, want no reload of pass 1 left in it", rec)
	}
	r.clock.Add(15 * time.Minute)
	if !r.doneBy(w, 8) || len(r.copies.reloads()) != 2 {
		t.Fatalf("the retake %+v, reloads %q: want the second pass's reload and the end", r.retake(w), r.copies.reloads())
	}
}

// Each pass has one reload of its own, since its copy went back to the pool
// in between and other fixes may have used it, and so has the walk at a head
// the PR moved to, whose schema files are others. Within a pass the reload
// runs once, whatever the check says after it (a reset_db that exits 0 and
// loads nothing).
func TestARetakeReloadsOnceInEachPassAndAgainAtANewHead(t *testing.T) {
	r := newSchemaRetakeRig(t)
	r.copies.setGap("fix1", 3, "20261021113000")
	r.copies.onReset = func(c Copy) { r.copies.setGap(c.Name, 3, "20261021113000") } // it loaded nothing
	r.copies.endAtStart = 1000                                                       // each server ends for another cause
	w := r.begun()
	if !r.tickUntil(8, func() bool { return r.retake(w).Passes == 1 }) {
		t.Fatalf("the retake %+v, want its first pass failed", r.retake(w))
	}
	if n := len(r.copies.reloads()); n != 1 || r.starts() != 2 {
		t.Fatalf("%d reloads and %d servers started in pass 1, want one reload and two boots", n, r.starts())
	}
	if evs := r.retakeEvents("; reset_db loaded " + strings.Join(qaDBs, ", ") + " before its boot (log: "); len(evs) != 1 {
		t.Fatalf("pass 1's words %+v, want its reload named", r.retakeEvents("pass 1 of the retake failed"))
	}
	r.clock.Add(15 * time.Minute)
	if !r.tickUntil(8, func() bool { return r.retake(w).ResetDB != nil }) || r.retake(w).Passes != 1 || len(r.copies.reloads()) != 2 {
		t.Fatalf("the retake %+v, reloads %q: want pass 2 to reload too", r.retake(w), r.copies.reloads())
	}
	r.setPRHead(headC, nil) // while pass 2 runs, its reload done
	if !r.tickUntil(8, func() bool { rec := r.retake(w); return rec.Head == headC && rec.Passes == 1 }) || len(r.copies.reloads()) != 3 {
		t.Fatalf("the retake %+v, reloads %q: want the walk at the new head to reload once too", r.retake(w), r.copies.reloads())
	}
}
