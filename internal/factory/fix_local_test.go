package factory

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
// the lines git's diff -U0 prints) and its status (status, the lines git
// status --porcelain prints: none, a clean checkout, unless a test says).
type localFixRig struct {
	*settleRig
	review *fakeReviewer
	magnum *fakeMagnum
	mu     sync.Mutex
	diff   string
	diffs  int
	status string
}

// setStatus makes git status answer lines (porcelain), "" for a clean
// checkout.
func (r *localFixRig) setStatus(lines string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = lines
}

// newLocalFixRig builds the rig; its reviewer's rounds end as answers say,
// the last one for every round after.
func newLocalFixRig(t *testing.T, answers ...func(evalrun.LocalCase) evalrun.LocalResult) *localFixRig {
	t.Helper()
	lr := &localFixRig{review: &fakeReviewer{answers: answers}, magnum: &fakeMagnum{posted: map[PRRef][]PostedRound{}}}
	lr.settleRig = newSettleRig(t, lr.wire(t))
	return lr
}

// wire is the Deps edit that gives a settle rig's daemon r's local rounds:
// its git answers the checkout's HEAD (the head of r.settleRig, which the
// caller sets once the settle rig is built) and the fix's diff (a fix of 5
// code lines unless a test changes it), its local reviewer and magnum's
// posted rounds are r's, and its review candidate is this build's.
func (r *localFixRig) wire(t *testing.T) func(d *Deps) {
	t.Helper()
	r.diff = smallDiff(5)
	git := gitx.New(&execx.Fake{Rules: []execx.Rule{{Prefix: []string{"git"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		switch {
		case slices.Contains(c.Args, "--git-path"): // nothing in progress (gitx.InProgress: one path per operation's file)
			return execx.Result{Stdout: []byte(strings.Repeat("/nonexistent/in-progress\n", 5))}, nil
		case slices.Contains(c.Args, "status"): // a clean checkout, unless a test says
			r.mu.Lock()
			defer r.mu.Unlock()
			return execx.Result{Stdout: []byte(r.status)}, nil
		case slices.Contains(c.Args, "rev-parse"):
			r.settleRig.mu.Lock()
			defer r.settleRig.mu.Unlock()
			return execx.Result{Stdout: []byte(r.settleRig.head + "\n")}, nil
		case slices.Contains(c.Args, "diff"):
			r.mu.Lock()
			defer r.mu.Unlock()
			r.diffs++
			return execx.Result{Stdout: []byte(r.diff)}, nil
		}
		return execx.Result{}, fmt.Errorf("the fix lane's local review runs no git %v", c.Args)
	}}}})
	return func(d *Deps) {
		d.Git = git
		d.Review = r.review
		d.Magnum = r.magnum
		dir, err := WriteReviewCandidate(d.Layout)
		if err != nil {
			t.Fatal(err)
		}
		d.ReviewCandidate = dir
	}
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
	// the held prompt named no reply line (fix.md's HoldPush): the push turn's names it (T5a's review, P3-1)
	if !strings.Contains(conts[0], " fix-reply --comment <comment id>` (in a review thread) or `") ||
		!strings.Contains(conts[0], " fix-reply --issue` (a PR comment), the reply on standard input, never with `gh`") {
		t.Fatalf("the push turn's prompt %q names no reply line", conts[0])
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
	// "push nothing, post no reply" is the words evidence.sh's Fixer trial reads a held run's prompt by (its HELD)
	if len(conts) != 1 || !strings.Contains(conts[0], "review-1.json") || !strings.Contains(conts[0], "push nothing, post no reply") {
		t.Fatalf("after round 1 the cycle's later turns %q, want the held fix of its findings", conts)
	}
	// the format the settle reads a local entry by (fixwork.ReadLocalEntry), which the guard checks against the file
	if !strings.Contains(conts[0], "In your reports name a finding of that file as `<id> <severity> <path>:<line>` (`F1 P2 "+
		"app/models/offer.rb:19`), exactly as the file gives them") {
		t.Fatalf("the held turn's prompt %q names no format of a local entry", conts[0])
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

// A blocking round whose findings the fixer then committed nothing on is
// the cycle's cap: no second round of the same head, its cycle closes at
// the cap, and its safe stop pushes.
func TestALocalRoundTheFixerCommittedNothingOnIsTheCap(t *testing.T) {
	r := newLocalFixRig(t, blockingRound("P2", 42, store.VerdictNonBlocking))
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headB)
	if n := len(r.review.calls()); n != 1 {
		t.Fatalf("%d local rounds, want none of a head reviewed already", n)
	}
	if cs := r.workCycles(w.ID); len(cs) != 1 || cs[0].Exit != registry.ExitCap {
		t.Fatalf("the work's local rounds %+v, want round 1 closed at the cap", cs)
	}
	if conts := r.continues(); len(conts) != 2 || !strings.Contains(conts[1], "the fixer committed nothing on its findings") {
		t.Fatalf("the cycle's later turns %q, want the safe stop's push", conts)
	}
}

// A restart during a fix cycle's local round runs the round again in its
// cycle: the daemon's stop ends the round with nothing written, and the
// next daemon, once it took the loop's lease, launches it again in the same
// review cycle of the PR work, then goes on from its result to the push.
func TestARestartDuringALocalRoundRunsItAgainInItsCycle(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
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
	if got := r.work(w.ID); got.Phase != registry.PRWorkLocalReview {
		t.Fatalf("the loop is %s while its local round runs, want local_review", got.Phase)
	}
	// The round's review call is made off the loop: wait for it before the restart cuts it.
	waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
	r.restart()
	r.review.mu.Lock()
	r.review.block = nil
	r.review.mu.Unlock()
	r.clock.Add(r.e.fixLeaseFor() + time.Minute) // the stopped daemon's lease runs out
	r.fixTick()
	if n := len(r.review.calls()); n != 2 {
		t.Fatalf("%d local rounds, want the cut one and its run again", n)
	}
	if cs := r.workCycles(w.ID); len(cs) != 1 || cs[0].Exit != registry.ExitClean {
		t.Fatalf("the work's local rounds %+v, want the one cycle, ended clean by its run again", cs)
	}
	if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "found them clean") {
		t.Fatalf("the cycle's later turns %q, want the push", conts)
	}
}

// You stopping a loop whose local round runs ends that round, nothing of it
// read (it writes no result), and closes its review cycle as the
// operator's end once the round ended (the next tick: a refusal it ends
// with stands, TestAStopOfTheLoopKeepsItsRoundsRefusal).
func TestAStopOfTheLoopEndsItsLocalRound(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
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
	// the stop cuts a running round, never one it drains before its start
	waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
	if _, err := r.e.stopFix(r.ctx, shopPR); err != nil {
		t.Fatal(err)
	}
	r.e.waitBackground()
	r.tick()
	if cs := r.workCycles(w.ID); len(cs) != 1 || cs[0].Exit != registry.ExitOperator || cs[0].Ended.IsZero() {
		t.Fatalf("the stopped loop's local rounds %+v, want its round ended by you", cs)
	}
	if _, ok, err := readRoundResult(r.e.workDir(w), cs0(r, w).N); err != nil || ok {
		t.Fatalf("the stopped round left a result (%v, %v)", ok, err)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		t.Fatalf("the stopped loop is %s, want idle", got.Phase)
	}
}

// A round your stop cut that ends refused (evalrun's read of its Codex
// sessions at its end, which a refusal wins over the stop) is not dropped
// (the T6 fix-1 review's P2-2): its result is written, the tick marks the
// PR's work for Codex from it before it ends the round's cycle as yours,
// and magnum is asked to flag the PR, so no later loop runs Codex on it.
func TestAStopOfTheLoopKeepsItsRoundsRefusal(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	ending := make(chan struct{}) // the round's end after the stop: its agents closed, its sessions read
	r.review.mu.Lock()
	r.review.block = make(chan struct{})
	r.review.stopped = func(c evalrun.LocalCase) evalrun.LocalResult {
		<-ending
		return refusedRound(c)
	}
	r.review.mu.Unlock()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.settleRig.mu.Lock()
	r.head = headB
	r.settleRig.mu.Unlock()
	r.report(run, []string{headB[:7]})
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.tick() // the round launches, and waits
	// The round runs off the loop: a stop before it reaches the reviewer
	// drains it unrun (launchFixRound: its last check meets the cancelled
	// context), so no refusal is written. The stop this test makes cuts a
	// running round.
	waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
	if _, err := r.e.stopFix(r.ctx, shopPR); err != nil {
		t.Fatal(err)
	}
	r.tick() // the round still ends
	if cs := r.workCycles(w.ID); len(cs) != 1 || !cs[0].Ended.IsZero() || r.work(w.ID).CodexMark != nil {
		t.Fatalf("the stopped loop's local rounds %+v, want its cycle open, unmarked, while its round still ends", cs)
	}
	close(ending)
	r.e.waitBackground()
	r.tick()
	m := r.work(w.ID).CodexMark
	if m == nil || m.Kind != config.KindCodex || m.Role != "codex-judge" || m.Run != "r-local-1" || m.Head != headB {
		t.Fatalf("the factory's mark %+v, want codex-judge's refused run r-local-1 at %s", m, headB[:7])
	}
	if cs := r.workCycles(w.ID); len(cs) != 1 || cs[0].Exit != registry.ExitOperator || cs[0].Ended.IsZero() {
		t.Fatalf("the stopped loop's local rounds %+v, want its round ended by you once marked", cs)
	}
	if reqs := r.codexRequests(); len(reqs) != 1 || reqs[0].Run != "r-local-1" || reqs[0].Clear {
		t.Fatalf("codex-flag requests %+v, want one naming the refused run", reqs)
	}
}

// A fix cycle's local round whose Codex sessions could not be read for a
// refusal at its end (evalrun's RefusalUnknown) is never clean and never
// runs again on Codex by itself (the T6 fix-1 review's P3-6): the loop
// stops needing you after that one round, the fixer's commits unpushed.
func TestAFixRoundWhoseRefusalIsUnknownStopsTheLoop(t *testing.T) {
	unknown := func(evalrun.LocalCase) evalrun.LocalResult {
		return evalrun.LocalResult{Outcome: pipeline.OutcomeError, RefusalUnknown: "database is locked",
			Error: "whether Codex refused the round cannot be read: database is locked"}
	}
	r := newLocalFixRig(t, unknown, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	r.fixTick()
	if calls := r.review.calls(); len(calls) != 1 {
		t.Fatalf("local rounds %d, want the one", len(calls))
	}
	if evs := r.eventsWith("fix.needs_you", "whether Codex refused round 1 of the fix's local review cannot be read"); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want the stop naming the unknown refusal", r.events(0, "fix.needs_you"))
	}
	if cs := r.workCycles(w.ID); len(cs) != 1 || cs[0].Exit != registry.ExitUnavailable {
		t.Fatalf("the loop's local rounds %+v, want the one, unavailable", cs)
	}
	if conts := r.continues(); len(conts) != 0 {
		t.Fatalf("the cycle's later turns %q, want none: nothing is pushed", conts)
	}
}

// cs0 is PR work w's first local round.
func cs0(r *localFixRig, w registry.PRWork) registry.Cycle {
	r.t.Helper()
	cs := r.workCycles(w.ID)
	if len(cs) == 0 {
		r.t.Fatal("no local round")
	}
	return cs[0]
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

// reReviewed ends magnum's re-review of PR work w's push of head as posted,
// with its posted round's findings (posted: magnum's rows of them), and runs
// the lane to the loop's next step.
func (r *localFixRig) reReviewed(w registry.PRWork, head string, posted ...PostedFinding) {
	r.t.Helper()
	var counts [4]int
	for _, f := range posted {
		if i := slices.Index([]string{"P0", "P1", "P2", "P3"}, f.Priority); i >= 0 {
			counts[i]++
		}
	}
	r.magnum.mu.Lock()
	r.magnum.posted[shopPR] = append(r.magnum.posted[shopPR], PostedRound{RunID: "r-rereview", Round: 2, Head: head, Start: r.clock.Now(),
		Findings: posted, Counts: counts, Counted: true})
	r.magnum.mu.Unlock()
	r.magnumReviews(head, counts)
	r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: w.Cycle, Head: head}, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
}

// escapeChecks are PR work w's records of what its cycles' local rounds
// missed.
func (r *localFixRig) escapeChecks(w registry.PRWork) []fixEscapeCheck {
	r.t.Helper()
	cs, err := readFixEscapes(r.e.workDir(w))
	if err != nil {
		r.t.Fatal(err)
	}
	return cs
}

// aCycleOfTwoRounds runs PR work's first cycle on shopPR through a round
// whose P2 at app/models/offer.rb:42 the fixer fixes, a clean round with a
// P3 at :60 left, and the push of headC.
func aCycleOfTwoRounds(t *testing.T) (*localFixRig, registry.PRWork) {
	t.Helper()
	clean := func(evalrun.LocalCase) evalrun.LocalResult {
		return evalrun.LocalResult{Outcome: pipeline.OutcomeDryRun, Verdict: store.VerdictNonBlocking, Counts: [4]int{0, 0, 0, 1},
			Findings: []evalrun.LocalFinding{{Severity: "P3", Title: "a nit", Path: "app/models/offer.rb", Line: 60}}}
	}
	r := newLocalFixRig(t, blockingRound("P2", 42, store.VerdictNonBlocking), clean)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC)
	r.pushTurn(w, headC)
	w = r.work(w.ID)
	return r, w
}

