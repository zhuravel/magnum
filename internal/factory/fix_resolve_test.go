package factory

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// The factory resolves people's reviews (DECISIONS "The factory resolves
// people's reviews"): a cycle's end is recorded in the PR's cycles record
// (fix_open_loops.go), a final end hands what it handed before, and an end
// for a cause hands nothing, so the other reviewers' items stay work.

// The factory screen's PR row of a loop at work names what its fixer works
// and what an earlier loop's final cycle left you, from the look's fresh
// verdict (FixItemsLeft); with nothing left to you, or a stale verdict, the
// row says what it said before.
func TestTheScreenNamesWhatTheFixerWorksAndWhatIsLeftToYou(t *testing.T) {
	st := PRState{HasOpen: true, Open: fixwork.OpenVerdict{Verdict: fixwork.OpenFixing, Why: "fixing, cycle 1 of 3", Open: 7,
		Needs: []fixwork.OpenNeed{{Kind: fixwork.ItemReview, Reason: fixwork.ReasonRemark, URL: shopPage + "#pullrequestreview-9001"}}},
		Fix: fixwork.FixState{Phase: fixwork.FixPhaseFixing, Cycle: 1, Cap: 3}}
	if w := fixingWait(st, 7); !strings.Contains(w.on.What, "(cycle 1 of 3); 6 items for its fixer, 1 left to you") {
		t.Errorf("the row says %q, want what the fixer works and what is left to you", w.on.What)
	}
	st.Stale = true
	if w := fixingWait(st, 7); strings.Contains(w.on.What, "left to you") {
		t.Errorf("the row of a stale verdict says %q", w.on.What)
	}
	st.Stale, st.Open.Needs = false, nil
	if w := fixingWait(st, 7); w.on.What != "magnum fixes #7 (cycle 1 of 3)" {
		t.Errorf("the row with nothing left to you says %q", w.on.What)
	}
}

// markedCycle records, as this build's noteCycle and the cycle's end do, a
// cycle of the shop PR's fixer that fixed magnum's review run review at at,
// its report at report, its end and the keys a final end handed.
func (r *lookRig) markedCycle(run, review string, at time.Time, report, end string, hands ...string) {
	r.t.Helper()
	path := r.e.cyclesPath(r.w)
	rec, err := readCycles(path)
	if err != nil {
		r.t.Fatal(err)
	}
	rec.Seq++
	rec.Cycles = append(rec.Cycles, lookCycle{Seq: rec.Seq, Run: run, Cycle: 1, Report: report, Review: review, At: at, Marked: true, End: end,
		Hands: hands})
	if err := saveCycles(path, rec); err != nil {
		r.t.Fatal(err)
	}
}

// shopCycles is the shop PR's cycles record, which must read.
func (r *settleRig) shopCycles() lookCycles {
	r.t.Helper()
	rec, err := readCycles(r.e.cyclesPath(r.shopWork()))
	if err != nil {
		r.t.Fatal(err)
	}
	return rec
}

// unavailableRound is a local round that did not finish: its judge's pane
// went.
func unavailableRound(evalrun.LocalCase) evalrun.LocalResult {
	return evalrun.LocalResult{Outcome: pipeline.OutcomeError, Error: "the judge's pane is gone"}
}

// The report's path is keyed by the PR's head, so a later loop at the same
// head writes its own files over the ones beside an earlier cycle's report:
// a final cycle and a later cycle that ended for a cause, both at one
// report path, read in one look, hand the final one's own keys alone (its
// record's) and its review, and the file beside the path, the later loop's,
// hands nothing. Mutant: the keys read from the file beside the report.
func TestTwoCyclesAtOneHeadHandTheirOwnKeys(t *testing.T) {
	r := newLookRig(t)
	r.tick() // the look's first look
	r.clock.Add(time.Minute)
	report := filepath.Join(t.TempDir(), "fix-report.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fixwork.WriteExternalFile(filepath.Join(filepath.Dir(report), fixwork.ExternalFile), *fileWith(fileThread(4322458800))); err != nil {
		t.Fatal(err)
	}
	own := fixwork.ThreadKey(4322458700, 4322458700)
	r.markedCycle("run-f1", "r-review-1", r.clock.Now(), report, cycleEndFinal, own)
	r.markedCycle("run-f2", "r-review-2", r.clock.Now(), report, cycleEndLocal)
	r.look()
	l := r.ledger()
	if _, ok := l.Handed[own]; !ok {
		t.Errorf("handed = %v, want the final cycle's own key %s", l.Handed, own)
	}
	if _, ok := l.Handed[fixwork.ThreadKey(4322458800, 4322458800)]; ok {
		t.Errorf("handed = %v: the file beside the shared report path, the later loop's, was handed", l.Handed)
	}
	if !slices.Contains(l.Reviews, "review:r-review-1") || slices.Contains(l.Reviews, "review:r-review-2") || l.Cycles != 2 {
		t.Errorf("reviews %v, cursor %d; want the final cycle's review alone, the cursor past both", l.Reviews, l.Cycles)
	}
}

