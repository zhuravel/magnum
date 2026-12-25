package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// blockedOnLogin is how a round ended on 2026-12-24 whose judge refused its
// prompt over its lost login: the refusal as the pane's bridge words it.
var blockedOnLogin = "prompt the judge: " + agents.ErrBlocked.Error() + ": agent mg-t-2-judge is blocked (auth)"

// loginGone loses kind's login: its login check fails, the kind pauses for
// it, and the live agents of roles show the login error.
func (h *harness) loginGone(kind string, roles ...string) {
	h.t.Helper()
	h.ag.mu.Lock()
	h.ag.loggedOut = map[string]bool{kind: true}
	h.ag.onLogin = map[string]bool{}
	for _, r := range roles {
		h.ag.onLogin[r] = true
	}
	h.ag.mu.Unlock()
	h.e.PauseTool(h.ctx, pipeline.Pause{Kind: string(agents.HealthLoginRequired), Tool: kind, Detail: "the login check failed"})
	if !h.e.LoginPaused(h.ctx, kind) {
		h.t.Fatalf("%s is not paused for its login", kind)
	}
}

// loginBack gives every kind its login back, which the next tick's login
// check sees.
func (h *harness) loginBack() {
	h.ag.mu.Lock()
	h.ag.loggedOut = nil
	h.ag.mu.Unlock()
	h.advance(2 * time.Minute)
}

// loginFailed records that the live agents of roles ended their last turn on
// the login now (LoginStuck's proof), and shows them blocked there.
func (h *harness) loginFailed(prID int64, roles ...string) {
	h.t.Helper()
	h.ag.mu.Lock()
	h.ag.onLogin, h.ag.loginEnds = map[string]bool{}, map[string]time.Time{}
	for _, r := range roles {
		h.ag.onLogin[r], h.ag.loginEnds[r] = true, h.clock.Now()
	}
	h.ag.mu.Unlock()
	for _, r := range roles {
		h.agentStatus(prID, r, herdr.StatusBlocked)
	}
	h.advance(time.Second)
}

// parkedOn leaves PR #2 in needs_attention of kind with the error msg, as a
// round's end does.
func (h *harness) parkedOn(kind, msg string) store.PR {
	h.t.Helper()
	pr := h.pr(2)
	if err := h.st.TransitionPR(h.ctx, pr.ID, []string{pr.State}, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", msg) }); err != nil {
		h.t.Fatal(err)
	}
	h.e.setKV(h.ctx, KVPRAttention(pr.ID), kind)
	h.e.recordAttentionRun(h.ctx, pr.ID, h.e.runFingerprint())
	return h.pr(2)
}

// The stale-agent look took an agent on its login error for one on a dialog
// and raised its PR to needs_attention. Such an agent waits for a login:
// the PR stays in line behind the pause of the agent's kind, however long
// it lasts, and nothing is typed. TestAnAgentOnADialog… keeps the rule for
// a real dialog.
func TestAnAgentOnItsLoginErrorNeverRaisesItsPR(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	pr, _, ended := h.staleRig()
	h.agentStatus(pr.ID, "claude-simplify", herdr.StatusBlocked)
	h.loginGone(agents.KindClaude, "claude-simplify")
	h.pushB2()
	for _, after := range []time.Duration{staleBusyAfter + time.Minute, time.Hour, 3 * time.Hour} {
		h.at(ended.Add(after))
		h.tick()
		h.wantState(2, store.PRRereviewPending)
	}
	if evs := h.events(eventBusyStale); len(evs) != 0 {
		t.Fatalf("%s events = %+v, want none", eventBusyStale, evs)
	}
	if w, ok := h.waitOf(2); !ok || w.Reason != WaitKind || w.Subject != agents.KindClaude {
		t.Fatalf("the PR's wait = %+v, want the pause of %s", w, agents.KindClaude)
	}
	if keys := kh.all(); len(keys) != 0 || h.staleTells() != 0 {
		t.Fatalf("typed to an agent on its login error: %v", keys)
	}
}

