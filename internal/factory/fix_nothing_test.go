package factory

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// endTurnJudging ends the fixer's turn on the shop PR as endTurnWith("")
// does (it replied to the finding and pushed nothing), with others as its
// report's "## Other reviewers", and lets the look see the loop end.
func (r *settleRig) endTurnJudging(others ...string) {
	r.t.Helper()
	w := r.shopWork()
	_, run := r.turnOf(w.ID)
	r.mu.Lock()
	r.head = headA
	r.mu.Unlock()
	r.report(run, nil)
	b, err := os.ReadFile(r.reportOf(run))
	if err != nil {
		r.t.Fatal(err)
	}
	b = append(b, "## Other reviewers\n"...)
	for _, o := range others {
		b = append(b, "- "+o+"\n"...)
	}
	if err := os.WriteFile(r.reportOf(run), b, 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	for range 3 {
		r.clock.Add(time.Minute)
		r.fixTick()
	}
}

// A person's conversation comment (a company bot's, say, under a user's
// account) that a final cycle's fixer left unanswered and judged to ask for
// nothing (`no reply: asks for nothing` under its "## Other reviewers") is
// handed and seen: the cycle's entry records it in Nothing, the look keeps
// it in the ledger's Nothing, and it holds the PR as no remark need, so the
// verdict is not needs_you. Mutant: record no judgment (Nothing empty), and
// the handed comment is a person's remark that needs you.
func TestACommentItsFixerJudgedToAskForNothingDoesNotHoldThePR(t *testing.T) {
	r, look := newLookSettle(t)
	look.findings(1)
	r.threads.mu.Lock()
	r.threads.comments[7] = []github.PRComment{remarkOf(9201, r.clock.Now().Add(-time.Hour), "Deploy preview: ready.")}
	r.threads.mu.Unlock()
	r.fixTick()
	look.wantAutofixLoop()
	r.endTurnJudging("9201 rev-ann comment: no reply: asks for nothing")
	rec := r.shopCycles()
	if n := len(rec.Cycles); n != 1 || rec.Cycles[0].End != cycleEndFinal || !slices.Contains(rec.Cycles[0].Hands, "remark:9201") ||
		!slices.Contains(rec.Cycles[0].Nothing, "remark:9201") {
		t.Fatalf("the cycles record %+v, want the cycle ended final, handing rev-ann's comment and judging it to ask for nothing", rec.Cycles)
	}
	l := look.ledger()
	if _, ok := l.Nothing["remark:9201"]; !ok {
		t.Fatalf("nothing = %v, want rev-ann's comment", l.Nothing)
	}
	v, _ := look.verdictOf(shopPR)
	if v.Verdict == "fixing" || v.Verdict == "needs_you" {
		t.Errorf("verdict %s: %s; want the comment the fixer judged seen, no work and no need", v.Verdict, v.Why)
	}
}

// The same comment, judged otherwise (a reply that failed), stays a
// person's remark that needs you: only the judgment that it asks for
// nothing drops it.
func TestACommentItsFixerJudgedOtherwiseStillHoldsThePR(t *testing.T) {
	r, look := newLookSettle(t)
	look.findings(1)
	r.threads.mu.Lock()
	r.threads.comments[7] = []github.PRComment{remarkOf(9201, r.clock.Now().Add(-time.Hour), "Can you also rename the flag?")}
	r.threads.mu.Unlock()
	r.fixTick()
	look.wantAutofixLoop()
	r.endTurnJudging("9201 rev-ann comment: reply failed")
	if l := look.ledger(); len(l.Nothing) != 0 {
		t.Fatalf("nothing = %v, want none", l.Nothing)
	}
	if v, _ := look.verdictOf(shopPR); v.Verdict != "needs_you" {
		t.Errorf("verdict %s: %s; want rev-ann's handed comment to need you", v.Verdict, v.Why)
	}
}
