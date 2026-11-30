package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// `magnum fix --done` on an attention the factory kept itself at a loop's
// end (fix_manual.go: keptHead; doneFix): magnum's row of an ineligible PR
// of a manual repository holds none to lift, so the factory lifts it alone,
// whatever its cause, as you saw it.

// keptAtASafeStop runs a loop on the shop PR of a manual repository under
// autofix = "open" to the end of P2-1 of humanfix's first fix round: the
// local review stops safe at its cap, the fixer pushes headC with the cap
// round's finding left, and the end needs you for it, kept by the factory;
// its verdict needs you for it. It returns the rig and the work.
func keptAtASafeStop(t *testing.T) (*settleRig, registry.PRWork) {
	t.Helper()
	r := newLocalFixRig(t, blockingRound("P2", 42, store.VerdictNonBlocking), blockingRound("P2", 50, store.VerdictNonBlocking))
	r.cfg.Factory.LocalReview.CapGoOn = 2
	r.manual(nil)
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
	r.heldTurn(run, headB)
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC)
	r.pushTurn(w, headC)
	r.fixTick()
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.clock.Add(time.Hour) // past the settle and the hands off
	// magnum's poll read the fixer's push
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = headC })
	r.editLook(func(l *FixLook) {
		now := r.clock.Now()
		l.PR.HeadSHA, l.PR.GHUpdatedAt, l.PR.UpdatedAt = headC, new(now), now
	})
	r.answerColleague() // the fixer's reply in the colleague's thread
	r.fixTick()
	if a := r.loop(w.ID).Attention; r.work(w.ID).Phase != registry.PRWorkHeld || a == nil || a.Kept == "" ||
		!strings.Contains(a.Why, "left at its cap, which no re-review of magnum's reads in a manual repository") {
		t.Fatalf("the loop is %s, its attention %+v: want it held for you with the end's attention, kept", r.work(w.ID).Phase, a)
	}
	r.wantKeptVerdict(w, "the fixer pushed "+headC[:7]+" with 1 finding of the factory's local review left at its cap")
	return r.settleRig, w
}

// keptAtAFailedRun runs a loop on the shop PR of a manual repository under
// autofix = "open" to a failed run's end (no report), which the factory
// keeps at headA (cause failed), and returns the rig and the work.
func keptAtAFailedRun(t *testing.T) (*settleRig, registry.PRWork) {
	t.Helper()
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
	r.clock.Add(time.Hour)
	r.editLook(func(l *FixLook) { l.PR.GHUpdatedAt, l.PR.UpdatedAt = new(r.clock.Now()), r.clock.Now() })
	r.answerColleague() // you answered the thread the failed run left
	r.fixTick()
	if a := r.loop(w.ID).Attention; r.work(w.ID).Phase != registry.PRWorkHeld || a == nil || a.Kept != headA || a.Cause != causeFailed {
		t.Fatalf("the loop is %s, its attention %+v: want it held for you with the failed run's, kept at %s", r.work(w.ID).Phase, a, headA[:7])
	}
	r.wantKeptVerdict(w, "fix run failed: the fixer wrote no report")
	return r, w
}

// wantKeptVerdict fails unless the look's verdict of work w needs you for
// the attention the factory kept, which no other line explains: its words
// name it (what, the start of its message) and your move, `magnum fix
// --done` (keptWhy).
func (r *settleRig) wantKeptVerdict(w registry.PRWork, what string) {
	r.t.Helper()
	v, ok := readOpenFile(r.e.openPath(r.work(w.ID)))
	if !ok || v.Verdict != fixwork.OpenNeedsYou || !strings.HasPrefix(v.Why, "needs your attention (fix): "+what) ||
		!strings.HasSuffix(v.Why, "; deal with it, then `magnum fix --done example/shop#7` (d on the screens) lifts it") {
		r.t.Fatalf("verdict %+v, %v: want the kept attention to need you, naming %q and the move", v, ok, what)
	}
}

// answerColleague has the colleague's thread on the shop PR (colleaguesMinor)
// answered by the PR's author, an hour after it, as GitHub then shows it.
func (r *settleRig) answerColleague() {
	at := r.clock.Now().Add(-2 * time.Hour)
	r.threads.set(7, thread(4322458360, "lib/sandbox.rb", 185, at, []string{"rev-ann", "zhuravel"}, "MINOR: `run` drops stderr",
		"Kept: the caller reads stderr itself"))
}

// commentAgain has the colleague comment on the shop PR again, a minute on,
// as magnum's poll then reads the PR, and moves past the settle's quiet.
func (r *settleRig) commentAgain() {
	r.t.Helper()
	r.clock.Add(time.Minute)
	r.threads.mu.Lock()
	r.threads.comments[7] = append(r.threads.comments[7], github.PRComment{ID: 4400000801, URL: shopPage + "#issuecomment-4400000801",
		Body: "One more: the README needs the new flag", CreatedAt: r.clock.Now(), AuthorLogin: "rev-ann", AuthorType: "User",
		AuthorAssociation: "MEMBER"})
	r.threads.mu.Unlock()
	r.editLook(func(l *FixLook) {
		now := r.clock.Now()
		l.PR.GHUpdatedAt, l.PR.UpdatedAt, l.PR.ActivityAt = new(now), now, new(now)
	})
	r.clock.Add(10 * time.Minute) // the settle's quiet
}

