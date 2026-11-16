package factory

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The heads the fixer pushes in a loop's later cycles.
var (
	headC = strings.Repeat("c", 40)
	headD = strings.Repeat("d", 40)
	headE = strings.Repeat("e", 40)
)

// toNextCycle drives the turn of PR work w's cycle, at work, to a push of
// push that magnum's re-review finds a P1 in, and on to the next cycle's
// start: its fixer brought back, its pane read once and, when that read
// lets it, its prompt.
func (r *settleRig) toNextCycle(w registry.PRWork, cycle int, push string) {
	r.t.Helper()
	_, run := r.turnOf(w.ID)
	r.mu.Lock()
	r.head = push
	r.mu.Unlock()
	r.report(run, []string{push[:7]})
	r.setPRHead(push, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	r.magnumReviews(push, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: cycle, Head: push}, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	if got := r.work(w.ID); got.Cycle != cycle+1 || got.Phase != registry.PRWorkFixing {
		r.t.Fatalf("after the re-review of cycle %d the loop is %s at cycle %d, want fixing cycle %d", cycle, got.Phase, got.Cycle, cycle+1)
	}
}

// The factory's loop record counts its fix loops on the PR across its
// loops (T4a.3b's J2: loop.json held the newest loop alone, and the
// factory's events carry words alone, which no reader parses, so nothing
// could count them): a loop once its first turn went out, by who asked
// it, the cycle of the newest turn, the pushes GitHub confirmed with the
// commits each listed and the threads the fixer replied in; whether the
// newest end left the PR to you; a settle run again counts nothing twice;
// and the next loop carries the counts on.
func TestTheLoopRecordCountsTheFactorysFixLoops(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	if c := r.loop(w.ID).Counts; c != (fixCounts{ByHand: 1, Cycle: 1}) {
		t.Fatalf("the counts once the loop's first turn went out: %+v", c)
	}
	r.toNextCycle(w, 1, headB) // cycle 1 pushed one commit and replied in 2 threads
	if c := r.loop(w.ID).Counts; c.ByHand != 1 || c.Cycle != 2 || c.Pushes != 1 || c.Commits != 1 || c.Threads != 2 {
		t.Fatalf("the counts at cycle 2's turn: %+v", c)
	}
	_, run := r.turnOf(w.ID)
	r.report(run, nil, "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change")
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	l := r.loop(w.ID)
	if want := (fixCounts{ByHand: 1, Cycle: 2, Pushes: 1, Commits: 1, Threads: 4, Settled: run}); l.Counts != want || !l.leftToYou() {
		t.Fatalf("the counts after cycle 2 needed you: %+v (left to you %v), want %+v left to you", l.Counts, l.leftToYou(), want)
	}
	again := l
	again.countSettle(run, fixwork.FixReport{Pushed: []fixwork.FixCommit{{SHA: headC[:7]}}, Replied: "2 threads (2 fixed)"}, true)
	if again.Counts != l.Counts {
		t.Fatalf("a settle of the same run counted again: %+v, want %+v", again.Counts, l.Counts)
	}
	var none fixLoop // a confirmed push whose report lists no commit is one commit, as magnum counts it (P3-5)
	none.countSettle("r-none", fixwork.FixReport{}, true)
	if none.Counts.Pushes != 1 || none.Counts.Commits != 1 {
		t.Fatalf("a confirmed push that lists no commit counted %+v, want 1 push of 1 commit", none.Counts)
	}
	r.nextLoop()
	if l := r.loop(w.ID); l.Counts.ByHand != 2 || l.Counts.Cycle != 1 || l.Counts.Pushes != 1 || l.Counts.Threads != 4 || l.leftToYou() {
		t.Fatalf("the next loop's counts %+v (left to you %v), want the earlier loop's carried on and one more loop", l.Counts, l.leftToYou())
	}

	// A cycle whose fixer took two turns around a local round (its held
	// fix, then its push: DECISIONS "A fix cycle's local rounds") counts
	// once (the reviewer's Q2 on T5a): one turn of the fixer's, the one
	// push and its threads, from the last turn's report.
	lr := newLocalFixRig(t, cleanRound)
	lw, lrun := lr.fixerAtWork(lr.fixes, shopPR)
	lr.heldTurn(lrun, headB)
	lr.pushTurn(lw, headB)
	if l := lr.loop(lw.ID); l.Counts != (fixCounts{ByHand: 1, Cycle: 1, Pushes: 1, Commits: 1, Threads: 2, Settled: l.Counts.Settled}) || l.Runs != 1 ||
		l.Counts.Settled == lrun {
		t.Fatalf("the counts of a cycle of two turns: %+v, %d turns; want the one cycle once, settled from its last turn", l.Counts, l.Runs)
	}

	// The held fix magnum left at the switch counts by who asked it, as
	// magnum counts it (P3-4 of T4a.3b's review: every first cycle began as
	// "magnum fix", so magnum's held autofix counted by hand).
	for _, tc := range []struct {
		by   string
		want fixCounts
	}{
		{engine.AutofixBy, fixCounts{ByAutofix: 1, Cycle: 1}},
		{"magnum fix", fixCounts{ByHand: 1, Cycle: 1}},
	} {
		t.Run("magnum's held fix asked by "+tc.by, func(t *testing.T) {
			r := newSettleRig(t)
			r.fixes.handOver(shopPR)
			r.fixes.imports[shopPR] = FixImport{Held: &fixwork.HeldFix{At: flipAt.Add(-time.Minute), Head: headA, By: tc.by}}
			r.fixTick()
			w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
			if err != nil {
				t.Fatal(err)
			}
			r.turnOf(w.ID)
			if l := r.loop(w.ID); l.Counts != tc.want || l.By != tc.by {
				t.Fatalf("the counts once the imported held fix's turn went out: %+v by %q, want %+v by %q", l.Counts, l.By, tc.want, tc.by)
			}
		})
	}

	// A loop the look started counts as autofix's (T4d.2).
	t.Run("the look's start", func(t *testing.T) {
		r := newLookRig(t)
		r.threads.set(7, r.colleagueThread(4322458360))
		r.fixTick()
		r.wantAutofixLoop()
		l, ok, err := r.e.readLoop(r.work(r.w.ID))
		if err != nil || !ok || l.Counts != (fixCounts{ByAutofix: 1, Cycle: 1}) {
			t.Fatalf("the counts once the look's loop's turn went out: %+v (%v, %v), want one loop by autofix", l.Counts, ok, err)
		}
	})
}

// A loop record that does not read is never replaced in silence (P3-6 of
// T4a.3b's review: nextLoop ignored its read error and loopOf started a
// fresh record on one, so the next write replaced the damaged loop.json,
// its counts, runs and spans gone, and `magnum factory stats` could go
// down): a fix asked over it waits in line, said once in fix.refused,
// naming the record, which stays byte for byte, and no fixer starts; no
// write of the record replaces it either. Once you repair it, or move it
// aside, the fix starts.
func TestALoopRecordThatDoesNotReadIsNeverReplacedInSilence(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	path := r.e.loopPath(r.work(w.ID))
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	damaged := []byte(`{"work": 1, "counts": {"by_hand": 1`)
	if err := os.WriteFile(path, damaged, 0o600); err != nil {
		t.Fatal(err)
	}
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix over a damaged record: %s %q", q.State, q.Result)
	}
	for range 3 {
		r.fixTick()
	}
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts, want the first loop's alone", n)
	}
	if got := r.work(w.ID).Phase; got != registry.PRWorkQueued {
		t.Fatalf("the fix over a damaged record is %s, want it waiting in line", got)
	}
	if evs := r.eventsWith("fix.refused", "the loop's record "+path+" does not read"); len(evs) != 1 {
		t.Fatalf("fix.refused %+v, want one naming the record", r.events(0, "fix.refused"))
	}
	if err := r.e.writeLoop(r.work(w.ID), fixLoop{Work: w.ID}); err == nil || !strings.Contains(err.Error(), "does not read") {
		t.Errorf("a write over the damaged record: %v, want it refused", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != string(damaged) {
		t.Fatalf("the damaged record after the waits: %q, %v; want it as it was", b, err)
	}
	if err := os.WriteFile(path, good, 0o600); err != nil { // you repair it
		t.Fatal(err)
	}
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 2 {
		t.Fatalf("%d fixer starts after the repair, want the second loop's", n)
	}
	if c := r.loop(w.ID).Counts; c.ByHand != 2 {
		t.Errorf("the counts after the repair %+v, want the first loop's carried on and one more", c)
	}
}

// loopAtCycle2 runs a loop on shopPR, of cap cycles, to the start of its
// cycle 2, whose fixer toReviewing parked after cycle 1.
func (r *settleRig) loopAtCycle2(cycles int) registry.PRWork {
	r.t.Helper()
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cap", cycles) }); err != nil {
		r.t.Fatal(err)
	}
	r.toNextCycle(w, 1, headB)
	return r.work(w.ID)
}

