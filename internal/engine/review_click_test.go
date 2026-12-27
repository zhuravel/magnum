package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// parkedHarness is a harness with the buttons on whose PR #2, at head b1,
// needs attention: its judge posted nothing.
func parkedHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, withButtons)
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	h.parkRound()
	return h
}

// parkRound runs PR #2's due round, which ends in needs_attention, and lets
// the later ones post.
func (h *harness) parkRound() {
	h.t.Helper()
	h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeNeedsAttention, Error: "the judge posted nothing"}, nil
	}
	h.tick()
	h.wantState(2, store.PRNeedsAttention)
	h.rd.script = nil
}

// offered is what a button for a review of PR #2 is made for now.
func (h *harness) offered() ReviewExpect {
	h.t.Helper()
	f, err := ReviewAgainFactsOf(h.ctx, h.st, h.cfg, h.pr(2).ID)
	if err != nil {
		h.t.Fatal(err)
	}
	x, why := OfferReviewAgain(f)
	if why != "" {
		h.t.Fatalf("no button for a review: %s", why)
	}
	return x
}

func clickedReview(receipt string, x ReviewExpect) ReviewPayload {
	return ReviewPayload{PRTarget: PRTarget{Ref: "talkable/talkable#2"}, Click: click(receipt), Expect: &x}
}

// clicked sends and handles a click for x, which is taken.
func (h *harness) clicked(receipt string, x ReviewExpect) string {
	h.t.Helper()
	state, result := answerOf(h, enqueue(h, ReqReview, clickedReview(receipt, x)))
	if state != store.RequestDone {
		h.t.Fatalf("the click was refused: %s %q", state, result)
	}
	return result
}

func (h *harness) clickRow(receipt string) store.Click {
	h.t.Helper()
	c, ok, err := h.st.ClickByReceipt(h.ctx, receipt)
	if err != nil || !ok {
		h.t.Fatalf("click %s: %v %v", receipt, ok, err)
	}
	return c
}

func (h *harness) wantClickEnded(receipt, outcome string) {
	h.t.Helper()
	if c := h.clickRow(receipt); c.EndedAt == nil || c.Outcome != outcome {
		h.t.Fatalf("click %s: ended %v %q, want it ended with %q", receipt, c.EndedAt, c.Outcome, outcome)
	}
}

func TestAClickReviewsAParkedPROnce(t *testing.T) {
	h := parkedHarness(t)
	x := h.offered()
	if want := (ReviewExpect{PRID: h.pr(2).ID, Head: "b1", Attention: attention.KindNoReview, Since: x.Since}); x != want || x.Since.IsZero() {
		t.Fatalf("offer = %+v, want %+v", x, want)
	}
	res := h.clicked("r-1", x)
	if pr := h.pr(2); pr.State != store.PRQueued || !pr.Forced || !strings.Contains(res, "queued talkable/talkable#2") {
		t.Fatalf("after the click: %s forced %v, told %q", pr.State, pr.Forced, res)
	}
	// The other button of the same card, while the round waits.
	wantRefused(h, enqueue(h, ReqReview, clickedReview("r-2", x)), "does not need your attention")
	h.tick()
	h.wantState(2, store.PRReviewed)
	in := h.rd.all()
	if last := in[len(in)-1]; len(in) != 2 || last.TargetSHA != "b1" || last.MaxRestarts < 1 || last.DryRun || len(last.Requested) > 0 {
		t.Fatalf("%d rounds, the last %+v", len(in), last)
	}
	h.tick()
	h.wantClickEnded("r-1", "reviewed")

	// The same receipt again, with its first result and no second round,
	// also when the buttons are off by then.
	h.cfg.Buttons.Enabled = false
	if got, err := h.e.requestReview(h.ctx, clickedReview("r-1", x)); err != nil || got != res {
		t.Errorf("the receipt again: %q %v, want %q", got, err, res)
	}
	other := x
	other.Head = "b9"
	if _, err := h.e.requestReview(h.ctx, clickedReview("r-1", other)); err == nil {
		t.Error("the receipt was taken for another offer")
	}
	h.tick()
	if n := h.roundsRun(); n != 2 || h.pr(2).Forced {
		t.Errorf("%d rounds, forced %v: the receipt acted twice", n, h.pr(2).Forced)
	}
}

