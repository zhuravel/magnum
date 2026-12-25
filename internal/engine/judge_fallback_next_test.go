package engine

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// longIntervals makes a re-review wait hours after the round before it, so
// a round that starts without the clock moving passed the interval.
func longIntervals(h *harness) {
	h.cfg.Daemon.MinRereviewInterval = config.Duration{Duration: 2 * time.Hour}
	h.cfg.Daemon.DraftMinRereviewInterval = config.Duration{Duration: 2 * time.Hour}
}

// refusedReReview is draft PR #2 reviewed at b1, whose re-review of b2 (its
// second round) Codex refused.
func refusedReReview(t *testing.T, mods ...func(*harness)) *harness {
	t.Helper()
	h := newHarness(t, append([]func(*harness){longIntervals}, mods...)...)
	h.reviewedPR(2, "b1")
	h.advance(3 * time.Hour)
	reqPoll(h, prSpec{n: 2, head: "b2", draft: true})
	h.rd.script = refusedRound
	h.advance(30 * time.Minute)
	h.tick()
	h.rd.script = nil
	reqWantRounds(t, h, 2)
	return h
}

// wantFallbackRound fails unless round n (counted from 1) is the last and ran the
// fallback judge at head.
func wantFallbackRound(t *testing.T, h *harness, n int, head string) pipeline.RoundInput {
	t.Helper()
	reqWantRounds(t, h, n)
	in := h.rd.all()[n-1]
	names := strings.Join(roleNames(in.Roles), " ")
	if in.TargetSHA != head || !strings.Contains(names, "claude-judge") || strings.Contains(names, "codex") {
		t.Fatalf("round %d reviewed %s with %s, want %s with claude-judge and no Codex role", n, in.TargetSHA, names, head)
	}
	return in
}

// The live case of 2026-12-25: a draft's re-review was refused, and the PR
// then waited the draft re-review interval (2 hours) for its other judge.
// The next tick reviews it, and nothing about the refusal reads as the
// operator's: no toast, no error on the row, the event an info.
func TestARefusedRoundGoesOnAtOnceWithTheFallbackJudge(t *testing.T) {
	h := refusedReReview(t)
	pr := h.wantState(2, store.PRRereviewPending)
	if deref(pr.LastError) != "" || deref(pr.SkipReason) != "" || pr.Forced {
		t.Errorf("last_error %q, skip_reason %q, forced %v, want an ordinary waiting PR", deref(pr.LastError), deref(pr.SkipReason), pr.Forced)
	}
	h.wantToasts("flagged", 0)
	evs := h.events("pr.codex_flagged")
	if len(evs) != 1 || evs[0].Level != "info" || !strings.Contains(evs[0].Message, "Claude reviews this one") ||
		strings.Contains(evs[0].Message, "never reviewed") || strings.Contains(evs[0].Message, "clear") {
		t.Errorf("pr.codex_flagged events %+v", evs)
	}
	h.tick()
	wantFallbackRound(t, h, 3, "b2")
	h.wantState(2, store.PRReviewed)
	if _, ok := kvValue(h, kvPRFallbackDue(h.pr(2).ID)); ok {
		t.Error("the PR is still due at once after its round")
	}

	// The next push waits the interval as on any PR.
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b3", draft: true})
	h.advance(30 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 3)
}

// Only the refusal that newly sets the flag makes the PR due at once: a
// fallback judge that fails goes by the ordinary backoff and interval, and
// one that refuses too holds the PR for good.
func TestAFallbackJudgeThatFailsOrRefusesNeverLoops(t *testing.T) {
	storetest.Parallel(t)
	for name, script := range map[string]func(pipeline.RoundInput) (pipeline.RoundResult, error){
		"fails": func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
			return pipeline.RoundResult{Outcome: pipeline.OutcomeTimeout, Round: 3, TargetSHA: in.TargetSHA, Error: "the judge timed out"}, nil
		},
		"refuses": refusedByClaudeJudge,
	} {
		t.Run(name, func(t *testing.T) {
			h := refusedReReview(t)
			h.rd.script = script
			for range 20 {
				h.tick()
			}
			reqWantRounds(t, h, 3)
			if name == "refuses" {
				h.wantState(2, store.PRIneligible)
				h.wantToasts("Claude flagged · never reviewed again", 1)
			}
		})
	}
}