// fakePane is the fake fixer's pane: the figure it shows (shown false:
// none), whether its agent is busy, and the figure a /compact leaves
// (after; -1: the compaction changes nothing), as the engine's fixerPane.
type fakePane struct {
	mu          sync.Mutex
	used, after int
	shown, busy bool
	hideAfter   bool // no figure after a /compact
}

// fixerContext makes the fake fixer's pane show figure (shown false: none)
// and a /compact take it to after (-1: to nothing new).
func (r *settleRig) fixerContext(figure int, shown bool, after int) *fakePane {
	p := &fakePane{used: figure, shown: shown, after: after}
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	r.rt.fixer.pane = func(int) runtime.FixerPane {
		p.mu.Lock()
		defer p.mu.Unlock()
		return runtime.FixerPane{Used: p.used, Shown: p.shown, Idle: !p.busy}
	}
	r.rt.fixer.onCompact = func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.after >= 0 {
			p.used = p.after
		}
		if p.hideAfter {
			p.shown = false
		}
	}
	return p
}

// set changes what the pane shows.
func (p *fakePane) set(used int, shown, busy bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.used, p.shown, p.busy = used, shown, busy
}

// fixerCounts are the fake fixer's compactions and fresh starts.
func (r *settleRig) fixerCounts() (compacts, freshes int) {
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	return r.rt.fixer.compacts, r.rt.fixer.freshes
}

// turnNow is PR work id's turn record.
func (r *settleRig) turnNow(id int64) fixerTurn {
	r.t.Helper()
	t, ok, err := r.e.readTurn(r.work(id))
	if err != nil || !ok {
		r.t.Fatalf("PR work %d has no turn record: %v, %v", id, ok, err)
	}
	return t
}

// after reports whether call comes after first in calls.
func after(calls []string, first, call string) bool {
	i := slices.Index(calls, first)
	return i >= 0 && slices.Contains(calls[i+1:], call)
}

// A next cycle of a loop resumes the loop's fixer (the reviewer's B4 on
// T4a.2b): toReviewing parked it after cycle 1 with its conversation kept,
// and cycle 2 brings it back (Runtime.ResumeFixer: the agents store's
// resume id of the fix row and role) and prompts it with magnum's
// re-review (Runtime.PromptFixer), never a fresh start; the turn's record
// names the new run and fix.start says the conversation goes on.
func TestANextCycleResumesTheLoopsFixer(t *testing.T) {
	r := newSettleRig(t)
	w := r.loopAtCycle2(3)
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fresh fixer starts, want cycle 1's alone", n)
	}
	r.rt.mu.Lock()
	resumes, prompts, parks := slices.Clone(r.rt.fixer.resumes), slices.Clone(r.rt.fixer.prompts), slices.Clone(r.rt.fixer.parks)
	r.rt.mu.Unlock()
	if len(resumes) != 1 || resumes[0].Work != w.ID || resumes[0].Role.Identity != "fixer-app" ||
		resumes[0].Checkout != r.layout.FactoryCheckout("example/shop", 7) || resumes[0].Env["MAGNUM_PUSH_BRANCH"] != "fix-totals" {
		t.Fatalf("resumes %+v, want cycle 2's fixer brought back in its checkout as fixer-app", resumes)
	}
	if len(prompts) != 1 || prompts[0].Cycle != 2 || !strings.Contains(prompts[0].Input.ReviewURL, "#pullrequestreview-2") {
		t.Fatalf("prompts %+v, want cycle 2's on magnum's re-review", prompts)
	}
	if !slices.Contains(parks, w.ID) {
		t.Fatalf("parks %v: the fixer was not parked while its push was re-reviewed", parks)
	}
	if calls := r.rt.fixerCalls(); !after(calls, "resume", "prompt") {
		t.Fatalf("calls %v, want the prompt after the resume", calls)
	}
	if turn := r.turnNow(w.ID); turn.Cycle != 2 || turn.Run != "r-fix-2" || turn.State != turnRunning || turn.Started.IsZero() {
		t.Fatalf("the turn record %+v, want cycle 2's run at work", turn)
	}
	if evs := r.eventsWith("fix.start", "cycle 2 of 3; its conversation goes on"); len(evs) != 1 {
		t.Fatalf("fix.start %+v, want cycle 2's saying its conversation goes on", r.events(0, "fix.start"))
	}
}

// A new loop on a PR starts its fixer fresh (the reviewer's B4 on T4a.2b):
// the factory resumes one fixer within a loop only, so a loop's first cycle
// is StartFixer's, which parks any fixer an earlier loop left, never a
// resume of the last loop's conversation.
func TestANewLoopStartsItsFixerFresh(t *testing.T) {
	r := newSettleRig(t)
	w := r.loopAtCycle2(3)
	_, run := r.turnOf(w.ID)
	r.mu.Lock()
	r.head = headC
	r.mu.Unlock()
	r.report(run, []string{headC[:7]})
	r.setPRHead(headC, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	r.magnumReviews(headC, [4]int{})
	r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 2, Head: headC}, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
		t.Fatalf("the first loop is %s, want idle after its clean end", got)
	}
	r.magnumReviews(headD, [4]int{0, 1, 0, 0})
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("the second fix: %s %q", q.State, q.Result)
	}
	r.fixTick()
	r.rt.mu.Lock()
	resumes := len(r.rt.fixer.resumes)
	r.rt.mu.Unlock()
	starts := r.rt.fixerStarts()
	if len(starts) != 2 || starts[1].Cycle != 1 || resumes != 1 {
		t.Fatalf("%d fresh starts (the last %+v) and %d resumes, want the new loop's fixer started fresh", len(starts), starts[len(starts)-1], resumes)
	}
	if turn := r.turnNow(w.ID); turn.Cycle != 1 || turn.Run != "r-fix-3" {
		t.Fatalf("the new loop's turn %+v, want its fresh fixer's run", turn)
	}
}