func TestAClickIsForItsHeadAndItsAttentionAlone(t *testing.T) {
	h := parkedHarness(t)
	x := h.offered()

	t.Run("a push came first", func(t *testing.T) {
		moved := x
		moved.Head = "b0"
		wantRefused(h, enqueue(h, ReqReview, clickedReview("r-head", moved)), store.NewerCommit)
	})
	t.Run("another PR", func(t *testing.T) {
		p := clickedReview("r-pr", x)
		p.Ref = "talkable/talkable#1"
		wantRefused(h, enqueue(h, ReqReview, p), "another PR")
	})
	t.Run("options", func(t *testing.T) {
		for i, mod := range []func(*ReviewPayload){
			func(p *ReviewPayload) { p.Fresh = true }, func(p *ReviewPayload) { p.Full = true },
			func(p *ReviewPayload) { p.Roles = []string{"simplify"} }, func(p *ReviewPayload) { p.Simplify = true },
			func(p *ReviewPayload) { p.As = "zhuravel" }, func(p *ReviewPayload) { p.DryRun = true }, func(p *ReviewPayload) { p.Replies = true },
			func(p *ReviewPayload) { p.Asker = "factory" }, func(p *ReviewPayload) { p.Again = true },
		} {
			p := clickedReview("r-opt"+itoa(int64(i)), x)
			mod(&p)
			wantRefused(h, enqueue(h, ReqReview, p), "takes no options")
		}
	})
	if h.pr(2).Forced {
		t.Fatal("a refused click forced a round")
	}

	// The operator's own review ends the same way: a later attention, at the
	// same head, that the old button is not for.
	h.advance(time.Minute)
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
	h.parkRound()
	wantRefused(h, enqueue(h, ReqReview, clickedReview("r-old", x)), "needs your attention again since")
	h.clicked("r-new", h.offered())
}

func TestAClickThatWaitedTooLongDoesNothing(t *testing.T) {
	h := parkedHarness(t)
	id := enqueue(h, ReqReview, clickedReview("r-1", h.offered()))
	h.advance(clickTTL + time.Minute)
	wantRefused(h, id, "waited longer than")
	if h.pr(2).Forced {
		t.Fatal("a late click forced a round")
	}
}

