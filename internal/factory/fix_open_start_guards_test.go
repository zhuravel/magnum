package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// The guards of the look's start and of the others' fix that no port
// shows (fix_open_start.go, fix_others.go): each row fails on the mutant
// its comment names.

// A look whose fix lane would refuse the fix queues nothing, and its
// verdict waits with the refusal's words, asked again 5 minutes later: here
// the watch has no fixer to start. Mutant: lookQueue without
// fixWorkAskable.
func TestTheLookQueuesNoLoopTheFixLaneWouldRefuse(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.cfg.Factory.Roles = slices.DeleteFunc(slices.Clone(r.cfg.Factory.Roles), func(role config.Role) bool {
		return role.Name == config.FactoryFixerRole
	})
	r.fixTick()
	r.wantOpen(fixwork.OpenWaits, "no fixer role")
	r.wantNothingQueued()
	if l := r.ledger(); l.WaitAt.IsZero() || !strings.Contains(l.WaitWhy, "no fixer role") {
		t.Errorf("ledger's wait = %s %q, want the refusal kept for 5 minutes", l.WaitAt, l.WaitWhy)
	}
	// Only your move frees such a start, and the verdict says so at every
	// look: while the refusal stands, and when it is asked again.
	for _, after := range []time.Duration{0, time.Minute, 5 * time.Minute} {
		r.clock.Add(after)
		r.fixTick()
		r.wantOpen(fixwork.OpenWaits, "no fixer role")
		if b, err := os.ReadFile(r.e.openPath(r.w)); err != nil || !strings.Contains(string(b), `"no_fixer": true`) {
			t.Errorf("%s later the verdict does not say that no fixer can start: %s, %v", after, b, err)
		}
	}
}

// The look's start records what it carries (ask.json) before the queue
// moves: one whose record cannot be written queues nothing, and waits with
// why. Mutant: the write's error ignored.
func TestALookStartThatCannotBeRecordedQueuesNothing(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	if err := os.MkdirAll(filepath.Join(r.e.askPath(r.w), "x"), 0o700); err != nil { // a directory where the record goes
		t.Fatal(err)
	}
	r.fixTick()
	r.wantOpen(fixwork.OpenWaits, "the start could not be recorded before the queue")
	r.wantNothingQueued()
}

// The factory's pause holds the look's fix that waited in line when it
// began (its kind paused first), and lets it start once it ends: the pause
// holds autofix's starts, never yours. Mutant: launchHold letting every
// first cycle through the pause.
func TestThePauseHoldsTheLooksQueuedFix(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	r.fixTick()
	if w := r.work(r.w.ID); w.Phase != registry.PRWorkQueued {
		t.Fatalf("the look's fix is %s, want queued behind the fixer's pause", w.Phase)
	}
	r.pause(time.Time{}, "")
	r.rt.setPaused("claude", nil)
	r.fixTick()
	if n := r.fixersOf(shopPR); n != 0 || r.copies.fixClaims() != 0 {
		t.Fatalf("%d fixers, %d claims under the factory's pause, want none: it holds autofix's start", n, r.copies.fixClaims())
	}
	if w := r.work(r.w.ID); w.Phase != registry.PRWorkQueued || len(r.events(0, "fix.dropped")) != 0 {
		t.Fatalf("under the pause the look's fix is %s (dropped %+v), want it held in line", w.Phase, r.events(0, "fix.dropped"))
	}
	if err := RemovePause(r.layout); err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	r.wantAutofixLoop()
}

// A loop the look started counts once toward autofix_max_loops, at its
// first turn: its next cycle's turn adds no start. Mutant: a start counted
// at every turn of the look's loop.
func TestALaterCycleOfTheLooksLoopAddsNoStart(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	l := r.loop(w.ID)
	l.Look = true // the look's loop, whose first turn counted
	if err := r.e.writeLoop(r.work(w.ID), l); err != nil {
		t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.Ledger(fixwork.Ledger{Since: l.StartedAt, Starts: []time.Time{l.StartedAt}})
	}); err != nil {
		t.Fatal(err)
	}
	r.toNextCycle(w, 1, headB)
	if turn, ok, err := r.e.readTurn(r.work(w.ID)); err != nil || !ok || turn.Cycle != 2 || turn.Run == "" {
		t.Fatalf("cycle 2's turn = %+v (%v, %v), want it out", turn, ok, err)
	}
	if got := r.work(w.ID).Ledger.Starts; len(got) != 1 {
		t.Errorf("starts = %v after cycle 2's turn, want the loop's one", got)
	}
}

// A fix whose whole work is the other reviewers' items (magnum's review
// found nothing) reads them again at its turn's prompt: answered by then,
// the fixer would have nothing to do, so it gets no prompt, and the loop
// fails saying so. Mutant: the turn's othersAlone check dropped.
func TestAnOthersFixWhoseItemsWereAnsweredBeforeItsTurnGetsNoPrompt(t *testing.T) {
	r := cleanShop(t)
	th := r.colleaguesMinor()
	r.threads.set(7, th)
	r.copies.mu.Lock()
	block := make(chan struct{})
	r.copies.fix.block = block // the claim waits while the colleague's thread gets its answer
	r.copies.mu.Unlock()
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	r.tick()
	r.threads.set(7, answered(th))
	close(block)
	r.fixTick()
	r.rt.mu.Lock()
	turns := len(r.rt.fixer.turns)
	r.rt.mu.Unlock()
	if turns != 0 {
		t.Errorf("%d fixer turns went out with nothing to answer", turns)
	}
	if evs := r.eventsWith("fix.failed", "nothing to fix: the review on aaaaaaa found nothing"); len(evs) != 1 {
		t.Errorf("fix.failed %+v, want why", r.events(0, "fix.failed"))
	}
}

// The factory's look brings the merge line's proof: an idle PR's verdict
// holds the count, and one whose last activity is newer than its verdict
// gets the verdict written again, although it says the same.
func TestTheLookCountsAgainAfterAnActivity(t *testing.T) {
	r := newLookRig(t)
	r.look()
	first := r.wantOpen(fixwork.OpenIdle, "nothing open")
	if first.Counted == nil || *first.Counted != (fixwork.OpenCount{}) {
		t.Fatalf("an idle look counted %+v, want nothing open", first.Counted)
	}
	r.clock.Add(time.Minute)
	at := r.clock.Now()
	r.edit(shopPR, func(l *FixLook) { l.PR.ActivityAt = new(at) })
	r.clock.Add(10 * time.Minute) // past the settle, before the look reads GitHub again by itself
	r.look()
	if v := r.wantOpen(fixwork.OpenIdle, "nothing open"); v.At.Before(at) || v.Counted == nil {
		t.Errorf("after an activity at %s the verdict is of %s, counted %+v", at, v.At, v.Counted)
	}
}

// A thread of someone outside the repository (a deleted account, a former
// member) is no item of a fixer's, and the factory's count still says it.
func TestTheLookCountsWhatOutsidersWrote(t *testing.T) {
	r := newLookRig(t)
	th := r.colleagueThread(4322458360)
	for i := range th.Comments {
		th.Comments[i].AuthorLogin, th.Comments[i].AuthorType, th.Comments[i].AuthorAssociation = "", "", "NONE"
	}
	r.threads.set(7, th)
	r.look()
	v, _ := r.verdictOf(shopPR)
	if b, err := json.Marshal(v.Counted); err != nil || v.Verdict != fixwork.OpenIdle || !strings.Contains(string(b), `"outside":1`) {
		t.Errorf("%s, counted %s (%v), want idle with the outsider's comment", v.Verdict, b, err)
	}
}