// Before a cycle that resumes the fixer, a context at or above
// fix_compact_at (70) is compacted first (the port of the engine's test of
// this name): the pane shows 82%, the lane sends /compact, reads 31% after
// it, records fix.compacted from 82% to 31% and the turn's record says so,
// and the fix prompt follows in the same session, with no fresh start. A
// figure at the key itself, 70%, is compacted too (R-P3-3 of T4a.2b's
// review).
func TestTheFixerCompactsBeforeACycleWhenItsContextIsHigh(t *testing.T) {
	for _, figure := range []int{82, 70} {
		t.Run(fmt.Sprintf("%d%%", figure), func(t *testing.T) {
			r := newSettleRig(t)
			r.fixerContext(figure, true, 31)
			w := r.loopAtCycle2(3)
			r.fixTick()
			if compacts, freshes := r.fixerCounts(); compacts != 1 || freshes != 0 {
				t.Fatalf("%d compactions and %d fresh starts, want one compaction", compacts, freshes)
			}
			if calls := r.rt.fixerCalls(); !after(calls, "compact", "prompt") {
				t.Fatalf("calls %v, want cycle 2's prompt after the compaction", calls)
			}
			evs := r.eventsWith("fix.compacted", fmt.Sprintf("%d%% to 31%%", figure))
			if len(evs) != 1 || !strings.Contains(evs[0].Text, "cycle 2") || !strings.Contains(evs[0].Text, "fix_compact_at 70") {
				t.Fatalf("fix.compacted %+v", r.events(0, "fix.compacted"))
			}
			if n := len(r.events(0, "fix.fresh_session")) + len(r.events(0, "fix.context_unknown")); n != 0 {
				t.Fatal("a compaction that worked also started the fixer fresh or warned")
			}
			if turn := r.turnNow(w.ID); turn.Context != fmt.Sprintf("compacted %d%% → 31%%", figure) || turn.Run != "r-fix-2" {
				t.Fatalf("the turn record says %q of the cycle's context (run %s)", turn.Context, turn.Run)
			}
			if n := len(r.rt.fixerStarts()); n != 1 {
				t.Fatalf("%d fresh starts: the compacted fixer was started anew", n)
			}
		})
	}
}

// A fixer still at or above fix_compact_at after its /compact is started
// fresh for the cycle (the port of the engine's test of this name):
// fix.fresh_session says why, and the cycle's prompt, which carries the
// findings, goes to the fresh session. A figure at the key itself after
// /compact, 70%, starts it fresh too (R-P3-3 of T4a.2b's review).
func TestAFixerStillFullAfterCompactionStartsFresh(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after int // the figure /compact leaves; -1: 82% still
		left  int
	}{
		{name: "82% after /compact", after: -1, left: 82},
		{name: "70% after /compact", after: 70, left: 70},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.fixerContext(82, true, tc.after)
			w := r.loopAtCycle2(3)
			r.fixTick()
			if compacts, freshes := r.fixerCounts(); compacts != 1 || freshes != 1 {
				t.Fatalf("%d compactions and %d fresh starts, want one each", compacts, freshes)
			}
			if calls := r.rt.fixerCalls(); !after(calls, "compact", "fresh") || !after(calls, "fresh", "prompt") {
				t.Fatalf("calls %v, want /compact, then the fresh start, then the prompt", calls)
			}
			evs := r.events(0, "fix.fresh_session")
			want := fmt.Sprintf("its context was at %d%% after /compact (82%% before; fix_compact_at 70)", tc.left)
			if len(evs) != 1 || !strings.Contains(evs[0].Text, want) {
				t.Fatalf("fix.fresh_session %+v, want %q", evs, want)
			}
			if n := len(r.events(0, "fix.compacted")); n != 0 {
				t.Fatalf("a compaction that left %d%% is recorded as compacted", tc.left)
			}
			if turn := r.turnNow(w.ID); turn.Context != fmt.Sprintf("fresh session (%d%% after /compact)", tc.left) || turn.Run != "r-fix-2" {
				t.Fatalf("the turn record says %q (run %s)", turn.Context, turn.Run)
			}
		})
	}
}

// A fixer still too full after /compact that does not quit for its fresh
// session (it works, a dialog holds it: FreshFixer's fresh false, no error)
// goes on in its conversation, as the engine's quitToRenew: no
// fix.fresh_session, no fix.failed, and the cycle's prompt goes to the same
// session, its fix.start saying its conversation goes on (R-P3-3 of T4a.2b's
// review).
func TestAFixerThatDoesNotQuitGoesOnInItsConversation(t *testing.T) {
	r := newSettleRig(t)
	r.fixerContext(82, true, -1)
	r.rt.fixer.notQuit = true
	w := r.loopAtCycle2(3)
	r.fixTick()
	if compacts, freshes := r.fixerCounts(); compacts != 1 || freshes != 1 {
		t.Fatalf("%d compactions and %d fresh starts asked, want one each", compacts, freshes)
	}
	if calls := r.rt.fixerCalls(); !after(calls, "fresh", "prompt") {
		t.Fatalf("calls %v, want the prompt after the fresh start it did not take", calls)
	}
	for _, kind := range []string{"fix.fresh_session", "fix.failed"} {
		if evs := r.events(0, kind); len(evs) != 0 {
			t.Fatalf("%s %+v for a fixer that goes on in its conversation", kind, evs)
		}
	}
	r.rt.mu.Lock()
	prompts := len(r.rt.fixer.prompts)
	r.rt.mu.Unlock()
	if turn := r.turnNow(w.ID); prompts != 1 || turn.Run != "r-fix-2" || turn.State != turnRunning || turn.Context != "" {
		t.Fatalf("the turn %+v (%d prompts), want cycle 2's prompt once, in the same session, with no context words", turn, prompts)
	}
	if evs := r.eventsWith("fix.start", "cycle 2 of 3; its conversation goes on"); len(evs) != 1 || len(r.rt.fixerStarts()) != 1 {
		t.Fatalf("fix.start %+v, want cycle 2's saying its conversation goes on, with no new start", r.events(0, "fix.start"))
	}
}

