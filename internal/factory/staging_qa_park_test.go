package factory

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/store"
)

// liveAskKey names an asked role's session as the fake runtime keeps it: a
// task's "<task id>/<role>", a PR work's "fix:<work id>/<role>".
func liveAskKey(task, work int64, role string) string {
	if task == 0 {
		return fmt.Sprintf("fix:%d/%s", work, role)
	}
	return fmt.Sprintf("%d/%s", task, role)
}

// askLive notes, with f.mu held, the session an ask that answered err left
// live under key (one that failed started none).
func (f *fakeRuntime) askLive(key string, err error) {
	if err == nil && !slices.Contains(f.liveAsks, key) {
		f.liveAsks = append(f.liveAsks, key)
	}
}

// askParked is a park's answer err of the session under key, with f.mu held:
// a park that worked leaves no live session.
func (f *fakeRuntime) askParked(key string, err error) error {
	if err == nil {
		f.liveAsks = slices.DeleteFunc(f.liveAsks, func(k string) bool { return k == key })
	}
	return err
}

// StopAsk records the stop in stopAsks and then parks as EndAsk does (its
// call counted and its answer given there, so a test of the parks sees a
// stop's park too).
func (f *fakeRuntime) StopAsk(ctx context.Context, t registry.Task, role string) error {
	f.mu.Lock()
	f.stopAsks = append(f.stopAsks, liveAskKey(t.ID, 0, role))
	f.mu.Unlock()
	return f.EndAsk(ctx, t, role)
}

// StopAskFix is StopAsk for a PR work's fix row: recorded, then EndAskFix.
func (f *fakeRuntime) StopAskFix(ctx context.Context, w registry.PRWork, role string) error {
	f.mu.Lock()
	f.stopAsks = append(f.stopAsks, liveAskKey(0, w.ID, role))
	f.mu.Unlock()
	return f.EndAskFix(ctx, w, role)
}

// LiveAsks are the live sessions of role the asks left (liveAsks), as the
// agents store lists them: whatever daemon asked them.
func (f *fakeRuntime) LiveAsks(_ context.Context, role string) ([]runtime.LiveAsk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []runtime.LiveAsk
	for _, key := range f.liveAsks {
		owner, r, _ := strings.Cut(key, "/")
		if r != role {
			continue
		}
		work, fix := strings.CutPrefix(owner, "fix:")
		id, _ := strconv.ParseInt(work, 10, 64)
		if fix {
			out = append(out, runtime.LiveAsk{Work: id})
		} else {
			out = append(out, runtime.LiveAsk{Task: id})
		}
	}
	return out, nil
}

// stopAskCalls are the StopAsk and StopAskFix calls so far (liveAskKey).
func (f *fakeRuntime) stopAskCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.stopAsks)
}

// setEndAskErr makes EndAsk and EndAskFix (and the stops, which park through
// them) answer err; nil parks.
func (f *fakeRuntime) setEndAskErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endAskErr, f.endAskFixErr = err, err
}

// errWalkerBusy and errWalkerYours are the two refusals of a walker's park that
// leave it owed: its own turn still in flight, and you in its pane.
var (
	errWalkerBusy  = fmt.Errorf("agents: park pr 11: run r-20261214T205640-85eb41 is working: %w", agents.ErrBusy)
	errWalkerYours = fmt.Errorf("park %s of PR-12360: you are in its pane: %w", config.FactoryStagingWalkerRole, agents.ErrHumanActive)
)