// A public P0 to P2 finding of magnum's re-review of the push that no local
// finding of the cycle was near is an escape of the cycle's local rounds:
// recorded once in the PR work's folder (its place, priority and title
// hash, never its words) with fix.escapes, and the next cycle's input, as
// every finding of the re-review is (the next cycle fixes that review). A
// P3 is no escape, and a P1 near a local finding (the P3 the last round
// left, which the fixer did not fix) is caught.
func TestAPublicFindingTheLocalRoundMissedIsAnEscape(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.reReviewed(w, headC,
		PostedFinding{ID: 901, Path: "app/models/offer.rb", StartLine: 90, EndLine: 90, Priority: "P2", Title: "the refund is never rounded"},
		PostedFinding{ID: 902, Path: "app/models/offer.rb", StartLine: 10, EndLine: 10, Priority: "P3", Title: "a nit of its own"},
		PostedFinding{ID: 903, Path: "app/models/offer.rb", StartLine: 61, EndLine: 61, Priority: "P1", Title: "the nit hides a bug"})
	cs := r.escapeChecks(w)
	if len(cs) != 1 || cs[0].Head != headC || cs[0].Posted != 2 || len(cs[0].Rounds) != 2 || len(cs[0].Reversals) != 0 {
		t.Fatalf("the escape checks %+v, want one of the re-review of %s: 2 P0 to P2, both rounds, no reversal", cs, headC[:7])
	}
	if es := cs[0].Escapes; len(es) != 1 || es[0].FindingID != 901 || es[0].Reason != "far" || es[0].TitleHash == "" {
		t.Fatalf("escapes %+v, want magnum's P2 at :90 alone, far from the local findings", es)
	}
	b, err := json.Marshal(cs)
	if err != nil || strings.Contains(string(b), "refund") {
		t.Fatalf("the record keeps a finding's words: %s", b)
	}
	if evs := r.eventsWith("fix.escapes", "missed 1 of them, and 0 land"); len(evs) != 1 {
		t.Fatalf("fix.escapes %+v", r.events(0, "fix.escapes"))
	}
	if got := r.work(w.ID); got.Cycle != 2 || got.Phase != registry.PRWorkFixing {
		t.Fatalf("after the re-review the loop is %s at cycle %d, want cycle 2 fixing magnum's findings", got.Phase, got.Cycle)
	}
	r.fixTick()
	if cs := r.escapeChecks(w); len(cs) != 1 {
		t.Fatalf("the re-review was checked %d times, want once", len(cs))
	}
}

