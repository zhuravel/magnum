package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// staleRig is PR #2, reviewed at b1 in round 1, whose claude-simplify
// session (the agent of its abandoned run of that round) still works after
// the round ended, in its row and in its pane; it returns the PR, the
// session and when the round ended.
func (h *harness) staleRig() (store.PR, store.Session, time.Time) {
	h.t.Helper()
	pr := h.reviewedPR(2, "b1")
	h.withSessionIDs(pr.ID)
	s, err := h.st.LiveSessionByPRRole(h.ctx, pr.ID, "claude-simplify")
	if err != nil {
		h.t.Fatal(err)
	}
	run, err := h.st.CreateRun(h.ctx, store.Run{PRID: pr.ID, Round: 1, Role: s.Role, SessionID: &s.ID, Kind: store.RunInitial,
		TargetSHA: "b1", Identity: pr.Identity, ReviewerLogin: "x", State: store.RunPending, PromptText: "review"})
	if err == nil {
		err = h.st.TransitionRun(h.ctx, run.ID, nil, store.RunAbandoned, func(u *store.RunUpdate) { u.Set("ended_at", h.clock.Now()) })
	}
	if err != nil {
		h.t.Fatal(err)
	}
	h.agentStatus(pr.ID, "claude-simplify", herdr.StatusWorking)
	ended := h.e.lastWorkEnd(h.ctx, pr)
	if ended.IsZero() {
		h.t.Fatal("the round's end was not recorded")
	}
	return pr, s, ended
}

// agentStatus shows the PR's live agent of role at st, in its session's row
// and in its pane (by its agent name), as an observe pass would leave them.
func (h *harness) agentStatus(prID int64, role string, st herdr.Status) {
	h.t.Helper()
	s, err := h.st.LiveSessionByPRRole(h.ctx, prID, role)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.st.UpdateSession(h.ctx, s.ID, func(u *store.SessionUpdate) {
		u.Set("agent_status", string(st))
		u.Set("agent_status_at", h.clock.Now())
	}); err != nil {
		h.t.Fatal(err)
	}
	h.hd.mu.Lock()
	defer h.hd.mu.Unlock()
	for i := range h.hd.agents {
		if h.hd.agents[i].Name == deref(s.AgentName) {
			h.hd.agents[i].AgentStatus = st
			return
		}
	}
	h.hd.agents = append(h.hd.agents, herdr.AgentInfo{PaneID: deref(s.HerdrPaneID), Name: deref(s.AgentName), Agent: "claude", AgentStatus: st})
}

// at moves the clock to t.
func (h *harness) at(t time.Time) { h.advance(t.Sub(h.clock.Now())) }

// pushB2 pushes b2 to PR #2, whose re-review then waits (rereview_pending).
func (h *harness) pushB2() {
	h.t.Helper()
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
	h.tick()
	h.wantState(2, store.PRRereviewPending)
}

// staleTells are the stop notes Tell typed into claude-simplify.
func (h *harness) staleTells() int {
	return h.ag.count("tell:claude-simplify:" + pipeline.StopBackgroundText)
}

