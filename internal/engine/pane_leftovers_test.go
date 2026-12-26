package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// A pane agent whose answer was read while its pane still showed it at work
// (on 2026-12-12 a notes curation ended "ready" with eight background tasks
// of its agent running) is not left to run: its run is closed, so Close had
// nothing to interrupt, and Park and Quit refuse an agent at work, so the
// agent stayed for five days. Close now sends the agent one esc when Park
// refuses it as busy though no run of ours is open, waits for herdr to show
// it idle and parks it.
func TestAPaneAgentStillAtWorkAfterItsAnswerWasReadIsInterruptedAndParked(t *testing.T) {
	p := newPaneHarness(t)
	run := RetroRun{ID: "r", Dir: filepath.Join(p.layout.Learn(), "retro", "r")}
	job := p.job(run, 7)
	p.ag.reply = func(int, string) bool { validAnswer(t, job); return true }
	cl := p.classifier(run)
	if _, err := cl.Classify(p.ctx, job); err != nil {
		t.Fatal(err)
	}
	// Its background tasks keep it at work until it is interrupted.
	p.ag.setBusy(func(context.Context) bool {
		return !slices.ContainsFunc(p.keys, func(k string) bool { return strings.HasSuffix(k, ":esc") })
	})
	if err := cl.Close(p.ctx); err != nil {
		t.Fatalf("Close = %v, want the agent interrupted and parked", err)
	}
	escs := slices.DeleteFunc(slices.Clone(p.keys), func(k string) bool { return !strings.HasSuffix(k, ":esc") })
	if len(escs) != 1 || p.ag.parks() != 1 || p.ag.count("quit:") != 0 {
		t.Fatalf("escs %v, parks %d, quits %d; want one esc, then the park", escs, p.ag.parks(), p.ag.count("quit:"))
	}
}

// sweepHarness is an engine whose learn jobs' leftover agents (pane_leftovers.go)
// it can put in herdr: Keys records what is sent to a pane, and closing a
// workspace is the fake herdr's.
type sweepHarness struct {
	*harness
	mu   sync.Mutex
	keys []string
	// closeErr, when set, fails the close of a workspace.
	closeErr error
}

func newSweepHarness(t *testing.T) *sweepHarness {
	t.Helper()
	s := &sweepHarness{}
	s.harness = newHarness(t, func(h *harness) {
		h.d.paneEnds = paneEnds{
			Keys: func(_ context.Context, target string, keys ...string) error {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.keys = append(s.keys, target+":"+strings.Join(keys, ","))
				return nil
			},
			CloseWorkspace: func(ctx context.Context, id string) error {
				s.mu.Lock()
				err := s.closeErr
				s.mu.Unlock()
				if err != nil {
					return err
				}
				return h.hd.WorkspaceClose(ctx, id)
			},
		}
	})
	return s
}

// agent puts a Claude agent with status in a pane of workspace ws labelled
// label, a pane of yours beside it when foreign.
func (s *sweepHarness) agent(label, ws, pane string, status herdr.Status, foreign bool) {
	s.hd.mu.Lock()
	defer s.hd.mu.Unlock()
	s.hd.workspaces = append(s.hd.workspaces, herdr.Workspace{ID: ws, Label: label})
	s.hd.panes = append(s.hd.panes, herdr.Pane{ID: pane, WorkspaceID: ws})
	if foreign {
		s.hd.panes = append(s.hd.panes, herdr.Pane{ID: pane + "-yours", WorkspaceID: ws})
	}
	s.hd.agents = append(s.hd.agents, herdr.AgentInfo{PaneID: pane, WorkspaceID: ws, Agent: "claude", AgentStatus: status})
}

// setStatus changes the status herdr shows for the agent in pane.
func (s *sweepHarness) setStatus(pane string, status herdr.Status) {
	s.hd.mu.Lock()
	defer s.hd.mu.Unlock()
	for i := range s.hd.agents {
		if s.hd.agents[i].PaneID == pane {
			s.hd.agents[i].AgentStatus = status
		}
	}
}

