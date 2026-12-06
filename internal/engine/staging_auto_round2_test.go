package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// stagingAutoHolds are the holds of magnum's own deploys, each with its
// lift: a restart's drain, a reboot's (whose acknowledgement names the work
// it waits for), a move of magnum's panes to another herdr session and
// your `magnum pause`. A move restarts the daemon at its first idle tick
// (restarts: true), so the rows that tick under the hold, or begin it while
// a job runs, leave it out: it is the daemon's config, due from its start.
var stagingAutoHolds = []struct {
	name             string
	reboot, restarts bool
	hold, lift       func(h *harness)
}{
	{"a restart's drain", false, false, func(h *harness) { h.e.setKV(h.ctx, KVDaemonDraining, store.FormatTime(h.clock.Now())) },
		func(h *harness) { h.e.delKV(h.ctx, KVDaemonDraining) }},
	{"a reboot's drain", true, false, func(h *harness) { h.rebootDrain(77, DrainUntilBoot) },
		func(h *harness) { h.e.delKV(h.ctx, KVDaemonRebootDrain) }},
	{"a move of magnum's panes", false, true, movePanesHold,
		func(h *harness) { h.cfg.Herdr.ReviewSession, h.cfg.Herdr.ReviewSocket = "", "" }},
	{"magnum pause", false, false, func(h *harness) { h.e.setKV(h.ctx, store.KVDaemonPaused, "1") },
		func(h *harness) { h.e.delKV(h.ctx, store.KVDaemonPaused) }},
}

// movePanesHold makes a move of magnum's panes due on h's running daemon:
// its herdr ids are your session's (withPanesInYours on its Deps), and the
// config names session reviews.
func movePanesHold(h *harness) {
	h.e.d.Binding, h.cfg.Herdr.Socket = yourPanes, yourPanes.Socket
	h.moveToReviews()
}

// A move of magnum's panes holds magnum's own deploys in its own words,
// not a drain's that names none (the review's F8: a copy of draining's
// cases that lost the move would still hold, but say nothing of it).
func TestAMoveOfThePanesHoldsMagnumsOwnDeploysSayingSo(t *testing.T) {
	h := autoHarness(t, &fakeStaging{}, []prSpec{greenPR(2, fixHead)})
	if why := h.e.stagingHeldWhy(h.ctx); why != "" {
		t.Fatalf("held before the move: %q", why)
	}
	movePanesHold(h)
	if why := h.e.stagingHeldWhy(h.ctx); why != "moving magnum's panes from herdr session default to reviews" {
		t.Errorf("held by %q, want the move", why)
	}
}

// planWork is the line a reboot's drain names magnum's own plan of PR #2
// with while it runs.
const planWork = "magnum's own staging plan of talkable/talkable#2"

// A hold that begins while magnum's own plan is in flight (a drain for a
// restart or a reboot, or your `magnum pause`) stops that job once its
// plan returns: no deploy starts and nothing is recorded, so the first
// tick after the lift decides again and deploys. A plan that fails under
// the hold records no failure either: the env is planned again at once
// after the lift, not after a retry's wait; nor does a clean plan whose
// deploy waits for the default branch's checks (they cannot be read) keep
// its answers. Meanwhile a reboot's drain names the plan as its work, so
// `magnum drain` never says quiet while one runs.
func TestAHoldThatBeginsWhileMagnumsPlanRunsStopsItsJob(t *testing.T) {
	storetest.Parallel(t)
	for _, c := range stagingAutoHolds {
		if c.restarts { // a move is due from the daemon's start: it never begins while a plan runs
			continue
		}
		for _, v := range []string{"", ", a plan that fails", ", the checks unread"} {
			fails, unread := v == ", a plan that fails", v == ", the checks unread"
			name := c.name + v
			t.Run(name, func(t *testing.T) {
				f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
				h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
				gate := make(chan struct{})
				failed := false
				f.mu.Lock()
				f.planGate = gate
				if fails {
					f.plan = func(pr staging.PR, envs []staging.Env) (staging.DeployPlan, error) {
						if !failed {
							failed = true
							return staging.DeployPlan{}, errors.New("fetch origin: connection reset")
						}
						return staging.DeployPlan{PR: pr, Envs: []staging.EnvPlan{{Env: envs[0], Tip: fakeTip, Clean: true}}}, nil
					}
				}
				f.mu.Unlock()
				if unread {
					h.gh.mu.Lock()
					h.gh.commitChecksErr = errors.New("gh api: HTTP 502: Bad Gateway")
					h.gh.mu.Unlock()
				}
				h.tick() // the plan waits on its gate, off the tick
				// The hold begins while the plan runs: once the job's goroutine
				// is in Plan, never before it reads the hold (with one CPU it
				// may not have started yet when the tick returns).
				eventually(t, "the plan begins", func() bool { return f.planCount() == 1 })
				c.hold(h)
				h.advance(time.Minute)
				h.tick()
				if c.reboot {
					if ack, _ := h.drainAck(); ack.Quiet || !slices.Contains(ack.Work, planWork) {
						t.Fatalf("the drain's acknowledgement while the plan runs: %+v, want it to name %q", ack, planWork)
					}
				}
				close(gate)
				h.e.stagingWG.Wait()
				if got := f.deployCount(); got != 0 {
					t.Fatalf("deploys %q started under %s", f.autoDeploys(), c.name)
				}
				if v, ok := h.kvOf(kvPRStagingAuto(h.pr(2).ID)); ok {
					t.Fatalf("the job recorded %s under %s", v, c.name)
				}
				if ev := h.events("staging.auto_retry"); len(ev) != 0 {
					t.Fatalf("retry events under %s: %+v", c.name, ev)
				}
				h.advance(time.Minute)
				h.autoTick()
				if got := f.planCount(); got != 1 {
					t.Fatalf("%d plans under %s, want the one that ran", got, c.name)
				}
				if c.reboot {
					if ack, _ := h.drainAck(); slices.Contains(ack.Work, planWork) {
						t.Fatalf("the drain's acknowledgement once the plan returned: %+v", ack)
					}
				}
				h.gh.mu.Lock()
				h.gh.commitChecksErr = nil
				h.gh.mu.Unlock()
				c.lift(h)
				h.advance(time.Minute)
				h.autoTick()
				if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
					t.Fatalf("deploys %q once %s lifted", got, c.name)
				}
			})
		}
	}
}

