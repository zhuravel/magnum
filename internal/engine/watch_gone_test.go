package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// A routed destination's place that a restart may have taken (the S13
// review's P2-1): the mark of a gone place acts only as the daemon's own
// does, one ask later, and nothing resumes in a pane of a place the daemon
// is about to leave, nor forgets the ids of a PR another job holds.

// goneRig is a harness whose sandbox watch runs its review panes on Rex,
// recorded and opened at old (a session by its full id), with
// zhuravel/sandbox#5's live session there (rex:g1, rex:p1). Its bind
// answers ErrGone for old while gone is set, an error of a server that
// does not answer while silent is, and binds the config's label to
// rexScope otherwise; each ask is logged.
type goneRig struct {
	*harness
	ma      *moveAgents
	routes  *fakeRoutes
	old     terminal.Endpoint
	sandbox store.PR

	mu     sync.Mutex
	gone   bool
	silent bool
	slow   time.Duration // how long an ask that answers gone takes, on the harness's clock
	asks   []terminal.Endpoint
}

func newGoneRig(t *testing.T) *goneRig {
	t.Helper()
	r := &goneRig{}
	var binds []terminal.Endpoint
	r.harness = newHarness(t, withPanesInYours, withMoveAgents(&r.ma), withRoutes(&r.routes, &binds, nil))
	r.cfg.Watches[1].Panes = terminal.BackendRex
	r.old = r.cfg.ReviewPanesOn(terminal.BackendRex)
	r.old.Scope = "session:0000-old"
	raw, _ := json.Marshal(r.old.Recorded())
	if err := r.st.SetKV(r.ctx, store.KVRoutedPanes(terminal.BackendRex), string(raw)); err != nil {
		t.Fatal(err)
	}
	r.routes.dests[terminal.BackendRex] = app.Dest{Backend: terminal.BackendRex, Binding: r.old}
	r.sandbox = r.sandboxPR(5, "rex:g1", "rex:p1")
	r.e.d.BindPanes = func(_ context.Context, b terminal.Endpoint) (terminal.Endpoint, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.asks = append(r.asks, b)
		if b.Scope == r.old.Scope {
			if r.silent {
				return terminal.Endpoint{}, errors.New("rexterm: rex server.info: the server does not answer")
			}
			if r.gone {
				r.clock.Add(r.slow)
				return terminal.Endpoint{}, fmt.Errorf("rexterm: the Rex session %s is gone: %w", b.Scope, terminal.ErrGone)
			}
			return b, nil
		}
		b.Scope = rexScope
		return b, nil
	}
	return r
}

func (r *goneRig) setGone(gone bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gone = gone
}

func (r *goneRig) setSilent(silent bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.silent = silent
}

// asked are the places the bind was asked, and labels those of them that
// named no session (a bind of the config's label: a new session where the
// old one is gone).
func (r *goneRig) asked() (all, labels []terminal.Endpoint) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.asks {
		if b.Scope == "" {
			labels = append(labels, b)
		}
	}
	return slices.Clone(r.asks), labels
}

// restarted has Rex's bridge count restart n, which took every pane.
func (r *goneRig) restarted(n int) {
	r.routes.mu.Lock()
	r.routes.restarts[terminal.BackendRex] = herdrshim.Restart{N: n, At: r.clock.Now(), Why: herdrshim.WhyPanesGone}
	r.routes.mu.Unlock()
}