// sweep is a tick's sweep of the learn jobs' leftover agents, a sweep's
// interval after the last one.
func (s *sweepHarness) sweep() {
	s.t.Helper()
	s.clock.Add(learnLeftoverEvery)
	s.e.sweepLearnPanes(s.ctx, tickState{herdrUp: true})
}

func (s *sweepHarness) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.keys)
}

// The agent of a learn job that outlived its job is ended by the tick, in
// each of the four workspaces the jobs use, whatever it shows but work: idle,
// done (the curation of 2026-12-12 sat done for five days), on a dialog
// nobody answers, or of unknown status. Its workspace is closed when it is
// the agent's own, and the sweep records its begin and its end.
func TestTheSweepEndsAnAgentOfALearnWorkspaceNoJobOwns(t *testing.T) {
	storetest.Parallel(t)
	for _, spec := range learnPanes {
		for _, status := range []herdr.Status{herdr.StatusIdle, herdr.StatusDone, herdr.StatusBlocked, herdr.StatusUnknown} {
			t.Run(spec.what+" "+string(status), func(t *testing.T) {
				s := newSweepHarness(t)
				s.e.setKV(s.ctx, KVOperatorRuns, `[{"id":"1"}]`)
				s.agent(spec.workspace, "w9", "p9", status, false)
				s.sweep()
				if !slices.Equal(s.hd.closed, []string{"w9"}) {
					t.Fatalf("closed %v, want its workspace w9", s.hd.closed)
				}
				for _, kind := range []string{EventLeftoverBegin, EventLeftoverEnded} {
					if n := len(s.events(kind)); n != 1 {
						t.Errorf("%d %s events, want 1", n, kind)
					}
				}
			})
		}
	}
}

// A daemon that never ran the operator agent leaves the workspace of its
// name alone: it is someone else's.
func TestTheSweepLeavesTheOperatorWorkspaceOfADaemonThatNeverRanOne(t *testing.T) {
	s := newSweepHarness(t)
	s.agent(operatorPane.workspace, "w9", "p9", herdr.StatusIdle, false)
	s.agent(curatePane.workspace, "w8", "p8", herdr.StatusIdle, false)
	s.sweep()
	if !slices.Equal(s.hd.closed, []string{"w8"}) {
		t.Fatalf("closed %v, want the curation's w8 alone", s.hd.closed)
	}
}

// A run history that cannot be read does not say that the workspace is the
// operator agent's: it stays.
func TestTheSweepLeavesTheOperatorWorkspaceWhenItsRunsCannotBeRead(t *testing.T) {
	s := newSweepHarness(t)
	s.e.setKV(s.ctx, KVOperatorRuns, "{broken")
	s.agent(operatorPane.workspace, "w9", "p9", herdr.StatusIdle, false)
	s.agent(curatePane.workspace, "w8", "p8", herdr.StatusIdle, false)
	s.sweep()
	if !slices.Equal(s.hd.closed, []string{"w8"}) {
		t.Fatalf("closed %v, want the curation's w8 alone", s.hd.closed)
	}
}

// The esc has a bound of its own, whatever became of the caller's context,
// so the close of the workspace comes after a pane that does not answer.
func TestTheEscOfAPaneAgentIsBounded(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	left := time.Duration(-1)
	c := &paneAgent{d: paneDeps{Keys: func(ctx context.Context, _ string, _ ...string) error {
		if at, ok := ctx.Deadline(); ok && ctx.Err() == nil {
			left = time.Until(at)
		}
		return context.DeadlineExceeded
	}}.withDefaults()}
	name := "a"
	if c.interruptSession(ctx, store.Session{AgentName: &name}, "") || left <= 0 || left > 10*time.Second {
		t.Errorf("the esc has %s, want at most 10 s of its own", left)
	}
}