// A push after the click ends its review before anything is posted, and the
// PR takes its usual course: a round of the new head that nobody forced.
func TestAClickedReviewEndsOnANewerCommit(t *testing.T) {
	storetest.Parallel(t)
	usual := func(t *testing.T, h *harness) {
		t.Helper()
		h.wantClickEnded("r-1", store.NewerCommit)
		rounds := h.roundsRun()
		if pr := h.pr(2); pr.Forced || pr.State != store.PRQueued || deref(pr.ReviewedSHA) != "" {
			t.Fatalf("after the newer commit: %s forced %v reviewed %q", pr.State, pr.Forced, deref(pr.ReviewedSHA))
		}
		h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
		h.tick()
		if h.roundsRun() != rounds {
			t.Fatal("the new head did not wait for the push quiet period")
		}
		h.sl.moveHead = ""
		h.advance(6 * time.Minute)
		h.tick()
		if pr := h.wantState(2, store.PRReviewed); deref(pr.ReviewedSHA) != "b2" {
			t.Fatalf("reviewed %q, want the new head", deref(pr.ReviewedSHA))
		}
	}

	t.Run("the poll saw it before the round", func(t *testing.T) {
		h := parkedHarness(t)
		h.enqueue(ReqReview, clickedReview("r-1", h.offered()))
		h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
		h.tick()
		if n := h.roundsRun(); n != 1 {
			t.Fatalf("%d rounds: one started on the new head", n)
		}
		usual(t, h)
	})
	t.Run("the checkout found it", func(t *testing.T) {
		h := parkedHarness(t)
		h.sl.moveHead = "b2"
		h.enqueue(ReqReview, clickedReview("r-1", h.offered()))
		h.tick()
		if n := h.roundsRun(); n != 1 {
			t.Fatalf("%d rounds: one ran on the new head", n)
		}
		if pr := h.pr(2); pr.Attempts != 0 || pr.State != store.PRQueued {
			t.Fatalf("after the checkout: %s, %d attempts", pr.State, pr.Attempts)
		}
		if h.hasEvent("pr:talkable/talkable#2", "engine.setup_failed") {
			t.Error("a newer commit counts as a failed setup")
		}
		if sl := h.slot("review1"); sl.State != store.SlotHeld {
			t.Errorf("slot %s, want held", sl.State)
		}
		// The daemon restarts before the poll sees the push.
		h.e = New(h.d)
		h.startup()
		h.tick()
		if n := h.roundsRun(); n != 1 {
			t.Fatalf("%d rounds: the restarted daemon reviewed the new head", n)
		}
		usual(t, h)
	})
	t.Run("while the reviewers ran", func(t *testing.T) {
		h := parkedHarness(t)
		h.cfg.Daemon.MaxRoundRestarts = 0 // a click's round looks for a push all the same
		h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
			if in.MaxRestarts != 1 || in.DispatchedHead != "b1" {
				t.Errorf("max restarts %d, dispatched %s", in.MaxRestarts, in.DispatchedHead)
			}
			if err := h.pushed(2, "b2"); err != nil {
				return failRound(t, err)
			}
			h.e.recordPush(context.Background(), in.PR.ID, h.clock.Now()) // as the poll does
			_, err := in.Switch(context.Background(), "b2")
			if err == nil || !errors.Is(err, errNewerCommit) {
				t.Errorf("the restart's checkout: %v", err)
			}
			err = errors.Join(errors.New("pipeline: restart on b2"), err)
			return pipeline.RoundResult{Outcome: pipeline.OutcomeError, Error: err.Error(), TargetSHA: "b1"}, err
		}
		h.enqueue(ReqReview, clickedReview("r-1", h.offered()))
		h.tick()
		h.rd.script = nil
		if slices.ContainsFunc(h.sl.all(), func(c string) bool { return strings.HasPrefix(c, "checkout") && strings.HasSuffix(c, ":b2") }) {
			t.Fatalf("the slot was switched to the new head: %v", h.sl.all())
		}
		if pr := h.pr(2); pr.Attempts != 0 {
			t.Errorf("a newer commit cost %d attempts", pr.Attempts)
		}
		h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
		h.advance(time.Minute)
		h.tick()
		h.wantClickEnded("r-1", store.NewerCommit)
		// A push that came during a round waits for no quiet period.
		if pr := h.wantState(2, store.PRReviewed); pr.Forced || deref(pr.ReviewedSHA) != "b2" || h.roundsRun() != 3 {
			t.Fatalf("after the newer commit: forced %v, reviewed %q, %d rounds", pr.Forced, deref(pr.ReviewedSHA), h.roundsRun())
		}
	})
}

// A restart between the transaction and the round keeps the click's round
// and its head.
func TestAClickedReviewSurvivesARestart(t *testing.T) {
	storetest.Parallel(t)
	for _, push := range []bool{false, true} {
		h := parkedHarness(t)
		h.clicked("r-1", h.offered())
		h.e = New(h.d)
		if push {
			h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
		}
		h.startup()
		h.tick()
		if push {
			h.wantClickEnded("r-1", store.NewerCommit)
			if n := h.roundsRun(); n != 1 {
				t.Fatalf("%d rounds: the restarted daemon reviewed another head", n)
			}
			continue
		}
		h.wantState(2, store.PRReviewed)
		in := h.rd.all()
		if last := in[len(in)-1]; last.TargetSHA != "b1" || last.MaxRestarts < 1 {
			t.Fatalf("round after the restart: %+v", last)
		}
	}
}

