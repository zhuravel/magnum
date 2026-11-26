package factory

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/store"
)

// A fix cycle's local round that ends unavailable runs again once, on the
// same head with the fixer's commits, as the same round (fix_local.go:
// rerunLocal, offRerun; DECISIONS "The factory resolves people's
// reviews").

// A refused round 2 runs again without Codex (the mark written first, so
// the one check drops every Codex role and claude-judge judges), and its
// clean run sends the fixer to its push, whose re-review's request names
// the run again. Mutant: today's end (the refused round ends the loop).
func TestARefusedRoundTwoRunsAgainWithoutCodexAndTheLoopPushes(t *testing.T) {
	r := newLocalFixRig(t, blockingRound("P2", 42, store.VerdictNonBlocking), refusedRound, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB) // round 1 blocks: the fixer fixes its finding
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC) // round 2 is refused
	r.fixTick()             // its run again
	calls := r.review.calls()
	if len(calls) != 3 || calls[2].HeadSHA != headC {
		t.Fatalf("local rounds %d (%+v), want round 2's run again on %s", len(calls), calls, headC[:7])
	}
	wantNoCodex(t, r.cfg, calls[2])
	if evs := r.eventsWith("fix.local_round", "round 2 of 2 of the fix's local review"); len(evs) != 2 {
		t.Errorf("fix.local_round %+v, want round 2 and its run again, each round 2 of 2", r.events(0, "fix.local_round"))
	}
	conts := r.continues()
	if len(conts) != 2 || !strings.Contains(conts[1], "found them clean (its round 2)") {
		t.Fatalf("the cycle's later turns %q, want the push after round 2's clean run again", conts)
	}
	r.pushTurn(w, headC)
	cs := r.workCycles(w.ID)
	if ask := r.reReviewAsk(); ask.LocalRound == nil || ask.LocalRound.Cycle != cs[len(cs)-1].ID || ask.LocalRound.SHA != headC {
		t.Fatalf("the re-review's request names local round %+v, want the run again (cycle %d)", ask.LocalRound, cs[len(cs)-1].ID)
	}
	if evs := r.events(0, "fix.needs_you"); len(evs) != 0 {
		t.Fatalf("fix.needs_you %+v: the refusal ended the loop", evs)
	}
}

// Round 1 refused, its run again blocks: that run is round 1 still, so the
// fixer gets its findings (round 1 of at most 2) and round 2 runs on its
// fix before the push. Mutant: the run again counted as a round (the cap
// at it).
func TestARerunCountsAsItsRound(t *testing.T) {
	r := newLocalFixRig(t, refusedRound, blockingRound("P2", 42, store.VerdictNonBlocking), cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	r.fixTick() // the run again, which blocks
	conts := r.continues()
	if len(conts) != 1 || !strings.Contains(conts[0], "its round 1 of at most 2") {
		t.Fatalf("the cycle's later turns %q, want the held fix of round 1's run again", conts)
	}
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC)
	calls := r.review.calls()
	if len(calls) != 3 || calls[2].HeadSHA != headC {
		t.Fatalf("local rounds %d (%+v), want round 2 on the fix, %s", len(calls), calls, headC[:7])
	}
	if conts := r.continues(); len(conts) != 2 || !strings.Contains(conts[1], "found them clean (its round 2)") {
		t.Fatalf("the cycle's later turns %q, want the push after round 2", conts)
	}
}

