package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// What waits on a place that may be gone (the S13 fix review): a session a
// restart ended waits in the resume list without a job's loop taking it
// back, and a mark that a bound place is gone is asked about once more no
// sooner than a later tick and 30 s after it.

// A resume job whose session's destination is not listed when it looks
// (herdr.Snapshot.Unlisted) makes one pass and ends (the S13 fix review's
// P2-1): the session it tried waits in the resume list for the reconcile,
// never for the job's own loop, which would take it back at once and look
// again, and again, holding the daemon's one heavy worker while the
// destination does not answer. A later job of the PR tries it once more,
// in one pass again.
func TestAResumeJobWhoseDestinationIsNotListedEndsAfterOnePass(t *testing.T) {
	r := newGoneRig(t)
	ss, err := r.st.SessionsByPR(r.ctx, r.sandbox.ID)
	if err != nil || len(ss) != 1 {
		t.Fatalf("%v %v", ss, err)
	}
	if err := r.st.TransitionSession(r.ctx, ss[0].ID, []string{store.SessionLive}, store.SessionLost, nil); err != nil {
		t.Fatal(err)
	}
	r.hd.mu.Lock()
	r.hd.unlisted = []string{"rex:"}
	r.hd.mu.Unlock()
	looks := func() int {
		r.hd.mu.Lock()
		defer r.hd.mu.Unlock()
		return r.hd.calls
	}
	r.e.keepRestartLost(r.sandbox.ID, []int64{ss[0].ID})
	before := len(starts(r.harness, r.sandbox.ID))
	for job := 1; job <= 2; job++ {
		from := looks()
		ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		err := r.e.resumePanesJob(r.sandbox.ID)(ctx)
		cancel()
		if err != nil {
			t.Fatalf("resume job %d = %v after %d looks at the panes, want it to end by itself", job, err, looks()-from)
		}
		if n := looks() - from; n != 1 {
			t.Fatalf("resume job %d looked at the panes %d times, want one pass", job, n)
		}
	}
	if got := starts(r.harness, r.sandbox.ID)[before:]; len(got) != 0 {
		t.Fatalf("resumed %q in a pane that is not listed", got)
	}
	if ids := r.e.takeRestartLost(r.sandbox.ID); !slices.Equal(ids, []int64{ss[0].ID}) {
		t.Fatalf("the restart's sessions that wait %v, want the sandbox's kept for the reconcile", ids)
	}
}