// A round of the click that a login, a limit or a restart paused does not go
// on at the old head: a push ends it, whatever its judge got before, and no
// prompt that may post follows.
func TestAPausedClickedReviewEndsOnANewerCommit(t *testing.T) {
	storetest.Parallel(t)
	for name, outcome := range map[string]string{
		"a limit cut the judge":                         pipeline.OutcomeUsageLimit,
		"a restart cut the judge, which may still work": pipeline.OutcomeStopped,
	} {
		t.Run(name, func(t *testing.T) {
			h := parkedHarness(t)
			h.clicked("r-1", h.offered())
			pr := h.pr(2)
			h.cutJudge("run-judge", "b1", outcome)
			if err := h.st.TransitionPR(h.ctx, pr.ID, []string{store.PRQueued}, store.PRPaused, func(u *store.PRUpdate) {
				u.Set("last_round_started_at", h.clock.Now())
			}); err != nil {
				t.Fatal(err)
			}
			h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
			h.tick()
			h.wantClickEnded("r-1", store.NewerCommit)
			if pr := h.wantState(2, store.PRQueued); pr.Forced {
				t.Error("the PR is still forced")
			}
			if n := h.roundsRun(); n != 1 {
				t.Fatalf("%d rounds: the paused one went on", n)
			}
		})
	}
}

// cutJudge records a prompted judge run of PR #2 at head, made now, that
// failed with outcome.
func (h *harness) cutJudge(id, head, outcome string) {
	h.t.Helper()
	if _, err := h.st.CreateRun(h.ctx, store.Run{ID: id, PRID: h.pr(2).ID, Round: 9, Role: "codex-judge", Kind: "initial",
		TargetSHA: head, State: store.RunFailed, Outcome: &outcome, SubmittedAt: new(h.clock.Now())}); err != nil {
		h.t.Fatal(err)
	}
}

// exec runs q on the registry, behind the store's back.
func (h *harness) exec(q string, args ...any) {
	h.t.Helper()
	if _, err := h.st.DB().ExecContext(h.ctx, q, args...); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
}

// A daemon that stopped while it claimed the click's round continues no
// judge turn of before the click, of the offered head or of another.
func TestAClickedReviewContinuesNoOlderRun(t *testing.T) {
	storetest.Parallel(t)
	for _, state := range []string{store.PRClaiming, store.PRPaused} {
		for _, head := range []string{"b0", "b1"} {
			t.Run(state+" "+head, func(t *testing.T) {
				h := parkedHarness(t)
				h.cutJudge("run-old", head, pipeline.OutcomeStopped)
				h.advance(time.Minute)
				h.clicked("r-1", h.offered())
				if err := h.st.TransitionPR(h.ctx, h.pr(2).ID, []string{store.PRQueued}, state, nil); err != nil {
					t.Fatal(err)
				}
				h.e = New(h.d)
				h.startup()
				h.tick()
				h.tick()
				in := h.rd.all()
				if last := in[len(in)-1]; len(in) != 2 || last.Kind == pipeline.KindContinue || last.ContinueRunID != "" || last.TargetSHA != "b1" {
					t.Fatalf("%d rounds, the last %s of %s on run %q; want a new one of b1", len(in), last.Kind, last.TargetSHA, last.ContinueRunID)
				}
				h.wantClickEnded("r-1", "reviewed")
			})
		}
	}
}

// A turn of the click's own round, at the offered head, goes on after a
// restart, as any other's does.
func TestAClickedReviewContinuesItsOwnRun(t *testing.T) {
	h := parkedHarness(t)
	h.clicked("r-1", h.offered())
	h.advance(time.Minute)
	h.cutJudge("run-own", "b1", pipeline.OutcomeStopped)
	if err := h.st.TransitionPR(h.ctx, h.pr(2).ID, []string{store.PRQueued}, store.PRReviewing, nil); err != nil {
		t.Fatal(err)
	}
	h.e = New(h.d)
	h.startup()
	h.tick()
	in := h.rd.all()
	if last := in[len(in)-1]; len(in) != 2 || last.Kind != pipeline.KindContinue || last.ContinueRunID != "run-own" || last.TargetSHA != "b1" || last.BeforeJudge == nil {
		t.Fatalf("%d rounds, the last %s of %s on run %q", len(in), last.Kind, last.TargetSHA, last.ContinueRunID)
	}
}

