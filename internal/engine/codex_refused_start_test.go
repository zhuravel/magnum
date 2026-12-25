package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// nestedRefusal is the refusal a Codex judge's session holds that no read
// of its turn's end saw: its helper's own helper refused (the T6 review's
// probe A), or a helper refused after the turn's end was read.
var nestedRefusal = agents.TurnError{Message: "This content was flagged for possible cybersecurity risk.",
	Info: agents.CodexCyberPolicy, Helper: "019a0c0d-0000-7000-8000-0000000000e2"}

// refuseSession has PR n's newest session of role hold Codex's refusal te
// (what agents' SessionRefusal reads in its rollouts), and returns it.
func (h *harness) refuseSession(n int, role string, te agents.TurnError) store.Session {
	h.t.Helper()
	ss := roleSessions(h, n, role)
	if len(ss) == 0 {
		h.t.Fatalf("PR #%d has no %s session", n, role)
	}
	s := ss[len(ss)-1]
	h.ag.mu.Lock()
	if h.ag.refusals == nil {
		h.ag.refusals = map[int64]agents.TurnError{}
	}
	h.ag.refusals[s.ID] = te
	h.ag.mu.Unlock()
	return s
}

// failRefusalReads has prRefusal's read named read ("sessions",
// "cleared") fail with a store error (refusalFault), and returns its lift.
func (h *harness) failRefusalReads(read string) func() {
	h.t.Helper()
	h.e.flagMu.Lock()
	h.e.refusalFault = func(r string) error {
		if r == read {
			return errors.New("database is locked")
		}
		return nil
	}
	h.e.flagMu.Unlock()
	return func() {
		h.e.flagMu.Lock()
		h.e.refusalFault = nil
		h.e.flagMu.Unlock()
	}
}

// codexStarts are the starts of a Codex role among starts (agentStarts).
func codexStarts(h *harness, starts []string) []string {
	return slices.DeleteFunc(slices.Clone(starts), func(s string) bool {
		role, _, _ := strings.Cut(s, ":")
		i := slices.IndexFunc(h.cfg.Roles, func(r config.Role) bool { return r.Name == role })
		return i < 0 || h.cfg.Roles[i].AgentKind() != config.KindCodex
	})
}

// wantRefusedSetup checks that PR #2's re-review of b2 (pushed after
// rounds rounds) never reached the pipeline and started no Codex agent
// (starts: the agent starts since the push), and that the PR is flagged for
// the refusal of its judge's session: never reviewed again (no fallback
// judge), the refusal its last error, naming the helper.
func wantRefusedSetup(t *testing.T, h *harness, rounds int, starts []string) {
	t.Helper()
	if n := len(h.rd.all()); n != rounds {
		t.Fatalf("rounds = %d, want %d: the re-review ends in its setup", n, rounds)
	}
	if got := codexStarts(h, starts); len(got) != 0 {
		t.Fatalf("Codex starts %v after the refusal, want none", got)
	}
	pr := h.wantState(2, store.PRIneligible)
	if !strings.Contains(deref(pr.LastError), "Codex refused the review") || !strings.Contains(deref(pr.SkipReason), "Codex flagged") {
		t.Fatalf("PR last_error %q, skip_reason %q", deref(pr.LastError), deref(pr.SkipReason))
	}
	f, ok := h.flagOf(2)
	if !ok || f.Kind != config.KindCodex || f.Role != store.RoleJudge || !strings.Contains(f.Detail, nestedRefusal.Helper) ||
		f.By != "a round's setup" || f.Head != "b2" {
		t.Fatalf("flag = %+v, %v; want the judge's session's refusal at b2, naming its helper, set by the round's setup", f, ok)
	}
	if !h.hasEvent("pr:talkable/talkable#2", "pr.codex_flagged") {
		t.Error("no pr.codex_flagged event")
	}
	h.wantToasts(flagToast, 1)
}

