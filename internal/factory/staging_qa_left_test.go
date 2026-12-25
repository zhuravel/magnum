package factory

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
)

// nextDaemon is a daemon after one that died without its stop.
func (r *stagingQARig) nextDaemon() {
	r.t.Helper()
	r.restart()
	r.e.signInRun, r.e.stagingQAFix = r.signInRun, r.hand
}

// taskDone moves the rig's task to done, as a tick does before its staging
// pass once the PR merged.
func (r *stagingQARig) taskDone() {
	r.t.Helper()
	if err := r.reg.TransitionTask(r.ctx, r.task.ID, []string{registry.TaskPublished}, registry.TaskDone, nil); err != nil {
		r.t.Fatal(err)
	}
}

// logLines are the lines of the daemon's log at level that contain text.
func (r *stagingQARig) logLines(level, text string) (out []string) {
	for line := range strings.SplitSeq(r.log.String(), "\n") {
		if strings.Contains(line, "level="+level) && strings.Contains(line, text) {
			out = append(out, line)
		}
	}
	return out
}

// checkLeft fails the test unless rec is a record whose one run a crash cut,
// with browser stopped.
func (r *stagingQARig) checkLeft(rec stagingQAEnv, browser string) {
	r.t.Helper()
	if len(rec.Runs) != 1 || rec.Runs[0].Ended.IsZero() || rec.Runs[0].Outcome != walkInterrupted || rec.Runs[0].Cut != qaCutCrash ||
		rec.State != StagingQAWaiting {
		r.t.Fatalf("the left walk's record: %+v, want its run interrupted by %s", rec, qaCutCrash)
	}
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	if !slices.Contains(r.copies.stoppedBrowsers, browser) {
		r.t.Fatalf("browsers stopped %v, want the left walk's %s", r.copies.stoppedBrowsers, browser)
	}
}

// A daemon's tick moves the task to done and the daemon dies before its
// staging pass. The next one steps published tasks alone and has no walk in
// memory, so nobody cut that walk: its record stayed walking, its walker's
// run stayed in flight, and that run refused the park at each pass for good.
// The pass that finds the walker live ends its turn with no key (nobody knows
// who typed in the pane while no daemon ran), closes the record and stops the
// browser, as a crash's cut does; the next pass parks it.
func TestAWalkerOfATaskThatLeftBeforeTheNewDaemonIsEndedAndParked(t *testing.T) {
	t.Run("its turn still runs", func(t *testing.T) {
		r := newStagingQARig(t)
		r.toWalk("void")
		r.taskDone()
		r.rt.setEndAskErr(errWalkerBusy)
		r.nextDaemon()
		r.step()

		walker := liveAskKey(r.task.ID, 0, config.FactoryStagingWalkerRole)
		if got := r.rt.stopAskCalls(); !slices.Equal(got, []string{walker}) {
			t.Fatalf("stops %v, want the walker's turn ended once with no key (%q)", got, walker)
		}
		r.checkLeft(r.env("void"), fmt.Sprintf("staging-%d-void", r.task.ID))
		if why := r.env("void").Runs[0].Why; !strings.Contains(why, "the task is done") {
			t.Fatalf("the run's why %q, want it to name the task's state", why)
		}
		if live := r.liveWalkers(); len(live) != 1 {
			t.Fatalf("live walkers %+v, want the walker left to the next pass", live)
		}
		r.rt.setEndAskErr(nil) // its run is abandoned, its agent at rest
		r.clock.Add(time.Minute)
		r.step()
		if live := r.liveWalkers(); len(live) != 0 {
			t.Fatalf("live walkers %+v after the next pass, want the walker parked", live)
		}
		if w := r.logLines("WARN", "walker"); len(w) != 0 {
			t.Fatalf("the end of a left walker warned: %q", w)
		}
	})
	t.Run("its turn ended while no daemon ran", func(t *testing.T) {
		r := newStagingQARig(t)
		r.toWalk("void")
		r.taskDone()
		r.nextDaemon()
		r.step() // the park works at once; the record is closed all the same
		if live := r.liveWalkers(); len(live) != 0 {
			t.Fatalf("live walkers %+v, want the walker at rest parked", live)
		}
		r.checkLeft(r.env("void"), fmt.Sprintf("staging-%d-void", r.task.ID))
	})
	t.Run("your own PR left the list", func(t *testing.T) {
		r := newOwnQARig(t)
		r.ownToWalk("void")
		list := func(err error) {
			r.magnum.mu.Lock()
			defer r.magnum.mu.Unlock()
			r.magnum.own, r.magnum.ownErr = nil, err
		}
		list(errors.New("magnum's registry is locked"))
		r.rt.setEndAskErr(errWalkerBusy)
		r.nextDaemon()
		r.step()
		if got := r.rt.stopAskCalls(); len(got) != 0 {
			t.Fatalf("stops %v while your PRs cannot be listed, want none: nobody knows that the PR left", got)
		}
		list(nil)
		r.step()
		w, err := r.reg.PRWorkOf(r.ctx, ownRef.Repo, ownRef.Number)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := r.rt.stopAskCalls(), liveAskKey(0, w.ID, config.FactoryStagingWalkerRole); !slices.Equal(got, []string{want}) {
			t.Fatalf("stops %v, want the turn of your PR's walker ended once with no key (%q)", got, want)
		}
		r.checkLeft(r.ownEnv("void"), "staging-"+(&qaSubject{pr: ownRef}).name()+"-void")
	})
}