// Before its plan, the job reads the hold again: a drain or a pause that
// began since the tick chose it plans nothing; once it lifts, the job
// plans and deploys.
func TestMagnumsOwnJobReadsTheHoldBeforeItPlans(t *testing.T) {
	storetest.Parallel(t)
	for _, c := range stagingAutoHolds {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeStaging{}
			h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)}, func(h *harness) { h.cfg.Staging.AutoDeploy = false })
			job := stagingAutoJob{repo: h.repo(), pr: h.pr(2), envs: []staging.Env{envVoid}, deploy: []string{"void"}, fresh: true}
			c.hold(h)
			h.e.autoDeploy(h.ctx, f, job)
			if got := f.planCount(); got != 0 {
				t.Fatalf("%d plans under %s", got, c.name)
			}
			c.lift(h)
			h.e.autoDeploy(h.ctx, f, job)
			if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
				t.Fatalf("deploys %q once %s lifted", got, c.name)
			}
		})
	}
}

// A deploy that did not start ("already deploying": a race with your E
// on the env) is a failure that may pass: a staging.auto_retry event says
// so, the env is not left to you, and after the wait the env deploys at
// the same head.
func TestADeployThatDidNotStartIsTriedAgainAtTheSameHead(t *testing.T) {
	f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)},
		deployErr: errors.New("staging: PR #2 at a1a1a1a is already deploying to void (void-2-20261005t090000-abcd, queued)")}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	h.autoTick()
	if got := f.deployCount(); got != 1 {
		t.Fatalf("%d deploys asked, want 1", got)
	}
	if ev := h.events("staging.auto_retry"); len(ev) != 1 || !strings.Contains(ev[0].Message, "(try 1 failed): its deploy did not start: staging: PR #2 at a1a1a1a is already deploying to void") {
		t.Fatalf("retry events %+v", ev)
	}
	f.mu.Lock()
	f.deployErr = nil
	f.mu.Unlock()
	h.advance(time.Minute)
	h.autoTick()
	if got := f.deployCount(); got != 1 {
		t.Fatalf("%d deploys asked a minute after the failure, want the wait", got)
	}
	h.advance(time.Minute)
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void", "auto:2:void"}) {
		t.Fatalf("deploys %q after the wait", got)
	}
	if p := f.plans[len(f.plans)-1]; p.pr.Head != fixHead {
		t.Errorf("the second try planned %s, want the same head", p.pr.Head)
	}
	if got := len(h.events("staging.auto_left")); got != 0 {
		t.Errorf("%d auto_left events", got)
	}
}

// A pusher magnum cannot name for one try (here the fixer App's tokens do
// not reach the repository) is a failure that may pass too: the env waits
// for the next try and deploys at the same head once the pusher is back.
func TestAPusherMissingForOneTryIsTriedAgain(t *testing.T) {
	f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	i := slices.IndexFunc(h.cfg.Identities, func(id config.Identity) bool { return id.Name == fixerAppName })
	reach := h.cfg.Identities[i].TokenRepositories
	h.cfg.Identities[i].TokenRepositories = []string{"other"}
	h.autoTick()
	if got := f.planCount(); got != 0 {
		t.Fatalf("%d plans without a pusher", got)
	}
	if ev := h.events("staging.auto_retry"); len(ev) != 1 || !strings.Contains(ev[0].Message, "(try 1 failed): magnum cannot push it: the fixer App") {
		t.Fatalf("retry events %+v", ev)
	}
	h.cfg.Identities[i].TokenRepositories = reach
	h.advance(time.Minute)
	h.autoTick()
	if got := f.planCount(); got != 0 {
		t.Fatalf("%d plans a minute after the failure, want the wait", got)
	}
	h.advance(time.Minute)
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Fatalf("deploys %q once the pusher is back", got)
	}
	if got := len(h.events("staging.auto_left")); got != 0 {
		t.Errorf("%d auto_left events", got)
	}
}

