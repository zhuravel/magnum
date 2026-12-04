package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/textx"
)

// inReview runs the ticks that settle the pushed turn on PR work w and
// move its loop to reviewing, magnum having taken its request; it returns
// the re-review's FixRef.
func (r *settleRig) inReview(w registry.PRWork) fixwork.FixRef {
	r.t.Helper()
	r.fixTick()
	cur := r.work(w.ID)
	ref := fixwork.FixRef{Work: w.ID, Cycle: cur.Cycle, Head: headB}
	r.fixes.mu.Lock()
	if rr := r.fixes.rereviews[ref]; rr != nil {
		rr.state = store.RequestDone
	}
	r.fixes.mu.Unlock()
	r.fixTick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkReviewing {
		r.t.Fatalf("the loop is %s, want reviewing", got)
	}
	return ref
}

// magnumReviews makes magnum's last review of the PR the one at head with
// counts its new findings (an approval with none).
func (r *settleRig) magnumReviews(head string, counts [4]int) {
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	fp := r.fixes.prs[shopPR]
	fp.Head, fp.HasReview = head, true
	event := "REQUEST_CHANGES"
	if counts == [4]int{} {
		event = "APPROVE"
	}
	fp.Review = store.ReviewSummary{RunID: "r-rereview-" + head[:4], SHA: head, URL: fp.URL + "#pullrequestreview-2", Counts: counts,
		Event: event, At: r.clock.Now()}
	r.fixes.prs[shopPR] = fp
}

// The loop reads its re-review's end only from magnum's fix.factory_round
// that names its FixRef, after a restart too (the reviewer's P1 on T4a.2):
// posted with nothing found ends it as done; stopped ends it saying who
// stopped it; error ends it as failed; and a request magnum answers as
// unknown (an older build) ends the cycle with why, starting nothing.
func TestTheLoopReadsItsReReviewsEndByFixRefAcrossARestart(t *testing.T) {
	for _, tc := range []struct {
		name, kind, words string
		phase             string
		end               func(r *settleRig, ref fixwork.FixRef)
	}{
		{"posted", "fix.done", "the fix loop ends clean after 1 fix cycle", registry.PRWorkIdle, func(r *settleRig, ref fixwork.FixRef) {
			r.magnumReviews(headB, [4]int{})
			r.fixes.endReReview(ref, "posted", "")
		}},
		{"stopped", "fix.ended", "was stopped (magnum abort)", registry.PRWorkIdle, func(r *settleRig, ref fixwork.FixRef) {
			r.fixes.endReReview(ref, "stopped", "magnum abort")
		}},
		{"error", "fix.failed", "the re-review did not post (error)", registry.PRWorkHeld, func(r *settleRig, ref fixwork.FixRef) {
			r.fixes.endReReview(ref, "error", "")
		}},
		{"unknown", "fix.failed", "runs a build older than the factory's", registry.PRWorkHeld, func(r *settleRig, ref fixwork.FixRef) {
			r.fixes.mu.Lock()
			r.fixes.rereviews[ref].state, r.fixes.rereviews[ref].answer = store.RequestFailed,
				"request 100 (review): this daemon predates \"fix_ref\": restart it (`magnum daemon-restart`), then retry"
			r.fixes.mu.Unlock()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w, _ := r.pushedTurn()
			ref := r.inReview(w)
			r.restart()
			r.fixTick()
			if got := r.work(w.ID).Phase; got != registry.PRWorkReviewing {
				t.Fatalf("with no end the loop is %s, want still reviewing", got)
			}
			other := ref
			other.Cycle = 9 // another fix's round: not this loop's end
			r.fixes.endReReview(other, "posted", "")
			r.fixTick()
			if got := r.work(w.ID).Phase; got != registry.PRWorkReviewing {
				t.Fatalf("another FixRef's end moved the loop to %s", got)
			}
			tc.end(r, ref)
			r.restart()
			r.fixTick()
			if evs := r.eventsWith(tc.kind, tc.words); len(evs) != 1 {
				t.Fatalf("%s %+v, want one saying %q", tc.kind, r.events(0, tc.kind), tc.words)
			}
			if got := r.work(w.ID).Phase; got != tc.phase {
				t.Fatalf("the loop is %s, want %s", got, tc.phase)
			}
			if n := len(r.rt.fixerStarts()); n != 1 {
				t.Fatalf("%d fixers started, want no new one", n)
			}
		})
	}
}

// A clean re-review of the fixer's push ends the loop as done (the port of
// the engine's test of this name): fix.done naming its one cycle, the loop
// idle, one fixer turn, nothing raised on magnum's row.
func TestACleanReReviewEndsTheLoop(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.pushedTurn()
	ref := r.inReview(w)
	r.magnumReviews(headB, [4]int{})
	r.fixes.endReReview(ref, "posted", "")
	r.fixTick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
		t.Fatalf("after a clean re-review the loop is %s, want idle", got)
	}
	if evs := r.eventsWith("fix.done", "clean after 1 fix cycle"); len(evs) != 1 {
		t.Fatalf("fix.done %+v", r.events(0, "fix.done"))
	}
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer turns, want 1", n)
	}
	if a := r.reqs.attentions(t); len(a) != 0 {
		t.Fatalf("a clean end raised %+v", a)
	}
}