// pushB2 pushes b2 to the reviewed PR #2 and runs the ticks its re-review
// takes (the push, then the quiet period), the agent starts counted from
// the push on.
func pushB2(h *harness) []string {
	h.t.Helper()
	h.ag.mu.Lock()
	h.ag.efforts = nil
	h.ag.mu.Unlock()
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
	h.tick()
	h.advance(5 * time.Minute)
	h.tick()
	return agentStarts(h)
}

// The T6 review's P2-1: a Codex judge's session holds a refusal no read
// of its turn's end saw, and the judge is renewed before it gets another
// text, which would have read it (agents' typeText). A cold judge is quit
// to start fresh after judge_fresh_after: the PR's Codex sessions are read
// first, in any state, so the round ends in its setup as refused, the judge
// is never quit nor started on Codex again, and the PR is flagged.
func TestAColdJudgeWhoseSessionHoldsARefusalStartsNoCodexSession(t *testing.T) {
	h := newHarness(t, noFallback)
	h.reviewedPR(2, "b1")
	h.refuseSession(2, store.RoleJudge, nestedRefusal)
	h.advance(30 * time.Minute)
	judgeTurnEnded(h, 2, h.clock.Now().Add(5*time.Minute-100*time.Minute))
	starts := pushB2(h)
	wantRefusedSetup(t, h, 1, starts)
	if slices.Contains(h.ag.all(), fmt.Sprintf("quit:%d:%s", h.pr(2).ID, store.RoleJudge)) {
		t.Fatalf("calls %v: want the refused judge read before any quit", h.ag.all())
	}
	if evs := approvalEvents(t, h, 2, "round.judge_fresh_cold"); len(evs) != 0 {
		t.Fatalf("round.judge_fresh_cold events %+v: the judge is not renewed", evs)
	}
}

// A judge's session that served its max_session_rounds is renewed: a live
// one quit, a parked one never resumed. The PR's Codex sessions are read
// first: a refusal in the old session ends the round in its setup as
// refused, no Codex session starts, and the PR is flagged.
func TestARotationOfASessionThatHoldsARefusalStartsNoCodexSession(t *testing.T) {
	storetest.Parallel(t)
	for _, parked := range []bool{false, true} {
		name := map[bool]string{false: "a live session", true: "a parked session"}[parked]
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, noFallback)
			h.reviewedPR(2, "b1")
			servedRounds(h, 2, store.RoleJudge, "uuid-judge", 6, true)
			h.refuseSession(2, store.RoleJudge, nestedRefusal)
			if parked {
				parkSessions(h, 2)
				h.ag.mu.Lock()
				h.ag.resumeIDs = map[agents.Role]string{agents.RoleJudge: "uuid-judge", agents.RoleClaude: "uuid-claude"}
				h.ag.mu.Unlock()
			}
			h.advance(30 * time.Minute)
			wantRefusedSetup(t, h, 1, pushB2(h))
			if slices.Contains(h.ag.all(), fmt.Sprintf("quit:%d:%s", h.pr(2).ID, store.RoleJudge)) {
				t.Fatalf("calls %v: want the refused judge read before any quit", h.ag.all())
			}
		})
	}
}

