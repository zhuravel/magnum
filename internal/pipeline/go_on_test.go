package pipeline

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/store"
)

// cutOffEnd is how a Claude turn ends whose answer stopped arriving (live,
// 2026-12-31: "so I'm writing the report", then nothing).
var cutOffEnd = agents.TurnError{Message: "API Error: The response stopped arriving. The response above may be incomplete.", CutOff: true}

// inTheWait runs do once, as the wait before the first ask to go on ends:
// with a poll longer than that wait it is one sleep.
func (e *env) inTheWait(do func()) {
	e.r.PollInterval = time.Minute
	sleep, once := e.r.Sleep, sync.Once{}
	e.r.Sleep = func(ctx context.Context, d time.Duration) error {
		err := sleep(ctx, d)
		if d == goOnWaits[0] {
			once.Do(do)
		}
		return err
	}
}

// A reviewer whose answer the network cut off right before its report is
// asked to go on in the same conversation, and the report it then writes is
// the round's: nothing says that it is missing.
func TestAReviewerTheNetworkCutOffIsAskedToGoOn(t *testing.T) {
	e := newEnv(t)
	e.ag.behaviors[agents.RoleClaude] = []behavior{endsOn(cutOffEnd), writeReport("## P1 the consent is lost\n")}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(701, "COMMENTED", "COMMENT").behavior(t)}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	if rep := res.Reports[agents.RoleClaude]; res.Outcome != OutcomePosted || rep.Status != ReportOK {
		t.Fatalf("outcome %s, claude report %+v; want the report it wrote after the ask", res.Outcome, rep)
	}
	first, next := e.runOf(agents.RoleClaude, store.RunInitial), e.runOf(agents.RoleClaude, store.RunContinue)
	wantRun(t, first, store.RunFailed, ReportMissing)
	wantRun(t, next, store.RunVerified, ReportOK)
	if store.Deref(first.Error) != cutOffEnd.Message || next.Round != first.Round {
		t.Errorf("the run cut off = %+v, the next = %+v", first, next)
	}
	submits := e.ag.submitsFor(agents.RoleClaude)
	if len(submits) != 2 {
		t.Fatalf("prompts to claude-review = %d, want its prompt and one ask", len(submits))
	}
	mustContain(t, "the ask", submits[1].Text, "cut off your last answer", "Go on exactly where you stopped", filepath.Join(e.reportDir(), "claude-review.md"))
	if evs := e.eventsOf("round.go_on"); len(evs) != 1 || !strings.Contains(evs[0].Message, "claude-review's turn was cut off (API Error: The response stopped arriving.") {
		t.Errorf("round.go_on events = %+v", evs)
	}
	if w := e.reviewerWarnings(agents.RoleClaude); len(w) != 0 {
		t.Errorf("warnings about claude-review: %q", w)
	}
}

// A network that stays away is asked for three times, each after a longer
// wait; then the report is missing, and its detail says what cut it off.
func TestAReviewerCutOffAgainAndAgainIsMissingAfterThreeAsks(t *testing.T) {
	e := newEnv(t)
	e.ag.behaviors[agents.RoleClaude] = []behavior{endsOn(cutOffEnd)}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(702, "COMMENTED", "COMMENT").behavior(t)}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	rep := res.Reports[agents.RoleClaude]
	if rep.Status != ReportMissing || !strings.Contains(rep.Detail, "finished without writing claude-review.md: its turn was cut off: API Error: The response stopped arriving") {
		t.Fatalf("claude report = %+v, want missing with the error", rep)
	}
	if n := len(e.ag.submitsFor(agents.RoleClaude)); n != 1+len(goOnWaits) {
		t.Fatalf("prompts to claude-review = %d, want its prompt and %d asks", n, len(goOnWaits))
	}
	if waited := e.clock.Now().Sub(t0); waited < 5*time.Minute+15*time.Second {
		t.Errorf("the round took %s, want the waits before the asks", waited)
	}
}

