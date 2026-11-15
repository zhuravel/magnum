package factory

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// localFixRig is a settle rig whose daemon runs a fix cycle's local rounds
// (DECISIONS "A fix cycle's local rounds"): its local reviewer answers each
// round as review says, its review candidate is this build's, and its git
// answers the checkout's HEAD (the rig's head) and the fix's diff (diff,
// the lines git's diff -U0 prints).
type localFixRig struct {
	*settleRig
	review *fakeReviewer
	magnum *fakeMagnum
	mu     sync.Mutex
	diff   string
	diffs  int
}

// newLocalFixRig builds the rig; its reviewer's rounds end as answers say,
// the last one for every round after.
func newLocalFixRig(t *testing.T, answers ...func(evalrun.LocalCase) evalrun.LocalResult) *localFixRig {
	t.Helper()
	lr := &localFixRig{review: &fakeReviewer{answers: answers}, magnum: &fakeMagnum{posted: map[PRRef][]PostedRound{}}}
	lr.diff = smallDiff(5)
	git := gitx.New(&execx.Fake{Rules: []execx.Rule{{Prefix: []string{"git"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		switch {
		case slices.Contains(c.Args, "rev-parse"):
			lr.settleRig.mu.Lock()
			defer lr.settleRig.mu.Unlock()
			return execx.Result{Stdout: []byte(lr.settleRig.head + "\n")}, nil
		case slices.Contains(c.Args, "diff"):
			lr.mu.Lock()
			defer lr.mu.Unlock()
			lr.diffs++
			return execx.Result{Stdout: []byte(lr.diff)}, nil
		}
		return execx.Result{}, fmt.Errorf("the fix lane's local review runs no git %v", c.Args)
	}}}})
	lr.settleRig = newSettleRig(t, func(d *Deps) {
		d.Git = git
		d.Review = lr.review
		d.Magnum = lr.magnum
		dir, err := WriteReviewCandidate(d.Layout)
		if err != nil {
			t.Fatal(err)
		}
		d.ReviewCandidate = dir
	})
	return lr
}

// smallDiff is git's diff -U0 of a fix that changes n code lines of
// app/models/offer.rb.
func smallDiff(n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/app/models/offer.rb b/app/models/offer.rb\nindex 1111111..2222222 100644\n--- a/app/models/offer.rb\n"+
		"+++ b/app/models/offer.rb\n@@ -40,0 +41,%d @@\n", n)
	for i := range n {
		fmt.Fprintf(&b, "+  total = total + %d\n", i)
	}
	return b.String()
}

// cleanRound is a local round that found nothing.
func cleanRound(evalrun.LocalCase) evalrun.LocalResult {
	return evalrun.LocalResult{Outcome: pipeline.OutcomeDryRun, Verdict: store.VerdictClean}
}

// blockingRound is a local round with one finding of severity sev at
// app/models/offer.rb:line, and the judge's verdict.
func blockingRound(sev string, line int, verdict string) func(evalrun.LocalCase) evalrun.LocalResult {
	return func(evalrun.LocalCase) evalrun.LocalResult {
		res := evalrun.LocalResult{Outcome: pipeline.OutcomeDryRun, Verdict: verdict,
			Findings: []evalrun.LocalFinding{{Severity: sev, Title: "the total skips the last item", Path: "app/models/offer.rb", Line: line}}}
		switch sev {
		case "P1":
			res.Counts[1] = 1
		case "P2":
			res.Counts[2] = 1
		default:
			res.Counts[3] = 1
		}
		return res
	}
}

// heldTurn ends the fixer's held turn run of PR work w with commit as the
// checkout's HEAD (the fixer committed, pushed nothing) and a report, and
// runs the lane: its local review starts.
func (r *localFixRig) heldTurn(run, commit string) {
	r.t.Helper()
	r.settleRig.mu.Lock()
	r.head = commit
	r.settleRig.mu.Unlock()
	r.report(run, []string{commit[:7]})
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
}