// A refusal whose mark the registry does not take decides nothing (fail
// closed; the review of resolvereviews, P2-1): while the mark cannot be
// written, and magnum refuses every request too, each tick leaves the
// round undecided: its cycle stays open, the loop stays in its local
// review and holds the PR, with no stop, no run again and no Codex role,
// it says so once, and it tries to ask magnum to flag the PR (item 9:
// askUnmarked), which magnum refuses here, so none is taken. Once the registry takes the
// mark, the next tick writes it and the round runs again without Codex,
// its clean run sending the fixer to its push; once magnum takes requests
// again, it is asked once to flag the PR. Mutant: the loop's end on a
// failed mark (the run again before the mark too).
func TestARefusalWhoseMarkIsNotTakenRunsNothingAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "factory.db")
	lr := &localFixRig{review: &fakeReviewer{answers: []func(evalrun.LocalCase) evalrun.LocalResult{refusedRound, cleanRound}},
		magnum: &fakeMagnum{posted: map[PRRef][]PostedRound{}}}
	lr.settleRig = newSettleRig(t, lr.wire(t), func(d *Deps) { d.Registry = registrytest.OpenFile(t, path, registry.Options{Clock: d.Clock}) })
	r := lr
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TRIGGER lose_marks BEFORE UPDATE OF codex_mark ON pr_work WHEN NEW.codex_mark != ''
		BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	asked := 0 // the codex-flag requests the factory tried to write, magnum refusing them
	r.reqs.mu.Lock()
	r.reqs.err = errors.New("magnum's registry: database is locked")
	r.reqs.onEnqueue = func(kind string) {
		if kind == engine.ReqCodexFlag {
			r.reqs.mu.Lock()
			asked++
			r.reqs.mu.Unlock()
		}
	}
	r.reqs.mu.Unlock()
	triedAsks := func() int {
		r.reqs.mu.Lock()
		defer r.reqs.mu.Unlock()
		return asked
	}
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB) // round 1 is refused, and its mark is not taken
	for range 3 {
		r.clock.Add(time.Minute)
		r.fixTick()
	}
	if n := len(r.review.calls()); n != 1 {
		t.Fatalf("%d local rounds, want the refused one alone: no run again without the mark", n)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkLocalReview || got.CodexMark != nil {
		t.Fatalf("the loop is %s with the mark %+v, want it in its local review, the round undecided", got.Phase, got.CodexMark)
	}
	if cs := r.workCycles(w.ID); len(cs) != 1 || cs[0].Exit != "" || !cs[0].Ended.IsZero() {
		t.Fatalf("the work's local rounds %+v, want the refused one still open", cs)
	}
	for _, kind := range []string{"fix.needs_you", "fix.local_again", "alert"} {
		if evs := r.events(0, kind); len(evs) != 0 {
			t.Fatalf("%s %+v: a refusal whose mark was not taken was decided", kind, evs)
		}
	}
	if evs := r.eventsWith("fix.waits", "the factory's mark on the PR's work cannot be written"); len(evs) != 1 ||
		!strings.Contains(evs[0].Text, "the round stays undecided") {
		t.Fatalf("fix.waits %+v, want the undecided round said once", r.events(0, "fix.waits"))
	}
	if n := triedAsks(); n == 0 || len(r.codexRequests()) != 0 {
		t.Fatalf("%d codex-flag requests tried, %d taken, want magnum asked while the mark cannot be written, none taken", n,
			len(r.codexRequests()))
	}
	if conts := r.continues(); len(conts) != 0 {
		t.Fatalf("the cycle's later turns %q, want none while the round is undecided", conts)
	}

	if _, err := db.Exec(`DROP TRIGGER lose_marks`); err != nil {
		t.Fatal(err)
	}
	r.clock.Add(time.Minute)
	r.fixTick() // the mark, then the round's run again, which is clean
	calls := r.review.calls()
	if len(calls) != 2 || calls[1].HeadSHA != headB {
		t.Fatalf("local rounds %d (%+v), want round 1's run again on %s", len(calls), calls, headB[:7])
	}
	wantNoCodex(t, r.cfg, calls[1])
	if m := r.work(w.ID).CodexMark; m == nil || m.Kind != config.KindCodex || m.Run != "r-local-1" || m.Request != 0 {
		t.Fatalf("the factory's mark %+v, want the refused run's, no request taken yet", m)
	}
	if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "found them clean") {
		t.Fatalf("the cycle's later turns %q, want the push after the clean run again", conts)
	}

	r.reqs.mu.Lock()
	r.reqs.err = nil
	r.reqs.mu.Unlock()
	for range 2 {
		r.clock.Add(time.Minute)
		r.tick()
	}
	reqs := r.codexRequests()
	if len(reqs) != 1 || reqs[0].By != codexFlagBy || reqs[0].Role != "codex-judge" || reqs[0].Run != "r-local-1" || reqs[0].Head != headB {
		t.Fatalf("codex-flag requests %+v, want magnum asked once, for the refused run", reqs)
	}
	if m := r.work(w.ID).CodexMark; m == nil || m.Request == 0 {
		t.Fatalf("the factory's mark %+v, want the request's id kept", m)
	}
}

