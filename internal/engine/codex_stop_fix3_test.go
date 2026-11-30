package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The rows of the rule fix round 3 protects (the NOT GO review of
// a6f22502): a hand step never weakens a Codex stop. Whatever the operator
// sets by hand on a PR, a cause the factory's stack links found stays in
// force, and a judge restarted mid-round reads the flag first.

// setFlagInFlight is setFlag while a round of PR #n is in flight (handle
// would wait for it): the set's answer.
func (h *harness) setFlagInFlight(n int, reason string) string {
	h.t.Helper()
	id := h.enqueue(ReqCodexFlag, CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: n}, Reason: reason})
	h.e.handleRequests(h.ctx)
	r := h.request(id)
	if r.State != store.RequestDone {
		h.t.Fatalf("codex-flag set = %s: %s", r.State, deref(r.Result))
	}
	return deref(r.Result)
}

// tickStops ticks once and fails unless PR #2's round in flight ends
// within ten seconds (its gate opened when it does not, so the test ends).
func (h *harness) tickStops(what string) {
	h.t.Helper()
	if err := h.e.Tick(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	id := h.pr(2).ID
	for deadline := time.Now().Add(10 * time.Second); h.e.roundActive(id); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			h.rd.mu.Lock()
			close(h.rd.gate)
			h.rd.mu.Unlock()
			h.t.Fatalf("B's Codex round runs on after %s", what)
		}
	}
	h.settle()
}