// pushTurn ends the cycle's push turn of PR work w (its current run) with a
// push of head, which GitHub then shows, and runs the lane: the settle and
// the re-review's request.
func (r *localFixRig) pushTurn(w registry.PRWork, head string) {
	r.t.Helper()
	_, run := r.turnOf(w.ID)
	r.report(run, []string{head[:7]})
	r.setPRHead(head, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
}

// continues are the texts of the fixer's later turns of a cycle.
func (r *localFixRig) continues() []string {
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	return slices.Clone(r.rt.fixer.continues)
}

// reReviewAsk is the payload of the lane's one request for magnum's
// re-review, which must have been written.
func (r *localFixRig) reReviewAsk() reviewAsk {
	r.t.Helper()
	r.reqs.mu.Lock()
	defer r.reqs.mu.Unlock()
	var out []reviewAsk
	for _, q := range r.reqs.reqs {
		if q.kind != "review" {
			continue
		}
		var a reviewAsk
		if err := json.Unmarshal([]byte(q.payload), &a); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, a)
	}
	if len(out) != 1 {
		r.t.Fatalf("re-review requests %+v, want one", out)
	}
	return out[0]
}

// reviewAsk is a re-review request's payload as the test reads it.
type reviewAsk struct {
	FixRef     *fixwork.FixRef     `json:"fix_ref"`
	LocalRound *fixwork.LocalRound `json:"local_round"`
}

