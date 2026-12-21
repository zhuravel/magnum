package engine

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// A P3 in the code of a fix of an earlier finding (the judge's "(in the fix
// for …)", store.ReviewSummary.FalloutP3) is polish: it starts no fix cycle
// and no fix loop, under every autofix value.

// reviewWithFallout is reviewWithOpen whose reviews post found, fallout of
// their P3s titled as P3s in the code of an earlier fix, in the result's
// provenance as the judge writes it and in the round's FalloutP3, keeping
// open the earlier findings open by priority.
func reviewWithFallout(h *harness, found map[string]int, fallout int, open map[string]int) {
	var mu sync.Mutex
	n := 0
	h.rd.mu.Lock()
	defer h.rd.mu.Unlock()
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		mu.Lock()
		n++
		k := n
		mu.Unlock()
		runs, err := h.st.RunsByPR(h.ctx, in.PR.ID)
		if err != nil {
			return failRound(h.t, err)
		}
		round := 1
		for _, r := range runs {
			round = max(round, r.Round+1)
		}
		var provenance []map[string]any
		for _, p := range []string{"P0", "P1", "P2", "P3"} {
			for i := range found[p] {
				title := fmt.Sprintf("A %s finding %d", p, i+1)
				if p == "P3" && i < fallout {
					title = fmt.Sprintf("A tap misses Send %d (in the fix for Send moves) (optional, no reply needed)", i+1)
				}
				provenance = append(provenance, map[string]any{"id": fmt.Sprintf("N%d", len(provenance)+1), "title": title, "severity": p,
					"verdict": "posted"})
			}
		}
		id := int64(300 + k)
		url := fmt.Sprintf("https://github.com/talkable/talkable/pull/%d#pullrequestreview-%d", in.PR.Number, id)
		event := "COMMENTED"
		if found["P0"]+found["P1"] > 0 {
			event = "CHANGES_REQUESTED"
		}
		result, err := json.Marshal(map[string]any{"event": event, "findings": found, "provenance": provenance,
			"previous_findings": map[string]any{"fixed": 1, "open": open, "answered": 0}})
		if err != nil {
			return failRound(h.t, err)
		}
		if _, err := h.st.DB().ExecContext(h.ctx, `INSERT INTO runs (id, pr_id, round, role, kind, target_sha, identity, reviewer_login,
  state, outcome, review_id, review_url, prompt_text, result_json, created_at)
  VALUES (?, ?, ?, 'codex-judge', ?, ?, ?, 'talkable[bot]', 'verified', 'posted', ?, ?, 'p', ?, ?)`,
			fmt.Sprintf("run-fallout-%d", k), in.PR.ID, round, in.Kind, in.TargetSHA, in.PR.Identity, id, url, string(result),
			store.FormatTime(h.clock.Now())); err != nil {
			return failRound(h.t, err)
		}
		return pipeline.RoundResult{Outcome: pipeline.OutcomePosted, Round: round, ReviewID: id, ReviewURL: url, Event: event,
			ReviewCommit: in.TargetSHA, TargetSHA: in.TargetSHA, Findings: found, FalloutP3: fallout, PreviousOpen: open}, nil
	}
}

// The engine's loop ends as done, info, with no next cycle and nothing
// raised, when its re-review leaves as work only P3s in the loop's own
// fixes; the live case: autofix = "open", cycle 1 of 5, 2 such P3s and
// nothing else, beside 4 earlier P3s kept open that are your optional
// calls. A P2 beside them is work: the next cycle runs.
func TestAnEngineLoopWhoseReReviewLeavesOnlyFalloutP3sEndsDone(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		found map[string]int
		next  bool
	}{
		{name: "the live case: 2 fallout P3s beside 4 optional calls", found: map[string]int{"P3": 2}},
		{name: "a P2 beside fallout P3s", found: map[string]int{"P2": 1, "P3": 2}, next: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, git := fixHarness(t, func(h *harness) { h.cfg.Pipeline.Autofix, h.cfg.Pipeline.FixCycles = config.AutofixOpen, 5 })
			pr := loopToReReview(t, h, git, nil)
			var threads []github.Thread
			var calls []optionalCall
			for i, id := range []int64{4302866751, 4302866752, 4302866753, 4302866754} {
				threads = append(threads, magnumsThread(id, "app/models/offer.rb", 60+i, h.clock.Now().Add(-2*time.Hour), false))
				calls = append(calls, optionalCall{Thread: id, URL: fmt.Sprintf("%s#discussion_r%d", pr.URL, id), At: h.clock.Now().Add(-time.Hour)})
			}
			h.setThreads(threads...)
			h.e.setOptionalCalls(h.ctx, pr.ID, calls)
			reviewWithFallout(h, tc.found, 2, map[string]int{"P0": 0, "P1": 0, "P2": 0, "P3": 4})
			fixer(h, git, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixReplied, "none") })
			reqPoll(h, prSpec{n: 2, head: fixPushed, author: "zhuravel"})

			runs := h.fixRuns(pr.ID)
			if tc.next {
				if len(runs) != 2 {
					t.Fatalf("fix runs = %d, want the second cycle on the P2", len(runs))
				}
				return
			}
			if _, ok := h.fixStateOf(2); ok || len(runs) != 1 {
				t.Fatalf("the loop goes on (%v) after %d fix runs, want it ended after its one cycle", ok, len(runs))
			}
			words := "the fix loop ends after 1 fix cycle: the re-review of b2b2b2b left only 2 optional P3s in the loop's own fixes " +
				"(\"in the fix for …\"), which start no cycle"
			if ev, ok := h.fixEvent("fix.done"); !ok || ev.Message != words {
				t.Fatalf("fix.done = %q, %v; want %q", ev.Message, ok, words)
			}
			h.wantState(2, store.PRReviewed)
			h.flush()
			h.wantToasts("needs attention", 0)
			if got := toastsWith(h, "clean after"); len(got) != 0 {
				t.Errorf("toasted %v, want no word of a clean loop", got)
			}
			if got := toastsWith(h, "PR #2: done after 1 fix cycle, 2 optional P3s left in its fixes"); len(got) != 1 {
				t.Errorf("toasts = %v, want the end said once", h.nh.shown())
			}
		})
	}
}

// autofix = "own" starts no loop after a round whose only findings are P3s
// in the code of an earlier fix; a plain P3 beside one starts it.
func TestEngineAutofixStartsNoLoopOnAReviewOfOnlyFalloutP3s(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name    string
		fallout int
		runs    int
	}{{name: "fallout P3s alone", fallout: 2}, {name: "a plain P3 beside one", fallout: 1, runs: 1}} {
		t.Run(tc.name, func(t *testing.T) {
			h, git := autofixHarness(t, "zhuravel", findings(map[string]int{}, "COMMENTED"))
			reviewWithFallout(h, map[string]int{"P3": 2}, tc.fallout, nil)
			fixer(h, git, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixReplied, "none") })
			h.tick() // reviewed
			if n := len(h.fixRuns(h.pr(2).ID)); n != tc.runs {
				t.Fatalf("fix runs = %d, want %d", n, tc.runs)
			}
		})
	}
}