// tickGoesOn ticks once and fails unless PR #2's round in flight is not
// stopped by it.
func (h *harness) tickGoesOn(what string) {
	h.t.Helper()
	if err := h.e.Tick(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	h.e.mu.Lock()
	rh := h.e.rounds[h.pr(2).ID]
	stopped := rh == nil || rh.stop.flagged != nil
	h.e.mu.Unlock()
	if stopped || len(h.events("round.stopped")) != 0 {
		h.rd.mu.Lock()
		close(h.rd.gate)
		h.rd.mu.Unlock()
		h.t.Fatalf("%s stopped B's round in flight: %+v", what, h.events("round.stopped"))
	}
}

// wantFlagStopped fails unless PR #2's round stopped for its flag: nothing
// of it posts (one round.stopped event), the PR is back in line (queued)
// with words naming what, and its next round runs claude-judge and no
// Codex role.
func (h *harness) wantFlagStopped(what string) {
	h.t.Helper()
	cur := h.wantState(2, store.PRQueued)
	if !strings.Contains(deref(cur.LastError), "its round ran Codex while the PR was flagged") || !strings.Contains(deref(cur.LastError), what) {
		h.t.Fatalf("B's last error %q, want the flag's stop naming %q", deref(cur.LastError), what)
	}
	if evs := h.events("round.stopped"); len(evs) != 1 || !strings.Contains(evs[0].Message, "nothing of it posts") {
		h.t.Fatalf("round.stopped events %+v", evs)
	}
	if deref(cur.ReviewedSHA) != "" {
		h.t.Fatal("the stopped round's review was recorded")
	}
	h.rd.mu.Lock()
	h.rd.gate = nil
	h.rd.mu.Unlock()
	n := len(h.rd.all())
	h.advance(10 * time.Minute)
	h.tick()
	reqWantRounds(h.t, h, n+1)
	h.wantFallbackRound(n)
}

// P2: B's Codex round runs, B's own task is marked never for Codex, and a
// hand `codex-flag set` of B takes the place of the links' flag: (a) the
// links' flag written first by a reader, (b) the set as the first reader,
// (c) the set as the first reader and the links unread by the next tick
// (a held.json on B's walk that does not parse). The set's answer says the
// round ends at the next tick, the hand flag keeps the links' cause, and
// the tick stops the round: a round.stopped event, nothing of it posts, B
// back in line for claude-judge.
func TestAHandFlagInTheLinksPlaceKeepsTheirStopOfARoundInFlight(t *testing.T) {
	storetest.Parallel(t)
	for _, shape := range []string{"links first", "set first", "links unread at the tick"} {
		h, fx := linkHarness(t)
		a, b := fx.pair("PR-12906", "PR-12907")
		h.runningRound(2, "b1", false)
		h.wantCodexRound(0)
		fx.mark(b)
		if shape == "links first" {
			h.e.codexFlagNow(h.ctx, h.pr(2).ID) // a reader of B's flag: the links write it
			if f, ok := h.flagOf(2); !ok || f.By != linkFlagBy {
				t.Fatalf("%s: B's flag %+v, %v, want the links'", shape, f, ok)
			}
		}
		res := h.setFlagInFlight(2, "Codex warned about it elsewhere")
		if !strings.Contains(res, "the round in flight ends at the next tick if it runs a Codex role") {
			t.Fatalf("%s: the set's answer %q, want it to name the stop at the next tick", shape, res)
		}
		f, ok := h.flagOf(2)
		if !ok || f.By != cliFlagBy || !strings.Contains(f.LinkCause, "PR-12907, which this PR is the work of, is marked never for Codex") {
			t.Fatalf("%s: B's flag %+v, %v, want the hand flag keeping the links' cause", shape, f, ok)
		}
		if shape == "links unread at the tick" {
			fx.file(a.ID, "held.json", `[{"on": `)
		}
		h.tickStops("the hand flag in the links' place (" + shape + ")")
		h.wantFlagStopped("through the factory's stack links: the factory's task PR-12907")
	}
}

// A flag set by hand alone (the links give no cause) lets B's round
// finish, as its answer says; a cause the links find after it, B's own
// task marked while the round runs, stops the round at the next tick, as it
// would have with no hand flag.
func TestACauseTheLinksFindAfterAHandFlagStopsTheRoundInFlight(t *testing.T) {
	h, fx := linkHarness(t)
	_, b := fx.pair("PR-12908", "PR-12909")
	h.runningRound(2, "b1", false)
	res := h.setFlagInFlight(2, "Codex warned about it elsewhere")
	if !strings.Contains(res, "the round in flight finishes, `magnum abort talkable/talkable#2` stops it now") {
		t.Fatalf("the hand flag's answer %q, want the round to finish", res)
	}
	if f, ok := h.flagOf(2); !ok || f.By != cliFlagBy || f.LinkCause != "" {
		t.Fatalf("B's flag %+v, %v, want the hand flag alone", f, ok)
	}
	h.tickGoesOn("a hand flag with no cause of the links")
	h.advance(time.Minute)
	fx.mark(b)
	h.tickStops("the links' cause after the hand flag")
	h.wantFlagStopped("through the factory's stack links: the factory's task PR-12909")
}

// restartRound runs PR #2's first round with a script that, when its judge
// must start again, first runs flag (nil: none) on the PR's id, and
// returns what the restart answered and the agent starts before and after
// it.
func (h *harness) restartRound(flag func(prID int64) error) (before, after []string, restartErr error) {
	h.t.Helper()
	var mu sync.Mutex
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if in.RestartJudge == nil {
			return failRound(h.t, errors.New("the round has no RestartJudge"))
		}
		if flag != nil {
			if err := flag(in.PR.ID); err != nil {
				return failRound(h.t, err)
			}
		}
		b := agentStarts(h)
		err := in.RestartJudge(h.ctx)
		mu.Lock()
		restartErr, before, after = err, b, agentStarts(h)
		mu.Unlock()
		if err != nil {
			return pipeline.RoundResult{Outcome: pipeline.OutcomeStopped}, context.Canceled // the round's cancel cut it
		}
		return h.rd.posted(h.ctx, in, 1)
	}
	h.queuedPR(2, "b1")
	h.advance(time.Hour)
	h.tick()
	mu.Lock()
	defer mu.Unlock()
	return before, after, restartErr
}