// Agents of rounds that ended sat on their login error for ever: a changed
// login marked them, but a blocked agent never parked, and one whose
// login came back with the same account was not even marked. The end of the
// login pause restarts each, blocked or at rest, and the PR's round then
// runs with no command of a person's.
func TestAnAgentOnItsLoginErrorRestartsWhenTheLoginIsBack(t *testing.T) {
	storetest.Parallel(t)
	for _, c := range []struct {
		name    string
		status  herdr.Status
		changed bool
	}{
		{"blocked, the same account", herdr.StatusBlocked, false},
		{"at rest, the same account", herdr.StatusIdle, false},
		{"blocked, another account", herdr.StatusBlocked, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, fl := newLoginHarness(t)
			fl.set(loginOld, h.clock.Now().Add(-time.Hour))
			pr := h.reviewedPR(2, "b1")
			h.withSessionIDs(pr.ID)
			judge := h.liveSessionOf(pr.ID, store.RoleJudge)
			h.loginGone(agents.KindCodex, store.RoleJudge)
			h.loginFailed(pr.ID, store.RoleJudge)
			h.agentStatus(pr.ID, store.RoleJudge, c.status)
			h.advance(40 * time.Minute) // past min_rereview_interval
			h.pushB2()
			before := len(h.rd.all())
			h.advance(20 * time.Minute)
			h.tick()
			if st := h.sessionState(judge.ID); st != store.SessionLive || len(h.rd.all()) != before {
				t.Fatalf("while the login is gone: the judge is %s, %d rounds started", st, len(h.rd.all())-before)
			}

			if c.changed {
				changeLogin(h, fl, loginNew)
			}
			h.loginBack()
			for range 3 {
				h.tick()
				h.advance(time.Minute)
			}
			if st := h.sessionState(judge.ID); st != store.SessionParked {
				t.Fatalf("the judge is %s after its login came back, want parked", st)
			}
			h.wantState(2, store.PRReviewed)
			if got := deref(h.pr(2).ReviewedSHA); got != "b2" {
				t.Fatalf("reviewed %q, want the round of b2 to have run by itself", got)
			}
		})
	}
}

// A pinned PR's sessions are the operator's: magnum restarts none, and no
// round prompts the one on its login error, which would only refuse and
// pause the kind again, each minute.
func TestAPinnedPRsAgentOnItsLoginErrorHoldsItsRound(t *testing.T) {
	h := newHarness(t)
	pr := h.reviewedPR(2, "b1")
	h.withSessionIDs(pr.ID)
	judge := h.liveSessionOf(pr.ID, store.RoleJudge)
	h.agentStatus(pr.ID, store.RoleJudge, herdr.StatusBlocked)
	h.ag.mu.Lock()
	h.ag.onLogin = map[string]bool{store.RoleJudge: true}
	h.ag.mu.Unlock()
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("pinned", true) }); err != nil {
		t.Fatal(err)
	}
	h.advance(40 * time.Minute)
	h.pushB2()
	before := len(h.rd.all())
	h.advance(10 * time.Minute) // past the push quiet period, before loginNeedsAfter
	h.tick()
	if st := h.sessionState(judge.ID); st != store.SessionLive || len(h.rd.all()) != before {
		t.Fatalf("the pinned PR's judge is %s, %d rounds started, want it live and none", st, len(h.rd.all())-before)
	}
	if w, _ := h.waitOf(2); !strings.Contains(w.Detail, "login error") {
		t.Fatalf("the PR's wait = %+v, want the agent's login error", w)
	}
}

