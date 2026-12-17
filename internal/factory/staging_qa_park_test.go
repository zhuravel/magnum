package factory

import (
	"fmt"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
)

// The walk ends when the factory has read the verdict the walker writes
// last, a few seconds before its own turn ends: the park of its session met
// the turn (agents.ErrBusy: "run r-… is working"), was logged once and never
// tried again, so the last walk of a PR left its walker live and idle for
// days (2026-12-17: two walkers, for 2 and 6 days). Now the park is tried
// again at each tick until it works, and not after.
func TestAWalkersParkTheWalkEndedBeforeItsTurnIsTriedAgainUntilItWorks(t *testing.T) {
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
	run := r.toWalk("void")
	busy := fmt.Errorf("agents: park pr 11: run r-20261214T205640-85eb41 is working: %w", agents.ErrBusy)
	r.rt.mu.Lock()
	r.rt.endAskErr = busy
	r.rt.mu.Unlock()
	parks := len(r.rt.endAskCalls())

	r.verdictOf(run, []QARow{passRow}, "", voidPage)
	r.step() // the verdict is judged: the walk ends, its walker's turn still in flight
	if got := r.env("void"); got.State != StagingQAPassed {
		t.Fatalf("void: %s %q, want passed", got.State, got.Why)
	}
	if n := len(r.rt.endAskCalls()) - parks; n != 1 {
		t.Fatalf("%d parks at the walk's end, want 1", n)
	}

	for i := range 2 { // the turn goes on for two more ticks
		r.clock.Add(time.Minute)
		r.step()
		if n := len(r.rt.endAskCalls()) - parks; n != 2+i {
			t.Fatalf("%d parks after %d more ticks of a walker at work, want the park tried at each", n, i+1)
		}
	}

	r.rt.mu.Lock()
	r.rt.endAskErr = nil // its turn ended
	r.rt.mu.Unlock()
	r.clock.Add(time.Minute)
	r.step()
	worked := len(r.rt.endAskCalls())
	if worked-parks != 4 {
		t.Fatalf("%d parks once the turn ended, want the fourth to work", worked-parks)
	}

	for range 3 {
		r.clock.Add(time.Minute)
		r.step()
	}
	if got := len(r.rt.endAskCalls()); got != worked {
		t.Fatalf("%d parks after the park worked, want none more (%d)", got, worked)
	}
}

// You in the walker's pane (agents.ErrHumanActive) keeps the park owed the
// same way, and a park refused for another cause is given up: the walk's
// own end logged it, and the next walk or the idle park of the task's
// agents parks the walker.
func TestAWalkersParkYouRefusedIsTriedAgainAndAnotherFailureIsGivenUp(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		again bool
	}{
		"you are in its pane": {fmt.Errorf("park %s: you are in its pane: %w", config.FactoryStagingWalkerRole, agents.ErrHumanActive), true},
		"herdr refused":       {fmt.Errorf("agents: park pr 11: close workspace w1: herdr is gone"), false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newStagingQARig(t)
			r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
			run := r.toWalk("void")
			r.rt.mu.Lock()
			r.rt.endAskErr = tc.err
			r.rt.mu.Unlock()
			parks := len(r.rt.endAskCalls())
			r.verdictOf(run, []QARow{passRow}, "", voidPage)
			r.step()
			for range 2 {
				r.clock.Add(time.Minute)
				r.step()
			}
			want := parks + 1
			if tc.again {
				want = parks + 3
			}
			if got := len(r.rt.endAskCalls()); got != want {
				t.Fatalf("%d parks over three ticks after the walk, want %d", got-parks, want-parks)
			}
		})
	}
}

// A walk of the same PR begins while a park is owed: that walk parks the
// walker first and asks a fresh one, and no tick parks the fresh one.
func TestAnOwedWalkerParkIsLetGoWhenTheNextWalkBegins(t *testing.T) {
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
	run := r.toWalk("void")
	r.rt.mu.Lock()
	r.rt.endAskErr = fmt.Errorf("agents: park pr 11: run r-1 is working: %w", agents.ErrBusy)
	r.rt.mu.Unlock()
	r.verdictOf(run, []QARow{passRow}, "", voidPage)
	r.step() // passed: the park is owed

	r.rt.mu.Lock()
	r.rt.endAskErr = nil
	r.rt.mu.Unlock()
	r.clock.Add(time.Minute) // your word comes after the walk
	if _, err := r.e.retryTask(r.ctx, RetryPayload{TaskID: r.task.ID, Staging: "void"}); err != nil {
		t.Fatal(err)
	}
	r.toWalk("void") // the walk parks the old walker, then asks a fresh one
	parks, asks := len(r.rt.endAskCalls()), len(r.rt.askCalls())
	if asks != 2 {
		t.Fatalf("asks %d, want the second walk's", asks)
	}

	for range 3 { // its walker walks: nothing parks it
		r.clock.Add(time.Minute)
		r.tick()
	}
	if got := len(r.rt.endAskCalls()); got != parks {
		t.Fatalf("%d parks while the new walker walked, want none (%d before)", got, parks)
	}
}

