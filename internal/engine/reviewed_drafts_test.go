package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

const skippedDraft = "draft PR (include_drafts = false)"

// wantSkippedDraft checks that PR #2 is left out as a draft.
func (h *harness) wantSkippedDraft(when string) {
	h.t.Helper()
	if pr := h.wantState(2, store.PRIneligible); deref(pr.SkipReason) != skippedDraft {
		h.t.Fatalf("%s: skip_reason = %q", when, deref(pr.SkipReason))
	}
}

// requestedDraft is PR #2, a draft at d1 reviewed once because alice asked;
// it returns her request, which GitHub keeps on the timeline.
func (h *harness) requestedDraft() github.ReviewRequestEvent {
	h.t.Helper()
	reqPoll(h, prSpec{n: 2, head: "d1", draft: true})
	h.wantSkippedDraft("before the request")
	h.advance(time.Minute)
	ask := reqAsk(h, "alice", askedPoll)
	reqPoll(h, prSpec{n: 2, head: "d1", draft: true, request: true, requests: []github.ReviewRequestEvent{ask}})
	h.advance(time.Minute)
	h.tick()
	reqWantRounds(h.t, h, 1)
	h.wantState(2, store.PRReviewed)
	return ask
}

// Once magnum reviewed a draft, its later pushes are re-reviewed without
// another request, on the draft interval, and the event says why.
func TestAReviewedDraftsNextPushIsReReviewedOnTheDraftInterval(t *testing.T) {
	h := draftSynced(t)
	ask := h.requestedDraft()
	reviewed := h.clock.Now()
	for i, head := range []string{"d2", "d3"} {
		h.advance(time.Minute)
		reqPoll(h, prSpec{n: 2, head: head, draft: true, requests: []github.ReviewRequestEvent{ask}})
		h.wantState(2, store.PRRereviewPending)
		if w := waitOf(t, h, 2); w.Reason != WaitDraftInterval || !w.Until.Equal(reviewed.Add(2*time.Hour)) {
			t.Fatalf("%s waits for %+v, want the draft interval until %v", head, w, reviewed.Add(2*time.Hour))
		}
		h.advance(time.Hour)
		h.tick()
		reqWantRounds(t, h, i+1)
		h.advance(time.Hour)
		h.tick()
		reqWantRounds(t, h, i+2)
		if in := h.lastRound(); in.Kind != pipeline.KindRereview || in.TargetSHA != head {
			t.Fatalf("round = %s of %s, want the re-review of %s", in.Kind, in.TargetSHA, head)
		}
		h.wantState(2, store.PRReviewed)
		reviewed = h.clock.Now()
	}
	evs := kindOf(subjectEvents(t, h, "pr:talkable/talkable#2"), "pr.rereview_pending")
	if len(evs) != 2 || !strings.Contains(evs[0].Message, followedDraftWhy) {
		t.Fatalf("pr.rereview_pending events: %+v", evs)
	}
}

// A PR reviewed while it was ready goes on after it is turned back into a
// draft; with include_reviewed_drafts = false its next push is skipped.
func TestAPRReviewedWhileReadyGoesOnAsADraft(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		mod   func(*harness)
		state string
	}{{"the default", withoutDrafts, store.PRRereviewPending}, {"the key off", withoutReviewedDrafts, store.PRIneligible}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.mod)
			h.reviewedPR(2, "b1")
			h.advance(time.Minute)
			reqPoll(h, prSpec{n: 2, head: "b1", draft: true})
			h.wantState(2, store.PRReviewed)
			h.advance(time.Minute)
			reqPoll(h, prSpec{n: 2, head: "b2", draft: true})
			h.wantState(2, tc.state)
			h.advance(3 * time.Hour)
			h.tick()
			reqWantRounds(t, h, map[bool]int{true: 2, false: 1}[tc.state == store.PRRereviewPending])
		})
	}
}

// A re-review that waits when its PR turns into a draft keeps waiting.
func TestAWaitingReReviewOutlivesTheTurnIntoADraft(t *testing.T) {
	h := newHarness(t, withoutDrafts)
	h.reviewedPR(2, "b1")
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2"})
	h.wantState(2, store.PRRereviewPending)
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2", draft: true})
	h.wantState(2, store.PRRereviewPending)
}

