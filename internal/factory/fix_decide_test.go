package factory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// The ports of the engine's fix_decide_test (and of fix_optional_test's
// decide and lift): your decisions on the fixer's calls, the decide handler
// that posts them as you, and what a loop's end does with them.

// decideThread is rev-ann's thread on the shop PR that the fixer leaves to
// you.
const decideThread = 4322458360

// decideCall is the call the fixer's "not fixed." entry in decideThread
// makes, in the factory's words.
const decideCall = "decide another reviewer's finding on lib/sandbox.rb:185: the fixer declined it; reply won't fix at " +
	shopPage + "#discussion_r4322458360, or `magnum fix example/shop#7` sends it back"

// leftDecision is the first fixer's "## Needs you" entry in decideThread:
// rev-ann's thread, declined as a product choice.
const leftDecision = "4322458360 lib/sandbox.rb:185: not fixed. keeping stderr is a product choice"

// decideRoot is rev-ann's thread as the fixer found it.
func decideRoot() github.Thread {
	return thread(decideThread, "lib/sandbox.rb", 185, t0.Add(-3*time.Hour), []string{"rev-ann"}, "Should this keep stderr?")
}

// leftADecision runs one loop on the shop PR whose fixer leaves rev-ann's
// thread to you (needs, leftDecision among them), with no push: the loop is
// held with the call to decide it, ten minutes ago. It returns the work.
func (r *settleRig) leftADecision(needs ...string) registry.PRWork {
	r.t.Helper()
	if len(needs) == 0 {
		needs = []string{leftDecision}
	}
	r.threads.set(7, decideRoot())
	w, _ := r.unpushedTurn(needs...)
	r.fixTick()
	l := r.loop(w.ID)
	if l.Attention == nil || !strings.Contains(l.Attention.Why, decideCall) {
		r.t.Fatalf("the held loop's attention %+v, want the call to decide rev-ann's thread", l.Attention)
	}
	r.clock.Add(10 * time.Minute)
	return r.work(w.ID)
}

// decide makes your reply in decideThread on GitHub now: the decision.
func (r *settleRig) decide(body string) {
	r.t.Helper()
	r.threads.mu.Lock()
	defer r.threads.mu.Unlock()
	r.threads.threads[7] = []github.Thread{youSay(r.threads.threads[7][0], 4322458999, body, r.clock.Now())}
}

// fixerBuilds has the fixer of PR work w's turn reply, fix-marked, in
// decideThread (building your decision), then end its run with a report of
// no push and needs.
func (r *settleRig) fixerBuilds(w registry.PRWork, body string, needs ...string) {
	r.t.Helper()
	_, run := r.turnOf(w.ID)
	r.threads.mu.Lock()
	r.threads.threads[7] = []github.Thread{fixerSays(r.threads.threads[7][0], 4322459000, body+"\n\n"+postreview.FixReplyMarker,
		r.clock.Now())}
	r.threads.mu.Unlock()
	r.report(run, nil, needs...)
	r.rt.endFixer(run, store.RunEnded, "", false)
}

// nextLoop asks a fix of the shop PR again and starts it.
func (r *settleRig) nextLoop() {
	r.t.Helper()
	r.clock.Add(time.Minute)
	if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
		r.t.Fatal(err)
	}
	r.fixTick()
}

// lifts are the attention lifts the fix lane asked of magnum.
func (r *settleRig) lifts() []fixwork.AttentionPayload {
	r.t.Helper()
	var out []fixwork.AttentionPayload
	for _, a := range r.reqs.attentions(r.t) {
		if !a.Raise {
			out = append(out, a)
		}
	}
	return out
}

