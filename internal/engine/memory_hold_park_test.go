package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/textx"
)

// holdOverIdleReviewers is PR #2 reviewed with its agents live and
// resumable, then `level` ("2\n" warn, "4\n" critical) for ten minutes (ten
// samples a minute apart): the memory hold is not on yet (it starts at the
// eleventh), and the agents idled ten minutes, which park_idle_after (15m)
// still keeps and memory_hold_park_after (2m) would not.
func holdOverIdleReviewers(t *testing.T, level string, mods ...func(*harness)) (*harness, store.PR, func(level string)) {
	t.Helper()
	s := newFakeSysctl()
	h := newHarness(t, append([]func(*harness){s.install}, mods...)...)
	sample := memorySampler(h, s)
	pr := h.reviewedPR(2, "b1")
	h.withSessionIDs(pr.ID)
	for range 10 {
		sample(level)
	}
	if _, ok := memoryHeld(h); ok {
		t.Fatal("held after 9 minutes")
	}
	return h, pr, sample
}

// prEvents are the events of PR #2's subject of kind, oldest first.
func (h *harness) kindEventsOfPR2(kind string) []store.Event {
	h.t.Helper()
	evs, err := h.st.EventsBySubject(h.ctx, "pr:talkable/talkable#2", 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return slices.DeleteFunc(evs, func(ev store.Event) bool { return ev.Kind != kind })
}

// The 2026-12-17 ask: while the memory hold holds new rounds, the machine is
// short of memory, and a reviewer idle for ten minutes waits another five for
// park_idle_after. Once the hold is on, a session the idle park takes anyway
// parks after memory_hold_park_after (2m) of idling instead, alone and with
// the same guards: the live judge stays until judge_fresh_after at warn. The
// park records its begin, its end with the roles and the threshold, and the
// hold's record counts what it parked; the hold's end says the sum.
func TestTheMemoryHoldParksIdleReviewersBeforeParkIdleAfter(t *testing.T) {
	h, pr, sample := holdOverIdleReviewers(t, "2\n")
	h.tick()
	if h.earlyParks(pr.ID) != 0 {
		t.Fatalf("parked 10 minutes after the round, with no hold: %v", h.ag.all())
	}

	sample("2\n") // the hold starts: the agents idled 11 minutes
	if _, ok := memoryHeld(h); !ok {
		t.Fatal("not held after 10 minutes at warn")
	}
	parks := h.parks(pr.ID)
	h.tick()
	if got := h.ag.count(fmt.Sprintf("park_sessions:%d:claude-review,claude-simplify", pr.ID)); got != 1 || h.parks(pr.ID) != parks {
		t.Fatalf("early parks of the reviewers = %d, PR parks %d (want 1, %d): %v", got, h.parks(pr.ID), parks, h.ag.all())
	}
	if got := strings.Join(h.liveRoles(pr.ID), ","); got != judgeLive {
		t.Fatalf("live roles = %s, want the judge alone, which keeps judge_fresh_after at warn", got)
	}

	begin := h.kindEventsOfPR2("pr.memory_park_begin")
	if len(begin) != 1 || begin[0].Level != "info" ||
		!strings.Contains(begin[0].Message, "memory hold: claude-review, claude-simplify idled past memory_hold_park_after (2m), not park_idle_after (15m)") {
		t.Fatalf("pr.memory_park_begin events = %+v", begin)
	}
	parked := h.parkedEvents()
	if len(parked) != 1 {
		t.Fatalf("pr.parked events = %+v, want one", parked)
	}
	for _, want := range []string{"parked claude-review, claude-simplify (memory_hold_park_after 2m)", "codex-judge stays until judge_fresh_after (1h30m)"} {
		if !strings.Contains(parked[0].Message, want) {
			t.Errorf("pr.parked message %q lacks %q", parked[0].Message, want)
		}
	}
	var data struct {
		Roles      []string `json:"roles"`
		Partial    bool     `json:"partial"`
		MemoryHold bool     `json:"memory_hold"`
	}
	if err := json.Unmarshal(parked[0].Data, &data); err != nil || !data.Partial || !data.MemoryHold || !slices.Equal(data.Roles, []string{"claude-review", "claude-simplify"}) {
		t.Fatalf("pr.parked data = %s (%v), want the roles, partial and memory_hold", parked[0].Data, err)
	}
	hold, ok := memoryHeld(h)
	if !ok || hold.ParkAfter != "2m" || hold.ParkedAgents != 2 || hold.ParkedPRs != 1 || hold.ParkFailures != 0 {
		t.Fatalf("recorded hold = %+v (%v), want park_after 2m, 2 agents of 1 PR parked", hold, ok)
	}
	if evs := h.events(EventMemoryHold); len(evs) != 1 || !strings.Contains(evs[0].Message, "idle agents park after 2m, a judge only at critical") {
		t.Fatalf("hold start events = %+v, want the early park in its words", evs)
	}

	sample("1\n")
	sample("1\n")
	if evs := h.events(EventMemoryHold); len(evs) != 2 || !strings.Contains(evs[1].Message, "its early park: 2 agents of 1 PR parked") {
		t.Fatalf("hold end events = %+v, want what it parked", evs)
	}

	for range 11 {
		sample("2\n") // a second hold counts from nothing
	}
	if hold, ok := memoryHeld(h); !ok || hold.ParkedAgents != 0 || hold.ParkedPRs != 0 {
		t.Fatalf("second hold = %+v (%v), want no agent parked yet", hold, ok)
	}
}

// The hold's early park never parks later than the idle park would: with
// memory_hold_park_after above park_idle_after the agents park at the
// latter.
func TestTheMemoryHoldNeverDelaysThePark(t *testing.T) {
	h, pr, sample := holdOverIdleReviewers(t, "2\n", func(h *harness) { h.cfg.Daemon.MemoryHoldParkAfter.Duration = 30 * time.Minute })
	sample("2\n") // the hold starts: the agents idled 11 minutes
	h.tick()
	if h.earlyParks(pr.ID) != 0 {
		t.Fatalf("parked at 11 minutes, before park_idle_after and memory_hold_park_after: %v", h.ag.all())
	}
	h.advance(5 * time.Minute) // 16 minutes
	h.tick()
	if h.earlyParks(pr.ID) != 1 {
		t.Fatalf("early parks = %d at park_idle_after, want 1: %v", h.earlyParks(pr.ID), h.ag.all())
	}
}

// At critical the judge parks at memory_hold_park_after too, and the PR's
// park takes every agent with its workspace; the plain park's event says it
// went early for the hold.
func TestTheMemoryHoldParksTheJudgeAtCriticalToo(t *testing.T) {
	h, pr, sample := holdOverIdleReviewers(t, "4\n")
	sample("4\n")
	parks := h.parks(pr.ID)
	h.tick()
	if h.parks(pr.ID) != parks+1 || h.earlyParks(pr.ID) != 0 {
		t.Fatalf("PR parks = %d (want %d), early parks %d: %v", h.parks(pr.ID), parks+1, h.earlyParks(pr.ID), h.ag.all())
	}
	if got := h.liveRoles(pr.ID); len(got) != 0 {
		t.Fatalf("live roles after the PR's park = %v", got)
	}
	evs := h.parkedEvents()
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "memory_hold_park_after (2m)") {
		t.Fatalf("pr.parked events = %+v, want one naming memory_hold_park_after", evs)
	}
	if hold, _ := memoryHeld(h); hold.ParkedAgents != 3 || hold.ParkedPRs != 1 {
		t.Fatalf("recorded hold = %+v, want 3 agents of 1 PR parked", hold)
	}
}