// A turn that ended by itself, or on another error, is not asked to go on:
// the report is missing at once, as before.
func TestATurnThatWasNotCutOffIsNotAskedToGoOn(t *testing.T) {
	for name, end := range map[string]behavior{
		"it ended well":     endsOn(agents.TurnError{}),
		"another error":     endsOn(agents.TurnError{Message: "API Error: the request was refused"}),
		"its end is unread": endSilently(),
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.ag.behaviors[agents.RoleClaude] = []behavior{end}
			e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(703, "COMMENTED", "COMMENT").behavior(t)}
			res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
			if err != nil {
				t.Fatalf("RunRound: %v", err)
			}
			if rep := res.Reports[agents.RoleClaude]; rep.Status != ReportMissing || rep.Detail != "finished without writing claude-review.md" {
				t.Fatalf("claude report = %+v", rep)
			}
			if n := len(e.ag.submitsFor(agents.RoleClaude)); n != 1 {
				t.Fatalf("prompts to claude-review = %d, want 1", n)
			}
		})
	}
}

// A report written before the network cut off the turn's last words is the
// report: nothing more is asked.
func TestAReportWrittenBeforeTheCutStands(t *testing.T) {
	e := newEnv(t)
	e.ag.behaviors[agents.RoleClaude] = []behavior{func(f *fakeAgents, run store.Run, text string) error {
		if err := writeReport("## P2 written\n")(f, run, text); err != nil {
			return err
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.turnEnds = map[string]agents.TurnError{run.ID: cutOffEnd}
		return nil
	}}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(704, "COMMENTED", "COMMENT").behavior(t)}
	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	if rep, n := res.Reports[agents.RoleClaude], len(e.ag.submitsFor(agents.RoleClaude)); rep.Status != ReportOK || n != 1 {
		t.Fatalf("claude report = %+v after %d prompts, want ok after 1", rep, n)
	}
}

// The role's timeout bounds its turn and the asks: one cut off as its time
// runs out is asked once, for a minute (its report may be all that is left
// to write), and not again; one still at work after that minute gets the
// time-up note, as at any timeout.
func TestTheAsksToGoOnStayInsideTheRolesTime(t *testing.T) {
	for name, tc := range map[string]struct {
		next    behavior
		timeUps int
	}{
		"cut off again": {endsOn(cutOffEnd), 0},
		"still at work": {hang(), 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			timeout := e.cfg.Daemon.ReviewerTimeout.Duration
			late := func(f *fakeAgents, run store.Run, text string) error {
				e.clock.Add(timeout - 10*time.Second)
				return endsOn(cutOffEnd)(f, run, text)
			}
			e.ag.behaviors[agents.RoleClaude] = []behavior{late, tc.next}
			e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(705, "COMMENTED", "COMMENT").behavior(t)}
			res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
			if err != nil {
				t.Fatalf("RunRound: %v", err)
			}
			if rep, n := res.Reports[agents.RoleClaude], len(e.ag.submitsFor(agents.RoleClaude)); rep.Status == ReportOK || n != 2 {
				t.Fatalf("claude report = %+v after %d prompts, want none after its prompt and one ask", rep, n)
			}
			if ups := len(e.eventsOf("round.time_up")); ups != tc.timeUps {
				t.Errorf("time-up notes = %d, want %d", ups, tc.timeUps)
			}
			if took, most := e.clock.Now().Sub(t0), timeout+2*time.Minute+TimeUpGrace+StopGrace; took > most {
				t.Errorf("the round took %s, want at most %s: the ask got more than its minute", took, most)
			}
		})
	}
}

