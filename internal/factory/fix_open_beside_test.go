package factory

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's start beside the fixer's calls (fix_open_start.go: the port
// of the engine's fix_beside.go start): the ports of the engine's
// fix_beside_test.go, under their names, over the factory's loop (its
// record's Waits and Carried, its external file, its end's attention by
// request).

// besideThread is the thread of the fixer's call you are asked to decide,
// on the shop PR.
const besideThread = lookDecideThread

// besideLink is that thread's link, which the calls name.
const besideLink = shopPage + "#discussion_r4322458360"

// besideEntry is the fixer's "## Needs you" entry that leaves you the call
// in besideThread.
const besideEntry = "4322458360 lib/sandbox.rb:185: not fixed."

// newLookSettle is a settle rig with the look on (autofix = "open") over
// the shop PR, handed over and imported, magnum's facts of it lookPR's.
func newLookSettle(t *testing.T, edit ...func(d *Deps)) (*settleRig, *lookRig) {
	t.Helper()
	r := newSettleRig(t, edit...)
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	look := &lookRig{harness: r.harness, fixes: r.fixes, threads: r.threads}
	look.w = look.handedOver(shopPR, headA)
	return r, look
}

// callThread is the thread of the call: a person's (rev-ann's), or a
// bot's, as on the live PR of 2026-11-14.
func (r *lookRig) callThread(bot bool) github.Thread {
	if bot {
		return thread(besideThread, "lib/sandbox.rb", 185, r.clock.Now().Add(-time.Hour), []string{"review-bot"}, "P2: `run` drops stderr")
	}
	return r.colleagueThread(besideThread)
}

// callBeside brings the shop PR to where an own PR was on 2026-11-14: an
// earlier loop of the factory's left you the call in th (handed to it), its
// attention the call alone, and magnum's review standing at the head has a
// new P2. The call's words are what the earlier loop's end made of its
// fixer's entry beside its report (an external file placing th as another
// reviewer's), so a loop beside it can ask it again as it is.
func (r *lookRig) callBeside(th github.Thread) []attention.FixCall {
	r.t.Helper()
	dir := r.t.TempDir()
	report := filepath.Join(dir, "fix-report.md")
	if err := fixwork.WriteExternalFile(filepath.Join(dir, fixwork.ExternalFile), fixwork.ExternalItems{Author: "zhuravel",
		Threads: []fixwork.ExternalThread{{CommentID: besideThread, URL: besideLink, Comments: []fixwork.ExternalComment{{ID: besideThread}}}}}); err != nil {
		r.t.Fatal(err)
	}
	calls, left := fixwork.NeedsYouCallsOf([]string{besideEntry}, nil, report, shopPage, "example/shop#7")
	if len(calls) != 1 || len(left) != 0 {
		r.t.Fatalf("the call of %q = %+v (left %v)", besideEntry, calls, left)
	}
	msg := "fix: " + attention.FixCallsText(calls, "", report)
	r.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.LastError, l.Attention = store.PRNeedsAttention, &msg, attention.KindFix
		l.Review.Counts, l.Review.Verdict, l.Review.Event = [4]int{0, 0, 1, 0}, store.VerdictBlocking, "REQUEST_CHANGES"
		sum := l.Review
		l.Stands = &sum
	})
	r.threads.set(7, th)
	last := th.Comments[len(th.Comments)-1].ID
	r.seedLedger(fixwork.Ledger{Since: r.clock.Now().Add(-3 * time.Hour), Reviews: []string{fixwork.ReviewKey("r-old")},
		Handed: map[string]time.Time{fixwork.ThreadKey(besideThread, last): r.clock.Now().Add(-2 * time.Hour)}})
	return calls
}

// wantCallOnce fails unless the loop's end asked magnum to raise the PR's
// attention with words that name the call once, with each of more.
func (r *settleRig) wantCallOnce(more ...string) string {
	r.t.Helper()
	as := r.reqs.attentions(r.t)
	if len(as) == 0 {
		r.t.Fatalf("no attention raised: the call is not yours again")
	}
	why := as[len(as)-1].Why
	if n := strings.Count(why, "decide another reviewer's finding on lib/sandbox.rb:185"); n != 1 {
		r.t.Errorf("the attention's words name the call %d times: %q", n, why)
	}
	for _, m := range more {
		if !strings.Contains(why, m) {
			r.t.Errorf("the attention's words = %q, want %q in them", why, m)
		}
	}
	return why
}

// endTurnWith ends the shop PR's fixer's turn with its report: pushed
// (nothing for none) and its Needs you entries, and settles it.
func (r *settleRig) endTurnWith(pushed string, needs ...string) {
	r.t.Helper()
	w := r.shopWork()
	_, run := r.turnOf(w.ID)
	var commits []string
	r.mu.Lock()
	r.head = headA
	if pushed != "" {
		r.head = pushed
		commits = []string{pushed[:7]}
	}
	r.mu.Unlock()
	if pushed != "" {
		r.setPRHead(pushed, nil)
	}
	r.report(run, commits, needs...)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
}