// The early park of the hold keeps every guard of the idle park: a PR that
// needs attention, a pinned or held slot, a keystroke within human_cooldown,
// an agent at work, and memory_hold_park_after "0" keep their agents,
// while the control, with none of them, parks them.
func TestTheMemoryHoldsEarlyParkKeepsEveryGuardOfTheIdlePark(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name   string
		setup  func(h *harness, pr store.PR)
		parked bool
	}{
		{"nothing in the way", func(*harness, store.PR) {}, true},
		{"needs attention", func(h *harness, pr store.PR) {
			if err := h.st.TransitionPR(h.ctx, pr.ID, []string{store.PRReviewed}, store.PRNeedsAttention, nil); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a pinned slot", func(h *harness, pr store.PR) { h.setSlotOf(pr.ID, func(u *store.SlotUpdate) { u.Set("pinned", true) }) }, false},
		{"a held slot", func(h *harness, pr store.PR) {
			h.setSlotOf(pr.ID, func(u *store.SlotUpdate) { u.Set("hold_reason", "head_drift") })
		}, false},
		{"a keystroke within human_cooldown", func(h *harness, pr store.PR) {
			if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", h.clock.Now().Add(-time.Minute)) }); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"an agent at work", func(h *harness, pr store.PR) {
			judge, err := h.st.LiveSessionByPRRole(h.ctx, pr.ID, "codex-judge")
			if err != nil {
				t.Fatal(err)
			}
			if err := h.st.UpdateSession(h.ctx, judge.ID, func(u *store.SessionUpdate) { u.Set("agent_status", string(herdr.StatusWorking)) }); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"memory_hold_park_after 0", func(h *harness, _ store.PR) { h.cfg.Daemon.MemoryHoldParkAfter.Duration = 0 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, pr, sample := holdOverIdleReviewers(t, "2\n")
			sample("2\n") // the hold starts
			tc.setup(h, pr)
			h.tick()
			if parked := h.earlyParks(pr.ID) > 0; parked != tc.parked {
				t.Fatalf("early parked %v, want %v: live %v, calls %v", parked, tc.parked, h.liveRoles(pr.ID), h.ag.all())
			}
		})
	}
}

// The hold's early park waits memory_hold_park_after from the end of the
// PR's last round, fix job or whiteboard job, like the park does with its
// own: a round or a fix job that ended a minute ago keeps its reviewers,
// which a fix cycle's next start would need, and two minutes after it ends
// they park.
func TestTheMemoryHoldsEarlyParkWaitsItsFloorAfterTheWorkEnded(t *testing.T) {
	h, pr, sample := holdOverIdleReviewers(t, "2\n")
	sample("2\n") // the hold starts
	h.e.workEnded(h.ctx, pr.ID)
	h.advance(time.Minute)
	h.tick()
	if h.earlyParks(pr.ID) != 0 {
		t.Fatalf("parked a minute after the work ended: %v", h.ag.all())
	}
	h.advance(time.Minute)
	h.tick()
	if h.earlyParks(pr.ID) != 1 {
		t.Fatalf("early parks = %d two minutes after the work ended, want 1: %v", h.earlyParks(pr.ID), h.ag.all())
	}
}

// The early park lasts as long as the hold: two normal samples in a row end
// the hold, and the agents idle park_idle_after again.
func TestTheEarlyParkEndsWithTheMemoryHold(t *testing.T) {
	h, pr, sample := holdOverIdleReviewers(t, "2\n")
	sample("2\n") // the hold starts
	sample("1\n")
	sample("1\n") // the hold ends: the agents idled 13 minutes
	if _, ok := memoryHeld(h); ok {
		t.Fatal("still held after two normal samples")
	}
	h.tick()
	if h.earlyParks(pr.ID) != 0 {
		t.Fatalf("parked at park_idle_after's 13 minutes after the hold ended: %v", h.ag.all())
	}
	h.advance(3 * time.Minute)
	h.tick()
	if h.earlyParks(pr.ID) != 1 {
		t.Fatalf("early parks = %d at park_idle_after, want 1: %v", h.earlyParks(pr.ID), h.ag.all())
	}
}

// A PR that waits for the memory hold's end for its next round has no round
// to keep its agents warm for, and the wait has no end the park could
// measure (waitsLong), so its idle agents never parked (the reviewers idled
// past park_idle_after and stayed). While the hold's early park is on they
// park, the judge too at critical, and the PR keeps waiting; the event says
// the round waits for the memory pressure. memory_hold_park_after "0" keeps
// them, as before.
func TestAPRThatWaitsForTheMemoryHoldParksItsIdleAgents(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		level string
		after time.Duration
		live  string
	}{
		{"warn, memory_hold_park_after 2m: the reviewers, not the judge", "2\n", 2 * time.Minute, judgeLive},
		{"critical, memory_hold_park_after 2m: all of them", "4\n", 2 * time.Minute, ""},
		{"warn, memory_hold_park_after 0: none", "2\n", 0, reviewersLive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, pr, sample := holdOverIdleReviewers(t, tc.level, func(h *harness) {
				h.cfg.Daemon.MinRereviewInterval.Duration = 0
				h.cfg.Daemon.MemoryHoldRounds = 0 // warn holds every automatic round too
			})
			h.cfg.Daemon.MemoryHoldParkAfter.Duration = tc.after
			sample(tc.level)                                              // the hold starts
			h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"}) // a push to #2
			h.tick()
			h.advance(10 * time.Minute) // past the quiet period: only the hold holds #2; the agents idled 21 minutes
			h.tick()
			if w := waitOf(t, h, 2); w.Reason != WaitMemory {
				t.Fatalf("PR #2 wait = %+v, want the memory hold", w)
			}
			h.tick()
			if got := strings.Join(h.liveRoles(pr.ID), ","); got != tc.live {
				t.Fatalf("live roles = %q, want %q: %v", got, tc.live, h.ag.all())
			}
			h.wantState(2, store.PRRereviewPending)
			if tc.live == reviewersLive {
				return
			}
			evs := h.parkedEvents()
			if len(evs) != 1 || !strings.Contains(evs[0].Message, "its next round waits for the memory pressure to ease") ||
				!strings.Contains(string(evs[0].Data), `"memory_hold":true`) {
				t.Fatalf("pr.parked events = %+v, want one that says the round waits for the memory", evs)
			}
		})
	}
}