// The walker writes its verdict seconds before its turn ends, so the park at
// the walk's end is refused each time for the turn still in flight, and the
// next tick makes it: the log called that a warning (16 lines by 2026-12-24).
// A park that is owed (the turn runs, or you are in the pane) is said once, as
// info; any other failure of the park is still a warning.
func TestAWalkersOwedParkIsNoWarning(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		info string // the info line of an owed park, "" for a warning
	}{
		"its turn still runs": {errWalkerBusy, "staging QA: the walker's turn still runs: its park is owed"},
		"you are in its pane": {errWalkerYours, "staging QA: you are in the walker's pane: its park is owed"},
		"herdr refused":       {fmt.Errorf("agents: park pr 11: close workspace w1: herdr is gone"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newStagingQARig(t)
			r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
			run := r.toWalk("void")
			r.rt.setEndAskErr(tc.err)
			r.verdictOf(run, []QARow{passRow}, "", voidPage)
			r.step()
			for range 2 { // the park is tried again, and refused again
				r.clock.Add(time.Minute)
				r.step()
			}
			var warns, infos int
			for line := range strings.SplitSeq(r.log.String(), "\n") {
				switch {
				case strings.Contains(line, "level=WARN") && strings.Contains(line, "walker"):
					warns++
				case tc.info != "" && strings.Contains(line, "level=INFO") && strings.Contains(line, `msg="`+tc.info+`"`):
					infos++
				}
			}
			if tc.info == "" {
				if warns != 1 || !strings.Contains(r.log.String(), `level=WARN msg="staging QA: park the walker"`) {
					t.Fatalf("%d warnings of a park herdr refused, want the one of the walk's end:\n%s", warns, r.log.String())
				}
				return
			}
			if warns != 0 || infos != 1 {
				t.Fatalf("an owed park: %d warnings and %d info lines %q, want no warning and the info line once:\n%s",
					warns, infos, tc.info, r.log.String())
			}
		})
	}
}

// A walk that is cut (its PR merged during run 3, the daemon stopped or was
// gone) left its walker at work until the turn ended by itself: the park met
// the turn, and nothing ended it. A cut walk's walker is stopped: an
// interrupt, then the park (Runtime.StopAsk, StopAskFix). A walk its verdict
// ended is parked as before: its walker's turn ends by itself in seconds.
func TestACutWalkInterruptsItsWalkerBeforeThePark(t *testing.T) {
	walker := func(r *stagingQARig) string { return liveAskKey(r.task.ID, 0, config.FactoryStagingWalkerRole) }
	for name, cut := range map[string]func(r *stagingQARig){
		"its PR merged": func(r *stagingQARig) {
			r.prIs(store.GHMerged, r.clock.Now())
			r.step()
		},
		"the daemon stops": func(r *stagingQARig) { r.e.stopStagingWalks(r.ctx) },
		"the daemon was gone": func(r *stagingQARig) {
			r.restart()
			r.e.signInRun, r.e.stagingQAFix = r.signInRun, r.hand
			r.step()
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newStagingQARig(t)
			r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
			r.toWalk("void")
			cut(r)
			if got := r.env("void"); len(got.Runs) == 0 || got.Runs[0].Outcome != walkInterrupted || got.Runs[0].Cut == "" {
				t.Fatalf("void: %+v, want its run cut", got)
			}
			if got := r.rt.stopAskCalls(); !slices.Equal(got, []string{walker(r)}) {
				t.Fatalf("stops %v, want the cut walk's walker stopped once", got)
			}
		})
	}
	t.Run("your own PR left the list", func(t *testing.T) {
		r := newOwnQARig(t)
		r.ownToWalk("void")
		r.magnum.mu.Lock()
		r.magnum.own = nil
		r.magnum.mu.Unlock()
		r.step()
		got := r.rt.stopAskCalls()
		if len(got) != 1 || !strings.HasPrefix(got[0], "fix:") || !strings.HasSuffix(got[0], "/"+config.FactoryStagingWalkerRole) {
			t.Fatalf("stops %v, want the walker on your PR's fix row stopped once", got)
		}
	})
	t.Run("a verdict ends it", func(t *testing.T) {
		r := newStagingQARig(t)
		r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
		run := r.toWalk("void")
		parks := len(r.rt.endAskCalls())
		r.verdictOf(run, []QARow{passRow}, "", voidPage)
		r.step()
		if got := r.rt.stopAskCalls(); len(got) != 0 {
			t.Fatalf("stops %v of a walker whose walk its verdict ended, want the park alone", got)
		}
		if n := len(r.rt.endAskCalls()) - parks; n != 1 {
			t.Fatalf("%d parks at the walk's end, want 1", n)
		}
	})
	// You in the walker's pane refuse the stop as you refuse a park (the
	// runtime sends no key there: TestACutWalkLeavesAPaneYouTypeInAlone): the
	// park is owed, and the ticks after make it without an interrupt.
	t.Run("you are in its pane", func(t *testing.T) {
		r := newStagingQARig(t)
		r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
		r.toWalk("void")
		r.rt.setEndAskErr(errWalkerYours)
		parks := len(r.rt.endAskCalls())
		r.prIs(store.GHMerged, r.clock.Now())
		r.step()
		r.clock.Add(time.Minute)
		r.step()
		r.rt.setEndAskErr(nil) // you left
		r.clock.Add(time.Minute)
		r.step()
		r.clock.Add(time.Minute)
		r.step()
		if got := r.rt.stopAskCalls(); len(got) != 1 {
			t.Fatalf("stops %v, want the cut's one: a park owed is never an interrupt", got)
		}
		if n := len(r.rt.endAskCalls()) - parks; n != 3 {
			t.Fatalf("%d parks, want the cut's, one refused and the one that worked", n)
		}
		if strings.Contains(r.log.String(), "level=WARN msg=\"staging QA: park the walker\"") {
			t.Fatalf("a stop you refused is a warning:\n%s", r.log.String())
		}
	})
}