// Whatever head the PR gets while the click's round works, an older one
// too, its judge gets no prompt any more.
func TestAClickedRoundAsksForItsHeadBeforeEachJudgePrompt(t *testing.T) {
	h := parkedHarness(t)
	asked := false
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if in.BeforeJudge == nil {
			return failRound(t, errors.New("the round asks nothing before it prompts its judge"))
		}
		if err := in.BeforeJudge(context.Background()); err != nil {
			t.Errorf("at the offered head: %v", err)
		}
		if err := h.pushed(2, "b0"); err != nil {
			return failRound(t, err)
		}
		err := in.BeforeJudge(context.Background())
		if !errors.Is(err, errNewerCommit) {
			t.Errorf("at another head: %v", err)
		}
		asked = true
		return pipeline.RoundResult{Outcome: pipeline.OutcomeError, Error: "refused", TargetSHA: "b1"}, err
	}
	h.enqueue(ReqReview, clickedReview("r-1", h.offered()))
	h.tick()
	h.rd.script = nil
	if pr := h.pr(2); !asked || pr.Attempts != 0 {
		t.Errorf("asked %v, %d attempts", asked, pr.Attempts)
	}
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b0"})
	h.tick()
	h.wantClickEnded("r-1", store.NewerCommit)

	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
	h.tick()
	if in := h.rd.all(); in[len(in)-1].BeforeJudge != nil {
		t.Error("a `magnum review` is bound to its head")
	}
}

// A pinned PR whose slot is gone waits too: the click takes no new slot.
func TestAClickStartsNoPinnedPRWithoutASlot(t *testing.T) {
	h := parkedHarness(t)
	sl, err := h.st.SlotByPR(h.ctx, h.pr(2).ID)
	if err == nil {
		err = h.st.ReleaseSlot(h.ctx, sl.ID, []string{store.SlotHeld}, store.SlotFree, "test")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("pinned", true) }); err != nil {
		t.Fatal(err)
	}
	h.clicked("r-1", h.offered())
	h.tick()
	if n := h.roundsRun(); n != 1 {
		t.Fatalf("%d rounds: the click passed the pin", n)
	}
	if w := waitOf(t, h, 2); w.Reason != WaitPinned {
		t.Errorf("waits for %s (%s), want %s", w.Reason, w.Detail, WaitPinned)
	}
	if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("pinned", false) }); err != nil {
		t.Fatal(err)
	}
	h.tick()
	h.wantState(2, store.PRReviewed)
}

// Whether a click forced a PR is not known while the clicks cannot be read:
// the PR waits, and `magnum pause` keeps its force.
func TestAForcedPRWaitsWhileTheClicksCannotBeRead(t *testing.T) {
	h := parkedHarness(t)
	h.e.setKV(h.ctx, store.KVDaemonPaused, "1")
	h.clicked("r-1", h.offered())
	h.exec(`INSERT INTO click_receipts (receipt, action, pr_id, at) VALUES ('r-bad', 'review', ?, 'no time')`, h.pr(1).ID)
	h.tick()
	if n := h.roundsRun(); n != 1 {
		t.Fatalf("%d rounds: the click passed the pause", n)
	}
	h.e.delKV(h.ctx, store.KVDaemonPaused)
	h.tick()
	if n := h.roundsRun(); n != 1 {
		t.Fatalf("%d rounds: one started while the clicks cannot be read", n)
	}
	h.exec("DELETE FROM click_receipts WHERE receipt = 'r-bad'")
	h.tick()
	h.wantState(2, store.PRReviewed)
}

// Your snooze holds the click's round also when someone asks for a review.
func TestAReviewRequestDoesNotLiftTheSnoozeForAClick(t *testing.T) {
	h := parkedHarness(t)
	h.enqueue(ReqSnooze, SnoozePayload{PRTarget: PRTarget{Ref: "2"}, Until: h.clock.Now().Add(time.Hour)})
	h.e.handleRequests(h.ctx)
	h.clicked("r-1", h.offered())
	h.advance(time.Minute)
	h.e.setKV(h.ctx, KVPRRequestAt(h.pr(2).ID), store.FormatTime(h.clock.Now()))
	h.e.setKV(h.ctx, KVPRRequestBy(h.pr(2).ID), "alice")
	h.advance(10 * time.Minute)
	if _, ok := h.e.pendingRequest(h.ctx, h.pr(2)); !ok {
		t.Fatal("no request waits")
	}
	h.tick()
	if n := h.roundsRun(); n != 1 {
		t.Fatalf("%d rounds: the request lifted the snooze for the click", n)
	}
	if w := waitOf(t, h, 2); w.Reason != WaitSnoozed {
		t.Errorf("waits for %s, want %s", w.Reason, WaitSnoozed)
	}
	h.advance(time.Hour)
	h.tick()
	h.wantState(2, store.PRReviewed)
}