// A Codex role that starts on a PR, resumed or fresh, reads the PR's Codex
// sessions first: a parked judge whose session holds a refusal is not
// resumed, and a refusal the read before a resume did not see yet stops the
// fresh start after that resume failed. Either way no Codex session
// starts, and the PR is flagged.
func TestACodexStartReadsThePRsCodexSessionsFirst(t *testing.T) {
	storetest.Parallel(t)
	t.Run("a resume", func(t *testing.T) {
		h := newHarness(t, noFallback)
		h.reviewedPR(2, "b1")
		h.refuseSession(2, store.RoleJudge, nestedRefusal)
		parkSessions(h, 2)
		h.ag.mu.Lock()
		h.ag.resumeIDs = map[agents.Role]string{agents.RoleJudge: "uuid-judge", agents.RoleClaude: "uuid-claude"}
		h.ag.mu.Unlock()
		h.advance(30 * time.Minute)
		wantRefusedSetup(t, h, 1, pushB2(h))
	})
	t.Run("a fresh start after a failed resume", func(t *testing.T) {
		h := newHarness(t, noFallback)
		h.reviewedPR(2, "b1")
		parkSessions(h, 2)
		h.ag.mu.Lock()
		h.ag.resumeIDs = map[agents.Role]string{agents.RoleJudge: "uuid-judge", agents.RoleClaude: "uuid-claude"}
		h.ag.failResume = true
		h.ag.onStart = func(role config.Role, resume string) {
			if role.Name == store.RoleJudge && resume != "" { // written after the read before the resume
				h.refuseSession(2, store.RoleJudge, nestedRefusal)
			}
		}
		h.ag.mu.Unlock()
		h.advance(30 * time.Minute)
		before := len(h.ag.all())
		starts := pushB2(h)
		judge := fmt.Sprintf("start:%d:%s:", h.pr(2).ID, store.RoleJudge)
		if got := slices.DeleteFunc(h.ag.all()[before:], func(c string) bool { return !strings.HasPrefix(c, judge) }); !slices.Equal(got, []string{judge + "uuid-judge"}) {
			t.Fatalf("judge starts %v, want the failed resume alone", got)
		}
		wantRefusedSetup(t, h, 1, starts)
	})
}

// A refusal in a Codex session of the PR from before its flag was cleared
// by hand (`magnum codex-flag clear`, the operator's word that Codex may
// review it again) stops no later start: the clear stands.
func TestARefusalFromBeforeAFlagsClearStopsNoStart(t *testing.T) {
	h := newHarness(t, noFallback)
	h.reviewedPR(2, "b1")
	h.refuseSession(2, store.RoleJudge, nestedRefusal)
	parkSessions(h, 2)
	h.advance(time.Minute)
	if err := h.st.SetKV(h.ctx, kvPRCodexFlagCleared(h.pr(2).ID), store.FormatTime(h.clock.Now())); err != nil {
		t.Fatal(err)
	}
	h.advance(30 * time.Minute)
	starts := pushB2(h)
	if n := len(h.rd.all()); n != 2 {
		t.Fatalf("rounds = %d, want the re-review", n)
	}
	if !slices.ContainsFunc(starts, func(s string) bool { return strings.HasPrefix(s, "codex-judge:") && strings.HasSuffix(s, ":") }) {
		t.Fatalf("starts %v, want a fresh Codex judge", starts)
	}
	if _, ok := h.flagOf(2); ok {
		t.Fatal("the PR is flagged again by a refusal from before its clear")
	}
}

// The T6 fix-1 review's P3-1: after the PR's flag was cleared by hand, a
// Codex role whose conversation to resume holds the refusal from before the
// clear starts fresh and never resumes it: the clear lets Codex work on the
// PR again, but never in the conversation it refused. The Claude role still
// resumes its own, and nothing flags the PR again.
func TestAClearedPRsRefusedConversationIsNeverResumed(t *testing.T) {
	h := newHarness(t, noFallback)
	h.reviewedPR(2, "b1")
	s := h.refuseSession(2, store.RoleJudge, nestedRefusal)
	if err := h.st.UpdateSession(h.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", "uuid-judge") }); err != nil {
		t.Fatal(err)
	}
	parkSessions(h, 2)
	h.ag.mu.Lock()
	h.ag.resumeIDs = map[agents.Role]string{agents.RoleJudge: "uuid-judge", agents.RoleClaude: "uuid-claude"}
	h.ag.mu.Unlock()
	h.advance(time.Minute)
	if err := h.st.SetKV(h.ctx, kvPRCodexFlagCleared(h.pr(2).ID), store.FormatTime(h.clock.Now())); err != nil {
		t.Fatal(err)
	}
	h.advance(30 * time.Minute)
	starts := pushB2(h)
	if n := len(h.rd.all()); n != 2 {
		t.Fatalf("rounds = %d, want the re-review", n)
	}
	var judge []string
	for _, st := range starts {
		if strings.HasPrefix(st, store.RoleJudge+":") {
			judge = append(judge, st)
		}
	}
	if len(judge) != 1 || !strings.HasSuffix(judge[0], ":") {
		t.Fatalf("judge starts %v, want one fresh start, never the refused conversation", judge)
	}
	if !slices.ContainsFunc(starts, func(st string) bool {
		return strings.HasPrefix(st, "claude-review:") && strings.HasSuffix(st, ":uuid-claude")
	}) {
		t.Fatalf("starts %v, want claude-review resumed in its own conversation", starts)
	}
	if _, ok := h.flagOf(2); ok {
		t.Fatal("the PR is flagged again by a refusal from before its clear")
	}
}