// An early park of the hold that fails records the failure as any failed
// park does (pr.park_failed, once, with its backoff), after the begin event,
// and the hold's record counts the failure and no agent.
func TestAFailedEarlyParkOfTheMemoryHoldIsRecordedAndCounted(t *testing.T) {
	h, pr, sample := holdOverIdleReviewers(t, "2\n")
	sample("2\n")
	h.ag.mu.Lock()
	h.ag.parkSessionsErr = fmt.Errorf("agents: park pr 2: claude-review is working: %w", agents.ErrBusy)
	h.ag.mu.Unlock()
	h.tick()
	if h.earlyParks(pr.ID) != 1 {
		t.Fatalf("early parks = %d, want the one try: %v", h.earlyParks(pr.ID), h.ag.all())
	}
	if len(h.kindEventsOfPR2("pr.memory_park_begin")) != 1 || len(h.kindEventsOfPR2("pr.park_failed")) != 1 || len(h.parkedEvents()) != 0 {
		t.Fatalf("begin %d, failed %d, parked %d events, want 1, 1, 0", len(h.kindEventsOfPR2("pr.memory_park_begin")), len(h.kindEventsOfPR2("pr.park_failed")), len(h.parkedEvents()))
	}
	if hold, _ := memoryHeld(h); hold.ParkedAgents != 0 || hold.ParkedPRs != 0 || hold.ParkFailures != 1 {
		t.Fatalf("recorded hold = %+v, want 1 failure and no agent parked", hold)
	}
}