// A review round ended while its claude-simplify still ran 4 background
// tasks (a shell loop among them that polled every 5 s for reports that
// never came); the round's note to stop them failed (agent_not_ready), and
// nothing tried again. herdr showed the agent working for some 40 hours,
// so every tick's dispatch held the PR's re-review ("an agent of the PR is
// working or blocked") and the idle park refused it, with nothing on the
// board or in a toast. Now staleBusyAfter after the round's end such an
// agent gets the stop key the round uses (esc), once; a minute later it is
// told the round's stop note; once it is idle the episode ends, and the
// re-review starts.
func TestAFinishedRoundsAgentStillAtWorkGetsItsStopKeyThenTheStopNote(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	pr, _, ended := h.staleRig()
	h.ag.mu.Lock()
	h.ag.bgTasks = map[string]int{"claude-simplify": 4}
	h.ag.mu.Unlock()
	h.pushB2()

	h.at(ended.Add(staleBusyAfter - time.Minute))
	h.tick()
	if keys := kh.all(); len(keys) != 0 || len(h.events(eventBusyStale)) != 0 {
		t.Fatalf("before staleBusyAfter: keys %v, events %v", keys, h.events(eventBusyStale))
	}
	h.at(ended.Add(staleBusyAfter + time.Minute))
	h.tick()
	if keys := kh.all(); !slices.Equal(keys, []string{"agent:mg-t-2-claude-simplify:esc"}) {
		t.Fatalf("keys = %v, want one esc to claude-simplify", keys)
	}
	evs := h.events(eventBusyStale)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "claude-simplify of round 1 still works") ||
		!strings.Contains(evs[0].Message, "esc") {
		t.Fatalf("%s events = %+v", eventBusyStale, evs)
	}
	if n := h.staleTells(); n != 0 {
		t.Fatalf("told it %d times at its stop key, want 0 until the wait passed", n)
	}

	h.advance(2 * time.Minute)
	h.tick()
	if n := h.staleTells(); n != 1 {
		t.Fatalf("stop notes = %d, want 1: %v", n, h.ag.all())
	}
	if evs := h.events(eventBusyStaleTold); len(evs) != 1 || !strings.Contains(evs[0].Message, "4 background tasks") {
		t.Fatalf("%s events = %+v", eventBusyStaleTold, evs)
	}
	h.advance(time.Minute)
	h.tick()
	if n, keys := h.staleTells(), kh.all(); n != 1 || len(keys) != 1 {
		t.Fatalf("after the note: %d notes, keys %v, want each once", n, keys)
	}

	before := len(h.rd.all())
	h.agentStatus(pr.ID, "claude-simplify", herdr.StatusIdle)
	h.tick()
	if evs := h.events(eventBusyStaleEnded); len(evs) != 1 || !strings.Contains(evs[0].Message, "claude-simplify") {
		t.Fatalf("%s events = %+v", eventBusyStaleEnded, evs)
	}
	h.at(ended.Add(31 * time.Minute)) // past min_rereview_interval
	h.tick()
	if got := len(h.rd.all()); got != before+1 {
		t.Fatalf("rounds = %d, want the re-review started (%d)", got, before+1)
	}
	if keys := kh.all(); len(keys) != 1 {
		t.Fatalf("keys = %v, want the one esc", keys)
	}
}

// When herdr refuses the stop note (agent_not_ready: an agent it still
// shows at work, "1 shell still running"), the note is tried again at
// later ticks, each wait longer; staleBusyAttention after the stop key the
// PR whose re-review it holds needs attention, kind agent_busy, with words
// that name the role, the round and what failed. Once the agent is idle
// the PR goes back in line on its own, and its re-review starts.
func TestARefusedStopNoteIsTriedAgainAndTheStuckAgentThenNeedsAttention(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	pr, _, ended := h.staleRig()
	h.ag.mu.Lock()
	h.ag.bgTasks = map[string]int{"claude-simplify": 4}
	h.ag.tellErr = &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentNotReady, Message: "agent is working"}
	h.ag.mu.Unlock()
	h.pushB2()

	h.at(ended.Add(staleBusyAfter + time.Minute))
	h.tick() // the stop key
	pressed := h.clock.Now()
	for h.clock.Now().Before(pressed.Add(staleBusyAttention - time.Minute)) {
		h.advance(time.Minute)
		h.tick()
	}
	if n := h.staleTells(); n < 3 || n > 8 {
		t.Fatalf("stop notes tried %d times in %s, want a few, each wait longer", n, staleBusyAttention)
	}
	if evs := h.events(eventBusyStaleTellFailed); len(evs) != 1 || !strings.Contains(evs[0].Message, "agent_not_ready") {
		t.Fatalf("%s events = %+v, want one for the first refusal", eventBusyStaleTellFailed, evs)
	}
	h.wantState(2, store.PRRereviewPending)

	h.at(pressed.Add(staleBusyAttention + time.Minute))
	h.tick()
	got := h.wantState(2, store.PRNeedsAttention)
	if kind, _ := h.kvOf(KVPRAttention(pr.ID)); kind != attention.KindAgentBusy {
		t.Fatalf("attention kind = %q, want %q", kind, attention.KindAgentBusy)
	}
	msg := deref(got.LastError)
	for _, want := range []string{"claude-simplify of round 1 still works", "after the round ended", "esc", "agent_not_ready"} {
		if !strings.Contains(msg, want) {
			t.Errorf("last_error %q lacks %q", msg, want)
		}
	}
	if keys := kh.all(); len(keys) != 1 {
		t.Fatalf("keys = %v, want the one esc", keys)
	}
	tells := h.staleTells()
	h.advance(10 * time.Minute)
	h.tick()
	if n := h.staleTells(); n != tells {
		t.Fatalf("stop notes went on while the PR needs attention: %d, then %d", tells, n)
	}

	h.agentStatus(pr.ID, "claude-simplify", herdr.StatusIdle)
	h.tick()
	back := h.wantState(2, store.PRRereviewPending)
	if back.LastError != nil {
		t.Errorf("last_error %q stays after the lift", deref(back.LastError))
	}
	if kind, ok := h.kvOf(KVPRAttention(pr.ID)); ok {
		t.Errorf("attention kind %q stays after the lift", kind)
	}
	before := len(h.rd.all())
	h.tick()
	if got := len(h.rd.all()); got != before+1 {
		t.Fatalf("rounds = %d, want the re-review started (%d)", got, before+1)
	}
}

