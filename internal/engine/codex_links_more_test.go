package engine

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// The rows the GO review of 6085fd98 asked for (its P3s) of magnum's rounds
// going by the factory's stack links (codex_links_test.go has the first
// ones and their rig).

// clearB clears PR #2's flag as `magnum codex-flag clear` does and returns
// the answer.
func (h *harness) clearB() string {
	h.t.Helper()
	id := h.enqueue(ReqCodexFlag, CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, Clear: true})
	h.handle()
	r := h.request(id)
	if r.State != store.RequestDone {
		h.t.Fatalf("clear = %s %q", r.State, deref(r.Result))
	}
	return deref(r.Result)
}

// A clear stands against a linked task's mark from before it, and one
// after it flags the PR again (P3-1): B, linked to A and C, is flagged
// through A's mark and cleared, the answer naming the mark it passes over;
// B's next round has its Codex roles; then C is marked, after the clear,
// and B is flagged again, naming C.
func TestAClearStandsAgainstALinkedMarkFromBeforeIt(t *testing.T) {
	h, fx := linkHarness(t)
	a, b := fx.pair("PR-12984", "PR-12985")
	c := fx.task("PR-12986")
	fx.file(b.ID, "held.json", fmt.Sprintf(`[{"on": %d, "key": "PR-12984", "head": "a1"}, {"on": %d, "key": "PR-12986", "head": ""}]`, a.ID, c.ID))
	fx.file(c.ID, "held.json", fmt.Sprintf(`[{"on": %d, "key": "PR-12985", "head": "", "above": true}]`, b.ID))
	fx.mark(a)
	h.advance(time.Minute)
	h.reviewedPR(2, "b1")
	h.wantFallbackRound(0)
	h.wantLinkFlag(2, "PR-12984, a task the factory's stacks link it to, is marked never for Codex")
	h.advance(time.Minute)
	if res := h.clearB(); !strings.Contains(res, "it passes over what the factory's stacks link it to now: the mark of PR-12984") {
		t.Fatalf("clear = %q, want it to name A's mark", res)
	}
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2"})
	h.advance(30 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 2)
	h.wantCodexRound(1)
	h.advance(time.Minute)
	fx.mark(c)
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b3"})
	h.wantLinkFlag(2, "PR-12986, a task the factory's stacks link it to, is marked never for Codex")
}

// The PR's own task's mark from before a clear is passed over, and one
// after it flags the PR again: B's own task marked flags B, the clear
// names that mark, and B's next round has its Codex roles; and B, flagged
// through A's flag and cleared, is flagged again when the factory marks
// B's own task after the clear.
func TestAClearStandsAgainstTheOwnTasksMarkFromBeforeIt(t *testing.T) {
	h, fx := linkHarness(t)
	own := fx.task("PR-12987")
	fx.published(own, 2)
	fx.mark(own)
	h.advance(time.Minute)
	h.reviewedPR(2, "b1")
	h.wantFallbackRound(0)
	h.wantLinkFlag(2, "the factory's task PR-12987, which this PR is the work of")
	h.advance(time.Minute)
	if res := h.clearB(); !strings.Contains(res, "the mark of PR-12987, its own task") {
		t.Fatalf("clear = %q, want it to name the own task's mark", res)
	}
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2"})
	h.advance(30 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 2)
	h.wantCodexRound(1)

	g, gx := linkHarness(t)
	_, b := gx.pair("PR-12988", "PR-12989")
	g.reviewedPR(2, "b1")
	g.rawFlag(1)
	g.advance(time.Minute)
	reqPoll(g, prSpec{n: 2, head: "b2"})
	g.wantLinkFlag(2, "talkable/talkable#1")
	g.advance(time.Minute)
	if res := g.clearB(); !strings.Contains(res, "the flag of talkable/talkable#1") {
		t.Fatalf("clear = %q, want it to name A's flag", res)
	}
	g.advance(time.Minute)
	gx.mark(b) // the factory's later tick marks B's own task, after the clear
	g.advance(time.Minute)
	reqPoll(g, prSpec{n: 2, head: "b3"})
	g.wantLinkFlag(2, "the factory's task PR-12989, which this PR is the work of")
}