// markLosingRig is a local fix rig on a registry file whose PR work rows
// take no Codex mark (a trigger, as a disk that fails the write), answers
// its local rounds' results; drop lifts the trigger.
func markLosingRig(t *testing.T, answers ...func(evalrun.LocalCase) evalrun.LocalResult) (r *localFixRig, drop func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "factory.db")
	r = &localFixRig{review: &fakeReviewer{answers: answers}, magnum: &fakeMagnum{posted: map[PRRef][]PostedRound{}}}
	r.settleRig = newSettleRig(t, r.wire(t), func(d *Deps) { d.Registry = registrytest.OpenFile(t, path, registry.Options{Clock: d.Clock}) })
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TRIGGER lose_marks BEFORE UPDATE OF codex_mark ON pr_work WHEN NEW.codex_mark != ''
		BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	return r, func() {
		t.Helper()
		if _, err := db.Exec(`DROP TRIGGER lose_marks`); err != nil {
			t.Fatal(err)
		}
	}
}

// A refused round whose mark the registry did not take is marked though
// its loop is gone (resolvereviews' fix round, its concern 3; the account
// rule): your stop of the loop (`magnum abort` stops it the same way)
// leaves the round's review cycle open rather than ending it as yours, and
// each tick tries the mark until the registry takes it; then the cycle
// ends, and no later loop runs Codex on the PR, though magnum never
// flagged it. Mutant: today's stop (the cycle ended as yours, the mark
// never written).
func TestARefusedRoundYouStoppedIsMarkedOnceTheRegistryTakesIt(t *testing.T) {
	r, drop := markLosingRig(t, refusedRound, cleanRound)
	r.reqs.mu.Lock()
	r.reqs.err = errors.New("magnum's registry: database is locked") // magnum never flags the PR: the factory's mark alone keeps Codex off
	r.reqs.mu.Unlock()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB) // round 1 is refused, and its mark is not taken
	if _, err := r.e.stopFix(r.ctx, shopPR); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r.clock.Add(time.Minute)
		r.tick()
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle || got.CodexMark != nil {
		t.Fatalf("the work is %s with the mark %+v, want it stopped and unmarked while the registry refuses", got.Phase, got.CodexMark)
	}
	if evs := r.eventsWith("fix.codex_mark", "its loop ended before the factory's mark on the PR's work was written"); len(evs) != 1 {
		t.Errorf("fix.codex_mark %+v, want the unmarked round said once", r.events(0, "fix.codex_mark"))
	}
	drop()
	r.clock.Add(time.Minute)
	r.tick()
	if m := r.work(w.ID).CodexMark; m == nil || m.Kind != config.KindCodex || m.Run != "r-local-1" || m.Head != headB {
		t.Fatalf("the factory's mark %+v, want the refused run r-local-1's at %s", m, headB[:7])
	}
	if cs := r.workCycles(w.ID); len(cs) != 1 || cs[0].Ended.IsZero() || cs[0].Exit != registry.ExitOperator {
		t.Fatalf("the work's local rounds %+v, want the refused one ended once marked", cs)
	}
	r.nextLoop()
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC)
	calls := r.review.calls()
	if len(calls) != 2 {
		t.Fatalf("local rounds %d, want the next loop's", len(calls))
	}
	wantNoCodex(t, r.cfg, calls[1])
}