// A round that posted nothing (magnum review --no-post) did not start the
// draft's reviews: its next push is skipped as before.
func TestADryRunOnADraftDoesNotStartItsReviews(t *testing.T) {
	h := draftSynced(t)
	reqPoll(h, prSpec{n: 2, head: "d1", draft: true})
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeDryRun, Event: "COMMENT", TargetSHA: in.TargetSHA}, nil
	}
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}, DryRun: true})
	for range 3 {
		h.advance(time.Minute)
		h.tick()
	}
	reqWantRounds(t, h, 1)
	if pr := h.pr(2); deref(pr.ReviewedSHA) != "" {
		t.Fatalf("reviewed_sha = %q after a dry run", *pr.ReviewedSHA)
	}
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "d2", draft: true})
	h.wantSkippedDraft("the push after a dry run")
	h.advance(3 * time.Hour)
	h.tick()
	reqWantRounds(t, h, 1)
}

// A dry-run daemon runs no round, so it starts no draft's reviews either.
func TestADryRunDaemonStartsNoDraftsReviews(t *testing.T) {
	h := draftSynced(t, func(h *harness) { h.d.DryRun = true })
	h.advance(time.Minute)
	ask := reqAsk(h, "alice", askedPoll)
	reqPoll(h, prSpec{n: 2, head: "d1", draft: true, request: true, requests: []github.ReviewRequestEvent{ask}})
	h.advance(time.Minute)
	h.tick()
	reqWantRounds(t, h, 0)
	if pr := h.wantState(2, store.PRQueued); deref(pr.ReviewedSHA) != "" || followedDraft(h.cfg.Watches[0], pr) {
		t.Fatalf("a dry-run daemon's draft counts as reviewed (%q)", deref(pr.ReviewedSHA))
	}
}

// The daily cap holds a followed draft's re-review as a ready PR's.
func TestTheDailyCapHoldsAFollowedDraft(t *testing.T) {
	h := newHarness(t, withoutDrafts, func(h *harness) { h.cfg.Daemon.MaxRoundsPerPRPerDay = 1 })
	h.reviewedPR(2, "b1")
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2", draft: true})
	h.advance(3 * time.Hour) // past the draft interval
	h.tick()
	h.wantState(2, store.PRRereviewPending)
	if w := waitOf(t, h, 2); w.Reason != WaitCap {
		t.Fatalf("wait = %+v, want the daily cap", w)
	}
	reqWantRounds(t, h, 1)
}

// A draft at its reviewed head answers a reply and red CI as a ready PR
// does; with include_reviewed_drafts = false neither starts a round.
func TestARepliedToOrRedFollowedDraftGetsTheJudgesRound(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		mod  func(*harness)
		want int
	}{{"the default", withoutDrafts, 2}, {"the key off", withoutReviewedDrafts, 1}} {
		t.Run("a reply, "+tc.name, func(t *testing.T) {
			h := newHarness(t, tc.mod)
			h.reviewedPR(2, "b1")
			h.advance(10 * time.Minute)
			reqPoll(h, prSpec{n: 2, head: "b1", draft: true})
			h.advance(time.Minute)
			reqPoll(h, prSpec{n: 2, head: "b1", draft: true, remarks: []github.Remark{threadReply(h, "alice")}})
			h.advance(3 * time.Minute)
			h.tick()
			reqWantRounds(t, h, tc.want)
			if in := h.lastRound(); tc.want == 2 && (!in.SameHead || in.Replies != 1) {
				t.Fatalf("round = same head %v, %d replies, want the reply round", in.SameHead, in.Replies)
			}
		})
		t.Run("red CI, "+tc.name, func(t *testing.T) {
			h := newHarness(t, tc.mod)
			ciReviewedPR(h)
			h.advance(10 * time.Minute)
			reqPoll(h, prSpec{n: 2, head: "b1", draft: true})
			redCI(h, rspec)
			h.tick()
			reqWantRounds(t, h, tc.want)
			if in := h.lastRound(); tc.want == 2 && (!in.SameHead || !in.CIRed) {
				t.Fatalf("round = same head %v, CI red %v, want the judge check", in.SameHead, in.CIRed)
			}
		})
	}
}