// The attention, its kind and since when come up with the PR's state, or
// none of them: no button of an earlier attention fits in between.
func TestAnAttentionGoesUpWhole(t *testing.T) {
	h := parkedHarness(t)
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
	h.advance(time.Minute)
	h.exec("CREATE TRIGGER no_raise BEFORE INSERT ON events WHEN NEW.kind = '" + store.EventPRNeedsAttention + "' BEGIN SELECT RAISE(ABORT, 'cut'); END")
	h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeNeedsAttention, Error: "the judge posted nothing"}, nil
	}
	h.tick()
	h.rd.script = nil
	if n := h.roundsRun(); n != 2 {
		t.Fatalf("%d rounds, want the second", n)
	}
	if pr := h.pr(2); pr.State == store.PRNeedsAttention {
		t.Fatal("the PR needs attention since an earlier time")
	}
}

// A push while the click waits takes its usual course on the first look: a
// comment-only one keeps the review and its approval.
func TestATrivialPushOnAWaitingClickKeepsTheApproval(t *testing.T) {
	h, _ := newApprovalHarness(t, withButtons)
	approving(h, "APPROVED")
	h.reviewedPR(2, "b1")
	h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeNeedsAttention, Error: "the judge posted nothing"}, nil
	}
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
	h.tick()
	h.wantState(2, store.PRNeedsAttention)
	h.rd.script = nil
	rounds := h.roundsRun()
	h.e.setKV(h.ctx, store.KVDaemonPaused, "1")
	h.clicked("r-1", h.offered())
	h.gh.files = map[string][]github.FileDelta{"b1...b2": yamlComments}
	h.gh.compare["b1...b2"] = github.CompareStats{Commits: 1}
	pollPR(h, time.Minute, 2, "b2")
	if n := len(callsWith(h.gh, "dismiss:")); n != 0 {
		t.Errorf("%d approvals dismissed for a comment-only push", n)
	}
	pr := h.wantState(2, store.PRReviewed)
	if deref(pr.ReviewedSHA) != "b2" || deref(pr.LastReviewEvent) != "APPROVED" || pr.Forced || h.roundsRun() != rounds {
		t.Fatalf("reviewed %q %q, forced %v, %d rounds", deref(pr.ReviewedSHA), deref(pr.LastReviewEvent), pr.Forced, h.roundsRun())
	}
	h.wantClickEnded("r-1", store.NewerCommit)
}

// A daemon that stops between the end of the click's hold on the PR and the
// push's own course takes that course after its start.
func TestAMovedClickIsSettledAfterARestart(t *testing.T) {
	h := parkedHarness(t)
	h.clicked("r-1", h.offered())
	h.exec("CREATE TRIGGER cut BEFORE UPDATE OF pending_since ON prs WHEN NEW.forced = 0 BEGIN SELECT RAISE(ABORT, 'cut'); END")
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
	if err := h.e.Tick(h.ctx); err != nil && !strings.Contains(err.Error(), "cut") {
		t.Fatal(err)
	}
	h.settle()
	h.exec("DROP TRIGGER cut")
	if n := h.roundsRun(); n != 1 {
		t.Fatalf("%d rounds before the push was settled", n)
	}
	h.e = New(h.d)
	h.startup()
	h.tick()
	if n := h.roundsRun(); n != 1 {
		t.Fatalf("%d rounds: the new head did not wait for the push quiet period", n)
	}
	h.wantClickEnded("r-1", store.NewerCommit)
	h.advance(6 * time.Minute)
	h.tick()
	if pr := h.wantState(2, store.PRReviewed); deref(pr.ReviewedSHA) != "b2" || pr.Forced {
		t.Fatalf("reviewed %q forced %v", deref(pr.ReviewedSHA), pr.Forced)
	}
}

