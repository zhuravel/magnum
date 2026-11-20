package factory

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// timeUp runs the fixer's turn of PR work w past its timeout and its grace
// while its run still works: the loop ends as failed, held for you.
func (h *harness) timeUp(w registry.PRWork) {
	h.t.Helper()
	h.clock.Add(time.Hour)
	h.tick()
	h.tick()
	h.clock.Add(pipeline.TimeUpGrace)
	h.tick()
	if got := h.work(w.ID).Phase; got != registry.PRWorkHeld {
		h.t.Fatalf("the timed-out loop is %s, want held", got)
	}
}

// parkOwed is the park PR work id's loop record owes (nil: none).
func (h *harness) parkOwed(id int64) *parkDebt {
	h.t.Helper()
	l, _, err := h.e.readLoop(h.work(id))
	if err != nil {
		h.t.Fatal(err)
	}
	return l.ParkOwed
}

// parksOf counts the parks of PR work id's fixer the fake runtime made.
func (h *harness) parksOf(id int64) int {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	n := 0
	for _, p := range h.rt.fixer.parks {
		if p == id {
			n++
		}
	}
	return n
}

// A loop whose time-up ends it while its fixer's run still works cannot
// park the fixer (the run is in flight): the park is a debt of the loop's
// record, retried each tick, and paid once the run ends: the fixer parked,
// the record clear, fix.park_paid. The refusal was only logged, and nothing
// tried it again.
func TestAFixerWhoseParkWasRefusedAtItsLoopsEndIsParkedOnceItsRunEnds(t *testing.T) {
	h, fixes := fixHarness(t)
	w, run := h.fixerAtWork(fixes, shopPR)
	h.timeUp(w)
	if n := h.parksOf(w.ID); n != 0 {
		t.Fatalf("%d parks of a fixer whose run works, want none", n)
	}
	if d := h.parkOwed(w.ID); d == nil || !strings.Contains(d.Why, "still works in its checkout") {
		t.Fatalf("the loop record owes %+v, want the park of the fixer at work", d)
	}
	h.tick()
	h.tick()
	if n := h.parksOf(w.ID); n != 0 {
		t.Fatalf("%d parks while the run still works, want none", n)
	}
	h.rt.endFixer(run, store.RunEnded, "", false)
	h.tick()
	if n := h.parksOf(w.ID); n != 1 {
		t.Fatalf("%d parks once the run ended, want one", n)
	}
	if d := h.parkOwed(w.ID); d != nil {
		t.Fatalf("the record still owes %+v after the park", d)
	}
	if evs := h.eventsWith("fix.park_paid", "is parked now, and its checkout let go"); len(evs) != 1 {
		t.Fatalf("fix.park_paid %+v, want one", h.events(0, "fix.park_paid"))
	}
	h.tick()
	if n := h.parksOf(w.ID); n != 1 {
		t.Fatalf("%d parks a tick later, want still one: a debt is paid once", n)
	}
}

// The park a loop's end owes is in its record, so a factory restart keeps
// it: the restarted daemon parks the fixer once its run ended.
func TestAParkDebtSurvivesAFactoryRestart(t *testing.T) {
	h, fixes := fixHarness(t)
	w, run := h.fixerAtWork(fixes, shopPR)
	h.timeUp(w)
	h.restart()
	h.rt.endFixer(run, store.RunEnded, "", false)
	h.tick()
	if n := h.parksOf(w.ID); n != 1 {
		t.Fatalf("%d parks after the restart once the run ended, want one", n)
	}
	if d := h.parkOwed(w.ID); d != nil {
		t.Fatalf("the record still owes %+v", d)
	}
}