// An agent of a finished round that waits on a dialog gets no key: esc
// would answer it ("No"), and the dialog may be the operator's to answer.
// staleBusyAfter after the round's end the PR whose re-review it holds
// needs attention with words that say so, and once the dialog is gone the
// PR goes back in line.
func TestABlockedAgentOfAFinishedRoundGetsNoKeyAndItsPRNeedsAttention(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	pr, _, ended := h.staleRig()
	h.ag.mu.Lock()
	h.ag.bgTasks = map[string]int{"claude-simplify": 4}
	h.ag.mu.Unlock()
	h.agentStatus(pr.ID, "claude-simplify", herdr.StatusBlocked)
	h.pushB2()

	h.at(ended.Add(staleBusyAfter - time.Minute))
	h.tick()
	h.wantState(2, store.PRRereviewPending)
	h.at(ended.Add(staleBusyAfter + time.Minute))
	h.tick()
	got := h.wantState(2, store.PRNeedsAttention)
	if !strings.Contains(deref(got.LastError), "claude-simplify of round 1 waits on a dialog") {
		t.Fatalf("last_error = %q", deref(got.LastError))
	}
	h.advance(2 * time.Hour)
	h.tick()
	if keys, n, ends := kh.all(), h.staleTells(), h.ag.endedLeftovers(); len(keys) != 0 || n != 0 || len(ends) != 0 {
		t.Fatalf("a blocked agent got keys %v, %d notes and the leftovers ended for runs %+v", keys, n, ends)
	}
	h.agentStatus(pr.ID, "claude-simplify", herdr.StatusIdle)
	h.tick()
	h.wantState(2, store.PRRereviewPending)
}

// notMagnumsToStop are the ways an agent at work stops being a finished
// round's, or magnum's to stop: each sets one up (and may return what undoes
// it) for the PR, the session of its agent and the end of its round.
func notMagnumsToStop() map[string]func(h *harness, pr store.PR, s store.Session, ended time.Time) func() {
	return map[string]func(h *harness, pr store.PR, s store.Session, ended time.Time) func(){
		"a person typed after the round": func(h *harness, pr store.PR, _ store.Session, ended time.Time) func() {
			if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", ended.Add(time.Minute)) }); err != nil {
				h.t.Fatal(err)
			}
			return nil
		},
		"a run in flight": func(h *harness, pr store.PR, s store.Session, _ time.Time) func() {
			if _, err := h.st.CreateRun(h.ctx, store.Run{PRID: pr.ID, Round: 2, Role: s.Role, SessionID: &s.ID, Kind: store.RunRereview,
				TargetSHA: "b2", Identity: pr.Identity, ReviewerLogin: "x", State: store.RunWorking, PromptText: "review"}); err != nil {
				h.t.Fatal(err)
			}
			return nil
		},
		"another agent in its pane": func(h *harness, _ store.PR, s store.Session, _ time.Time) func() {
			h.hd.mu.Lock()
			defer h.hd.mu.Unlock()
			for i := range h.hd.agents {
				if h.hd.agents[i].Name == deref(s.AgentName) {
					h.hd.agents[i].Name = "someone-else"
				}
			}
			return nil
		},
		"a pinned slot": func(h *harness, _ store.PR, _ store.Session, _ time.Time) func() {
			if err := h.st.UpdateSlotFields(h.ctx, h.slot("review1").ID, func(u *store.SlotUpdate) { u.Set("pinned", true) }); err != nil {
				h.t.Fatal(err)
			}
			return nil
		},
		"a round holds the PR": func(h *harness, pr store.PR, _ store.Session, _ time.Time) func() {
			if !h.e.reserve(pr.ID, &roundHandle{cancel: func() {}}) {
				h.t.Fatal("the PR was held already")
			}
			return func() { h.e.unreserve(pr.ID) }
		},
	}
}

