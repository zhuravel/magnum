package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// On 2026-12-10 Codex sat at 98% of its weekly limit for four days, and at
// the hard cap every round that needed Codex paused while Claude had room.
// With [usage] codex_hard_fallback on (off by default) a round at the hard cap
// runs without Codex: the watch's judge_fallback (claude-judge) judges in
// codex-judge's place, Codex's reviewers (codex-review, a shell role that
// spends the same budget) sit out, and the round says so in a
// round.without_codex event on the PR.
func TestAtTheHardCapARoundRunsWithoutCodex(t *testing.T) {
	h, u := newBudgetHarness(t)
	h.cfg.Usage.CodexHardFallback = true
	u.set(97, h.clock.Now().Add(72*time.Hour))
	h.reviewedPR(2, "b1")
	reqWantRounds(t, h, 1)
	names := roleNames(h.rd.all()[0].Roles)
	if !slices.Contains(names, "claude-judge") || !slices.Contains(names, "claude-review") ||
		slices.Contains(names, "codex-judge") || slices.Contains(names, "codex-review") {
		t.Fatalf("the round's roles at the hard cap = %v, want claude-judge in codex-judge's place and no codex-review", names)
	}
	if got := toastsWith(h, "Rounds run without Codex until it is below 95%"); len(got) != 1 {
		t.Fatalf("hard cap toasts %v, want one that says rounds run without Codex", h.nh.shown())
	}
	evs := h.events(EventRoundWithoutCodex)
	if len(evs) != 1 || evs[0].Level != "info" {
		t.Fatalf("round.without_codex events %+v", evs)
	}
	for _, want := range []string{"Codex at the hard cap", "claude-judge judges in codex-judge's place", "codex-review sits out"} {
		if !strings.Contains(evs[0].Message, want) {
			t.Errorf("round.without_codex %q does not say %q", evs[0].Message, want)
		}
	}

	// Below the caps the next round runs Codex again and says nothing.
	u.set(50, h.clock.Now().Add(72*time.Hour))
	pollPR(h, time.Minute, 2, "b2")
	h.advance(time.Hour)
	h.tick()
	reqWantRounds(t, h, 2)
	if names := roleNames(h.rd.all()[1].Roles); !slices.Contains(names, "codex-judge") || !slices.Contains(names, "codex-review") {
		t.Fatalf("the round below the cap runs %v, want Codex's roles back", names)
	}
	if evs := h.events(EventRoundWithoutCodex); len(evs) != 1 {
		t.Fatalf("round.without_codex events below the cap: %+v", evs)
	}
}

// With codex_hard_fallback off the hard cap holds the round, as before.
func TestAtTheHardCapWithTheFallbackOffARoundWaits(t *testing.T) {
	h, u := newBudgetHarness(t)
	h.cfg.Usage.CodexHardFallback = false
	u.set(97, h.clock.Now().Add(72*time.Hour))
	h.reviewedPRExpect(2, "b1", store.PRQueued)
	reqWantRounds(t, h, 0)
	if w := waitOf(t, h, 2); w.Reason != WaitKind || w.Subject != "codex" || !strings.Contains(w.Detail, BudgetPauseReason) {
		t.Fatalf("wait = %+v, want the codex pause", w)
	}
	if evs := h.events(EventRoundWithoutCodex); len(evs) != 0 {
		t.Fatalf("round.without_codex events with the fallback off: %+v", evs)
	}
	if got := toastsWith(h, "Rounds that need Codex pause until it is below 95%"); len(got) != 1 {
		t.Fatalf("hard cap toasts %v, want one that says rounds pause", h.nh.shown())
	}
}

// A watch without a judge_fallback has no judge to run in codex-judge's
// place: its round waits for the cap, as before.
func TestAtTheHardCapAWatchWithoutAJudgeFallbackWaits(t *testing.T) {
	h, u := newBudgetHarness(t)
	h.cfg.Usage.CodexHardFallback = true
	h.cfg.Pipeline.JudgeFallback = ""
	u.set(97, h.clock.Now().Add(72*time.Hour))
	h.reviewedPRExpect(2, "b1", store.PRQueued)
	reqWantRounds(t, h, 0)
	if w := waitOf(t, h, 2); w.Reason != WaitKind {
		t.Fatalf("wait = %+v, want the codex pause", w)
	}
}

// `magnum review` at the hard cap answers by the roles the round runs:
// without Codex it waits for nothing, and with the fallback off its answer
// names the codex pause.
func TestAForcedReviewAtTheHardCapSaysWhetherItWaits(t *testing.T) {
	for _, fallback := range []bool{true, false} {
		h, u := newBudgetHarness(t)
		h.cfg.Usage.CodexHardFallback = fallback
		u.set(97, h.clock.Now().Add(72*time.Hour))
		h.reviewedPRExpect(2, "b1", map[bool]string{true: store.PRReviewed, false: store.PRQueued}[fallback])
		id := h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
		h.handle()
		r := h.request(id)
		if waits := strings.Contains(deref(r.Result), "waiting: codex paused ("+BudgetPauseReason+")"); r.State != store.RequestDone || waits == fallback {
			t.Fatalf("fallback %v: magnum review = %s %q", fallback, r.State, deref(r.Result))
		}
	}
}

// A round without Codex never approves: its judge is told why (a clean
// verdict posts as a comment), the round says so in a round.approval_refused
// event and its round_start, and the review it posts gets no approval as the
// operator, though it may post findings and comments.
func TestARoundWithoutCodexNeverApproves(t *testing.T) {
	u := &fakeUsage{}
	h := judgeApprovesHarness(t, func(h *harness) { h.d.Usage, h.d.UsageAt = u.read, u.readAt })
	h.cfg.Usage.CodexHardFallback = true
	u.set(97, h.clock.Now().Add(72*time.Hour))
	h.reviewedPR(2, "b1")
	reqWantRounds(t, h, 1)
	if in := h.rd.all()[0]; in.NoApproval != withoutCodexShort {
		t.Fatalf("the judge's no-approval words = %q, want %q", in.NoApproval, withoutCodexShort)
	}
	evs := approvalEvents(t, h, 2, "round.approval_refused")
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "Codex did not review it") {
		t.Fatalf("round.approval_refused events %+v", evs)
	}
	starts := approvalEvents(t, h, 2, "engine.round_start")
	if len(starts) != 1 || !strings.Contains(string(starts[0].Data), `"without_codex":true`) {
		t.Fatalf("round_start events %+v, want one marked without_codex", starts)
	}
}

func TestAReviewWithoutCodexIsNotApprovedAsTheOperator(t *testing.T) {
	u := &fakeUsage{}
	h, _ := newAutoHarness(t, func(h *harness) { h.d.Usage, h.d.UsageAt = u.read, u.readAt })
	h.cfg.Usage.CodexHardFallback = true
	u.set(97, h.clock.Now().Add(72*time.Hour))
	h.reviewedPR(2, "b1")
	h.tick()
	h.tick()
	if got := h.created(); len(got) != 0 {
		t.Fatalf("posted as the operator after a round without Codex: %q", got)
	}
	if v, _ := kvValue(h, kvPRWithoutCodex(2)); v != "b1" {
		t.Fatalf("the PR's head without Codex = %q, want b1", v)
	}
}