// A new loop that begins before the old fixer's run ended carries the debt
// in its record (FS4): its first claim waits for the run, then parks the
// old fixer, which pays the debt, and the fixer is parked exactly once.
func TestANewLoopThatBeginsBeforeTheOldRunEndedParksTheOldFixerOnce(t *testing.T) {
	h, fixes := fixHarness(t)
	w, run := h.fixerAtWork(fixes, shopPR)
	h.timeUp(w)
	h.queueFix(shopPR, headA)
	h.fixTick()
	if got := h.work(w.ID); got.Phase != registry.PRWorkFixing {
		t.Fatalf("the new loop is %s, want fixing, waiting for the old run", got.Phase)
	}
	if d := h.parkOwed(w.ID); d == nil {
		t.Fatal("the new loop's record dropped the park its earlier loop's end owed")
	}
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts while the old run works, want the old loop's alone", n)
	}
	h.rt.endFixer(run, store.RunEnded, "", false)
	h.fixTick()
	h.fixTick()
	if n := h.parksOf(w.ID); n != 1 {
		t.Fatalf("%d parks of the old fixer, want exactly one", n)
	}
	if d := h.parkOwed(w.ID); d != nil {
		t.Fatalf("the record still owes %+v after the first claim's park", d)
	}
	if n := len(h.rt.fixerStarts()); n != 2 {
		t.Fatalf("%d fixer starts, want the new loop's turn out", n)
	}
	if evs := h.events(0, "fix.park_paid"); len(evs) != 0 {
		t.Fatalf("fix.park_paid %+v: the payer parked too", evs)
	}
}

// guardTimeUp runs the rig's loop to its fixer's turn and past its time-up
// while the run still works, and returns the work, the run and its
// checkout's path.
func (g *guardRig) guardTimeUp() (registry.PRWork, string, string) {
	g.t.Helper()
	w := g.queueFix(g.ref, g.head)
	g.fixTick()
	w, run := g.turnOf(w.ID)
	starts := g.rt.fixerStarts()
	g.timeUp(w)
	return w, run, starts[len(starts)-1].Checkout
}

// Row A of FS5, through the real copies' guard: with no next loop, a time-up
// end while the run works leaves the fixer live and the checkout held (its
// release refused while the fixer's pane is in it); once the run ends, the
// fixer is parked and the checkout released within two ticks.
func TestATimeUpEndParksTheFixerAndReleasesTheCheckoutOnceTheRunEnds(t *testing.T) {
	for _, kind := range guardKinds {
		t.Run(kind, func(t *testing.T) {
			g := newGuardRig(t, kind)
			w, run, dir := g.guardTimeUp()
			if live := g.liveSessionsIn(dir); len(live) != 1 {
				t.Fatalf("live sessions in the checkout %+v after the end, want the fixer at work", live)
			}
			g.rt.endFixer(run, store.RunEnded, "", false)
			g.tick()
			g.tick()
			if live := g.liveSessionsIn(dir); len(live) != 0 {
				t.Fatalf("live sessions in the checkout %+v two ticks after the run ended, want none", live)
			}
			res, err := g.r.c.FixReserved(g.ctx)
			if err != nil || slices.ContainsFunc(res, func(r FixReservation) bool { return r.WorkID == w.ID }) {
				t.Fatalf("FixReserved = %+v, %v, want the checkout released", res, err)
			}
		})
	}
}

// The live case end to end, through the real copies' guard: a time-up end
// while the run works, the run ends, the PR moves and the next loop is
// queued, and its first turn goes out within two ticks.
func TestATimeUpEndWhileTheRunWorksLetsTheNextLoopStartWithinTwoTicks(t *testing.T) {
	for _, kind := range guardKinds {
		t.Run(kind, func(t *testing.T) {
			g := newGuardRig(t, kind)
			_, run, dir := g.guardTimeUp()
			g.rt.endFixer(run, store.RunEnded, "", false)
			g.push()
			g.queueFix(g.ref, g.head)
			g.fixTick()
			starts := g.rt.fixerStarts()
			if len(starts) != 2 || starts[1].Checkout != dir {
				t.Fatalf("fixer starts %+v, want the next loop's turn in %s within two ticks (fix.waits %+v)", starts, dir,
					g.events(0, "fix.waits"))
			}
		})
	}
}