// A session a restart ended in a pane of a routed place marked gone waits
// in the resume list (the S13 fix review's P3-3): when the place, asked
// once more, answers present (Rex restored its sessions late), the pass
// that the mark's end queues resumes it in its own pane, once, as S10
// resumes any session a restart ended. A reconcile while the mark holds
// resumes nothing there and closes none of the PR's panes, so the one the
// session waits to resume in is still there.
func TestASessionAGoneMarkHeldResumesInItsPaneOnceThePlaceAnswersPresent(t *testing.T) {
	r := newGoneRig(t)
	r.ag.resumeParked = true
	if err := r.moveTick(); err != nil { // the daemon's first tick, and its reconcile
		t.Fatal(err)
	}
	ss, err := r.st.SessionsByPR(r.ctx, r.sandbox.ID)
	if err != nil || len(ss) != 1 {
		t.Fatalf("%v %v", ss, err)
	}
	if err := r.st.TransitionSession(r.ctx, ss[0].ID, []string{store.SessionLive}, store.SessionLost, nil); err != nil {
		t.Fatal(err)
	}
	r.hd.mu.Lock()
	r.hd.panes = append(r.hd.panes, herdr.Pane{ID: "rex:p1", WorkspaceID: "rex:g1"}) // a shell again
	r.hd.mu.Unlock()
	r.setGone(true) // Rex answered before it restored its sessions
	r.e.checkRouted(r.ctx, terminal.BackendRex, r.old)
	if r.e.routes.goneWhy(terminal.BackendRex) == "" {
		t.Fatal("Rex's place not marked gone")
	}
	before := len(starts(r.harness, r.sandbox.ID))
	r.e.resumeLostPanes(r.ctx, "zhuravel/sandbox#5", r.sandbox.ID, ss[0].ID)
	r.settle()
	if got := starts(r.harness, r.sandbox.ID)[before:]; len(got) != 0 {
		t.Fatalf("resumed %q in a pane of a place marked gone", got)
	}

	snap, err := r.hd.Snapshot(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	closes := func() int {
		return len(slices.DeleteFunc(r.ag.all(), func(c string) bool { return c != fmt.Sprintf("close_panes_in:%d", r.sandbox.ID) }))
	}
	closed := closes()
	r.e.closeLeftoverPanesOf(r.ctx, r.sandbox.ID, snap) // a reconcile while the mark holds
	if got := starts(r.harness, r.sandbox.ID)[before:]; len(got) != 0 {
		t.Fatalf("the reconcile resumed %q in a pane of a place marked gone", got)
	}
	if closes() != closed {
		t.Fatal("the reconcile closed the retired panes of a PR whose session waits to resume in its pane")
	}

	r.setGone(false) // restored: the second ask finds it present
	r.clock.Add(30 * time.Second)
	if err := r.moveTick(); err != nil {
		t.Fatal(err)
	}
	if why := r.e.routes.goneWhy(terminal.BackendRex); why != "" {
		t.Fatalf("Rex's place still marked gone (%q) though it answered present", why)
	}
	if got := starts(r.harness, r.sandbox.ID)[before:]; !slices.Equal(got, []string{ss[0].Role + ":conv-s-5"}) {
		t.Fatalf("starts once the place answered present = %q, want the session resumed in its pane once", got)
	}
	if evs := r.events(evResumed); len(evs) != 1 || !strings.Contains(evs[0].Message, "rex:p1") {
		t.Fatalf("%s events %+v, want one naming its pane", evResumed, evs)
	}
	r.clock.Add(time.Minute)
	if err := r.moveTick(); err != nil {
		t.Fatal(err)
	}
	r.e.closeLeftoverPanes(r.ctx)
	if got := starts(r.harness, r.sandbox.ID)[before:]; len(got) != 1 {
		t.Fatalf("starts %q after the next tick and a reconcile, want the one resume alone", got)
	}
}

// A routed place marked gone is asked once more no sooner than 30 s after
// its mark, whatever the ticks between (the S13 fix review's P3-2): a tick
// that a kick starts a second after the mark's (`magnum review`, a pause, a
// drain) asks nothing and forgets nothing, since Rex's restore of its
// sessions takes time, not a number of ticks. The first tick 30 s after
// the mark asks once more and, the place gone still, binds the config's
// place anew.
func TestATickAKickStartsRightAfterARoutedPlacesGoneMarkDoesNotAct(t *testing.T) {
	r := newGoneRig(t)
	r.setGone(true)
	r.restarted(1)
	r.ma.since()
	if err := r.moveTick(); err != nil { // the mark
		t.Fatal(err)
	}
	if r.e.routes.goneWhy(terminal.BackendRex) == "" {
		t.Fatal("Rex's place not marked gone")
	}
	marked, _ := r.asked()
	r.clock.Add(time.Second)
	if err := r.moveTick(); err != nil { // a kicked tick
		t.Fatal(err)
	}
	if all, _ := r.asked(); len(all) != len(marked) {
		t.Fatalf("a tick a second after the mark asked %+v, want nothing", all[len(marked):])
	}
	if ids := r.idsOf(r.sandbox.ID); len(ids) != 2 {
		t.Fatalf("a tick a second after the mark forgot Rex's PR's ids (%v)", ids)
	}
	if why := r.e.routeWait(r.sandbox.ID, "zhuravel/sandbox"); !strings.Contains(why, "30s") {
		t.Fatalf("the sandbox's PR waits %q, want it to say the second ask comes 30s after the mark", why)
	}
	r.clock.Add(28 * time.Second)
	if err := r.moveTick(); err != nil { // 29 s after the mark: the floor is 30 s, not less
		t.Fatal(err)
	}
	if all, _ := r.asked(); len(all) != len(marked) {
		t.Fatalf("a tick 29 s after the mark asked %+v, want nothing", all[len(marked):])
	}
	if ids := r.idsOf(r.sandbox.ID); len(ids) != 2 {
		t.Fatalf("a tick 29 s after the mark forgot Rex's PR's ids (%v)", ids)
	}
	r.clock.Add(time.Second)
	if err := r.moveTick(); err != nil {
		t.Fatal(err)
	}
	if all, _ := r.asked(); len(all) < len(marked)+1 || all[len(marked)].Scope != r.old.Scope {
		t.Fatalf("the tick 30 s after the mark asked %+v, want the bound place once more first", all[len(marked):])
	}
	if ids := r.idsOf(r.sandbox.ID); len(ids) != 0 {
		t.Fatalf("Rex's PR keeps ids %v once its place, asked once more, is gone still", ids)
	}
	if rb := r.routes.rebound(); len(rb) != 1 || rb[0].Scope != rexScope {
		t.Fatalf("rebinds %+v, want the config's place bound anew", rb)
	}
}

// The daemon's own bound place that its check every 10 minutes finds gone
// is not acted on in that check's own tick (the S13 fix review's P3-1):
// the check runs at the top of the tick, right before the idle restart
// that would ask the place once more a few milliseconds later. Nor does a
// tick a kick starts a second later act on it (P3-2). The first tick 30 s
// after the mark asks once more and, gone still, binds the place again.
func TestTheOwnPlaceThePeriodicCheckFindsGoneIsNotActedOnInItsOwnTick(t *testing.T) {
	var bd *binder
	h := newHarness(t, withPanesInYours, withBinder(&bd), boundOn(boundRex))
	pr := h.reviewedPR(2, "b1")
	bd.set(func(b *binder) { b.gone[rexID1] = true; b.ids["reviews"] = rexID2 }) // closed by hand
	h.advance(boundCheckEvery)
	asked := bd.count()
	if err := h.moveTick(); err != nil {
		t.Fatalf("the tick of the check = %v, want no rebind in it", err)
	}
	if h.e.rebindWhy() == "" {
		t.Fatal("the check every 10 minutes did not mark the gone place")
	}
	if n := bd.count() - asked; n != 1 {
		t.Fatalf("%d asks in the tick of the check, want its own alone", n)
	}
	h.advance(time.Second)
	if err := h.moveTick(); err != nil {
		t.Fatalf("a tick a second after the mark = %v, want no rebind", err)
	}
	if n := bd.count() - asked; n != 1 {
		t.Fatalf("%d asks by a tick a second after the mark, want none more", n-1)
	}
	if ids := h.herdrIDPRs(); !slices.Contains(ids, pr.ID) {
		t.Fatalf("PRs with ids %v, want PR %d's kept until the second ask", ids, pr.ID)
	}
	if evs := h.events("herdr.panes_gone"); len(evs) != 1 || !strings.Contains(evs[0].Message, "30s") {
		t.Fatalf("herdr.panes_gone events %+v, want one saying the second ask comes 30s from the mark at the soonest", evs)
	}
	h.advance(28 * time.Second)
	if err := h.moveTick(); err != nil { // 29 s after the mark: the floor is 30 s, not less
		t.Fatalf("a tick 29 s after the mark = %v, want no rebind", err)
	}
	if n := bd.count() - asked; n != 1 {
		t.Fatalf("%d asks by a tick 29 s after the mark, want none more", n-1)
	}
	if ids := h.herdrIDPRs(); !slices.Contains(ids, pr.ID) {
		t.Fatalf("PRs with ids %v, want PR %d's kept 29 s after the mark", ids, pr.ID)
	}
	h.advance(time.Second)
	if err := h.moveTick(); !errors.Is(err, ErrRestartForPanes) {
		t.Fatalf("the tick 30 s after the mark = %v, want the place bound again", err)
	}
	if ids := h.herdrIDPRs(); slices.Contains(ids, pr.ID) {
		t.Fatalf("PRs with ids %v, want PR %d's forgotten", ids, pr.ID)
	}
}

// A mark whose ask took longer than 30 s (a loaded machine, a server slow
// to answer) is still not acted on in the tick that set it (the S13 fix
// review's P3-1): the act waits for a later tick as well as for 30 s after
// the ask began, for the daemon's own place (its check every 10 minutes)
// and a watch's routed one (its restart notice) alike. The next tick acts.
func TestAMarkWhoseAskTookLongerThanThirtySecondsIsNotActedOnInItsOwnTick(t *testing.T) {
	storetest.Parallel(t)
	t.Run("the daemon's own place", func(t *testing.T) {
		var bd *binder
		h := newHarness(t, withPanesInYours, withBinder(&bd), boundOn(boundRex))
		pr := h.reviewedPR(2, "b1")
		bd.set(func(b *binder) {
			b.gone[rexID1], b.ids["reviews"] = true, rexID2
			b.onGone = func() { h.clock.Add(31 * time.Second) }
		})
		h.advance(boundCheckEvery)
		asked := bd.count()
		if err := h.moveTick(); err != nil {
			t.Fatalf("the tick of the slow check = %v, want no rebind in it", err)
		}
		if h.e.rebindWhy() == "" {
			t.Fatal("the check did not mark the gone place")
		}
		if n := bd.count() - asked; n != 1 {
			t.Fatalf("%d asks in the tick of the check, want its own alone", n)
		}
		if ids := h.herdrIDPRs(); !slices.Contains(ids, pr.ID) {
			t.Fatalf("PRs with ids %v, want PR %d's kept until the second ask", ids, pr.ID)
		}
		if err := h.moveTick(); !errors.Is(err, ErrRestartForPanes) {
			t.Fatalf("the next tick = %v, want the place bound again", err)
		}
	})
	t.Run("a watch's routed place", func(t *testing.T) {
		r := newGoneRig(t)
		r.setGone(true)
		r.mu.Lock()
		r.slow = 31 * time.Second
		r.mu.Unlock()
		r.restarted(1)
		r.ma.since()
		if err := r.moveTick(); err != nil {
			t.Fatal(err)
		}
		if r.e.routes.goneWhy(terminal.BackendRex) == "" {
			t.Fatal("Rex's place not marked gone")
		}
		if all, _ := r.asked(); len(all) != 1 {
			t.Fatalf("the tick of the slow ask asked %+v, want its own ask alone", all)
		}
		if ids := r.idsOf(r.sandbox.ID); len(ids) != 2 || len(r.routes.rebound()) != 0 {
			t.Fatalf("the tick of the slow ask forgot Rex's PR's ids (%v) or opened Rex anew (%+v)", ids, r.routes.rebound())
		}
		if err := r.moveTick(); err != nil {
			t.Fatal(err)
		}
		if ids := r.idsOf(r.sandbox.ID); len(ids) != 0 || len(r.routes.rebound()) != 1 {
			t.Fatalf("the next tick left Rex's PR's ids %v and rebinds %+v, want them forgotten and the place bound anew", ids,
				r.routes.rebound())
		}
	})
}

// A mark that a layout sets after the tick's moves of the watches (a
// round's layout that finds its routed place gone) holds the watch's other
// PRs in that tick's dispatch and in `magnum open` (routeWait), though the
// moves' holds of that tick were set before it: no round starts on a place
// about to be left (the S13 fix review's P3-4, m28).
func TestAGoneMarkALayoutSetsAfterTheWatchesMovesHoldsTheWatchsPRs(t *testing.T) {
	r := newGoneRig(t)
	if err := r.moveTick(); err != nil { // the moves of this tick, nothing gone
		t.Fatal(err)
	}
	r.setGone(true)
	if err := r.e.layoutGone(r.ctx, terminal.BackendRex, placeGone()); !errors.Is(err, errPlaceRebinding) {
		t.Fatalf("the layout's error %v, want it named the place's", err)
	}
	repo, err := r.st.RepoByFullName(r.ctx, "zhuravel/sandbox")
	if err != nil {
		t.Fatal(err)
	}
	other := r.sandboxPR(6, "rex:g2", "rex:p2")
	g := r.e.prGate(r.ctx, other, repo, r.cfg.WatchFor("zhuravel/sandbox"), tickState{}, r.clock.Now())
	if g.reason != WaitPanes || !strings.Contains(g.text, "bound again") {
		t.Fatalf("the watch's other PR's gate %+v, want it held while its place is marked gone", g)
	}
}

// The rebind of the daemon's own place that is gone keeps the ids of a
// watch routed to any other backend (the S13 fix review's P3-4, m35): own
// Rex with a watch on herdr-core, and own herdr-core with a watch on Rex,
// as TestTheOwnBindingsRebindLeavesARoutedWatchsPanesWhereTheyAre does for
// own Rex with a watch on herdr.
func TestTheOwnRebindKeepsTheIDsOfAWatchOnAnyOtherBackend(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name      string
		own       terminal.Endpoint
		watch     string
		place     func(h *harness) terminal.Endpoint
		ws, pane  string
		goneOwn   func(b *binder)
		restartOf string
	}{
		{name: "own Rex, watch on herdr-core", own: boundRex, watch: terminal.BackendHerdrCore,
			place: func(h *harness) terminal.Endpoint {
				h.cfg.HerdrCore.Socket, h.cfg.HerdrCore.ReviewSpace = coreSock, "reviews"
				p := h.cfg.ReviewPanesOn(terminal.BackendHerdrCore)
				p.Instance = "core-1"
				return p
			},
			ws: "hc:space:1", pane: "hc:t1",
			goneOwn:   func(b *binder) { b.gone[rexID1] = true; b.ids["reviews"] = rexID2 },
			restartOf: herdrshim.WhyPanesGone},
		{name: "own herdr-core, watch on Rex", own: boundCore, watch: terminal.BackendRex,
			place: func(h *harness) terminal.Endpoint {
				h.cfg.Rex.Socket, h.cfg.Rex.ReviewSession = rexSock, "reviews"
				p := h.cfg.ReviewPanesOn(terminal.BackendRex)
				p.Scope = rexID1
				return p
			},
			ws: "rex:g1", pane: "rex:p1",
			goneOwn:   func(b *binder) { b.core = "core-2" },
			restartOf: herdrshim.WhyNewState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bd *binder
			var ma *moveAgents
			var routes *fakeRoutes
			h := newHarness(t, withPanesInYours, withBinder(&bd), boundOn(tc.own), withMoveAgents(&ma), func(h *harness) {
				routes = newFakeRoutes(tc.own)
				h.d.Routes = routes
			})
			own := h.reviewedPR(2, "b1")
			if ids := h.idsOf(own.ID); len(ids) == 0 {
				t.Fatal("the own binding's PR has no ids")
			}
			place := tc.place(h)
			h.cfg.Watches[1].Panes = tc.watch
			routed := h.sandboxPR(5, tc.ws, tc.pane)
			raw, _ := json.Marshal(place.Recorded())
			if err := h.st.SetKV(h.ctx, store.KVRoutedPanes(tc.watch), string(raw)); err != nil {
				t.Fatal(err)
			}
			routes.mu.Lock()
			routes.dests[tc.watch] = app.Dest{Backend: tc.watch, Binding: place}
			routes.restarts[""] = herdrshim.Restart{N: 1, At: h.clock.Now(), Why: tc.restartOf}
			routes.mu.Unlock()
			bd.set(tc.goneOwn)
			h.tick()
			if h.e.rebindWhy() == "" {
				t.Fatal("no rebind")
			}
			ma.since()
			h.advance(30 * time.Second)
			if err := h.moveTick(); !errors.Is(err, ErrRestartForPanes) {
				t.Fatalf("the idle tick = %v, want the own binding bound again", err)
			}
			if ids := h.idsOf(routed.ID); !slices.Equal(ids, []string{tc.pane, tc.ws}) && !slices.Equal(ids, []string{tc.ws, tc.pane}) {
				t.Fatalf("the routed PR's ids %v, want them kept: its place is there", ids)
			}
			if seen, _ := ma.parkedBefore(routed.ID); seen {
				t.Fatal("the routed PR was parked")
			}
			if ids := h.idsOf(own.ID); len(ids) != 0 {
				t.Fatalf("the own binding's PR keeps ids %v of a place that is gone", ids)
			}
		})
	}
}