// The fixer builds your decision: it replies in the thread, and GitHub
// shows that reply. Its loop pushed nothing and left nothing, and every
// call of the attention it started over was a decision it built, so that
// attention is lifted (the engine's liftDecided): magnum is asked to lift
// it by request, in its words, the loop goes idle, and fix.decisions and
// fix.decisions_built say so.
func TestALoopThatBuiltEveryDecisionLiftsTheAttention(t *testing.T) {
	r := newSettleRig(t)
	w := r.leftADecision()
	over := r.loop(w.ID).Attention
	r.decide("Drop it: reply won't fix.")
	r.nextLoop()
	r.fixerBuilds(w, "Won't fix: stderr stays dropped (decided at "+shopPage+"#discussion_r4322458999).")
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		t.Fatalf("the loop is %s, want it ended with nothing left", got.Phase)
	}
	lifts := r.lifts()
	if len(lifts) != 1 || lifts[0].Why != over.Why || lifts[0].Cause != causeNeedsYou {
		t.Fatalf("lifts %+v, want one of the attention the loop started over, %q", lifts, over.Why)
	}
	if evs := r.eventsWith("fix.decisions", "built your decision in 1 thread"); len(evs) != 1 {
		t.Fatalf("fix.decisions %+v", r.events(0, "fix.decisions"))
	}
	if evs := r.eventsWith("fix.decisions_built", "built every decision you made"); len(evs) != 1 {
		t.Fatalf("fix.decisions_built %+v", r.events(0, "fix.decisions_built"))
	}
	if l := r.loop(w.ID); l.Over == nil || l.Over.Lifted.IsZero() || l.Attention != nil {
		t.Fatalf("the loop's record %+v, want the attention it started over lifted and none of its own", l)
	}
}

// A loop that started over an attention and ended quietly without building
// its call (you had not decided it yet) leaves that attention up on
// magnum's row, so the next loop still starts over it and still asks its
// call (nextLoop's Over from the loop before; the review of T4a.3a2, its
// P3-2): your reply after that quiet end is your decision in the next
// loop's file, not an answer.
func TestAQuietEndOverAnAttentionKeepsItsCallsForTheNextLoop(t *testing.T) {
	r := newSettleRig(t)
	w := r.leftADecision()
	r.nextLoop() // a loop over the held end's attention, with its call undecided
	_, run := r.turnOf(w.ID)
	r.report(run, nil) // it pushed nothing and left nothing
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		t.Fatalf("the loop is %s, want it ended quietly", got.Phase)
	}
	if l := r.loop(w.ID); l.Over == nil || !l.Over.Lifted.IsZero() || len(r.lifts()) != 0 {
		t.Fatalf("the quiet end's record %+v, lifts %+v: want the attention it started over still up", l.Over, r.lifts())
	}
	r.clock.Add(time.Minute)
	r.decide("Keep stderr: fix the drop.")
	r.nextLoop()
	if l := r.loop(w.ID); l.Over == nil || len(l.Calls) == 0 {
		t.Fatalf("the next loop's record: over %+v, calls %v; want the standing attention and its call", l.Over, l.Calls)
	}
	x := r.externalOf(w.ID)
	if len(x.Threads) != 1 || !x.Threads[0].Decision {
		t.Errorf("threads %+v, want your reply after the quiet end marked your decision", x.Threads)
	}
}