// A fixer below fix_compact_at is resumed as it is (the port of the
// engine's test of this name): its figure is read once, nothing is sent,
// nothing recorded. With fix_compact_at = 0 nothing is even read, whatever
// the pane shows, and neither is a pane whose kind has no context_pattern.
func TestAFixerBelowTheKeyIsNotCompacted(t *testing.T) {
	for _, tc := range []struct {
		name       string
		at, figure int
		noPattern  bool
		reads      int
	}{
		{name: "41% under 70", at: 70, figure: 41, reads: 1},
		{name: "69% under 70", at: 70, figure: 69, reads: 1},
		{name: "95% with the key off", at: 0, figure: 95},
		{name: "95% of a kind with no context_pattern", at: 70, figure: 95, noPattern: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.cfg.Pipeline.FixCompactAt = tc.at
			if tc.noPattern {
				r.cfg.Kinds = config.DefaultKinds()
				k := r.cfg.Kinds[config.KindClaude]
				k.ContextPattern = ""
				r.cfg.Kinds[config.KindClaude] = k
			}
			r.fixerContext(tc.figure, true, 10)
			w := r.loopAtCycle2(3)
			if n := len(r.rt.paneReads()); n != tc.reads {
				t.Errorf("context reads = %d, want %d", n, tc.reads)
			}
			if compacts, freshes := r.fixerCounts(); compacts != 0 || freshes != 0 {
				t.Errorf("%d compactions, %d fresh starts", compacts, freshes)
			}
			for _, kind := range []string{"fix.compacted", "fix.fresh_session", "fix.context_unknown"} {
				if evs := r.events(0, kind); len(evs) != 0 {
					t.Errorf("%s = %+v", kind, evs)
				}
			}
			if turn := r.turnNow(w.ID); turn.Context != "" || turn.Run != "r-fix-2" {
				t.Errorf("the turn record says %q (run %s)", turn.Context, turn.Run)
			}
		})
	}
}

// A cycle that starts the fixer fresh never compacts it nor reads its
// figure, however full the pane says it is (the port of the engine's test
// of this name): a loop's first cycle (StartFixer), and a next cycle whose
// fixer had nothing to resume and started fresh (ResumeFixer's Resumed
// false).
func TestAFreshFixerIsNeverCompacted(t *testing.T) {
	r := newSettleRig(t)
	r.fixerContext(95, true, 10)
	r.rt.fixer.resumed = func(int) runtime.FixerResumed { return runtime.FixerResumed{Pane: "p_fix_fresh"} }
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	if n := len(r.rt.paneReads()); n != 0 {
		t.Fatalf("cycle 1's fresh fixer was read %d times", n)
	}
	r.toNextCycle(w, 1, headB)
	if n := len(r.rt.paneReads()); n != 0 {
		t.Fatalf("a next cycle's fixer started fresh was read %d times", n)
	}
	if compacts, freshes := r.fixerCounts(); compacts != 0 || freshes != 0 {
		t.Fatalf("%d compactions, %d fresh starts", compacts, freshes)
	}
	if turn := r.turnNow(w.ID); turn.Context != "" || turn.Run != "r-fix-2" || turn.Cycle != 2 {
		t.Fatalf("the turn record %+v, want cycle 2's run, no context words", turn)
	}
}

// A pane that shows no figure although fix_compact_at is on leaves the
// resumed fixer as it is at every cycle (no /compact, no fresh session),
// and warns fix.context_unknown once per PR, then stays silent (the port of
// the engine's test of this name). The once-per-PR mark is the factory's
// own, in the PR work's folder (loop.json; the reviewer's B3 on T4a.2b:
// never magnum's KV), so a factory restart between the two cycles says
// nothing again, and a new loop keeps it.
func TestNoContextFigureWarnsOncePerPR(t *testing.T) {
	r := newSettleRig(t)
	r.fixerContext(0, false, -1)
	w := r.loopAtCycle2(4)
	r.clock.Add(fixContextAwait)
	r.tick() // the wait for the figure is over: the warning, and the prompt
	if l := r.loop(w.ID); l.ContextUnknown.IsZero() {
		t.Fatal("the warning is not remembered in the PR work's folder")
	}
	r.restart()
	r.clock.Add(r.e.fixLeaseFor() + time.Minute) // the old daemon's lease runs out
	r.fixTick()
	r.toNextCycle(w, 2, headC)
	if turn := r.turnNow(w.ID); turn.Cycle != 3 || turn.Run == "" {
		t.Fatalf("cycle 3's turn %+v, want its prompt gone at once", turn)
	}
	if n := len(r.rt.paneReads()); n != 3 {
		t.Errorf("context reads = %d, want two for cycle 2's wait and one for cycle 3", n)
	}
	warns := r.events(0, "fix.context_unknown")
	if len(warns) != 1 || !strings.Contains(warns[0].Text, "context_pattern") || !strings.Contains(warns[0].Text, "resumes it as it is") {
		t.Fatalf("fix.context_unknown = %+v, want one warning", warns)
	}
	if compacts, freshes := r.fixerCounts(); compacts != 0 || freshes != 0 {
		t.Fatalf("%d compactions, %d fresh starts", compacts, freshes)
	}
	if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("stop: %s %q", q.State, q.Result)
	}
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("fix: %s %q", q.State, q.Result)
	}
	r.fixTick()
	if l := r.loop(w.ID); l.ContextUnknown.IsZero() || l.By != "magnum fix" || len(r.rt.fixerStarts()) != 2 {
		t.Fatalf("the new loop's record %+v (%d starts), want the warning still remembered", l, len(r.rt.fixerStarts()))
	}
}

// A /compact that did not finish (timed out, or the agent was busy) starts
// the fixer fresh for the cycle, as a figure still at or above the key does
// (the port of the engine's test of this name).
func TestAFailedCompactionStartsTheFixerFresh(t *testing.T) {
	r := newSettleRig(t)
	r.fixerContext(82, true, -1)
	r.rt.fixer.compactErr = fmt.Errorf("agents: compact fx-fixer: not idle again after 10m0s: %w", agents.ErrTimeout)
	w := r.loopAtCycle2(3)
	r.fixTick()
	if compacts, freshes := r.fixerCounts(); compacts != 1 || freshes != 1 {
		t.Fatalf("%d compactions and %d fresh starts, want one each", compacts, freshes)
	}
	evs := r.events(0, "fix.fresh_session")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "/compact did not finish") {
		t.Fatalf("fix.fresh_session %+v", evs)
	}
	if turn := r.turnNow(w.ID); turn.Context != "fresh session (/compact failed)" || turn.Run != "r-fix-2" {
		t.Fatalf("the turn record says %q (run %s)", turn.Context, turn.Run)
	}
}

// A compaction that finished, after which the pane shows no figure, keeps
// the session (the port of the engine's test of this name): fix.compacted
// names the figure before it, the record says "compacted from 82%", and the
// missing figure warns once.
func TestAFigureMissingAfterCompactionKeepsTheSession(t *testing.T) {
	r := newSettleRig(t)
	p := r.fixerContext(82, true, -1)
	p.hideAfter = true
	w := r.loopAtCycle2(3)
	r.fixTick()
	if compacts, freshes := r.fixerCounts(); compacts != 1 || freshes != 0 {
		t.Fatalf("%d compactions and %d fresh starts, want the compaction alone", compacts, freshes)
	}
	evs := r.events(0, "fix.compacted")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "was at 82%") || !strings.Contains(evs[0].Text, "no figure after /compact") {
		t.Fatalf("fix.compacted %+v", evs)
	}
	if n := len(r.events(0, "fix.context_unknown")); n != 1 {
		t.Errorf("fix.context_unknown %d times, want once", n)
	}
	if turn := r.turnNow(w.ID); turn.Context != "compacted from 82%" || turn.Run != "r-fix-2" {
		t.Fatalf("the turn record says %q (run %s)", turn.Context, turn.Run)
	}
}