// A park refused at the walk's end for the walker's turn that fails again
// for another cause (herdr cannot close its workspace) is given up, not
// tried at each tick for good: it is logged, and the idle park of the task's
// agents takes the walker after [factory] park_idle_after.
func TestAnOwedWalkerParkThatFailsForAnotherCauseIsGivenUp(t *testing.T) {
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
	run := r.toWalk("void")
	r.rt.mu.Lock()
	r.rt.endAskQueue = []error{
		fmt.Errorf("agents: park pr 11: run r-1 is working: %w", agents.ErrBusy),
		fmt.Errorf("agents: park pr 11: close workspace w1: herdr is gone"),
	}
	r.rt.mu.Unlock()
	parks := len(r.rt.endAskCalls())
	r.verdictOf(run, []QARow{passRow}, "", voidPage)
	r.step()
	for range 4 {
		r.clock.Add(time.Minute)
		r.step()
	}
	if got := len(r.rt.endAskCalls()) - parks; got != 2 {
		t.Fatalf("%d parks, want the walk's end and one tried again, then none", got)
	}
}

// A walk of the subject in flight (its walker is the walk's own, or about to
// be) never has an owed park made: the debt is let go.
func TestAnOwedWalkerParkIsNotMadeWhileAWalkOfItsSubjectIsInFlight(t *testing.T) {
	r := newStagingQARig(t)
	q := taskSubject(r.task, followRef)
	r.e.oweWalkerPark(q, fmt.Errorf("agents: park pr 11: run r-1 is working: %w", agents.ErrBusy))
	r.e.walkMu.Lock()
	r.e.walks[q.walkKey("bastion")] = &stagingWalk{key: q.walkKey("bastion"), task: r.task.ID, env: "bastion"}
	r.e.walkMu.Unlock()

	r.e.parkOwedWalkers(r.ctx)

	if got := r.rt.endAskCalls(); len(got) != 0 {
		t.Fatalf("parks %v of a walker a walk of its task is about to ask", got)
	}
	r.e.walkMu.Lock()
	delete(r.e.walks, q.walkKey("bastion"))
	r.e.walkMu.Unlock()
	r.e.parkOwedWalkers(r.ctx)
	if got := r.rt.endAskCalls(); len(got) != 0 {
		t.Fatalf("parks %v after the walk ended: the debt was let go, not kept", got)
	}
}

// The walkers stuck on 2026-12-17 were your own PRs' (a work's fix row, not a
// task's liaison row): the same park, EndAskFix, is tried again at each tick.
func TestYourOwnPRsWalkersParkTheWalkEndedBeforeItsTurnIsTriedAgainUntilItWorks(t *testing.T) {
	r := newOwnQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
	run := r.ownToWalk("void")
	parkCalls := func() int {
		r.rt.mu.Lock()
		defer r.rt.mu.Unlock()
		return len(r.rt.endAskFixes)
	}
	r.rt.mu.Lock()
	r.rt.endAskFixErr = fmt.Errorf("agents: park pr 45: run r-20261210T175927-8ceffe is working: %w", agents.ErrBusy)
	r.rt.mu.Unlock()
	parks := parkCalls()

	r.ownVerdict(run, passRow)
	r.step()
	if got := r.ownEnv("void"); got.State != StagingQAPassed {
		t.Fatalf("void: %s %q, want passed", got.State, got.Why)
	}
	for i := range 2 {
		r.clock.Add(time.Minute)
		r.step()
		if n := parkCalls() - parks; n != 2+i {
			t.Fatalf("%d parks after %d more ticks of a walker at work, want the park tried at each", n, i+1)
		}
	}

	r.rt.mu.Lock()
	r.rt.endAskFixErr = nil // its turn ended
	r.rt.mu.Unlock()
	r.clock.Add(time.Minute)
	r.step()
	worked := parkCalls()
	for range 3 {
		r.clock.Add(time.Minute)
		r.step()
	}
	if got := parkCalls(); got != worked || worked-parks != 4 {
		t.Fatalf("%d parks once the turn ended, %d after the park worked; want the fourth to work and none more", worked-parks, got-worked)
	}
}