// workCycles are PR work id's local rounds in the registry.
func (r *localFixRig) workCycles(id int64) []registry.Cycle {
	r.t.Helper()
	cs, err := r.reg.WorkCycles(r.ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return cs
}

// A fix of a P2 runs a local round on the fixer's commits before they go
// out: the fixer's first turn is held (its prompt names no push line), its
// end runs magnum's review on the commits from the PR's head to the
// fixer's in the fix checkout, a review cycle of the PR work, while GitHub
// still shows the head the cycle fixes; the clean round prompts the same
// fixer to push (a new run that goes on from the held one), and only that
// turn's push reaches magnum's re-review, whose request names the round
// (its cycle, the head it reviewed, its judge prompt's hash). A held turn
// that pushes anyway fails the loop.
func TestAP2FixRunsALocalRoundBeforeThePush(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	if starts := r.rt.fixerStarts(); len(starts) != 1 || !starts[0].Input.HoldPush {
		t.Fatalf("starts %+v, want the cycle's first turn held before its push", starts)
	}
	r.heldTurn(run, headB)
	calls := r.review.calls()
	if len(calls) != 1 {
		t.Fatalf("local rounds %d, want one before the push", len(calls))
	}
	c := calls[0]
	if c.Work != w.ID || c.TaskID != 0 || c.BaseSHA != headA || c.HeadSHA != headB || c.Checkout != r.layout.FactoryCheckout("example/shop", 7) ||
		!strings.HasPrefix(c.ScratchRoot, r.layout.FactoryPRWork("example/shop", 7)) || c.Repo != "example/shop" || len(c.Roles) == 0 {
		t.Fatalf("the local round's case %+v: want the fixer's commits %s..%s in the fix checkout, of PR work %d", c, headA[:7], headB[:7], w.ID)
	}
	if strings.Contains(c.Body+c.Title, "the total") {
		t.Fatalf("the round's description carries PR text: %q", c.Body)
	}
	if r.gh.head != headA {
		t.Fatalf("GitHub shows %s at the local round, want the head the cycle fixes", r.gh.head[:7])
	}
	cs := r.workCycles(w.ID)
	if len(cs) != 1 || cs[0].HeadBefore != headB || cs[0].HeadAfter != headB || cs[0].Exit != registry.ExitClean || cs[0].SkillHash == "" {
		t.Fatalf("the work's local rounds %+v, want one ended clean at %s", cs, headB[:7])
	}
	conts := r.continues()
	if len(conts) != 1 || !strings.Contains(conts[0], "found them clean") || !strings.Contains(conts[0], "push once with `") {
		t.Fatalf("the cycle's later turns %q, want the push", conts)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkFixing {
		t.Fatalf("the loop is %s while its fixer pushes, want fixing", got.Phase)
	}
	if len(r.reqs.reqs) != 0 {
		t.Fatalf("requests %+v before the push", r.reqs.reqs)
	}
	r.pushTurn(w, headB)
	ask := r.reReviewAsk()
	if ask.FixRef == nil || ask.FixRef.Head != headB || ask.LocalRound == nil || ask.LocalRound.Cycle != cs[0].ID || ask.LocalRound.SHA != headB ||
		ask.LocalRound.PromptHash == "" {
		t.Fatalf("the re-review's request %+v (local round %+v), want the push of %s with its local round", ask.FixRef, ask.LocalRound, headB[:7])
	}

	// A held turn that pushes anyway fails the loop: no round reviewed what went out.
	p := newLocalFixRig(t, cleanRound)
	pw, prun := p.fixerAtWork(p.fixes, shopPR)
	p.setPRHead(headB, nil)
	p.heldTurn(prun, headB)
	if n := len(p.review.calls()); n != 0 {
		t.Fatalf("%d local rounds of a push that went out", n)
	}
	if got := p.work(pw.ID); got.Phase != registry.PRWorkHeld || len(p.eventsWith("fix.failed", "before the factory's local review")) != 1 {
		t.Fatalf("the loop of a held turn that pushed is %s, failed %v", got.Phase, p.events(0, "fix.failed"))
	}
}

// A small fix that answers only P3 findings skips the local round: magnum's
// review it fixes posted P3s alone, kept nothing open, no other reviewer's
// item was handed, and the fix changes at most 40 code lines; the fixer
// pushes at once, and the re-review's request names no local round (Q1).
// The same review with a fix of 41 lines runs the round.
func TestASmallP3OnlyFixSkipsTheLocalRound(t *testing.T) {
	for _, tc := range []struct {
		lines int
		skips bool
	}{{40, true}, {41, false}} {
		t.Run(fmt.Sprintf("%d lines", tc.lines), func(t *testing.T) {
			r := newLocalFixRig(t, cleanRound)
			r.fixes.mu.Lock()
			fp := r.fixes.prs[shopPR]
			fp.Review.Counts, fp.Review.Event, fp.Review.Verdict = [4]int{0, 0, 0, 2}, "COMMENT", store.VerdictNonBlocking
			r.fixes.prs[shopPR] = fp
			r.fixes.mu.Unlock()
			r.diff = smallDiff(tc.lines)
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.heldTurn(run, headB)
			if n := len(r.review.calls()); (n == 0) != tc.skips {
				t.Fatalf("%d local rounds of a P3 fix of %d lines, want a skip %v", n, tc.lines, tc.skips)
			}
			if !tc.skips {
				return
			}
			if evs := r.eventsWith("fix.local_skipped", "changes 40 code lines (at most 40)"); len(evs) != 1 {
				t.Fatalf("fix.local_skipped %+v", r.events(0, "fix.local_skipped"))
			}
			if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "skipped its local review") {
				t.Fatalf("the cycle's later turns %q, want the push", conts)
			}
			r.pushTurn(w, headB)
			if ask := r.reReviewAsk(); ask.LocalRound != nil {
				t.Fatalf("the skipped cycle's request names local round %+v", ask.LocalRound)
			}
		})
	}
}

// A cycle runs at most two local rounds: a first that blocks hands its
// findings to the same fixer for a held fix (review-<n>.json in the PR
// work's folder), a second reviews that fix, and a second that blocks too
// is the cap: no third round, the cap's safe stop pushes. One cycle counts
// once however many turns its rounds took (Q2): each later turn goes on
// from the run before it, marked continued, and the loop's record counts
// one turn.
func TestAtMostTwoLocalRoundsPerCycle(t *testing.T) {
	r := newLocalFixRig(t, blockingRound("P2", 42, store.VerdictNonBlocking), blockingRound("P2", 50, store.VerdictNonBlocking), cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	conts := r.continues()
	if len(conts) != 1 || !strings.Contains(conts[0], "review-1.json") || !strings.Contains(conts[0], "push nothing") {
		t.Fatalf("after round 1 the cycle's later turns %q, want the held fix of its findings", conts)
	}
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC)
	calls := r.review.calls()
	if len(calls) != 2 || calls[1].HeadSHA != headC || calls[1].BaseSHA != headA {
		t.Fatalf("local rounds %d (%+v), want the second on %s", len(calls), calls, headC[:7])
	}
	if slices.Contains(calls[1].Roles, "claude-simplify") {
		t.Errorf("round 2 runs %v, want later_without left out", calls[1].Roles)
	}
	cs := r.workCycles(w.ID)
	if len(cs) != 2 || cs[0].Exit != "" || cs[1].Exit != registry.ExitCap {
		t.Fatalf("the work's local rounds %+v, want round 1 going on and round 2 at the cap", cs)
	}
	conts = r.continues()
	if len(conts) != 2 || !strings.Contains(conts[1], "at its cap") || !strings.Contains(conts[1], "push once with `") {
		t.Fatalf("after round 2 the cycle's later turns %q, want the safe stop's push", conts)
	}
	_, run3 := r.turnOf(w.ID)
	r.rt.mu.Lock()
	marked := slices.Clone(r.rt.fixer.marked)
	r.rt.mu.Unlock()
	if !slices.Equal(marked, []string{run, run2}) {
		t.Fatalf("runs marked continued %v, want the cycle's two earlier turns %v (its last %s unmarked)", marked, []string{run, run2}, run3)
	}
	if l := r.loop(w.ID); l.Runs != 1 || l.Counts.Cycle != 1 || l.Counts.loops() != 1 {
		t.Fatalf("the loop's record counts %d turns, %+v; want the one cycle once", l.Runs, l.Counts)
	}
	r.pushTurn(w, headC)
	if n := len(r.review.calls()); n != 2 {
		t.Fatalf("%d local rounds, want two at most", n)
	}
	if l := r.loop(w.ID); l.Counts.Pushes != 1 || l.Counts.Commits != 1 || l.Runs != 1 {
		t.Fatalf("after the push the loop's record counts %+v, %d turns; want one push of the one cycle", l.Counts, l.Runs)
	}
}

// At the cycle's cap a safe stop (no P0 or P1, a verdict that does not
// block, cap_go_on above 0) pushes, and the re-review's request names the
// cap's round (Q1: magnum then reviews in full with it as the prior
// round); an unsafe stop (a P1 left) needs you, its commits unpushed, with
// no push turn and no request. cap_go_on = 0 makes every stop unsafe.
func TestASafeStopPushesAndAnUnsafeStopNeedsYou(t *testing.T) {
	for _, tc := range []struct {
		name   string
		last   func(evalrun.LocalCase) evalrun.LocalResult
		goOns  int
		pushes bool
		why    string
	}{
		{"a P2 left: safe", blockingRound("P2", 50, store.VerdictNonBlocking), 2, true, ""},
		{"a P1 left: unsafe", blockingRound("P1", 50, store.VerdictBlocking), 2, false, "a P0 or P1 is open"},
		{"cap_go_on = 0", blockingRound("P2", 50, store.VerdictNonBlocking), 0, false, "cap_go_on is 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLocalFixRig(t, blockingRound("P2", 42, store.VerdictNonBlocking), tc.last)
			r.cfg.Factory.LocalReview.CapGoOn = tc.goOns
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.heldTurn(run, headB)
			_, run2 := r.turnOf(w.ID)
			r.heldTurn(run2, headC)
			cs := r.workCycles(w.ID)
			if len(cs) != 2 || cs[1].Exit != registry.ExitCap {
				t.Fatalf("the work's local rounds %+v, want the second at the cap", cs)
			}
			conts := r.continues()
			if !tc.pushes {
				if len(conts) != 1 {
					t.Fatalf("an unsafe stop's later turns %q, want the held fix alone", conts)
				}
				got := r.work(w.ID)
				evs := r.eventsWith("fix.needs_you", "still blocks at its cap")
				if got.Phase != registry.PRWorkHeld || len(evs) != 1 || !strings.Contains(evs[0].Text, tc.why) ||
					!strings.Contains(evs[0].Text, "not pushed") {
					t.Fatalf("an unsafe stop: %s, needs you %+v; want held, naming %q", got.Phase, r.events(0, "fix.needs_you"), tc.why)
				}
				if len(r.reqs.reqs) != 1 || r.reqs.reqs[0].kind != fixwork.ReqFixAttention {
					t.Fatalf("requests %+v, want the attention alone", r.reqs.reqs)
				}
				return
			}
			if len(conts) != 2 || !strings.Contains(conts[1], "none a P0 or P1") {
				t.Fatalf("a safe stop's later turns %q, want its push", conts)
			}
			r.pushTurn(w, headC)
			if ask := r.reReviewAsk(); ask.LocalRound == nil || ask.LocalRound.Cycle != cs[1].ID || ask.LocalRound.SHA != headC {
				t.Fatalf("the safe stop's request names %+v, want the cap's round %d at %s", ask.LocalRound, cs[1].ID, headC[:7])
			}
			// The safe stop's push is settled where every fixer's push is,
			// GitHub's confirmation of it (T4b's push hook sits there: item 4).
			if evs := r.eventsWith("fix.pushed", "the head is "+headC[:7]); len(evs) != 1 {
				t.Fatalf("the safe stop's push: fix.pushed %+v, want its confirmation at %s", r.events(0, "fix.pushed"), headC[:7])
			}
		})
	}
}