// startedAfter is PR #2 reviewed at b1, skipped as a draft at b2 with the key
// off, whose delta is files, and then taken up by a start with the key on.
func startedAfter(t *testing.T, files []github.FileDelta, mods ...func(*harness)) *harness {
	t.Helper()
	h := newHarness(t, append(mods, withoutReviewedDrafts)...)
	h.reviewedPR(2, "b1")
	reqSetFiles(h, "b1...b2", files)
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2", draft: true})
	h.wantSkippedDraft("with the key off")
	h.advance(3 * time.Hour) // past the draft interval
	followDraftsFromAStart(h)
	return h
}

// followDraftsFromAStart starts a new daemon with include_reviewed_drafts at
// its default.
func followDraftsFromAStart(h *harness) {
	h.t.Helper()
	reqWatches(func(w *config.Watch) { w.IncludeReviewedDrafts = nil })(h)
	h.e = New(h.d)
	h.startup()
}

// The start measures the push a reviewed draft was skipped for, for the
// threshold: a small one is held by it, a large one is re-reviewed. It never
// settles one: a trivial push gets one ordinary re-review, by every role.
func TestAStartMeasuresThePushOfAReviewedDraft(t *testing.T) {
	storetest.Parallel(t)
	t.Run("docs only", func(t *testing.T) {
		h := startedAfter(t, docsOnly)
		if pr := h.wantState(2, store.PRRereviewPending); deref(pr.ReviewedSHA) != "b1" {
			t.Fatalf("reviewed_sha %q, want the push not settled", deref(pr.ReviewedSHA))
		}
		for range 3 {
			h.tick()
			h.advance(3 * time.Hour)
		}
		reqWantRounds(t, h, 2)
		if in := h.lastRound(); in.TargetSHA != "b2" || in.SameHead || len(in.Roles) < 2 {
			t.Fatalf("round of %s, same head %v, roles %v, want the ordinary re-review of b2", in.TargetSHA, in.SameHead, roleNames(in.Roles))
		}
		if n := len(trivialEvents(t, h)); n != 0 {
			t.Fatalf("pr.trivial_delta events = %d, want none", n)
		}
	})
	t.Run("a small delta", func(t *testing.T) {
		h := startedAfter(t, rubyMixed, withoutDeltaCheck)
		h.tick()
		h.wantState(2, store.PRRereviewPending)
		if w := waitOf(t, h, 2); w.Reason != WaitDelta {
			t.Fatalf("wait = %+v, want the small-delta threshold", w)
		}
		reqWantRounds(t, h, 1)
	})
	t.Run("a large delta", func(t *testing.T) {
		big := []github.FileDelta{{Path: "app/a.rb", Status: "modified",
			Patch: "@@ -0,0 +1,60 @@" + strings.Repeat("\n+  call(1)", 60)}}
		h := startedAfter(t, big, withoutDeltaCheck)
		h.tick()
		reqWantRounds(t, h, 2)
		if in := h.lastRound(); in.TargetSHA != "b2" {
			t.Fatalf("round of %s, want b2", in.TargetSHA)
		}
	})
}