// What is not a finished round's agent, or not magnum's to stop, is left
// alone, however long it works: an agent a person typed into after the
// round, one whose run is in flight (a job prompted it), one whose pane
// herdr shows with another agent in it, one in a slot `magnum open`
// pinned, and one of a PR a round holds. None gets a key or a note, and no
// PR needs attention for it.
func TestAStaleAgentIsLeftAloneWhenItIsNotAFinishedRoundsOrNotMagnumsToStop(t *testing.T) {
	storetest.Parallel(t)
	for name, set := range notMagnumsToStop() {
		t.Run(name, func(t *testing.T) {
			var kh *keyHerdr
			h := newHarness(t, withKeys(&kh))
			pr, s, ended := h.staleRig()
			h.ag.mu.Lock()
			h.ag.bgTasks = map[string]int{"claude-simplify": 4}
			h.ag.mu.Unlock()
			h.pushB2()
			done := set(h, pr, s, ended)
			for range 12 {
				h.advance(10 * time.Minute)
				h.tick()
			}
			if keys, n, ends := kh.all(), h.staleTells(), h.ag.endedLeftovers(); len(keys) != 0 || n != 0 || len(ends) != 0 {
				t.Errorf("keys %v, %d notes and the leftovers ended for runs %+v", keys, n, ends)
			}
			if got := h.pr(2); got.State == store.PRNeedsAttention {
				t.Errorf("the PR needs attention: %q", deref(got.LastError))
			}
			if evs := h.events(eventBusyStale); len(evs) != 0 {
				t.Errorf("%s events = %+v", eventBusyStale, evs)
			}
			if done != nil {
				done()
			}
		})
	}
}

// The re-review's wait names what holds it when a finished round's agent
// does: its role, its round and how long after the round's end it still
// works, not "an agent of the PR is working or blocked". Here a person
// typed into the PR's panes after the round, so magnum leaves the agent
// alone, and the wait says so for as long as it works (40 hours).
func TestTheWaitBehindAFinishedRoundsAgentNamesItsRoleAndSince(t *testing.T) {
	h := newHarness(t)
	pr, _, ended := h.staleRig()
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", ended.Add(time.Minute)) }); err != nil {
		t.Fatal(err)
	}
	h.pushB2()
	h.at(ended.Add(41 * time.Minute)) // past min_rereview_interval
	h.tick()
	v, _ := h.kvOf(KVPRWait(h.pr(2).ID))
	w, ok := ParseWait(v)
	if !ok {
		t.Fatalf("no wait recorded: %q", v)
	}
	want := "claude-simplify of round 1 still works 41m after the round ended"
	if got := w.Sentence("owner/repo#2", h.clock.Now()); !strings.Contains(got, "re-review waits: "+want) {
		t.Fatalf("wait = %q, want it to say %q", got, want)
	}
	h.at(ended.Add(40*time.Hour + 13*time.Minute))
	h.tick()
	v, _ = h.kvOf(KVPRWait(h.pr(2).ID))
	if w, _ := ParseWait(v); !strings.Contains(w.Detail, "still works 40h after the round ended") {
		t.Fatalf("wait detail after 40 hours = %q", w.Detail)
	}
	if got := fmt.Sprint(w.Reason); got != WaitOther {
		t.Fatalf("reason %q", got)
	}
}