// A fix cycle's local round runs at the lowest priority, behind a task's
// heavy stage: while a task's local review holds the one heavy slot the
// fix's round waits, naming it, and runs once the slot is free; a free
// slot a task waited for at the tick's start goes to the task, never to
// the fix.
func TestAFixLocalRoundWaitsBehindATasksHeavyStage(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.stage(config.FactoryStageReview, idleStage) // the task's local review holds its slot and runs nothing of its own here
	task := r.task("PR-12430", registry.TaskActive, "local_review")
	release, ok := r.e.heavy(r.ctx, task, heavyReview)
	if !ok {
		t.Fatal("the task took no heavy slot")
	}
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	if n := len(r.review.calls()); n != 0 {
		t.Fatalf("%d local rounds while the task's local review holds the slot", n)
	}
	if evs := r.eventsWith("fix.waits", "heavy: PR-12430's local review runs"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the wait naming the task's heavy stage", r.events(0, "fix.waits"))
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkLocalReview {
		t.Fatalf("the waiting loop is %s, want local_review", got.Phase)
	}
	release()
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) {
		u.Set("waits_who", "heavy")
		u.Set("waits_what", "PR-12431's local review runs")
	}); err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	if n := len(r.review.calls()); n != 0 {
		t.Fatalf("%d local rounds while a task waits for the slot", n)
	}
	if evs := r.eventsWith("fix.waits", "a task waits for a heavy slot"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the wait behind the task", r.events(0, "fix.waits"))
	}
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) {
		u.Set("waits_who", "")
		u.Set("waits_what", "")
	}); err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	if n := len(r.review.calls()); n != 1 {
		t.Fatalf("%d local rounds once the slot is free, want one", n)
	}
}