// What changes in the wait before an ask counts: a report the agent wrote
// after it went on by itself is read, a login that is gone, a session that
// was replaced or a turn that no longer ends on the error gets no ask.
func TestTheTurnIsLookedAtAgainAfterTheWaitToGoOn(t *testing.T) {
	first := func(e *env) store.Run { return e.runOf(agents.RoleClaude, store.RunInitial) }
	for name, tc := range map[string]struct {
		do   func(e *env, loggedOut *atomic.Bool)
		want string // the report's status
	}{
		"the report is there": {func(e *env, _ *atomic.Bool) {
			if err := writeReport("## P2 written meanwhile\n")(e.ag, first(e), ""); !errors.Is(err, store.ErrConflict) { // its run ended before
				e.t.Errorf("write the report: %v", err)
			}
		}, ReportOK},
		"the login is gone": {func(_ *env, loggedOut *atomic.Bool) { loggedOut.Store(true) }, ReportMissing},
		"another session took the role": {func(e *env, _ *atomic.Bool) {
			old, err := e.st.LiveSessionByPRRole(e.ctx, e.pr.ID, string(agents.RoleClaude))
			if err != nil {
				e.t.Errorf("the session: %v", err)
				return
			}
			if err := e.st.TransitionSession(e.ctx, old.ID, []string{store.SessionLive}, store.SessionLost, nil); err != nil {
				e.t.Errorf("end the session: %v", err)
			}
			old.ID, old.Generation, old.AgentName = 0, old.Generation+1, new("magnum-another")
			if _, err := e.st.CreateSession(e.ctx, old); err != nil {
				e.t.Errorf("replace the session: %v", err)
			}
		}, ReportMissing},
		"it went on by itself": {func(e *env, _ *atomic.Bool) {
			id := first(e).ID
			e.ag.mu.Lock()
			defer e.ag.mu.Unlock()
			delete(e.ag.turnEnds, id)
		}, ReportMissing},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			var loggedOut atomic.Bool
			e.r.LoginPaused = func(_ context.Context, kind string) bool { return kind == "claude" && loggedOut.Load() }
			e.inTheWait(func() { tc.do(e, &loggedOut) })
			e.ag.behaviors[agents.RoleClaude] = []behavior{endsOn(cutOffEnd), writeReport("## P1 after an ask\n")}
			e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(709, "COMMENTED", "COMMENT").behavior(t)}
			res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
			if err != nil {
				t.Fatalf("RunRound: %v", err)
			}
			if rep := res.Reports[agents.RoleClaude]; rep.Status != tc.want {
				t.Errorf("claude report = %+v, want %s", rep, tc.want)
			}
			if n := len(e.ag.submitsFor(agents.RoleClaude)); n != 1 {
				t.Errorf("prompts to claude-review = %d, want 1", n)
			}
			if tc.want == ReportOK {
				wantRun(t, first(e), store.RunVerified, ReportOK)
			}
		})
	}
}

// A judge whose review or result file came in the wait before an ask is
// asked nothing more: its verdict is read again first.
func TestTheJudgesVerdictIsReadAgainAfterTheWaitToGoOn(t *testing.T) {
	for name, dry := range map[string]bool{"a review": false, "a result file alone": true} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			in, want := e.input(KindInitial), OutcomePosted
			post := e.judgePosts(710, "COMMENTED", "COMMENT")
			if in.DryRun = dry; dry {
				want, post.gh, post.status = OutcomeDryRun, nil, "dry_run"
			}
			e.inTheWait(func() {
				err := post.behavior(t)(e.ag, e.runOf(agents.RoleJudge, store.RunInitial), e.ag.submitsFor(agents.RoleJudge)[0].Text)
				if !errors.Is(err, store.ErrConflict) { // its run ended before
					t.Errorf("post: %v", err)
				}
			})
			e.ag.behaviors[agents.RoleJudge] = []behavior{endsOn(cutOffEnd)}
			res, err := e.r.RunRound(e.ctx, in)
			if err != nil {
				t.Fatalf("RunRound: %v", err)
			}
			if n := len(e.ag.submitsFor(agents.RoleJudge)); res.Outcome != want || res.Nudged || n != 1 {
				t.Fatalf("result = %+v after %d prompts, want %s and no ask", res, n, want)
			}
		})
	}
}

// An ask whose run cannot be made leaves the turn to be settled once, by
// what it left: with a report that arrived at that moment its run is
// verified, a round that goes on from it reads that report again.
func TestAnAskToGoOnWithoutARunLeavesTheTurnToItsReport(t *testing.T) {
	for name, tc := range map[string]struct {
		report         bool
		state, outcome string
	}{
		"no report":          {false, store.RunFailed, ReportMissing},
		"one at that moment": {true, store.RunVerified, ReportOK},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.ag.noRun = func(kind string) error {
				if kind != store.RunContinue {
					return nil
				}
				if tc.report {
					_ = writeReport("## P2 just in time\n")(e.ag, e.runOf(agents.RoleClaude, store.RunInitial), "") // its run ended before: a conflict
				}
				return errors.New("the registry is busy")
			}
			e.ag.behaviors[agents.RoleClaude] = []behavior{endsOn(cutOffEnd)}
			e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(712, "COMMENTED", "COMMENT").behavior(t)}
			res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
			if err != nil {
				t.Fatalf("RunRound: %v", err)
			}
			if rep := res.Reports[agents.RoleClaude]; rep.Status != tc.outcome || !tc.report && !strings.Contains(rep.Detail, "its turn was cut off") {
				t.Errorf("claude report = %+v, want %s", rep, tc.outcome)
			}
			wantRun(t, e.runOf(agents.RoleClaude, store.RunInitial), tc.state, tc.outcome)
		})
	}
}