// lastEndedRun is the run the stale agent of session s last ended, which
// the leftovers step names to Agents.EndLeftovers.
func (h *harness) lastEndedRun(pr store.PR, s store.Session) store.Run {
	h.t.Helper()
	run, err := h.st.LastEndedRun(h.ctx, pr.ID, s.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return run
}

// stalePressed ticks claude-simplify's PR to the stop key's moment (the
// round ended staleBusyAfter and a minute before) and returns that moment.
func (h *harness) stalePressed(ended time.Time) time.Time {
	h.t.Helper()
	h.at(ended.Add(staleBusyAfter + time.Minute))
	h.tick()
	return h.clock.Now()
}

// notReady is herdr's refusal of a note typed to an agent it shows at work.
var notReady = &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentNotReady, Message: "agent is working"}

// A review round ended while its claude-simplify still ran a background
// shell: a bat pager that read a stdin that never closed, under a zsh the
// agent started. The round's own end saw the agent idle by its transcript
// and ended nothing. herdr showed it at work ("1 shell still running") for
// 16 hours: the key did nothing, herdr refused every note, and magnum then
// asked the operator, who killed the pager by hand and unblocked the PR in
// a minute. Now staleLeftoversAfter after the key, the agent still at work,
// magnum ends the processes it left (Agents.EndLeftovers, the agent's last
// ended run), once, and when the agent is idle after that the PR is never
// raised and its re-review starts.
func TestAnAgentStillAtWorkAfterItsKeyAndRefusedNotesHasItsLeftoverProcessesEnded(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	pr, s, ended := h.staleRig()
	run := h.lastEndedRun(pr, s)
	h.ag.mu.Lock()
	h.ag.bgTasks = map[string]int{"claude-simplify": 4}
	h.ag.tellErr = notReady
	h.ag.leftovers = map[string]int{"claude-simplify": 1}
	h.ag.mu.Unlock()
	h.pushB2()

	pressed := h.stalePressed(ended)
	for h.clock.Now().Before(pressed.Add(staleLeftoversAfter - time.Minute)) {
		h.advance(time.Minute)
		h.tick()
	}
	if n := h.staleTells(); n < 2 {
		t.Fatalf("stop notes tried %d times, want the refused ones tried again", n)
	}
	if got, evs := h.ag.endedLeftovers(), h.events(eventBusyStaleLeftoversBegin); len(got) != 0 || len(evs) != 0 {
		t.Fatalf("leftovers ended before staleLeftoversAfter: calls %+v, events %+v", got, evs)
	}

	h.advance(time.Minute)
	h.tick()
	if got := h.ag.endedLeftovers(); len(got) != 1 || got[0].ID != run.ID || got[0].SessionID == nil || *got[0].SessionID != s.ID {
		t.Fatalf("EndLeftovers calls = %+v, want one for run %s of session %d", got, run.ID, s.ID)
	}
	if evs := h.events(eventBusyStaleLeftoversBegin); len(evs) != 1 || evs[0].Level != "warn" || !strings.Contains(evs[0].Message, "claude-simplify of round 1 still works") {
		t.Fatalf("%s events = %+v", eventBusyStaleLeftoversBegin, evs)
	}
	if evs := h.events(eventBusyStaleLeftovers); len(evs) != 1 || evs[0].Level != "info" || !strings.Contains(evs[0].Message, "ended 1 leftover process") {
		t.Fatalf("%s events = %+v", eventBusyStaleLeftovers, evs)
	}
	if evs := h.events(eventBusyStaleLeftoversFailed); len(evs) != 0 {
		t.Fatalf("%s events = %+v", eventBusyStaleLeftoversFailed, evs)
	}
	h.wantState(2, store.PRRereviewPending)

	before := len(h.rd.all())
	h.advance(time.Minute)
	h.agentStatus(pr.ID, "claude-simplify", herdr.StatusIdle)
	h.tick()
	if evs := h.events(eventBusyStaleEnded); len(evs) != 1 {
		t.Fatalf("%s events = %+v", eventBusyStaleEnded, evs)
	}
	if got := len(h.rd.all()); got != before+1 {
		t.Fatalf("rounds = %d, want the re-review started (%d)", got, before+1)
	}
	h.at(pressed.Add(staleBusyAttention + 5*time.Minute))
	h.tick()
	if got := h.pr(2); got.State == store.PRNeedsAttention {
		t.Fatalf("the PR needs attention after the agent went idle: %q", deref(got.LastError))
	}
	if got := h.ag.endedLeftovers(); len(got) != 1 {
		t.Fatalf("EndLeftovers calls = %+v, want it once", got)
	}
}