// A base merge whose git check still runs when the filters let the draft in
// again, or ran when a filter left it out, may turn out trivial: git's
// answer settles neither, and the draft gets its re-review.
func TestGitsAnswerSettlesNoPushOfADraftThatWasLeftOut(t *testing.T) {
	storetest.Parallel(t)
	for _, live := range []bool{true, false} {
		t.Run(map[bool]string{true: "measured before it was left out", false: "pushed while it was left out"}[live], func(t *testing.T) {
			w := newGitWorld(t)
			_, h1, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", "class Rate\n  def value\n    0.1\n  end\nend\n", "require 'json'\nclass Rate\nend\n")
			if !w.mergeMaster() {
				t.Fatal("the merge conflicts")
			}
			h2 := w.git("rev-parse", "HEAD")
			q := staging.MergeQuery{Reviewed: h1, Base: w.git("merge-base", "master", h2), Head: h2}
			c := w.client(nil)
			w.gate.hold("merge-tree")
			h := newHarness(t, withoutDrafts, func(h *harness) { h.d.Merges = c }, skipsWIP)
			h.reviewedPR(2, h1)
			setPushFiles2(h, h1, h2, ownBefore, ownAfterMerge, q.Base)
			push := func(labels ...string) {
				h.advance(time.Minute)
				reqPoll(h, prSpec{n: 2, head: h2, draft: true, labels: labels})
			}
			if live {
				push()
				if rec := wantPending(t, h, h.pr(2), h1); !rec.GitPending {
					t.Fatalf("delta record %+v, want it pending on git", rec)
				}
			}
			push("WIP")
			h.wantState(2, store.PRIneligible)
			if live {
				w.gate.let()
				awaitMerge(t, c, q)
				push()
			} else {
				push()
				h.wantState(2, store.PRRereviewPending)
				w.gate.let()
				awaitMerge(t, c, q)
			}
			for range 3 {
				h.advance(3 * time.Hour)
				h.tick()
			}
			reqWantRounds(t, h, 2)
			if n := len(trivialEvents(t, h)); n != 0 {
				t.Fatalf("pr.trivial_delta events = %d, want none", n)
			}
		})
	}
}

// Dispatch's second look does not settle a small delta the catch-up kept in
// the same run, though the push would measure as trivial by then: the round
// runs.
func TestDispatchSettlesNoSmallDeltaTheCatchUpKept(t *testing.T) {
	h := startedAfter(t, rubyMixed, withoutDeltaCheck)
	h.tick()
	if w := waitOf(t, h, 2); w.Reason != WaitDelta {
		t.Fatalf("setup: wait = %+v, want the small delta's hold", w)
	}
	reqSetFiles(h, "b1...b2", docsOnly)
	h.advance(3 * time.Hour) // past rereview_max_wait
	h.tick()
	reqWantRounds(t, h, 2)
	if in := h.lastRound(); in.TargetSHA != "b2" {
		t.Fatalf("round of %s, want b2", in.TargetSHA)
	}
	if n := len(trivialEvents(t, h)); n != 0 {
		t.Fatalf("pr.trivial_delta events = %d, want none", n)
	}
}

// An approval of the App's dismissed while the draft was left out is
// replaced: the start re-reviews the draft although its push is trivial.
func TestAStartReplacesTheApprovalDismissedWhileTheDraftWasLeftOut(t *testing.T) {
	h := newHarness(t, appGitHub, withoutReviewedDrafts)
	approving(h, "APPROVED")
	h.reviewedPR(2, "b1")
	reqSetFiles(h, "b1...b2", docsOnly)
	for range 2 { // the push, then the poll that dismisses the approval
		h.advance(3 * time.Minute)
		reqPoll(h, prSpec{n: 2, head: "b2", draft: true})
	}
	h.wantSkippedDraft("with the key off")
	if pr := h.pr(2); deref(pr.LastReviewEvent) != "DISMISSED" {
		t.Fatalf("last review = %q, want the approval dismissed", deref(pr.LastReviewEvent))
	}
	h.advance(3 * time.Hour)
	followDraftsFromAStart(h)
	h.tick()
	reqWantRounds(t, h, 2)
	if pr := h.wantState(2, store.PRReviewed); deref(pr.LastReviewEvent) != "APPROVED" || deref(pr.ReviewedSHA) != "b2" {
		t.Fatalf("last review = %q at %q, want a new one of b2", deref(pr.LastReviewEvent), deref(pr.ReviewedSHA))
	}
}

// skipsWIP leaves PRs labelled WIP out of every watch.
var skipsWIP = reqWatches(func(w *config.Watch) { w.SkipLabels = []string{"WIP"} })

