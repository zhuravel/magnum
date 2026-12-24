package pipeline

import (
	"context"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/store"
)

// loginPausedFor makes the engine's word for kind (Runner.LoginPaused) a
// login pause.
func loginPausedFor(e *env, kind string) {
	e.r.LoginPaused = func(_ context.Context, k string) bool { return k == kind }
}

// wantLoginWait fails unless the round res ended as a wait for the judge's
// login: OutcomeLoginRequired with the pause of its kind, proven or not.
func wantLoginWait(t *testing.T, e *env, res RoundResult, proven bool) {
	t.Helper()
	if res.Outcome != OutcomeLoginRequired || res.Pause == nil || res.Pause.Kind != string(agents.HealthLoginRequired) ||
		res.Pause.Tool != agents.KindCodex || res.Pause.Proven != proven {
		t.Fatalf("result = %+v, pause %+v; want %s with the judge's kind paused (proven %v)", res, res.Pause, OutcomeLoginRequired, proven)
	}
	if res.Nudged {
		t.Error("a judge whose login is gone was nudged")
	}
	if r := e.runOf(agents.RoleJudge, store.RunInitial); r.State != store.RunFailed || store.Deref(r.Outcome) != OutcomeLoginRequired {
		t.Errorf("judge run = %s / %q, want failed as %s", r.State, store.Deref(r.Outcome), OutcomeLoginRequired)
	}
}

// On 2026-12-24 a judge's candidates prompt went out seconds after its kind
// paused for a lost login; its agent, blocked for that login, refused it,
// and the round ended blocked: the PR needed attention, and people read
// "failed" on it. A judge that refuses its prompt for its login ends the
// round as a login pause. The refusal proves no failed call, only a screen
// that may be older than the login, so the pause is not a proven one (which
// would hold the kind until its login file changes).
func TestAJudgePromptRefusedForItsLoginWaitsForTheLogin(t *testing.T) {
	e := newEnv(t)
	e.ag.blocked[agents.RoleJudge] = 1
	e.ag.loginGone = map[agents.Role]bool{agents.RoleJudge: true}
	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	wantLoginWait(t, e, res, false)
}

// While the judge's kind is paused for a login, whatever its agent fails on
// is that login: a refused prompt, a turn that timed out, a lost session, a
// turn that ended with nothing. Each ends the round as a login pause. With
// no such pause each keeps its own outcome.
func TestAJudgesFailureWhileItsKindWaitsForALoginIsThatWait(t *testing.T) {
	loseSession := func(f *fakeAgents, run store.Run, _ string) error {
		s, err := f.st.LiveSessionByPRRole(context.Background(), run.PRID, run.Role)
		if err != nil {
			return err
		}
		return f.st.TransitionSession(context.Background(), s.ID, []string{store.SessionLive}, store.SessionLost, nil)
	}
	for name, c := range map[string]struct {
		set   func(e *env)
		other string
	}{
		"its prompt refused":    {func(e *env) { e.ag.blocked[agents.RoleJudge] = 1 }, OutcomeBlocked},
		"its turn timed out":    {func(e *env) { e.ag.behaviors[agents.RoleJudge] = []behavior{hang()} }, OutcomeTimeout},
		"its session lost":      {func(e *env) { e.ag.behaviors[agents.RoleJudge] = []behavior{loseSession} }, OutcomeError},
		"its turn left nothing": {func(e *env) { e.ag.behaviors[agents.RoleJudge] = []behavior{endSilently()} }, OutcomeNeedsAttention},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			c.set(e)
			loginPausedFor(e, agents.KindCodex)
			res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
			if err != nil {
				t.Fatalf("RunRound: %v", err)
			}
			wantLoginWait(t, e, res, false)
		})
		t.Run(name+", another kind paused", func(t *testing.T) {
			e := newEnv(t)
			c.set(e)
			loginPausedFor(e, "droid")
			res, _ := e.r.RunRound(e.ctx, e.input(KindInitial))
			if res.Outcome != c.other || res.Pause != nil {
				t.Fatalf("result = %+v, want %s and no pause", res, c.other)
			}
		})
	}
}

// What the judge itself reports is no failure of its agent: its result
// stands while its kind waits for a login.
func TestAJudgesOwnResultStandsWhileItsKindWaitsForALogin(t *testing.T) {
	e := newEnv(t)
	loginPausedFor(e, agents.KindCodex)
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(515, "COMMENTED", "COMMENT").behavior(t)}
	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil || res.Outcome != OutcomePosted || res.Pause != nil {
		t.Fatalf("result = %+v, %v; want the posted review", res, err)
	}
}

// A reviewer that refuses its prompt for its login is reported logged out,
// not on a dialog; the judge, of another kind, goes on without it. Its
// refusal is marked as no proof (Unsent) and pauses no kind at once.
func TestAReviewerPromptRefusedForItsLoginIsNoDialog(t *testing.T) {
	for _, paused := range []bool{false, true} {
		e := newEnv(t)
		e.ag.blocked[agents.RoleClaude] = 1
		if paused {
			loginPausedFor(e, agents.KindClaude)
		} else {
			e.ag.loginGone = map[agents.Role]bool{agents.RoleClaude: true}
		}
		e.r.OnPause = func(_ context.Context, p Pause) { t.Errorf("a refused prompt paused %s at once", p.Tool) }
		e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(515, "COMMENTED", "COMMENT").behavior(t)}
		res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
		if err != nil || res.Outcome != OutcomePosted {
			t.Fatalf("result = %+v, %v", res, err)
		}
		if rep := res.Reports[agents.RoleClaude]; rep.Status != string(agents.HealthLoginRequired) || !rep.Unsent {
			t.Fatalf("claude report = %+v, want %s, unsent", rep, agents.HealthLoginRequired)
		}
		subs := e.ag.submitsFor(agents.RoleJudge)
		if len(subs) == 0 || !strings.Contains(subs[len(subs)-1].Text, "claude-review: missing (login_required)") {
			t.Errorf("the judge was not told the reviewer is logged out")
		}
	}
}
