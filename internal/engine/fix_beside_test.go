package engine

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// leftTheCall is the fixer's "## Needs you" entry that leaves you the call
// in decideThread at lib/sandbox.rb:185 (decideCall).
const leftTheCall = "- 4322458360 lib/sandbox.rb:185: not fixed. keeping stderr is a product choice"

// callLink is decideThread's link, which the calls name.
const callLink = prPage + "#discussion_r4322458360"

// besideRun is a fixer's run after the first in callAtOlderHead: it gets
// the harness and the run's id, and gives the head it moves the slot to and
// its report, as cycleFixer's work does. It runs on the fix job's
// goroutine.
type besideRun func(h *harness, id string) (head, report string)

// callThread is the thread the fixer leaves you a call in: a person's
// (rev-ann's), or a bot's, as on the live PR of 2026-11-14.
func callThread(h *harness, bot bool) github.Thread {
	if bot {
		return extThread(decideThread, "lib/sandbox.rb", 185, h.clock.Now().Add(-time.Hour), "P2: `run` drops stderr", "review-bot")
	}
	return h.colleagueThread(decideThread)
}

// callAtOlderHead brings the operator's PR #2 to where an own PR was on
// 2026-11-14: magnum's review of fixHead posted a P2 while the call's
// thread (a person's, or a bot's) waited, the look's loop pushed fixPushed
// and its fixer left you the call in that thread, the re-review of
// fixPushed posted a new P2 of magnum's, and the loop ended there, at its
// cap, with the call alone as its attention, in the words a build before
// this one wrote ("fix: decide another reviewer's finding on …"; this
// build names the cap before the call). The loops after it may take
// cycles; later are the fixers of the runs after the first, plan the
// re-reviews of the heads after fixPushed, and extra the threads beside the
// call's from then on.
func callAtOlderHead(t *testing.T, bot bool, cycles int, plan map[string]map[string]int, later []besideRun, extra []github.Thread,
	mods ...func(*harness)) *harness {
	t.Helper()
	heads := map[string]map[string]int{fixHead: {"P2": 1}, fixPushed: {"P2": 1}}
	maps.Copy(heads, plan)
	h, git := openHarness(t, byHead(heads), append([]func(*harness){func(h *harness) { h.cfg.Pipeline.FixCycles = 1 }}, mods...)...)
	call := callThread(h, bot)
	h.setThreads(call)
	work := []func(string) (string, string){func(id string) (string, string) {
		return fixPushed, fixReport(id, fixPushed[:7]+" Fix the total", "1 threads (1 fixed, 0 already fixed, 0 not a bug, 0 won't fix)", leftTheCall)
	}}
	for _, run := range later {
		work = append(work, func(id string) (string, string) { return run(h, id) })
	}
	cycleFixer(h, git, work...)
	h.tick() // reviewed: magnum's P2
	h.pastSettle()
	h.tick() // the look's loop: its fixer pushes fixPushed and leaves you the call
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: fixPushed, author: "zhuravel"}) // the re-review posts a new P2: the loop's cap
	pr := h.wantState(2, store.PRNeedsAttention)
	if !strings.Contains(deref(pr.LastError), decideCall) {
		t.Fatalf("last_error = %q, want the call", deref(pr.LastError))
	}
	older := "fix: " + attention.FixCallsText([]attention.FixCall{{Thread: "4322458360", URL: callLink, Action: decideCall}}, "",
		attention.FixReport(deref(pr.LastError)))
	if _, err := h.st.DB().ExecContext(h.ctx, `UPDATE prs SET last_error = ? WHERE id = ?`, older, pr.ID); err != nil {
		t.Fatal(err)
	}
	h.cfg.Pipeline.FixCycles = cycles
	h.setThreads(append([]github.Thread{call}, extra...)...)
	h.pastSettle()
	return h
}

// rowNow is PR #2's loop row as a fixer's run sees it, on the fix job's
// goroutine (no t.Fatal there).
func rowNow(h *harness) (FixState, bool) {
	pr, err := h.lookupPR(2)
	if err != nil {
		h.t.Error(err)
		return FixState{}, false
	}
	st, ok, err := h.e.fixState(h.ctx, pr.ID)
	if err != nil {
		h.t.Error(err)
	}
	return st, ok
}

// repliesOnly is a fixer's run that pushes nothing and replies to the
// findings it had, leaving you nothing.
func repliesOnly(_ *harness, id string) (string, string) {
	return "", fixReport(id, "nothing", "1 threads (0 fixed, 0 already fixed, 1 not a bug, 0 won't fix)", "none")
}