// A stop note that was typed gets StopGrace, the round's wait for the work
// to stop, before the leftovers are ended: here the first two notes are
// refused and the third typed at 4 minutes, so the leftovers wait for the
// 6th minute, not the 5th.
func TestTheLeftoversWaitForATypedStopNotesGrace(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	_, _, ended := h.staleRig()
	h.ag.mu.Lock()
	h.ag.bgTasks = map[string]int{"claude-simplify": 4}
	h.ag.tellErr = notReady
	h.ag.mu.Unlock()
	h.pushB2()

	pressed := h.stalePressed(ended)
	for range 3 { // notes refused at 1 and 2 minutes, the next due at 4
		h.advance(time.Minute)
		h.tick()
	}
	h.ag.mu.Lock()
	h.ag.tellErr = nil
	h.ag.mu.Unlock()
	h.advance(time.Minute)
	h.tick() // 4 minutes: the note is typed
	if evs := h.events(eventBusyStaleTold); len(evs) != 1 {
		t.Fatalf("%s events = %+v, want the note typed at %s", eventBusyStaleTold, evs, h.clock.Now().Sub(pressed))
	}
	h.advance(time.Minute)
	h.tick() // 5 minutes: the note was typed a minute ago
	if got := h.ag.endedLeftovers(); len(got) != 0 {
		t.Fatalf("EndLeftovers calls = %+v a minute after the note was typed, want none", got)
	}
	h.advance(time.Minute)
	h.tick()
	if got := h.ag.endedLeftovers(); len(got) != 1 {
		t.Fatalf("EndLeftovers calls = %+v StopGrace after the note, want one", got)
	}
}

// An agent that still works after its leftovers were ended, which the stop
// note did not stop either, moves the PR to needs_attention at
// staleBusyAttention as before; the words say what magnum ended, and the
// leftovers are ended once, not at every tick.
func TestAnAgentStillAtWorkAfterItsLeftoversWereEndedNeedsAttentionWithWhatWasEnded(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	pr, _, ended := h.staleRig()
	h.ag.mu.Lock()
	h.ag.bgTasks = map[string]int{"claude-simplify": 4}
	h.ag.leftovers = map[string]int{"claude-simplify": 2}
	h.ag.mu.Unlock()
	h.pushB2()

	pressed := h.stalePressed(ended)
	for h.clock.Now().Before(pressed.Add(staleBusyAttention - time.Minute)) {
		h.advance(time.Minute)
		h.tick()
	}
	if got := h.ag.endedLeftovers(); len(got) != 1 {
		t.Fatalf("EndLeftovers calls = %+v, want one in %s", got, staleBusyAttention)
	}
	h.wantState(2, store.PRRereviewPending)
	h.at(pressed.Add(staleBusyAttention + time.Minute))
	h.tick()
	got := h.wantState(2, store.PRNeedsAttention)
	for _, want := range []string{"claude-simplify of round 1 still works", "told it", "ended its 2 leftover processes"} {
		if !strings.Contains(deref(got.LastError), want) {
			t.Errorf("last_error %q lacks %q", deref(got.LastError), want)
		}
	}
	h.advance(time.Hour)
	h.tick()
	if got := h.ag.endedLeftovers(); len(got) != 1 {
		t.Fatalf("EndLeftovers calls = %+v while the PR needs attention, want the one", got)
	}
	h.agentStatus(pr.ID, "claude-simplify", herdr.StatusIdle)
	h.tick()
	h.wantState(2, store.PRRereviewPending)
}