// A loop worked on magnum's review once: after it ends, the review is in
// the ledger, and later looks start nothing more for it.
func TestAutofixOpenStartsOnceForOneMagnumReview(t *testing.T) {
	r, look := newLookSettle(t)
	look.findings(2)
	r.fixTick()
	look.wantAutofixLoop()
	r.endTurnWith("") // the loop runs and ends: the fixer replied to every finding
	for range 3 {
		r.clock.Add(40 * time.Minute)
		r.fixTick()
	}
	if n := look.fixersOf(shopPR); n != 1 {
		t.Errorf("%d fixers, want one loop for the one review", n)
	}
	if l := look.ledger(); !slices.Contains(l.Reviews, fixwork.ReviewKey("r-review")) {
		t.Errorf("ledger = %+v, want the review worked on", l)
	}
}

// On an own PR (2026-11-14) the fixer left you a call on another reviewer's
// P2 (a bot's), then magnum's re-review of its push posted a new P2: the
// attention of the call alone held every start for ten hours, until you
// answered it. The look starts the loop on magnum's new finding while the
// call waits beside it, whether the call is in a person's thread or a
// bot's: its words and the verdict name the call, it does not count the
// call's thread as its work, and the loop's record marks that thread
// waiting and carries the call to its end, where it is yours again. At
// autofix_max_loops no loop starts that day: the work and the call need
// you.
func TestADecisionCallLeftToYouDoesNotHoldMagnumsNewFindings(t *testing.T) {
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
			r, look := newLookSettle(t)
			look.callBeside(look.callThread(tc.bot))
			if tc.maxLoops > 0 {
				r.cfg.Pipeline.AutofixMaxLoops = tc.maxLoops
				l := look.ledger()
				l.Starts = []time.Time{r.clock.Now().Add(-time.Hour)}
				look.seedLedger(l)
			}
			r.fixTick()
			if tc.maxLoops > 0 {
				look.wantOpen(fixwork.OpenNeedsYou, "1 loop today: f starts another; 1 call waits for you: "+besideLink)
				look.wantNothingQueued()
				return
			}
			look.wantAutofixLoop()
			if evs := r.eventsWith("autofix.open", "autofix starts a fix loop on 1 review of magnum's"); len(evs) != 1 {
				t.Errorf("autofix.open %+v, want magnum's review alone as the loop's work", r.events(0, "autofix.open"))
			}
			l := r.loop(look.w.ID)
			if !slices.Contains(l.Waits, "call:4322458360") {
				t.Errorf("the loop's waits = %v, want the call's thread", l.Waits)
			}
			if len(l.Carried) != 1 || !slices.Equal(l.Carried[0].NeedsYou, []string{besideEntry}) {
				t.Errorf("the loop carries %+v, want the call", l.Carried)
			}
			r.endTurnWith("") // its fixer left nothing
			r.wantCallOnce()  // and the call is yours again
		})
	}
}

// The fixer of a loop beside your call leaves the call's thread alone, a
// person's or a bot's: its external file marks the thread waiting, by its
// first comment, though its reviewer wrote there again since the call (a
// new latest comment, which would make another thread new work), and the
// loop counts neither that thread nor the reviewer's new word as its work;
// a thread never handed beside it is the fixer's, as before. The loop's end
// asks the call once.
func TestTheFixerOfALoopBesideADecisionCallLeavesItsThreadAlone(t *testing.T) {
	for _, tc := range []struct {
		name string
		bot  bool
	}{{name: "a person's call"}, {name: "a bot's call", bot: true}} {
		t.Run(tc.name, func(t *testing.T) {
			r, look := newLookSettle(t)
			th := look.callThread(tc.bot)
			look.callBeside(th)
			lint := thread(4322458500, "spec/a_spec.rb", 12, r.clock.Now(), []string{"lint-bot"}, "Repeated describe block")
			first := th.Comments[0]
			th.Comments = append(th.Comments, github.ThreadComment{ID: besideThread + 7, AuthorLogin: first.AuthorLogin, AuthorType: first.AuthorType,
				AuthorAssociation: first.AuthorAssociation, Body: "Still applies after the push.", URL: shopPage + "#discussion_r4322458367",
				CreatedAt: r.clock.Now()})
			look.threads.set(7, th, lint)
			r.fixTick()
			look.wantAutofixLoop()
			if evs := r.eventsWith("autofix.open", "autofix starts a fix loop on 1 thread of a bot and 1 review of magnum's"); len(evs) != 1 {
				t.Errorf("autofix.open %+v, want magnum's review and the lint thread as the loop's work", r.events(0, "autofix.open"))
			}
			waits := map[int64]bool{}
			for _, x := range r.externalOf(look.w.ID).Threads {
				waits[x.CommentID] = x.Waits
			}
			if !waits[besideThread] || waits[4322458500] {
				t.Errorf("waits in the loop's file = %v, want the call's thread alone", waits)
			}
			r.endTurnWith("")
			r.wantCallOnce()
		})
	}
}