// A review request declined while a label kept a followed draft out gets its
// round when the label goes, though the push since the review is trivial.
func TestADeclinedRequestOnAFollowedDraftIsServedWhenTheLabelGoes(t *testing.T) {
	h := newHarness(t, statusOn, withoutDrafts, skipsWIP)
	h.reviewedPR(2, "b1")
	reqSetFiles(h, "b1...b2", docsOnly)
	h.advance(3 * time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2", draft: true, labels: []string{"WIP"}})
	h.advance(3 * time.Minute)
	ask := []github.ReviewRequestEvent{reqAsk(h, "alice", askedPoll)}
	reqPoll(h, prSpec{n: 2, head: "b2", draft: true, labels: []string{"WIP"}, request: true, requests: ask})
	h.wantState(2, store.PRIneligible)
	if n := len(approvalEvents(t, h, 2, "pr.request_declined")); n != 1 {
		t.Fatalf("pr.request_declined events = %d, want 1", n)
	}
	h.advance(3 * time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2", draft: true, request: true, requests: ask})
	h.advance(3 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 2)
	h.advance(3 * time.Minute)
	h.tick()
	if c := h.statusComment(2); !strings.Contains(c.body, "Review of `b2` posted") {
		t.Fatalf("status comment:\n%s", c.body)
	}
}

// A review request that arrives with the label's removal runs its round
// although the push since the review is trivial, as beside a live trivial
// push, which settles and leaves the request its round.
func TestARequestOnAFollowedDraftSurvivesATrivialPush(t *testing.T) {
	storetest.Parallel(t)
	for _, skipped := range []bool{false, true} {
		t.Run(map[bool]string{false: "a live push", true: "a push skipped for a label"}[skipped], func(t *testing.T) {
			h := newHarness(t, withoutDrafts, skipsWIP)
			h.reviewedPR(2, "b1")
			reqSetFiles(h, "b1...b2", docsOnly)
			h.advance(time.Minute)
			if skipped {
				reqPoll(h, prSpec{n: 2, head: "b2", draft: true, labels: []string{"WIP"}})
				h.wantState(2, store.PRIneligible)
				h.advance(time.Minute)
			}
			ask := reqAsk(h, "alice", askedPoll)
			reqPoll(h, prSpec{n: 2, head: "b2", draft: true, request: true, requests: []github.ReviewRequestEvent{ask}})
			h.advance(2 * time.Minute)
			h.tick()
			reqWantRounds(t, h, 2)
			if in := h.lastRound(); in.TargetSHA != "b2" {
				t.Fatalf("round of %s, want the requested b2", in.TargetSHA)
			}
		})
	}
}

// Drafts skipped after their review by an older build (or with the key off)
// come back at the daemon's start: one whose head moved is queued and waits
// its normal time, one on its reviewed head is reviewed and waits for its
// next push, and one never reviewed stays skipped.
func TestAStartTakesUpTheReviewedDraftsItSkipped(t *testing.T) {
	storetest.Parallel(t)
	skipped := func(t *testing.T) *harness {
		t.Helper()
		h := newHarness(t, withoutReviewedDrafts)
		h.reviewedPR(2, "b1")
		h.advance(time.Minute)
		reqPoll(h, prSpec{n: 2, head: "b2", draft: true})
		h.wantSkippedDraft("with the key off")
		return h
	}
	t.Run("the head moved", func(t *testing.T) {
		h := skipped(t)
		h.advance(time.Minute)
		followDraftsFromAStart(h)
		if pr := h.wantState(2, store.PRRereviewPending); pr.SkipReason != nil {
			t.Fatalf("skip_reason = %q on a pending PR", *pr.SkipReason)
		}
		h.tick()
		reqWantRounds(t, h, 1)
		if w := waitOf(t, h, 2); w.Reason != WaitDraftInterval {
			t.Fatalf("wait = %+v, want the draft interval", w)
		}
		h.advance(2 * time.Hour)
		h.tick()
		reqWantRounds(t, h, 2)
		if in := h.lastRound(); in.Kind != pipeline.KindRereview || in.TargetSHA != "b2" {
			t.Fatalf("round = %s of %s, want the re-review of b2", in.Kind, in.TargetSHA)
		}
	})
	t.Run("on its reviewed head", func(t *testing.T) {
		h := skipped(t)
		if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("reviewed_sha", "b2") }); err != nil {
			t.Fatal(err)
		}
		followDraftsFromAStart(h)
		h.wantState(2, store.PRReviewed)
		h.advance(3 * time.Hour)
		h.tick()
		reqWantRounds(t, h, 1)
		reqPoll(h, prSpec{n: 2, head: "b3", draft: true})
		h.wantState(2, store.PRRereviewPending)
	})
	t.Run("never reviewed", func(t *testing.T) {
		h := draftSynced(t, withoutReviewedDrafts)
		reqPoll(h, prSpec{n: 2, head: "d1", draft: true})
		followDraftsFromAStart(h)
		h.wantSkippedDraft("after the start")
	})
}