// A final cycle hands every unanswered item of its own file, a bot's review
// body included, which the fixer judged to ask for nothing: handed, a bot's
// body is seen (SortOpen), so it is no work and no need, and no loop
// starts on it again and again. The settle records the end and the keys in
// the cycle's entry. Mutant: hand nothing from every cycle.
func TestAFinalCyclesBotBodyIsHandedAndSeen(t *testing.T) {
	r, look := newLookSettle(t)
	look.findings(1)
	r.threads.mu.Lock()
	r.threads.reviews[7] = []github.Review{{DatabaseID: 9101, State: "COMMENTED", Body: "Summary: 1 finding below.", URL: shopPage + "#pullrequestreview-9101",
		SubmittedAt: r.clock.Now().Add(-time.Hour), AuthorLogin: "review-bot", AuthorType: "Bot", AuthorAssociation: "NONE"}}
	r.threads.mu.Unlock()
	r.fixTick()
	look.wantAutofixLoop()
	r.endTurnWith("") // the fixer replied to the finding, pushed nothing, and left the bot's summary unanswered
	for range 3 {
		r.clock.Add(time.Minute)
		r.fixTick()
	}
	rec := r.shopCycles()
	if n := len(rec.Cycles); n != 1 || !rec.Cycles[0].Marked || rec.Cycles[0].End != cycleEndFinal ||
		!slices.Contains(rec.Cycles[0].Hands, "remark:9101") {
		t.Fatalf("the cycles record %+v, want the cycle marked, ended final, handing the bot's body", rec.Cycles)
	}
	l := look.ledger()
	if _, ok := l.Handed["remark:9101"]; !ok {
		t.Fatalf("handed = %v, want the bot's body", l.Handed)
	}
	v, _ := look.verdictOf(shopPR)
	if v.Verdict == "fixing" || v.Verdict == "needs_you" {
		t.Errorf("verdict %s: %s; want the bot's handed body seen, no work and no need", v.Verdict, v.Why)
	}
}