// pushes is a fixer's run that pushes head and leaves you nothing.
func pushes(head string) besideRun {
	return func(_ *harness, id string) (string, string) {
		return head, fixReport(id, head[:7]+" Fix the finding", "1 threads (1 fixed, 0 already fixed, 0 not a bug, 0 won't fix)", "none")
	}
}

// buildsTheDecision is a fixer's run that builds your decision in the call's
// thread (decideThread): it replies there, won't fix, as the author, and
// pushes nothing.
func buildsTheDecision(h *harness, id string) (string, string) {
	h.gh.mu.Lock()
	h.gh.threads[2][0] = fixerSays(h.gh.threads[2][0], 4322459000, "Won't fix: stderr stays dropped (decided at "+callLink+").", h.clock.Now())
	h.gh.mu.Unlock()
	return "", fixReport(id, "nothing", "1 threads (0 fixed, 0 already fixed, 0 not a bug, 1 won't fix)", "none")
}

// wantCallOnce fails unless PR #2 needs attention of kind fix whose words
// name the call once, with each of more in them; it returns the words.
func wantCallOnce(t *testing.T, h *harness, more ...string) string {
	t.Helper()
	pr := h.wantState(2, store.PRNeedsAttention)
	msg := deref(pr.LastError)
	if n := strings.Count(msg, "decide another reviewer's finding on lib/sandbox.rb:185"); n != 1 {
		t.Errorf("last_error names the call %d times: %q", n, msg)
	}
	for _, m := range more {
		if !strings.Contains(msg, m) {
			t.Errorf("last_error = %q, want %q in it", msg, m)
		}
	}
	if kind, _ := kvValue(h, KVPRAttention(pr.ID)); kind != attention.KindFix {
		t.Errorf("attention kind = %q, want fix", kind)
	}
	return msg
}

// On an own PR (2026-11-14) the fixer left you a call on another reviewer's
// P2 (a bot's), then magnum's re-review of its push posted a new P2: the
// attention of the call alone held every start for ten hours, until you
// answered it. Now the look starts the loop on magnum's new finding while
// the call waits beside it, whether the call is in a person's thread or a
// bot's: its words and the verdict name the call, it does not count the
// call's thread as its work, and the loop's row marks that thread waiting
// and carries the call to its end, where it is yours again. At
// autofix_max_loops no loop starts that day: the work and the call need
// you.
func TestADecisionCallLeftToYouDoesNotHoldMagnumsNewFindings(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name     string
		bot      bool
		maxLoops int
	}{
		{name: "a person's call"},
		{name: "a bot's call", bot: true},
		{name: "the day's cap of loops", bot: true, maxLoops: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mods []func(*harness)
			if tc.maxLoops > 0 {
				mods = append(mods, func(h *harness) { h.cfg.Pipeline.AutofixMaxLoops = tc.maxLoops })
			}
			var mu sync.Mutex
			var row FixState
			second := func(h *harness, id string) (string, string) {
				st, _ := rowNow(h)
				mu.Lock()
				row = st
				mu.Unlock()
				return repliesOnly(h, id)
			}
			h := callAtOlderHead(t, tc.bot, 3, nil, []besideRun{second}, nil, mods...)
			pr := h.pr(2)
			h.tick()
			runs := h.fixRuns(pr.ID)
			if tc.maxLoops > 0 {
				h.wantOpen(OpenNeedsYou, "1 loop today: f starts another; 1 call waits for you: "+callLink)
				if len(runs) != 1 {
					t.Errorf("fix runs = %d at the day's cap, want the first loop's alone", len(runs))
				}
				return
			}
			h.wantOpen(OpenFixing, "starts a fix loop on 1 review of magnum's; 1 call waits for you: "+callLink)
			if len(runs) != 2 || h.fixStartBy() != autofixBy {
				t.Fatalf("fix runs = %d by %q, want autofix's loop on magnum's new finding", len(runs), h.fixStartBy())
			}
			if ev, ok := h.fixEvent("autofix.open"); !ok || ev.Message != "autofix starts a fix loop on 1 review of magnum's" {
				t.Errorf("autofix.open = %q, %v; want magnum's review alone as the loop's work", ev.Message, ok)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Contains(row.Waits, "call:4322458360") {
				t.Errorf("the loop's waits = %v, want the call's thread", row.Waits)
			}
			if len(row.Carried) != 1 || !slices.Equal(row.Carried[0].NeedsYou, []string{"4322458360 lib/sandbox.rb:185: not fixed."}) {
				t.Errorf("the loop carries %+v, want the call", row.Carried)
			}
			wantCallOnce(t, h) // its fixer left nothing, and the call is yours again
		})
	}
}