// Mute and snooze hold a reviewed draft's re-review as they hold a ready PR's.
func TestMuteAndSnoozeHoldAReviewedDraft(t *testing.T) {
	storetest.Parallel(t)
	t.Run("mute", func(t *testing.T) {
		h := newHarness(t, withoutDrafts)
		h.reviewedPR(2, "b1")
		h.muteRequest(ReqMute, 2)
		h.advance(time.Minute)
		reqPoll(h, prSpec{n: 2, head: "b2", draft: true})
		h.advance(3 * time.Hour)
		h.tick()
		reqWantRounds(t, h, 1)
		h.muteRequest(ReqUnmute, 2)
		h.advance(3 * time.Hour)
		h.tick()
		reqWantRounds(t, h, 2)
	})
	t.Run("snooze", func(t *testing.T) {
		h := newHarness(t, withoutDrafts)
		h.reviewedPR(2, "b1")
		until := h.clock.Now().Add(5 * time.Hour)
		snooze(h, 2, until)
		pollPR := prSpec{n: 2, head: "b2", draft: true}
		h.advance(time.Minute)
		reqPoll(h, pollPR)
		h.advance(3 * time.Hour)
		h.tick()
		if w := waitOf(t, h, 2); w.Reason != WaitSnoozed || !w.Until.Equal(until) {
			t.Fatalf("wait = %+v, want the snooze", w)
		}
		reqWantRounds(t, h, 1)
		h.advance(until.Sub(h.clock.Now()))
		h.tick()
		reqWantRounds(t, h, 2)
	})
}

// A request on a draft magnum already follows does not say that the watch
// skips it; with the key off it does.
func TestARequestOnAFollowedDraftDoesNotSayItIsSkipped(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		mod   func(*harness)
		skips bool
	}{{"the default", withoutDrafts, false}, {"the key off", withoutReviewedDrafts, true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.mod)
			h.reviewedPR(2, "b1")
			h.advance(time.Minute)
			reqPoll(h, prSpec{n: 2, head: "b2", draft: true})
			h.advance(time.Minute)
			reqPoll(h, prSpec{n: 2, head: "b2", draft: true, requests: []github.ReviewRequestEvent{reqAsk(h, "alice", askedPoll)}})
			evs := reqEvents(t, h)
			if len(evs) != 1 || strings.Contains(evs[0].Message, "include_drafts = false skips") != tc.skips {
				t.Fatalf("pr.review_requested events: %+v, want the skip named %v", evs, tc.skips)
			}
		})
	}
}