// The brief's row, the live case's shape (2026-11-24): a loop whose fixer
// fixed a colleague's six threads in held commits, whose local round Codex
// refused and whose rerun did not finish either, ends for a cause: its
// cycle's end is recorded (local), it hands none of the six threads, and
// its words say they stay the fixer's and name the fixer's held HEAD. The
// next loop the look starts has the six threads open in its file, no
// thread waiting: its fixer works them. Mutant: today's hand-off (a cause
// end read as any other).
func TestALoopThatEndsForACauseHandsNothingAndTheNextLoopWorksItsThreads(t *testing.T) {
	lr := &localFixRig{review: &fakeReviewer{answers: []func(evalrun.LocalCase) evalrun.LocalResult{refusedRound, unavailableRound}},
		magnum: &fakeMagnum{posted: map[PRRef][]PostedRound{}}}
	r, look := newLookSettle(t, lr.wire(t))
	lr.settleRig = r
	var threads []github.Thread
	for i := range 6 {
		threads = append(threads, thread(int64(4322459000+10*i), "app/models/offer.rb", 40+i, r.clock.Now().Add(-time.Hour), []string{"rev-ann"},
			"Rename this"))
	}
	look.threads.set(7, threads...)
	r.fixTick() // the look starts a loop on the six threads
	look.wantAutofixLoop()
	w, run := r.turnOf(look.w.ID)
	if x := r.externalOf(w.ID); len(x.Threads) != 6 {
		t.Fatalf("the first loop's file lists %d threads, want the six", len(x.Threads))
	}
	lr.heldTurn(run, headB) // the fixer fixed all six in its held commits: the local round
	r.fixTick()             // its run again, then the loop's end
	evs := r.eventsWith("fix.needs_you", othersStayWords[2:])
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "the fixer's held HEAD is "+headB[:7]) {
		t.Fatalf("fix.needs_you %+v, want the first loop's end, the items staying the fixer's and its held HEAD named", r.events(0, "fix.needs_you"))
	}
	if rec := r.shopCycles(); len(rec.Cycles) == 0 || rec.Cycles[0].End != cycleEndLocal || len(rec.Cycles[0].Hands) != 0 {
		t.Fatalf("the cycles record %+v, want the first cycle ended for its local review, handing nothing", rec.Cycles)
	}
	for range 3 { // the look: nothing handed, the six threads are work, and a new loop starts on them
		if look.fixersOf(shopPR) == 2 {
			break
		}
		r.clock.Add(time.Minute)
		r.fixTick()
	}
	if n := look.fixersOf(shopPR); n != 2 {
		v, _ := look.verdictOf(shopPR)
		t.Fatalf("%d fixers started (verdict %s: %s), want the next loop on the six threads", n, v.Verdict, v.Why)
	}
	l := look.ledger()
	for _, th := range threads {
		if _, ok := l.Handed[fixwork.ThreadKey(th.Comments[0].ID, th.Comments[0].ID)]; ok {
			t.Fatalf("handed = %v: a loop that ended for a cause handed its threads", l.Handed)
		}
	}
	x := r.externalOf(w.ID)
	if len(x.Threads) != 6 || slices.ContainsFunc(x.Threads, func(th fixwork.ExternalThread) bool { return th.Waits }) {
		t.Fatalf("the next loop's threads %+v, want the six open, none waiting", x.Threads)
	}
}

// Each cycle's end is its own: a cycle that pushed (final at its settle)
// keeps its end when you stop the loop in its next cycle, whose end is the
// stop. The look then hands the pushed cycle's unanswered items and the
// review it fixed, as before, and nothing of the stopped cycle; your stop's
// words say the other reviewers' items stay the fixer's. Mutant: the
// loop's end applied to every cycle of the loop.
func TestAPushedCycleFollowedByAStopHandsThePushedCyclesItems(t *testing.T) {
	r, look := newLookSettle(t)
	look.findings(1)
	bot := thread(4322458500, "spec/a_spec.rb", 12, r.clock.Now().Add(-time.Hour), []string{"lint-bot"}, "Repeated describe block")
	look.threads.set(7, bot)
	r.fixTick()
	look.wantAutofixLoop()
	w := r.shopWork()
	r.toNextCycle(w, 1, headB) // cycle 1 pushed, its re-review found a P1, cycle 2's turn went out
	answer, err := r.e.stopFix(r.ctx, shopPR)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(answer, othersStayWords[2:]) {
		t.Errorf("the stop's answer %q, want the items staying the fixer's", answer)
	}
	rec := r.shopCycles()
	if n := len(rec.Cycles); n != 2 || rec.Cycles[0].End != cycleEndFinal || rec.Cycles[1].End != cycleEndStopped {
		t.Fatalf("the cycles record %+v, want cycle 1 final and cycle 2 stopped", rec.Cycles)
	}
	look.look()
	l := look.ledger()
	if _, ok := l.Handed[fixwork.ThreadKey(4322458500, 4322458500)]; !ok {
		t.Errorf("handed = %v, want the bot's thread the pushed cycle left unanswered", l.Handed)
	}
	if !slices.Contains(l.Reviews, "review:r-review") || slices.Contains(l.Reviews, "review:r-rereview-"+headB[:4]) {
		t.Errorf("reviews = %v, want the pushed cycle's review alone", l.Reviews)
	}
}