// A Rex server that restarted answers its first List before it restored
// its sessions (S11's P3-9 race): every pane is gone, and the ask at once
// finds no session by its id, so the place is marked gone. That tick
// forgets nothing and binds nothing: the mark acts no earlier than the
// next tick and 30 s after it (goneAskAfter), and only once the place,
// asked once more, is gone still.
// Restored by then, it answers present: the mark goes, nothing is
// forgotten, the config's label is never bound (a twin of the session Rex
// restored), the router opens nothing anew, the record stays, and the
// watch's PRs wait no more.
func TestARoutedPlaceThatAnswersPresentWhenAskedOnceMoreForgetsNothing(t *testing.T) {
	r := newGoneRig(t)
	r.setGone(true)
	r.restarted(1)
	r.ma.since()
	if err := r.moveTick(); err != nil {
		t.Fatal(err)
	}
	if ids := r.idsOf(r.sandbox.ID); len(ids) != 2 {
		t.Fatalf("the tick of the mark forgot Rex's PR's ids (%v): it acts no earlier than the next tick", ids)
	}
	if _, labels := r.asked(); len(labels) != 0 || len(r.routes.rebound()) != 0 {
		t.Fatalf("the tick of the mark bound the label (%+v) or opened Rex anew (%+v)", labels, r.routes.rebound())
	}
	if why := r.e.routes.goneWhy(terminal.BackendRex); why == "" {
		t.Fatal("Rex's place is not marked gone after its panes went and the ask found its session gone")
	}
	if why := r.e.routeWait(r.sandbox.ID, "zhuravel/sandbox"); why == "" {
		t.Fatal("the sandbox's PR does not wait while its watch's place is marked gone")
	}

	r.setGone(false) // Rex restored its sessions
	before, _ := r.asked()
	r.clock.Add(goneAskAfter) // the second ask comes no sooner
	if err := r.moveTick(); err != nil {
		t.Fatal(err)
	}
	all, labels := r.asked()
	if asks := all[len(before):]; len(asks) != 1 || asks[0].Scope != r.old.Scope {
		t.Fatalf("the next tick asked %+v, want the bound place once more", asks)
	}
	if why := r.e.routes.goneWhy(terminal.BackendRex); why != "" {
		t.Fatalf("Rex's place is still marked gone (%q) though it answered present", why)
	}
	if ids := r.idsOf(r.sandbox.ID); len(ids) != 2 {
		t.Fatalf("Rex's PR's ids %v, want them kept: its place is there", ids)
	}
	if seen, _ := r.ma.parkedBefore(r.sandbox.ID); seen {
		t.Fatal("Rex's PR was parked")
	}
	if len(labels) != 0 || len(r.routes.rebound()) != 0 {
		t.Fatalf("the label was bound (%+v) or Rex opened anew (%+v): a twin of the restored session", labels, r.routes.rebound())
	}
	if rec, ok := r.routedRecord(terminal.BackendRex); !ok || rec != r.old.Recorded() {
		t.Fatalf("Rex's record %+v, %v; want the old place kept", rec, ok)
	}
	if ev := r.events("herdr.watch_panes_back"); len(ev) != 1 || !strings.Contains(ev[0].Message, "answered present") {
		t.Fatalf("back events %+v, want one saying the place answered present", ev)
	}
	if why := r.e.routeWait(r.sandbox.ID, "zhuravel/sandbox"); why != "" {
		t.Fatalf("the sandbox's PR still waits (%q) once its place is back", why)
	}
	if _, ok := ReadWatchPanesMove(r.ctx, r.st, r.cfg.WatchName(&r.cfg.Watches[1])); ok {
		t.Fatal("a move of the watch is recorded once its place is back")
	}
}

// A routed place marked gone whose server does not answer the second ask
// keeps its mark: nothing is forgotten, bound or opened, the watch's PRs
// wait, and the next tick asks again (the S13 review's P2-1). Present by
// then, the mark goes and nothing is forgotten.
func TestARoutedPlaceMarkedGoneThatDoesNotAnswerTheSecondAskIsAskedAgain(t *testing.T) {
	r := newGoneRig(t)
	r.setGone(true)
	r.restarted(1)
	if err := r.moveTick(); err != nil {
		t.Fatal(err)
	}
	r.setGone(false)
	r.setSilent(true)
	before, _ := r.asked()
	r.clock.Add(goneAskAfter) // the second ask comes no sooner
	if err := r.moveTick(); err != nil {
		t.Fatal(err)
	}
	if all, _ := r.asked(); len(all) != len(before)+1 {
		t.Fatalf("the tick after the mark asked %+v, want the bound place once more", all[len(before):])
	}
	if why := r.e.routes.goneWhy(terminal.BackendRex); why == "" {
		t.Fatal("the mark went though the place did not answer")
	}
	if ids := r.idsOf(r.sandbox.ID); len(ids) != 2 {
		t.Fatalf("Rex's PR's ids %v, want them kept while its place does not answer", ids)
	}
	if _, labels := r.asked(); len(labels) != 0 || len(r.routes.rebound()) != 0 {
		t.Fatalf("the label was bound (%+v) or Rex opened anew (%+v) while its place did not answer", labels, r.routes.rebound())
	}
	if ev := r.events("herdr.watch_panes_back"); len(ev) != 0 {
		t.Fatalf("back events %+v while the place did not answer, want none", ev)
	}
	if why := r.e.routeWait(r.sandbox.ID, "zhuravel/sandbox"); why == "" {
		t.Fatal("the sandbox's PR does not wait while its place does not answer")
	}

	r.setSilent(false)
	before, _ = r.asked()
	if err := r.moveTick(); err != nil {
		t.Fatal(err)
	}
	if all, _ := r.asked(); len(all) != len(before)+1 || r.e.routes.goneWhy(terminal.BackendRex) != "" {
		t.Fatalf("the next tick asked %+v, and the mark is %q; want one more ask, and the mark gone", all[len(before):],
			r.e.routes.goneWhy(terminal.BackendRex))
	}
	if ids := r.idsOf(r.sandbox.ID); len(ids) != 2 {
		t.Fatalf("Rex's PR's ids %v, want them kept: its place is there", ids)
	}
}

