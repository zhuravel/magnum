package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// The ports of the engine's fix_read_hold_test: a fix whose read of the
// other reviewers' items GitHub refuses for the rate limit waits for the
// budget, one whose file cannot be written goes on, and a loop whose fixer
// did not get them says so at its end.

// rateLimited is GitHub refusing a GraphQL read for the rate limit, as it
// refused talkable#12054's ("RATE_LIMIT: API rate limit already exceeded").
var rateLimited = &github.APIError{Op: "review threads example/shop#7",
	Errors: []github.GraphQLError{{Type: "RATE_LIMIT", Message: "API rate limit already exceeded for user ID 1."}}}

// rateLimitedThreads makes the fake GitHub refuse the PR's review threads
// for the rate limit, the client of the poll identity showing at the
// refusal that its budget is spent until until; off undoes both.
func (r *settleRig) rateLimitedThreads(until time.Time) (off func()) {
	r.t.Helper()
	r.threads.mu.Lock()
	r.threads.err = rateLimited
	r.threads.onRead = func(what string) { // the refused read shows the budget spent
		r.threads.mu.Lock()
		if r.threads.errOn == "" || r.threads.errOn == what {
			r.threads.rates["talkable-app"] = github.RateLimit{Limit: 5000, Remaining: 0, ResetAt: until}
		}
		r.threads.mu.Unlock()
	}
	r.threads.mu.Unlock()
	return func() {
		r.threads.mu.Lock()
		defer r.threads.mu.Unlock()
		r.threads.err, r.threads.onRead = nil, nil
	}
}

// colleaguesThread is the thread a colleague left on talkable#12054, on
// the shop PR an hour ago.
func (r *settleRig) colleaguesThread() {
	r.threads.set(7, thread(4335404192, "lib/sandbox.rb", 41, r.clock.Now().Add(-time.Hour), []string{"rev-ann"},
		"MINOR: `Dir.children` raises EACCES on the sandbox root"))
}

// On 2026-10-21 the fixer of talkable#12054 answered magnum's findings alone
// while a colleague's thread waited, because GitHub refused the read of the
// other reviewers' threads for the rate limit. The factory's read is made as
// the start goes out: refused for the rate limit, with the poll identity's
// client then showing the budget spent, the start waits (its run's record
// refuses it, so no prompt goes out), and the tick that finds the budget
// recovered starts it with the thread in the external file, read once. With
// the floor off the start goes out as before, on magnum's findings alone,
// and says so.
func TestAFixWhoseOtherReviewersReadIsRateLimitedIsHeldUntilTheBudgetRecovers(t *testing.T) {
	t.Run("held", func(t *testing.T) {
		r := newSettleRig(t)
		r.cfg.GitHub.BudgetFloor = 500
		r.colleaguesThread()
		until := r.clock.Now().Add(30 * time.Minute)
		off := r.rateLimitedThreads(until)
		r.fixes.handOver(shopPR)
		w := r.queueFix(shopPR, headA)
		r.fixTick()
		if turns := r.rt.fixerTurns(); len(turns) != 0 {
			t.Fatalf("the fixer was prompted %d times without the other reviewers' items", len(turns))
		}
		if evs := r.events(0, "fix.start"); len(evs) != 0 {
			t.Fatalf("fix.start %+v", evs)
		}
		if evs := r.eventsWith("fix.waits", "its start waits to read the PR's threads on GitHub: github budget: talkable-app at 0 points"); len(evs) != 1 {
			t.Fatalf("fix.waits %+v, want the start's wait for the budget said once", r.events(0, "fix.waits"))
		}
		off()
		reads := len(r.threads.readsOf())
		r.clock.Add(31 * time.Minute) // past the reset
		r.fixTick()
		turns := r.rt.fixerTurns()
		if len(turns) != 1 {
			t.Fatalf("the fixer's turns after the recovery %+v, want its start", turns)
		}
		x := r.externalOf(w.ID)
		if len(x.Threads) != 1 || x.Threads[0].CommentID != 4335404192 || x.Threads[0].Answered {
			t.Fatalf("threads %+v, want the colleague's thread unanswered", x.Threads)
		}
		count := map[string]int{}
		for _, rd := range r.threads.readsOf()[reads:] {
			count[rd.what]++
		}
		if count["comments"] != 1 {
			t.Fatalf("reads %v at the start that went out, want the conversation read once", count)
		}
	})
	t.Run("floor off", func(t *testing.T) {
		r := newSettleRig(t)
		r.cfg.GitHub.BudgetFloor = 0
		r.colleaguesThread()
		r.rateLimitedThreads(r.clock.Now().Add(30 * time.Minute))
		r.fixerAtWork(r.fixes, shopPR)
		if turns := r.rt.fixerTurns(); len(turns) != 1 {
			t.Fatalf("the fixer's turns %+v, want it started", turns)
		}
		evs := r.eventsWith("fix.external", "fx-fixer answers magnum's findings alone")
		if len(evs) != 1 || !strings.Contains(strings.ToLower(evs[0].Text), "rate_limit") && !strings.Contains(evs[0].Text, "rate limit") {
			t.Fatalf("fix.external %+v, want the rate limit named", r.events(0, "fix.external"))
		}
	})
}