// After a loop's end in a manual repository that the factory kept (P2-1 of
// humanfix's first fix round: the local review's leftovers at its cap; and
// a failed run), `magnum fix --done` with what you saw lifts it at the
// factory, asking magnum nothing: the work goes idle, the attention is
// lifted, the look's verdict no longer needs you for it, and a colleague's
// new comment then starts a loop, which the kept attention held off before.
// Mutants: the kept attention refused for its cause (a failed run); magnum
// asked to lift it; kept-lifted-cut (keptAttention without its lifted
// check), which the phase check makes equivalent here (doneFix's lift moves
// the work out of held first); and, in the CLI, today's route by magnum's
// row (TestFixDoneOnAnAttentionTheFactoryKeptGoesToTheFactory).
func TestDoneLiftsTheAttentionTheFactoryKeptInAManualRepository(t *testing.T) {
	for _, tc := range []struct {
		name string
		rig  func(t *testing.T) (*settleRig, registry.PRWork)
	}{
		{"the local review's leftovers at its cap", keptAtASafeStop},
		{"a failed run", keptAtAFailedRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, w := tc.rig(t)
			before := len(r.reqs.attentions(t))
			starts := len(r.rt.fixerStarts())
			seen := fixwork.AttentionMessage(r.loop(w.ID).Attention.Why)
			q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: seen, Surface: "cli"})
			if q.State != registry.RequestDone || q.Result != "you did what the fixer's loop left on example/shop#7: the factory lifts the "+
				"attention it kept, with no new round" {
				t.Fatalf("magnum fix --done: %s %q", q.State, q.Result)
			}
			if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
				t.Errorf("the work is %s, want idle", got.Phase)
			}
			if a := r.loop(w.ID).Attention; a == nil || a.Lifted.IsZero() {
				t.Errorf("the loop's attention %+v, want it lifted", a)
			}
			if n := len(r.reqs.attentions(t)); n != before {
				t.Errorf("%d attention requests to magnum since the end, want none: its row holds nothing to lift", n-before)
			}
			if evs := r.eventsWith("fix.acknowledged", "the factory lifts the attention it kept"); len(evs) != 1 {
				t.Errorf("fix.acknowledged %+v", r.events(0, "fix.acknowledged"))
			}
			r.fixTick()
			if v, ok := readOpenFile(r.e.openPath(r.work(w.ID))); !ok || v.Verdict == fixwork.OpenNeedsYou {
				t.Fatalf("verdict %+v, %v: the lifted attention needs you no more", v, ok)
			}
			if n := len(r.rt.fixerStarts()); n != starts {
				t.Fatalf("%d fixers started with nothing open", n-starts)
			}
			r.commentAgain()
			for range 2 {
				r.fixTick()
			}
			if n := len(r.rt.fixerStarts()); n != starts+1 {
				v, _ := readOpenFile(r.e.openPath(r.work(w.ID)))
				t.Fatalf("%d fixers started (verdict %+v), want a loop on the colleague's new comment", n-starts, v)
			}
		})
	}
}

// A dry run of `magnum fix --done` on a kept attention answers as for any
// other attention, after the same refusals, and lifts nothing: the work
// stays held for you and the attention stands (HZ3). With what you saw gone
// stale (the end's words since changed), --done is refused as for any other
// attention, and nothing changes. Mutants: the dry run lifting; the seen
// check skipped for a kept attention.
func TestDoneOnAKeptAttentionDryRunsAndChecksWhatYouSaw(t *testing.T) {
	r, w := keptAtASafeStop(t)
	seen := fixwork.AttentionMessage(r.loop(w.ID).Attention.Why)
	q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: seen, DryRun: true, Surface: "cli"})
	if q.State != registry.RequestDone || q.Result != "dry run: would lift the attention the factory keeps on example/shop#7: you did what "+
		"the fixer's loop left you, with no new round" {
		t.Fatalf("magnum fix --done --dry-run: %s %q", q.State, q.Result)
	}
	stands := func(what string) {
		t.Helper()
		if got, a := r.work(w.ID), r.loop(w.ID).Attention; got.Phase != registry.PRWorkHeld || a == nil || !a.Lifted.IsZero() {
			t.Fatalf("%s: the work is %s, its attention %+v; want it held, the attention standing", what, got.Phase, a)
		}
	}
	stands("the dry run")
	stale := "fix: the fixer pushed c3c3c3c with 1 finding of the factory's local review left at its cap"
	q = r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: stale, Surface: "cli"})
	if q.State != registry.RequestFailed || q.Result != "example/shop#7 needs you for something else since you looked: `magnum status "+
		"example/shop#7` says what; nothing changed" {
		t.Fatalf("magnum fix --done with a stale seen: %s %q", q.State, q.Result)
	}
	stands("a stale seen")
	if evs := r.events(0, "fix.acknowledged"); len(evs) != 0 {
		t.Errorf("fix.acknowledged %+v, want none", evs)
	}
	r.fixTick()
	r.wantKeptVerdict(w, "the fixer pushed "+headC[:7]+" with 1 finding of the factory's local review left at its cap")
}
