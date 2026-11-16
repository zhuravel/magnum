package cli

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// The board's round facts name a delta check and its lines.
func TestBoardRoundFactsNameADeltaCheck(t *testing.T) {
	f := newRoundsFixture(t)
	f.roundStart("rereview", []string{"codex-judge", "claude-review"}, nil, false)
	f.event("engine.round_start", map[string]any{"slot": "review1", "kind": "rereview", "target_sha": "abc1234",
		"roles": []string{"codex-judge"}, "requested": nil, "post_merge": false, "delta_check": true, "delta_lines": 4})
	want := &tui.RoundWhy{Kind: "rereview", DeltaCheck: true, DeltaLines: 4, Roles: []string{"codex-judge"}}
	if got := f.why(); !reflect.DeepEqual(got, want) {
		t.Fatalf("RoundWhy = %+v, want %+v", got, want)
	}
}

// The board's round facts name a local check (carry-over 6 of T7): the
// re-review of a factory fix whose start event names its local round and
// says the round is the local check (engine/local_check.go's local_check),
// so the board calls it what the engine calls it, never a re-review; a
// re-review that ran in full beside the local round is none.
func TestBoardRoundFactsNameALocalCheck(t *testing.T) {
	f := newRoundsFixture(t)
	f.roundStart("rereview", []string{"codex-judge", "claude-review"}, nil, false)
	f.event("engine.round_start", map[string]any{"slot": "review1", "kind": "rereview", "target_sha": "abc1234",
		"roles": []string{"codex-judge"}, "requested": nil, "post_merge": false, "local_round": 2, "local_check": true})
	want := &tui.RoundWhy{Kind: "rereview", LocalCheck: true, Roles: []string{"codex-judge"}}
	if got := f.why(); !reflect.DeepEqual(got, want) {
		t.Fatalf("RoundWhy = %+v, want %+v", got, want)
	}
	f.event("engine.round_start", map[string]any{"slot": "review1", "kind": "rereview", "target_sha": "abc1234",
		"roles": []string{"codex-judge", "claude-review"}, "requested": nil, "post_merge": false, "local_round": 3, "local_check": false,
		"local_full": "the head moved past the local round"})
	want = &tui.RoundWhy{Kind: "rereview", Roles: []string{"codex-judge", "claude-review"}}
	if got := f.why(); !reflect.DeepEqual(got, want) {
		t.Fatalf("a full re-review beside the local round: RoundWhy = %+v, want %+v", got, want)
	}
}

// The board's round facts name a scheduled full pass (a recovery of every
// role, its start event's full_pass).
func TestBoardRoundFactsNameAFullPass(t *testing.T) {
	f := newRoundsFixture(t)
	f.roundStart("rereview", []string{"codex-judge", "claude-review"}, nil, false)
	f.event("engine.round_start", map[string]any{"slot": "review1", "kind": "recovery", "target_sha": "abc1234",
		"roles": []string{"codex-judge", "claude-review"}, "requested": nil, "post_merge": false, "full_pass": true, "delta_lines": 120})
	want := &tui.RoundWhy{Kind: "recovery", FullPass: true, Roles: []string{"codex-judge", "claude-review"}}
	if got := f.why(); !reflect.DeepEqual(got, want) {
		t.Fatalf("RoundWhy = %+v, want %+v", got, want)
	}
}

// A full re-review's start event records the size of its delta too
// (delta_lines, delta_files), but the board names a delta check only: the
// round's facts carry the lines of a check and none for another round.
func TestBoardRoundFactsKeepTheDeltaLinesOfAFullReReviewOut(t *testing.T) {
	f := newRoundsFixture(t)
	f.roundStart("rereview", []string{"codex-judge", "claude-review"}, nil, false)
	f.event("engine.round_start", map[string]any{"slot": "review1", "kind": "rereview", "target_sha": "abc1234",
		"roles": []string{"codex-judge", "claude-review"}, "requested": nil, "post_merge": false, "delta_lines": 120, "delta_files": 7})
	want := &tui.RoundWhy{Kind: "rereview", Roles: []string{"codex-judge", "claude-review"}}
	if got := f.why(); !reflect.DeepEqual(got, want) {
		t.Fatalf("RoundWhy = %+v, want %+v", got, want)
	}
}