// The round tells the judge when magnum will not pick up the next push by
// itself, so that its review promises no re-review.
func TestTheRoundSaysWhenNoReReviewFollows(t *testing.T) {
	storetest.Parallel(t)
	draft := prSpec{n: 2, head: "d1", draft: true}
	for _, tc := range []struct {
		name string
		mod  func(*harness)
		spec prSpec
		want bool
	}{
		{"a ready PR", withoutDrafts, prSpec{n: 2, head: "d1"}, false},
		{"a draft", withoutDrafts, draft, false},
		{"a draft, the key off", withoutReviewedDrafts, draft, true},
		{"a draft with include_drafts = true", withDrafts, draft, false},
		{"a ready PR, the key off", withoutReviewedDrafts, prSpec{n: 2, head: "d1"}, false},
		{"a manual repository", manualTalkable, prSpec{n: 2, head: "d1"}, true},
		{"your own PR, include_own = false", reqWatches(func(w *config.Watch) { w.IncludeOwn = new(false) }), prSpec{n: 2, head: "d1", author: "zhuravel"}, true},
		{"an author in skip_authors", reqWatches(func(w *config.Watch) { w.SkipAuthors = []string{"alice"} }), prSpec{n: 2, head: "d1", author: "alice"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := draftSynced(t, tc.mod)
			reqPoll(h, tc.spec)
			h.reviewAgain(2)
			if got := h.lastRound().NoRereview; got != tc.want {
				t.Fatalf("NoRereview = %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("a muted PR", func(t *testing.T) {
		h := newHarness(t)
		h.reviewedPR(2, "b1")
		if h.lastRound().NoRereview {
			t.Fatal("the first review of a ready PR says that no re-review follows")
		}
		h.muteRequest(ReqMute, 2)
		pr := h.pr(2)
		if !h.e.nextPushSkipped(h.ctx, h.cfg.Watches[0], pr, "b1") {
			t.Fatal("a muted PR's next push counts as reviewed by itself")
		}
	})
	for _, fallback := range []bool{true, false} {
		t.Run(map[bool]string{true: "a Codex flag with a fallback judge", false: "a Codex flag without one"}[fallback], func(t *testing.T) {
			h := newHarness(t)
			if !fallback {
				noFallback(h)
			}
			h.reviewedPR(2, "b1")
			h.setFlag(2, "Codex warned about cyber abuse")
			if got := h.e.nextPushSkipped(h.ctx, h.cfg.Watches[0], h.pr(2), "b1"); got == fallback {
				t.Fatalf("next push skipped = %v with a fallback judge %v", got, fallback)
			}
		})
	}
	// skip_paths judges by the files the PR changes now: a PR it leaves out
	// gets no promise, although a push of code would bring a review.
	t.Run("skip_paths", func(t *testing.T) {
		h, fg := skipHarness(t, docsGlobs...)
		fg.set(2, "README.md")
		h.openWith(prSpec{n: 2, head: "s1"})
		h.tick()
		h.reviewAgain(2)
		if !h.lastRound().NoRereview {
			t.Fatal("a PR skip_paths leaves out is promised a re-review")
		}
		fg.set(2, "README.md", "app/a.rb")
		h.advance(time.Minute)
		h.openWith(prSpec{n: 2, head: "s2"})
		h.tick()
		h.wantState(2, store.PRRereviewPending)
		h.reviewAgain(2)
		if h.lastRound().NoRereview {
			t.Fatal("a PR with a file outside skip_paths is promised none")
		}
	})
	t.Run("a post-merge round", func(t *testing.T) {
		h := newHarness(t)
		h.mergedBeforeReReview()
		h.requestPostMerge(2, ReviewPayload{})
		if in := h.lastRound(); !in.PostMerge || !in.NoRereview {
			t.Fatalf("post-merge %v, NoRereview %v, want both", in.PostMerge, in.NoRereview)
		}
	})
}

// Following a reviewed draft approves nothing and hands nothing over: the
// approval gates refuse it as any draft, and a manual repository's draft is
// not named for the handover, since the factory leaves drafts alone.
func TestAFollowedDraftIsStillADraftForApprovalsAndTheHandover(t *testing.T) {
	h := newHarness(t, withoutDrafts)
	h.reviewedPR(2, "b1")
	reqPoll(h, prSpec{n: 2, head: "b1", draft: true, author: "zhuravel"})
	pr := h.pr(2)
	repo, err := h.st.RepoByID(h.ctx, pr.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	if why, _ := h.e.watchRefusal(h.ctx, store.RepoPR{PR: pr, Repo: repo.FullName()}); !strings.Contains(why, skippedDraft) {
		t.Errorf("watchRefusal = %q, want the draft refused", why)
	}
	w := h.cfg.Watches[0]
	w.ManualRepos = []string{"talkable"}
	if h.e.manualHandover(h.ctx, repo, pr, w) {
		t.Error("a reviewed draft of a manual repository is named for the handover")
	}
	pr.IsDraft = false
	if !h.e.manualHandover(h.ctx, repo, pr, w) {
		t.Error("the same PR, ready, is not named for the handover")
	}
}

// A followed draft another filter then leaves out is reviewed no more: its
// comment, which promised the re-review, ends as a skipped draft's.
func TestTheStatusCommentOfAFollowedDraftThatIsLeftOutEnds(t *testing.T) {
	h := newHarness(t, statusOn, withoutDrafts, skipsWIP)
	h.statusReviewed()
	h.advance(3 * time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 7, head: statusPush, draft: true})
	h.tick()
	h.wantState(7, store.PRRereviewPending)
	if c := h.statusComment(7); !strings.Contains(c.body, "Re-review queued for `b2c3d4e`") {
		t.Fatalf("after the push:\n%s", c.body)
	}
	h.advance(3 * time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 7, head: statusPush, draft: true, labels: []string{"WIP"}})
	h.tick()
	h.wantState(7, store.PRIneligible)
	h.wantStatus(h.statusComment(7), "Not reviewing: the PR is a draft.")
}

// With include_drafts = true a reviewed draft's push opens no comment, as
// before include_reviewed_drafts: nobody asked for the review.
func TestAReviewedDraftOfAWatchWithDraftsOpensNoCommentUnasked(t *testing.T) {
	h := draftSynced(t, statusOn, withDrafts)
	reqPoll(h, prSpec{n: 7, head: statusHead, draft: true})
	h.advance(5 * time.Minute)
	h.tick()
	h.wantState(7, store.PRReviewed)
	h.advance(3 * time.Minute)
	reqPoll(h, prSpec{n: 7, head: statusPush, draft: true})
	h.wantState(7, store.PRRereviewPending)
	h.tick()
	if cs := h.gh.commentsOn(7); len(cs) != 0 {
		t.Fatalf("comments nobody asked for: %+v", cs)
	}
}

// The status comment of a draft magnum goes on reviewing reads as a ready
// PR's: a push schedules the re-review in it, and never says that the PR is
// not reviewed as a draft.
func TestTheStatusCommentOfAFollowedDraftReadsAsAReadyPRs(t *testing.T) {
	storetest.Parallel(t)
	keep := prSpec{n: 1, head: "base1"}
	scheduled := func(h *harness) {
		h.t.Helper()
		h.wantState(7, store.PRRereviewPending)
		if c := h.statusComment(7); !strings.Contains(c.body, "\n- [x] Re-review queued for `b2c3d4e`: not before ") {
			h.t.Fatalf("after the push to the draft:\n%s", c.body)
		}
	}
	t.Run("a comment that stands", func(t *testing.T) {
		h := newHarness(t, statusOn, withoutDrafts)
		h.statusReviewed()
		h.advance(3 * time.Minute)
		h.open(keep, prSpec{n: 7, head: statusPush, draft: true})
		h.tick()
		scheduled(h)
	})
	t.Run("no comment yet", func(t *testing.T) {
		h := newHarness(t, appGitHub, withoutDrafts)
		h.queuedPR(7, statusHead)
		h.advance(5 * time.Minute)
		h.tick()
		h.wantState(7, store.PRReviewed)
		if cs := h.gh.commentsOn(7); len(cs) != 0 {
			t.Fatalf("comments with the key off: %+v", cs)
		}
		h.cfg.Pipeline.StatusComment = true
		h.advance(3 * time.Minute)
		h.open(keep, prSpec{n: 7, head: statusPush, draft: true})
		h.tick()
		scheduled(h)
	})
	t.Run("one that ended as a draft's", func(t *testing.T) {
		h := newHarness(t, statusOn, withoutReviewedDrafts)
		h.statusReviewed()
		h.advance(3 * time.Minute)
		h.open(keep, prSpec{n: 7, head: statusPush})
		h.tick()
		h.advance(3 * time.Minute)
		h.open(keep, prSpec{n: 7, head: statusPush, draft: true})
		h.tick()
		h.wantState(7, store.PRIneligible)
		if c := h.statusComment(7); !strings.HasSuffix(c.body, "Not reviewing: the PR is a draft.") {
			t.Fatalf("with the key off:\n%s", c.body)
		}
		h.advance(3 * time.Minute)
		followDraftsFromAStart(h)
		h.tick()
		scheduled(h)
	})
}
