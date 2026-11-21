package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// A loop's end that needs you on an ineligible PR of a manual repository
// (fix_manual.go: keptHead, keptAttention): magnum's row takes no attention
// of the factory's there, so the factory asks for none and keeps it; its
// look's verdict, the end's event and its alert say it.

// refusesIneligible makes the rig's magnum answer each attention raise as
// its engine answers one on a PR that is not reviewed: refused.
func (r *settleRig) refusesIneligible() {
	r.reqs.mu.Lock()
	defer r.reqs.mu.Unlock()
	r.reqs.attention = func(p fixwork.AttentionPayload) (string, string) {
		if !p.Raise {
			return store.RequestDone, "nothing to lift"
		}
		return store.RequestFailed, "example/shop#7 is ineligible: the factory raises the attention of a reviewed PR alone"
	}
}

// raises are the attention raises the lane asked of magnum.
func (r *settleRig) raises() []fixwork.AttentionPayload {
	r.t.Helper()
	var out []fixwork.AttentionPayload
	for _, p := range r.reqs.attentions(r.t) {
		if p.Raise {
			out = append(out, p)
		}
	}
	return out
}

// failedAttentions are the fix.attention events of the lane that say a
// raise failed or was refused.
func (r *settleRig) failedAttentions() []registry.Event {
	var out []registry.Event
	for _, ev := range r.events(0, "fix.attention") {
		if ev.Phase == registry.PhaseFail {
			out = append(out, ev)
		}
	}
	return out
}

// heldForACall runs the shop PR's loop on the colleague's thread to its
// end needing you for the fixer's call in it (no push), and returns the
// work.
func (r *settleRig) heldForACall() registry.PRWork {
	r.t.Helper()
	r.threads.set(7, r.colleaguesMinor())
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		r.t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	r.fixTick()
	_, run := r.turnOf(w.ID)
	r.head = headA
	r.report(run, nil, "4322458360 lib/sandbox.rb:185: whether stderr is the caller's: a product choice")
	r.rt.endFixer(run, store.RunEnded, "", false)
	for range 3 {
		r.fixTick()
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
		r.t.Fatalf("the loop is %s, want it held for your call", got.Phase)
	}
	return w
}

// A needs-you end on an ineligible PR of a manual repository asks magnum
// for no attention, so no fix.attention says a refusal at any tick: the
// factory keeps it at the PR's head, its end's event and alert say it, and
// its look's verdict needs you with the item the fixer left you (the
// handed thread). Mutant: the request sent (magnum refuses it, and the
// refusal is said).
func TestANeedsYouEndInAManualRepositoryAsksMagnumForNoAttention(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.refusesIneligible()
	w := r.heldForACall()
	r.clock.Add(time.Hour) // past the settle and the hands off
	r.editLook(func(l *FixLook) { l.PR.GHUpdatedAt, l.PR.UpdatedAt = new(r.clock.Now()), r.clock.Now() })
	for range 3 {
		r.fixTick()
	}
	if raises := r.raises(); len(raises) != 0 {
		t.Errorf("attention raises %+v: magnum's row of an ineligible PR takes none", raises)
	}
	if evs := r.failedAttentions(); len(evs) != 0 {
		t.Errorf("failed fix.attention %+v", evs)
	}
	if a := r.loop(w.ID).Attention; a == nil || a.Kept != headA || a.Request != 0 {
		t.Errorf("the loop's attention %+v, want it kept at %s with no request", a, headA[:7])
	}
	if n := len(r.eventsWith("fix.needs_you", "1 finding needs your call")); n != 1 {
		t.Errorf("fix.needs_you %+v", r.events(0, "fix.needs_you"))
	}
	if n := len(r.eventsWith("alert", "example/shop#7"+fixNeedsYouWords)); n != 1 {
		t.Errorf("alerts %+v, want the end's", r.events(0, "alert"))
	}
	v, ok := readOpenFile(r.e.openPath(r.work(w.ID)))
	if !ok || v.Verdict != fixwork.OpenNeedsYou || !strings.Contains(v.Why, "1 item needs you") || len(v.Needs) != 1 ||
		v.Needs[0].URL != shopPage+"#discussion_r4322458360" {
		t.Fatalf("verdict %+v, %v: want it to need you for the handed thread", v, ok)
	}
}