// A refusal on a PR that carries a flag already (set by hand while the
// round ran) waits as any re-review does.
func TestARefusalOfAPRFlaggedBeforeIsNotDueAtOnce(t *testing.T) {
	h := newHarness(t, longIntervals)
	h.reviewedPR(2, "b1")
	h.advance(3 * time.Hour)
	reqPoll(h, prSpec{n: 2, head: "b2"})
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if err := h.e.setCodexFlag(h.ctx, in.PR.ID, CodexFlag{Kind: "codex", Fallback: "claude-judge", By: cliFlagBy, At: h.clock.Now()}); err != nil {
			return failRound(t, err)
		}
		return refusedRound(in)
	}
	h.advance(30 * time.Minute)
	h.tick()
	h.rd.script = nil
	h.tick()
	reqWantRounds(t, h, 2)
	h.wantState(2, store.PRRereviewPending)
}

// The daemon restarts between the refusal and the next round: the record
// alone makes the PR due inside its interval.
func TestTheFallbackRoundIsDueAtOnceAfterARestart(t *testing.T) {
	storetest.Parallel(t)
	for _, kept := range []bool{true, false} {
		t.Run("record kept "+strconv.FormatBool(kept), func(t *testing.T) {
			h := refusedReReview(t)
			h.cfg.Daemon.MinRereviewInterval = config.Duration{Duration: 12 * time.Hour}
			h.cfg.Daemon.DraftMinRereviewInterval = config.Duration{Duration: 12 * time.Hour}
			if !kept {
				h.e.delKV(h.ctx, kvPRFallbackDue(h.pr(2).ID))
			}
			h.restartDaemon()
			h.tick()
			if !kept {
				reqWantRounds(t, h, 2)
				return
			}
			wantFallbackRound(t, h, 3, "b2")
		})
	}
}

// askFor enqueues a request, ticks once and returns it as answered.
func (h *harness) askFor(kind string, payload any) store.Request {
	h.t.Helper()
	id := h.enqueue(kind, payload)
	h.tick()
	return h.request(id)
}

// Fresh sessions a person asked for (magnum review --fresh) are what the
// fallback judge's round starts too.
func TestARefusedFreshReviewGoesOnFresh(t *testing.T) {
	h := newHarness(t, longIntervals)
	h.reviewedPR(2, "b1")
	h.rd.script = refusedRound
	if r := h.askFor(ReqReview, ReviewPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, Fresh: true}); r.State != store.RequestDone {
		t.Fatalf("the review: %s %q", r.State, deref(r.Result))
	}
	reqWantRounds(t, h, 2)
	h.rd.script = nil
	if v, _ := h.e.getKV(h.ctx, store.KVPRFresh(h.pr(2).ID)); v != "1" {
		t.Fatalf("fresh = %q after the refusal, want the request kept", v)
	}
	h.tick()
	if v, ok := kvValue(h, store.KVPRFresh(h.pr(2).ID)); ok {
		t.Errorf("fresh = %q after the fallback's round, want it served", v)
	}
}

// A full pass a person asked for stays one when its refused round's flag is
// cleared before the next round; the scheduler's goes with the record.
func TestAClearedFlagKeepsTheFullPassAPersonAskedFor(t *testing.T) {
	storetest.Parallel(t)
	for _, forced := range []bool{true, false} {
		t.Run("forced "+strconv.FormatBool(forced), func(t *testing.T) {
			h := refusedReReview(t)
			pr := h.pr(2)
			if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("forced", forced) }); err != nil {
				t.Fatal(err)
			}
			if err := writeKVJSON(h.ctx, h.e, kvPRFallbackDue(pr.ID), "fallback due", fallbackDue{At: h.clock.Now(), FullPass: "asked"}); err != nil {
				t.Fatal(err)
			}
			h.e.setKV(h.ctx, store.KVPRFresh(pr.ID), store.FreshFullPass)
			h.e.dropFallbackDue(h.ctx, pr.ID)
			if v, ok := kvValue(h, store.KVPRFresh(pr.ID)); ok != forced {
				t.Errorf("fresh = %q, %v; want it kept: %v", v, ok, forced)
			}
			if _, ok := kvValue(h, kvPRFallbackDue(pr.ID)); ok {
				t.Error("the PR is still due at once")
			}
		})
	}
}

// What made the PR due goes when its waiting round does: the flag cleared,
// or the head pushed back to the one reviewed.
func TestTheDueRecordGoesWithItsWaitingRound(t *testing.T) {
	storetest.Parallel(t)
	for name, end := range map[string]func(h *harness){
		"the flag cleared": func(h *harness) {
			h.askFor(ReqCodexFlag, CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, Clear: true})
		},
		"pushed back": func(h *harness) { reqPoll(h, prSpec{n: 2, head: "b1", draft: true}) },
	} {
		t.Run(name, func(t *testing.T) {
			h := refusedReReview(t)
			end(h)
			if v, ok := kvValue(h, kvPRFallbackDue(h.pr(2).ID)); ok {
				t.Errorf("the PR is still due at once: %s", v)
			}
		})
	}
}