// A fix reads the other reviewers' items as its start goes out, but they
// are not its whole work: when their file cannot be written beside the
// report (a directory stands there), the fixer is prompted on magnum's
// findings alone, and a warning says so; the runtime names no such file
// (TestAnExternalFileThatIsNoFileIsNamedNowhere).
func TestAFixWithFindingsGoesOnWhenTheOtherReviewersFileCannotBeWritten(t *testing.T) {
	r := newSettleRig(t)
	r.colleaguesThread()
	blocked := filepath.Join(filepath.Dir(r.reportOf("r-fix-1")), fixwork.ExternalFile, "x") // the first run's
	if err := os.MkdirAll(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	w, run := r.fixerAtWork(r.fixes, shopPR)
	if run != "r-fix-1" || len(r.rt.fixerTurns()) != 1 {
		t.Fatalf("run %s, turns %+v: want the fixer prompted once, on magnum's findings", run, r.rt.fixerTurns())
	}
	if evs := r.eventsWith("fix.external", "fx-fixer answers magnum's findings alone: their file could not be written"); len(evs) != 1 {
		t.Fatalf("fix.external %+v", r.events(0, "fix.external"))
	}
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("fix.failed %+v", evs)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkFixing {
		t.Fatalf("the loop is %s, want its fixer at work", got.Phase)
	}
}

// A cycle whose fixer did not get the other reviewers' items (a read that
// failed for a cause other than the rate limit, or GitHub cutting a list
// short) records it in the loop's record, and the loop's end says so, with
// what reads them again: fix.replied, the end's own words (a clean end, a
// quiet one, the attention of one that needs you, which `magnum fix
// --done` then refuses, since the fixer may have left more; never a failed
// run's), and the next cycle that read them says nothing of it.
func TestALoopWhoseOthersWereNotReadSaysSoAtItsEnd(t *testing.T) {
	const unread = "the other reviewers' threads and comments were not read (HTTP 502): `magnum fix example/shop#7` reads them again"
	badGateway := func(r *settleRig) {
		r.threads.mu.Lock()
		defer r.threads.mu.Unlock()
		r.threads.err = &github.APIError{Op: "review threads example/shop#7", Status: 502, Message: "Bad Gateway"}
	}
	t.Run("clean after the re-review", func(t *testing.T) {
		r := newSettleRig(t)
		badGateway(r)
		w, _ := r.pushedTurn()
		r.fixTick()
		if l := r.loop(w.ID); l.OthersUnread != "not read (HTTP 502)" {
			t.Fatalf("the loop's record %q, want the unread items on it", l.OthersUnread)
		}
		if evs := r.eventsWith("fix.replied", unread); len(evs) != 1 {
			t.Fatalf("fix.replied %+v, want %q", r.events(0, "fix.replied"), unread)
		}
		r.reReviewPosts(w, headB, [4]int{})
		if evs := r.eventsWith("fix.done", unread); len(evs) != 1 {
			t.Fatalf("fix.done %+v, want %q", r.events(0, "fix.done"), unread)
		}
	})
	t.Run("replied only", func(t *testing.T) {
		r := newSettleRig(t)
		badGateway(r)
		w, run := r.fixerAtWork(r.fixes, shopPR)
		r.report(run, nil)
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		if evs := r.eventsWith("fix.ended", unread); len(evs) != 1 || r.work(w.ID).Phase != registry.PRWorkIdle {
			t.Fatalf("fix.ended %+v, want the end to say %q", r.events(0, "fix.ended"), unread)
		}
	})
	t.Run("cut short", func(t *testing.T) {
		r := newSettleRig(t)
		r.colleaguesThread()
		r.threads.mu.Lock()
		r.threads.cut = true
		r.threads.mu.Unlock()
		_, run := r.fixerAtWork(r.fixes, shopPR)
		r.report(run, nil)
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		const cut = "the other reviewers' threads and comments were not all read (over 1000 review threads): `magnum fix example/shop#7` reads them again"
		if evs := r.eventsWith("fix.replied", cut); len(evs) != 1 {
			t.Fatalf("fix.replied %+v, want %q", r.events(0, "fix.replied"), cut)
		}
	})
	t.Run("needs you", func(t *testing.T) {
		r := newSettleRig(t)
		badGateway(r)
		w, run := r.fixerAtWork(r.fixes, shopPR)
		r.report(run, nil, "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change")
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		l := r.loop(w.ID)
		if l.Attention == nil || !strings.HasSuffix(l.Attention.Why, unread) || !strings.Contains(l.Attention.Why, "#discussion_r2101") {
			t.Fatalf("the attention %+v, want the call, then %q", l.Attention, unread)
		}
		q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: fixwork.AttentionMessage(l.Attention.Why)})
		if q.State != registry.RequestFailed || !strings.Contains(q.Result, "`magnum fix example/shop#7` reads them again") {
			t.Fatalf("fix --done %s %q, want it refused: the fixer may have left more", q.State, q.Result)
		}
	})
	// Every end but a failed run says it (the review of T4a.3a2, its
	// P3-5): a failed run's words carry no unread line.
	t.Run("a failed run", func(t *testing.T) {
		r := newSettleRig(t)
		badGateway(r)
		w, run := r.fixerAtWork(r.fixes, shopPR)
		r.rt.endFixer(run, store.RunEnded, "", false) // no report: the run failed
		r.fixTick()
		l := r.loop(w.ID)
		if l.Attention == nil || l.Attention.Cause != causeFailed || strings.Contains(l.Attention.Why, "other reviewers") {
			t.Fatalf("the attention %+v, want the failure without the unread items' line", l.Attention)
		}
		if evs := r.events(0, "fix.failed"); len(evs) != 1 || strings.Contains(evs[0].Text, "other reviewers") {
			t.Fatalf("fix.failed %+v, want the failure without the unread items' line", evs)
		}
	})
	t.Run("read by the next cycle", func(t *testing.T) {
		r := newSettleRig(t)
		badGateway(r)
		w, _ := r.fixerAtWork(r.fixes, shopPR)
		r.threads.mu.Lock()
		r.threads.err = nil
		r.threads.mu.Unlock()
		r.toNextCycle(w, 1, headB)
		_, run := r.turnOf(w.ID)
		r.report(run, nil)
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		evs := r.events(0, "fix.replied")
		if len(evs) != 2 || !strings.Contains(evs[0].Text, unread) || strings.Contains(evs[1].Text, "other reviewers") {
			t.Fatalf("fix.replied %+v, want the first cycle's unread items said and none by the cycle that read them", evs)
		}
	})
	t.Run("all read", func(t *testing.T) {
		r := newSettleRig(t)
		r.colleaguesThread()
		_, run := r.fixerAtWork(r.fixes, shopPR)
		r.report(run, nil)
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		if evs := r.events(0, "fix.replied"); len(evs) != 1 || strings.Contains(evs[0].Text, "other reviewers") {
			t.Fatalf("fix.replied %+v, want no word of unread items", evs)
		}
	})
}