// A park the loop's end owed, paid while the PR's next loop is queued (P3-1
// of fixstart's review), parks the fixer and lets no checkout go, in either
// kind: the PR's work runs again, so its checkout stays the PR's (the
// release's rule), and the queued loop claims that checkout, its
// assignment the same as at the old loop's end. Mutant: the payer's release
// without its queued check (the checkout let go, then claimed afresh).
func TestAParkDebtPaidWhileTheNextLoopIsQueuedKeepsTheCheckoutForIt(t *testing.T) {
	for _, kind := range guardKinds {
		t.Run(kind, func(t *testing.T) {
			g := newGuardRig(t, kind)
			w, run, dir := g.guardTimeUp()
			held := g.assignmentOf(w.ID)
			if held == 0 {
				t.Fatal("the timed-out loop's checkout has no open assignment")
			}
			g.rt.endFixer(run, store.RunEnded, "", false)
			g.push()
			if q := g.queueFix(g.ref, g.head); q.Phase != registry.PRWorkQueued || g.parkOwed(w.ID) == nil {
				t.Fatalf("the next loop is %s, the debt %+v; want it queued with the park owed", q.Phase, g.parkOwed(w.ID))
			}
			g.fixTick()
			paid := g.events(0, "fix.park_paid")
			if len(paid) != 1 || strings.Contains(paid[0].Text, "let go") || g.parksOf(w.ID) != 1 {
				t.Fatalf("fix.park_paid %+v, %d parks; want the fixer parked once, no checkout let go", paid, g.parksOf(w.ID))
			}
			starts := g.rt.fixerStarts()
			if len(starts) != 2 || starts[1].Checkout != dir {
				t.Fatalf("fixer starts %+v, want the queued loop's turn in %s", starts, dir)
			}
			if got := g.assignmentOf(w.ID); got != held {
				t.Fatalf("the checkout's assignment is %d, want %d still: the payer let the checkout go", got, held)
			}
		})
	}
}

// assignmentOf is the open assignment of the checkout PR work id holds in
// the agents store, 0 for none.
func (g *guardRig) assignmentOf(id int64) int64 {
	g.t.Helper()
	sl, err := g.r.st.SlotByPR(g.ctx, g.owner(id).ID)
	if errors.Is(err, store.ErrNotFound) {
		return 0
	}
	if err != nil {
		g.t.Fatal(err)
	}
	a, err := g.r.st.OpenAssignmentBySlot(g.ctx, sl.ID)
	if errors.Is(err, store.ErrNotFound) {
		return 0
	}
	if err != nil {
		g.t.Fatal(err)
	}
	return a.ID
}

// guardRig is the fix lane over the real copies (copiesRig): a claim and a
// release of the PR's checkout go through the checkout's own pane guard
// (paneInPath, over the agents store's live sessions), and the fake
// runtime's fixer is a live session of the PR's fix owner row in its
// checkout from its start until a park closes it. kind is the checkout:
// "per-PR" (example/shop, no fix copies) or "fix copy" (talkable/talkable,
// fix_copies = 1).
type guardRig struct {
	*harness
	r      *copiesRig
	fixes  *fakeMagnumFixes
	ref    PRRef
	origin string
	head   string
	pushes int
}

// guardKinds are the two kinds of a fix checkout a guardRig claims.
var guardKinds = []string{"per-PR", "fix copy"}

func newGuardRig(t *testing.T, kind string) *guardRig {
	t.Helper()
	g := &guardRig{}
	if kind == "fix copy" {
		g.r = newFixRig(t, 1, 1)
		g.origin, g.ref = g.r.origin, PRRef{Repo: "talkable/talkable", Number: 7}
		g.r.cfg.Watches = append(g.r.cfg.Watches, config.Watch{Owner: "talkable", Include: []string{"talkable"}})
	} else {
		g.r = newFixRig(t, 1, 0)
		g.origin, g.ref = g.r.addShop(), PRRef{Repo: "example/shop", Number: 7}
	}
	cfg := g.r.cfg
	watch := &cfg.Watches[len(cfg.Watches)-1]
	watch.Identity, watch.FixIdentity = "talkable-app", "fixer-app"
	cfg.Factory.Fix = config.FactoryFixOn
	cfg.Identities = append(cfg.Identities,
		config.Identity{Name: "zhuravel", Kind: "gh", Login: "zhuravel"},
		config.Identity{Name: "fixer-app", Kind: "app", Login: "fixer-app[bot]", AppID: 5, UserID: 99, TokenRepositories: []string{"shop", "talkable"}},
		config.Identity{Name: "talkable-app", Kind: "app", Login: "talkable[bot]", AppID: 6, UserID: 98})
	g.harness = newHarness(t, func(d *Deps) {
		d.Registry, d.Copies, d.Clock, d.Config = g.r.reg, g.r.c, g.r.clock.Now, cfg
		g.fixes = newFakeMagnumFixes(d.Registry)
		d.Fixes = g.fixes
	})
	g.cfg, g.clock, g.rt.now = cfg, g.r.clock, g.r.clock.Now
	g.fixes.reg, g.fixes.now = g.reg, g.r.clock.Now
	g.rt.fixer.reportDir = t.TempDir()
	g.fixes.handOver(g.ref)
	g.push()
	g.rt.fixer.onStart = func(s runtime.FixerStart) { g.liveIn(s.Work, s.Checkout) }
	g.rt.fixer.onParked = func(work int64) { g.closeFixer(work) }
	return g
}