// A refused full pass is followed by a full pass.
func TestARefusedFullPassIsFollowedByAFullPass(t *testing.T) {
	h := newHarness(t, longIntervals)
	h.reviewedPR(2, "b1")
	h.advance(time.Hour)
	h.rd.script = refusedRound
	id := h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}, Full: true})
	h.tick()
	if r := h.request(id); r.State != store.RequestDone {
		t.Fatalf("magnum review --full: %s %s", r.State, deref(r.Result))
	}
	reqWantRounds(t, h, 2)
	wantFullPass(t, "the refused round", h.rd.all()[1])
	h.rd.script = nil
	if !h.pr(2).Forced {
		t.Error("the review the operator asked for is no longer theirs")
	}
	h.tick()
	if in := wantFallbackRound(t, h, 3, "b1"); !in.FullPass || in.Kind != pipeline.KindRecovery {
		t.Errorf("the fallback's round: kind %s, full pass %v", in.Kind, in.FullPass)
	}
}

// A scheduled full pass too, in its own reason's words.
func TestARefusedScheduledFullPassKeepsItsReason(t *testing.T) {
	h := fullPassHarness(t, 1)
	h.reviewedPR(2, "b1")
	h.rd.script = refusedRound
	pollPR(h, 40*time.Minute, 2, "b2")
	h.advance(5 * time.Minute)
	h.tick()
	h.rd.script = nil
	h.tick()
	reqWantRounds(t, h, 3)
	if ins := h.rd.all(); !ins[1].FullPass || !ins[2].FullPass {
		t.Fatalf("full passes %v, %v, want both", ins[1].FullPass, ins[2].FullPass)
	}
	evs := h.events("round.full_pass")
	if len(evs) != 2 || evs[0].Message != evs[1].Message {
		t.Errorf("round.full_pass events %+v, want the same reason twice", evs)
	}
}

// The refused round reviewed nothing: it is taken back from the daily cap,
// so the last round of the day still goes on, and counts once.
func TestTheFallbackRoundPassesTheDailyCap(t *testing.T) {
	h := refusedReReview(t, func(h *harness) { h.cfg.Daemon.MaxRoundsPerPRPerDay = 2 })
	reqWantRoundsToday(t, h, 1)
	h.tick()
	wantFallbackRound(t, h, 3, "b2")
	reqWantRoundsToday(t, h, 2)
}

// A push that comes before the fallback's round waits its quiet period,
// never the re-review interval.
func TestAPushBeforeTheFallbackRoundWaitsItsQuietPeriodAlone(t *testing.T) {
	h := refusedReReview(t)
	h.advance(time.Second)
	reqPoll(h, prSpec{n: 2, head: "b3", draft: true})
	reqWantRounds(t, h, 2)
	h.advance(h.cfg.Daemon.PushQuietPeriod.Duration + time.Second)
	h.tick()
	wantFallbackRound(t, h, 3, "b3")
}

// A turn that paused and continued is refused: its start was recorded by
// the round before the pause, which nothing takes back.
func TestARefusedContinuedRoundGoesOnAtOnce(t *testing.T) {
	h := newHarness(t, longIntervals)
	h.reviewedPR(2, "b1")
	h.advance(3 * time.Hour)
	reqPoll(h, prSpec{n: 2, head: "b2"})
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if err := promptedRun(h.ctx, h.st, in, 2); err != nil {
			return failRound(t, err)
		}
		return pipeline.RoundResult{Outcome: pipeline.OutcomeOverloaded, Round: 2, TargetSHA: in.TargetSHA, Error: "overloaded"}, nil
	}
	h.advance(30 * time.Minute)
	h.tick()
	h.wantState(2, store.PRPaused)
	h.rd.script = refusedRound
	h.advance(20 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 3)
	if in := h.rd.all()[2]; in.Kind != kindContinue {
		t.Fatalf("the refused round is a %s, want a continue", in.Kind)
	}
	h.rd.script = nil
	h.tick()
	wantFallbackRound(t, h, 4, "b2")
}

