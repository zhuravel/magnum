package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// sparseFile makes a file of size bytes at path without writing them (an
// agent's copy of the repository, in size).
func sparseFile(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

// agentsLeftScratch fills report folder dir as the review agents of a
// JavaScript repository left theirs: a copy of the head past the cap, a
// probe the judge's result names, a small folder of screenshots, magnum's
// own copies of the factory's reports and a report at the top.
func agentsLeftScratch(t *testing.T, dir string) {
	t.Helper()
	sparseFile(t, filepath.Join(dir, "own-head", "node_modules", "pack.bin"), 70<<20)
	sparseFile(t, filepath.Join(dir, pipeline.FactoryRoundDir, "codex-review.md"), 20<<20)
	sparseFile(t, filepath.Join(dir, "own-probe", "out.bin"), 20<<20)
	sparseFile(t, filepath.Join(dir, "own-shots", "page.png"), 4096)
	sparseFile(t, filepath.Join(dir, "claude-review.md"), 20<<20)
	if err := os.WriteFile(filepath.Join(dir, "codex-judge.json"), []byte(`{"status":"posted","environment_failures":[`+
		`{"cmd":"node own-probe/check.js","error":"exit 1"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func there(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestARoundsEndTidiesItsPanesScratchAndTheLargeFolderItsAgentsLeft(t *testing.T) {
	h := newHarness(t)
	pr := h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	dir := h.layout.ReviewDir("talkable", "talkable", 2, "b1")
	h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
		agentsLeftScratch(t, dir)
		return posted("b1", 0), nil
	}
	h.tick()
	if tidied, _ := h.ag.scratchCalls(); !slices.Contains(tidied, pr.ID) {
		t.Fatalf("tidied %v, want the round's PR %d", tidied, pr.ID)
	}
	if there(filepath.Join(dir, "own-head")) {
		t.Fatal("the agents' copy of the head is still in the report folder")
	}
	for _, kept := range []string{pipeline.FactoryRoundDir, "own-probe", "own-shots", "claude-review.md", "codex-judge.json"} {
		if !there(filepath.Join(dir, kept)) {
			t.Fatalf("%s is gone from the report folder", kept)
		}
	}
	evs, err := h.st.EventsBySubject(h.ctx, "pr:talkable/talkable#2", 0)
	if err != nil {
		t.Fatal(err)
	}
	var capped, removed bool
	for _, ev := range evs {
		switch ev.Kind {
		case EventReportCap:
			capped = ev.Level == "warn" && strings.Contains(ev.Message, "own-head (70M)")
		case agents.EventScratchOK:
			removed = strings.Contains(ev.Message, filepath.Join(dir, "own-head"))
		}
	}
	if !capped || !removed {
		t.Fatalf("cap warning naming own-head %v, removal event %v; events %v", capped, removed, evs)
	}
}

func TestARoundAUsageLimitPausesKeepsItsReportFolderForTheContinue(t *testing.T) {
	h := newHarness(t)
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	dir := h.layout.ReviewDir("talkable", "talkable", 2, "b1")
	h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
		agentsLeftScratch(t, dir)
		return pipeline.RoundResult{Outcome: pipeline.OutcomeUsageLimit, Round: 1, TargetSHA: "b1",
			Pause: &pipeline.Pause{Kind: string(agents.HealthUsageLimit), Tool: "codex"}}, nil
	}
	h.tick()
	if !there(filepath.Join(dir, "own-head")) {
		t.Fatal("a round a continue resumes lost its agents' folder")
	}
}

// A round a usage limit, a login or an overload stopped goes on when a
// continue resumes it: its panes' folders (a judge's merged-tree worktree,
// its scratch package) stay as they are, as its report folder does, and
// the continue's own end tidies them.
func TestARoundAContinueResumesKeepsItsPanesScratch(t *testing.T) {
	storetest.Parallel(t)
	for outcome, health := range map[string]agents.HealthKind{pipeline.OutcomeUsageLimit: agents.HealthUsageLimit,
		pipeline.OutcomeLoginRequired: agents.HealthLoginRequired, pipeline.OutcomeOverloaded: agents.HealthOverloaded} {
		t.Run(outcome, func(t *testing.T) {
			h := newHarness(t)
			pr := h.queuedPR(2, "b1")
			h.advance(5 * time.Minute)
			h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
				return pipeline.RoundResult{Outcome: outcome, Round: 1, TargetSHA: "b1",
					Pause: &pipeline.Pause{Kind: string(health), Tool: "codex"}}, nil
			}
			h.tick()
			if tidied, _ := h.ag.scratchCalls(); slices.Contains(tidied, pr.ID) {
				t.Fatalf("a round that ended %s tidied its panes' scratch (%v), which its continue needs", outcome, tidied)
			}
		})
	}
}

// A round's end leaves its report folder as it is while another run of the
// PR is in flight (a whiteboard's turn, say): its agent may be at work in
// a folder there. The sweep takes it once the PR has no run in flight.
func TestARoundsEndKeepsItsReportFolderWhileAnotherRunOfThePRIsInFlight(t *testing.T) {
	h := newHarness(t)
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	dir := h.layout.ReviewDir("talkable", "talkable", 2, "b1")
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		agentsLeftScratch(t, dir)
		if _, err := h.st.CreateRun(h.ctx, store.Run{PRID: in.PR.ID, Round: 1, Role: "whiteboard", Kind: store.RunWhiteboard,
			TargetSHA: "b1", Identity: in.PR.Identity, State: store.RunWorking, PromptText: "whiteboard"}); err != nil {
			return failRound(t, err)
		}
		return posted("b1", 0), nil
	}
	h.tick()
	if !there(filepath.Join(dir, "own-head")) {
		t.Fatal("a round's end removed its agents' folder while another run of the PR was in flight")
	}
}

func TestAFixCyclesEndTidiesThePRsScratch(t *testing.T) {
	h, git := fixHarness(t)
	pr := fixablePR(h, "zhuravel", map[string]int{"P2": 3})
	fixer(h, git, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixReplied, "none") })
	before, _ := h.ag.scratchCalls()
	h.fix(FixPayload{})
	h.tick()
	after, _ := h.ag.scratchCalls()
	if len(after) <= len(before) || after[len(after)-1] != pr.ID {
		t.Fatalf("tidied %v after the cycle (%v before), want the PR %d last", after, before, pr.ID)
	}
}

// The sweep walks and sizes every report folder: it runs off the reconcile
// (the heavy worker goes on with slot work while it walks), one at a time
// (a reconcile while one runs starts none), and on the daemon's context, so
// a stop ends it before it removes anything more; the next sweep of a
// running daemon goes on.
func TestTheScratchSweepRunsOffTheReconcileOneAtATimeAndStopsWithTheDaemon(t *testing.T) {
	h := newHarness(t)
	h.startup()
	ended := h.layout.ReviewDir("talkable", "talkable", 2, "abc1234def56")
	agentsLeftScratch(t, ended)
	old := h.clock.Now().Add(-2 * time.Hour)
	if err := filepath.WalkDir(ended, func(p string, _ os.DirEntry, _ error) error { return os.Chtimes(p, old, old) }); err != nil {
		t.Fatal(err)
	}
	gate, started := make(chan struct{}), make(chan struct{}, 4)
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release) // before the harness's cleanup, which waits for the sweep
	h.ag.mu.Lock()
	h.ag.sweepGate, h.ag.sweepStarted = gate, started
	before := len(h.ag.swept)
	h.ag.mu.Unlock()
	ctx, stop := context.WithCancel(h.ctx)
	defer stop()
	h.e.lastSweep = time.Time{} // the daemon's start
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = h.e.reconcile(ctx) // other steps may report fake errors
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the reconcile started no sweep")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the reconcile waited for the sweep it started")
	}
	h.advance(scratchSweepEvery)
	_ = h.e.reconcile(ctx) // a day later, the sweep still runs
	stop()                 // the daemon stops
	release()
	waited := make(chan struct{})
	go func() { h.settle(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep did not end once the daemon stopped")
	}
	if _, swept := h.ag.scratchCalls(); len(swept) != before+1 {
		t.Fatalf("%d sweeps ran, want one: a reconcile started a second while the first ran", len(swept)-before)
	}
	if !there(filepath.Join(ended, "own-head")) {
		t.Fatal("a sweep whose daemon stopped went on to remove a report folder's agents' copy of the head")
	}
	h.ag.mu.Lock()
	h.ag.sweepGate, h.ag.sweepStarted = nil, nil
	h.ag.mu.Unlock()
	h.advance(scratchSweepEvery)
	_ = h.e.reconcile(h.ctx)
	h.settle()
	if there(filepath.Join(ended, "own-head")) {
		t.Fatal("the next sweep of a running daemon left the ended round's agents' copy of the head")
	}
}

func TestTheReconcileSweepsAtTheStartThenDailyAndKeepsALiveRoundsReportFolder(t *testing.T) {
	h := newHarness(t)
	live := h.queuedPR(3, "c1")
	if err := h.st.TransitionPR(h.ctx, live.ID, []string{store.PRQueued}, store.PRReviewing, nil); err != nil {
		t.Fatal(err)
	}
	ended := h.layout.ReviewDir("talkable", "talkable", 2, "abc1234def56")
	running := h.layout.ReviewDir("talkable", "talkable", 3, "fed4321cba65")
	saves := filepath.Join(h.layout.PRReviews("talkable", "talkable", 2), "saves", "review1-x")
	agentsLeftScratch(t, ended)
	agentsLeftScratch(t, running)
	sparseFile(t, filepath.Join(saves, "own-head", "big.bin"), 70<<20)
	// A round of the factory's the registry does not see wrote here ten
	// minutes ago.
	fresh := h.layout.ReviewDir("talkable", "talkable", 4, "0123456789ab")
	agentsLeftScratch(t, fresh)
	at := func(d string, when time.Time) {
		if err := filepath.WalkDir(d, func(p string, _ os.DirEntry, _ error) error { return os.Chtimes(p, when, when) }); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{ended, running, saves, filepath.Dir(saves)} {
		at(d, h.clock.Now().Add(-2*time.Hour))
	}
	at(fresh, h.clock.Now().Add(-10*time.Minute))
	h.e.lastSweep = time.Time{} // the daemon's start: queuedPR's startup swept the empty tree already
	_, sweptBefore := h.ag.scratchCalls()
	_ = h.e.reconcile(h.ctx) // other steps may report fake errors; the sweep runs regardless
	h.e.sweepWG.Wait()       // it runs off the reconcile
	if there(filepath.Join(ended, "own-head")) {
		t.Fatal("the ended round's report folder keeps its agents' copy of the head")
	}
	for _, kept := range []string{filepath.Join(ended, pipeline.FactoryRoundDir), filepath.Join(ended, "own-probe"),
		filepath.Join(running, "own-head"), filepath.Join(saves, "own-head"), filepath.Join(fresh, "own-head")} {
		if !there(kept) {
			t.Fatalf("%s is gone", kept)
		}
	}
	_, swept := h.ag.scratchCalls()
	if len(swept) != len(sweptBefore)+1 || !slices.Equal(swept[len(swept)-1], slots.ReviewCheckouts(h.cfg)) {
		t.Fatalf("sweeps %v, want one more over the configured checkouts %v", swept, slots.ReviewCheckouts(h.cfg))
	}
	h.advance(time.Hour)
	_ = h.e.reconcile(h.ctx)
	h.e.sweepWG.Wait()
	if _, again := h.ag.scratchCalls(); len(again) != len(swept) {
		t.Fatalf("a reconcile an hour later swept again (%d sweeps)", len(again))
	}
	h.advance(scratchSweepEvery)
	_ = h.e.reconcile(h.ctx)
	h.e.sweepWG.Wait()
	if _, daily := h.ag.scratchCalls(); len(daily) != len(swept)+1 {
		t.Fatalf("a day later: %d sweeps, want %d", len(daily), len(swept)+1)
	}
}