// A session on a routed destination whose place is marked gone resumes
// nothing in its pane after the restart that ended it, as the daemon's own
// binding's does not while it is bound again: its ids are forgotten once
// the place, asked once more, is gone still, and the PR's next round
// resumes its conversation in the new place, so a resume now would run it
// twice. An event says why it waits.
func TestASessionOnARoutedPlaceThatIsGoneResumesNothingInItsPane(t *testing.T) {
	r := newGoneRig(t)
	r.ag.resumeParked = true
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
	r.setGone(true)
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
	evs := r.events(evResumeWaits)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "bound again") || !strings.Contains(evs[0].Message, "rex") {
		t.Fatalf("%s events %+v, want one saying Rex's place is bound again", evResumeWaits, evs)
	}
}

// A gone place's PR whose reservation another job holds (a resume after
// the restart, a fix, a whiteboard, an open) keeps its ids until that job
// ends, as a park waits for it: the job may be acting in the place right
// then. Once it ends, the next try forgets them, unparked, and the
// config's place is bound anew.
func TestAGonePlacesPRKeepsItsIDsWhileAnotherJobHoldsIt(t *testing.T) {
	r := newGoneRig(t)
	r.setGone(true)
	r.e.checkRouted(r.ctx, terminal.BackendRex, r.old)
	if !r.e.reserveSlotWork(r.sandbox.ID, restartResumeHeld) {
		t.Fatal("no reservation")
	}
	r.ma.since()
	r.clock.Add(goneAskAfter) // the second ask comes no sooner
	if err := r.moveTick(); err != nil {
		t.Fatal(err)
	}
	if ids := r.idsOf(r.sandbox.ID); len(ids) != 2 {
		t.Fatalf("Rex's PR forgot its ids (%v) while a job held it", ids)
	}
	if len(r.routes.rebound()) != 0 {
		t.Fatalf("Rex opened anew (%+v) while a PR held its ids", r.routes.rebound())
	}
	mv, ok := ReadWatchPanesMove(r.ctx, r.st, r.cfg.WatchName(&r.cfg.Watches[1]))
	if !ok || !strings.Contains(mv.Reason, restartResumeHeld) {
		t.Fatalf("the watch's move %+v, %v; want it waiting on the job's reservation", mv, ok)
	}
	r.e.endEviction(r.sandbox.ID)
	if err := r.moveTick(); err != nil {
		t.Fatal(err)
	}
	if ids := r.idsOf(r.sandbox.ID); len(ids) != 0 {
		t.Fatalf("Rex's PR keeps ids %v once the job ended", ids)
	}
	if seen, _ := r.ma.parkedBefore(r.sandbox.ID); seen {
		t.Fatal("Rex's PR was parked in a place that is gone")
	}
	if rb := r.routes.rebound(); len(rb) != 1 || rb[0].Scope != rexScope {
		t.Fatalf("rebinds %+v, want the config's place bound anew", rb)
	}
}