// A final cycle whose fixer leaves a colleague's change request under
// "## Needs you" (the skill's stop classes: here a reversal of your
// decision) hands it: it waits for you, and the next loop, on other work,
// marks it waiting in its file, so its fixer leaves it alone. Mutant: a
// final report's Needs you items not handed.
func TestAFinalReportsNeedsYouChangeRequestIsHanded(t *testing.T) {
	r, look := newLookSettle(t)
	look.findings(1)
	cr := lookChangeRequest(9201, r.clock.Now().Add(-time.Hour))
	cr.Body = "Bring back the old flag"
	r.threads.mu.Lock()
	r.threads.reviews[7] = []github.Review{cr}
	r.threads.mu.Unlock()
	r.fixTick()
	look.wantAutofixLoop()
	r.endTurnWith("", "9201 review: not fixed. it reverses your decision to drop the flag")
	if rec := r.shopCycles(); len(rec.Cycles) != 1 || rec.Cycles[0].End != cycleEndFinal || !slices.Contains(rec.Cycles[0].Hands, "remark:9201") {
		t.Fatalf("the cycles record %+v, want the final cycle handing the change request", rec.Cycles)
	}
	r.clock.Add(time.Minute)
	look.look()
	if _, ok := look.ledger().Handed["remark:9201"]; !ok {
		t.Fatalf("handed = %v, want the change request the fixer left you", look.ledger().Handed)
	}
	bot := thread(4322458500, "spec/a_spec.rb", 12, r.clock.Now(), []string{"lint-bot"}, "Repeated describe block")
	look.threads.set(7, bot) // other work: a loop starts beside the change request
	for range 4 {
		if look.fixersOf(shopPR) == 2 {
			break
		}
		r.clock.Add(time.Minute)
		look.readAgain()
		r.e.waitBackground()
		r.fixTick()
	}
	if n := look.fixersOf(shopPR); n != 2 {
		v, _ := look.verdictOf(shopPR)
		t.Fatalf("%d fixers (verdict %s: %s), want the next loop on the bot's thread", n, v.Verdict, v.Why)
	}
	x := r.externalOf(r.shopWork().ID)
	if i := slices.IndexFunc(x.Conversation, func(c fixwork.ExternalRemark) bool { return c.ID == 9201 }); i < 0 || !x.Conversation[i].Waits {
		t.Errorf("the next loop's conversation %+v, want the change request waiting for you", x.Conversation)
	}
}

// What bounds the loops an end for a cause leaves the items to (RR3): rule
// 2 holds autofix while magnum's row carries the loop's attention, and when
// magnum refused the raise (as here: its fake row never takes it), the
// day's cap (autofix_max_loops, 3 by default) does. Three loops on one
// head that each end for a cause (the fixer's run fails) hand nothing, so
// each next look starts another on the same thread, but no fourth starts
// within 24 hours. Guard row; mutant: such a start not counted.
func TestNoFourthLoopAfterThreeCauseEndsWithin24Hours(t *testing.T) {
	r, look := newLookSettle(t)
	look.threads.set(7, look.colleagueThread(4322458360))
	for n := 1; n <= 3; n++ {
		for range 3 {
			if look.fixersOf(shopPR) == n {
				break
			}
			r.clock.Add(time.Minute)
			r.e.waitBackground()
			r.fixTick()
		}
		if got := look.fixersOf(shopPR); got != n {
			v, _ := look.verdictOf(shopPR)
			t.Fatalf("%d fixers before loop %d's end (verdict %s: %s), want %d", got, n, v.Verdict, v.Why, n)
		}
		_, run := r.turnOf(r.shopWork().ID)
		r.rt.endFixer(run, store.RunFailed, "the fixer's process exited", false)
		r.fixTick()
		if rec := r.shopCycles(); len(rec.Cycles) < n || rec.Cycles[n-1].End != cycleEndFailed {
			t.Fatalf("after loop %d the cycles record %+v, want its cycle failed", n, rec.Cycles)
		}
	}
	for range 4 {
		r.clock.Add(10 * time.Minute)
		r.e.waitBackground()
		r.fixTick()
	}
	if n := look.fixersOf(shopPR); n != 3 {
		t.Fatalf("%d fixers: a fourth loop started within the day's cap of 3", n)
	}
	look.wantOpen("needs_you", "3 loops today")
}