// A mute, a pause and a close hold the fallback's round; quiet hours, which
// hold no round someone waits for, do not.
func TestWhatStillHoldsTheFallbackRound(t *testing.T) {
	storetest.Parallel(t)
	t.Run("mute", func(t *testing.T) {
		h := refusedReReview(t)
		h.muteRequest(ReqMute, 2)
		h.tick()
		reqWantRounds(t, h, 2)
	})
	t.Run("pause", func(t *testing.T) {
		h := refusedReReview(t)
		if _, err := h.e.requestPause(h.ctx, PausePayload{}, true); err != nil {
			t.Fatal(err)
		}
		h.tick()
		reqWantRounds(t, h, 2)
		if _, err := h.e.requestPause(h.ctx, PausePayload{}, false); err != nil {
			t.Fatal(err)
		}
		h.tick()
		wantFallbackRound(t, h, 3, "b2")
	})
	t.Run("closed", func(t *testing.T) {
		h := refusedReReview(t)
		if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("gh_state", store.GHClosed) }); err != nil {
			t.Fatal(err)
		}
		h.e.dispatch(h.ctx, tickState{herdrUp: true})
		h.settle()
		reqWantRounds(t, h, 2)
	})
	t.Run("quiet hours", func(t *testing.T) {
		h := refusedReReview(t)
		now := h.clock.Now().Local()
		h.cfg.Daemon.QuietHours = now.Add(-time.Hour).Format("15:04") + "-" + now.Add(time.Hour).Format("15:04")
		h.tick()
		wantFallbackRound(t, h, 3, "b2")
	})
}

// A review the operator asked for stays theirs: a dry run stays one, so
// nothing posts, and a mute set while the refused round ran holds it.
func TestTheFallbackRoundKeepsWhatTheOperatorAskedFor(t *testing.T) {
	ask := func(t *testing.T, during func(h *harness, in pipeline.RoundInput) error) *harness {
		t.Helper()
		h := newHarness(t, longIntervals)
		h.reviewedPR(2, "b1")
		h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
			if err := during(h, in); err != nil {
				return failRound(t, err)
			}
			return refusedRound(in)
		}
		h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}, DryRun: true, Roles: []string{"claude-simplify"}})
		h.tick()
		reqWantRounds(t, h, 2)
		h.rd.script = nil
		h.tick()
		return h
	}
	h := ask(t, func(*harness, pipeline.RoundInput) error { return nil })
	in := wantFallbackRound(t, h, 3, "b1")
	if !in.DryRun || !strings.Contains(strings.Join(in.Requested, " "), "claude-simplify") {
		t.Errorf("dry run %v, requested %v, want what was asked for", in.DryRun, in.Requested)
	}
	h = ask(t, func(h *harness, in pipeline.RoundInput) error {
		return h.st.UpdatePR(h.ctx, in.PR.ID, func(u *store.PRUpdate) { u.Set("muted", true) })
	})
	reqWantRounds(t, h, 2)
}

// A review request on GitHub that the refused round took is served by the
// fallback's round, on a draft the watch skips otherwise.
func TestTheFallbackRoundServesTheReviewRequestOfTheRefusedOne(t *testing.T) {
	h := draftSynced(t, longIntervals, withoutDrafts)
	h.rd.script = refusedRound
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b1", draft: true, requests: []github.ReviewRequestEvent{reqAsk(h, "alice", askedPoll)}})
	h.advance(30 * time.Minute)
	h.tick()
	h.wantState(2, store.PRQueued)
	h.rd.script = nil
	h.tick()
	wantFallbackRound(t, h, 2, "b1")
	h.wantState(2, store.PRReviewed)
}

// A post-merge review the operator asked for goes on too.
func TestARefusedPostMergeReviewGoesOnWithTheFallback(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	if err := h.st.TransitionPR(h.ctx, h.pr(2).ID, []string{store.PRReviewed}, store.PRClosed, func(u *store.PRUpdate) {
		u.Set("gh_state", store.GHMerged)
		u.Set("head_sha", "b2")
	}); err != nil {
		t.Fatal(err)
	}
	h.open(prSpec{n: 1, head: "base1"})
	h.rd.script = refusedRound
	id := h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
	h.tick()
	if r := h.request(id); r.State != store.RequestDone {
		t.Fatalf("magnum review: %s %s", r.State, deref(r.Result))
	}
	reqWantRounds(t, h, 2)
	h.rd.script = nil
	h.tick()
	if in := wantFallbackRound(t, h, 3, "b2"); !in.PostMerge {
		t.Error("the fallback's round is no post-merge review")
	}
	h.wantState(2, store.PRClosed)
}