// The same end on a PR magnum reviewed at its head in a manual repository
// (you asked with r) still raises magnum's attention, which its row takes.
// Mutant: the skip applied to every PR.
func TestANeedsYouEndOnAReviewedPRStillRaisesMagnumsAttention(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) {
		pr.HasReview, pr.Review = true, store.ReviewSummary{RunID: "r-review", SHA: headA, URL: shopPage + "#pullrequestreview-1",
			Counts: [4]int{0, 1, 1, 0}, Event: "REQUEST_CHANGES"}
	})
	r.editLook(func(l *FixLook) {
		l.PR.State, l.PR.ReviewedSHA, l.PR.SkipReason = store.PRReviewed, new(headA), nil
		sum := r.fixes.prs[shopPR].Review
		l.HasReview, l.Review, l.Stands = true, sum, &sum
	})
	w := r.heldForACall()
	raises := r.raises()
	if len(raises) != 1 || raises[0].Cause != causeNeedsYou || !strings.Contains(raises[0].Why, "1 finding needs your call") {
		t.Fatalf("attention raises %+v, want the end's on magnum's row", raises)
	}
	if a := r.loop(w.ID).Attention; a == nil || a.Kept != "" || a.Request == 0 {
		t.Errorf("the loop's attention %+v, want it raised by request, not kept", a)
	}
}

// An end the factory kept that asks for more than the fixer's calls (a run
// that failed) is the PR's attention in the look's verdict (rule 2): it
// needs you, and autofix starts nothing, until someone else's push moves
// the PR on. Mutants: the kept attention not taken (the verdict names only
// the handed thread); the head rule cut (it still needs you after the
// push). The fixer's calls alone are no such attention (HF7's row).
func TestTheAttentionAFactoryKeepsIsTheLooksUntilAPush(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.threads.set(7, r.colleaguesMinor())
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	_, run := r.turnOf(w.ID)
	r.head = headA
	r.rt.endFixer(run, store.RunEnded, "", false) // no report: the run failed
	for range 3 {
		r.fixTick()
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || r.loop(w.ID).Attention == nil || r.loop(w.ID).Attention.Kept != headA {
		t.Fatalf("the loop is %s, its attention %+v: want it held, kept at %s", got.Phase, r.loop(w.ID).Attention, headA[:7])
	}
	r.clock.Add(time.Hour) // past the settle and the hands off
	r.editLook(func(l *FixLook) { l.PR.GHUpdatedAt, l.PR.UpdatedAt = new(r.clock.Now()), r.clock.Now() })
	for range 2 {
		r.fixTick()
	}
	v, ok := readOpenFile(r.e.openPath(r.work(w.ID)))
	if !ok || v.Verdict != fixwork.OpenNeedsYou || v.Why != "needs your attention (fix)" {
		t.Fatalf("verdict %+v, %v: want the kept attention to need you", v, ok)
	}
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers started: the kept attention holds autofix", n)
	}
	r.setPRHead(headC, nil) // someone else's push
	r.editLook(func(l *FixLook) {
		now := r.clock.Now()
		l.PR.HeadSHA, l.PR.HeadChangedAt, l.PR.GHUpdatedAt, l.PR.UpdatedAt = headC, now, new(now), now
	})
	r.fixTick()
	if v, ok := readOpenFile(r.e.openPath(r.work(w.ID))); !ok || v.Why == "needs your attention (fix)" {
		t.Fatalf("verdict %+v, %v: someone else's push moves the PR on", v, ok)
	}
}

// A loop on an ineligible PR of a manual repository whose first turn has
// waited past the fixer's time limit asks magnum to raise no attention, as
// a loop's end there asks none (keptHead): magnum's row takes none of the
// factory's, and its refusal was one failed fix.attention per head and
// cause. The trouble still shows: the fix.cannot_start event, its alert,
// and the look's verdict, which says the loop waits to start and why.
// Mutant: today's ask (the raise sent).
func TestALoopThatCannotStartInAManualRepositoryAsksMagnumForNoAttention(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.refusesIneligible()
	r.threads.set(7, r.colleaguesMinor())
	r.busyClaims(true)
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	r.clock.Add(time.Hour)
	r.fixTick()
	r.fixTick()
	if a := startAttentions(t, r); len(a) != 0 {
		t.Errorf("attention requests %+v: magnum's row of an ineligible PR takes none", a)
	}
	if evs := r.failedAttentions(); len(evs) != 0 {
		t.Errorf("failed fix.attention %+v", evs)
	}
	if evs := r.eventsWith("fix.cannot_start", "the fix loop has waited 1 hour to start (its checkout is not free yet)"); len(evs) != 1 {
		t.Errorf("fix.cannot_start %+v, want one", r.events(0, "fix.cannot_start"))
	}
	if evs := r.eventsWith("alert", "has waited 1 hour to start"); len(evs) != 1 {
		t.Errorf("alerts %+v, want one", r.events(0, "alert"))
	}
	if l := r.loop(w.ID); len(l.StartRaised) != 1 || l.StartRaised[0].Attention {
		t.Errorf("the loop's start troubles %+v, want one that raised no attention", l.StartRaised)
	}
	v, ok := readOpenFile(r.e.openPath(r.work(w.ID)))
	if !ok || v.Verdict != fixwork.OpenWaits || !strings.Contains(v.Why, "its checkout is not free yet") {
		t.Errorf("verdict %+v, %v: want it to wait to start, saying why", v, ok)
	}
}
