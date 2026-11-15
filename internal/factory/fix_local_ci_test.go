package factory

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The seams of a fix cycle's local rounds (DECISIONS "A fix cycle's local
// rounds", T5a) with the factory's CI fix and its push hook (T4b), the rows
// P3-5 of T5a's review asks of the branch that landed second (DECISIONS
// "The seams of a fix cycle's local rounds with the CI fix and the push
// hook").

// newLocalCIRig is a CI rig (newCIRig) whose daemon also runs a fix cycle's
// local rounds, as the local fix rig's does (newLocalFixRig): its local
// reviewer's rounds end as answers say, the last one for every round after.
// Both rigs are views of the one settle rig.
func newLocalCIRig(t *testing.T, answers ...func(evalrun.LocalCase) evalrun.LocalResult) (*localFixRig, *ciRig) {
	t.Helper()
	lr := &localFixRig{review: &fakeReviewer{answers: answers}, magnum: &fakeMagnum{posted: map[PRRef][]PostedRound{}}}
	r := newCIRig(t, lr.wire(t))
	lr.settleRig = r.settleRig
	return lr, r
}

// A fix cycle's push after its local rounds is the factory's push, as a
// fixer's push with no local round is: the push turn that a clean round
// prompts, and the one the cap's safe stop prompts (cap_go_on's rule), are
// each settled where every fixer's turn is, so GitHub's confirmation of the
// push notes it (notePush: pushed.json in the PR work's folder; the held
// turns before it, which push nothing, note nothing), and ci_dispatch's
// workflow starts on the PR's branch once, after the grace, as the push's
// record (PRWork.CIDispatch) and fix.push_ci_dispatch say.
func TestAPushAfterALocalRoundStartsTheCIWorkflowAfterTheGrace(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rounds []func(evalrun.LocalCase) evalrun.LocalResult
		heads  []string // the fixer's HEAD at the end of each held turn
		why    string   // the push turn's prompt
	}{
		{"a clean round's push", []func(evalrun.LocalCase) evalrun.LocalResult{cleanRound}, []string{headB}, "found them clean"},
		{"the safe stop's push", []func(evalrun.LocalCase) evalrun.LocalResult{blockingRound("P2", 42, store.VerdictNonBlocking),
			blockingRound("P2", 50, store.VerdictNonBlocking)}, []string{headB, headC}, "at its cap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lr, r := newLocalCIRig(t, tc.rounds...)
			pushed := tc.heads[len(tc.heads)-1]
			r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatch: "ci.yml"})
			r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Review.Counts, pr.Review.Event = [4]int{0, 1, 1, 0}, "REQUEST_CHANGES" }) // a fix of findings
			// Magnum's registry once the push went out: the PR at the pushed head, on its branch.
			r.fixes.setCI(func(c *FixCIPR) {
				c.PR.HeadSHA, c.PR.HeadRef = pushed, new("fix-totals")
				c.Files = store.PRFiles{HeadSHA: pushed, Paths: []string{"app/models/offer.rb"}}
			})
			w, run := lr.fixerAtWork(lr.fixes, shopPR)
			for _, head := range tc.heads {
				lr.heldTurn(run, head)
				_, run = lr.turnOf(w.ID)
			}
			if n := len(lr.review.calls()); n != len(tc.heads) {
				t.Fatalf("%d local rounds, want %d before the push", n, len(tc.heads))
			}
			if conts := lr.continues(); len(conts) != len(tc.heads) || !strings.Contains(conts[len(conts)-1], tc.why) ||
				!strings.Contains(conts[len(conts)-1], "push once with `") {
				t.Fatalf("the cycle's later turns %q, want the push (%q) last", conts, tc.why)
			}
			if _, err := os.Stat(r.pushedFile()); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("the push's record before the push turn: %v, want none (a held turn pushes nothing)", err)
			}
			lr.pushTurn(w, pushed)
			if ask := lr.reReviewAsk(); ask.FixRef == nil || ask.FixRef.Head != pushed || ask.LocalRound == nil || ask.LocalRound.SHA != pushed {
				t.Fatalf("the re-review's request %+v (local round %+v), want the push of %s with its last local round", ask.FixRef, ask.LocalRound,
					pushed[:7])
			}
			if _, err := os.Stat(r.pushedFile()); err != nil {
				t.Fatalf("the push's record after GitHub confirmed it: %v, want pushed.json in the PR work's folder", err)
			}
			r.fixTick()
			if calls := r.ci.callsOf("dispatch:"); len(calls) != 0 {
				t.Fatalf("dispatched %q within the grace", calls)
			}
			r.clock.Add(ciPushGrace)
			r.fixTick()
			if calls := r.ci.callsOf("dispatch:"); !slices.Equal(calls, []string{"dispatch:example/shop:ci.yml@fix-totals"}) {
				t.Fatalf("dispatches = %q, want ci.yml on the PR's branch once after the grace", calls)
			}
			if s := r.shopWork().CIDispatch; s.Head != pushed || s.At.IsZero() || s.Workflow != "ci.yml" {
				t.Errorf("the start's record = %+v, want the push of %s", s, pushed[:7])
			}
			if evs := r.eventsWith("fix.push_ci_dispatch", "the factory pushed "+pushed[:7]+"; started ci.yml"); len(evs) != 1 {
				t.Errorf("fix.push_ci_dispatch = %+v", r.events(0, "fix.push_ci_dispatch"))
			}
		})
	}
}