// The walk of a base chain ends on a loop that does not pass through the
// PR it starts from: #5 on b, #6 heads b on c, #7 heads c on b. #5 is left
// to you, with words that say the bases loop.
func TestABaseChainThatLoopsLeavesThePRToYou(t *testing.T) {
	stacked := func(n int, head, base, headRef string) prSpec {
		p := greenPR(n, head)
		p.base, p.headRef = base, headRef
		return p
	}
	f := &fakeStaging{status: map[int][]staging.EnvStatus{5: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
	h := autoHarness(t, f, []prSpec{stacked(5, fixHead, "b", "five"), stacked(6, otherHead, "c", "b"), stacked(7, autoHead, "b", "c")},
		func(h *harness) { h.cfg.Staging.AutoDeploy = false })
	p := &stagingAutoPass{e: h.e, repo: h.repo(), prs: []store.PR{h.pr(5), h.pr(6), h.pr(7)}}
	walked := make(chan string, 1)
	go func() { walked <- p.stagingAutoBase(h.pr(5)) }()
	select {
	case why := <-walked:
		if why != "its bases loop (#6)" {
			t.Fatalf("why %q, want the loop named", why)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the walk of a base chain that loops does not end")
	}
	h.cfg.Staging.AutoDeploy = true
	h.autoTick()
	if got := f.planCount(); got != 0 {
		t.Fatalf("%d plans of a PR whose bases loop", got)
	}
	if got := h.autoMarks(5); !slices.Equal(got, []string{"void=left", "bart=", "bastion="}) {
		t.Fatalf("#5's marks %q", got)
	}
	if why := h.autoWhy(5, "void"); why != "its bases loop (#6)" {
		t.Errorf("#5's why %q", why)
	}
}

// For magnum's own deploy a read of the default branch's checks that fails
// is no green light: the deploy waits as it does while the CI runs (the
// plan, read only, goes on) and reads them again after the wait; once they
// read, the deploy goes.
func TestMagnumsOwnDeployWaitsWhenTheDefaultBranchsChecksCannotBeRead(t *testing.T) {
	f := &fakeStaging{}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	h.gh.mu.Lock()
	h.gh.commitChecksErr = errors.New("gh api: HTTP 502: Bad Gateway")
	h.gh.mu.Unlock()
	h.autoTick()
	if got := f.planCount(); got != 1 || f.deployCount() != 0 {
		t.Fatalf("%d plans, deploys %q while the checks cannot be read: want its plan alone", got, f.autoDeploys())
	}
	h.gh.mu.Lock()
	h.gh.commitChecksErr = nil
	h.gh.mu.Unlock()
	h.advance(time.Minute)
	h.autoTick()
	if got := f.deployCount(); got != 0 {
		t.Fatalf("deploys %q a minute after the wait began", f.autoDeploys())
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=" + StagingAutoMasterCI, "bart=" + StagingAutoFirst, "bastion=" + StagingAutoFirst}) || !strings.Contains(h.autoWhy(2, "void"), "the default branch's checks cannot be read") {
		t.Fatalf("marks %q (%q): the clean plan waits for the default branch's checks", got, h.autoWhy(2, "void"))
	}
	h.advance(time.Minute)
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Fatalf("deploys %q once the checks read", got)
	}
}

// A tick whose read of the repository's journals fails decides nothing
// there: an automatic effect it cannot see may run, so the PR is neither
// planned nor deployed again, and it keeps the marks of the tick before;
// once the journals read again, the effect they list holds its env.
func TestMagnumsOwnDeployDecidesNothingOnJournalsItCannotRead(t *testing.T) {
	f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
	h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)})
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Fatalf("deploys %q", got)
	}
	f.mu.Lock()
	f.effectsErr = errors.New("open /mirrors/talkable/talkable.deploys: permission denied")
	f.mu.Unlock()
	for range 2 {
		h.advance(time.Minute)
		h.autoTick()
		if got := f.planCount(); got != 1 || f.deployCount() != 1 {
			t.Fatalf("%d plans, deploys %q while the journals cannot be read", got, f.autoDeploys())
		}
		if got := h.autoMarks(2); !slices.Equal(got, []string{"void=deploys", "bart=", "bastion="}) {
			t.Fatalf("marks %q while the journals cannot be read: the tick before's stay", got)
		}
	}
	f.mu.Lock()
	f.effectsErr = nil
	f.mu.Unlock()
	h.advance(time.Minute)
	h.autoTick()
	if got := f.planCount(); got != 1 || f.deployCount() != 1 {
		t.Fatalf("%d plans, deploys %q once the journals read again", got, f.autoDeploys())
	}
}