// The fixer of a loop beside your call leaves the call's thread alone, a
// person's or a bot's: its external file marks the thread waiting, by its
// first comment, though its reviewer wrote there again since the call (a
// new latest comment, which would make another thread new work), and the
// loop counts neither that thread nor the reviewer's new word as its work;
// a thread never handed beside it is the fixer's, as before. The loop's
// end asks the call once.
func TestTheFixerOfALoopBesideADecisionCallLeavesItsThreadAlone(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		bot  bool
	}{{name: "a person's call"}, {name: "a bot's call", bot: true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := callAtOlderHead(t, tc.bot, 3, nil, []besideRun{repliesOnly}, nil)
			lint := extThread(4322458500, "spec/a_spec.rb", 12, h.clock.Now(), "Repeated describe block", "lint-bot")
			again := callThread(h, tc.bot)
			first := again.Comments[0]
			again.Comments = append(again.Comments, github.ThreadComment{ID: decideThread + 7, AuthorLogin: first.AuthorLogin, AuthorType: first.AuthorType,
				AuthorAssociation: first.AuthorAssociation, Body: "Still applies after the push.", URL: prPage + "#discussion_r4322458367",
				CreatedAt: h.clock.Now()})
			h.setThreads(again, lint)
			h.tick()
			runs := h.fixRuns(h.pr(2).ID)
			if len(runs) != 2 {
				v, _ := h.openOf(2)
				t.Fatalf("fix runs = %d (verdict %s: %s), want a loop beside the call", len(runs), v.Verdict, v.Why)
			}
			if ev, ok := h.fixEvent("autofix.open"); !ok || ev.Message != "autofix starts a fix loop on 1 thread of a bot and 1 review of magnum's" {
				t.Errorf("autofix.open = %q, %v; want magnum's review and the lint thread as the loop's work", ev.Message, ok)
			}
			waits := map[int64]bool{}
			for _, th := range readExternalOf(t, runs[1]).Threads {
				waits[th.CommentID] = th.Waits
			}
			if !waits[decideThread] || waits[4322458500] {
				t.Errorf("waits in the loop's file = %v, want the call's thread alone", waits)
			}
			if n := h.gh.count("reply:"); n != 0 {
				t.Errorf("%d replies went out", n)
			}
			wantCallOnce(t, h)
		})
	}
}