// A public finding on the lines of a local finding the fixer fixed in the
// cycle (round 1's P2 at app/models/offer.rb:42, handed to the fixer) is a
// reversal of the local fix: the two reviews pull that code two ways, an
// oscillation, and the PR needs you, the place named, with no next cycle.
func TestAPublicReversalOfALocalFixNeedsYou(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.reReviewed(w, headC, PostedFinding{ID: 911, Path: "app/models/offer.rb", StartLine: 43, EndLine: 43, Priority: "P2",
		Title: "the total skips the first item"})
	got := r.work(w.ID)
	evs := r.eventsWith("fix.needs_you", "oscillation")
	if got.Phase != registry.PRWorkHeld || got.Cycle != 1 || len(evs) != 1 || !strings.Contains(evs[0].Text, "P2 app/models/offer.rb:43") {
		t.Fatalf("after a reversal the loop is %s at cycle %d, needs you %+v; want held at cycle 1, naming the place", got.Phase, got.Cycle,
			r.events(0, "fix.needs_you"))
	}
	cs := r.escapeChecks(w)
	if len(cs) != 1 || len(cs[0].Reversals) != 1 || cs[0].Reversals[0].FindingID != 911 || cs[0].Reversals[0].LocalCycle == 0 || len(cs[0].Escapes) != 0 {
		t.Fatalf("the escape checks %+v, want the reversal of round 1's fix", cs)
	}
}