// While the registry does not take a refused round's mark, magnum is asked
// to flag the PR once per daemon start (the reviewer's item 9; magnum
// keeps a PR's first flag): the request lives in memory, as no mark holds
// its id, so the ticks while the mark fails ask nothing more, and a
// restarted daemon asks once again. Once the registry takes the mark, it
// keeps that request's id: no request after it. Mutants: no request; a
// request each tick.
func TestAMarkThatFailsAsksMagnumToFlagThePROncePerDaemon(t *testing.T) {
	r, drop := markLosingRig(t, refusedRound, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB) // round 1 is refused, and its mark is not taken
	for range 3 {
		r.clock.Add(time.Minute)
		r.fixTick()
	}
	reqs := r.codexRequests()
	if len(reqs) != 1 || reqs[0].By != codexFlagBy || reqs[0].Kind != config.KindCodex || reqs[0].Role != "codex-judge" ||
		reqs[0].Run != "r-local-1" || reqs[0].Head != headB || reqs[0].Repo != "example/shop" || reqs[0].Number != 7 {
		t.Fatalf("codex-flag requests %+v, want one for the refused run while the mark fails", reqs)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkLocalReview || got.CodexMark != nil {
		t.Fatalf("the work is %s with the mark %+v, want the round undecided, unmarked", got.Phase, got.CodexMark)
	}
	r.restart()
	r.clock.Add(r.e.fixLeaseFor() + time.Minute) // the stopped daemon's lease runs out
	for range 2 {
		r.fixTick()
	}
	if n := len(r.codexRequests()); n != 2 {
		t.Fatalf("%d codex-flag requests after a restart, want the next daemon's one more", n)
	}
	var last int64 // the next daemon's request
	r.reqs.mu.Lock()
	for _, q := range r.reqs.reqs {
		if q.kind == engine.ReqCodexFlag {
			last = q.id
		}
	}
	r.reqs.mu.Unlock()
	drop()
	r.clock.Add(time.Minute)
	r.fixTick() // the mark, then the round's run again without Codex
	if m := r.work(w.ID).CodexMark; m == nil || m.Run != "r-local-1" || m.Request != last {
		t.Fatalf("the factory's mark %+v, want the refused run's with request %d", m, last)
	}
	if n := len(r.codexRequests()); n != 2 {
		t.Fatalf("%d codex-flag requests once the mark is written, want no more", n)
	}
	calls := r.review.calls()
	if len(calls) != 2 {
		t.Fatalf("local rounds %d, want the refused one and its run again", len(calls))
	}
	wantNoCodex(t, r.cfg, calls[1])
}

// A round cut by your stop is not run again: the loop is idle, the round's
// cycle ends as yours and its cycle hands nothing, and no tick runs it. A
// round a restart cut runs again in its cycle at the next daemon, which is
// not its run again: its result unavailable still gets its one rerun.
// Mutant: every cut round counted as its run again.
func TestOnlyARoundThatEndedUnavailableByItselfRunsAgain(t *testing.T) {
	t.Run("your stop", func(t *testing.T) {
		r := newLocalFixRig(t, unavailableRound)
		r.review.mu.Lock()
		r.review.block = make(chan struct{})
		r.review.mu.Unlock()
		w, run := r.fixerAtWork(r.fixes, shopPR)
		r.settleRig.mu.Lock()
		r.head = headB
		r.settleRig.mu.Unlock()
		r.report(run, []string{headB[:7]})
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.tick() // the round launches, and waits
		waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
		if _, err := r.e.stopFix(r.ctx, shopPR); err != nil {
			t.Fatal(err)
		}
		r.review.mu.Lock()
		r.review.block = nil
		r.review.mu.Unlock()
		for range 3 {
			r.clock.Add(time.Minute)
			r.fixTick()
		}
		if n := len(r.review.calls()); n != 1 {
			t.Fatalf("%d local rounds, want the cut one alone", n)
		}
		if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
			t.Fatalf("the loop is %s, want idle", got.Phase)
		}
		if cs := r.workCycles(w.ID); len(cs) != 1 || cs[0].Exit != registry.ExitOperator {
			t.Fatalf("the work's local rounds %+v, want the one ended as yours", cs)
		}
		if rec := r.shopCycles(); len(rec.Cycles) != 1 || rec.Cycles[0].End != cycleEndStopped {
			t.Fatalf("the cycles record %+v, want the cycle stopped", rec.Cycles)
		}
	})
	t.Run("a restart", func(t *testing.T) {
		cut := cleanRound // the restart cuts the first call: its answer is never read
		r := newLocalFixRig(t, cut, unavailableRound, cleanRound)
		r.review.mu.Lock()
		r.review.block = make(chan struct{})
		r.review.mu.Unlock()
		_, run := r.fixerAtWork(r.fixes, shopPR)
		r.settleRig.mu.Lock()
		r.head = headB
		r.settleRig.mu.Unlock()
		r.report(run, []string{headB[:7]})
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.tick() // the round launches, and waits
		waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
		r.restart()
		r.review.mu.Lock()
		r.review.block = nil
		r.review.mu.Unlock()
		r.clock.Add(r.e.fixLeaseFor() + time.Minute) // the stopped daemon's lease runs out
		r.fixTick()                                  // the cut round runs again in its cycle, and does not finish
		r.fixTick()                                  // its one run again
		if n := len(r.review.calls()); n != 3 {
			t.Fatalf("%d local rounds, want the cut one, its run in its cycle and its one run again", n)
		}
		if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "found them clean") {
			t.Fatalf("the cycle's later turns %q, want the push after the run again", conts)
		}
	})
}