// A daemon that stops while an ask's run is made leaves the turn's run as it
// stood, ended and with no outcome, for the next start to settle: no report
// is counted missing.
func TestAStopWhileAnAskToGoOnIsMadeLeavesTheRunToTheNextStart(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	e.ag.noRun = func(kind string) error {
		if kind != store.RunContinue {
			return nil
		}
		cancel()
		return context.Canceled
	}
	e.ag.behaviors[agents.RoleClaude] = []behavior{endsOn(cutOffEnd)}
	res, _ := e.r.RunRound(ctx, e.input(KindInitial))
	if res.Outcome != OutcomeStopped {
		t.Fatalf("result = %+v, want stopped", res)
	}
	wantRun(t, e.runOf(agents.RoleClaude, store.RunInitial), store.RunEnded, "")
}

// A round whose code panics while a reviewer goes on stops the run that is
// at work, the one the ask made, and leaves the first as it was settled.
func TestAPanicWhileAReviewerGoesOnSettlesItsLatestRun(t *testing.T) {
	e := newEnv(t)
	e.ag.behaviors[agents.RoleClaude] = []behavior{endsOn(cutOffEnd), panics("broke while it went on")}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(711, "COMMENTED", "COMMENT").behavior(t)}
	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	if rep := res.Reports[agents.RoleClaude]; res.Outcome != OutcomePosted || rep.Status != ReportFailed {
		t.Fatalf("outcome %s, claude report %+v", res.Outcome, rep)
	}
	wantRun(t, e.runOf(agents.RoleClaude, store.RunInitial), store.RunFailed, ReportMissing)
	wantRun(t, e.runOf(agents.RoleClaude, store.RunContinue), store.RunFailed, ReportFailed)
}

// A push that comes in the wait before an ask, up to its last moment,
// restarts the round on the new head: the run cut off is settled as one
// still at work, and no ask goes to the old head.
func TestAPushDuringTheWaitToGoOnRestartsTheRound(t *testing.T) {
	for name, tc := range map[string]struct {
		first func(e *env) behavior
	}{
		"before the wait": {func(e *env) behavior { return pushThen(e, head2, endsOn(cutOffEnd)) }},
		"as the wait ends": {func(e *env) behavior {
			e.inTheWait(func() { e.push(head2) })
			return endsOn(cutOffEnd)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			in := e.input(KindInitial)
			e.withRestarts(&in, 2)
			e.ag.behaviors[agents.RoleClaude] = []behavior{tc.first(e), writeReport("## P2 on the new head\n")}
			post := e.judgePosts(706, "COMMENTED", "COMMENT")
			post.commit = head2
			e.ag.behaviors[agents.RoleJudge] = []behavior{post.behavior(t)}

			res, err := e.r.RunRound(e.ctx, in)
			if err != nil {
				t.Fatalf("RunRound: %v", err)
			}
			if rep := res.Reports[agents.RoleClaude]; res.Outcome != OutcomePosted || res.Restarts != 1 || rep.Status != ReportOK {
				t.Fatalf("result = %+v, claude report %+v", res, rep)
			}
			if evs := e.eventsOf("round.go_on"); len(evs) != 0 {
				t.Errorf("asked to go on for the old head: %+v", evs)
			}
			for _, r := range e.runsOf(agents.RoleClaude, store.RunInitial) {
				if r.TargetSHA == target {
					wantRun(t, r, store.RunAbandoned, ReportHeadMoved)
				}
			}
		})
	}
}

// The judge's own pass is asked to go on as a reviewer is, in a run of kind
// own_pass, and its findings file is read.
func TestTheJudgesOwnPassTheNetworkCutOffIsAskedToGoOn(t *testing.T) {
	e := newEnv(t)
	e.ag.behaviors[agents.RoleJudge] = []behavior{endsOn(cutOffEnd), writeOwn(), e.judgePosts(707, "COMMENTED", "COMMENT").behavior(t)}
	res, err := e.r.RunRound(e.ctx, e.ownInput(KindInitial))
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	if res.Outcome != OutcomePosted || res.OwnPass == nil || res.OwnPass.Status != ReportOK || res.Nudged {
		t.Fatalf("result = %+v, own pass %+v", res, res.OwnPass)
	}
	if runs := e.runsOf(agents.RoleJudge, store.RunOwnPass); len(runs) != 2 || runs[0].State != store.RunFailed || runs[1].State != store.RunVerified {
		t.Fatalf("own-pass runs = %+v, want the one cut off and the one that went on", runs)
	}
	mustContain(t, "the ask", e.ag.submitsFor(agents.RoleJudge)[1].Text, "cut off your last answer", filepath.Join(e.reportDir(), agents.OwnFindingsFile))
}