// A loop beside your call puts the PR back in needs attention with the
// call, wherever it ends: after a push whose re-review is clean, after a
// re-review with findings whose next cycle (its file marks the thread
// waiting again) replies, at its cap (the cap's words first: it still
// holds the look's start), on a failed run, and beside a call of its own
// (each call once, though its fixer named yours again). A decision you made
// in the call's thread while the loop ran is a decision once the call is
// back: the look starts a loop on it, whose fixer builds it, and that loop
// lifts the attention, as before.
func TestADecisionCallStillOpenAfterTheLoopPutsThePRBackInNeedsYou(t *testing.T) {
	storetest.Parallel(t)
	t.Run("a push, then a clean re-review", func(t *testing.T) {
		h := callAtOlderHead(t, true, 3, map[string]map[string]int{fixPushed2: {}}, []besideRun{pushes(fixPushed2)}, nil)
		h.tick() // the loop beside the call pushes fixPushed2
		h.advance(time.Minute)
		reqPoll(h, prSpec{n: 2, head: fixPushed2, author: "zhuravel"})
		if _, ok := h.fixStateOf(2); ok {
			t.Fatal("the loop goes on after a clean re-review")
		}
		wantCallOnce(t, h)
	})
	t.Run("a re-review with findings, then a next cycle", func(t *testing.T) {
		var mu sync.Mutex
		var waits []string
		third := func(h *harness, id string) (string, string) {
			st, _ := rowNow(h)
			mu.Lock()
			waits = st.Waits
			mu.Unlock()
			return repliesOnly(h, id)
		}
		h := callAtOlderHead(t, true, 3, map[string]map[string]int{fixPushed2: {"P2": 1}}, []besideRun{pushes(fixPushed2), third}, nil)
		h.tick()
		h.advance(time.Minute)
		reqPoll(h, prSpec{n: 2, head: fixPushed2, author: "zhuravel"}) // the re-review's P2: cycle 2 runs and replies
		runs := h.fixRuns(h.pr(2).ID)
		if len(runs) != 3 {
			t.Fatalf("fix runs = %d, want the next cycle", len(runs))
		}
		if x := readExternalOf(t, runs[2]); len(x.Threads) != 1 || !x.Threads[0].Waits {
			t.Errorf("cycle 2's file = %+v, want the call's thread waiting", x.Threads)
		}
		mu.Lock()
		if !slices.Contains(waits, "call:4322458360") {
			t.Errorf("cycle 2's waits = %v", waits)
		}
		mu.Unlock()
		wantCallOnce(t, h)
	})
	t.Run("the cap", func(t *testing.T) {
		h := callAtOlderHead(t, true, 1, map[string]map[string]int{fixPushed2: {"P2": 1}}, []besideRun{pushes(fixPushed2)}, nil)
		h.tick()
		h.advance(time.Minute)
		reqPoll(h, prSpec{n: 2, head: fixPushed2, author: "zhuravel"}) // the re-review's P2 at the cap
		wantCallOnce(t, h, "1 fix cycle (2 on this PR), 1 finding left")
		h.pastSettle()
		h.tick()
		h.wantOpen(OpenNeedsYou, "needs your attention (fix)")
		if n := len(h.fixRuns(h.pr(2).ID)); n != 2 {
			t.Errorf("fix runs = %d: a loop started past the cap", n)
		}
		h.decide("Leave stderr dropped: reply won't fix.") // after a cap, your decision starts no loop by itself: `f` does
		h.pastSettle()
		h.tick()
		h.wantOpen(OpenNeedsYou, "needs your attention (fix)")
		if n := len(h.fixRuns(h.pr(2).ID)); n != 2 {
			t.Errorf("fix runs = %d: your decision started a loop past the cap", n)
		}
	})
	t.Run("the cap, with only optional work left", func(t *testing.T) {
		h := callAtOlderHead(t, true, 1, map[string]map[string]int{fixPushed2: {}}, []besideRun{pushes(fixPushed2)}, nil)
		h.rd.mu.Lock()
		inner := h.rd.script
		h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) { // the re-review posts a simplification alone
			res, err := inner(in)
			if err != nil || in.TargetSHA != fixPushed2 {
				return res, err
			}
			if _, err := h.st.DB().ExecContext(h.ctx, `UPDATE runs SET result_json = ? WHERE pr_id = ? AND target_sha = ? AND outcome = 'posted'`,
				`{"event":"COMMENTED","findings":{},"candidates":{"claude-simplify":{"suggested":1}}}`, in.PR.ID, fixPushed2); err != nil {
				return failRound(h.t, err)
			}
			return res, nil
		}
		h.rd.mu.Unlock()
		h.tick()
		h.advance(time.Minute)
		reqPoll(h, prSpec{n: 2, head: fixPushed2, author: "zhuravel"}) // the re-review's simplification at the cap
		wantCallOnce(t, h, "1 fix cycle (2 on this PR), 1 optional finding left")
		if _, ok := h.fixEvent("fix.capped"); !ok {
			t.Error("no fix.capped: the loop ended without the cap's words")
		}
		h.pastSettle()
		h.tick()
		h.wantOpen(OpenNeedsYou, "needs your attention (fix)")
		if n := len(h.fixRuns(h.pr(2).ID)); n != 2 {
			t.Errorf("fix runs = %d: a loop started past the cap", n)
		}
	})
	t.Run("a failed run", func(t *testing.T) {
		silent := func(_ *harness, _ string) (string, string) { return "", "" } // it writes no report
		h := callAtOlderHead(t, true, 3, map[string]map[string]int{fixPushed2: {"P2": 1}}, []besideRun{pushes(fixPushed2), silent}, nil)
		h.tick()
		h.advance(time.Minute)
		reqPoll(h, prSpec{n: 2, head: fixPushed2, author: "zhuravel"}) // cycle 2 fails
		wantCallOnce(t, h, "fix run failed: claude-fix wrote no report")
	})
	t.Run("a call of the loop's own", func(t *testing.T) {
		lint := extThread(4322458500, "spec/a_spec.rb", 12, time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC), "Repeated describe block", "lint-bot")
		declines := func(_ *harness, id string) (string, string) {
			return "", fixReport(id, "nothing", noReplies, "- 4322458500 spec/a_spec.rb:12: not fixed. the duplication is the spec's own\n"+leftTheCall)
		}
		h := callAtOlderHead(t, true, 3, nil, []besideRun{declines}, []github.Thread{lint})
		h.tick()
		wantCallOnce(t, h, "decide another reviewer's finding on spec/a_spec.rb:12")
	})
	// Your decision made while a re-review with findings was due reaches the
	// next cycle as no decision: the PR is out of needs attention then, so no
	// call is recorded for the file to date your word against, and the
	// thread stays marked waiting (the fixer leaves it, though its latest
	// comment is yours). The call is back at the loop's end, where your word
	// is its decision, and the loop that follows builds it.
	t.Run("you decided while a re-review with findings was due", func(t *testing.T) {
		var mu sync.Mutex
		var waits []string
		second := func(h *harness, id string) (string, string) {
			st, _ := rowNow(h)
			mu.Lock()
			waits = st.Waits
			mu.Unlock()
			return repliesOnly(h, id)
		}
		h := callAtOlderHead(t, true, 3, map[string]map[string]int{fixPushed2: {"P2": 1}}, []besideRun{pushes(fixPushed2), second, buildsTheDecision}, nil)
		h.tick() // the loop beside the call pushes fixPushed2
		h.advance(time.Minute)
		h.decide("Leave stderr dropped: reply won't fix.") // while its re-review is due
		h.advance(time.Minute)
		reqPoll(h, prSpec{n: 2, head: fixPushed2, author: "zhuravel", activity: h.clock.Now()}) // the re-review's P2: cycle 2 runs
		runs := h.fixRuns(h.pr(2).ID)
		if len(runs) != 3 {
			t.Fatalf("fix runs = %d, want the next cycle", len(runs))
		}
		if x := readExternalOf(t, runs[2]); len(x.Threads) != 1 || x.Threads[0].Decision || !x.Threads[0].Waits {
			t.Errorf("cycle 2's file = %+v, want the call's thread waiting, with no decision", x.Threads)
		}
		mu.Lock()
		if !slices.Contains(waits, "call:4322458360") {
			t.Errorf("cycle 2's waits = %v, want the call's thread", waits)
		}
		mu.Unlock()
		wantCallOnce(t, h)
		h.pastSettle()
		h.tick() // the call is back with your decision: the look starts a loop that builds it
		runs = h.fixRuns(h.pr(2).ID)
		if len(runs) != 4 {
			t.Fatalf("fix runs = %d, want a loop on your decision", len(runs))
		}
		if x := readExternalOf(t, runs[3]); len(x.Threads) != 1 || !x.Threads[0].Decision || x.Threads[0].Waits {
			t.Errorf("the loop's file = %+v, want your decision, not waiting", x.Threads)
		}
		if _, ok := h.fixEvent("fix.decisions_built"); !ok {
			t.Error("no fix.decisions_built: the loop that built your decision did not lift the attention")
		}
	})
	t.Run("you decided while the loop ran", func(t *testing.T) {
		h := callAtOlderHead(t, true, 3, map[string]map[string]int{fixPushed2: {}}, []besideRun{pushes(fixPushed2), buildsTheDecision}, nil)
		h.tick() // the loop beside the call pushes fixPushed2
		h.advance(time.Minute)
		h.decide("Leave stderr dropped: reply won't fix.") // while its re-review is due
		h.advance(time.Minute)
		reqPoll(h, prSpec{n: 2, head: fixPushed2, author: "zhuravel", activity: h.clock.Now()})
		wantCallOnce(t, h)
		h.pastSettle()
		h.tick() // your decision is work: the look starts a loop on it, which builds it
		runs := h.fixRuns(h.pr(2).ID)
		if len(runs) != 3 {
			t.Fatalf("fix runs = %d, want a loop on your decision", len(runs))
		}
		if x := readExternalOf(t, runs[2]); len(x.Threads) != 1 || !x.Threads[0].Decision {
			t.Errorf("the loop's file = %+v, want your decision", x.Threads)
		}
		h.wantState(2, store.PRReviewed)
		if _, ok := h.fixEvent("fix.decisions_built"); !ok {
			t.Error("no fix.decisions_built: the attention was not lifted by the loop that built your decision")
		}
	})
}