// [factory] fix_local_review = false runs no local round (Q3): the fixer's
// first turn is not held, it pushes, and the re-review's request names no
// local round.
func TestTheKeyOffRunsNoLocalRound(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.cfg.Factory.FixLocalReview = false
	w, run := r.fixerAtWork(r.fixes, shopPR)
	if starts := r.rt.fixerStarts(); len(starts) != 1 || starts[0].Input.HoldPush {
		t.Fatalf("starts %+v, want the turn pushing as before", starts)
	}
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.settleRig.mu.Lock()
	r.head = headB
	r.settleRig.mu.Unlock()
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if n := len(r.review.calls()); n != 0 {
		t.Fatalf("%d local rounds with the key off", n)
	}
	if ask := r.reReviewAsk(); ask.LocalRound != nil || ask.FixRef == nil || ask.FixRef.Head != headB {
		t.Fatalf("the request %+v names local round %+v, want the push alone", ask.FixRef, ask.LocalRound)
	}
	if t2, ok, _ := r.e.readTurn(r.work(w.ID)); !ok || t2.Local != nil {
		t.Fatalf("the turn's record %+v keeps a local review", t2.Local)
	}
}

// Only a cycle that fixes magnum's review runs local rounds (DECISIONS "A
// fix cycle's local rounds", item 4 of T5a's brief): a CI fix's cycle
// (its push answers a red check, as the engine's CI fix ran no local round)
// and a merge of the parent alone push as before, their prompts not held
// and their turns with no local review; a review's fix is held, and so is
// no cycle with the key off.
func TestACIFixsCycleRunsNoLocalRound(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	for _, tc := range []struct {
		name string
		in   agents.FixPromptInput
		held bool
	}{
		{"a review's fix", agents.FixPromptInput{ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-1"}, true},
		{"a CI fix", agents.FixPromptInput{CIOnly: true, CIFile: "/ci/ci-failures.json"}, false},
		{"a merge of the parent alone", agents.FixPromptInput{MergeOnly: true}, false},
	} {
		in, local := r.e.holdInput(tc.in, headA)
		if in.HoldPush != tc.held || (local != nil) != tc.held || (local != nil && (local.Base != headA || !local.holds())) {
			t.Errorf("%s: held %v, local review %+v; want held %v", tc.name, in.HoldPush, local, tc.held)
		}
	}
	r.cfg.Factory.FixLocalReview = false
	if in, local := r.e.holdInput(agents.FixPromptInput{}, headA); in.HoldPush || local != nil {
		t.Errorf("with the key off: held %v, local review %+v", in.HoldPush, local)
	}
}