// The daemon's own binding gone for good (its Rex session closed: the ask
// once more finds it gone still) is bound again without parks, and only
// its own ids are forgotten: a watch routed to herdr, whose place is
// there and whose agents run, keeps its PR's ids, unparked and unforgotten,
// and its routed record, so its next rounds resume nothing a second time.
func TestTheOwnBindingsRebindLeavesARoutedWatchsPanesWhereTheyAre(t *testing.T) {
	var bd *binder
	var ma *moveAgents
	var routes *fakeRoutes
	h := newHarness(t, withPanesInYours, withBinder(&bd), boundOn(boundRex), withMoveAgents(&ma), func(h *harness) {
		routes = newFakeRoutes(boundRex)
		h.d.Routes = routes
	})
	own := h.reviewedPR(2, "b1")
	if ids := h.idsOf(own.ID); len(ids) == 0 {
		t.Fatal("the own binding's PR has no ids")
	}
	h.cfg.Watches[1].Panes = terminal.BackendHerdr
	routed := h.sandboxPR(5, "herdr:w5", "herdr:w5:p1")
	raw, _ := json.Marshal(h.cfg.ReviewPanesOn(terminal.BackendHerdr).Recorded())
	if err := h.st.SetKV(h.ctx, store.KVRoutedPanes(terminal.BackendHerdr), string(raw)); err != nil {
		t.Fatal(err)
	}
	bd.set(func(b *binder) { b.gone[rexID1] = true; b.ids["reviews"] = rexID2 }) // the own session gone for good
	routes.mu.Lock()
	routes.restarts[""] = herdrshim.Restart{N: 1, At: h.clock.Now(), Why: herdrshim.WhyPanesGone}
	routes.mu.Unlock()
	h.tick()
	if h.e.rebindWhy() == "" {
		t.Fatal("no rebind")
	}
	ma.since()
	h.advance(goneAskAfter) // the second ask comes no sooner
	if err := h.moveTick(); !errors.Is(err, ErrRestartForPanes) {
		t.Fatalf("the idle tick = %v, want the own binding bound again", err)
	}
	if ids := h.idsOf(routed.ID); !slices.Equal(ids, []string{"herdr:w5", "herdr:w5:p1"}) {
		t.Fatalf("the routed PR's ids %v, want them kept: its place is there", ids)
	}
	if seen, _ := ma.parkedBefore(routed.ID); seen {
		t.Fatal("the routed PR was parked")
	}
	if ids := h.idsOf(own.ID); len(ids) != 0 {
		t.Fatalf("the own binding's PR keeps ids %v of a place that is gone", ids)
	}
	if v, ok := kvValue(h, store.KVRoutedPanes(terminal.BackendHerdr)); !ok || v != string(raw) {
		t.Fatalf("the routed record %q, %v; want it kept", v, ok)
	}
}