// A fixer resumed from a park has not drawn its status line when the cycle
// first reads it, so the lane reads its pane again once a tick, never
// blocking a tick (the reviewer's B1 on T4a.2b; the engine read every 2 s
// for a minute within one job), until a figure shows within fixContextAwait
// of the resume: here after three blank reads a tick apart, 82%, which it
// compacts as it would have at once, without a warning (the port of the
// engine's test of this name, as reads over ticks).
func TestTheContextFigureIsAwaitedAfterAResume(t *testing.T) {
	r := newSettleRig(t)
	r.rt.fixer.pane = func(n int) runtime.FixerPane {
		switch {
		case n < 3:
			return runtime.FixerPane{Idle: true}
		case n == 3:
			return runtime.FixerPane{Used: 82, Shown: true, Idle: true}
		}
		return runtime.FixerPane{Used: 31, Shown: true, Idle: true} // after the /compact
	}
	w := r.loopAtCycle2(3)
	if turn := r.turnNow(w.ID); turn.State != turnResuming || turn.Run != "" {
		t.Fatalf("the turn after the first blank read %+v, want it waiting for the figure, unprompted", turn)
	}
	for range 3 {
		r.clock.Add(15 * time.Second)
		r.tick()
	}
	r.e.waitBackground()
	r.tick()
	at := r.rt.paneReads()
	if len(at) != 5 {
		t.Fatalf("context reads = %d, want four until the figure and one after the /compact", len(at))
	}
	for i := 1; i < 4; i++ {
		if gap := at[i].Sub(at[i-1]); gap != 15*time.Second {
			t.Errorf("read %d came %s after the one before, want a tick (15s)", i+1, gap)
		}
	}
	if compacts, freshes := r.fixerCounts(); compacts != 1 || freshes != 0 {
		t.Fatalf("%d compactions, %d fresh starts; want the resumed fixer compacted once", compacts, freshes)
	}
	if evs := r.eventsWith("fix.compacted", "82% to 31%"); len(evs) != 1 {
		t.Fatalf("fix.compacted %+v", r.events(0, "fix.compacted"))
	}
	if evs := r.events(0, "fix.context_unknown"); len(evs) != 0 {
		t.Errorf("fix.context_unknown = %+v, want none: the figure came within the wait", evs)
	}
	if turn := r.turnNow(w.ID); turn.Context != "compacted 82% → 31%" || turn.Run != "r-fix-2" {
		t.Fatalf("the turn record says %q (run %s)", turn.Context, turn.Run)
	}
}

// A resumed fixer whose pane shows no figure within the wait (reads once a
// tick for fixContextAwait from the resume) warns fix.context_unknown once,
// naming the wait, and goes on in its conversation (the port of the
// engine's test of this name). A later cycle that reads a figure (30%,
// under the key) forgets the warning and records nothing, so the next cycle
// without a figure warns again: in the factory every next cycle's fixer is
// resumed from toReviewing's park, so that warning names the wait too (the
// engine's cycle 4 ran a live fixer, which warned without it).
func TestNoFigureWithinTheWaitWarnsOnceAndKeepsTheSession(t *testing.T) {
	r := newSettleRig(t)
	p := r.fixerContext(0, false, -1)
	w := r.loopAtCycle2(4)
	for range 3 {
		r.clock.Add(fixContextAwait / 3)
		r.tick()
	}
	at := r.rt.paneReads()
	if len(at) != 4 || at[len(at)-1].Sub(at[0]) != fixContextAwait {
		t.Fatalf("context reads %v, want four a tick apart over %s", at, fixContextAwait)
	}
	warns := r.events(0, "fix.context_unknown")
	if len(warns) != 1 || !strings.Contains(warns[0].Text, "within 60s of its resume") || !strings.Contains(warns[0].Text, "resumes it as it is") {
		t.Fatalf("fix.context_unknown = %+v, want one warning naming the wait", warns)
	}
	if turn := r.turnNow(w.ID); turn.Run != "r-fix-2" {
		t.Fatalf("cycle 2's turn %+v, want its prompt gone after the wait", turn)
	}
	if l := r.loop(w.ID); l.ContextUnknown.IsZero() {
		t.Fatal("the warning is not remembered for the PR")
	}

	p.set(30, true, false)
	r.toNextCycle(w, 2, headC)
	if n := len(r.rt.paneReads()); n != 5 {
		t.Errorf("context reads = %d, want one more for cycle 3", n)
	}
	if l := r.loop(w.ID); !l.ContextUnknown.IsZero() {
		t.Error("a figure read in cycle 3 left the warning remembered")
	}

	p.set(0, false, false)
	r.toNextCycle(w, 3, headD)
	for range 3 {
		r.clock.Add(fixContextAwait / 3)
		r.tick()
	}
	warns = r.events(0, "fix.context_unknown")
	if len(warns) != 2 || !strings.Contains(warns[1].Text, "within 60s of its resume") {
		t.Errorf("fix.context_unknown = %+v, want a second warning for cycle 4", warns)
	}
	if compacts, freshes := r.fixerCounts(); compacts != 0 || freshes != 0 {
		t.Errorf("%d compactions, %d fresh starts", compacts, freshes)
	}
}

// A pane that never shows a figure is waited for once per PR (the port of
// the engine's test of this name): the first resumed cycle reads it once a
// tick for fixContextAwait and warns; while that warning is remembered, a
// fixer resumed again is read once, with no wait and no second warning. A
// figure read forgets the warning, so the next resumed cycle without one
// waits again and warns again.
func TestASecondResumeWithoutAFigureDoesNotWait(t *testing.T) {
	r := newSettleRig(t)
	p := r.fixerContext(0, false, -1)
	w := r.loopAtCycle2(5)
	wait := func() {
		for range 3 {
			r.clock.Add(fixContextAwait / 3)
			r.tick()
		}
	}
	wait()
	if n := len(r.rt.paneReads()); n != 4 {
		t.Fatalf("cycle 2: context reads = %d, want 4 (the wait, once)", n)
	}
	if warns := r.events(0, "fix.context_unknown"); len(warns) != 1 || !strings.Contains(warns[0].Text, "within 60s of its resume") {
		t.Fatalf("cycle 2: fix.context_unknown = %+v, want one warning naming the wait", warns)
	}

	r.toNextCycle(w, 2, headC) // resumed again, still no figure: read once
	if turn := r.turnNow(w.ID); turn.Cycle != 3 || turn.Run == "" {
		t.Fatalf("cycle 3's turn %+v, want its prompt at once, with no wait", turn)
	}
	if n := len(r.rt.paneReads()); n != 5 {
		t.Errorf("cycle 3: context reads = %d in all, want one more (5)", n)
	}
	if n := len(r.events(0, "fix.context_unknown")); n != 1 {
		t.Errorf("cycle 3: fix.context_unknown %d times, want still 1", n)
	}
	if l := r.loop(w.ID); l.ContextUnknown.IsZero() {
		t.Error("cycle 3: a miss without a wait forgot the warning")
	}

	p.set(30, true, false)
	r.toNextCycle(w, 3, headD) // a figure under the key: read once, the warning forgotten
	if n := len(r.rt.paneReads()); n != 6 {
		t.Errorf("cycle 4: context reads = %d in all, want 6", n)
	}
	if l := r.loop(w.ID); !l.ContextUnknown.IsZero() {
		t.Error("cycle 4: a figure read left the warning remembered")
	}

	p.set(0, false, false)
	r.toNextCycle(w, 4, headE) // no figure, nothing remembered: the wait again
	wait()
	if n := len(r.rt.paneReads()); n != 10 {
		t.Errorf("cycle 5: context reads = %d in all, want 4 more (10): the wait again", n)
	}
	if warns := r.events(0, "fix.context_unknown"); len(warns) != 2 || !strings.Contains(warns[1].Text, "within 60s of its resume") {
		t.Errorf("cycle 5: fix.context_unknown = %+v, want a second warning naming the wait", warns)
	}
	if compacts, freshes := r.fixerCounts(); compacts != 0 || freshes != 0 {
		t.Errorf("the check compacted (%d) or started fresh (%d)", compacts, freshes)
	}
}