// A loop beside your call puts the PR back in needs you with the call,
// wherever it ends: after a push whose re-review is clean, at its cap (the
// cap's words first), on a failed run, and beside a call of its own (each
// call once). The engine's rows of your decision made while the loop ran
// are the factory's settle's (T4a.3a's decision marks), named in DECISIONS.
func TestADecisionCallStillOpenAfterTheLoopPutsThePRBackInNeedsYou(t *testing.T) {
	reReview := func(r *settleRig, counts [4]int) {
		r.t.Helper()
		w := r.shopWork()
		r.magnumReviews(headB, counts)
		r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}, "posted", "")
		r.clock.Add(r.e.fixAnswerWait())
		r.fixTick()
	}
	t.Run("a push, then a clean re-review", func(t *testing.T) {
		r, look := newLookSettle(t)
		look.callBeside(look.callThread(true))
		r.fixTick()
		look.wantAutofixLoop()
		r.endTurnWith(headB)
		reReview(r, [4]int{})
		r.wantCallOnce()
	})
	t.Run("the cap", func(t *testing.T) {
		r, look := newLookSettle(t)
		r.cfg.Pipeline.FixCycles = 1
		look.callBeside(look.callThread(true))
		r.fixTick()
		look.wantAutofixLoop()
		r.endTurnWith(headB)
		reReview(r, [4]int{0, 0, 1, 0})
		why := r.wantCallOnce("1 fix cycle")
		if strings.Index(why, "1 fix cycle") > strings.Index(why, "decide another reviewer's finding") {
			t.Errorf("the attention's words = %q, want the cap's words before the call", why)
		}
	})
	t.Run("a failed run", func(t *testing.T) {
		r, look := newLookSettle(t)
		look.callBeside(look.callThread(true))
		r.fixTick()
		look.wantAutofixLoop()
		w := r.shopWork()
		_, run := r.turnOf(w.ID)
		r.rt.endFixer(run, store.RunFailed, "the agent crashed", false)
		r.fixTick()
		r.wantCallOnce("failed")
	})
	t.Run("a call of the loop's own", func(t *testing.T) {
		r, look := newLookSettle(t)
		th := look.callThread(true)
		look.callBeside(th)
		lint := thread(4322458500, "spec/a_spec.rb", 12, r.clock.Now(), []string{"lint-bot"}, "Repeated describe block")
		look.threads.set(7, th, lint)
		r.fixTick()
		look.wantAutofixLoop()
		r.endTurnWith("", "4322458500 spec/a_spec.rb:12: not fixed. the duplication is the spec's own", besideEntry)
		r.wantCallOnce("decide another reviewer's finding on spec/a_spec.rb:12")
	})
}

// A loop starts beside your call only when its end can ask the call again
// as it is (besideCarry): the files beside the report the attention names
// place the call's thread, and make the very call the attention holds.
// Where they cannot, no loop starts and the attention holds the start, as
// it did before the rule: with no file there that places the thread, with
// the files placing it as magnum's, and with a call in words this build
// would not write now.
func TestALoopStartsBesideNoCallItCannotCarryBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		prep func(t *testing.T, dir, msg string) string // changes the folder or the words; gives the attention's words
	}{
		{name: "the folder places no thread", prep: func(t *testing.T, dir, msg string) string {
			t.Helper()
			if err := os.Remove(filepath.Join(dir, fixwork.ExternalFile)); err != nil {
				t.Fatal(err)
			}
			return msg
		}},
		{name: "the files place the thread as magnum's", prep: func(t *testing.T, dir, msg string) string {
			t.Helper()
			if err := os.Remove(filepath.Join(dir, fixwork.ExternalFile)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, pipeline.ThreadsFile), []byte(`[{"comment_id":4322458360,"location":"lib/sandbox.rb:185"}]`),
				0o600); err != nil {
				t.Fatal(err)
			}
			return msg
		}},
		{name: "the call is in words this build would not write", prep: func(t *testing.T, dir, msg string) string {
			t.Helper()
			return strings.Replace(msg, "`magnum fix example/shop#7`", "`magnum fix #7`", 1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, look := newLookSettle(t)
			look.callBeside(look.callThread(true))
			msg := store.Deref(r.fixes.looks[shopPR].PR.LastError)
			if want := tc.prep(t, filepath.Dir(attention.FixReport(msg)), msg); want != msg {
				look.edit(shopPR, func(l *FixLook) { l.PR.LastError = &want })
			}
			r.fixTick()
			look.wantNothingQueued()
			look.wantOpen(fixwork.OpenNeedsYou, "needs your attention (fix)")
		})
	}
}