// A pane a session waits to resume in (a restart of the pane server ended
// it and its place did not answer yet: restartLost) stays through the close
// after a lost session (closePanesJob), as the reconcile already leaves it
// (the S13 fix review's P3-4), and that close closes as before once nothing
// waits. A park that worked (closeRetiredPanes) takes the sessions that wait
// first, for the PR's next round, and then closes the retired panes, theirs
// among them (the T2 review's P3-3).
func TestNoCloseOfRetiredPanesTakesThePaneASessionWaitsToResumeIn(t *testing.T) {
	h := newHarness(t)
	h.open(prSpec{n: 4, head: "d1"})
	h.startup()
	h.tick()
	h.settle()
	pr := h.pr(4)
	closes := func() int {
		return len(slices.DeleteFunc(h.ag.all(), func(c string) bool { return c != fmt.Sprintf("close_panes:%d", pr.ID) }))
	}
	h.e.keepRestartLost(pr.ID, []int64{41})
	before := closes()
	if err := h.e.closePanesJob(pr.ID)(h.ctx); err != nil {
		t.Fatal(err)
	}
	if n := closes() - before; n != 0 {
		t.Fatalf("the close after a lost session closed the PR's retired panes %d times while a session waits to resume in its pane, want none", n)
	}
	if !h.e.restartWaits(pr.ID) {
		t.Fatal("the close after a lost session took the session that waits")
	}
	h.e.closeRetiredPanes(h.ctx, pr)
	if n := closes() - before; n != 1 {
		t.Fatalf("the park closed the PR's retired panes %d times, want once", n)
	}
	if ids := h.e.takeRestartLost(pr.ID); len(ids) != 0 {
		t.Fatalf("the sessions that wait after the park %v, want none: the next round resumes them", ids)
	}
	if err := h.e.closePanesJob(pr.ID)(h.ctx); err != nil {
		t.Fatal(err)
	}
	if n := closes() - before; n != 2 {
		t.Fatalf("closed the PR's retired panes %d times once nothing waits, want twice", n)
	}
}