// A re-review that requests changes with no new findings is not clean (the
// port of the engine's test of this name): the earlier findings it keeps
// open remain. Below the cap the next cycle runs, on that review; at the
// cap the loop ends as capped, saying the earlier findings are still open.
// A re-review whose body says the PR's description is untrue
// (`Description: ✗`) is the next cycle's work too, with no finding.
func TestAChangesRequestedReReviewWithNoNewFindingsIsNotClean(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cap        int
		describes  bool
		wantTurns  int
		wantCapped string
	}{
		{name: "below the cap", cap: 3, wantTurns: 2},
		{name: "at the cap", cap: 1, wantTurns: 1, wantCapped: "1 fix cycle, 1 earlier finding still open: "},
		{name: "a description line below the cap", cap: 3, describes: true, wantTurns: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w, _ := r.pushedTurn()
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cap", tc.cap) }); err != nil {
				t.Fatal(err)
			}
			ref := r.inReview(w)
			r.fixes.mu.Lock()
			fp := r.fixes.prs[shopPR]
			fp.Head, fp.HasReview = headB, true
			fp.Review = store.ReviewSummary{RunID: "r-rereview", SHA: headB, URL: fp.URL + "#pullrequestreview-2", Event: "REQUEST_CHANGES",
				At: r.clock.Now(), Open: 1, OpenCounts: &[4]int{0, 0, 1, 0}}
			if tc.describes {
				fp.Review.Event, fp.Review.Open, fp.Review.OpenCounts = "COMMENT", 0, nil
			}
			r.fixes.prs[shopPR] = fp
			r.fixes.mu.Unlock()
			if tc.describes {
				dir := r.layout.ReviewDir("example", "shop", 7, headB)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, agents.PostReviewFile), []byte(`{"body":"Description: ✗ the PR says it adds a test"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r.fixes.endReReview(ref, "posted", "")
			r.fixTick()
			if evs := r.events(0, "fix.done"); len(evs) != 0 {
				t.Fatalf("the loop ended as clean: %+v", evs)
			}
			if n := len(r.rt.fixerTurns()); n != tc.wantTurns {
				t.Fatalf("%d fixer turns, want %d", n, tc.wantTurns)
			}
			if tc.wantCapped == "" {
				if cur, _ := r.turnOf(w.ID); cur.Cycle != 2 {
					t.Fatalf("the next cycle runs cycle %d", cur.Cycle)
				}
				return
			}
			if evs := r.eventsWith("fix.capped", tc.wantCapped); len(evs) != 1 {
				t.Fatalf("fix.capped %+v, want %q", r.events(0, "fix.capped"), tc.wantCapped)
			}
		})
	}
}

// The loop's end reads the calls it asks against magnum's own threads as
// the re-review's threads file shows them, when the round wrote it after
// the fixer's report (the port of the engine's test of this name; this
// build reads no GitHub thread): a thread resolved asks nothing, and a
// clean re-review then ends the loop as done; a file older than the report
// keeps the call; a rebuttal after the answer keeps it; the judge's
// acknowledgement of the answer leaves only the resolution to ask for.
func TestTheLoopsEndAsksNoReplyForAFixedFindingTheReReviewShowsAnswered(t *testing.T) {
	const entry = "2101 P1 app/models/offer.rb:42: fixed in bbbbbbb. The reply failed."
	answered := func(resolved bool) []agents.ReviewThread {
		return []agents.ReviewThread{{ID: "PRRT_1", CommentID: 2101, Location: "app/models/offer.rb:42", Resolved: resolved,
			Replies: []agents.ThreadReply{{ID: 2200, Author: "zhuravel", Class: pipeline.ReplyFixed, Body: "Fixed in bbbbbbb: the owner is checked."}}}}
	}
	for _, tc := range []struct {
		name    string
		threads []agents.ReviewThread
		mtime   time.Duration // the threads file's, from now
		replies []postreview.Reply
		call    string // what the loop's end asks ("" for nothing)
	}{
		{name: "the re-review shows the thread resolved", threads: answered(true), mtime: time.Hour},
		{name: "a threads file older than the report", threads: answered(true), mtime: -time.Hour, call: "reply fixed in bbbbbbb in magnum's thread"},
		{name: "a rebuttal after the answer", threads: answered(false), mtime: time.Hour, call: "reply fixed in bbbbbbb in magnum's thread",
			replies: []postreview.Reply{{CommentID: 2101, Kind: postreview.ReplyRebuttal, Body: "The owner is still nil on the import path."}}},
		{name: "an acknowledgement after the answer", threads: answered(false), mtime: time.Hour, call: "resolve magnum's thread, already answered",
			replies: []postreview.Reply{{CommentID: 2101, Kind: postreview.ReplyAck, Body: "Confirmed: the owner is checked now."}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w, _ := r.pushedTurn(entry)
			ref := r.inReview(w)
			r.magnumReviews(headB, [4]int{})
			dir := r.layout.ReviewDir("example", "shop", 7, headB)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			b, err := json.Marshal(tc.threads)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, pipeline.ThreadsFile)
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, time.Now().Add(tc.mtime), time.Now().Add(tc.mtime)); err != nil {
				t.Fatal(err)
			}
			if tc.replies != nil {
				rb, err := json.Marshal(postreview.RepliesFile{Replies: tc.replies})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, agents.PostRepliesFile), rb, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r.fixes.endReReview(ref, "posted", "")
			r.fixTick()
			a := r.reqs.attentions(t)
			if tc.call == "" {
				if len(a) != 0 || r.work(w.ID).Phase != registry.PRWorkIdle {
					t.Fatalf("attention requests %+v, phase %s; want none and the loop done", a, r.work(w.ID).Phase)
				}
				if evs := r.eventsWith("fix.done", "clean after 1 fix cycle"); len(evs) != 1 {
					t.Fatalf("fix.done %+v", r.events(0, "fix.done"))
				}
				return
			}
			if len(a) != 1 || !strings.Contains(a[0].Why, tc.call) || !strings.Contains(a[0].Why, "#discussion_r2101") {
				t.Fatalf("attention requests %+v, want the call %q", a, tc.call)
			}
		})
	}
}

// A re-review magnum never ends needs you after [pipeline]
// magnum_late_after of its request, with the factory's alert and the PR's
// attention raised, and the re-review is taken back (an abort with the
// loop's FixRef: the review of T4a.2, its P3-3), so a forced round that
// runs after all is no loop's to read; 0 waits for good.
func TestAReReviewThatNeverComesNeedsYouAfterMagnumLateAfter(t *testing.T) {
	r := newSettleRig(t)
	r.cfg.Pipeline.MagnumLateAfter = config.Duration{Duration: 2 * time.Hour}
	w, _ := r.pushedTurn()
	ref := r.inReview(w)
	r.clock.Add(90 * time.Minute)
	r.fixTick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkReviewing {
		t.Fatalf("within magnum_late_after the loop is %s, want reviewing", got)
	}
	if aborts := r.reqs.ofKind(engine.ReqAbort); len(aborts) != 0 {
		t.Fatalf("abort requests %+v within magnum_late_after", aborts)
	}
	r.clock.Add(45 * time.Minute)
	r.fixTick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
		t.Fatalf("past magnum_late_after the loop is %s, want held for you", got)
	}
	aborts := r.reqs.ofKind(engine.ReqAbort)
	if len(aborts) != 1 {
		t.Fatalf("abort requests %+v, want the late re-review taken back once", r.reqs.reqs)
	}
	var p engine.TargetPayload
	if err := json.Unmarshal([]byte(aborts[0].payload), &p); err != nil {
		t.Fatal(err)
	}
	if p.Repo != "example/shop" || p.Number != 7 || p.FixRef == nil || *p.FixRef != ref {
		t.Fatalf("the abort %+v, want example/shop#7 with FixRef %+v", p, ref)
	}
	if evs := r.eventsWith("fix.failed", "did not come within 2 hours"); len(evs) != 1 {
		t.Fatalf("fix.failed %+v", r.events(0, "fix.failed"))
	}
	if a := r.reqs.attentions(t); len(a) != 1 || !a[0].Raise || !strings.Contains(a[0].Why, "magnum_late_after") {
		t.Fatalf("attention requests %+v", a)
	}
	if evs := r.eventsWith("alert", "needs you"); len(evs) != 1 {
		t.Fatalf("alerts %+v", r.events(0, "alert"))
	}

	r = newSettleRig(t)
	r.cfg.Pipeline.MagnumLateAfter = config.Duration{}
	w, _ = r.pushedTurn()
	r.inReview(w)
	r.clock.Add(48 * time.Hour)
	r.fixTick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkReviewing {
		t.Fatalf("with magnum_late_after 0 the loop is %s, want still reviewing", got)
	}
}

// A loop cycles on its re-review's findings up to its cap (fix_cycles: the
// PR's [[watch]]'s, else [pipeline]'s; never autofix_max_loops, the look's
// daily cap of loop starts, the reviewer's P2-1 on T4a.2): each posted
// re-review with findings queues the next cycle, at the re-review's head,
// which starts its fixer on magnum's last review; at the cap the loop ends
// as capped, saying what is left.
func TestALoopCyclesOnTheReReviewsFindingsUpToItsCap(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pipeline  int
		watch     *int
		wantTurns int
	}{
		{"[pipeline] fix_cycles", 3, nil, 3},
		{"the watch's fix_cycles over [pipeline]'s", 3, new(2), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.cfg.Pipeline.FixCycles = tc.pipeline
			r.cfg.Watches[len(r.cfg.Watches)-1].FixCycles = tc.watch
			r.fixes.handOver(shopPR)
			w, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
				u.Set("flipped_at", flipAt)
				u.Set("imported_at", flipAt)
			}); err != nil {
				t.Fatal(err)
			}
			if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				t.Fatalf("fix: %s %q", q.State, q.Result)
			}
			heads := []string{headB, strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)}
			for cycle := 1; cycle <= tc.wantTurns; cycle++ {
				r.fixTick()
				cur, run := r.turnOf(w.ID)
				if cur.Cycle != cycle {
					t.Fatalf("turn %d runs cycle %d", cycle, cur.Cycle)
				}
				push := heads[cycle-1]
				r.mu.Lock()
				r.head = push
				r.mu.Unlock()
				r.report(run, []string{push[:7]})
				r.setPRHead(push, nil)
				r.rt.endFixer(run, store.RunEnded, "", false)
				r.fixTick()
				ref := fixwork.FixRef{Work: w.ID, Cycle: cycle, Head: push}
				r.magnumReviews(push, [4]int{0, 1, 0, 0})
				r.fixes.endReReview(ref, "posted", "")
				r.clock.Add(r.e.fixAnswerWait())
				r.fixTick()
				r.fixTick()
			}
			turns := r.rt.fixerTurns()
			if n := len(turns); n != tc.wantTurns {
				t.Fatalf("%d fixer turns, want %d", n, tc.wantTurns)
			}
			if n := len(r.rt.fixerStarts()); n != 1 {
				t.Fatalf("%d fresh fixer starts, want the loop's one fixer across its cycles", n)
			}
			if last := turns[len(turns)-1]; last.Cycle != tc.wantTurns || !strings.Contains(last.Input.ReviewURL, "#pullrequestreview-2") {
				t.Fatalf("the last turn %+v, want cycle %d fixing magnum's re-review", last, tc.wantTurns)
			}
			if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || got.Cap != tc.wantTurns {
				t.Fatalf("at the cap the loop is %s, cap %d", got.Phase, got.Cap)
			}
			if evs := r.eventsWith("fix.capped", textx.Count(tc.wantTurns, "fix cycle", "fix cycles")+", 1 finding left"); len(evs) != 1 {
				t.Fatalf("fix.capped %+v", r.events(0, "fix.capped"))
			}
		})
	}
}

// The calls a fixer left you come back at every end of its loop (the
// engine's Carried; after the newest DECISIONS entry, the cap's words
// before them): a cycle that pushed with a call carries it on through the
// next cycle, and the loop's end asks it, by its thread, at a clean
// re-review, at the cap, at a failed run and at a next cycle that could not
// start.
func TestTheFactorysFixerCarriesTheCallsBackAtEveryEnd(t *testing.T) {
	call := "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change"
	for _, tc := range []struct {
		name, kind string
		then       func(r *settleRig, w registry.PRWork)
	}{
		{"a clean re-review", "fix.needs_you", func(r *settleRig, w registry.PRWork) {
			r.magnumReviews(strings.Repeat("c", 40), [4]int{})
			r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 2, Head: strings.Repeat("c", 40)}, "posted", "")
			r.clock.Add(r.e.fixAnswerWait())
			r.fixTick()
			r.fixTick()
		}},
		{"the cap", "fix.capped", func(r *settleRig, w registry.PRWork) {
			r.magnumReviews(strings.Repeat("c", 40), [4]int{0, 0, 1, 0})
			r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 2, Head: strings.Repeat("c", 40)}, "posted", "")
			r.clock.Add(r.e.fixAnswerWait())
			r.fixTick()
			r.fixTick()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w, _ := r.pushedTurn(call)
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cap", 2) }); err != nil {
				t.Fatal(err)
			}
			r.inReview(w)
			r.magnumReviews(headB, [4]int{0, 1, 0, 0})
			r.magnumThreads(headB, 3101)
			r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}, "posted", "")
			r.fixTick()
			if l := r.loop(w.ID); len(l.Carried) != 1 || len(l.NeedsYou) != 0 {
				t.Fatalf("the next cycle's loop record %+v, want the call carried", l)
			}
			r.fixTick()
			_, run := r.turnOf(w.ID)
			r.mu.Lock()
			r.head = strings.Repeat("c", 40)
			r.mu.Unlock()
			r.report(run, []string{"ccccccc"})
			r.setPRHead(strings.Repeat("c", 40), nil)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			tc.then(r, w)
			a := r.reqs.attentions(t)
			if len(a) != 1 || !strings.Contains(a[0].Why, "#discussion_r2101") {
				t.Fatalf("attention requests %+v, want the carried call asked", a)
			}
			evs := r.eventsWith(tc.kind, "#discussion_r2101")
			if len(evs) == 0 || strings.Contains(evs[len(evs)-1].Text, "runs first") {
				t.Fatalf("%s %+v, want the loop's end naming the carried call", tc.kind, r.events(0, tc.kind))
			}
			if tc.kind == "fix.capped" && !strings.HasPrefix(a[0].Why, "2 fix cycles") {
				t.Fatalf("the cap's why %q, want its words before the calls", a[0].Why)
			}
		})
	}
	for _, tc := range []struct {
		name, cause string
		then        func(r *settleRig, w registry.PRWork, run string)
	}{
		{"a failed run", causeFailed, func(r *settleRig, _ registry.PRWork, run string) {
			r.rt.endFixer(run, store.RunFailed, "the prompt was rejected", false)
			r.fixTick()
		}},
		{"a turn that pushed nothing", causeNeedsYou, func(r *settleRig, _ registry.PRWork, run string) {
			r.report(run, nil)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w, _ := r.pushedTurn(call)
			r.inReview(w)
			r.magnumReviews(headB, [4]int{0, 1, 0, 0})
			r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}, "posted", "")
			r.fixTick()
			r.fixTick()
			_, run := r.turnOf(w.ID)
			tc.then(r, w, run)
			if a := r.reqs.attentions(t); len(a) != 1 || !strings.Contains(a[0].Why, "#discussion_r2101") || a[0].Cause != tc.cause {
				t.Fatalf("attention requests %+v, want the end (%s) with the carried call", a, tc.cause)
			}
		})
	}
	r := newSettleRig(t)
	w, _ := r.pushedTurn(call)
	r.inReview(w)
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}, "posted", "")
	r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"}) // the next cycle waits in line
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Cycle != 2 {
		t.Fatalf("the next cycle is %s at cycle %d, want queued at 2", got.Phase, got.Cycle)
	}
	if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("fix --off: %s %q", q.State, q.Result)
	}
	r.rt.setPaused("claude", nil)
	r.fixTick()
	if a := r.reqs.attentions(t); len(a) != 1 || !strings.Contains(a[0].Why, "before cycle 2") || !strings.Contains(a[0].Why, "#discussion_r2101") {
		t.Fatalf("a next cycle that could not start: attention requests %+v, want the carried call asked", a)
	}
}

// A factory loop keeps its Waits (the keys of the items its fixer leaves
// alone, which T4a.3's external file marks) and its carried calls in the
// PR work's record across its cycles and a restart (the reviewer's P2-2 on
// T4a.2).
func TestAFactoryLoopKeepsItsWaitsAndCarriedCallsAcrossCyclesAndARestart(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.pushedTurn("2101 P1 app/models/offer.rb:42: not fixed. contested")
	l := r.loop(w.ID)
	l.Waits = []string{"call:4100", "thread:9001"}
	if err := r.e.writeLoop(r.work(w.ID), l); err != nil {
		t.Fatal(err)
	}
	r.inReview(w)
	r.restart()
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}, "posted", "")
	r.fixTick()
	r.restart()
	r.fixTick()
	got := r.loop(w.ID)
	if len(got.Waits) != 2 || got.Waits[0] != "call:4100" || got.Waits[1] != "thread:9001" {
		t.Fatalf("the loop's waits after a cycle and two restarts %v", got.Waits)
	}
	if len(got.Carried) != 1 || len(got.Carried[0].NeedsYou) != 1 || !strings.HasPrefix(got.Carried[0].NeedsYou[0], "2101 ") {
		t.Fatalf("the loop's carried calls %+v", got.Carried)
	}
	if cur, _ := r.turnOf(w.ID); cur.Cycle != 2 {
		t.Fatalf("the loop runs cycle %d, want 2", cur.Cycle)
	}
}

// Stopping a loop whose re-review magnum's requests table holds takes the
// re-review back (the reviewer's P3-3 on T4a.2, and the review of T4a.2,
// its P3-3): an abort request with the loop's FixRef, which stops only a
// round of that fix or takes back its re-review still in line, both while
// the loop waits in reviewing and while it is still in fixing, in the wait
// for magnum's daemon to answer its request; the round's stopped end that
// follows is no end of the loop's.
func TestStoppingALoopInReviewTakesBackItsReReview(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase string
		to    func(r *settleRig, w registry.PRWork) fixwork.FixRef
	}{
		{"in reviewing", registry.PRWorkReviewing, func(r *settleRig, w registry.PRWork) fixwork.FixRef { return r.inReview(w) }},
		{"in the wait for magnum's answer", registry.PRWorkFixing, func(r *settleRig, w registry.PRWork) fixwork.FixRef {
			r.fixTick() // the request written, magnum's daemon yet to answer it
			if l := r.loop(w.ID); l.ReReview == nil || l.ReReview.Request == 0 {
				r.t.Fatalf("the loop's re-review %+v, want its request written", l.ReReview)
			}
			return fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w, _ := r.pushedTurn()
			ref := tc.to(r, w)
			if got := r.work(w.ID).Phase; got != tc.phase {
				t.Fatalf("the loop is %s, want %s", got, tc.phase)
			}
			if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone ||
				!strings.Contains(q.Result, "take back its re-review") {
				t.Fatalf("fix stop: %s %q", q.State, q.Result)
			}
			aborts := r.reqs.ofKind(engine.ReqAbort)
			if len(aborts) != 1 {
				t.Fatalf("abort requests %+v, want one", r.reqs.reqs)
			}
			var p engine.TargetPayload
			if err := json.Unmarshal([]byte(aborts[0].payload), &p); err != nil {
				t.Fatal(err)
			}
			if p.Repo != "example/shop" || p.Number != 7 || p.FixRef == nil || *p.FixRef != ref {
				t.Fatalf("the abort %+v, want example/shop#7 with FixRef %+v", p, ref)
			}
			r.fixes.endReReview(ref, "stopped", "the factory's abort")
			r.fixTick()
			if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
				t.Fatalf("the stopped loop is %s, want idle", got)
			}
			if evs := r.events(0, "fix.ended"); len(evs) != 0 {
				t.Fatalf("the stopped round's end ended the loop again: %+v", evs)
			}
		})
	}
}

// The fix lane reads its re-review from magnum's registry itself
// (magnumRegistry.FixReReview over the registry's file, read only; the
// review of T4a.2, its P2-2), as the hand-off's contract rests on it: by the
// request's id, its state and magnum's answer (pending, done, failed with
// its answer) and an id the table no longer holds (gone); with request 0
// (a restart cut the id from the loop's record), the review request whose
// payload names this FixRef, never another cycle's, and none created
// before since minus fixReReviewSlack; and the round's end only from the
// fix.factory_round event of this PR that names this FixRef (its outcome,
// round, target, review URL and who stopped it), never an earlier cycle's
// or another PR's.
func TestTheFixLaneReadsItsReReviewFromMagnumsRegistry(t *testing.T) {
	l, st := magnumLayout(t)
	clock := storetest.NewClock(t0)
	st.Clock = clock.Now
	ctx := t.Context()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_shop", Owner: "example", Name: "shop", DefaultBranch: "master", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	m := NewMagnum(l, config.Defaults()).(MagnumFixes)
	since := t0
	fix := fixwork.FixRef{Work: 3, Cycle: 2, Head: headB}
	ask := func(at time.Time, ref *fixwork.FixRef) int64 {
		t.Helper()
		clock.Set(at)
		id, err := st.EnqueueRequest(ctx, engine.ReqReview, engine.ReviewPayload{PRTarget: engine.PRTarget{Repo: "example/shop", Number: 7}, FixRef: ref})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	read := func(ref fixwork.FixRef, request int64) FixReReview {
		t.Helper()
		got, err := m.FixReReview(ctx, shopPR, ref, request, since)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	t.Run("by id", func(t *testing.T) {
		byID := fixwork.FixRef{Work: 3, Cycle: 7, Head: headA} // a FixRef of its own: the read by id reads no payload
		pending, done, failed := ask(t0, &byID), ask(t0, &byID), ask(t0, &byID)
		answer := "request 103 (review): this daemon predates \"fix_ref\": restart it (`magnum daemon-restart`), then retry"
		if err := st.CompleteRequest(ctx, done, store.RequestDone, "queued a forced re-review of example/shop#7"); err != nil {
			t.Fatal(err)
		}
		if err := st.CompleteRequest(ctx, failed, store.RequestFailed, answer); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name, state, answer string
			id                  int64
			gone                bool
		}{
			{"pending", store.RequestPending, "", pending, false},
			{"done", store.RequestDone, "queued a forced re-review of example/shop#7", done, false},
			{"failed with its answer", store.RequestFailed, answer, failed, false},
			{"gone", "", "", 9999, true},
		} {
			if got := read(byID, tc.id); got.Request != tc.id || got.Gone != tc.gone || got.State != tc.state || got.Answer != tc.answer {
				t.Errorf("%s: %+v, want request %d, gone %v, state %q, answer %q", tc.name, got, tc.id, tc.gone, tc.state, tc.answer)
			}
		}
	})

	t.Run("by FixRef with request 0", func(t *testing.T) {
		older := fixwork.FixRef{Work: 3, Cycle: 5, Head: headA}
		ask(since.Add(-2*fixReReviewSlack), &older) // before since minus the slack
		own := ask(since.Add(-fixReReviewSlack/2), &fix)
		earlier := fixwork.FixRef{Work: 3, Cycle: 1, Head: headB}
		ask(since.Add(time.Minute), &earlier) // another cycle's, asked after this one's
		ask(since.Add(2*time.Minute), nil)    // a plain review, naming no fix
		if got := read(fix, 0); got.Request != own || got.State != store.RequestPending || got.Gone {
			t.Errorf("this FixRef's request: %+v, want request %d, pending", got, own)
		}
		if got := read(fixwork.FixRef{Work: 3, Cycle: 3, Head: headB}, 0); got.Request != 0 {
			t.Errorf("a cycle with no request of its own found request %d, another cycle's", got.Request)
		}
		if got := read(older, 0); got.Request != 0 {
			t.Errorf("a request older than since minus the slack was found: %+v", got)
		}
	})

	t.Run("the round's end", func(t *testing.T) {
		if got := read(fix, 0); got.End != nil {
			t.Fatalf("an end with no fix.factory_round: %+v", got.End)
		}
		end := func(at time.Time, number int, ref fixwork.FixRef, data map[string]any) {
			t.Helper()
			data["fix_ref"] = ref
			b, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			subject := engine.PRSubject(repo, number)
			if _, err := st.AppendEvent(ctx, store.Event{At: at, Subject: &subject, Kind: "fix.factory_round", Message: "the round ended",
				Data: b}); err != nil {
				t.Fatal(err)
			}
		}
		end(since.Add(time.Minute), 7, fixwork.FixRef{Work: 3, Cycle: 1, Head: headB}, map[string]any{"round": 2, "outcome": "posted",
			"target_sha": headA}) // an earlier cycle's end, first
		end(since.Add(2*time.Minute), 8, fix, map[string]any{"round": 3, "outcome": "error", "target_sha": headA}) // another PR's, same FixRef
		at := since.Add(3 * time.Minute)
		end(at, 7, fix, map[string]any{"round": 4, "outcome": "stopped", "target_sha": headB,
			"review_url": "https://github.com/example/shop/pull/7#pullrequestreview-9", "by": "magnum abort"})
		got := read(fix, 0)
		want := FixRoundEnd{Outcome: "stopped", Round: 4, TargetSHA: headB, ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-9",
			By: "magnum abort", At: at}
		if got.End == nil || *got.End != want {
			t.Fatalf("the round's end %+v, want %+v", got.End, want)
		}
	})
}

// The fix lane reads magnum's answer to its other requests (an attention's
// raise) from magnum's registry itself (magnumRegistry.MagnumAnswer over
// the registry's file, read only), by the request's id: its state and
// magnum's words (pending, done, failed with its answer), and an id the
// table no longer holds, or no registry, as gone.
func TestTheFixLaneReadsMagnumsAnswerFromItsRegistry(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	m := NewMagnum(l, config.Defaults()).(MagnumFixes)
	raise := fixwork.AttentionPayload{Repo: "example/shop", Number: 7, Raise: true, Cause: causeNeedsYou, Why: "1 call"}
	var ids [3]int64
	for i := range ids {
		id, err := st.EnqueueRequest(ctx, fixwork.ReqFixAttention, raise)
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = id
	}
	const refused = "example/shop#7 needs you for an attention of magnum's own: nothing changed"
	if err := st.CompleteRequest(ctx, ids[1], store.RequestDone, "example/shop#7 needs you: fix: 1 call"); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteRequest(ctx, ids[2], store.RequestFailed, refused); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		id   int64
		want MagnumAnswer
	}{
		{"pending", ids[0], MagnumAnswer{State: store.RequestPending}},
		{"done", ids[1], MagnumAnswer{State: store.RequestDone, Answer: "example/shop#7 needs you: fix: 1 call"}},
		{"refused", ids[2], MagnumAnswer{State: store.RequestFailed, Answer: refused}},
		{"gone", 9999, MagnumAnswer{Gone: true}},
	} {
		if got, err := m.MagnumAnswer(ctx, tc.id); err != nil || got != tc.want {
			t.Errorf("%s: %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
	none := NewMagnum(paths.Layout{Home: t.TempDir()}, config.Defaults()).(MagnumFixes)
	if got, err := none.MagnumAnswer(ctx, ids[0]); err != nil || !got.Gone {
		t.Errorf("no registry: %+v, %v; want gone", got, err)
	}
}

// A call a cycle's settle took is dated at that settle (CallsAt), not at
// the loop's end that asks it, when the loop carries it on through later
// cycles (the port of the engine's test of this name): your reply during
// the push's re-review comes after the call, so the next loop's file
// marks it your decision, under a fixer App, which never posts as you
// (the review of T4a.3a, its P3-7).
func TestACarriedCallIsDatedAtTheRunThatMadeIt(t *testing.T) {
	r := newSettleRig(t)
	settled := r.clock.Now() // cycle 1's settle, at the fixer's push
	w := r.replyDuringTheReReview()
	if at := r.loop(w.ID).Calls["4322458360"]; !at.Equal(settled) {
		t.Fatalf("the call is dated %v, want cycle 1's settle at %v", at, settled)
	}
	r.nextLoopMarksYourDecision(w)
}

// carriedToCycle2 runs a loop on shopPR whose cycle 1 pushes headB leaving
// you the call entry, and whose re-review's P1 runs cycle 2, which carries
// the call (before, when set, runs while magnum re-reviews); it returns the
// work and cycle 2's run.
func (r *settleRig) carriedToCycle2(entry string, before func()) (registry.PRWork, string) {
	r.t.Helper()
	w, _ := r.pushedTurn(entry)
	ref := r.inReview(w)
	if before != nil {
		before()
	}
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(ref, "posted", "")
	r.fixTick()
	r.fixTick()
	if got := r.work(w.ID); got.Cycle != 2 || got.Phase != registry.PRWorkFixing {
		r.t.Fatalf("after the re-review the loop is %s at cycle %d, want cycle 2 at work", got.Phase, got.Cycle)
	}
	if l := r.loop(w.ID); len(l.Carried) != 1 {
		r.t.Fatalf("cycle 2's loop record %+v, want the call carried", l)
	}
	_, run := r.turnOf(w.ID)
	return w, run
}

// A call carried from an earlier cycle in another reviewer's thread goes
// once a later cycle's external file handed its fixer that item open and
// the fixer left no entry on it (the factory's half of the engine's test of
// this name: fixwork.CarriedLeft with the file's HeldOpen, which the
// settle reads beside the turn's report); an item the later file lists
// answered (your reply meanwhile) was not handed again, and the call is
// carried on to the loop's end (the review of T4a.3a, its P3-8).
func TestACarriedCallGoesOnceALaterCycleTookItOn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replied bool
	}{{name: "handed open"}, {name: "answered meanwhile", replied: true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			root := thread(4322458360, "lib/sandbox.rb", 185, t0.Add(-time.Hour), []string{"rev-ann"}, "Should this keep stderr?")
			r.threads.set(7, root)
			w, run := r.carriedToCycle2("4322458360 lib/sandbox.rb:185: not fixed. Keep stderr, or drop it?", func() {
				if tc.replied {
					r.threads.set(7, youSay(root, 4322458361, "Keep it.", r.clock.Now()))
				}
			})
			x := r.externalOf(w.ID)
			if len(x.Threads) != 1 || x.Threads[0].Answered != tc.replied {
				t.Fatalf("cycle 2's file %+v, want the thread answered %v", x.Threads, tc.replied)
			}
			r.report(run, nil) // the fixer leaves no entry on it
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			l := r.loop(w.ID)
			if !tc.replied {
				if len(l.Carried) != 0 || len(l.Calls) != 0 || len(r.reqs.attentions(t)) != 0 || r.work(w.ID).Phase != registry.PRWorkIdle {
					t.Fatalf("the loop's end carries %+v, calls %v, attentions %+v, phase %s: want nothing of the call cycle 2 took on",
						l.Carried, l.Calls, r.reqs.attentions(t), r.work(w.ID).Phase)
				}
				return
			}
			if len(l.Carried) != 1 || l.Calls["4322458360"].IsZero() || r.work(w.ID).Phase != registry.PRWorkHeld {
				t.Fatalf("the loop's end carries %+v, calls %v, phase %s: want the call carried to you", l.Carried, l.Calls, r.work(w.ID).Phase)
			}
		})
	}
}

// A call's details ride with it through the factory's loop (the review of
// 05fdddab, P3-7): the settle keeps the details its fixer wrote of the
// calls it left you (fixLoop.Details), and the next cycle carries them
// with the call (FixCarry.Details), whose card then draws them.
func TestTheFactorysLoopCarriesACallsDetailsToItsNextCycle(t *testing.T) {
	r := newSettleRig(t)
	entry := "2101 P1 app/models/offer.rb:42: not fixed. The author's call: (a) keep the offer's rate, or (b) round it half up?"
	block := []string{"question: Should the offer keep its rate, or round it half up?", "person: Alice | a merchant",
		"option 1: Keep the offer's rate", "Alice: Her offer charges what it says.", "effect: Nothing changes.", "size: S", "specs: 0",
		"option 2: Round it half up", "Alice: Her offer rounds to the cent.", "effect: Amounts round half up.", "size: M", "specs: 1",
		"file: app/models/offer.rb:42", "why you: It changes what merchants charge."}
	w, _ := r.pushedTurn(entry + "\n## Call details\n```call 2101\n" + strings.Join(block, "\n") + "\n```")
	ref := r.inReview(w)
	if d := r.loop(w.ID).Details["2101"]; len(d.Options) != 2 || d.Options[1].Title != "Round it half up" {
		t.Fatalf("the settled loop's details %+v, want the call's", r.loop(w.ID).Details)
	}
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(ref, "posted", "")
	r.fixTick()
	r.fixTick()
	l := r.loop(w.ID)
	if got := r.work(w.ID); got.Cycle != 2 || len(l.Carried) != 1 || l.Details != nil {
		t.Fatalf("after the re-review: cycle %d, carried %+v, details %v; want cycle 2 carrying the call", got.Cycle, l.Carried, l.Details)
	}
	if d := l.Carried[0].Details["2101"]; len(d.Options) != 2 || d.Question == "" {
		t.Errorf("the carried call's details %+v, want them with it", l.Carried[0].Details)
	}
}
