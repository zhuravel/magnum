package factory

import (
	"strings"
	"testing"
)

// On 2026-12-10 Codex sat at 98% of its weekly limit for days, and the
// local review, which yields its Codex to magnum's reviews from codex_soft
// on, waited all that time. At the hard cap with [usage]
// codex_hard_fallback on, magnum's rounds run without Codex, and so does
// the local round: the watch's judge_fallback judges, the Codex reviewers
// sit out, and the task's events say so.
func TestAtTheCodexHardCapALocalRoundRunsWithoutCodex(t *testing.T) {
	r := newReviewRig(t, result())
	r.cfg.Usage.CodexHardFallback = true
	r.used = 97
	task, _ := r.reviewTask("PR-12381")
	r.run(6, func() bool { return len(r.rv.calls()) == 1 })
	calls := r.rv.calls()
	if len(calls) != 1 {
		got := r.reload(task.ID)
		t.Fatalf("%d rounds at the hard cap; task waits %q: %q", len(calls), got.WaitsWho, got.WaitsWhat)
	}
	wantNoCodex(t, r.cfg, calls[0])
	evs := r.events(task.ID, eventReviewWithoutCodex)
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "codex at 97%, at or past [usage] codex_hard 95%: the round runs without Codex") {
		t.Fatalf("%s events %+v", eventReviewWithoutCodex, evs)
	}
}

// With codex_hard_fallback off the local round waits at the hard cap, as
// it does at the soft one.
func TestAtTheCodexHardCapWithTheFallbackOffALocalRoundWaits(t *testing.T) {
	r := newReviewRig(t, result())
	r.cfg.Usage.CodexHardFallback = false
	r.used = 97
	task, _ := r.reviewTask("PR-12382")
	r.run(4, nil)
	if got := r.reload(task.ID); len(r.rv.calls()) != 0 || got.WaitsWho != "usage" || !strings.Contains(got.WaitsWhat, "codex at 97%") {
		t.Fatalf("%d rounds; task waits %q: %q", len(r.rv.calls()), got.WaitsWho, got.WaitsWhat)
	}
	if evs := r.events(task.ID, eventReviewWithoutCodex); len(evs) != 0 {
		t.Fatalf("%s events with the fallback off: %+v", eventReviewWithoutCodex, evs)
	}
}

// A watch with no judge_fallback has no judge to run in the Codex judge's
// place: the local round waits at the hard cap.
func TestAtTheCodexHardCapALocalRoundWithoutAFallbackJudgeWaits(t *testing.T) {
	r := newReviewRig(t, result())
	r.cfg.Pipeline.JudgeFallback = ""
	r.cfg.Usage.CodexHardFallback = true
	r.used = 97
	task, _ := r.reviewTask("PR-12383")
	r.run(4, nil)
	if got := r.reload(task.ID); len(r.rv.calls()) != 0 || got.WaitsWho != "usage" {
		t.Fatalf("%d rounds; task waits %q: %q", len(r.rv.calls()), got.WaitsWho, got.WaitsWhat)
	}
}

// A fix cycle's local round at the hard cap runs without Codex as well,
// the fixer's commits held for it no longer, and the daemon's event names
// the PR's work; with the fallback off it waits, as at the soft cap.
func TestAtTheCodexHardCapAFixCyclesLocalRoundRunsWithoutCodex(t *testing.T) {
	for _, fallback := range []bool{true, false} {
		r := newLocalFixRig(t, cleanRound)
		r.cfg.Usage.CodexHardFallback = fallback
		r.codex.set(97, nil)
		w, run := r.fixerAtWork(r.fixes, shopPR)
		r.heldTurn(run, headB)
		calls := r.review.calls()
		evs := r.eventsWith(eventFixLocalWithoutCodex, workKey(w))
		if !fallback {
			if len(calls) != 0 || len(evs) != 0 {
				t.Fatalf("fallback off: %d local rounds and events %+v at the hard cap, want none", len(calls), evs)
			}
			continue
		}
		if len(calls) != 1 {
			t.Fatalf("local rounds %d at the hard cap, want one", len(calls))
		}
		wantNoCodex(t, r.cfg, calls[0])
		if len(evs) != 1 || !strings.Contains(evs[0].Text, "codex at 97%, at or past [usage] codex_hard 95%") {
			t.Fatalf("%s events %+v", eventFixLocalWithoutCodex, evs)
		}
	}
}

// A round at the hard cap ran with its judge_fallback already, so the
// factory's second opinion, which that judge would give, does not run: the
// task says why. A second opinion by another configured role still runs.
func TestAtTheCodexHardCapARoundGetsNoSecondOpinionFromItsOwnJudge(t *testing.T) {
	r := newReviewRig(t, result(), result())
	r.cfg.Usage.CodexHardFallback = true
	r.used = 97
	task, _ := r.wideReviewTask("PR-12399")
	r.run(12, func() bool { return r.reload(task.ID).Stage != "local_review" })
	if calls := r.rv.calls(); len(calls) != 1 {
		t.Fatalf("local rounds %d, want one: no second opinion by the judge that ran", len(calls))
	}
	var said bool
	for _, ev := range r.reviewEvents(task.ID, "", "") {
		said = said || strings.Contains(ev.Text, "no second opinion after round 1 (cycle 1): round 1 ran without Codex")
	}
	if !said {
		t.Fatalf("no event says why the second opinion did not run: %+v", r.reviewEvents(task.ID, "", ""))
	}
}