// The hold's line on `magnum status` says when idle agents park, and what
// the early park took and failed so far; a record of a daemon without the
// early park (no ParkAfter) says none of it.
func TestTheMemoryHoldLineSaysWhenIdleAgentsParkAndWhatItParked(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 30, 0, 0, time.Local)
	h := MemoryHold{Since: now.Add(-13 * time.Minute), HighSince: now.Add(-23 * time.Minute), Rounds: 1}
	base := "new automatic rounds held since " + textx.Clock(h.Since, now) + " (warn or critical since " + textx.Clock(h.HighSince, now) +
		"; at warn 1 automatic round still runs at a time, at critical none"
	if got, want := h.Line(now), base+")"; got != want {
		t.Fatalf("a hold without the early park: %q, want %q", got, want)
	}
	h.ParkAfter = "2m"
	if got, want := h.Line(now), base+"; idle agents park after 2m, a judge only at critical)"; got != want {
		t.Fatalf("a hold with the early park: %q, want %q", got, want)
	}
	h.ParkedAgents, h.ParkedPRs, h.ParkFailures = 3, 2, 1
	if got, want := h.Line(now), base+"; idle agents park after 2m, a judge only at critical; 3 agents of 2 PRs parked, 1 park failed so far)"; got != want {
		t.Fatalf("a hold that parked: %q, want %q", got, want)
	}
}