// A gone mark that clears while the PR's resume job runs (the S13 fix-2
// review's P3-3): the tick finds the place present, drops the mark and
// queues a pass, which the running job's key refuses. The job looks at the
// mark once more before it puts back what waits, and makes one more pass:
// the session the mark held resumes in its pane now, not at the reconcile,
// and once. Here the judge's loss comes while the job takes its first look
// (the reviewer's mark held), and the mark clears at its second.
func TestAGoneMarkThatClearsWhileTheResumeJobRunsResumesItsSessionOnce(t *testing.T) {
	r := newGoneRig(t)
	r.ag.resumeParked = true
	if err := r.moveTick(); err != nil { // the daemon's first tick, and its reconcile
		t.Fatal(err)
	}
	ss, err := r.st.SessionsByPR(r.ctx, r.sandbox.ID)
	if err != nil || len(ss) != 1 {
		t.Fatalf("%v %v", ss, err)
	}
	review := ss[0]
	if err := r.st.TransitionSession(r.ctx, review.ID, []string{store.SessionLive}, store.SessionLost, nil); err != nil {
		t.Fatal(err)
	}
	ws, pane := "rex:g1", "rex:p2"
	judge, err := r.st.CreateSession(r.ctx, store.Session{PRID: r.sandbox.ID, Role: store.RoleJudge, AgentName: new("mg-s-5-judge"),
		SessionID: new("conv-j-5"), HerdrWorkspaceID: &ws, HerdrPaneID: &pane, State: store.SessionLost})
	if err != nil {
		t.Fatal(err)
	}
	r.hd.mu.Lock()
	r.hd.panes = append(r.hd.panes, herdr.Pane{ID: "rex:p1", WorkspaceID: "rex:g1"}, herdr.Pane{ID: "rex:p2", WorkspaceID: "rex:g1"})
	r.hd.mu.Unlock()
	r.setGone(true) // Rex answered before it restored its sessions
	r.e.checkRouted(r.ctx, terminal.BackendRex, r.old)
	if r.e.routes.goneWhy(terminal.BackendRex) == "" {
		t.Fatal("Rex's place not marked gone")
	}

	const subject = "zhuravel/sandbox#5"
	looks := 0
	r.hd.mu.Lock()
	r.hd.onSnapshot = func() {
		looks++
		switch looks {
		case 1: // the judge's loss arrives: the job's key refuses its own job
			r.e.resumeLostPanes(r.ctx, subject, r.sandbox.ID, judge.ID)
		case 2: // a later tick finds Rex present: the mark goes, and its pass is refused too
			r.setGone(false)
			r.clock.Add(30 * time.Second)
			r.e.tickSeq.Add(1)
			if gone, wait := r.e.goneStill(r.ctx, terminal.BackendRex); gone != "" || wait != "" {
				t.Errorf("goneStill = %q, %q; want the mark dropped", gone, wait)
			}
		}
	}
	r.hd.mu.Unlock()
	before := len(starts(r.harness, r.sandbox.ID))
	r.e.resumeLostPanes(r.ctx, subject, r.sandbox.ID, review.ID)
	r.settle()
	want := []string{review.Role + ":conv-s-5", judge.Role + ":conv-j-5"} // sorted
	if got := starts(r.harness, r.sandbox.ID)[before:]; !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Fatalf("starts after the job = %q, want each session resumed in its pane once: %q", got, want)
	}
	if ids := r.e.takeRestartLost(r.sandbox.ID); len(ids) != 0 {
		t.Fatalf("sessions %v still wait after the job, want none", ids)
	}

	// Nothing resumes them again: not a later pass, not the reconcile.
	r.hd.mu.Lock()
	r.hd.onSnapshot = nil
	r.hd.mu.Unlock()
	r.e.queueResumes()
	r.settle()
	snap, err := r.hd.Snapshot(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.e.closeLeftoverPanesOf(r.ctx, r.sandbox.ID, snap)
	if got := starts(r.harness, r.sandbox.ID)[before:]; len(got) != 2 {
		t.Fatalf("starts %q, want the two resumes alone", got)
	}
}
