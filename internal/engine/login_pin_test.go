package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// A round that paused for its login, its PR pinned or its slot held, waited
// for ever without a word once the login was back, while the PR's comment
// said that it would run by itself. It asks once, names what keeps the agent
// and the command that ends it, no word says any more that a login is
// missing, and with the pin gone the agent is replaced and the round follows.
func TestAPausedRoundBehindAPinAsksOnceAndGoesOnAfterTheUnpin(t *testing.T) {
	storetest.Parallel(t)
	for name, c := range map[string]struct {
		keep func(h *harness, on bool) error
		says string // the ask
		gone string // the status comment while the login is gone
	}{
		"a pin": {func(h *harness, on bool) error {
			return h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("pinned", on) })
		}, "`magnum unpin talkable/talkable#2`", loginWaitWords},
		"a held slot": {func(h *harness, on bool) error {
			var why any
			if on {
				why = "head_drift"
			}
			return h.st.UpdateSlotFields(h.ctx, h.slot("review1").ID, func(u *store.SlotUpdate) { u.Set("hold_reason", why) })
		}, `slot review1 is held: head_drift (magnum unpin "review1")`, loginRestartWords},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, statusOn)
			pr, judge := h.stuckRig()
			if err := h.st.TransitionPR(h.ctx, pr.ID, nil, store.PRPaused, func(u *store.PRUpdate) {
				u.Set("last_error", pipeline.OutcomeLoginRequired+": judge waits for the login of "+agents.KindCodex)
			}); err != nil {
				t.Fatal(err)
			}
			if err := c.keep(h, true); err != nil {
				t.Fatal(err)
			}
			h.ticks(3)
			comment := func(want string) {
				t.Helper()
				body := h.statusComment(2).body
				if !strings.Contains(body, ": "+want) || want != loginWaitWords && strings.Contains(body, loginWaitWords) || strings.Contains(body, "failed") {
					t.Fatalf("status comment:\n%s\nwant it to say %q", body, want)
				}
			}
			comment(c.gone)
			before := len(h.rd.all())

			h.loginBack()
			h.ticks(5)
			h.wantState(2, store.PRPaused)
			if n := len(h.events(eventLoginNeedsPerson)); n != 0 {
				t.Fatalf("asked %d times within 5 minutes, want time for the unpin", n)
			}
			comment(loginRestartWords)
			if gate, _ := h.kvOf(store.KVPRGate(pr.ID)); !strings.Contains(gate, "login error") {
				t.Fatalf("the gate `magnum status` shows is %q, want the agent's login error", gate)
			}

			for range 2 * 24 * 6 {
				h.tick()
				h.advance(10 * time.Minute)
			}
			got := h.pr(2)
			if n, raised := len(h.events(eventLoginNeedsPerson)), len(h.events(store.EventPRNeedsAttention)); n != 1 || raised != 1 || got.State != store.PRNeedsAttention {
				t.Fatalf("in two days it asked %d times and raised the PR %d times, which is %s; want once each, needs_attention", n, raised, got.State)
			}
			why := attention.Explain(attention.KindAgentBusy, deref(got.LastError), "talkable/talkable#2")
			if !strings.Contains(why.Summary, c.says) || !strings.Contains(why.Fix, "`magnum unpin talkable/talkable#2`") {
				t.Fatalf("summary %q\nfix %q\nwant both to name the unpin, with %q", why.Summary, why.Fix, c.says)
			}
			comment(loginRestartWords)
			if h.replaced() != 0 || h.sessionState(judge.ID) != store.SessionLive || len(h.rd.all()) != before {
				t.Fatalf("%d replacements, the judge is %s, %d rounds; want none, live, none", h.replaced(), h.sessionState(judge.ID), len(h.rd.all())-before)
			}

			if err := c.keep(h, false); err != nil {
				t.Fatal(err)
			}
			h.ticks(10)
			if h.replaced() != 1 || len(h.rd.all()) != before+1 {
				t.Fatalf("after the unpin: %d replacements, %d rounds, the PR is %s; want one each", h.replaced(), len(h.rd.all())-before, h.pr(2).State)
			}
			h.wantState(2, store.PRReviewed)
		})
	}
}