// A walker still at work after its walk ended with a verdict is left to end
// its turn by itself while its task is published or its PR is on your list:
// only one whose subject left has its turn ended.
func TestAWalkerWhoseSubjectIsStillThereKeepsItsTurn(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	r.rt.setEndAskErr(errWalkerBusy)
	r.verdictOf(run, []QARow{failRow}, "", voidPage)
	for range 3 {
		r.step()
		r.clock.Add(time.Minute)
	}
	if got := r.rt.stopAskCalls(); len(got) != 0 {
		t.Fatalf("stops %v of a published task's walker, want none", got)
	}
	r.taskDone() // now it left: the run is ended, and the closed record stays as it was
	r.step()
	if got := r.rt.stopAskCalls(); !slices.Equal(got, []string{liveAskKey(r.task.ID, 0, config.FactoryStagingWalkerRole)}) {
		t.Fatalf("stops %v once the task left, want its walker's turn ended with no key", got)
	}
	if got := r.env("void").Runs; len(got) != 1 || got[0].Outcome != walkBugs {
		t.Fatalf("runs %+v, want the judged run as it was", got)
	}
}

// staysAtWork and restsAgain are the two lines of a walker left at work.
const (
	staysAtWork = "a walker no walk needs stays at work"
	restsAgain  = "a walker that stayed at work"
)

// A walker cut with no key that hangs (on a dialog, say) refuses its park as
// at work at each pass, and nothing said so, for ever. Past its role's
// timeout it is one warning that names the role and the task, not one per
// pass, and one line more once it no longer is at work.
func TestAWalkerThatStaysAtWorkPastItsTimeoutIsSaidOnce(t *testing.T) {
	timeout := func(r *stagingQARig) time.Duration {
		role, ok := r.cfg.FactoryRole(config.FactoryStagingWalkerRole)
		if !ok || role.Timeout.Duration <= 0 {
			t.Fatalf("the walker role's timeout: %+v", role)
		}
		return role.Timeout.Duration
	}
	t.Run("a task that left", func(t *testing.T) {
		r := newStagingQARig(t)
		r.toWalk("void")
		r.taskDone()
		r.rt.setEndAskErr(errWalkerBusy)
		r.nextDaemon()
		r.step()
		r.clock.Add(timeout(r) - time.Minute)
		r.step()
		if got := r.logLines("WARN", staysAtWork); len(got) != 0 {
			t.Fatalf("warned before the role's timeout: %q", got)
		}
		for range 4 {
			r.clock.Add(time.Minute)
			r.step()
		}
		got := r.logLines("WARN", staysAtWork)
		if len(got) != 1 || !strings.Contains(got[0], "role="+config.FactoryStagingWalkerRole) ||
			!strings.Contains(got[0], fmt.Sprintf("task=%d", r.task.ID)) || !strings.Contains(got[0], "pr="+prLabel(followRef)) {
			t.Fatalf("warnings %q, want one that names the role, the task and its PR", got)
		}
		r.rt.setEndAskErr(errWalkerYours) // you look at it: neither at rest nor news
		r.clock.Add(time.Minute)
		r.step()
		if got := r.logLines("INFO", restsAgain); len(got) != 0 {
			t.Fatalf("its end is said while you are in its pane: %q", got)
		}
		r.rt.setEndAskErr(nil)
		for range 3 {
			r.clock.Add(time.Minute)
			r.step()
		}
		if got := r.logLines("INFO", restsAgain); len(got) != 1 {
			t.Fatalf("its end is said %d times, want once: %q", len(got), got)
		}
	})
	// The walks that begin beside it are held for it, one after another: they
	// are not its end, and the walker the walk asks at last is a fresh one.
	t.Run("beside walks that wait for it", func(t *testing.T) {
		r := newStagingQARig(t)
		r.toWalk("void")
		r.rt.setEndAskErr(errWalkerBusy)
		r.nextDaemon()
		for range int(timeout(r)/time.Minute) + 10 {
			r.step()
			r.clock.Add(time.Minute)
		}
		if got := r.logLines("WARN", staysAtWork); len(got) != 1 {
			t.Fatalf("%d warnings beside the held walks, want one: %q", len(got), got)
		}
		r.rt.setEndAskErr(nil)
		r.step()
		if got := r.logLines("INFO", restsAgain); len(got) != 1 {
			t.Fatalf("its end is said %d times, want once: %q", len(got), got)
		}
	})
	t.Run("your own PR", func(t *testing.T) {
		r := newOwnQARig(t)
		run := r.ownToWalk("void")
		r.rt.setEndAskErr(errWalkerBusy)
		r.ownVerdict(run, passRow)
		r.step()
		r.step()
		for range 3 {
			r.clock.Add(timeout(r.stagingQARig))
			r.step()
		}
		if got := r.logLines("WARN", staysAtWork); len(got) != 1 || !strings.Contains(got[0], "pr="+prLabel(ownRef)) {
			t.Fatalf("warnings %q, want one that names your PR", got)
		}
	})
}

// The cut's line said "you are in the walker's pane" of a pane server that
// did not answer.
func TestACutWhileThePaneServerIsSilentNamesThePaneServer(t *testing.T) {
	r := newStagingQARig(t)
	r.toWalk("void")
	r.rt.mu.Lock()
	r.rt.stopAskErr = fmt.Errorf("end the turn of %s: %w", config.FactoryStagingWalkerRole, runtime.ErrPanesUnread)
	r.rt.mu.Unlock()
	r.e.stopStagingWalks(r.ctx)
	if got := r.logLines("INFO", "the pane server did not answer: the cut sends the walker no key, and its park is owed"); len(got) != 1 {
		t.Fatalf("the cut's line is said %d times, want once:\n%s", len(got), r.log.String())
	}
	if strings.Contains(r.log.String(), "you are in the walker's pane") || len(r.logLines("WARN", "walker")) != 0 {
		t.Fatalf("a silent pane server is said to be you, or warned:\n%s", r.log.String())
	}
}