// A round whose agent failed for its lost login ended needs_attention
// ("blocked"), and its status comment said "failed". It pauses instead: a
// push meanwhile leaves it in line, no other round of the kind starts, the
// comment says in plain words what it waits for, and it goes on by itself.
func TestARoundThatLostItsLoginWaitsAndRunsByItself(t *testing.T) {
	h := newHarness(t, statusOn)
	h.queuedPR(7, statusHead)
	gone := true
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if !gone {
			return posted(in.PR.HeadSHA, 0), nil
		}
		return pipeline.RoundResult{Outcome: pipeline.OutcomeLoginRequired, Round: 1, Error: "judge waits for the login of codex: " + blockedOnLogin,
			Pause: &pipeline.Pause{Kind: string(agents.HealthLoginRequired), Tool: agents.KindCodex, Detail: "judge waits for the login of codex"}}, nil
	}
	h.ag.mu.Lock()
	h.ag.onLogin = map[string]bool{}
	h.ag.mu.Unlock()
	h.advance(5 * time.Minute)
	h.tick()
	h.ag.mu.Lock()
	h.ag.loggedOut = map[string]bool{agents.KindCodex: true}
	h.ag.mu.Unlock()
	h.wantState(7, store.PRPaused)
	h.tick()
	words := func() {
		t.Helper()
		body := h.statusComment(7).body
		if !strings.Contains(body, ": "+loginWaitWords) || strings.Contains(body, "fail") || strings.Contains(body, agents.KindCodex) {
			t.Fatalf("status comment:\n%s\nwant it to wait for the login, and no failure", body)
		}
	}
	words()

	before := len(h.rd.all())
	h.advance(2 * time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 7, head: statusPush})
	h.tick()
	h.advance(30 * time.Minute)
	h.tick()
	if st := h.pr(7).State; st != store.PRPaused && st != store.PRRereviewPending && st != store.PRQueued {
		t.Fatalf("after a push the PR is %s, want it in line", st)
	}
	if n := len(h.rd.all()) - before; n != 0 {
		t.Fatalf("%d rounds started while the login is gone", n)
	}
	words()

	gone = false
	h.loginBack()
	h.tick()
	h.wantState(7, store.PRReviewed)
	if evs := h.events(store.EventPRNeedsAttention); len(evs) != 0 {
		t.Fatalf("%s events = %+v, want none", store.EventPRNeedsAttention, evs)
	}
}

// The status comment names a login only where one is what a PR waits for:
// not for a usage limit's pause of the same kind, and not once the pause is
// over.
func TestTheStatusCommentNamesALoginWait(t *testing.T) {
	h := newHarness(t, statusOn)
	h.queuedPR(7, statusHead)
	h.loginGone(agents.KindCodex)
	h.advance(5 * time.Minute)
	h.tick()
	h.advance(2 * time.Minute)
	h.tick()
	if body := h.statusComment(7).body; !strings.Contains(body, ": "+loginWaitWords) {
		t.Fatalf("a PR in line behind a login pause reads:\n%s", body)
	}
	h.ag.mu.Lock()
	h.ag.loggedOut = nil
	h.ag.mu.Unlock()
	h.e.clearToolPause(h.ctx, agents.KindCodex)
	h.e.setToolPause(h.ctx, agents.KindCodex, string(agents.HealthUsageLimit), "You've hit your usage limit", h.clock.Now().Add(time.Hour))
	h.advance(2 * time.Minute)
	h.tick()
	h.advance(2 * time.Minute)
	h.tick()
	if body := h.statusComment(7).body; strings.Contains(body, "login") {
		t.Fatalf("a PR in line behind a usage limit reads:\n%s", body)
	}
}

// The merge line leads the same comment of an own PR: it does not say that
// magnum reviews now while the lines under it say that the review waits for
// a login.
func TestTheMergeLineOfARoundPausedForItsLoginSaysThatItWaits(t *testing.T) {
	h := mergeLineHarness(t)
	h.mergeReviewed(mergeOwn(statusHead), mergeResultOptional)
	pr := h.pr(7)
	pr.State, pr.LastError = store.PRPaused, new(pipeline.OutcomeLoginRequired+": judge waits for the login of "+agents.KindCodex)
	if got := h.mergeLineOfPR(pr); !strings.Contains(got, "waits in line") || strings.Contains(got, "Magnum reviews") {
		t.Fatalf("the merge line reads %q, want a review that waits", got)
	}
}