// push moves the rig's PR to a new head, which magnum's registry reviewed:
// a claim at it runs the checkout's guard again (a claim at a head it
// already switched to runs no step of it twice).
func (g *guardRig) push() {
	g.t.Helper()
	g.pushes++
	g.head = g.r.pushPR(g.origin, 7, "fix.txt", fmt.Sprintf("v%d\n", g.pushes))
	n := fmt.Sprint(g.pushes)
	g.fixes.mu.Lock()
	defer g.fixes.mu.Unlock()
	g.fixes.prs[g.ref] = FixPR{Found: true, Open: true, URL: "https://github.com/" + g.ref.Repo + "/pull/7", Head: g.head, HeadRef: "fix-totals",
		BaseRef: "master", DefaultBranch: "master", Author: "zhuravel", Identity: "talkable-app", HasReview: true,
		Review: store.ReviewSummary{RunID: "r-review-" + n, SHA: g.head, URL: "https://github.com/" + g.ref.Repo + "/pull/7#pullrequestreview-" + n,
			Counts: [4]int{0, 1, 1, 0}, Event: "REQUEST_CHANGES"}}
}

// owner is PR work id's fix owner row in the agents store.
func (g *guardRig) owner(id int64) store.PR {
	g.t.Helper()
	pr, err := g.r.c.fixOwnerOf(g.ctx, id)
	if err != nil {
		g.t.Fatalf("the fix owner row of pr work %d: %v", id, err)
	}
	return pr
}

// liveIn makes a live fixer session of PR work id's owner row in dir.
func (g *guardRig) liveIn(id int64, dir string) store.Session {
	g.t.Helper()
	s, err := g.r.st.CreateSession(g.ctx, store.Session{PRID: g.owner(id).ID, Role: config.FactoryFixerRole, State: store.SessionLive, Cwd: new(dir)})
	if err != nil {
		g.t.Fatal(err)
	}
	return s
}

// closeFixer parks PR work id's live sessions in the agents store.
func (g *guardRig) closeFixer(id int64) {
	sessions, err := g.r.st.SessionsByPR(g.ctx, g.owner(id).ID)
	if err != nil {
		g.t.Error(err)
		return
	}
	for _, s := range sessions {
		if s.State == store.SessionLive {
			if err := g.r.st.TransitionSession(g.ctx, s.ID, nil, store.SessionParked, nil); err != nil {
				g.t.Error(err)
			}
		}
	}
}

// leaveFixer leaves the fixer of an earlier loop of the rig's PR live and
// idle in its checkout, with no record of a park the factory owes (an
// older build's, or a crash's): the checkout claimed once, the fixer's
// session live in it, its run ended; then the PR moves to a new head,
// whose fix is queued. It returns the PR's work and the checkout.
func (g *guardRig) leaveFixer() (registry.PRWork, FixCheckout) {
	g.t.Helper()
	w := g.queueFix(g.ref, g.head)
	fc, err := g.r.c.ClaimFix(g.ctx, w)
	if err != nil {
		g.t.Fatalf("the earlier loop's claim: %v", err)
	}
	g.liveIn(w.ID, fc.Path)
	g.push()
	w = g.queueFix(g.ref, g.head)
	g.rt.mu.Lock()
	g.rt.liveRunLocked(w.ID, "r-earlier")
	if g.rt.fixer.runs == nil {
		g.rt.fixer.runs = map[string]runtime.FixerRunState{}
	}
	g.rt.fixer.runs["r-earlier"] = runtime.FixerRunState{State: store.RunEnded}
	g.rt.mu.Unlock()
	return w, fc
}