// The T6 fix-1 review's P3-2: each round's setup reads the PR's Codex
// sessions for a Codex role whose session is live too. With two Codex
// agent roles live (codex-review an agent), a refusal in one keeps the
// next round from typing into the other: the round ends in its setup,
// refused, nothing starts on Codex, and the PR is flagged.
func TestARoundsSetupReadsTheCodexSessionsForALiveRole(t *testing.T) {
	h := newHarness(t, noFallback, codexAgentReview)
	h.reviewedPR(2, "b1")
	if h.liveSessionOf(h.pr(2).ID, "codex-review").ID == 0 || h.liveSessionOf(h.pr(2).ID, store.RoleJudge).ID == 0 {
		t.Fatal("want codex-review and the judge live after the first round")
	}
	h.refuseSession(2, "codex-review", nestedRefusal)
	starts := pushB2(h)
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("rounds = %d, want the re-review ended in its setup", n)
	}
	if got := codexStarts(h, starts); len(got) != 0 {
		t.Fatalf("Codex starts %v after the refusal, want none", got)
	}
	if f, ok := h.flagOf(2); !ok || f.Role != "codex-review" || f.By != "a round's setup" || f.Head != "b2" {
		t.Fatalf("flag = %+v, %v; want codex-review's refusal, set by the round's setup at b2", f, ok)
	}
}

// With a fallback judge (the built-in claude-judge), a refusal the setup
// read flags the PR as a refused round does, and the PR goes back in line:
// its next round runs without Codex's roles, with the fallback as judge,
// and the fallback's start reads nothing (only a Codex role's start does).
func TestASetupRefusalHandsThePRToTheFallbackJudge(t *testing.T) {
	h := fallbackHarness(t)
	h.reviewedPR(2, "b1")
	h.refuseSession(2, store.RoleJudge, nestedRefusal)
	parkSessions(h, 2)
	h.ag.mu.Lock()
	h.ag.resumeIDs = map[agents.Role]string{agents.RoleJudge: "uuid-judge", agents.RoleClaude: "uuid-claude"}
	h.ag.mu.Unlock()
	h.advance(30 * time.Minute)
	starts := pushB2(h)
	if got := codexStarts(h, starts); len(got) != 0 || len(h.rd.all()) != 1 {
		t.Fatalf("Codex starts %v, rounds %d: want the re-review ended in its setup", got, len(h.rd.all()))
	}
	if f, ok := h.flagOf(2); !ok || f.Fallback != "claude-judge" {
		t.Fatalf("flag = %+v, %v; want claude-judge as the fallback", f, ok)
	}
	h.wantState(2, store.PRRereviewPending)
	h.ag.mu.Lock()
	h.ag.efforts = nil
	h.ag.mu.Unlock()
	h.advance(35 * time.Minute)
	h.tick()
	if n := len(h.rd.all()); n != 2 {
		t.Fatalf("rounds = %d, want the fallback's round", n)
	}
	in := h.rd.all()[1]
	if names := roleNames(in.Roles); !slices.Contains(names, "claude-judge") || slices.Contains(names, "codex-judge") {
		t.Fatalf("the fallback round's roles %v, want claude-judge and no Codex judge", names)
	}
	if got := codexStarts(h, agentStarts(h)); len(got) != 0 {
		t.Fatalf("Codex starts %v in the fallback's round, want none", got)
	}
	h.wantState(2, store.PRReviewed)
}