// A running learn job owns its agent: the sweep ends nothing while any job
// of the loop runs, and when it ends the agent that stayed is ended.
func TestTheSweepLeavesTheAgentOfARunningLearnJobAlone(t *testing.T) {
	s := newSweepHarness(t)
	s.agent(curatePane.workspace, "w9", "p9", herdr.StatusIdle, false)
	s.e.curateMu.Lock()
	s.e.curateCancel = func() {}
	s.e.curateMu.Unlock()
	s.sweep()
	if len(s.hd.closed) != 0 {
		t.Fatalf("closed %v while a curation runs", s.hd.closed)
	}
	s.e.curateMu.Lock()
	s.e.curateCancel = nil
	s.e.curateMu.Unlock()
	s.e.sweepLearnPanes(s.ctx, tickState{herdrUp: true}) // the next tick: the interval has not passed, but the busy tick looked at nothing
	if !slices.Equal(s.hd.closed, []string{"w9"}) {
		t.Fatalf("closed %v after the job ended, want w9", s.hd.closed)
	}
}

// An agent still at work gets an esc, once, and is left in its workspace
// until herdr shows it idle: then the next sweep ends it.
func TestTheSweepInterruptsAnAgentAtWorkAndEndsItOnceIdle(t *testing.T) {
	s := newSweepHarness(t)
	s.agent(curatePane.workspace, "w9", "p9", herdr.StatusWorking, false)
	s.sweep()
	s.sweep()
	if got := s.sent(); !slices.Equal(got, []string{"p9:esc", "p9:esc"}) || len(s.hd.closed) != 0 {
		t.Fatalf("keys %v, closed %v; want an esc at each sweep and no close while it works", got, s.hd.closed)
	}
	if n := len(s.events(EventLeftoverInterrupted)); n != 1 {
		t.Errorf("%d %s events, want 1: an agent that works on is recorded once", n, EventLeftoverInterrupted)
	}
	s.setStatus("p9", herdr.StatusIdle)
	s.sweep()
	if !slices.Equal(s.hd.closed, []string{"w9"}) {
		t.Fatalf("closed %v once it was idle, want w9", s.hd.closed)
	}
}

// A workspace someone split is not closed: its agent is quit with ctrl+c
// twice and the pane of yours stays.
func TestTheSweepQuitsAnAgentBesideAPaneOfYoursWithoutClosingTheWorkspace(t *testing.T) {
	s := newSweepHarness(t)
	s.agent(retroPane.workspace, "w9", "p9", herdr.StatusIdle, true)
	s.sweep()
	if got := s.sent(); !slices.Equal(got, []string{"p9:ctrl+c", "p9:ctrl+c"}) || len(s.hd.closed) != 0 {
		t.Fatalf("keys %v, closed %v; want ctrl+c twice and the workspace open", got, s.hd.closed)
	}
}

// Only the learn jobs' workspaces are swept: a PR's review panes, the
// factory's and the staging resolver's agents (its job is in the registry, and a
// restarted daemon finds it) are not.
func TestTheSweepLeavesEveryOtherWorkspaceAlone(t *testing.T) {
	s := newSweepHarness(t)
	s.agent("talkable#12", "w1", "p1", herdr.StatusIdle, false)
	s.agent(stagingWorkspace, "w2", "p2", herdr.StatusIdle, false)
	s.agent("factory fix talkable/talkable#12", "w3", "p3", herdr.StatusDone, false)
	s.sweep()
	if len(s.hd.closed) != 0 || len(s.sent()) != 0 {
		t.Fatalf("closed %v, keys %v", s.hd.closed, s.sent())
	}
}