// A call's key among a loop's waits marks that thread waiting by its first
// comment, whatever its latest comment is (a reviewer's new reply does not
// make the call the fixer's), unless the thread holds your decision, which
// the fixer builds: a thread whose call you answered after it was made is
// marked a decision and never waiting, while the call you did not answer, or
// one a reviewer wrote in again, is marked waiting and no decision. An
// engine loop never has both at once (the file of a loop beside a call is
// its look's own read, which excludes a call you decided from the loop's
// keys, and a later cycle's file dates no call), so this holds the rule of
// the marks themselves.
func TestACallKeyMarksNoThreadThatHoldsYourDecisionWaiting(t *testing.T) {
	storetest.Parallel(t)
	call := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	root := func(id int64) github.Thread {
		return extThread(id, "lib/sandbox.rb", 185, call.Add(-time.Hour), "P2: `run` drops stderr", "review-bot")
	}
	reviewerAgain := root(200)
	reviewerAgain.Comments = append(reviewerAgain.Comments, github.ThreadComment{ID: 202, AuthorLogin: "review-bot", AuthorType: "Bot",
		Body: "Still applies.", CreatedAt: call.Add(time.Minute)})
	threads := []github.Thread{
		authorSays(root(100), 101, "Leave stderr dropped: reply won't fix.", call.Add(time.Minute)), // your decision
		reviewerAgain, // the reviewer wrote again, you did not answer
		root(300),     // untouched
	}
	calls := map[int64]time.Time{100: call, 200: call, 300: call}
	x, _ := externalOf(externalInput{Threads: threads, Author: "zhuravel", Own: []string{"talkable[bot]"}, Calls: calls})
	keys := fixwork.CallKeys([]attention.FixCall{{Thread: "100"}, {Thread: "200"}, {Thread: "300"}})
	type mark struct{ decision, waits bool }
	got := map[int64]mark{}
	for _, th := range x.Waiting(keys).Threads {
		got[th.CommentID] = mark{th.Decision, th.Waits}
	}
	want := map[int64]mark{100: {decision: true}, 200: {waits: true}, 300: {waits: true}}
	if !maps.Equal(got, want) {
		t.Errorf("marks (decision, waits) by thread = %v, want %v", got, want)
	}
}