// A fixer whose session was still live before the cycle (toReviewing's
// park did not take it) has drawn its status line long ago: a pane without
// a figure is read once, with no wait, and warns without naming one (the
// port of the engine's test of this name).
func TestALiveFixerIsReadOnce(t *testing.T) {
	r := newSettleRig(t)
	r.fixerContext(0, false, -1)
	r.rt.fixer.resumed = func(int) runtime.FixerResumed {
		return runtime.FixerResumed{Pane: "p_fix_1", Resumed: true, Live: true}
	}
	w := r.loopAtCycle2(3)
	if n := len(r.rt.paneReads()); n != 1 {
		t.Errorf("context reads = %d, want 1", n)
	}
	if turn := r.turnNow(w.ID); turn.Run != "r-fix-2" {
		t.Fatalf("the live fixer's turn %+v, want its prompt at once", turn)
	}
	warns := r.events(0, "fix.context_unknown")
	if len(warns) != 1 || !strings.Contains(warns[0].Text, "resumes it as it is") || strings.Contains(warns[0].Text, "within") {
		t.Fatalf("fix.context_unknown = %+v, want the warning without a wait", warns)
	}
}

// A restart of the factory daemon during the fixer's compaction compacts
// once (the reviewer's B1 on T4a.2b): the turn's record says /compact was
// sent before it is, so the restarted daemon never sends it again, and it
// sends no prompt into a pane that is still compacting: it reads the pane
// once a tick until its agent is idle, then reads the figure the
// compaction left and goes on (compacted, then the prompt, once).
func TestAFactoryRestartDuringTheCompactionCompactsOnce(t *testing.T) {
	r := newSettleRig(t)
	p := r.fixerContext(82, true, 31)
	r.rt.fixer.compactHang = true // the compaction runs until the restart cuts it
	w := r.loopAtCycle2(3)
	if turn := r.turnNow(w.ID); turn.Resume == nil || turn.Resume.Sent.IsZero() || turn.Resume.From != 82 {
		t.Fatalf("the turn record %+v, want /compact recorded as sent from 82%%", turn.Resume)
	}
	r.restart()
	p.set(50, true, true) // the restart cut the daemon's wait, not the agent's compaction
	r.clock.Add(r.e.fixLeaseFor() + time.Minute)
	r.fixTick()
	r.fixTick()
	if compacts, _ := r.fixerCounts(); compacts != 1 {
		t.Fatalf("%d compactions across the restart, want one", compacts)
	}
	if n := len(r.rt.fixerTurns()); n != 1 {
		t.Fatalf("%d turns: a prompt went into a pane that still compacts", n)
	}
	p.set(31, true, false)
	r.clock.Add(time.Minute)
	r.fixTick()
	if compacts, freshes := r.fixerCounts(); compacts != 1 || freshes != 0 {
		t.Fatalf("%d compactions, %d fresh starts, want the one compaction", compacts, freshes)
	}
	if n := len(r.rt.fixerTurns()); n != 2 {
		t.Fatalf("%d turns, want cycle 2's prompt once the pane was idle", n)
	}
	if evs := r.eventsWith("fix.compacted", "82% to 31%"); len(evs) != 1 {
		t.Fatalf("fix.compacted %+v, want one", r.events(0, "fix.compacted"))
	}
	if turn := r.turnNow(w.ID); turn.Context != "compacted 82% → 31%" || turn.Run != "r-fix-2" {
		t.Fatalf("the turn record says %q (run %s)", turn.Context, turn.Run)
	}
}

// A pause of the fixer's kind while its next cycle waits for the figure
// follows the turn's pause rule (the reviewer's B1 on T4a.2b, P2-3 of
// T4a.2): the cycle waits in phase fixing under its lease, reads nothing
// while the kind is paused, and the pause does not count toward the wait
// for the figure; the turn's own time starts at its prompt.
func TestAPauseDuringTheCompactionWaitsWithItsTimeStopped(t *testing.T) {
	r := newSettleRig(t)
	r.fixerContext(0, false, -1)
	w := r.loopAtCycle2(3)
	r.clock.Add(20 * time.Second)
	r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	r.tick() // the tick that finds the pause
	for range 8 {
		r.clock.Add(15 * time.Minute)
		r.tick()
	}
	if n := len(r.rt.paneReads()); n != 1 {
		t.Fatalf("context reads = %d during the pause, want the first alone", n)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkFixing || !got.Leased(r.clock.Now()) {
		t.Fatalf("during the pause the loop is %s, lease %q; want fixing under a lease that runs", got.Phase, got.LeaseHolder)
	}
	r.rt.setPaused("claude", nil)
	r.tick()
	r.clock.Add(20 * time.Second)
	r.tick()
	if evs := r.events(0, "fix.context_unknown"); len(evs) != 0 {
		t.Fatalf("fix.context_unknown %+v: the pause counted toward the wait", evs)
	}
	if turn := r.turnNow(w.ID); turn.State != turnResuming {
		t.Fatalf("the turn %+v, want it still waiting for the figure", turn)
	}
	r.clock.Add(fixContextAwait)
	r.tick()
	turn := r.turnNow(w.ID)
	if turn.Run != "r-fix-2" || !turn.Started.Equal(r.clock.Now()) {
		t.Fatalf("the turn %+v, want its prompt now and its time from it", turn)
	}
}

// The lane names a renewed fixer pane by its identity, never its env (the
// port of the engine's test of this name, whose park is the runtime's: a
// live fixer pane made as another identity is parked before the cycle,
// TestAFixerPaneOfAnotherIdentityIsParkedBeforeTheCycle in
// internal/factory/runtime): fix.pane_renewed at a next cycle's resume and
// at a loop's first start, which parks a fixer an earlier loop left.
func TestAFixerPaneOfAnotherIdentityIsParkedBeforeTheCycle(t *testing.T) {
	r := newSettleRig(t)
	r.rt.fixer.resumed = func(int) runtime.FixerResumed {
		return runtime.FixerResumed{Pane: "p_fix_new", Resumed: true, Renewed: true}
	}
	r.loopAtCycle2(3)
	evs := r.events(0, "fix.pane_renewed")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "fixer-app") || strings.Contains(evs[0].Text, "/state/gh") ||
		!strings.Contains(evs[0].Text, "cycle 2") {
		t.Fatalf("fix.pane_renewed = %+v, want one naming the identity, not the env", evs)
	}

	r = newSettleRig(t)
	r.rt.fixer.startRenewed = true
	r.fixerAtWork(r.fixes, shopPR)
	if evs := r.events(0, "fix.pane_renewed"); len(evs) != 1 || !strings.Contains(evs[0].Text, "fixer-app") {
		t.Fatalf("fix.pane_renewed at a first start = %+v, want one", evs)
	}
}