// A routed destination whose server does not answer (Routes.Down, the S13
// review's P3-2) stalls its own watch's PRs alone: one of them waits in
// dispatch and `magnum open` refuses it, saying the destination does not
// answer, while the other watch's PRs are dispatched and reviewed as ever.
// Listed again, it waits no more.
func TestADownDestinationStallsItsOwnWatchsPRsAlone(t *testing.T) {
	r := newGoneRig(t)
	r.routes.mu.Lock()
	r.routes.down[terminal.BackendRex] = fmt.Errorf("rex: no server on its socket: %w", terminal.ErrNoServer)
	r.routes.mu.Unlock()
	r.reviewedPR(2, "b1") // the other watch's PR: dispatched and reviewed

	repo, err := r.st.RepoByFullName(r.ctx, "zhuravel/sandbox")
	if err != nil {
		t.Fatal(err)
	}
	pr, err := r.st.PRByID(r.ctx, r.sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	g := r.e.prGate(r.ctx, pr, repo, r.cfg.WatchFor("zhuravel/sandbox"), tickState{}, r.clock.Now())
	if g.reason == "" || !strings.Contains(g.text, "does not answer") || !strings.Contains(g.text, "no server") {
		t.Fatalf("the sandbox's gate %+v, want it held while its watch's destination does not answer", g)
	}
	open := r.enqueue(ReqOpen, OpenPayload{PRTarget: PRTarget{Ref: "zhuravel/sandbox#5"}})
	r.tick()
	if q := r.request(open); q.State != store.RequestFailed || !strings.Contains(deref(q.Result), "does not answer") {
		t.Fatalf("magnum open of the sandbox's PR = %s %q, want it refused while its destination does not answer", q.State, deref(q.Result))
	}

	r.routes.mu.Lock()
	delete(r.routes.down, terminal.BackendRex)
	r.routes.mu.Unlock()
	if g := r.e.prGate(r.ctx, pr, repo, r.cfg.WatchFor("zhuravel/sandbox"), tickState{}, r.clock.Now()); strings.Contains(g.text, "does not answer") {
		t.Fatalf("the sandbox's gate %+v once its destination answers, want no such wait", g)
	}
}

// The engine's own reads of a PR's panes read one on a destination the
// router could not list (herdr.Snapshot.Unlisted, the S13 review's P3-2)
// as unread, never as quiet or gone: a stop waits as on a snapshot that
// failed, a judge's quit is never taken as done, and a session the pane
// server's restart ended waits to resume in its pane until the reconcile
// after its destination answers, with nothing started and nothing said as
// gone meanwhile.
func TestAPaneThatIsNotListedIsNeitherQuietNorGone(t *testing.T) {
	r := newGoneRig(t)
	r.hd.mu.Lock()
	r.hd.unlisted = []string{"rex:"}
	r.hd.mu.Unlock()
	if r.e.agentsQuiet(r.ctx, r.sandbox.ID) {
		t.Fatal("the sandbox's agents read as quiet while their destination is not listed")
	}
	ss, err := r.st.SessionsByPR(r.ctx, r.sandbox.ID)
	if err != nil || len(ss) != 1 {
		t.Fatalf("%v %v", ss, err)
	}
	if r.e.quitAgentGone(r.ctx, ss[0]) {
		t.Fatal("a quit agent read as gone while its destination is not listed")
	}

	if err := r.st.TransitionSession(r.ctx, ss[0].ID, []string{store.SessionLive}, store.SessionLost, nil); err != nil {
		t.Fatal(err)
	}
	before := len(starts(r.harness, r.sandbox.ID))
	pr, err := r.st.PRByID(r.ctx, r.sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := r.hd.Snapshot(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	waiting, _ := r.e.resumeInPanes(r.ctx, pr, []int64{ss[0].ID}, snap)
	r.settle()
	if got := starts(r.harness, r.sandbox.ID)[before:]; len(got) != 0 {
		t.Fatalf("resumed %q in a pane that is not listed", got)
	}
	if evs := r.events(evResumeWaits); len(evs) != 0 {
		t.Fatalf("%s events %+v, want none: its pane is not gone", evResumeWaits, evs)
	}
	if !slices.Equal(waiting, []int64{ss[0].ID}) {
		t.Fatalf("the restart's sessions that wait %v, want the sandbox's returned to wait for a later pass", waiting)
	}
}

// A watch routed to herdr-core whose core comes back with a new state (its
// ids are of the old state's) is marked gone at the restart its bridge
// counted, and the next tick 30 s on, asking once more and finding the new
// state still, forgets its PRs' ids, binds the space in the new core and records
// it (the S13 review's P3-1: checkRouted's herdr-core branch).
func TestAWatchOnHerdrCoreWhoseCoreHasANewStateIsBoundAgain(t *testing.T) {
	var ma *moveAgents
	var routes *fakeRoutes
	var binds []terminal.Endpoint
	h := newHarness(t, withPanesInYours, withMoveAgents(&ma), withRoutes(&routes, &binds, nil))
	h.cfg.HerdrCore.Socket, h.cfg.HerdrCore.ReviewSpace = coreSock, "reviews"
	h.cfg.Watches[1].Panes = terminal.BackendHerdrCore
	old := h.cfg.ReviewPanesOn(terminal.BackendHerdrCore)
	old.Instance = "core-1"
	raw, _ := json.Marshal(old.Recorded())
	if err := h.st.SetKV(h.ctx, store.KVRoutedPanes(terminal.BackendHerdrCore), string(raw)); err != nil {
		t.Fatal(err)
	}
	routes.dests[terminal.BackendHerdrCore] = app.Dest{Backend: terminal.BackendHerdrCore, Binding: old}
	sandbox := h.sandboxPR(5, "hc:space:1", "hc:t1")
	h.e.d.BindPanes = func(_ context.Context, b terminal.Endpoint) (terminal.Endpoint, error) {
		b.Instance = "core-2"
		return b, nil
	}
	routes.mu.Lock()
	routes.restarts[terminal.BackendHerdrCore] = herdrshim.Restart{N: 1, At: h.clock.Now(), Why: herdrshim.WhyNewState}
	routes.mu.Unlock()
	ma.since()
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if why := h.e.routes.goneWhy(terminal.BackendHerdrCore); !strings.Contains(why, "new state") || !strings.Contains(why, "core-2") {
		t.Fatalf("herdr-core's mark %q, want its core's new state", why)
	}
	if ids := h.idsOf(sandbox.ID); len(ids) != 2 {
		t.Fatalf("the tick of the mark forgot herdr-core's PR's ids (%v)", ids)
	}
	h.advance(goneAskAfter) // the second ask comes no sooner
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if ids := h.idsOf(sandbox.ID); len(ids) != 0 {
		t.Fatalf("herdr-core's PR's ids %v after the new state was asked once more, want them forgotten", ids)
	}
	if seen, _ := ma.parkedBefore(sandbox.ID); seen {
		t.Fatal("herdr-core's PR was parked in a core whose state is gone")
	}
	if rb := routes.rebound(); len(rb) != 1 || rb[0].Instance != "core-2" {
		t.Fatalf("rebinds %+v, want the space in the new core", rb)
	}
	if rec, ok := h.routedRecord(terminal.BackendHerdrCore); !ok || rec.Instance != "core-2" {
		t.Fatalf("herdr-core's record %+v, %v; want the new core", rec, ok)
	}
}

// A PR one of whose ids no destination knows (a prefix of no backend: a
// row a later build may read) is left as it is by its watch's move: never
// parked, its ids kept, whatever its other ids say (the S13 review's P3-1:
// moveRoutedPR's unknown ids).
func TestAWatchsMoveLeavesAPRWithAnIDNoDestinationKnows(t *testing.T) {
	var ma *moveAgents
	var routes *fakeRoutes
	var binds []terminal.Endpoint
	h := newHarness(t, withPanesInYours, withMoveAgents(&ma), withRoutes(&routes, &binds, nil))
	h.cfg.Watches[1].Panes = terminal.BackendRex
	sandbox := h.sandboxPR(5, "w5", "tmux:p1")
	ma.since()
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if seen, _ := ma.parkedBefore(sandbox.ID); seen {
		t.Fatal("a PR with an id no destination knows was parked")
	}
	if ids := h.idsOf(sandbox.ID); !slices.Equal(ids, []string{"tmux:p1", "w5"}) {
		t.Fatalf("its ids %v, want them as they were", ids)
	}
}

// Two watches of one owner, a routed one that includes one repository
// beside the owner's main one, keep their moves apart: the routed watch's
// move that waits is recorded and said under its own name (its owner and
// includes), never under the owner alone nor on the main watch (the S13
// review's P3-3).
func TestTwoWatchesOfOneOwnerKeepTheirMovesApart(t *testing.T) {
	var ma *moveAgents
	var routes *fakeRoutes
	var binds []terminal.Endpoint
	refused := fmt.Errorf("two Rex sessions are labelled reviews (in any case): %w", errors.New("label shared"))
	h := newHarness(t, withPanesInYours, withMoveAgents(&ma), withRoutes(&routes, &binds, &refused))
	h.cfg.Watches = slices.Insert(h.cfg.Watches, 1, config.Watch{Owner: "zhuravel", Include: []string{"sandbox"},
		Identity: "zhuravel", PollIdentity: "zhuravel", Panes: terminal.BackendRex})
	sandbox := h.sandboxPR(5, "w5", "w5:p1")
	// a record a build before the names wrote under the owner alone: no
	// watch is named by it, so the next tick deletes it
	if err := h.st.SetKV(h.ctx, KVWatchPanesMove("zhuravel"), `{"since":"2026-12-06T10:00:00Z","reason":"x"}`); err != nil {
		t.Fatal(err)
	}
	ma.since()
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if mv, ok := ReadWatchPanesMove(h.ctx, h.st, "zhuravel [sandbox]"); !ok || !strings.Contains(mv.Reason, "labelled reviews") {
		t.Fatalf("the routed watch's move %+v, %v; want it recorded under its name", mv, ok)
	}
	for _, other := range []string{"zhuravel", "zhuravel [*]"} {
		if mv, ok := ReadWatchPanesMove(h.ctx, h.st, other); ok {
			t.Fatalf("a move %+v is recorded under %q: the main watch moves nothing", mv, other)
		}
	}
	ev := h.events("herdr.watch_panes_move_waits")
	if len(ev) != 1 || !strings.Contains(ev[0].Message, "watch zhuravel [sandbox]'s review panes") {
		t.Fatalf("wait events %+v, want one naming the routed watch", ev)
	}
	if ids := h.idsOf(sandbox.ID); len(ids) != 2 {
		t.Fatalf("the sandbox's PR's ids %v, want them kept while its move waits", ids)
	}
}

// A watch's move toasts only once it has waited half an hour on something
// you can act on (a park that fails, a destination refused), never while
// work in flight holds it (a round, the fixer, another job's reservation),
// which ends by itself; work resets that count, as the factory's move of
// its panes does (the S13 review's P3-5). Status records every wait.
func TestAWatchsMoveToastsOnlyAfterHalfAnHourOfAWaitYouCanActOn(t *testing.T) {
	var ma *moveAgents
	var routes *fakeRoutes
	var binds []terminal.Endpoint
	h := newHarness(t, withPanesInYours, withMoveAgents(&ma), withRoutes(&routes, &binds, nil))
	sandbox := h.sandboxPR(5, "w5", "w5:p1")
	h.cfg.Watches[1].Panes = terminal.BackendRex
	name := h.cfg.WatchName(&h.cfg.Watches[1])
	toasts := func() []string {
		t.Helper()
		h.settle()
		return h.nh.titles("panes wait to move")
	}
	tickAfter := func(d time.Duration) {
		t.Helper()
		h.clock.Add(d)
		if err := h.moveTick(); err != nil {
			t.Fatal(err)
		}
	}
	reserve := func() {
		t.Helper()
		if !h.e.reserveSlotWork(sandbox.ID, "the fixer is at work") {
			t.Fatal("no reservation")
		}
	}

	reserve() // work in flight, for two hours
	ma.since()
	tickAfter(0)
	for range 4 {
		tickAfter(30 * time.Minute)
	}
	if got := toasts(); len(got) != 0 {
		t.Fatalf("toasts %q while work in flight held the move, want none", got)
	}
	if mv, ok := ReadWatchPanesMove(h.ctx, h.st, name); !ok || !strings.Contains(mv.Reason, "the fixer is at work") {
		t.Fatalf("the move's record %+v, %v; want the wait on work recorded for status", mv, ok)
	}

	h.e.endEviction(sandbox.ID)
	ma.refuse(sandbox.ID, errors.New("herdr: pane w5:p1 answers no key")) // a wait you can act on: 20 minutes of it
	tickAfter(time.Minute)
	tickAfter(20 * time.Minute)
	reserve() // then work again, which resets the count
	tickAfter(20 * time.Minute)
	h.e.endEviction(sandbox.ID)
	tickAfter(time.Minute) // you can act on it again from here
	tickAfter(29 * time.Minute)
	if got := toasts(); len(got) != 0 {
		t.Fatalf("toasts %q after 29 minutes you can act on (work between reset the count), want none", got)
	}
	tickAfter(2 * time.Minute)
	if got := toasts(); len(got) != 1 || !strings.Contains(got[0], "watch "+name+"'s panes") {
		t.Fatalf("toasts %q after 31 minutes you can act on, want one naming the watch", got)
	}

	ma.refuse(sandbox.ID, nil) // the park goes: the move is done, and its count with it
	tickAfter(time.Minute)
	if _, ok := ReadWatchPanesMove(h.ctx, h.st, name); ok {
		t.Fatal("the move's record stays once it is done")
	}
	tickAfter(panesMoveToastSpan)          // past the toast's window, with nothing waiting
	later := h.sandboxPR(7, "w7", "w7:p1") // a new move, and a wait you can act on, for 11 minutes
	ma.refuse(later.ID, errors.New("herdr: pane w7:p1 answers no key"))
	tickAfter(time.Minute)
	tickAfter(10 * time.Minute)
	if got := toasts(); len(got) != 1 {
		t.Fatalf("toasts %q 11 minutes into a new wait, want the first alone: the count began anew", got)
	}
	tickAfter(20 * time.Minute)
	if got := toasts(); len(got) != 2 {
		t.Fatalf("toasts %q 31 minutes into the new wait, want a second", got)
	}
}

// A watch's destination that waits to leave its old place only on work in
// flight never toasts either: a gone place's PR that another job holds
// (leaveGone), or an old place's PR whose round is in flight (parkToLeave),
// for two hours. A park there that fails is a wait you can act on: it
// toasts once it has waited half an hour (the S13 review's P3-5).
func TestAWatchsDestinationThatWaitsOnWorkToLeaveItsPlaceNeverToasts(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []string{"gone place, another job", "old place, a round in flight"} {
		t.Run(tc, func(t *testing.T) {
			r := newGoneRig(t)
			name := r.cfg.WatchName(&r.cfg.Watches[1])
			toasts := func() []string {
				t.Helper()
				r.settle()
				return r.nh.titles("panes wait to move")
			}
			tickAfter := func(d time.Duration) {
				t.Helper()
				r.clock.Add(d)
				if err := r.moveTick(); err != nil {
					t.Fatal(err)
				}
			}
			// a PR of the watch on the daemon's binding waits for its
			// destination: on work in flight, as its destination does
			r.sandboxPR(6, "w6", "w6:p1")
			if tc == "gone place, another job" {
				r.setGone(true)
				r.e.checkRouted(r.ctx, terminal.BackendRex, r.old)
				if !r.e.reserveSlotWork(r.sandbox.ID, restartResumeHeld) {
					t.Fatal("no reservation")
				}
			} else {
				old := r.old
				old.Name = "old-reviews"
				raw, _ := json.Marshal(old.Recorded())
				if err := r.st.SetKV(r.ctx, store.KVRoutedPanes(terminal.BackendRex), string(raw)); err != nil {
					t.Fatal(err)
				}
				if err := r.st.TransitionPR(r.ctx, r.sandbox.ID, nil, store.PRReviewing, nil); err != nil {
					t.Fatal(err)
				}
			}
			r.ma.since()
			tickAfter(0)
			for range 4 {
				tickAfter(30 * time.Minute)
			}
			if got := toasts(); len(got) != 0 {
				t.Fatalf("toasts %q while work in flight held the destination's move, want none", got)
			}
			// the destination's wait, of no one PR, is the record's
			if mv, ok := ReadWatchPanesMove(r.ctx, r.st, name); !ok || mv.Subject != "" || !strings.Contains(mv.Reason, "sandbox#5's panes wait to leave") {
				t.Fatalf("the move's record %+v, %v; want the destination's wait", mv, ok)
			}
			if tc != "old place, a round in flight" {
				return
			}
			if err := r.st.TransitionPR(r.ctx, r.sandbox.ID, nil, store.PRReviewed, nil); err != nil {
				t.Fatal(err)
			}
			r.ma.refuse(r.sandbox.ID, errors.New("herdr: pane rex:p1 answers no key")) // a wait you can act on
			tickAfter(time.Minute)
			tickAfter(29 * time.Minute)
			if got := toasts(); len(got) != 0 {
				t.Fatalf("toasts %q after 29 minutes of a park that fails, want none", got)
			}
			tickAfter(2 * time.Minute)
			if got := toasts(); len(got) != 1 {
				t.Fatalf("toasts %q after 31 minutes of a park that fails, want one", got)
			}
		})
	}
}

// Of a watch's PRs whose moves wait, the one you can act on is the record's
// reason and counts towards the toast, whichever PR comes first: a PR held
// by work in flight never hides another's park that fails.
func TestAWatchsMoveSaysTheWaitYouCanActOn(t *testing.T) {
	var ma *moveAgents
	var routes *fakeRoutes
	var binds []terminal.Endpoint
	h := newHarness(t, withPanesInYours, withMoveAgents(&ma), withRoutes(&routes, &binds, nil))
	first := h.sandboxPR(5, "w5", "w5:p1")
	second := h.sandboxPR(6, "w6", "w6:p1")
	h.cfg.Watches[1].Panes = terminal.BackendRex
	name := h.cfg.WatchName(&h.cfg.Watches[1])
	if !h.e.reserveSlotWork(first.ID, "the fixer is at work") {
		t.Fatal("no reservation")
	}
	ma.refuse(second.ID, errors.New("herdr: pane w6:p1 answers no key"))
	ma.since()
	for _, d := range []time.Duration{0, 29 * time.Minute, 2 * time.Minute} {
		h.clock.Add(d)
		if err := h.moveTick(); err != nil {
			t.Fatal(err)
		}
	}
	if mv, ok := ReadWatchPanesMove(h.ctx, h.st, name); !ok || !strings.Contains(mv.Reason, "answers no key") {
		t.Fatalf("the move's record %+v, %v; want the park that fails as its reason", mv, ok)
	}
	h.settle()
	if got := h.nh.titles("panes wait to move"); len(got) != 1 {
		t.Fatalf("toasts %q after 31 minutes of a park that fails beside work in flight, want one", got)
	}
}

// A watch's destination whose PRs wait to leave its old place says the
// wait you can act on, whichever PR comes first: a round in flight of an
// earlier PR never hides a later PR's park that fails (the S13 review's
// P3-5).
func TestAWatchsDestinationSaysThePRWaitYouCanActOn(t *testing.T) {
	r := newGoneRig(t)
	name := r.cfg.WatchName(&r.cfg.Watches[1])
	old := r.old
	old.Name = "old-reviews"
	raw, _ := json.Marshal(old.Recorded())
	if err := r.st.SetKV(r.ctx, store.KVRoutedPanes(terminal.BackendRex), string(raw)); err != nil {
		t.Fatal(err)
	}
	if err := r.st.TransitionPR(r.ctx, r.sandbox.ID, nil, store.PRReviewing, nil); err != nil {
		t.Fatal(err)
	}
	later := r.sandboxPR(6, "rex:g2", "rex:p2")
	r.ma.refuse(later.ID, errors.New("herdr: pane rex:p2 answers no key"))
	last := r.sandboxPR(7, "rex:g3", "rex:p3")
	r.ma.refuse(last.ID, errors.New("herdr: pane rex:p3 is gone"))
	r.ma.since()
	if err := r.moveTick(); err != nil {
		t.Fatal(err)
	}
	if mv, ok := ReadWatchPanesMove(r.ctx, r.st, name); !ok || !strings.Contains(mv.Reason, "sandbox#6's panes wait to leave: herdr: pane rex:p2 answers no key") {
		t.Fatalf("the move's record %+v, %v; want the first park that fails as its reason", mv, ok)
	}
}
