package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// agentFaultError is the error talkable#12230's rounds failed on overnight:
// the judge's agent never came up, also after its restart.
const agentFaultError = "pipeline: judge prompt refused, also after a restart of the judge: herdr agent.prompt: agent_not_ready: no active named agent"

// roundsRun is how many rounds reached the pipeline.
func (h *harness) roundsRun() int {
	h.rd.mu.Lock()
	defer h.rd.mu.Unlock()
	return len(h.rd.inputs)
}

// failParked opens #2, fails its rounds with msg until it parks in
// needs_attention, and returns the rounds run so far.
func (h *harness) failParked(msg string) int {
	h.t.Helper()
	h.e.build = Build{Version: "dev", Revision: revA}
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeError, Round: 1, Error: msg}, nil
	}
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick() // first sync: #1 baseline
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
	h.tick()
	h.parkFailing(2*time.Minute, 2)
	return h.roundsRun()
}

// A round that failed only on an agent fault (agent_not_ready) on its head
// runs once more after a restart on the same build, in fresh sessions and
// with one attempt left, with an event that says why; its second fault on
// that head keeps it parked, after another restart too.
func TestAnAgentFaultRetriesOnceAfterARestart(t *testing.T) {
	h := newHarness(t)
	h.failParked(agentFaultError)

	h.restartOn(revA) // the same build, config and prompts: retryParked leaves it
	pr := h.wantState(2, store.PRQueued)
	if pr.Attempts != maxAttempts-1 || pr.Forced {
		t.Errorf("after the retry: attempts %d, forced %v; want %d (one more round), not forced", pr.Attempts, pr.Forced, maxAttempts-1)
	}
	if v, _ := h.e.getKV(h.ctx, store.KVPRFresh(pr.ID)); v != "1" {
		t.Errorf("fresh = %q, want the round to start fresh sessions", v)
	}
	evs := h.events(eventAgentFaultRetried)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "agent_not_ready") || !strings.Contains(evs[0].Message, "the daemon restarted") {
		t.Fatalf("%s events = %+v, want one naming the fault and the restart", eventAgentFaultRetried, evs)
	}

	h.parkFailing(2*time.Minute, 2) // the one more round faults again on b2
	if pr := h.pr(2); pr.Attempts != maxAttempts {
		t.Errorf("parked again with %d attempts, want %d: the retry is one round", pr.Attempts, maxAttempts)
	}
	h.restartOn(revA)
	h.advance(time.Hour)
	h.tick()
	h.wantState(2, store.PRNeedsAttention)
	if evs := h.events(eventAgentFaultRetried); len(evs) != 1 {
		t.Fatalf("%s events = %+v, want no second retry on the same head", eventAgentFaultRetried, evs)
	}
}

// Without a restart the retry waits 30 minutes from the last attempt.
func TestAnAgentFaultRetriesHalfAnHourAfterTheLastAttempt(t *testing.T) {
	h := newHarness(t)
	ran := h.failParked(agentFaultError)

	h.advance(20 * time.Minute)
	h.tick()
	h.wantState(2, store.PRNeedsAttention)
	if evs := h.events(eventAgentFaultRetried); len(evs) != 0 || h.roundsRun() != ran {
		t.Fatalf("retried before 30 minutes: events %+v, rounds %d → %d", evs, ran, h.roundsRun())
	}

	h.advance(11 * time.Minute)
	h.tick()
	h.tick()
	evs := h.events(eventAgentFaultRetried)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "minutes passed") {
		t.Fatalf("%s events = %+v, want one naming the wait", eventAgentFaultRetried, evs)
	}
	if h.roundsRun() != ran+1 {
		t.Fatalf("rounds %d → %d, want one more", ran, h.roundsRun())
	}
	h.wantState(2, store.PRNeedsAttention)
	h.advance(time.Hour)
	h.tick()
	if h.roundsRun() != ran+1 || len(h.events(eventAgentFaultRetried)) != 1 {
		t.Fatalf("a second retry on the same head: rounds %d, events %+v", h.roundsRun(), h.events(eventAgentFaultRetried))
	}
}

// Another failure stays parked, after a restart and an hour too.
func TestAnotherFailureIsNotRetriedAsAnAgentFault(t *testing.T) {
	h := newHarness(t)
	ran := h.failParked("pipeline: judge: report missing")

	h.restartOn(revA)
	h.advance(time.Hour)
	h.tick()
	h.wantState(2, store.PRNeedsAttention)
	if evs := h.events(eventAgentFaultRetried); len(evs) != 0 || h.roundsRun() != ran {
		t.Fatalf("another failure retried: events %+v, rounds %d → %d", evs, ran, h.roundsRun())
	}
}

// Only a fault of the agent or its pane counts, on the parked head.
func TestAgentFaultOf(t *testing.T) {
	for _, c := range []struct{ msg, head, want string }{
		{"3 attempts on bbbbbbb: error: " + agentFaultError, revB, "agent_not_ready"},
		{"3 attempts on bbbbbbb: error: herdr pane.send_keys: pane_not_found: pane w1:p2", revB, "pane_not_found"},
		{"3 attempts on bbbbbbb: timeout: no live agent session", revB, "no live agent session"},
		{"3 attempts on aaaaaaa: error: " + agentFaultError, revB, ""}, // another head
		{"3 attempts on bbbbbbb: error: boom", revB, ""},
		{"blocked: agent_not_ready", revB, ""}, // not a failed round's park
	} {
		if got := agentFaultOf(c.msg, c.head); got != c.want {
			t.Errorf("agentFaultOf(%q) = %q, want %q", c.msg, got, c.want)
		}
	}
}