// failedPushReport writes the report of run as a fixer whose push failed
// (rejected), with needs left.
func (r *settleRig) failedPushReport(run string, needs ...string) {
	r.t.Helper()
	n := "none"
	if len(needs) > 0 {
		n = "- " + strings.Join(needs, "\n- ")
	}
	path := r.reportOf(run)
	text := agents.ReportMarker(run) + "\n## Pushed\npush failed: rejected\n## Replied\n0 threads (0 fixed, 0 already fixed, 0 not a bug, " +
		"0 won't fix)\n## Needs you\n" + n + "\n"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// A fix run that fails over your decisions keeps them: the failure's
// attention names their calls after its own words (the engine's
// keepDecisions), so the next fix still builds them, and the next loop's
// file still marks your decision. A call GitHub shows the failed run built
// (a fix-marked reply of the fixer's after it) is done and goes.
func TestAFailedRunKeepsYourDecisions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		end   func(r *settleRig, w registry.PRWork, run string)
		built bool
		// undecided leaves the call undecided.
		undecided bool
		// guessed: the run built it, but the end cannot see that on GitHub
		// (callsOpen's guesses), so the words keep the call, and the rest
		// is the built call's.
		guessed bool
	}{
		{name: "no report", end: func(r *settleRig, _ registry.PRWork, run string) {
			r.rt.endFixer(run, store.RunEnded, "", false)
		}},
		{name: "a failed push", end: func(r *settleRig, _ registry.PRWork, run string) {
			r.failedPushReport(run, leftDecision)
			r.rt.endFixer(run, store.RunEnded, "", false)
		}},
		{name: "a failed push after it built your decision", built: true, end: func(r *settleRig, _ registry.PRWork, run string) {
			r.builtThenFailedToPush(run)
		}},
		// A person's decision never closes on a guess (the review of
		// T4a.3a2, its P3-4): a read of the threads that fails at the end,
		// and a poll identity below the floor then (no read), keep the call.
		{name: "the threads read fails at the end", guessed: true, end: func(r *settleRig, _ registry.PRWork, run string) {
			r.builtThenFailedToPush(run)
			r.threads.mu.Lock()
			r.threads.err, r.threads.errOn = &github.APIError{Op: "review threads example/shop#7", Status: 502, Message: "Bad Gateway"}, "threads"
			r.threads.mu.Unlock()
		}},
		{name: "the poll identity below the floor at the end", guessed: true, end: func(r *settleRig, _ registry.PRWork, run string) {
			r.builtThenFailedToPush(run)
			r.cfg.GitHub.BudgetFloor = 500
			r.threads.mu.Lock()
			r.threads.rates["talkable-app"] = github.RateLimit{Limit: 5000, Remaining: 312, ResetAt: r.clock.Now().Add(time.Hour)}
			r.threads.mu.Unlock()
		}},
		// magnum's re-review of the loop's push replaced the attention the
		// loop started over (forceReview clears its words), so a failure
		// after it keeps none of that attention's calls in its own words,
		// though the call is still open (you did not decide it, and the
		// fixer did not answer it).
		{name: "a failed run after the loop pushed", built: true, undecided: true, end: func(r *settleRig, w registry.PRWork, _ string) {
			r.toNextCycle(w, 1, headB)
			if l := r.loop(w.ID); l.Over != nil {
				r.t.Fatalf("after the push the loop still starts over %+v", l.Over)
			}
			_, run := r.turnOf(w.ID)
			r.rt.endFixer(run, store.RunEnded, "", false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w := r.leftADecision()
			if !tc.undecided {
				r.decide("Keep stderr: fix the drop.")
			}
			r.nextLoop()
			_, run := r.turnOf(w.ID)
			tc.end(r, w, run)
			r.fixTick()
			l := r.loop(w.ID)
			if r.work(w.ID).Phase != registry.PRWorkHeld || l.Attention == nil || l.Attention.Cause != causeFailed {
				t.Fatalf("the loop's end %+v, want it held for you as failed", l.Attention)
			}
			if why := l.Attention.Why; !strings.HasPrefix(why, "fix run failed: ") || strings.Contains(why, decideCall) == tc.built {
				t.Fatalf("the failure's words %q, want the failure, and the call unless the run built it", why)
			}
			if tc.built || tc.guessed {
				return
			}
			r.nextLoop()
			x := r.externalOf(w.ID)
			if len(x.Threads) != 1 || !x.Threads[0].Decision || x.Threads[0].DecisionURL != shopPage+"#discussion_r4322458999" {
				t.Fatalf("threads %+v, want your decision still to build", x.Threads)
			}
		})
	}
}

// builtThenFailedToPush has the fixer of run build your decision (its
// fix-marked reply in decideThread, which GitHub shows) and then fail its
// push, its run ended.
func (r *settleRig) builtThenFailedToPush(run string) {
	r.t.Helper()
	r.clock.Add(time.Minute)
	r.threads.mu.Lock()
	r.threads.threads[7] = []github.Thread{fixerSays(r.threads.threads[7][0], 4322459000, "Fixed in 1a2b3c4: the drop is gone (decided at "+
		shopPage+"#discussion_r4322458999).\n\n"+postreview.FixReplyMarker, r.clock.Now())}
	r.threads.mu.Unlock()
	r.failedPushReport(run)
	r.rt.endFixer(run, store.RunEnded, "", false)
}