// A daemon that slept through the whole window finds the key pressed
// staleBusyAttention ago and the leftovers not yet ended: it ends them
// first, and the PR needs attention only when the agent still works
// staleLeftoversSettle later, not at the very next tick.
func TestTheLeftoversAreEndedBeforeAnAgentIsRaisedAfterALongSleep(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	pr, _, ended := h.staleRig()
	h.ag.mu.Lock()
	h.ag.bgTasks = map[string]int{"claude-simplify": 4}
	h.ag.tellErr = notReady
	h.ag.leftovers = map[string]int{"claude-simplify": 1}
	h.ag.mu.Unlock()
	h.pushB2()

	pressed := h.stalePressed(ended)
	h.at(pressed.Add(2 * staleBusyAttention))
	h.tick()
	if got := h.ag.endedLeftovers(); len(got) != 1 {
		t.Fatalf("EndLeftovers calls = %+v, want the leftovers ended first", got)
	}
	h.wantState(2, store.PRRereviewPending)
	h.tick()
	h.wantState(2, store.PRRereviewPending)
	h.advance(staleLeftoversSettle - time.Second)
	h.agentStatus(pr.ID, "claude-simplify", herdr.StatusIdle)
	h.tick()
	if evs := h.events(eventBusyStaleEnded); len(evs) != 1 {
		t.Fatalf("%s events = %+v, want the episode ended with the agent idle", eventBusyStaleEnded, evs)
	}
	if got := h.pr(2); got.State == store.PRNeedsAttention {
		t.Fatalf("the PR needs attention after the agent went idle: %q", deref(got.LastError))
	}
}

// The same long sleep, with an agent that still works a settle after its
// leftovers were ended: the PR then needs attention.
func TestAnAgentThatStillWorksASettleAfterALongSleepsLeftoversIsRaised(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	_, _, ended := h.staleRig()
	h.ag.mu.Lock()
	h.ag.bgTasks = map[string]int{"claude-simplify": 4}
	h.ag.leftovers = map[string]int{"claude-simplify": 1}
	h.ag.mu.Unlock()
	h.pushB2()

	pressed := h.stalePressed(ended)
	h.at(pressed.Add(2 * staleBusyAttention))
	h.tick()
	h.advance(staleLeftoversSettle)
	h.tick()
	h.wantState(2, store.PRNeedsAttention)
	if got := h.ag.endedLeftovers(); len(got) != 1 {
		t.Fatalf("EndLeftovers calls = %+v, want the one", got)
	}
}

// What EndLeftovers cannot do is said and not tried again: the failure is a
// warning, the PR's words carry it, and the PR needs attention at
// staleBusyAttention as before.
func TestALeftoversStepThatFailsIsSaidOnceAndTheOperatorIsAskedAtTheUsualTime(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	_, _, ended := h.staleRig()
	h.ag.mu.Lock()
	h.ag.bgTasks = map[string]int{"claude-simplify": 4}
	h.ag.tellErr = notReady
	h.ag.leftoversErr = fmt.Errorf("agents: end the leftovers of claude-simplify: process table: boom")
	h.ag.mu.Unlock()
	h.pushB2()

	pressed := h.stalePressed(ended)
	h.at(pressed.Add(staleLeftoversAfter + time.Minute))
	h.tick()
	h.at(pressed.Add(staleBusyAttention + 2*time.Minute))
	h.tick()
	if got := h.ag.endedLeftovers(); len(got) != 1 {
		t.Fatalf("EndLeftovers calls = %+v, want one: a failure is not tried again", got)
	}
	if evs := h.events(eventBusyStaleLeftoversFailed); len(evs) != 1 || evs[0].Level != "warn" || !strings.Contains(evs[0].Message, "process table: boom") {
		t.Fatalf("%s events = %+v", eventBusyStaleLeftoversFailed, evs)
	}
	if evs := h.events(eventBusyStaleLeftovers); len(evs) != 0 {
		t.Fatalf("%s events = %+v after a failure", eventBusyStaleLeftovers, evs)
	}
	got := h.wantState(2, store.PRNeedsAttention)
	if !strings.Contains(deref(got.LastError), "could not end its leftover processes (agents: end the leftovers of claude-simplify: process table: boom)") {
		t.Fatalf("last_error = %q", deref(got.LastError))
	}
}