// A flag the factory's request writes ends a Codex round in flight at the
// next tick, as its answer says; a flag set by hand lets the round finish,
// as its answer says (P3-4).
func TestTheFactorysFlagEndsARoundInFlightAndAHandFlagLetsItFinish(t *testing.T) {
	h := newHarness(t)
	pr := h.runningRound(2, "b1", false)
	id := h.enqueue(ReqCodexFlag, CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, By: "the factory",
		Kind: config.KindCodex, Role: "fx-cause", Run: "r-9", Head: "b1", Reason: "Codex refused fx-cause of the factory's task 3 as a cybersecurity risk"})
	h.e.handleRequests(h.ctx)
	if r := h.request(id); r.State != store.RequestDone || !strings.Contains(deref(r.Result), "the round in flight ends at the next tick if it runs a Codex role") {
		t.Fatalf("the factory's request = %s %q", r.State, deref(r.Result))
	}
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); h.e.roundActive(pr.ID); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			h.rd.mu.Lock()
			close(h.rd.gate)
			h.rd.mu.Unlock()
			t.Fatal("the round runs on after the factory's flag")
		}
	}
	h.settle()
	h.wantState(2, store.PRQueued)
	if evs := h.events("round.stopped"); len(evs) != 1 || !strings.Contains(evs[0].Message, "(the factory:") {
		t.Fatalf("round.stopped events %+v, want one naming the factory's flag", evs)
	}

	g := newHarness(t)
	gpr := g.runningRound(2, "b1", false)
	id = g.enqueue(ReqCodexFlag, CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, Reason: "Codex warned about it elsewhere"})
	g.e.handleRequests(g.ctx)
	if r := g.request(id); r.State != store.RequestDone ||
		!strings.Contains(deref(r.Result), "the round in flight finishes, `magnum abort talkable/talkable#2` stops it now") {
		t.Fatalf("the hand flag = %s %q", r.State, deref(r.Result))
	}
	if err := g.e.Tick(g.ctx); err != nil {
		t.Fatal(err)
	}
	g.e.mu.Lock()
	stopped := g.e.rounds[gpr.ID] != nil && g.e.rounds[gpr.ID].stop.flagged != nil
	g.e.mu.Unlock()
	g.rd.mu.Lock()
	close(g.rd.gate)
	g.rd.mu.Unlock()
	g.settle()
	if stopped || len(g.events("round.stopped")) != 0 {
		t.Fatalf("a flag set by hand stopped the round in flight: %+v", g.events("round.stopped"))
	}
}

// A linked PR whose flag cannot be read holds the stacked PR's Codex work
// (P3-5): A's flag row fails its read, so B's round does not start, B's
// wait names A's flag, and no caller gets a Codex role.
func TestAStackedPRWaitsWhileItsLinkedPRsFlagCannotBeRead(t *testing.T) {
	h, fx := linkHarness(t)
	fx.pair("PR-12990", "PR-12991")
	h.queuedPR(2, "b1")
	failKVRead(h, store.KVPRCodexFlag(h.pr(1).ID))
	h.advance(5 * time.Minute)
	h.tick()
	h.wantLinksWait(2, "the Codex flag of talkable/talkable#1, a PR the factory's stacks link it to")
}

// A PR tied to its task by the task's PR work alone (task_id set, no
// pr_links row) goes by the links too (P3-6).
func TestAPRTiedToItsTaskByItsPRWorkAloneGoesByTheLinks(t *testing.T) {
	h, fx := linkHarness(t)
	a, b := fx.task("PR-12992"), fx.task("PR-12993")
	fx.published(a, 1)
	w, err := fx.reg.EnsurePRWork(h.ctx, "talkable/talkable", 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.reg.UpdatePRWork(h.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Task(b.ID) }); err != nil {
		t.Fatal(err)
	}
	fx.stacked(b, a)
	h.queuedPR(2, "b1")
	h.rawFlag(1)
	h.advance(5 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 1)
	h.wantFallbackRound(0)
	h.wantLinkFlag(2, "talkable/talkable#1")
}

// The in-flight stop never hits a round past its pipeline (P3-7): B's
// round posts, and while it settles (its sidebar's result token, before its
// end) A is flagged and the links are read again, as at a tick in between:
// neither the link's stop nor a close on GitHub stops the round, no
// round.stopped event, B's review is recorded, and its next round runs on
// the fallback judge.
func TestARoundPastItsPipelineIsStoppedByNoFlagAndNoClose(t *testing.T) {
	var hook atomic.Pointer[func()]
	h, fx := linkHarness(t, func(h *harness) {
		prev := h.d.Sidebar
		h.d.Sidebar = func(ctx context.Context, ws string, tokens map[string]string) error {
			if !strings.HasPrefix(tokens["magnum"], "reviewing") {
				if f := hook.Swap(nil); f != nil {
					(*f)()
				}
			}
			if prev == nil {
				return nil
			}
			return prev(ctx, ws, tokens)
		}
	})
	fx.pair("PR-12994", "PR-12995")
	h.queuedPR(2, "b1")
	flagA := func() {
		v, err := CodexFlag{Kind: config.KindCodex, Role: "codex-judge", Run: "r-1", At: h.clock.Now(), By: "round 1"}.marshal()
		if err == nil {
			err = h.st.SetKV(h.ctx, store.KVPRCodexFlag(h.pr(1).ID), v)
		}
		if err != nil {
			t.Error(err)
			return
		}
		h.e.stackLinks.reset() // a tick's new read
		h.e.stopLinkedRounds(h.ctx)
		if stop := h.e.stopClosedRound(h.pr(2).ID, closeStop{state: store.GHMerged, count: 2}); stop != nil {
			t.Error("a close on GitHub stops a round past its pipeline")
		}
	}
	hook.Store(&flagA)
	h.advance(5 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 1)
	h.wantCodexRound(0)
	if hook.Load() != nil {
		t.Fatal("the round's settle never ran the hook")
	}
	if evs := h.events("round.stopped"); len(evs) != 0 {
		t.Fatalf("round.stopped events %+v for a round that posted", evs)
	}
	h.wantState(2, store.PRReviewed)
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2"})
	h.advance(30 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 2)
	h.wantFallbackRound(1)
	h.wantLinkFlag(2, "talkable/talkable#1")
}