// A CI fix by request runs no local round (DECISIONS "A fix cycle's local
// rounds": its push answers a red check, as the engine's CI fix ran none),
// end to end through ReqFixCI on a daemon that runs fix cycles' local
// rounds: from the dry run and its y, the fixer starts in CI-only mode with
// its push line and its push not held (holdInput sees CIOnly), its turn has
// no local review, its push is settled at once (no round, no later turn of
// the cycle, no review cycle of the PR work), and the forced re-review's
// request names the push and no local round. The loop's next cycle, a fix
// of the re-review's findings on the same daemon, is held for its local
// round: only the CI fix's cycle pushes as before.
func TestACIFixByRequestRunsNoLocalRound(t *testing.T) {
	lr, r := newLocalCIRig(t, cleanRound)
	q := r.askCI(true, nil)
	plan, ok := ParseFixPlan(q.Result)
	if q.State != registry.RequestDone || !ok {
		t.Fatalf("the dry run: %s %q", q.State, q.Result)
	}
	if q := r.askCI(false, &plan.Asked); q.State != registry.RequestDone {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	r.fixTick()
	starts := r.rt.fixerStarts()
	if len(starts) != 1 {
		t.Fatalf("%d fixer starts, want the CI fix's", len(starts))
	}
	if in := starts[0].Input; !in.CIOnly || in.HoldPush || !strings.HasSuffix(in.PushCommand, " --ci") {
		t.Fatalf("the CI fix's start: CI-only %v, held %v, push %q; want CI-only with its push line, not held", in.CIOnly, in.HoldPush, in.PushCommand)
	}
	w, run := r.turnOf(r.shopWork().ID)
	if turn, ok, err := r.e.readTurn(r.work(w.ID)); err != nil || !ok || turn.Local != nil {
		t.Fatalf("the CI fix's turn %+v (%v, %v), want no local review", turn.Local, ok, err)
	}
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	ref := r.inReview(w)
	if n := len(lr.review.calls()); n != 0 {
		t.Fatalf("%d local rounds of the CI fix", n)
	}
	if cs := lr.workCycles(w.ID); len(cs) != 0 {
		t.Fatalf("the CI fix's review cycles %+v, want none", cs)
	}
	if conts := lr.continues(); len(conts) != 0 {
		t.Fatalf("the CI fix's later turns %q, want none", conts)
	}
	if ask := lr.reReviewAsk(); ask.FixRef == nil || ask.FixRef.Head != headB || ask.LocalRound != nil {
		t.Fatalf("the CI fix's request %+v names local round %+v, want the push of %s alone", ask.FixRef, ask.LocalRound, headB[:7])
	}
	if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomePushed || rec.Starts[0].Pushed != headB {
		t.Fatalf("record = %+v, want the CI fix pushed", rec.Starts)
	}

	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(ref, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	r.fixTick()
	turns := r.rt.fixerTurns()
	if len(turns) != 2 {
		t.Fatalf("%d fixer turns, want the CI fix's and cycle 2's", len(turns))
	}
	if c := turns[1]; c.Cycle != 2 || c.Input.CIOnly || !c.Input.HoldPush {
		t.Fatalf("the second turn: cycle %d, CI-only %v, held %v; want cycle 2 on the re-review's findings, held for its local round", c.Cycle,
			c.Input.CIOnly, c.Input.HoldPush)
	}
}