// A round's judge restarted mid-round (its session gone) reads the PR's
// flag first: flagged since the round started, its own flag or a link's
// (A flagged, B stacked on A), no Codex judge starts again, and the round
// ends through the flag's stop (a round.stopped event, B back in line for
// claude-judge). The control: with no flag the judge starts again.
func TestAJudgeRestartedOnAPRFlaggedMidRoundStartsNoCodexJudge(t *testing.T) {
	storetest.Parallel(t)
	codexStarts := func(s []string) int {
		return len(slices.DeleteFunc(slices.Clone(s), func(x string) bool { return !strings.HasPrefix(x, "codex-judge:") }))
	}
	for _, shape := range []string{"own flag", "link flag"} {
		var h *harness
		flag := func(prID int64) error {
			v, err := CodexFlag{Kind: config.KindCodex, Role: "codex-review", Run: "r-9", At: h.clock.Now(), By: "round 1", Fallback: "claude-judge"}.marshal()
			if err != nil {
				return err
			}
			return h.st.SetKV(h.ctx, store.KVPRCodexFlag(prID), v)
		}
		what := "(round 1:"
		if shape == "link flag" {
			var fx *linkFactory
			h, fx = linkHarness(t)
			fx.pair("PR-12910", "PR-12911")
			own := flag
			flag = func(int64) error { // A flagged while B's round runs
				repo, err := h.st.RepoByFullName(h.ctx, "talkable/talkable")
				if err != nil {
					return err
				}
				pa, err := h.st.PRByRepoNumber(h.ctx, repo.ID, 1)
				if err != nil {
					return err
				}
				return own(pa.ID)
			}
			what = "talkable/talkable#1, a PR the factory's stacks link it to, is flagged"
		} else {
			h = newHarness(t)
		}
		before, after, err := h.restartRound(flag)
		if err == nil || !strings.Contains(err.Error(), "codex-judge runs on Codex, and the PR is flagged") {
			t.Fatalf("%s: the restart = %v, want it refused naming the flag", shape, err)
		}
		if codexStarts(after) != codexStarts(before) {
			t.Fatalf("%s: agent starts %v → %v, want no Codex judge started again", shape, before, after)
		}
		cur := h.wantState(2, store.PRQueued)
		if !strings.Contains(deref(cur.LastError), what) {
			t.Fatalf("%s: B's last error %q, want the flag's stop naming %q", shape, deref(cur.LastError), what)
		}
		if evs := h.events("round.stopped"); len(evs) != 1 || !strings.Contains(evs[0].Message, "nothing of it posts") {
			t.Fatalf("%s: round.stopped events %+v", shape, evs)
		}
		h.rd.mu.Lock()
		h.rd.script = nil
		h.rd.mu.Unlock()
		h.advance(10 * time.Minute)
		h.tick()
		reqWantRounds(t, h, 2)
		h.wantFallbackRound(1)
	}

	// While B's links cannot be read (a held.json on its walk that does not
	// parse): no Codex judge starts either, and B goes back in line, its
	// next round waiting until they read.
	u, ux := linkHarness(t)
	ua, _ := ux.pair("PR-12912", "PR-12913")
	before, after, err := u.restartRound(func(int64) error {
		ux.file(ua.ID, "held.json", `[{"on": `)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "PR-12912's held.json cannot be read") {
		t.Fatalf("the restart while the links cannot be read = %v, want it refused naming the held.json", err)
	}
	if codexStarts(after) != codexStarts(before) {
		t.Fatalf("agent starts %v → %v while the links cannot be read, want no Codex judge started again", before, after)
	}
	if cur := u.wantState(2, store.PRQueued); !strings.Contains(deref(cur.LastError), "PR-12912's held.json cannot be read") {
		t.Fatalf("B's last error %q, want the stop naming the held.json", deref(cur.LastError))
	}
	if evs := u.events("round.stopped"); len(evs) != 1 {
		t.Fatalf("round.stopped events %+v while the links cannot be read", evs)
	}

	g := newHarness(t)
	before, after, err = g.restartRound(nil)
	if err != nil {
		t.Fatalf("the restart with no flag: %v", err)
	}
	if codexStarts(after) != codexStarts(before)+1 {
		t.Fatalf("agent starts %v → %v, want the judge started again", before, after)
	}
	if evs := g.events("round.stopped"); len(evs) != 0 {
		t.Fatalf("round.stopped events %+v with no flag", evs)
	}
}