// liveSessionsIn are the live sessions of the agents store in dir.
func (g *guardRig) liveSessionsIn(dir string) []store.Session {
	g.t.Helper()
	live, err := g.r.st.LiveSessions(g.ctx)
	if err != nil {
		g.t.Fatal(err)
	}
	var out []store.Session
	for _, s := range live {
		if store.Deref(s.Cwd) == dir {
			out = append(out, s)
		}
	}
	return out
}

// A new loop's first claim parks the fixer an earlier loop left idle in
// the PR's checkout, then claims, in either kind of checkout (FS1): the
// claim's pane guard refuses any live session there, the PR's own idle
// fixer included, and the park in StartFixer came only after the claim,
// so the loop waited for its checkout for good (the live case: 7 hours).
// The turn goes out within two ticks, after one park.
func TestALoopsFirstClaimParksTheIdleFixerAnEarlierLoopLeftInItsCopy(t *testing.T) {
	for _, kind := range guardKinds {
		t.Run(kind, func(t *testing.T) {
			g := newGuardRig(t, kind)
			w, fc := g.leaveFixer()
			g.fixTick()
			if starts := g.rt.fixerStarts(); len(starts) != 1 || starts[0].Checkout != fc.Path {
				t.Fatalf("fixer starts %+v, want the new loop's turn in %s within two ticks (fix.waits %+v)", starts, fc.Path,
					g.events(0, "fix.waits"))
			}
			if parks := g.rt.fixer.parks; !slices.Equal(parks, []int64{w.ID}) {
				t.Fatalf("parks %v, want the earlier fixer's alone", parks)
			}
			if live := g.liveSessionsIn(fc.Path); len(live) != 1 || store.Deref(live[0].Cwd) != fc.Path {
				t.Fatalf("live sessions in the checkout %+v, want the new fixer's alone", live)
			}
		})
	}
}

// A person in the pane of the fixer an earlier loop left keeps it: the new
// loop's first claim waits, naming you, with nothing parked and no claim,
// and goes on once you left the pane.
func TestALoopsFirstClaimWaitsWhileAPersonIsInTheEarlierFixersPane(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	w := h.queueFix(shopPR, headA)
	h.rt.mu.Lock()
	h.rt.liveRunLocked(w.ID, "r-earlier")
	h.rt.fixer.runs = map[string]runtime.FixerRunState{"r-earlier": {State: store.RunEnded}}
	h.rt.fixer.you = true
	h.rt.mu.Unlock()
	for range 3 {
		h.fixTick()
	}
	if parks, claims := h.rt.fixer.parks, h.copies.fixClaims(); len(parks) != 0 || claims != 0 {
		t.Fatalf("parks %v and %d claims while you are in the earlier fixer's pane, want none", parks, claims)
	}
	if evs := h.eventsWith("fix.waits", "you are in the fx-fixer pane of the fixer an earlier loop left"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want one naming you", h.events(0, "fix.waits"))
	}
	if got := h.work(w.ID); got.Phase != registry.PRWorkFixing {
		t.Fatalf("the loop is %s, want fixing, waiting", got.Phase)
	}
	h.rt.mu.Lock()
	h.rt.fixer.you = false
	h.rt.mu.Unlock()
	h.fixTick()
	if parks := h.rt.fixer.parks; !slices.Equal(parks, []int64{w.ID}) {
		t.Fatalf("parks %v once you left, want the earlier fixer's", parks)
	}
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts once you left, want the loop's turn", n)
	}
}