// With no agent stuck, a round paused for its login behind a pin or a held
// slot is held once the login is back: neither under way nor waiting for a
// login.
func TestAPausedRoundBehindAPinIsNotUnderWay(t *testing.T) {
	storetest.Parallel(t)
	for name, keep := range map[string]func(u *store.SlotUpdate){
		"a pin":       func(u *store.SlotUpdate) { u.Set("pinned", true) },
		"a held slot": func(u *store.SlotUpdate) { u.Set("hold_reason", "head_drift") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, statusOn)
			pr := h.reviewedPR(2, "b1")
			h.advance(40 * time.Minute)
			h.pushB2()
			if err := h.st.UpdateSlotFields(h.ctx, h.slot("review1").ID, keep); err != nil {
				t.Fatal(err)
			}
			if err := h.st.TransitionPR(h.ctx, pr.ID, nil, store.PRPaused, func(u *store.PRUpdate) {
				u.Set("last_error", pipeline.OutcomeLoginRequired+": judge waits for the login of "+agents.KindCodex)
			}); err != nil {
				t.Fatal(err)
			}
			h.ticks(4)
			h.wantState(2, store.PRPaused)
			if body := h.statusComment(2).body; !strings.Contains(body, ": held on Magnum's side") || strings.Contains(body, "In progress since") {
				t.Fatalf("status comment:\n%s\nwant the round held, not under way", body)
			}
		})
	}
}

// What keeps the agent can change after the ask: the PR says what it is now,
// without another ask.
func TestAnAskedLoginIncidentSaysWhatKeepsItsAgentNow(t *testing.T) {
	h := newHarness(t)
	pr, judge := h.stuckRig()
	set := func(col string, v any) {
		t.Helper()
		if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set(col, v) }); err != nil {
			t.Fatal(err)
		}
	}
	set("pinned", true)
	h.loginBack()
	h.ticks(int(loginNeedsAfter/time.Minute) + 2)
	set("human_active_at", h.clock.Now())
	set("pinned", false)
	h.ticks(2)
	got := h.pr(2)
	if e := deref(got.LastError); got.State != store.PRNeedsAttention || strings.Contains(e, "unpin") || !strings.Contains(e, loginCauseWords[causeActive]) {
		t.Fatalf("typed in and unpinned, the PR is %s: %q, want the person named and no pin", got.State, e)
	}
	h.advance(h.cfg.Daemon.HumanCooldown.Duration)
	h.ticks(2)
	if e := deref(h.pr(2).LastError); !strings.Contains(e, loginCauseWords[causePerson]) {
		t.Fatalf("after the cooldown the PR says %q, want %q", e, loginCauseWords[causePerson])
	}
	if n, raised := len(h.events(eventLoginNeedsPerson)), len(h.events(store.EventPRNeedsAttention)); n != 1 || raised != 1 || h.sessionState(judge.ID) != store.SessionLive {
		t.Fatalf("asked %d times, raised %d times, the judge is %s; want once each and live", n, raised, h.sessionState(judge.ID))
	}
}

// Two agents of one PR stuck at once ask once each, and the PR keeps the
// words of the first: they do not take turns there tick by tick.
func TestTwoStuckAgentsDoNotTakeTurnsInThePRsWords(t *testing.T) {
	h := newHarness(t)
	pr, _ := h.stuckRig()
	for _, role := range []string{"first", "second", "first", "second"} {
		in := loginIncident{Session: int64(len(role)), PR: pr.ID, Role: role, Kind: agents.KindCodex, FoundAt: h.clock.Now()}
		h.e.needLoginPerson(h.ctx, in, h.pr(2), causeFailed)
		if got := h.pr(2); got.State != store.PRNeedsAttention || !strings.HasPrefix(deref(got.LastError), "first of ") {
			t.Fatalf("after %s: the PR is %s: %q, want the first one's words", role, got.State, deref(got.LastError))
		}
	}
}