// `magnum status` names a delta check: one in flight in the rounds line and
// the PR's next step, one waiting in its queue row (the daemon's wait).
func TestStatusNamesADeltaCheck(t *testing.T) {
	h := newActHarness(t)
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.Local)
	running := h.seedPR("talkable/talkable", 730, store.PRReviewing)
	other := h.seedPR("talkable/talkable", 731, store.PRReviewing)
	waiting := h.seedPR("talkable/talkable", 732, store.PRRereviewPending)
	b, _ := json.Marshal(engine.DeltaCheckRound{Lines: 4, Files: 4, Target: "abc1234"})
	w, _ := json.Marshal(engine.Wait{Reason: engine.WaitQuiet, Rereview: true, DeltaCheck: true, Until: now.Add(4 * time.Minute)})
	for key, v := range map[string]string{engine.KVPRDeltaCheck(running.ID): string(b), engine.KVPRWait(waiting.ID): string(w),
		engine.KVPRDeltaCheck(waiting.ID): string(b)} { // a leftover of an earlier round says nothing about a waiting PR
		if err := h.st.SetKV(h.ctx, key, v); err != nil {
			t.Fatal(err)
		}
	}

	if got := statusNextWithGate(h.ctx, h.st, running, now); got != "delta check (4 lines) in progress" {
		t.Errorf("next of the delta check in flight = %q", got)
	}
	if got := statusNextWithGate(h.ctx, h.st, other, now); got != "round in progress" {
		t.Errorf("next of another round = %q", got)
	}
	if got := statusNextShort(h.ctx, h.st, waiting, now); got != "delta check · quiet → 12:04" {
		t.Errorf("next of the waiting delta check = %q", got)
	}
	var r statusReport
	if err := statusGatherPRs(h.ctx, statusDeps{Store: h.st}, now, &r); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.Rounds.PRs, "talkable#730 (delta check)") || !slices.Contains(r.Rounds.PRs, "talkable#731") {
		t.Errorf("rounds = %q", r.Rounds.PRs)
	}
}

// `magnum status` names a local check in flight (carry-over 6 of T7) in
// the rounds line and the PR's next step, in the engine's words
// (tui.LocalCheckPhrase), by the newest start event of the PR's round: a
// round that started after a local check, and a PR not in a round, are
// none. A local check that waits is not named: dispatch decides it, so its
// queued wait says a re-review.
func TestStatusNamesALocalCheck(t *testing.T) {
	h := newActHarness(t)
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.Local)
	running := h.seedPR(trialRepo, 740, store.PRReviewing)
	after := h.seedPR(trialRepo, 741, store.PRReviewing)
	over := h.seedPR(trialRepo, 742, store.PRReviewed)
	start := func(n int, local bool) {
		subject := "pr:" + trialRepo + "#" + strconv.Itoa(n)
		b, err := json.Marshal(map[string]any{"kind": "rereview", "roles": []string{"codex-judge"}, "local_round": 1, "local_check": local})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.st.AppendEvent(h.ctx, store.Event{At: now, Subject: &subject, Kind: "engine.round_start", Message: "round", Data: b}); err != nil {
			t.Fatal(err)
		}
	}
	start(740, true)
	start(741, true)
	start(741, false)
	start(742, true)

	if got := statusNextWithGate(h.ctx, h.st, running, now); got != tui.LocalCheckPhrase+" in progress" {
		t.Errorf("next of the local check in flight = %q", got)
	}
	if got := statusNextWithGate(h.ctx, h.st, after, now); got != "round in progress" {
		t.Errorf("next of a round after a local check = %q", got)
	}
	if got := statusNextWithGate(h.ctx, h.st, over, now); strings.Contains(got, "local check") {
		t.Errorf("next of a PR in no round = %q", got)
	}
	var r statusReport
	if err := statusGatherPRs(h.ctx, statusDeps{Store: h.st}, now, &r); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.Rounds.PRs, "trial#740 (local check)") || !slices.Contains(r.Rounds.PRs, "trial#741") {
		t.Errorf("rounds = %q", r.Rounds.PRs)
	}
}