// What magnum cannot read is told in fixed words, never with the error,
// which may name a path.
func TestARefusedClickNamesNoPath(t *testing.T) {
	const secret = "open /private/example/factory.db: permission denied"
	lease := &fakeLease{}
	lease.set(FixLease{}, errors.New(secret))
	h := newHarness(t, withButtons, func(h *harness) { h.d.FixLeaseOf = lease.reader(h.clock.Now) })
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	h.parkRound()
	x := h.offered()
	factoryOwns(h)
	for i, breakIt := range []func(){
		func() {},
		func() { h.exec("ALTER TABLE repos RENAME COLUMN owner TO owner_gone") },
	} {
		breakIt()
		p := clickedReview("r-"+itoa(int64(i)), x)
		_, err := h.e.requestReview(h.ctx, p)
		if err == nil || err.Error() != clickUnread {
			t.Errorf("told %v, want %q", err, clickUnread)
		}
	}
	h.exec("ALTER TABLE repos RENAME COLUMN owner_gone TO owner")
}

// Your own holds keep their force over a clicked review; `magnum review`
// passes them as before.
func TestAClickPassesNoHoldOfYours(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name       string
		hold, free func(h *harness)
		reason     string
		waits      bool // the click's answer names the hold
		cliToo     bool // the hold holds a `magnum review` too
	}{
		{"magnum pause", func(h *harness) { h.e.setKV(h.ctx, store.KVDaemonPaused, "1") },
			func(h *harness) { h.e.delKV(h.ctx, store.KVDaemonPaused) }, WaitPaused, true, false},
		{"a snooze", func(h *harness) {
			h.enqueue(ReqSnooze, SnoozePayload{PRTarget: PRTarget{Ref: "2"}, Until: h.clock.Now().Add(time.Hour)})
			h.e.handleRequests(h.ctx)
		}, func(h *harness) { h.advance(2 * time.Hour) }, WaitSnoozed, true, false},
		{"a pin", func(h *harness) {
			h.enqueue(ReqPin, TargetPayload{PRTarget: PRTarget{Ref: "2"}})
			h.e.handleRequests(h.ctx)
		}, func(h *harness) {
			h.enqueue(ReqUnpin, TargetPayload{PRTarget: PRTarget{Ref: "2"}})
			h.e.handleRequests(h.ctx)
		}, WaitPinned, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := parkedHarness(t)
			tc.hold(h)
			if res := h.clicked("r-1", h.offered()); strings.Contains(res, "waiting: ") != tc.waits {
				t.Errorf("the click was told %q", res)
			}
			h.tick()
			if n := h.roundsRun(); n != 1 {
				t.Fatalf("%d rounds: the click passed the hold", n)
			}
			if w := h.e.waitFor(h.ctx, h.pr(2), nil, h.clock.Now()); w.Reason != tc.reason {
				t.Errorf("waits for %s (%s), want %s", w.Reason, w.Detail, tc.reason)
			}
			if tc.reason == WaitPinned && !h.pr(2).Pinned {
				t.Error("the click took the pin off")
			}
			tc.free(h)
			h.tick()
			h.wantState(2, store.PRReviewed)
		})
	}
	t.Run("the operator's own review ends the click", func(t *testing.T) {
		h := parkedHarness(t)
		h.e.setKV(h.ctx, store.KVDaemonPaused, "1")
		h.clicked("r-1", h.offered())
		h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
		h.tick()
		h.wantState(2, store.PRReviewed)
		h.wantClickEnded("r-1", "another review of the PR took its place")
	})
}

