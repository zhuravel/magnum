package engine

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// alertsOn are the keys of the phone's alerts whose cause stands.
func (h *harness) alertsOn() (out []string) {
	h.t.Helper()
	rows, err := h.st.KVValues(h.ctx, kvPhoneAlert("*"))
	if err != nil {
		h.t.Fatal(err)
	}
	for _, k := range slices.Sorted(maps.Keys(rows)) {
		if row := h.e.phoneRow(h.ctx, k); row.Entry.Ended.IsZero() {
			out = append(out, row.Key)
		}
	}
	return out
}

// One expired login is one message, however many rounds and agents wait for
// it: the round that lost it (its judge's pause and a reviewer's report both
// name the kind; its judge sits on the login error) and the PR in line
// behind it are in no needs_attention, and owe the phone nothing of their own. The
// login's return ends the alert.
func TestOneExpiredLoginIsOneMessageAndItsRoundsAreNoAlert(t *testing.T) {
	h := newHarness(t)
	h.e.cfg.Nudge.QuietHours = ""
	pushed := h.phone()
	pr := h.queuedPR(2, "b1")
	gone := true
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if !gone {
			return posted(in.TargetSHA, 0), nil
		}
		h.ag.mu.Lock()
		h.ag.loggedOut = map[string]bool{agents.KindCodex: true}
		h.ag.mu.Unlock()
		return pipeline.RoundResult{Outcome: pipeline.OutcomeLoginRequired, Round: 1, Error: "judge waits for the login of codex",
			Reports: map[agents.Role]pipeline.RoleReport{"codex-review": {Status: string(agents.HealthLoginRequired), Detail: "its login is gone"}},
			Pause:   &pipeline.Pause{Kind: string(agents.HealthLoginRequired), Tool: agents.KindCodex, Detail: "judge waits for the login of codex"}}, nil
	}
	h.advance(5 * time.Minute)
	h.tick()
	h.wantPushes(pushed, "as the login goes", 1)
	h.wantState(2, store.PRPaused)
	h.withSessionIDs(pr.ID)
	h.loginFailed(pr.ID, store.RoleJudge)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"}, prSpec{n: 3, head: "c1"})
	h.ticks(10)
	h.wantState(3, store.PRQueued)
	h.wantPushes(pushed, "with the login gone", 1)
	if got := pushed(); len(got) > 0 && !strings.Contains(got[0], "log in to codex: its login expired at ") {
		t.Errorf("said %q", got[0])
	}
	if got := h.alertsOn(); !slices.Equal(got, []string{"pause:codex"}) {
		t.Errorf("alerts %q, want the login's alone", got)
	}

	gone = false
	h.loginBack()
	h.ticks(10)
	h.wantState(2, store.PRReviewed)
	h.wantPushes(pushed, "with the login back", 1)
	if got := h.alertsOn(); len(got) != 0 {
		t.Errorf("alerts %q with the login back", got)
	}
	if evs := h.events(store.EventPRNeedsAttention); len(evs) != 0 {
		t.Errorf("%s events = %+v, want none", store.EventPRNeedsAttention, evs)
	}
}

// An agent magnum could not replace (login.needs_person) is yours: its PR
// reaches the phone once, in fixed words, and is over once the agent is gone.
func TestAnAgentStuckOnItsLoginThatNeedsAPersonReachesThePhone(t *testing.T) {
	h := newHarness(t)
	h.e.cfg.Nudge.QuietHours = ""
	all := h.phone()
	pushed := func() []string { // the messages about the PR: the login's own repeat while the rig's 40 minutes pass
		return slices.DeleteFunc(all(), func(m string) bool { return strings.Contains(m, "log in to codex") })
	}
	_, judge := h.stuckRig()
	h.ag.mu.Lock()
	h.ag.replaceErr = errors.New("the pane did not close")
	h.ag.mu.Unlock()
	h.wantPushes(pushed, "with the login gone", 0)
	h.loginBack()
	h.ticks(3)
	h.restartDaemon()
	h.ticks(10)
	h.wantState(2, store.PRNeedsAttention)
	if n := len(h.events(eventLoginNeedsPerson)); n != 1 {
		t.Fatalf("%d %s events, want 1", n, eventLoginNeedsPerson)
	}
	h.wantPushes(pushed, "with an agent only you can end", 1)
	if got := pushed(); len(got) == 1 && !strings.HasSuffix(got[0], "needs you: an agent of its last round is stuck") {
		t.Errorf("said %q", got[0])
	}
	if got := h.alertsOn(); !slices.Equal(got, []string{"talkable/talkable#2"}) {
		t.Errorf("alerts %q, want the PR's alone", got)
	}

	h.ag.mu.Lock()
	h.ag.onLogin = nil
	h.ag.mu.Unlock()
	if err := h.st.TransitionSession(h.ctx, judge.ID, []string{store.SessionLive}, store.SessionClosed, nil); err != nil {
		t.Fatal(err)
	}
	h.ticks(3)
	h.wantPushes(pushed, "with the agent gone", 1)
	if got := h.alertsOn(); len(got) != 0 {
		t.Errorf("alerts %q with the agent gone", got)
	}
}

// A PR an older build parked for a login that is back goes in line in the
// same check, before the phone looks at what stands: nobody is told of it.
func TestAPRParkedForALoginThatIsBackIsNoAlert(t *testing.T) {
	h := newHarness(t)
	h.e.cfg.Nudge.QuietHours = ""
	pushed := h.phone()
	h.reviewedPR(2, "b1")
	h.pushB2()
	h.parkedOn(pipeline.OutcomeBlocked, blockedOnLogin)
	h.startup()
	h.tick()
	if len(h.events(eventLoginBack)) != 1 {
		t.Fatalf("the PR is %s, want it back in line", h.pr(2).State)
	}
	h.wantPushes(pushed, "back in line", 0)
}