// A paused turn whose fix identity changed during its pause does not go on
// as the old identity (the reviewer's B5 on T4a.2b): the turn ends as
// failed, naming why and the identity to start a new loop as (a fresh
// fixer of a new `magnum fix` acts as it), with nothing sent to the old
// pane; the loop is held for you with its attention raised.
func TestAPausedTurnWhoseIdentityChangedDoesNotGoOnAsTheOld(t *testing.T) {
	r := newSettleRig(t)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	r.rt.endFixer(run, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
	r.tick()
	r.cfg.Identities = append(r.cfg.Identities, config.Identity{Name: "other-app", Kind: "app", Login: "other-app[bot]", AppID: 9, UserID: 97,
		TokenRepositories: []string{"shop"}})
	r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "other-app"
	r.restart() // the config change comes with a daemon restart
	r.rt.setPaused("claude", nil)
	r.clock.Add(r.e.fixLeaseFor() + time.Minute)
	r.fixTick()
	const why = "it cannot go on after its pause: its pane acts as fixer-app, and its fix identity is other-app now (the configuration " +
		"changed during the pause); `magnum fix` starts a new loop as other-app"
	if evs := r.eventsWith("fix.failed", why); len(evs) != 1 {
		t.Fatalf("fix.failed %+v, want the turn failed saying %q", r.events(0, "fix.failed"), why)
	}
	r.rt.mu.Lock()
	continues := slices.Clone(r.rt.fixer.continues)
	r.rt.mu.Unlock()
	if len(continues) != 0 {
		t.Fatalf("continue prompts %q went to the old identity's pane", continues)
	}
	if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
		t.Fatalf("the loop is %s, want held for you", got)
	}
	if a := r.reqs.attentions(t); len(a) != 1 || a[0].Cause != causeFailed {
		t.Fatalf("attention requests %+v", a)
	}
}

// A paused turn in a fix copy goes on in the env its pane was made with:
// the copy's (its PORT, its Redis offset), rendered again from its
// [[factory.repo]] as the claim renders it (turnCheckout), which the
// identity check of ContinueFixer compares the pane with (the reviewer's
// concern 2 on T4a.2c): a copy's env may set what tells an identity apart
// (GIT_AUTHOR_EMAIL, for a fixer whose identity sets none), and without
// it a pane made with it would be refused as another identity's.
func TestAPausedTurnInAFixCopyGoesOnInTheCopysEnv(t *testing.T) {
	r := newSettleRig(t)
	r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, config.FactoryRepo{Repo: "example/shop", CopyName: "shop-{n}",
		Env: map[string]string{"PORT": "30{n}0"}})
	r.copies.fix.claimed = FixCheckout{Name: "shop-2", Path: r.layout.FactoryCheckout("example/shop", 7), Number: 2, Head: headA, Port: 3020,
		Env: map[string]string{"PORT": "3020"}}
	_, run := r.fixerAtWork(r.fixes, shopPR)
	r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	r.rt.endFixer(run, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
	r.tick()
	r.rt.setPaused("claude", nil)
	r.tick()
	r.rt.mu.Lock()
	envs := slices.Clone(r.rt.fixer.continueEnvs)
	r.rt.mu.Unlock()
	if len(envs) != 1 || envs[0]["PORT"] != "3020" || envs[0]["MAGNUM_PUSH_BRANCH"] != "fix-totals" {
		t.Fatalf("the continues' envs %v, want one in the fix copy's env", envs)
	}
}

// A next cycle's fixer whose fix identity changed while the cycle waited
// before its prompt (a pause in state resuming, then a restart that
// brought the change of the watch's fix_identity) gets no prompt as the old
// identity (R-P3-1 of T4a.2b's review): PromptFixer refuses its pane
// (ErrFixerIdentity, nothing sent), and as no prompt went out the cycle has
// lost nothing, so the lane brings the fixer back again (resumeTurn: the
// old pane parked, the conversation resumed in a new pane as the identity
// now, fix.pane_renewed) in the env of the cycle's checkout, a fix copy's
// own after the restart too, and the cycle's prompt goes once to the
// renewed pane, with that env, and no fix.failed. The renewal is bounded
// (the reviewer's C2): a renewed pane refused again ends the turn as
// failed, naming both identities, with no second renewal. A restart that
// cut the record after the renewal acted (so only the record before it,
// Renewing, says it was asked: R3-P3-1 of T4a.2c's review) finds the
// renewed pane, whose prompt goes out; when that pane is refused too, it
// renews once more, that renewal's record says it acted, and the refusal
// after it fails the turn: one park per renewal that acted, never a loop.
func TestAResumedFixerWhoseIdentityChangedBeforeItsPromptIsRenewed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stale    bool // the renewed pane still acts as the old identity
		cut      bool // the renewal's record after it is not written, and the daemon restarts
		renewals int
	}{
		{name: "the renewed pane gets the prompt", renewals: 1},
		{name: "the renewed pane is refused again", stale: true, renewals: 1},
		{name: "a restart after the renewal finds the renewed pane", cut: true, renewals: 1},
		{name: "a restart after the renewal is refused again", stale: true, cut: true, renewals: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cut && os.Geteuid() == 0 {
				t.Skip("root writes through a read-only folder, so the record after the renewal is not cut")
			}
			r := newSettleRig(t)
			r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, config.FactoryRepo{Repo: "example/shop", CopyName: "shop-{n}",
				Env: map[string]string{"PORT": "30{n}0"}})
			r.copies.fix.claimed = FixCheckout{Name: "shop-2", Path: r.layout.FactoryCheckout("example/shop", 7), Number: 2, Head: headA, Port: 3020,
				Env: map[string]string{"PORT": "3020"}}
			p := r.fixerContext(0, false, -1) // no figure yet: cycle 2 waits for it before its prompt
			w := r.loopAtCycle2(3)
			r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
			r.tick() // the cycle waits out the pause in state resuming
			if turn := r.turnNow(w.ID); turn.State != turnResuming || turn.Resume == nil || turn.Resume.Paused.IsZero() {
				t.Fatalf("the turn %+v, want cycle 2 waiting out its pause before its prompt", turn)
			}
			r.cfg.Identities = append(r.cfg.Identities, config.Identity{Name: "other-app", Kind: "app", Login: "other-app[bot]", AppID: 9,
				UserID: 97, TokenRepositories: []string{"shop"}})
			r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "other-app"
			r.restart() // the config change comes with a daemon restart
			r.rt.setPaused("claude", nil)
			r.rt.mu.Lock()
			r.rt.fixer.renewStale = tc.stale
			r.rt.mu.Unlock()
			p.set(20, true, false)
			r.clock.Add(r.e.fixLeaseFor() + time.Minute) // the old daemon's lease runs out
			if tc.cut {
				dir := r.layout.FactoryPRWork("example/shop", 7)
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
				r.rt.mu.Lock()
				r.rt.fixer.resumed = func(n int) runtime.FixerResumed {
					if n == 1 { // the renewal parked and resumed the pane: no record after it
						if err := os.Chmod(dir, 0o500); err != nil {
							t.Error(err)
						}
					}
					return runtime.FixerResumed{Pane: "p_fix_resumed", Resumed: true}
				}
				r.rt.mu.Unlock()
				r.tick()
				if err := os.Chmod(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				r.restart()
				r.clock.Add(r.e.fixLeaseFor() + time.Minute)
			}
			r.fixTick()

			r.rt.mu.Lock()
			resumes, prompts, refused := slices.Clone(r.rt.fixer.resumes), slices.Clone(r.rt.fixer.prompts), slices.Clone(r.rt.fixer.refused)
			r.rt.mu.Unlock()
			if len(refused) == 0 || refused[0].Role.Identity != "other-app" {
				t.Fatalf("refused prompts %+v, want the old pane's refused", refused)
			}
			if len(resumes) != 1+tc.renewals {
				t.Fatalf("%d resumes, want the cycle's and %d renewals", len(resumes), tc.renewals)
			}
			for _, rs := range resumes[1:] {
				if rs.Role.Identity != "other-app" || rs.Env["PORT"] != "3020" || rs.Env["MAGNUM_PUSH_BRANCH"] != "fix-totals" {
					t.Fatalf("resumes %+v, want each renewal as other-app in the fix copy's env", resumes)
				}
			}
			evs := r.events(0, "fix.pane_renewed")
			if len(evs) != tc.renewals {
				t.Fatalf("fix.pane_renewed %+v, want %d", evs, tc.renewals)
			}
			for _, ev := range evs {
				if !strings.Contains(ev.Text, "cycle 2 runs the fixer in a new pane as other-app") {
					t.Fatalf("fix.pane_renewed %+v, want each renewal as other-app", evs)
				}
			}
			if tc.stale {
				if len(refused) != 1+tc.renewals || len(prompts) != 0 {
					t.Fatalf("%d prompts refused and %d sent, want each renewed pane refused too and nothing sent", len(refused), len(prompts))
				}
				const why = "its pane was renewed from fixer-app as other-app before cycle 2's prompt and still acts as another identity"
				if evs := r.eventsWith("fix.failed", why); len(evs) != 1 {
					t.Fatalf("fix.failed %+v, want the turn failed saying %q", r.events(0, "fix.failed"), why)
				}
				if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
					t.Fatalf("the loop is %s, want held for you", got)
				}
				return
			}
			if len(refused) != 1 || len(prompts) != 1 || prompts[0].Role.Identity != "other-app" || prompts[0].Cycle != 2 ||
				!maps.Equal(prompts[0].Env, resumes[1].Env) {
				t.Fatalf("prompts %+v (%d refused), want cycle 2's once, as other-app, in the renewal's env %v", prompts, len(refused), resumes[1].Env)
			}
			if n := len(r.events(0, "fix.failed")); n != 0 {
				t.Fatalf("fix.failed %+v: the renewal failed the turn", r.events(0, "fix.failed"))
			}
			if turn := r.turnNow(w.ID); turn.Run != "r-fix-2" || turn.State != turnRunning || turn.Identity != "other-app" {
				t.Fatalf("the turn %+v, want cycle 2's run at work as other-app", turn)
			}
			if evs := r.eventsWith("fix.start", "as other-app (run r-fix-2, cycle 2 of 3"); len(evs) != 1 {
				t.Fatalf("fix.start %+v, want cycle 2's as other-app", r.events(0, "fix.start"))
			}
		})
	}
}