// The park before a first claim is the PR's own fixer's alone: a session
// of another PR's in the checkout still refuses the claim, as before, and
// stays live; the loop waits naming it, and claims once it is gone.
func TestALoopsFirstClaimStillRefusesAnotherPRsSessionInTheCopy(t *testing.T) {
	g := newGuardRig(t, "per-PR")
	w, fc := g.leaveFixer()
	task, err := g.r.owner(g.ctx, g.r.task("PR-1"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := g.r.st.CreateSession(g.ctx, store.Session{PRID: task.ID, Role: "fx-writer", State: store.SessionLive,
		Cwd: new(fc.Path + "/app")})
	if err != nil {
		t.Fatal(err)
	}
	g.fixTick()
	if n := len(g.rt.fixerStarts()); n != 0 {
		t.Fatalf("%d fixer starts beside another PR's session in the checkout, want none", n)
	}
	if s, err := g.r.st.SessionByID(g.ctx, other.ID); err != nil || s.State != store.SessionLive {
		t.Fatalf("the other PR's session is %s (%v), want still live", s.State, err)
	}
	if parks := g.rt.fixer.parks; !slices.Equal(parks, []int64{w.ID}) {
		t.Fatalf("parks %v, want the PR's own earlier fixer's alone", parks)
	}
	if evs := g.eventsWith("fix.claim", "a pane runs in it: the fx-writer session works in"); len(evs) != 1 {
		t.Fatalf("fix.claim %+v, want the claim refused over the other PR's session", g.events(0, "fix.claim"))
	}
	if err := g.r.st.TransitionSession(g.ctx, other.ID, nil, store.SessionClosed, nil); err != nil {
		t.Fatal(err)
	}
	g.clock.Add(claimBackoff(1))
	g.fixTick()
	if n := len(g.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts once the other session closed, want the loop's turn", n)
	}
}

// A first claim that parks an earlier fixer of another identity says so
// once (fix.pane_renewed), at the park (FS2): StartFixer then finds no
// fixer to park, so the word its own park gave would be lost.
func TestAFirstClaimThatParksAFixerOfAnotherIdentitySaysPaneRenewedOnce(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	w := h.queueFix(shopPR, headA)
	h.rt.mu.Lock()
	h.rt.liveRunLocked(w.ID, "r-earlier")
	h.rt.fixer.runs = map[string]runtime.FixerRunState{"r-earlier": {State: store.RunEnded}}
	h.rt.fixer.identity = map[int64]string{w.ID: "other-app"}
	h.rt.mu.Unlock()
	for range 2 {
		h.fixTick()
	}
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts, want the loop's turn", n)
	}
	if evs := h.eventsWith("fix.pane_renewed", "the fixer's pane acted as another identity"); len(evs) != 1 {
		t.Fatalf("fix.pane_renewed %+v, want it once", h.events(0, "fix.pane_renewed"))
	}
}

// A park herdr refuses as busy (a run that began between the look and the
// park, an agent working or blocked) is a wait of the loop's (FS3), never
// its failure: no claim, no fix.failed, and the next tick parks and claims.
func TestAParkRefusedAsBusyLeavesTheLoopWaitingAndTheNextTickParks(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	w := h.queueFix(shopPR, headA)
	h.rt.mu.Lock()
	h.rt.liveRunLocked(w.ID, "r-earlier")
	h.rt.fixer.runs = map[string]runtime.FixerRunState{"r-earlier": {State: store.RunEnded}}
	h.rt.fixer.leftErr = fmt.Errorf("agents: park pr 1: fx-fixer is working: %w", agents.ErrBusy)
	h.rt.mu.Unlock()
	h.tick()
	if got := h.work(w.ID); got.Phase != registry.PRWorkFixing || len(h.events(0, "fix.failed")) != 0 {
		t.Fatalf("after a busy park the loop is %s with fix.failed %+v, want fixing, waiting", got.Phase, h.events(0, "fix.failed"))
	}
	if n := h.copies.fixClaims(); n != 0 {
		t.Fatalf("%d claims after a busy park, want none", n)
	}
	if evs := h.eventsWith("fix.waits", "the fixer an earlier loop left is busy"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the busy park's", h.events(0, "fix.waits"))
	}
	h.rt.mu.Lock()
	h.rt.fixer.leftErr = nil
	h.rt.mu.Unlock()
	h.fixTick()
	if parks := h.rt.fixer.parks; !slices.Equal(parks, []int64{w.ID}) {
		t.Fatalf("parks %v at the next tick, want the earlier fixer's", parks)
	}
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts, want the loop's turn", n)
	}
}