// The sweep looks at the first tick and then every learnLeftoverEvery, not
// at every tick.
func TestTheSweepRunsAtTheFirstTickAndThenEveryFiveMinutes(t *testing.T) {
	s := newSweepHarness(t)
	s.agent(curatePane.workspace, "w9", "p9", herdr.StatusIdle, false)
	s.e.sweepLearnPanes(s.ctx, tickState{herdrUp: true}) // the first tick: no wait
	if !slices.Equal(s.hd.closed, []string{"w9"}) {
		t.Fatalf("closed %v at the first tick, want w9", s.hd.closed)
	}
	s.agent(criticPane.workspace, "w10", "p10", herdr.StatusIdle, false)
	s.clock.Add(learnLeftoverEvery - time.Second)
	s.e.sweepLearnPanes(s.ctx, tickState{herdrUp: true})
	if len(s.hd.closed) != 1 {
		t.Fatalf("closed %v before the interval passed", s.hd.closed)
	}
	s.clock.Add(time.Second)
	s.e.sweepLearnPanes(s.ctx, tickState{herdrUp: true})
	if !slices.Equal(s.hd.closed, []string{"w9", "w10"}) {
		t.Fatalf("closed %v after it, want w10 too", s.hd.closed)
	}
}

// An agent that cannot be ended is recorded as failed once, however many
// sweeps find it, and is tried at each of them.
func TestTheSweepRecordsAnAgentItCannotEndOnce(t *testing.T) {
	s := newSweepHarness(t)
	s.mu.Lock()
	s.closeErr = errors.New("herdr: busy")
	s.mu.Unlock()
	s.agent(curatePane.workspace, "w9", "p9", herdr.StatusIdle, false)
	s.sweep()
	s.sweep()
	if n := len(s.events(EventLeftoverFailed)); n != 1 {
		t.Fatalf("%d %s events, want 1", n, EventLeftoverFailed)
	}
	if n := len(s.events(EventLeftoverBegin)); n != 1 || len(s.events(EventLeftoverEnded)) != 0 {
		t.Fatalf("%d begin events, %d ended; want 1 and none", n, len(s.events(EventLeftoverEnded)))
	}
	s.mu.Lock()
	s.closeErr = nil
	s.mu.Unlock()
	s.sweep()
	if !slices.Equal(s.hd.closed, []string{"w9"}) || len(s.events(EventLeftoverEnded)) != 1 {
		t.Fatalf("closed %v, %d ended events; want w9 closed once herdr takes it", s.hd.closed, len(s.events(EventLeftoverEnded)))
	}
}

// A place the snapshot could not list says nothing of its agents: they are
// neither ended nor counted gone.
func TestTheSweepLeavesAWorkspaceOfAPlaceThatDidNotAnswer(t *testing.T) {
	s := newSweepHarness(t)
	s.agent(curatePane.workspace, "hc:w9", "hc:p9", herdr.StatusIdle, false)
	s.hd.mu.Lock()
	s.hd.unlisted = []string{"hc:"}
	s.hd.mu.Unlock()
	s.sweep()
	if len(s.hd.closed) != 0 || len(s.sent()) != 0 {
		t.Fatalf("closed %v, keys %v", s.hd.closed, s.sent())
	}
}

// A dry run and a --once daemon sweep nothing.
func TestTheSweepDoesNothingInADryRun(t *testing.T) {
	s := newSweepHarness(t)
	s.agent(curatePane.workspace, "w9", "p9", herdr.StatusIdle, false)
	s.e.d.DryRun = true
	s.sweep()
	if len(s.hd.closed) != 0 {
		t.Fatalf("closed %v in a dry run", s.hd.closed)
	}
}

// The tick runs the sweep: a daemon that starts finds the agent its
// predecessor's job left (a crash, a stop that did not wait) at its first
// tick.
func TestATickEndsTheLearnAgentAnEarlierDaemonLeft(t *testing.T) {
	s := newSweepHarness(t)
	s.agent(curatePane.workspace, "w9", "p9", herdr.StatusDone, false)
	s.tick()
	if !slices.Equal(s.hd.closed, []string{"w9"}) {
		t.Fatalf("closed %v after a tick, want w9", s.hd.closed)
	}
}