// A loop starts beside your call only when its end can ask the call again
// as it is (besideCarry): the files beside the report the attention names
// place the call's thread, and make the very call the attention holds. Where
// they cannot, no loop starts and the attention holds the start, as it did
// before the rule: with no file there that places the thread (no threads
// file, so the loop's end could not say whose thread it is), with the files
// placing it as magnum's (the end would ask "decide magnum's finding"), and
// with a call in words this build would not write now (the end would ask it
// in today's).
func TestALoopStartsBesideNoCallItCannotCarryBack(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		prep func(t *testing.T, dir, msg string) string // changes the folder or the words; gives the attention's words
	}{
		{name: "the folder places no thread", prep: func(t *testing.T, dir, msg string) string {
			t.Helper()
			removeExternalFile(t, dir)
			return msg
		}},
		{name: "the files place the thread as magnum's", prep: func(t *testing.T, dir, msg string) string {
			t.Helper()
			removeExternalFile(t, dir)
			b, err := json.Marshal([]agents.ReviewThread{{CommentID: decideThread, Location: "lib/sandbox.rb:185"}})
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, pipeline.ThreadsFile), b, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			return msg
		}},
		{name: "the call is in words this build would not write", prep: func(t *testing.T, dir, msg string) string {
			t.Helper()
			return strings.Replace(msg, "`magnum fix talkable/talkable#2`", "`magnum fix #2`", 1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := callAtOlderHead(t, true, 3, nil, nil, nil)
			pr := h.pr(2)
			msg := deref(pr.LastError)
			dir := filepath.Dir(attention.FixReport(msg))
			if want := tc.prep(t, dir, msg); want != msg {
				if _, err := h.st.DB().ExecContext(h.ctx, `UPDATE prs SET last_error = ? WHERE id = ?`, want, pr.ID); err != nil {
					t.Fatal(err)
				}
				msg = want
			}
			h.tick()
			if n := len(h.fixRuns(pr.ID)); n != 1 {
				t.Errorf("fix runs = %d, want the first loop's alone: a loop started beside a call it cannot carry back", n)
			}
			h.wantOpen(OpenNeedsYou, "needs your attention (fix)")
			if got := deref(h.wantState(2, store.PRNeedsAttention).LastError); got != msg {
				t.Errorf("last_error = %q, want the attention as it was", got)
			}
		})
	}
}

// removeExternalFile removes the external file the fix job wrote beside
// dir's report, which places the other reviewers' threads.
func removeExternalFile(t *testing.T, dir string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, externalFile)); err != nil {
		t.Fatal(err)
	}
}