// The owed park lived in the daemon's memory, so a restart dropped it: the
// walker a walk left at work stayed live for good (the two of 2026-12-17 did,
// for 2 and 6 days). The live walkers are read from the agents registry at
// each staging pass, the first tick's too: one with no walk in flight is
// parked, whichever daemon asked it.
func TestALiveWalkerWithNoWalkIsParkedAfterARestart(t *testing.T) {
	t.Run("a task's", func(t *testing.T) {
		r := newStagingQARig(t)
		r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
		run := r.toWalk("void")
		r.rt.setEndAskErr(errWalkerBusy)
		r.verdictOf(run, []QARow{passRow}, "", voidPage)
		r.step() // passed: its walker's turn still in flight, the park owed
		parks := len(r.rt.endAskCalls())

		r.restart()
		r.e.signInRun, r.e.stagingQAFix = r.signInRun, r.hand
		r.rt.setEndAskErr(nil) // the turn ended while the daemon was down
		r.step()
		if n := len(r.rt.endAskCalls()) - parks; n != 1 {
			t.Fatalf("%d parks at the new daemon's first tick, want the walker the old one left parked", n)
		}
		for range 3 {
			r.clock.Add(time.Minute)
			r.step()
		}
		if n := len(r.rt.endAskCalls()) - parks; n != 1 {
			t.Fatalf("%d parks after the park worked, want none more", n)
		}
	})
	t.Run("your own PR's", func(t *testing.T) {
		r := newOwnQARig(t)
		r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
		run := r.ownToWalk("void")
		parkCalls := func() int {
			r.rt.mu.Lock()
			defer r.rt.mu.Unlock()
			return len(r.rt.endAskFixes)
		}
		r.rt.setEndAskErr(errWalkerBusy)
		r.ownVerdict(run, passRow)
		r.step()
		parks := parkCalls()

		r.restart()
		r.e.signInRun = r.signInRun
		r.rt.setEndAskErr(nil)
		r.step()
		if n := parkCalls() - parks; n != 1 {
			t.Fatalf("%d parks at the new daemon's first tick, want the walker of your PR the old one left parked", n)
		}
	})
}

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
	r.rt.setEndAskErr(errWalkerBusy)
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
// same way. A park refused for another cause is logged by the walk's own end
// and left for walkerParkRetry, not tried at each tick: then the pass tries
// it again, as the walker is still live in the agents registry.
func TestAWalkersParkYouRefusedIsTriedAgainAndAnotherFailureWaits(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		again bool
	}{
		"you are in its pane": {errWalkerYours, true},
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
			if tc.again {
				return
			}
			r.clock.Add(walkerParkRetry)
			r.step()
			if got := len(r.rt.endAskCalls()); got != want+1 {
				t.Fatalf("%d parks once %s passed, want the park tried again (%d)", got-parks, walkerParkRetry, want+1-parks)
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

// A park refused at the walk's end for the walker's turn that then fails for
// another cause (herdr cannot close its workspace) is not tried at each tick
// for good: it is left for walkerParkRetry each time, and logged once while
// the cause stays the same; once the cause is gone, the pass parks the walker.
func TestAnOwedWalkerParkThatFailsForAnotherCauseWaits(t *testing.T) {
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
	run := r.toWalk("void")
	r.rt.mu.Lock()
	r.rt.endAskQueue = []error{errWalkerBusy}
	r.rt.endAskErr = fmt.Errorf("agents: park pr 11: close workspace w1: herdr is gone")
	r.rt.mu.Unlock()
	parks := len(r.rt.endAskCalls())
	r.verdictOf(run, []QARow{passRow}, "", voidPage)
	r.step()
	for range 4 {
		r.clock.Add(time.Minute)
		r.step()
	}
	if got := len(r.rt.endAskCalls()) - parks; got != 2 {
		t.Fatalf("%d parks, want the walk's end and one tried again, then none for %s", got, walkerParkRetry)
	}
	for range 2 {
		r.clock.Add(walkerParkRetry)
		r.step()
	}
	if got := len(r.rt.endAskCalls()) - parks; got != 4 {
		t.Fatalf("%d parks over two more waits of %s, want one tried at each (4)", got, walkerParkRetry)
	}
	if n := strings.Count(r.log.String(), `level=WARN msg="staging QA: park a live walker no walk needs"`); n != 1 {
		t.Fatalf("the failed park is logged %d times, want once while its cause stays the same:\n%s", n, r.log.String())
	}
	r.rt.setEndAskErr(nil) // herdr is back
	for range 3 {
		r.clock.Add(walkerParkRetry)
		r.step()
	}
	if got := len(r.rt.endAskCalls()) - parks; got != 5 {
		t.Fatalf("%d parks once the park works, want the fifth to park the walker and none more", got)
	}
}

// A walk of the subject in flight (its walker is the walk's own, or about to
// be) never has its live walker parked by the pass: the walk parks it. Once
// no walk of the subject is in flight, the pass parks the walker still live.
func TestALiveWalkerIsNotParkedWhileAWalkOfItsSubjectIsInFlight(t *testing.T) {
	r := newStagingQARig(t)
	q := taskSubject(r.task, followRef)
	r.rt.mu.Lock()
	r.rt.askLive(liveAskKey(r.task.ID, 0, config.FactoryStagingWalkerRole), nil)
	r.rt.askLive(liveAskKey(r.task.ID, 0, config.FactoryAnswererRole), nil) // another asked role's session is none of the walks'
	r.rt.mu.Unlock()
	r.e.walkMu.Lock()
	r.e.walks[q.walkKey("bastion")] = &stagingWalk{key: q.walkKey("bastion"), task: r.task.ID, env: "bastion"}
	r.e.walkMu.Unlock()

	r.e.parkLeftWalkers(r.ctx)

	if got := r.rt.endAskCalls(); len(got) != 0 {
		t.Fatalf("parks %v of a walker a walk of its task is about to ask", got)
	}
	r.e.walkMu.Lock()
	delete(r.e.walks, q.walkKey("bastion"))
	r.e.walkMu.Unlock()
	r.e.parkLeftWalkers(r.ctx)
	r.e.parkLeftWalkers(r.ctx)
	if got := r.rt.endAskCalls(); !slices.Equal(got, []string{liveAskKey(r.task.ID, 0, config.FactoryStagingWalkerRole)}) {
		t.Fatalf("parks %v once no walk of the task is in flight, want its walker parked once and no other role", got)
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