// An agent that finds nothing to end (EndLeftovers: 0, nil: its work is not
// a shell of its own, say) is said so, and the PR is raised as before.
func TestALeftoversStepThatFindsNothingToEndSaysSo(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	_, _, ended := h.staleRig()
	h.ag.mu.Lock()
	h.ag.bgTasks = map[string]int{"claude-simplify": 4}
	h.ag.mu.Unlock()
	h.pushB2()

	pressed := h.stalePressed(ended)
	h.at(pressed.Add(staleLeftoversAfter))
	h.tick()
	if evs := h.events(eventBusyStaleLeftovers); len(evs) != 1 || !strings.Contains(evs[0].Message, "found no leftover process") {
		t.Fatalf("%s events = %+v", eventBusyStaleLeftovers, evs)
	}
	h.at(pressed.Add(staleBusyAttention + 2*time.Minute))
	h.tick()
	got := h.wantState(2, store.PRNeedsAttention)
	if !strings.Contains(deref(got.LastError), "found no leftover process to end") {
		t.Fatalf("last_error = %q", deref(got.LastError))
	}
}

// An agent that waits on a dialog, a person may need to answer: whatever
// brought it there, its leftovers are never ended. Here the key was pressed
// and the agent then showed a dialog, on a PR that waits for no round (so
// nothing is raised, and only the leftovers step could act).
func TestAnAgentThatShowsADialogAfterTheKeyHasNoLeftoversEnded(t *testing.T) {
	var kh *keyHerdr
	h := newHarness(t, withKeys(&kh))
	pr, _, ended := h.staleRig()
	h.ag.mu.Lock()
	h.ag.bgTasks = map[string]int{"claude-simplify": 4}
	h.ag.leftovers = map[string]int{"claude-simplify": 1}
	h.ag.mu.Unlock()

	pressed := h.stalePressed(ended)
	if keys := kh.all(); len(keys) != 1 {
		t.Fatalf("keys = %v, want the one esc", keys)
	}
	h.agentStatus(pr.ID, "claude-simplify", herdr.StatusBlocked)
	for h.clock.Now().Before(pressed.Add(2 * staleBusyAttention)) {
		h.advance(5 * time.Minute)
		h.tick()
	}
	if got := h.ag.endedLeftovers(); len(got) != 0 {
		t.Fatalf("EndLeftovers calls = %+v for an agent on a dialog", got)
	}
}

// An agent that stops being magnum's to stop after the key (a person typed,
// a run began, the slot was pinned, another agent shows in its pane, a
// round took the PR) gets no leftovers ended.
func TestAnAgentThatStopsBeingMagnumsToStopAfterTheKeyHasNoLeftoversEnded(t *testing.T) {
	storetest.Parallel(t)
	for name, set := range notMagnumsToStop() {
		t.Run(name, func(t *testing.T) {
			var kh *keyHerdr
			h := newHarness(t, withKeys(&kh))
			pr, s, ended := h.staleRig()
			h.ag.mu.Lock()
			h.ag.bgTasks = map[string]int{"claude-simplify": 4}
			h.ag.tellErr = notReady
			h.ag.leftovers = map[string]int{"claude-simplify": 1}
			h.ag.mu.Unlock()
			h.pushB2()
			pressed := h.stalePressed(ended)
			done := set(h, pr, s, ended)
			for h.clock.Now().Before(pressed.Add(staleBusyAttention + 10*time.Minute)) {
				h.advance(time.Minute)
				h.tick()
			}
			if got := h.ag.endedLeftovers(); len(got) != 0 {
				t.Errorf("EndLeftovers calls = %+v", got)
			}
			if got := h.pr(2); got.State == store.PRNeedsAttention {
				t.Errorf("the PR needs attention: %q", deref(got.LastError))
			}
			if done != nil {
				done()
			}
		})
	}
}
