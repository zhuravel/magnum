package factory

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
)

// failSecondLeasedRead makes the n-th read of magnum's owner row under the
// factory's lease fail (a locked database: the start is tried again), the
// others answer as the fake's rows say.
func (r *settleRig) failLeasedRead(n int) {
	r.t.Helper()
	seen := 0
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	r.fixes.answer = func(ref PRRef, leased bool) (fixwork.FixOwner, bool, error) {
		if leased {
			if seen++; seen == n {
				return fixwork.FixOwner{}, false, errors.New("database is locked")
			}
		}
		o, ok := r.fixes.owners[ref]
		return o, ok, nil
	}
}

// yourReplyAt is rev-ann's thread 4322458360 with your reply 4322458361,
// "Keep it, and fix the drop.", made at at.
func yourReplyAt(started, at time.Time) github.Thread {
	th := thread(4322458360, "lib/sandbox.rb", 185, started, []string{"rev-ann"}, "Should this keep stderr?")
	th.Comments = append(th.Comments, github.ThreadComment{ID: 4322458361, AuthorLogin: "zhuravel", AuthorType: "User",
		AuthorAssociation: "OWNER", Body: "Keep it, and fix the drop.", URL: shopPage + "#discussion_r4322458361", CreatedAt: at})
	return th
}

// A start that does not go out leaves the loop's record as it was before
// it (R-P3-1 of the review of T4a.3a's fix round): the calls an earlier
// loop's held end left you, or magnum's calls the import took for the PR's
// first loop, stay asked through a start refused at the owner row's second
// read (tried again), a queued first fix you stopped before it began, and
// the fix lane switched off during a start; so your reply after such a
// call is still your decision, marked with its link in the file of the
// start that goes out, and no start that did not go out leaves a span (an
// empty one, or one that holds a later word of yours).
func TestAStartThatDidNotGoOutKeepsTheCallsTheLoopBeforeLeft(t *testing.T) {
	at := t0.Add(-3 * time.Hour)
	// held runs a loop to a held end that leaves you the fixer's call in
	// rev-ann's thread, and has you reply there an hour later.
	held := func(r *settleRig) registry.PRWork {
		r.threads.set(7, thread(4322458360, "lib/sandbox.rb", 185, at, []string{"rev-ann"}, "Should this keep stderr?"))
		w, _ := r.unpushedTurn("4322458360 lib/sandbox.rb:185: not fixed. Keep stderr, or drop it?")
		r.fixTick()
		if l := r.loop(w.ID); l.Attention == nil || l.Calls["4322458360"].IsZero() {
			r.t.Fatalf("the held loop %+v records no call to decide", l)
		}
		r.clock.Add(time.Hour)
		r.threads.set(7, yourReplyAt(at, r.clock.Now()))
		r.clock.Add(time.Minute)
		return w
	}
	// imported hands the PR over with magnum's call in rev-ann's thread,
	// made before the flip, and your reply after it, and imports it.
	imported := func(r *settleRig) registry.PRWork {
		called := flipAt.Add(-3 * time.Hour)
		r.threads.set(7, yourReplyAt(called.Add(-time.Hour), flipAt.Add(-time.Hour)))
		r.fixes.mu.Lock()
		r.fixes.imports[shopPR] = FixImport{Calls: map[string]time.Time{"4322458360": called}}
		r.fixes.mu.Unlock()
		r.fixes.handOver(shopPR)
		r.tick() // the import of magnum's records
		w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
		if err != nil {
			r.t.Fatal(err)
		}
		return w
	}
	queue := func(r *settleRig) {
		r.t.Helper()
		if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
			r.t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		// run makes the start that does not go out, then one that does.
		run func(r *settleRig) registry.PRWork
		// spans is how many spans the record holds once the start went
		// out: the earlier loop's, if any, and the started one's.
		spans int
	}{
		{spans: 2, name: "a start refused at the owner row's second read, after a held loop with a call", run: func(r *settleRig) registry.PRWork {
			w := held(r)
			r.failLeasedRead(2)
			queue(r)
			r.fixTick() // the second read, after the claim, fails: in line again
			if evs := r.eventsWith("fix.refused", "database is locked"); len(evs) != 1 {
				r.t.Fatalf("fix.refused %+v, want the start refused once", r.events(0, "fix.refused"))
			}
			r.clock.Add(time.Minute)
			r.fixTick()
			return w
		}},
		{spans: 1, name: "the PR's first loop after the handover, its start refused at the owner row's second read", run: func(r *settleRig) registry.PRWork {
			w := imported(r)
			r.failLeasedRead(2)
			queue(r)
			r.fixTick()
			if evs := r.eventsWith("fix.refused", "database is locked"); len(evs) != 1 {
				r.t.Fatalf("fix.refused %+v, want the start refused once", r.events(0, "fix.refused"))
			}
			r.clock.Add(time.Minute)
			r.fixTick()
			return w
		}},
		{spans: 1, name: "a queued first fix you stopped before it began, then a new start", run: func(r *settleRig) registry.PRWork {
			w := imported(r)
			queue(r)
			if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				r.t.Fatalf("stop %+v", q)
			}
			r.clock.Add(time.Minute)
			queue(r)
			r.fixTick()
			return w
		}},
		{spans: 2, name: "the fix lane switched off during a start, then on again", run: func(r *settleRig) registry.PRWork {
			w := held(r)
			queue(r)
			r.tick() // the start: its loop begins and claims its checkout
			r.cfg.Factory.Fix = config.FactoryFixOff
			r.e.waitBackground()
			r.tick() // the key off: the fix goes back in line
			if got := r.work(w.ID); got.Phase != registry.PRWorkQueued {
				r.t.Fatalf("with the key off the fix is %s, want it in line", got.Phase)
			}
			r.cfg.Factory.Fix = config.FactoryFixOn
			r.clock.Add(time.Minute)
			r.fixTick()
			return w
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w := tc.run(r)
			if got := r.work(w.ID); got.Phase != registry.PRWorkFixing {
				t.Fatalf("the start that goes out left the fix %s", got.Phase)
			}
			x := r.externalOf(w.ID)
			if len(x.Threads) != 1 {
				t.Fatalf("threads %+v", x.Threads)
			}
			if th := x.Threads[0]; !th.Decision || th.Answered || th.DecisionURL != shopPage+"#discussion_r4322458361" {
				t.Fatalf("thread %+v, want your decision marked with its link, for the fixer to build (calls %v)", th, r.loop(w.ID).Calls)
			}
			spans := r.loop(w.ID).Spans
			if len(spans) != tc.spans || slices.ContainsFunc(spans, func(s loopSpan) bool { return !s.Turn }) {
				t.Fatalf("spans %+v, want %d, each of a turn that went out: a start that did not go out leaves none", spans, tc.spans)
			}
			if n := len(spans); !spans[n-1].To.IsZero() || slices.ContainsFunc(spans[:n-1], func(s loopSpan) bool { return s.To.IsZero() }) {
				t.Fatalf("spans %+v, want the start that went out at work in the last alone", spans)
			}
		})
	}
}