func TestAStoppedOrClosedPREndsItsClick(t *testing.T) {
	storetest.Parallel(t)
	t.Run("aborted", func(t *testing.T) {
		h := parkedHarness(t)
		h.e.setKV(h.ctx, store.KVDaemonPaused, "1")
		h.clicked("r-1", h.offered())
		h.enqueue(ReqAbort, TargetPayload{PRTarget: PRTarget{Ref: "2"}})
		h.tick()
		h.wantClickEnded("r-1", "the review was stopped")
	})
	t.Run("closed", func(t *testing.T) {
		h := parkedHarness(t)
		h.e.setKV(h.ctx, store.KVDaemonPaused, "1")
		h.clicked("r-1", h.offered())
		if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("gh_state", store.GHMerged) }); err != nil {
			t.Fatal(err)
		}
		h.e.endReviewClicks(h.ctx)
		h.wantClickEnded("r-1", "the PR was closed")
		if h.pr(2).Forced {
			t.Error("the closed PR is still forced: it would get a post-merge review")
		}
	})
	t.Run("needs attention again", func(t *testing.T) {
		h := parkedHarness(t)
		h.enqueue(ReqReview, clickedReview("r-1", h.offered()))
		h.advance(time.Minute)
		h.parkRound()
		h.clicked("r-2", h.offered())
		h.wantClickEnded("r-1", "the review ended, and the PR needs your attention again")
		if c := h.clickRow("r-2"); c.EndedAt != nil {
			t.Error("the second click ended with the first")
		}
	})
}

// Which attentions another review can end, and what the others wait for.
func TestWhichAttentionsMayBeReviewedAgain(t *testing.T) {
	at := time.Now()
	base := ReviewAgainFacts{PRID: 7, State: store.PRNeedsAttention, GHState: store.GHOpen, Head: "b1", Attention: attention.KindFailed, Since: at, Watched: true}
	with := func(mod func(*ReviewAgainFacts)) ReviewAgainFacts { f := base; mod(&f); return f }
	kinds := []string{attention.KindFailed, attention.KindOverloaded, attention.KindNoReview}
	for _, kind := range append(attention.Kinds(), "", "made_up") {
		x, why := OfferReviewAgain(with(func(f *ReviewAgainFacts) { f.Attention = kind }))
		if offered := slices.Contains(kinds, kind); offered != (why == "") || offered != (x.PRID != 0) {
			t.Errorf("kind %q: offer %+v, why %q", kind, x, why)
		}
	}
	if x, _ := OfferReviewAgain(base); !reflect.DeepEqual(x, ReviewExpect{PRID: 7, Head: "b1", Attention: attention.KindFailed, Since: at}) {
		t.Errorf("offer = %+v", x)
	}
	for name, mod := range map[string]func(*ReviewAgainFacts){
		"closed":        func(f *ReviewAgainFacts) { f.GHState = store.GHMerged },
		"another state": func(f *ReviewAgainFacts) { f.State = store.PRReviewed },
		"no start":      func(f *ReviewAgainFacts) { f.Since = time.Time{} },
		"no head":       func(f *ReviewAgainFacts) { f.Head = "" },
		"not watched":   func(f *ReviewAgainFacts) { f.Watched = false },
		"muted":         func(f *ReviewAgainFacts) { f.Muted = true },
		"Codex flag":    func(f *ReviewAgainFacts) { f.CodexHeld = true },
		"held review":   func(f *ReviewAgainFacts) { f.HeldReview = true },
		"a fix loop":    func(f *ReviewAgainFacts) { f.Fixing = true },
	} {
		if x, why := OfferReviewAgain(with(mod)); why == "" || x != (ReviewExpect{}) {
			t.Errorf("%s: offered %+v", name, x)
		}
	}
}

// The daemon never clears a Codex flag for a click.
func TestAClickLeavesACodexFlag(t *testing.T) {
	h := parkedHarness(t)
	x := h.offered()
	key := store.KVPRCodexFlag(h.pr(2).ID)
	h.setFlag(2, "cyber") // the fallback judge takes the PR over
	h.offered()
	raw, _ := h.kvOf(key)
	f := ParseCodexFlag(raw)
	f.Fallback = "" // none does
	held, err := f.marshal()
	if err != nil {
		t.Fatal(err)
	}
	h.e.setKV(h.ctx, key, held)
	wantRefused(h, enqueue(h, ReqReview, clickedReview("r-1", x)), "Codex flagged")
	if after, _ := h.kvOf(key); after != held || h.pr(2).Forced {
		t.Errorf("flag %q → %q", held, after)
	}
}