// The T6 fix-1 review's P3-4 on the review side: a read of one of the
// PR's Codex sessions that cannot tell (agents' SessionRefusal's error: a
// rollout that cannot be read) is never clear. The round's setup starts no
// Codex role, the judge's live session getting no text, flags nothing, and
// says why; once the session reads again, the PR's re-review runs.
func TestAnUnknownReadOfACodexSessionStartsNoCodexRole(t *testing.T) {
	h := newHarness(t, noFallback)
	h.reviewedPR(2, "b1")
	ss := roleSessions(h, 2, store.RoleJudge)
	h.ag.mu.Lock()
	h.ag.unread = map[int64]error{ss[len(ss)-1].ID: errors.New("read the Codex rollout rollout-x.jsonl: permission denied")}
	h.ag.mu.Unlock()
	starts := pushB2(h)
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("rounds = %d, want the re-review ended in its setup", n)
	}
	if got := codexStarts(h, starts); len(got) != 0 {
		t.Fatalf("Codex starts %v with the judge's session unread, want none", got)
	}
	if f, ok := h.flagOf(2); ok {
		t.Fatalf("flag = %+v: an unknown read flags nothing", f)
	}
	if pr := h.pr(2); !strings.Contains(deref(pr.LastError), "permission denied") {
		t.Fatalf("PR %s, last error %q; want the unread rollout named", pr.State, deref(pr.LastError))
	}
	h.ag.mu.Lock()
	h.ag.unread = nil
	h.ag.mu.Unlock()
	for range 6 {
		h.advance(10 * time.Minute)
		h.tick()
	}
	if n := len(h.rd.all()); n != 2 {
		t.Fatalf("rounds = %d once the session reads again, want the re-review", n)
	}
}

// The same for a cleared PR's conversation to resume (resumeHoldsRefusal):
// the clear lets prRefusal pass over the judge's session from before it,
// but a read of the conversation to resume that cannot tell is never
// clear, so the round's setup starts no Codex role and flags nothing.
func TestAClearedPRsConversationThatCannotBeReadIsNoResume(t *testing.T) {
	h := newHarness(t, noFallback)
	h.reviewedPR(2, "b1")
	ss := roleSessions(h, 2, store.RoleJudge)
	s := ss[len(ss)-1]
	if err := h.st.UpdateSession(h.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", "uuid-judge") }); err != nil {
		t.Fatal(err)
	}
	parkSessions(h, 2)
	h.ag.mu.Lock()
	h.ag.resumeIDs = map[agents.Role]string{agents.RoleJudge: "uuid-judge", agents.RoleClaude: "uuid-claude"}
	h.ag.unread = map[int64]error{s.ID: errors.New("read the Codex rollout rollout-x.jsonl: permission denied")}
	h.ag.mu.Unlock()
	h.advance(time.Minute)
	if err := h.st.SetKV(h.ctx, kvPRCodexFlagCleared(h.pr(2).ID), store.FormatTime(h.clock.Now())); err != nil {
		t.Fatal(err)
	}
	h.advance(30 * time.Minute)
	starts := pushB2(h)
	if got := codexStarts(h, starts); len(got) != 0 {
		t.Fatalf("Codex starts %v with the conversation to resume unread, want none", got)
	}
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("rounds = %d, want the re-review ended in its setup", n)
	}
	if f, ok := h.flagOf(2); ok {
		t.Fatalf("flag = %+v: an unknown read flags nothing", f)
	}
	if pr := h.pr(2); !strings.Contains(deref(pr.LastError), "permission denied") {
		t.Fatalf("PR %s, last error %q; want the unread rollout named", pr.State, deref(pr.LastError))
	}
}

