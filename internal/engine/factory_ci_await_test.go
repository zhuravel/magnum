package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// fakeFactoryCI is the factory's registry as magnum's poll reads its CI
// records of a PR (Deps.FactoryCIOf): recs for PR #2, err failing every
// read; reads counts them.
type fakeFactoryCI struct {
	mu    sync.Mutex
	recs  factoryread.CIRecords
	err   error
	reads int
}

func (f *fakeFactoryCI) read(_ context.Context, repo string, number int) (factoryread.CIRecords, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.err != nil {
		return factoryread.CIRecords{}, f.err
	}
	if repo != "talkable/talkable" || number != 2 {
		return factoryread.CIRecords{}, nil
	}
	return f.recs, nil
}

func (f *fakeFactoryCI) set(recs factoryread.CIRecords, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recs, f.err = recs, err
}

func (f *fakeFactoryCI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// factoryCIHarness is rerunHarness (GitHub requires build, which did not
// run at PR #2's head), with [[repo]] ci_dispatch = dispatch ("" leaves it
// unset), the factory's CI records read through fake, and PR #2 the
// factory's (its owner row) when owned.
func factoryCIHarness(t *testing.T, dispatch string, fake *fakeFactoryCI, owned bool) *harness {
	t.Helper()
	h := rerunHarnessWith(t, nil, func(h *harness) {
		if dispatch != "" {
			h.cfg.Repos = append(h.cfg.Repos, config.Repo{Repo: "talkable/talkable", CIDispatch: dispatch})
		}
		h.d.FactoryCIOf = fake.read
	})
	if owned {
		factoryOwns(h)
	}
	return h
}

// P3-7 of T4b's review: magnum's poll reads a PR's checks on every poll,
// whatever the rollup says, while magnum's own start of the CI workflow or
// re-run waits for its run (awaitCIRuns). For a PR the factory fixes, the
// factory's own start (its look's, or the one after its push) and its
// re-run wait the same way, by the same rule: GitHub took it at the head
// the radar shows, the head misses a required check, and it is less than
// settle_max old or its run, or its new attempt, was queued or running at
// the factory's last read. The poll reads the PR's checks each poll then,
// and never the runs (the factory reads its own, and records them); once
// the wait is over it reads them only when the rollup moves.
func TestThePollReadsTheChecksOfAPRWhoseFactoryStartWaits(t *testing.T) {
	storetest.Parallel(t)
	t.Run("the factory's start of ci.yml", func(t *testing.T) {
		fake := &fakeFactoryCI{}
		h := factoryCIHarness(t, "ci.yml", fake, true)
		fake.set(factoryread.CIRecords{Start: fixwork.CIStart{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now()}}, nil)
		if n, runs := h.polls(3); n != 3 || runs != 0 {
			t.Fatalf("while the factory's start waits: details of #2 read %d times and runs %d times in 3 polls, want 3 and none", n, runs)
		}
		h.advance(20 * time.Minute) // past settle_max after the start, with no run seen
		if n, _ := h.polls(3); n != 0 {
			t.Errorf("after the wait: details of #2 read %d times in 3 polls, want none", n)
		}
		run := &fixwork.CIRun{ID: 7, Status: "in_progress"}
		fake.set(factoryread.CIRecords{Start: fixwork.CIStart{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now().Add(-time.Hour), Run: run}}, nil)
		if n, runs := h.polls(2); n != 2 || runs != 0 {
			t.Errorf("while the start's run runs past settle_max: details read %d times and runs %d times in 2 polls, want 2 and none", n, runs)
		}
		for _, s := range []fixwork.CIStart{
			{Head: fixPushed, Workflow: "ci.yml", At: h.clock.Now()},                                                         // an older head's
			{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now(), Failed: "GitHub answered HTTP 422"},                       // one GitHub refused
			{Head: fixHead, Workflow: "ci.yml", Refused: "the PR changes its own workflows or actions"},                      // one the factory refused
			{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now().Add(-time.Hour), Run: &fixwork.CIRun{Status: "completed"}}, // its run ended
		} {
			fake.set(factoryread.CIRecords{Start: s}, nil)
			if n, _ := h.polls(2); n != 0 {
				t.Errorf("start %+v: details of #2 read %d times in 2 polls, want none", s, n)
			}
		}
		if calls := h.ghCalls("dispatch:"); len(calls) != 0 {
			t.Errorf("magnum dispatched %q on a PR the factory fixes", calls)
		}
		fake.set(factoryread.CIRecords{Start: fixwork.CIStart{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now()}}, nil)
		h.setCI(2, "SUCCESS", ciCheck("CI", "build", github.CheckPassed)) // the run's check shows: the rollup moved, read once
		h.polls(1)
		if n, _ := h.polls(2); n != 0 {
			t.Errorf("a waiting start at a head whose required check ran: details of #2 read %d times in 2 polls, want none", n)
		}
	})
	t.Run("the factory's re-run, without ci_dispatch", func(t *testing.T) {
		fake := &fakeFactoryCI{}
		h := factoryCIHarness(t, "", fake, true)
		rerun := fixwork.CIRerun{Head: fixHead, ReadAt: h.clock.Now(), At: h.clock.Now(),
			Run: &fixwork.CINoJob{ID: liveRunID, Workflow: "ci.yml", Attempt: 1, Conclusion: "failure"}}
		fake.set(factoryread.CIRecords{Rerun: rerun}, nil)
		heads := len(h.ghCalls("head_runs:"))
		if n, _ := h.polls(3); n != 3 {
			t.Fatalf("while the factory's re-run waits: details of #2 read %d times in 3 polls, want 3", n)
		}
		if n := len(h.ghCalls("head_runs:")) - heads; n != 0 {
			t.Errorf("magnum read the head's runs %d times for the factory's re-run, want none: the factory reads its attempt", n)
		}
		h.advance(20 * time.Minute)
		if n, _ := h.polls(3); n != 0 {
			t.Errorf("after the re-run's wait: details of #2 read %d times in 3 polls, want none", n)
		}
		rerun.Seen = &fixwork.CIAttempt{Attempt: 2, Status: "queued"}
		fake.set(factoryread.CIRecords{Rerun: rerun}, nil)
		if n, _ := h.polls(2); n != 2 {
			t.Errorf("while the re-run's attempt is queued past settle_max: details read %d times in 2 polls, want 2", n)
		}
		// a start of the factory's waits only where the repository sets ci_dispatch
		fake.set(factoryread.CIRecords{Start: fixwork.CIStart{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now()}}, nil)
		if n, _ := h.polls(2); n != 0 {
			t.Errorf("a start of the factory's without ci_dispatch: details of #2 read %d times in 2 polls, want none", n)
		}
	})
	t.Run("a PR magnum fixes", func(t *testing.T) {
		fake := &fakeFactoryCI{}
		h := factoryCIHarness(t, "ci.yml", fake, false)
		fake.set(factoryread.CIRecords{Start: fixwork.CIStart{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now()}}, nil)
		if n, _ := h.polls(3); n != 0 {
			t.Errorf("details of #2 read %d times in 3 polls for a record of the factory's on a PR magnum fixes, want none", n)
		}
		if n := fake.count(); n != 0 {
			t.Errorf("the factory's records read %d times for a PR magnum fixes, want none", n)
		}
	})
	// P3-1 of T4d.5's review: a PR whose owner row names magnum again (it
	// went back from the factory: returning) keeps magnum's own records,
	// and magnum's own start at its head is awaited, its run read, as
	// before the flip; the factory's stale records are not read.
	t.Run("a PR that went back to magnum", func(t *testing.T) {
		fake := &fakeFactoryCI{}
		h := factoryCIHarness(t, "ci.yml", fake, false)
		setOwner(h, fixwork.OwnerReturning)
		if !h.e.writeCIStart(h.ctx, h.pr(2), ciStart{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now()}) { // magnum's own start
			t.Fatal("magnum's own start was not recorded")
		}
		if n, runs := h.polls(3); n != 3 || runs != 3 {
			t.Errorf("magnum's own start of a PR that went back to it: details of #2 read %d times and runs %d times in 3 polls, want 3 each",
				n, runs)
		}
		if n := fake.count(); n != 0 {
			t.Errorf("the factory's records read %d times for a PR whose owner row names magnum, want none", n)
		}
	})
}

// A factory registry that cannot be read leaves a PR the factory fixes as
// it was before magnum's poll read the factory's start: no read of its
// checks on every poll (a run's check then waits for a move of the rollup,
// a poll or two, never a wrong state), and magnum reads no runs for it,
// its own records of the PR included (the factory imported them at the
// flip, and reads their runs itself). The poll says it once while the
// cause stays the same.
func TestAFactoryRegistryThatCannotBeReadMarksNoPRWaiting(t *testing.T) {
	fake := &fakeFactoryCI{err: errors.New("database is locked")}
	h := factoryCIHarness(t, "ci.yml", fake, true)
	if !h.e.writeCIStart(h.ctx, h.pr(2), ciStart{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now()}) { // magnum's own start, before the flip
		t.Fatal("magnum's own start was not recorded")
	}
	if n, runs := h.polls(3); n != 0 || runs != 0 {
		t.Errorf("details of #2 read %d times and runs %d times in 3 polls, want none", n, runs)
	}
	evs := h.events("poll.factory_ci_error")
	if len(evs) != 1 || evs[0].Level != "warn" || !strings.Contains(evs[0].Message, "the factory's CI records of #2 cannot be read") ||
		!strings.Contains(evs[0].Message, "database is locked") {
		t.Fatalf("poll.factory_ci_error events = %+v, want one", evs)
	}
	fake.set(factoryread.CIRecords{Start: fixwork.CIStart{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now()}}, nil) // it reads again
	if n, runs := h.polls(2); n != 2 || runs != 0 {
		t.Errorf("once it reads: details of #2 read %d times and runs %d times in 2 polls, want 2 and none", n, runs)
	}
	fake.set(factoryread.CIRecords{}, errors.New("database is locked"))
	h.polls(1)
	if n := len(h.events("poll.factory_ci_error")); n != 2 {
		t.Errorf("poll.factory_ci_error said %d times, want again once the cause came back", n)
	}
}

// The live case of 2026-12-03, its end: the factory's fixer pushed to the
// operator's PR, the factory started ci.yml at the head, and the run
// failed with the required Completion skipped; magnum's poll read the head
// while the factory's start waited and kept Completion as done, so the
// factory's CI fix, which reads magnum's record (fixwork.HeadCI over
// store.PR.WithHeadChecks), found nothing failed and the loop ended with
// "the fixer pushed nothing and left you nothing". The record now keeps
// Completion failed by its run, in ci.yml, so the factory's look starts
// the CI fix of the head as it does for a red rollup.
func TestTheFactorysCIFixReadsTheFailedDispatchedRunAsFailed(t *testing.T) {
	fake := &fakeFactoryCI{}
	h, _ := openHarness(t, findings(map[string]int{}, "COMMENTED"), withRequiredDispatch("Completion"), func(h *harness) {
		h.d.FactoryCIOf = fake.read
		h.dispatchedAt("in_progress", "") // the run runs, Completion has not run
	})
	h.openOwn(prSpec{head: fixHead, ci: "SUCCESS", checks: liveShapeRollup()})
	h.tick() // reviewed clean
	factoryOwns(h)
	fake.set(factoryread.CIRecords{Start: fixwork.CIStart{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now()}}, nil) // after its fixer's push
	h.polls(1)
	h.dispatchedAt("completed", "failure", completionRun(501, dispatchSuite, 0, "completed", "skipped"))
	h.advance(ciViewRecheck) // a read that found no Completion stands as long; the factory's start still waits
	h.polls(1)

	const full = "talkable/talkable"
	pr := h.pr(2)
	rec, err := h.st.HeadChecksOf(h.ctx, pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	required, err := h.st.RequiredChecks(h.ctx, full, h.cfg.RequiredChecks(full))
	if err != nil {
		t.Fatal(err)
	}
	g, _, err := h.st.GitHubRequiredChecks(h.ctx, full)
	if err != nil {
		t.Fatal(err)
	}
	ci := fixwork.HeadCI(pr.WithHeadChecks(rec), required, g, h.cfg.IgnoreChecks(full), true) // the factory's FixCI and FixLook
	if ci.Failed != "required check Completion" || len(ci.FailedRuns) != 1 || ci.FailedRuns[0].Entry != "Completion" ||
		ci.FailedRuns[0].WorkflowFile != "ci.yml" || ci.Pending || len(ci.Missing) != 0 {
		t.Fatalf("the factory's CI of the head = %+v (record %+v), want Completion of ci.yml failed", ci, rec)
	}
}