// A renewal whose own resume waits (the drain, a hold such as the Mac's
// critical memory, a CLI logged out, a new pause) has not acted: the old
// pane is still there, so the next tick's prompt is refused again, and the
// renewal is tried again rather than failing the turn as a renewal that
// acted and was refused (R3-P3-1 of T4a.2c's review). The record before it
// acts says Renewing; only the record resumeTurn writes once ResumeFixer
// acted says Renewed, which a refusal fails on.
func TestARenewalWhoseResumeWaitsIsTriedAgain(t *testing.T) {
	r := newSettleRig(t)
	p := r.fixerContext(0, false, -1)
	w := r.loopAtCycle2(3)
	r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	r.tick() // the cycle waits out the pause in state resuming
	r.cfg.Identities = append(r.cfg.Identities, config.Identity{Name: "other-app", Kind: "app", Login: "other-app[bot]", AppID: 9,
		UserID: 97, TokenRepositories: []string{"shop"}})
	r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "other-app"
	r.restart() // the config change comes with a daemon restart
	r.rt.setPaused("claude", nil)
	p.set(20, true, false)
	waited := false
	r.rt.mu.Lock()
	r.rt.fixer.resumeWait = func(n int) error {
		if n == 1 && !waited { // the renewal's resume, once
			waited = true
			return &runtime.WaitError{Who: "memory", What: "the Mac's memory is critical"}
		}
		return nil
	}
	r.rt.mu.Unlock()
	r.clock.Add(r.e.fixLeaseFor() + time.Minute) // the old daemon's lease runs out
	r.fixTick()                                  // the prompt refused, the renewal's resume waits
	r.clock.Add(time.Minute)
	r.fixTick() // refused again: the renewal is tried again, and the prompt goes out
	r.clock.Add(time.Minute)
	r.fixTick()

	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("fix.failed %+v: a renewal whose resume waited failed the turn", evs)
	}
	if evs := r.events(0, "fix.pane_renewed"); len(evs) != 1 || !strings.Contains(evs[0].Text, "cycle 2 runs the fixer in a new pane as other-app") {
		t.Fatalf("fix.pane_renewed %+v, want one renewal as other-app", evs)
	}
	r.rt.mu.Lock()
	prompts := slices.Clone(r.rt.fixer.prompts)
	r.rt.mu.Unlock()
	if len(prompts) != 1 || prompts[0].Role.Identity != "other-app" || prompts[0].Cycle != 2 {
		t.Fatalf("prompts %+v, want cycle 2's once, as other-app", prompts)
	}
	if turn := r.turnNow(w.ID); turn.State != turnRunning || turn.Identity != "other-app" {
		t.Fatalf("the turn %+v (phase %s), want cycle 2 at work as other-app", turn, r.work(w.ID).Phase)
	}
}

// A PR retargeted between two cycles (a stacked PR whose base merged)
// keeps its old base in the pane env of a fixer pane made before, but the
// push line names the PR's base as the cycle reads it in magnum's registry,
// which `magnum push` takes over the pane's, so the fixer's merge of the
// new base is pushed (the port of the engine's test of this name).
func TestAnAppFixersPushLineNamesThePRsBaseOfTheCycle(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	r.fixes.mu.Lock()
	fp := r.fixes.prs[shopPR]
	fp.BaseRef = "release"
	r.fixes.prs[shopPR] = fp
	r.fixes.mu.Unlock()
	r.toNextCycle(w, 1, headB)
	r.rt.mu.Lock()
	prompts := slices.Clone(r.rt.fixer.prompts)
	r.rt.mu.Unlock()
	want := agents.PushLine(r.layout.Binary(), r.layout.FactoryCheckout("example/shop", 7), "release")
	if len(prompts) != 1 || prompts[0].Input.PushCommand != want {
		t.Fatalf("cycle 2's prompts %+v, want the push line %q", prompts, want)
	}
}