// A fix loop whose re-review Codex refuses waits for the fallback judge's,
// which starts at once, and asks nobody anything meanwhile.
func TestAFixLoopWaitsForTheFallbackJudgesReReview(t *testing.T) {
	h, git := fixHarness(t)
	loopToReReview(t, h, git, findings(nil, "APPROVED"))
	h.rd.mu.Lock()
	then := h.rd.script
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if strings.Contains(strings.Join(roleNames(in.Roles), " "), "codex") {
			return refusedRound(in)
		}
		return then(in)
	}
	h.rd.mu.Unlock()
	reqPoll(h, prSpec{n: 2, head: fixPushed, author: "zhuravel"})
	if st, ok := h.fixStateOf(2); !ok || st.Phase != FixPhaseReviewing {
		t.Fatalf("fix state = %+v, %v; want the loop waiting for its re-review", st, ok)
	}
	h.wantState(2, store.PRRereviewPending)
	h.tick()
	h.wantState(2, store.PRReviewed)
	if _, ok := h.fixStateOf(2); ok {
		t.Error("the loop goes on after a clean re-review")
	}
	if ev, ok := h.fixEvent("fix.failed"); ok {
		t.Errorf("fix.failed: %q", ev.Message)
	}
	h.wantToasts("needs attention", 0)
}

// The factory's re-review of its push that Codex refuses goes on the same
// way: the PR keeps the factory's fix, and the fallback judge's round names
// its one end, posted, so the factory's loop never ends for the refusal.
func TestTheFactorysReReviewGoesOnWithTheFallbackJudge(t *testing.T) {
	h := leaseHarness(t, &fakeLease{})
	h.rd.mu.Lock()
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if strings.Contains(strings.Join(roleNames(in.Roles), " "), "codex") {
			return refusedRound(in)
		}
		return h.rd.posted(h.ctx, in, 0)
	}
	h.rd.mu.Unlock()
	ref := fixwork.FixRef{Work: 7, Cycle: 1, Head: "b2"}
	if r := h.reReviewOf(ref); r.State != store.RequestDone {
		t.Fatalf("the factory's re-review: %s %q", r.State, deref(r.Result))
	}
	h.tick()
	if evs := h.fixEvents("fix.factory_round"); len(evs) != 0 {
		t.Fatalf("fix.factory_round for a refused round that goes on: %+v", evs)
	}
	if !h.pr(2).Forced {
		t.Error("the re-review is no longer the factory's forced one")
	}
	h.tick()
	if outcome, by := factoryRoundOf(t, h, ref); outcome != pipeline.OutcomePosted || by != "" {
		t.Errorf("fix.factory_round = %s by %q, want posted", outcome, by)
	}
	if r, raw := h.e.fixRefOf(h.ctx, h.pr(2).ID); r != nil {
		t.Errorf("the PR keeps the fix after its re-review: %s", raw)
	}
}

// A flagged PR that a failed round, an agent fault or a lost login parked
// is retried by itself, as any PR is, while a fallback judge reviews it;
// one that its flag holds stays parked.
func TestAParkedPRItsFallbackJudgeReviewsIsRetriedAsAnyPR(t *testing.T) {
	storetest.Parallel(t)
	flag := func(h *harness, fallback string) {
		h.t.Helper()
		b, err := json.Marshal(CodexFlag{Kind: config.KindCodex, Role: "codex-judge", Run: "r-1", At: h.clock.Now(), By: "round 1", Fallback: fallback})
		if err != nil {
			h.t.Fatal(err)
		}
		if err := h.st.SetKV(h.ctx, store.KVPRCodexFlag(h.pr(2).ID), string(b)); err != nil {
			h.t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, event string
		park, retry func(h *harness)
	}{
		{"a failed round, on a new build", "pr.retried_after_restart",
			func(h *harness) { h.failParked("pipeline: new judge run: unknown role") }, func(h *harness) { h.restartOn(revB) }},
		{"an agent fault, after a restart", eventAgentFaultRetried,
			func(h *harness) { h.failParked(agentFaultError) }, func(h *harness) { h.restartOn(revA) }},
		{"a lost login, once it is back", eventLoginBack,
			func(h *harness) {
				h.reviewedPR(2, "b1")
				h.pushB2()
				h.parkedOn(pipeline.OutcomeBlocked, blockedOnLogin)
			}, func(h *harness) { h.startup(); h.tick() }},
	} {
		for fallback, retried := range map[string]bool{"claude-judge": true, "": false} {
			t.Run(c.name+", fallback "+strconv.Quote(fallback), func(t *testing.T) {
				h := newHarness(t)
				c.park(h)
				h.wantState(2, store.PRNeedsAttention)
				flag(h, fallback)
				c.retry(h)
				if n := len(h.events(c.event)); (n == 1) != retried {
					t.Fatalf("%d %s events, the PR %s; want it retried: %v", n, c.event, h.pr(2).State, retried)
				}
			})
		}
	}
}