// PRs older builds parked because a login was gone go back in line once it
// is back, at a running daemon and at its start; one parked on a real
// dialog, or on a blocker its judge wrote, stays, and so does each while
// the login is gone.
func TestAPRParkedOnlyForALostLoginGoesBackInLine(t *testing.T) {
	storetest.Parallel(t)
	dialog := "prompt the judge: " + agents.ErrBlocked.Error()
	for _, c := range []struct {
		name  string
		kind  string
		msg   string
		login bool // the judge's session sits on its login error
		start bool // a daemon's start, with no pause on
		back  bool
	}{
		{"the refusal names the login", pipeline.OutcomeBlocked, blockedOnLogin, false, false, true},
		{"at the daemon's start", pipeline.OutcomeBlocked, blockedOnLogin, false, true, true},
		{"the judge's pane shows it", pipeline.OutcomeBlocked, dialog, true, false, true},
		{"a real dialog", pipeline.OutcomeBlocked, dialog, false, false, false},
		{"a blocker the judge wrote", pipeline.OutcomeBlocked, "the PR's login page is blocked (auth)", false, false, false},
		{"another attention", attention.KindFailed, blockedOnLogin, false, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			pr := h.reviewedPR(2, "b1")
			h.withSessionIDs(pr.ID)
			h.agentStatus(pr.ID, store.RoleJudge, herdr.StatusBlocked)
			h.pushB2()
			roles := []string{}
			if c.login {
				roles = append(roles, store.RoleJudge)
			}
			if c.start {
				h.parkedOn(c.kind, c.msg)
				h.startup()
			} else {
				h.loginGone(agents.KindCodex, roles...)
				h.parkedOn(c.kind, c.msg)
				h.advance(2 * time.Minute)
				h.tick()
				h.wantState(2, store.PRNeedsAttention)
				h.loginBack()
			}
			h.tick()
			evs := h.events(eventLoginBack)
			if got := h.pr(2).State; (got != store.PRNeedsAttention) != c.back || (len(evs) == 1) != c.back {
				t.Fatalf("the PR is %s, %s events %+v; want it back in line: %v", got, eventLoginBack, evs, c.back)
			}
		})
	}
}

// A PR the stale-agent look of an older build raised for an agent on its
// login error (agent_busy) goes back in line: the agent is on no dialog.
func TestAPRRaisedForAnAgentOnItsLoginErrorGoesBackInLine(t *testing.T) {
	h := newHarness(t)
	pr, _, ended := h.staleRig()
	h.agentStatus(pr.ID, "claude-simplify", herdr.StatusBlocked)
	h.pushB2()
	h.at(ended.Add(staleBusyAfter + time.Minute))
	h.tick()
	if kind, _ := h.kvOf(KVPRAttention(h.wantState(2, store.PRNeedsAttention).ID)); kind != attention.KindAgentBusy {
		t.Fatalf("a real dialog's attention is %q, want %q", kind, attention.KindAgentBusy)
	}
	h.loginGone(agents.KindClaude, "claude-simplify")
	h.advance(time.Minute)
	h.tick()
	h.wantState(2, store.PRRereviewPending)
}

// A drain for a reboot named an agent on its login error as one whose dialog
// a person must answer: it has none, so the drain names it for what it is.
func TestADrainAsksNobodyToAnswerALoginError(t *testing.T) {
	h := newHarness(t)
	pr := h.reviewedPR(2, "b1")
	h.agentStatus(pr.ID, store.RoleJudge, herdr.StatusBlocked)
	if got := h.e.blockedSessions(h.ctx); len(got) != 1 || !strings.Contains(got[0], "shows a dialog") {
		t.Fatalf("an agent on a dialog: %v, want its dialog named", got)
	}
	h.loginFailed(pr.ID, store.RoleJudge)
	if got := h.e.blockedSessions(h.ctx); len(got) != 1 || strings.Contains(got[0], "dialog") || !strings.Contains(got[0], "login error") {
		t.Fatalf("an agent on its login error: %v, want its login error named and no dialog", got)
	}
}

// The rounds ask the engine whether a kind waits for its login.
func TestTheRoundsReadTheLoginPause(t *testing.T) {
	h := newHarness(t)
	h.loginGone(agents.KindCodex)
	if h.e.LoginPaused(h.ctx, agents.KindClaude) {
		t.Fatal("another kind reads as paused for a login")
	}
	h.e.clearToolPause(h.ctx, agents.KindCodex)
	h.e.setToolPause(h.ctx, agents.KindCodex, string(agents.HealthUsageLimit), "limit", h.clock.Now().Add(time.Hour))
	if h.e.LoginPaused(h.ctx, agents.KindCodex) {
		t.Fatal("a usage limit reads as a lost login")
	}
}

// The daemon gives every pipeline the engine's answer: without it a round's
// judge that fails while its kind waits for a login ends the round failed.
func TestTheDaemonGivesItsPipelinesTheLoginPause(t *testing.T) {
	h := newHarness(t)
	r := &pipeline.Runner{}
	hookApp(&app.App{Pipeline: map[string]*pipeline.Runner{"example": r}}, h.e)
	h.loginGone(agents.KindCodex)
	if r.LoginPaused == nil || !r.LoginPaused(h.ctx, agents.KindCodex) || r.LoginPaused(h.ctx, agents.KindClaude) {
		t.Fatal("a pipeline does not read the engine's login pause")
	}
}