// A judge the network cut off is asked to go on beside its one nudge, which
// it still gets when it then stops by itself; the review it posts at last
// carries the round's one marker.
func TestAJudgeTheNetworkCutOffKeepsItsNudge(t *testing.T) {
	e := newEnv(t)
	e.ag.behaviors[agents.RoleJudge] = []behavior{endsOn(cutOffEnd), endSilently(), e.judgePosts(708, "COMMENTED", "COMMENT").behavior(t)}
	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	if res.Outcome != OutcomePosted || res.ReviewID != 708 || !res.Nudged {
		t.Fatalf("result = %+v", res)
	}
	judge := e.ag.submitsFor(agents.RoleJudge)
	if len(judge) != 3 {
		t.Fatalf("prompts to the judge = %d, want its prompt, the ask and the nudge", len(judge))
	}
	first := e.runOf(agents.RoleJudge, store.RunInitial)
	mustContain(t, "the ask", judge[1].Text, "cut off your last answer", "run_id "+first.ID)
	if strings.Contains(judge[2].Text, "cut off") {
		t.Errorf("the nudge says the turn was cut off: %q", judge[2].Text)
	}
	if asks, nudges := len(e.eventsOf("round.go_on")), len(e.eventsOf("round.nudge")); asks != 1 || nudges != 1 {
		t.Errorf("events: %d asks, %d nudges, want one of each", asks, nudges)
	}
}

// A judge that every ask finds cut off again ends as one that left no
// result, and its error says what cut it off. It gets no nudge, which would
// meet the same error at once, and no ask gets its whole time again.
func TestAJudgeCutOffAgainAndAgainNeedsAttention(t *testing.T) {
	e := newEnv(t)
	e.ag.behaviors[agents.RoleJudge] = []behavior{endsOn(cutOffEnd)}
	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	if n := len(e.ag.submitsFor(agents.RoleJudge)); res.Outcome != OutcomeNeedsAttention || n != 1+len(goOnWaits) || res.Nudged {
		t.Fatalf("result = %+v after %d prompts, want needs_attention after its prompt and %d asks", res, n, len(goOnWaits))
	}
	if !strings.HasPrefix(res.Error, agents.JudgeNoResult+": its turn was cut off: API Error") {
		t.Errorf("error = %q", res.Error)
	}
}

// What is left of the judge's timeout bounds its ask, but for the ten
// minutes that every ask gets: a judge still at work then has timed out.
func TestAJudgeThatGoesOnGetsWhatIsLeftOfItsTime(t *testing.T) {
	for name, tc := range map[string]struct{ spent, least, most time.Duration }{
		"half of it":    {45 * time.Minute, 90 * time.Minute, 95 * time.Minute},
		"nearly all":    {89 * time.Minute, 99 * time.Minute, 104 * time.Minute},
		"more than all": {100 * time.Minute, 110 * time.Minute, 115 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.cfg.Daemon.JudgeTimeout.Duration = 90 * time.Minute
			var began time.Time
			late := func(f *fakeAgents, run store.Run, text string) error {
				began = e.clock.Now()
				e.clock.Add(tc.spent)
				return endsOn(cutOffEnd)(f, run, text)
			}
			e.ag.behaviors[agents.RoleJudge] = []behavior{late, hang()}
			res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
			if err != nil {
				t.Fatalf("RunRound: %v", err)
			}
			if n := len(e.ag.submitsFor(agents.RoleJudge)); res.Outcome != OutcomeTimeout || n != 2 {
				t.Fatalf("result = %+v after %d prompts, want a timeout after one ask", res, n)
			}
			if took := e.clock.Now().Sub(began); took > tc.most || took < tc.least {
				t.Errorf("the judge had %s, want %s to %s", took, tc.least, tc.most)
			}
		})
	}
}