// The T6 fix-5 review's P3-1, its probe E1 as a test of the words: #2 is
// stacked on #1, whose flag reaches #2 through the factory's links, and #1's
// codex-judge session holds a refusal. `magnum codex-flag clear #2` passes
// over #1's flag, but the agents manager's gate still refuses Codex on #2's
// work for #1's session, and the clear's answer says so (it reads the gate
// once after its write) instead of "magnum reviews it again" alone. The
// round's setup that the gate then refuses flags #2 in words that name
// where the session is (the flag's detail, the setup_refused event, the
// PR's last error): "codex-judge of talkable/talkable#1, which a stack links
// to it", never as a refusal of #2's own judge; the next round goes on with
// the fallback judge, and no other setup is refused.
func TestAClearOverALinkedRefusalSaysTheGateStillRefusesAndTheFlagNamesWhere(t *testing.T) {
	const where = "codex-judge of talkable/talkable#1, which a stack links to it"
	h, fx := linkHarness(t)
	fx.pair("PR-12968", "PR-12969")
	h.reviewedPR(2, "b1")
	s1, err := h.st.CreateSession(h.ctx, store.Session{PRID: h.pr(1).ID, Role: "codex-judge", AgentKind: new(agents.KindCodex),
		SessionID: new("019a0c0d-0000-7000-8000-0000000000b7"), State: store.SessionClosed})
	if err != nil {
		t.Fatal(err)
	}
	h.rawFlag(1)
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2"})
	h.wantLinkFlag(2, "talkable/talkable#1")
	h.advance(time.Minute)
	refused := &agents.RefusedError{Session: s1.ID, Role: s1.Role, End: nestedRefusal, Registry: "magnum's registry",
		Linked: "talkable/talkable#1"}
	gateReads := 0
	h.ag.mu.Lock()
	h.ag.workRefusal = func(prID int64) error {
		gateReads++
		if prID != h.pr(2).ID {
			t.Errorf("the gate read row %d, want #2's", prID)
		}
		return refused
	}
	h.ag.mu.Unlock()
	id := h.enqueue(ReqCodexFlag, CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, Clear: true})
	h.handle()
	answer := store.Deref(h.request(id).Result)
	if gateReads != 1 || !strings.Contains(answer, "cleared the Codex flag of talkable/talkable#2") ||
		!strings.Contains(answer, "magnum reviews it again (now rereview_pending), but the gate still finds a Codex refusal in "+where+
			": Codex stays off it, and its next Codex start flags it again") {
		t.Fatalf("the clear's answer %q (%d gate reads), want it to say the gate still refuses on %s", answer, gateReads, where)
	}
	parkSessions(h, 2)
	starts := 0
	h.ag.mu.Lock()
	h.ag.startErr = func(pr store.PR, role config.Role, pane string) error {
		if role.AgentKind() != config.KindCodex {
			return nil
		}
		starts++
		return refused
	}
	h.ag.mu.Unlock()
	h.advance(30 * time.Minute)
	h.tick()
	f, ok := h.flagOf(2)
	if !ok || f.Role != "codex-judge" || !strings.HasPrefix(f.Detail, where+": ") || f.By != "a round's setup" {
		t.Fatalf("#2's flag = %+v, %v; want a round setup's flag whose detail starts with %q", f, ok, where)
	}
	if flags := h.events("pr.codex_flagged"); !strings.Contains(flags[len(flags)-1].Message, "("+where+")") {
		t.Fatalf("pr.codex_flagged events %+v, want the last to name %s", flags, where)
	}
	evs := h.events("engine.setup_refused")
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "round setup: "+where+" holds a Codex refusal") {
		t.Fatalf("setup_refused events %+v, want one naming %s", evs, where)
	}
	for range 4 {
		h.advance(35 * time.Minute)
		h.tick()
	}
	if starts != 1 || len(h.events("engine.setup_refused")) != 1 {
		t.Fatalf("%d Codex starts, %d refused setups; want one of each: the fallback judge takes the next rounds", starts,
			len(h.events("engine.setup_refused")))
	}
	rounds := h.rd.all()
	if len(rounds) < 2 || slices.Contains(roleNames(rounds[len(rounds)-1].Roles), "codex-judge") {
		t.Fatalf("rounds %d, the last's roles %v; want a later round without codex-judge", len(rounds), roleNames(rounds[len(rounds)-1].Roles))
	}
}