// A loop's next cycle reads the other reviewers' items as its prompt goes
// out too: a read GitHub refuses for the rate limit holds the prompt, as a
// budget below the floor does (said once), with no prompt sent, and the
// tick that finds the budget recovered prompts cycle 2.
func TestANextFixCycleWhoseReadIsRateLimitedIsHeld(t *testing.T) {
	r := newSettleRig(t)
	r.cfg.GitHub.BudgetFloor = 500
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	off := r.rateLimitedThreads(r.clock.Now().Add(30 * time.Minute))
	r.threads.mu.Lock()
	r.threads.errOn = "reviews" // the prompt's read alone lists the reviews
	r.threads.mu.Unlock()
	r.toNextCycle(w, 1, headB)
	if turns := r.rt.fixerTurns(); len(turns) != 1 {
		t.Fatalf("the fixer's turns %+v: the next cycle was prompted without the other reviewers' items", turns)
	}
	if evs := r.eventsWith("fix.waits", "its prompt waits to read the PR's threads on GitHub: github budget: talkable-app at 0 points"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the prompt's wait said once", r.events(0, "fix.waits"))
	}
	off()
	r.fixTick()
	if turns := r.rt.fixerTurns(); len(turns) != 1 {
		t.Fatalf("the fixer's turns %+v while the budget is low, want one", turns)
	}
	r.clock.Add(31 * time.Minute)
	r.fixTick()
	turns := r.rt.fixerTurns()
	if len(turns) != 2 || turns[1].Cycle != 2 {
		t.Fatalf("the fixer's turns after the recovery %+v, want cycle 2's prompt", turns)
	}
	if got := r.work(w.ID); got.Cycle != 2 || got.Phase != registry.PRWorkFixing {
		t.Fatalf("the loop is %s at cycle %d, want cycle 2 at work", got.Phase, got.Cycle)
	}
}