// leftDescription is a "## Needs you" entry beside leftDecision that asks
// something else of you: the description, which the attention names in the
// older words.
const leftDescription = "5808905525 description: not fixed. the title is the product's call"

// A fixer that leaves something else under Needs you, and neither builds
// your decision nor leaves it there, has the new attention, which replaces
// the one you decided on, name the decision's call beside its own entry.
func TestADecisionTheFixerDidNotBuildGoesBackBesideWhatItLeft(t *testing.T) {
	r := newSettleRig(t)
	w := r.leftADecision()
	r.decide("Keep stderr: fix the drop.")
	r.nextLoop()
	_, run := r.turnOf(w.ID)
	r.report(run, nil, leftDescription)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	l := r.loop(w.ID)
	if r.work(w.ID).Phase != registry.PRWorkHeld || l.Attention == nil || l.Attention.Cause != causeNeedsYou {
		t.Fatalf("the loop's end %+v, want it held for you", l.Attention)
	}
	if why := l.Attention.Why; !strings.Contains(why, decideCall) || !strings.Contains(why, "5808905525 description") {
		t.Fatalf("the attention's words %q, want the call again beside the description", why)
	}
}

// A person's decision never closes on the fixer's word alone: a fixer that
// neither builds it (no reply of its own on GitHub since it started) nor
// leaves it under Needs you has it put back there, so the loop needs you
// for it again, with the call; your earlier reply, older than this call, is
// no decision any more.
func TestADecisionTheFixerDidNotBuildGoesBackToNeedsYou(t *testing.T) {
	r := newSettleRig(t)
	w := r.leftADecision()
	r.decide("Keep stderr: fix the drop.")
	r.nextLoop()
	_, run := r.turnOf(w.ID)
	r.report(run, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	l := r.loop(w.ID)
	if l.Attention == nil || !strings.Contains(l.Attention.Why, decideCall) {
		t.Fatalf("the loop's end %+v, want the call again", l.Attention)
	}
	if evs := r.eventsWith("fix.decisions", "1 decision goes back to you"); len(evs) != 1 {
		t.Fatalf("fix.decisions %+v", r.events(0, "fix.decisions"))
	}
	next, err := r.e.nextLoop(r.work(w.ID), "magnum fix", r.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if calls := r.e.fixerCalls(w, next); len(calls) != 1 {
		t.Fatalf("open calls %v, want rev-ann's thread", calls)
	}
	fp, err := r.fixes.FixPR(r.ctx, shopPR)
	if err != nil {
		t.Fatal(err)
	}
	read := r.e.readExternal(r.ctx, r.work(w.ID), fp, next)
	if th := read.items.Threads; read.err != nil || len(th) != 1 || th[0].Decision || !th[0].Answered {
		t.Fatalf("threads %+v (%v), want your older reply read as an answer to the old call", th, read.err)
	}
}

// A loop that built your decision lifts only an attention of decision calls
// alone: one that also asks something else of you (here the description,
// in the older words) stays for the rest.
func TestALoopThatBuiltYourDecisionKeepsAnAttentionThatAsksMore(t *testing.T) {
	r := newSettleRig(t)
	w := r.leftADecision(leftDecision, leftDescription)
	before := r.loop(w.ID).Attention.Why
	if !strings.Contains(before, "1 more finding needs your call (5808905525 description)") {
		t.Fatalf("the attention's words %q, want the description beside the call", before)
	}
	r.decide("Drop it: reply won't fix.")
	r.nextLoop()
	r.fixerBuilds(w, "Won't fix: stderr stays dropped (decided at "+shopPage+"#discussion_r4322458999).")
	r.fixTick()
	if evs := r.eventsWith("fix.decisions", "built your decision in 1 thread"); len(evs) != 1 {
		t.Fatalf("fix.decisions %+v", r.events(0, "fix.decisions"))
	}
	if lifts := r.lifts(); len(lifts) != 0 {
		t.Fatalf("lifts %+v of an attention that asks more", lifts)
	}
	if evs := r.events(0, "fix.decisions_built"); len(evs) != 0 {
		t.Fatalf("fix.decisions_built %+v over an attention that asks more", evs)
	}
	if l := r.loop(w.ID); l.Over == nil || !l.Over.Lifted.IsZero() || l.Over.Why != before {
		t.Fatalf("the attention the loop started over %+v, want it as it was, for the next loop", l.Over)
	}
}

// earlierP3Entry is a fixer's "## Needs you" entry, from before optional
// calls, that leaves you magnum's P3 author's call to decide.
const earlierP3Entry = "4302866759 P3 app/models/offer.rb:42: not fixed. This is the author's call: option A keeps the cap, option B lifts it"

// earlierP3Call is the call that entry makes: decide magnum's P3, which the
// fixer declined.
const earlierP3Call = "decide magnum's P3 on app/models/offer.rb:42: the fixer declined it; reply won't fix at " +
	shopPage + "#discussion_r4302866759, or `magnum fix example/shop#7` sends it back"

// heldByAnEarlierP3 runs one loop on the shop PR, whose review posted
// magnum's P3 author's call (optionalThread, beside others on GitHub), and
// whose fixer, from before optional calls, left needs under "## Needs you"
// (earlierP3Entry among them), so the loop is held with the call to decide
// the P3, ten minutes ago.
func (r *settleRig) heldByAnEarlierP3(needs []string, others ...github.Thread) registry.PRWork {
	r.t.Helper()
	r.optionalReview(headA, optionalP3)
	th := magnumsThread(optionalThread, "app/models/offer.rb", 42, t0.Add(-time.Hour), false)
	th.Comments[0].Body = optionalP3
	r.threads.set(7, append([]github.Thread{th}, others...)...)
	w, _ := r.unpushedTurn(needs...)
	r.fixTick()
	if l := r.loop(w.ID); l.Attention == nil || !strings.Contains(l.Attention.Why, earlierP3Call) {
		r.t.Fatalf("the held loop's attention %+v, want the call to decide magnum's P3", l.Attention)
	}
	r.clock.Add(10 * time.Minute)
	return r.work(w.ID)
}

// optionalTurn starts the next loop on PR work w, whose fixer leaves
// optional (its "## Optional calls") and nothing else, and settles it.
func (r *settleRig) optionalTurn(w registry.PRWork, optional ...string) {
	r.t.Helper()
	r.nextLoop()
	_, run := r.turnOf(w.ID)
	r.report(run, nil)
	withOptional(r.t, r.reportOf(run), optional...)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
}

// A loop held by an earlier fixer's call to decide magnum's P3 author's
// call stayed so after a fix whose fixer listed that P3 as an optional
// call and left nothing else (the port of the engine's test of this name):
// now a loop with no Needs you whose optional calls cover every call of
// the attention it started over (the same threads) lifts it, by request,
// with fix.optional_lifted, and keeps the P3 as your optional call. An
// attention with a call the loop did not cover stays as it is, the
// fixer's id of another call at the P3's place covers nothing, nor does an
// optional call at the P3's place cover a call at another, a loop that
// could not read the threads (no external file) counts no optional call,
// and a decision of yours in the P3's thread is no optional call: it goes
// back to you unless the fixer builds it.
func TestAnOptionalCallLiftsTheEarlierAttentionOfItsP3(t *testing.T) {
	revAnn := thread(decideThread, "lib/sandbox.rb", 185, t0.Add(-5*time.Hour), []string{"rev-ann"}, "MINOR: `run` drops stderr")
	noLift := func(r *settleRig, w registry.PRWork) {
		r.t.Helper()
		if lifts := r.lifts(); len(lifts) != 0 {
			r.t.Fatalf("lifts %+v, want the attention as it was", lifts)
		}
		if evs := r.events(0, "fix.optional_lifted"); len(evs) != 0 {
			r.t.Fatalf("fix.optional_lifted %+v", evs)
		}
	}
	t.Run("every call covered", func(t *testing.T) {
		r := newSettleRig(t)
		w := r.heldByAnEarlierP3([]string{earlierP3Entry})
		over := r.loop(w.ID).Attention
		r.optionalTurn(w, optionalEntry)
		if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
			t.Fatalf("the loop is %s, want it ended with nothing left", got.Phase)
		}
		if lifts := r.lifts(); len(lifts) != 1 || lifts[0].Why != over.Why {
			t.Fatalf("lifts %+v, want one of the attention the loop started over", lifts)
		}
		evs := r.eventsWith("fix.optional_lifted", "left 1 call of the attention as an optional call, which holds nothing before the merge")
		if len(evs) != 1 || strings.Contains(evs[0].Text, "option A") {
			t.Fatalf("fix.optional_lifted %+v, want the lift, never the fixer's words", r.events(0, "fix.optional_lifted"))
		}
		if evs := r.events(0, "fix.decisions_built"); len(evs) != 0 {
			t.Fatalf("fix.decisions_built %+v: no decision was built", evs)
		}
		if l := r.loop(w.ID); len(l.Optional) != 1 || l.Optional[0].Thread != optionalThread {
			t.Fatalf("the optional calls %+v, want the P3's", l.Optional)
		}
	})
	t.Run("a call not covered stays", func(t *testing.T) {
		r := newSettleRig(t)
		w := r.heldByAnEarlierP3([]string{earlierP3Entry, leftDecision}, revAnn)
		if !strings.Contains(r.loop(w.ID).Attention.Why, decideCall) {
			t.Fatalf("the attention %q, want rev-ann's call beside the P3's", r.loop(w.ID).Attention.Why)
		}
		r.optionalTurn(w, optionalEntry)
		noLift(r, w)
	})
	t.Run("another call's id at the P3's place lifts nothing", func(t *testing.T) {
		r := newSettleRig(t)
		w := r.heldByAnEarlierP3([]string{earlierP3Entry, leftDecision}, revAnn)
		r.optionalTurn(w, optionalEntry, "4322458360 P3 app/models/offer.rb:42: option A keeps the cap, option B lifts it")
		noLift(r, w)
		if l := r.loop(w.ID); l.Attention == nil || l.Attention.Cause != causeNeedsYou || len(l.Optional) != 1 || l.Optional[0].Thread != optionalThread {
			t.Fatalf("the loop's end %+v with optional calls %+v, want the entry held as a Needs you entry and the P3's call alone", l.Attention,
				l.Optional)
		}
	})
	t.Run("an optional call covers only magnum's P3 at its place", func(t *testing.T) {
		r := newSettleRig(t)
		w := r.heldByAnEarlierP3([]string{earlierP3Entry, "4302866801 P2 lib/x.rb:7: not fixed. the fixer would not"})
		if !strings.Contains(r.loop(w.ID).Attention.Why, "on lib/x.rb:7: the fixer declined it") {
			t.Fatalf("the attention %q, want the call at lib/x.rb:7 beside the P3's", r.loop(w.ID).Attention.Why)
		}
		r.optionalTurn(w, optionalEntry, "4302866801 P3 app/models/offer.rb:42: option A keeps the cap, option B lifts it")
		noLift(r, w)
	})
	t.Run("no lift without the threads read", func(t *testing.T) {
		r := newSettleRig(t)
		w := r.heldByAnEarlierP3([]string{earlierP3Entry})
		r.threads.mu.Lock()
		r.threads.err = errors.New("HTTP 502")
		r.threads.mu.Unlock()
		r.optionalTurn(w, optionalEntry)
		noLift(r, w)
	})
	t.Run("your decision is no optional call", func(t *testing.T) {
		r := newSettleRig(t)
		w := r.heldByAnEarlierP3([]string{earlierP3Entry})
		r.threads.mu.Lock()
		r.threads.threads[7][0] = youSay(r.threads.threads[7][0], 4302866999, "Take option A.", r.clock.Now())
		r.threads.mu.Unlock()
		r.optionalTurn(w, optionalEntry)
		noLift(r, w)
		if l := r.loop(w.ID); l.Attention == nil || !strings.Contains(l.Attention.Why, "decide magnum's finding on app/models/offer.rb:42: ") {
			t.Fatalf("the loop's end %+v, want your decision back with you", l.Attention)
		}
		if evs := r.eventsWith("fix.decisions", "1 decision goes back to you"); len(evs) != 1 {
			t.Fatalf("fix.decisions %+v", r.events(0, "fix.decisions"))
		}
	})
}
