package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
)

// The switch of magnum's review panes between herdr, Rex and herdr-core
// (bridge S11): the move compares whole bindings, binds the new place to
// its server's own ids before it records it (Rex's session by its full
// id, herdr-core's core by its id), and a bound place that is gone is
// bound again.

const (
	rexSock  = "/run/magnum/rex/server.sock"
	coreSock = "/run/hc/magnum/magnum.sock"
	rexID1   = "session:01a2488a-22db-7e57-b58d-58eabe301c6d"
	rexID2   = "session:01a2488a-22db-7e57-b58d-58eabe301c6e"
)

// binder is Deps.BindPanes over no server: Rex's session of each label
// has the id ids gives it (refused when two share it), herdr-core's core
// is core, and a Rex id of gone is gone. Each call is logged, in the
// agents' calls too ("bind:<backend>"), so a test sees its order among
// the parks.
type binder struct {
	mu    sync.Mutex
	ag    *fakeAgents
	ids   map[string]string // Rex label -> the session's full id ("" for two sessions of it)
	core  string
	gone  map[string]bool // Rex ids whose session is gone
	err   error           // every bind's answer while set
	calls []terminal.Endpoint
	// onGone runs, when set, before each answer that a Rex id is gone (a
	// slow ask: it may move the clock).
	onGone func()
}

func withBinder(out **binder) func(*harness) {
	return func(h *harness) {
		b := &binder{ag: h.ag, ids: map[string]string{"reviews": rexID1}, core: "core-1", gone: map[string]bool{}}
		h.d.BindPanes = b.bind
		*out = b
	}
}

func (b *binder) bind(ctx context.Context, ep terminal.Endpoint) (terminal.Endpoint, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, ep)
	b.ag.record("bind:" + ep.BackendName())
	if err := ctx.Err(); err != nil { // as an adapter's call: a context that ended asks nothing
		return terminal.Endpoint{}, err
	}
	if b.err != nil {
		return terminal.Endpoint{}, b.err
	}
	switch ep.BackendName() {
	case terminal.BackendRex:
		if ep.Scope != "" {
			if b.gone[ep.Scope] {
				if b.onGone != nil {
					b.onGone()
				}
				return terminal.Endpoint{}, fmt.Errorf("rexterm: the Rex session %s, bound for label %s, is gone: %w", ep.Scope, ep.Name, terminal.ErrGone)
			}
			return ep, nil
		}
		id, ok := b.ids[ep.Name]
		if ok && id == "" {
			return terminal.Endpoint{}, fmt.Errorf("rexterm: 2 Rex sessions are labeled %s: rename all but one: %w", ep.Name, terminal.ErrUnavailable)
		}
		ep.Scope = id
	case terminal.BackendHerdrCore:
		ep.Instance = b.core
	}
	return ep, nil
}

func (b *binder) set(f func(b *binder)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f(b)
}

func (b *binder) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.calls)
}

// The config's places of the review panes on each backend.
func (h *harness) panesOnRex(label string) {
	h.cfg.Panes.Backend, h.cfg.Rex.Socket, h.cfg.Rex.ReviewSession = terminal.BackendRex, rexSock, label
}

func (h *harness) panesOnHerdrCore() {
	h.cfg.Panes.Backend, h.cfg.HerdrCore.Socket, h.cfg.HerdrCore.ReviewSpace = terminal.BackendHerdrCore, coreSock, "reviews"
}

func (h *harness) panesOnYourHerdr() {
	h.cfg.Panes.Backend, h.cfg.Herdr.ReviewSession, h.cfg.Herdr.ReviewSocket = "", "", ""
}

// restartOn starts the daemon again where the registry records its
// panes, as launchd does after ErrRestartForPanes: the App opens them
// there (Deps.Binding).
func (h *harness) restartThere() terminal.Endpoint {
	h.t.Helper()
	rec, ok := h.panesRecord()
	if !ok {
		h.t.Fatal("no record of the panes to start on")
	}
	h.d.Binding = rec
	if rec.Backend == "" {
		h.d.Binding.Backend = terminal.BackendHerdr
	}
	h.e = New(h.d)
	h.startup()
	return rec
}

// chainAgents is fakeAgents that notes, for each park, the record of the
// panes then: a move parks where the ids came from, before it records the
// new place.
type chainAgents struct {
	*fakeAgents
	mu     sync.Mutex
	parked []string // the record at each park
}

func (c *chainAgents) Park(ctx context.Context, pr store.PR) error {
	rec, _, _ := c.st.GetKV(ctx, store.KVHerdrPanes)
	c.mu.Lock()
	c.parked = append(c.parked, rec)
	c.mu.Unlock()
	return c.fakeAgents.Park(ctx, pr)
}

func (c *chainAgents) parks() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.parked)
}

// The switch over fakes, herdr to Rex, Rex to herdr-core and back to
// herdr, for the review daemon: each move parks the PR's sessions where
// their ids came from (before anything is recorded), binds the new place
// once and before the parks (Rex by the session's full id, herdr-core by
// its space and its core's id, herdr by nothing), forgets every id (its
// event names the old place's backend: herdr, Rex or herdr-core ids),
// records the bound place and restarts; the daemon started there owes no
// move, and `magnum open` resumes the judge's conversation once there,
// never launching it twice.
func TestTheReviewPanesSwitchToRexToHerdrCoreAndBackOverFakes(t *testing.T) {
	var bd *binder
	ca := &chainAgents{}
	h := newHarness(t, withPanesInYours, withBinder(&bd), func(h *harness) {
		ca.fakeAgents = h.ag
		h.d.Agents = ca
	})
	pr := h.reviewedPR(2, "b1")
	h.ag.resumeIDs = map[agents.Role]string{agents.RoleJudge: "conv-judge"}
	legs := []struct {
		name   string
		config func()
		want   terminal.Endpoint // the record
		from   string            // the record while the parks run
		ids    string            // the backend whose ids the move forgets
	}{
		{"herdr to rex", func() { h.panesOnRex("reviews") },
			terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: rexSock, Scope: rexID1}, `"socket":"` + yourPanes.Socket, "herdr"},
		{"rex to herdr-core", h.panesOnHerdrCore,
			terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: coreSock, Instance: "core-1"}, `"scope":"` + rexID1, "Rex"},
		{"herdr-core back to herdr", h.panesOnYourHerdr, yourPanes, `"instance":"core-1"`, "herdr-core"},
	}
	for _, leg := range legs {
		parks, binds, calls := len(ca.parks()), bd.count(), len(h.ag.all())
		leg.config()
		if err := h.moveTick(); !errors.Is(err, ErrRestartForPanes) {
			t.Fatalf("%s: the move's tick = %v, want ErrRestartForPanes", leg.name, err)
		}
		moved := h.ag.all()[calls:]
		bindAt := slices.Index(moved, "bind:"+leg.want.BackendName())
		parkAt := slices.Index(moved, "park:"+itoa(pr.ID))
		if bd.count()-binds != 1 || bindAt < 0 || parkAt < bindAt || !slices.Contains(moved, "close_panes:"+itoa(pr.ID)) {
			t.Fatalf("%s: %d binds, calls %v; want one bind, then the park and the close of the retired panes", leg.name, bd.count()-binds, moved)
		}
		if p := ca.parks()[parks:]; len(p) != 1 || !strings.Contains(p[0], leg.from) {
			t.Fatalf("%s: parked with the record %q, want the old place's (%s)", leg.name, p, leg.from)
		}
		if got, ok := h.panesRecord(); !ok || got != leg.want || len(h.herdrIDPRs()) != 0 || h.liveCount() != 0 {
			t.Fatalf("%s: record %+v (want %+v), PRs with ids %v, %d live", leg.name, got, leg.want, h.herdrIDPRs(), h.liveCount())
		}
		if ev := h.events("herdr.panes_moved"); len(ev) == 0 || !strings.Contains(ev[len(ev)-1].Message, "forgot") ||
			!strings.Contains(ev[len(ev)-1].Message, " "+leg.ids+" ids") {
			t.Fatalf("%s: the move's events %+v, want the last to say the sessions forgot their %s ids", leg.name, ev, leg.ids)
		}

		h.restartThere()
		if from, to, due := h.e.panesMoveDue(); due {
			t.Fatalf("%s: the daemon started there owes a move from %+v to %+v", leg.name, from, to)
		}
		earlier := len(h.ag.all())
		open := h.enqueue(ReqOpen, OpenPayload{PRTarget: PRTarget{Ref: "2"}})
		h.tick()
		if r := h.request(open); r.State != store.RequestDone {
			t.Fatalf("%s: magnum open = %s %q", leg.name, r.State, deref(r.Result))
		}
		again := h.enqueue(ReqOpen, OpenPayload{PRTarget: PRTarget{Ref: "2"}})
		h.tick()
		if r := h.request(again); r.State != store.RequestDone || !strings.Contains(deref(r.Result), "is live") {
			t.Fatalf("%s: a second open = %s %q", leg.name, r.State, deref(r.Result))
		}
		starts := slices.DeleteFunc(slices.Clone(h.ag.all()[earlier:]), func(c string) bool { return !strings.HasPrefix(c, "start:"+itoa(pr.ID)+":codex-judge:") })
		if len(starts) != 1 || starts[0] != "start:"+itoa(pr.ID)+":codex-judge:conv-judge" {
			t.Fatalf("%s: the judge's starts %v, want its conversation resumed once", leg.name, starts)
		}
	}
	if raw, _ := kvValue(h, store.KVHerdrPanes); raw != `{"name":"default","socket":"/run/herdr/herdr.sock"}` {
		t.Fatalf("back on herdr the record is %q, want herdr's as every build wrote it", raw)
	}
}

// A move whose registry cannot forget the ids once it parked the PRs'
// sessions waits and says so, naming the old place's backend (Rex ids
// here: bridge T4's item 7, the T4 review's P3-5): nothing is recorded,
// the PR keeps its ids, and once the registry forgets them the move goes
// on.
func TestAMoveWhoseRegistryCannotForgetTheIDsWaitsNamingTheirBackend(t *testing.T) {
	var bd *binder
	h := newHarness(t, withPanesInYours, withBinder(&bd))
	pr := h.reviewedPR(2, "b1")
	h.panesOnRex("reviews")
	if err := h.moveTick(); !errors.Is(err, ErrRestartForPanes) {
		t.Fatalf("the move to Rex = %v, want ErrRestartForPanes", err)
	}
	onRex := h.restartThere()
	open := h.enqueue(ReqOpen, OpenPayload{PRTarget: PRTarget{Ref: "2"}})
	h.tick()
	if r := h.request(open); r.State != store.RequestDone || !slices.Contains(h.herdrIDPRs(), pr.ID) {
		t.Fatalf("magnum open on Rex = %s %q, PRs with ids %v", r.State, deref(r.Result), h.herdrIDPRs())
	}
	if _, err := h.st.DB().ExecContext(h.ctx, `CREATE TRIGGER no_forget BEFORE UPDATE OF herdr_pane_id ON sessions
  WHEN NEW.herdr_pane_id IS NULL AND OLD.herdr_pane_id IS NOT NULL BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	h.panesOnHerdrCore()
	if err := h.moveTick(); err != nil {
		t.Fatalf("the move's tick = %v, want it to wait", err)
	}
	const want = "the registry cannot forget the Rex ids: "
	mv, ok := ReadPanesMove(h.ctx, h.st)
	if !ok || !strings.HasPrefix(mv.Reason, want) || !strings.Contains(mv.Reason, "disk I/O error") {
		t.Fatalf("the wait = %+v, %v; want its reason to start %q", mv, ok, want)
	}
	if evs := h.events("herdr.panes_move_waits"); len(evs) != 1 || !strings.Contains(evs[0].Message, want) {
		t.Fatalf("waits events %+v, want one naming the Rex ids", evs)
	}
	if got, _ := h.panesRecord(); got != onRex || !slices.Contains(h.herdrIDPRs(), pr.ID) {
		t.Fatalf("the move went on: record %+v (want %+v), PRs with ids %v", got, onRex, h.herdrIDPRs())
	}

	if _, err := h.st.DB().ExecContext(h.ctx, `DROP TRIGGER no_forget`); err != nil {
		t.Fatal(err)
	}
	if err := h.moveTick(); !errors.Is(err, ErrRestartForPanes) {
		t.Fatalf("the move once the registry forgets = %v, want ErrRestartForPanes", err)
	}
	if got, _ := h.panesRecord(); got.BackendName() != terminal.BackendHerdrCore || len(h.herdrIDPRs()) != 0 {
		t.Fatalf("record %+v, PRs with ids %v; want herdr-core's and none", got, h.herdrIDPRs())
	}
}

// A move binds its destination before it parks anything, and waits while
// that bind is refused: a Rex label two sessions share (never guessed),
// or no server at the new place (named with the command that starts it).
// Nothing is parked, forgotten or recorded meanwhile; once the bind
// answers, the move goes on.
func TestAMoveWaitsWhileItsDestinationCannotBeBound(t *testing.T) {
	var bd *binder
	h := newHarness(t, withPanesInYours, withBinder(&bd))
	pr := h.reviewedPR(2, "b1")
	h.panesOnRex("reviews")
	for _, tc := range []struct {
		name, want string
		set        func(b *binder)
	}{
		{"two sessions of the label", "Rex session reviews cannot be bound to its server's ids (rexterm: 2 Rex sessions are labeled reviews",
			func(b *binder) { b.ids["reviews"] = "" }},
		{"no server", "no server runs at Rex session reviews (socket " + rexSock + ") to bind it: start it (`magnum panes up rex`)",
			func(b *binder) {
				b.ids["reviews"] = rexID1
				b.err = fmt.Errorf("rexterm: rex reached no server: %w", errors.Join(terminal.ErrNoServer, terminal.ErrUnavailable))
			}},
	} {
		bd.set(tc.set)
		calls := len(h.ag.all())
		if err := h.moveTick(); err != nil {
			t.Fatalf("%s: tick = %v, want the move to wait", tc.name, err)
		}
		if moved := h.ag.all()[calls:]; slices.ContainsFunc(moved, func(c string) bool { return strings.HasPrefix(c, "park:") }) {
			t.Fatalf("%s: parked before the bind answered: %v", tc.name, moved)
		}
		mv, ok := ReadPanesMove(h.ctx, h.st)
		if got, _ := h.panesRecord(); !ok || !strings.Contains(mv.Reason, tc.want) || got != yourPanes || !slices.Contains(h.herdrIDPRs(), pr.ID) {
			t.Fatalf("%s: the wait %+v (%v), record %+v, PRs with ids %v; want it to say %q and nothing moved", tc.name, mv, ok, got, h.herdrIDPRs(), tc.want)
		}
		if w := h.e.panesMoving(); !strings.Contains(w, "moving magnum's panes from herdr session default to Rex session reviews") {
			t.Fatalf("%s: new work is held for %q", tc.name, w)
		}
	}
	bd.set(func(b *binder) { b.err = nil })
	if err := h.moveTick(); !errors.Is(err, ErrRestartForPanes) {
		t.Fatalf("once the bind answers, tick = %v, want ErrRestartForPanes", err)
	}
	if got, _ := h.panesRecord(); got.Scope != rexID1 {
		t.Fatalf("record %+v, want the session's full id", got)
	}
}

// A move off magnum's own server (Rex, herdr-core) waits while no server
// runs there, as herdr's does, and names `magnum panes up` (each daemon's
// start runs it while the move is owed); it binds nothing meanwhile.
func TestAMoveFromMagnumsOwnServerThatIsDownWaitsForIt(t *testing.T) {
	var bd *binder
	from := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: rexSock, Scope: rexID1}
	h := newHarness(t, withPanesInYours, withBinder(&bd), func(h *harness) {
		h.d.Binding = from
		h.panesOnRex("reviews")
	})
	h.reviewedPR(2, "b1")
	h.panesOnHerdrCore()
	h.hd.mu.Lock()
	h.hd.err = fmt.Errorf("rexterm: rex reached no server: %w", errors.Join(terminal.ErrNoServer, terminal.ErrUnavailable))
	h.hd.mu.Unlock()
	binds := bd.count()
	if err := h.moveTick(); err != nil {
		t.Fatalf("tick = %v, want the move to wait", err)
	}
	mv, ok := ReadPanesMove(h.ctx, h.st)
	if !ok || !strings.Contains(mv.Reason, "no server runs at Rex session reviews (socket "+rexSock+"), whose ids the registry holds: start it (`magnum panes up rex`") ||
		bd.count() != binds {
		t.Fatalf("the wait %+v (%v), %d binds", mv, ok, bd.count()-binds)
	}
}

// A bound place that is gone is bound again: Rex's session that a person
// closed (its full id gone), or a herdr-core core with a new state
// (another core id: its panes are gone, and a new state numbers its panes
// again). The daemon asks at its start; new work waits, and the next idle
// tick forgets every id without parking anything (an old id could name
// another pane), binds the config's place again and restarts there.
func TestABoundPlaceThatIsGoneIsBoundAgainWithoutParking(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name     string
		binding  terminal.Endpoint
		config   func(h *harness)
		gone     func(b *binder)
		want     terminal.Endpoint
		why      string
		holdWord string
	}{
		{"a Rex session closed", terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: rexSock, Scope: rexID1},
			func(h *harness) { h.panesOnRex("reviews") },
			func(b *binder) { b.gone[rexID1], b.ids["reviews"] = true, rexID2 },
			terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: rexSock, Scope: rexID2},
			"Rex session reviews (id " + rexID1 + "), whose ids the registry holds, is gone", "binding magnum's panes again in Rex session reviews"},
		{"a herdr-core core with a new state", terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: coreSock, Instance: "core-1"},
			func(h *harness) { h.panesOnHerdrCore() },
			func(b *binder) { b.core = "core-2" },
			terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: coreSock, Instance: "core-2"},
			"the core of herdr-core space reviews has a new state (core core-2; the registry's ids are of core core-1", "binding magnum's panes again in herdr-core space reviews"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bd *binder
			h := newHarness(t, withPanesInYours, withBinder(&bd), func(h *harness) {
				h.d.Binding = tc.binding
				tc.config(h)
			})
			pr := h.reviewedPR(2, "b1") // its startup asks: the place is there
			if w := h.e.panesMoving(); w != "" {
				t.Fatalf("a place that is there holds new work: %q", w)
			}
			bd.set(tc.gone)
			h.e = New(h.d)
			h.startup()
			if w := h.e.panesMoving(); !strings.Contains(w, tc.holdWord) || !strings.Contains(w, tc.why) {
				t.Fatalf("new work is held for %q, want %q: %q", w, tc.holdWord, tc.why)
			}
			if evs := h.events("herdr.panes_gone"); len(evs) != 1 || !strings.Contains(evs[0].Message, tc.why) {
				t.Fatalf("events %+v", evs)
			}
			// The place's server lists none of the registry's ids: the
			// move does not wait on it.
			h.hd.mu.Lock()
			h.hd.err = fmt.Errorf("the bound place lists nothing: %w", terminal.ErrGone)
			h.hd.mu.Unlock()
			calls := len(h.ag.all())
			h.advance(goneAskAfter) // the second ask comes no sooner
			if err := h.moveTick(); !errors.Is(err, ErrRestartForPanes) {
				t.Fatalf("tick = %v, want ErrRestartForPanes", err)
			}
			h.hd.mu.Lock()
			h.hd.err = nil
			h.hd.mu.Unlock()
			if moved := h.ag.all()[calls:]; slices.ContainsFunc(moved, func(c string) bool {
				return strings.HasPrefix(c, "park:") || strings.HasPrefix(c, "close_panes") || strings.HasPrefix(c, "recover")
			}) {
				t.Fatalf("parked through the ids of a place that is gone: %v", moved)
			}
			if got, _ := h.panesRecord(); got != tc.want || slices.Contains(h.herdrIDPRs(), pr.ID) {
				t.Fatalf("record %+v (want %+v), PRs with ids %v", got, tc.want, h.herdrIDPRs())
			}
			h.restartThere()
			if w := h.e.panesMoving(); w != "" {
				t.Fatalf("the daemon started on the new binding holds new work: %q", w)
			}
		})
	}
}

// A rebind that waits (here on a label two Rex sessions share) is said
// once: the daemon does not ask about the gone place again meanwhile.
func TestAGoneBoundPlaceIsSaidOnceWhileItsRebindWaits(t *testing.T) {
	var bd *binder
	h := newHarness(t, withPanesInYours, withBinder(&bd), func(h *harness) {
		h.d.Binding = terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: rexSock, Scope: rexID1}
		h.panesOnRex("reviews")
	})
	h.reviewedPR(2, "b1")
	bd.set(func(b *binder) { b.gone[rexID1], b.ids["reviews"] = true, "" })
	h.e = New(h.d)
	h.startup()
	for range 3 {
		if err := h.moveTick(); err != nil {
			t.Fatalf("tick = %v, want the rebind to wait", err)
		}
		h.advance(11 * time.Minute)
	}
	mv, ok := ReadPanesMove(h.ctx, h.st)
	if evs := h.events("herdr.panes_gone"); len(evs) != 1 || !ok || !strings.Contains(mv.Reason, "2 Rex sessions are labeled reviews") {
		t.Fatalf("%d events of the gone place, the wait %+v (%v)", len(evs), mv, ok)
	}
}

// The daemon asks whether its bound place is there at its start and then
// at most every 10 minutes: a place that answers as bound, a server that
// does not answer, or a place with none of its server's ids (herdr's, an
// old record) is no rebind, and herdr's is never asked.
func TestOnlyAGoneBoundPlaceIsBoundAgainAndItIsAskedEveryTenMinutes(t *testing.T) {
	storetest.Parallel(t)
	t.Run("answers, then does not", func(t *testing.T) {
		var bd *binder
		h := newHarness(t, withPanesInYours, withBinder(&bd), func(h *harness) {
			h.d.Binding = terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: rexSock, Scope: rexID1}
			h.panesOnRex("reviews")
		})
		h.reviewedPR(2, "b1")
		asked := bd.count()
		if asked == 0 {
			t.Fatal("the start asked nothing")
		}
		h.tick()
		if bd.count() != asked {
			t.Fatalf("asked again within 10 minutes: %d", bd.count()-asked)
		}
		bd.set(func(b *binder) {
			b.err = fmt.Errorf("rexterm: rex reached no server: %w", errors.Join(terminal.ErrNoServer, terminal.ErrUnavailable))
		})
		h.advance(11 * time.Minute)
		h.tick()
		if bd.count() != asked+1 || h.e.rebindWhy() != "" {
			t.Fatalf("after 10 minutes: %d asks, rebind %q; want one more and none", bd.count()-asked, h.e.rebindWhy())
		}
	})
	t.Run("nothing to ask", func(t *testing.T) {
		for _, b := range []terminal.Endpoint{
			{Backend: terminal.BackendHerdr, Name: "default", Socket: yourPanes.Socket},
			{Backend: terminal.BackendRex, Name: "reviews", Socket: rexSock}, // no id of its server's
		} {
			var bd *binder
			h := newHarness(t, withPanesInYours, withBinder(&bd), func(h *harness) {
				h.d.Binding = b
				if b.Backend == terminal.BackendRex {
					h.panesOnRex("reviews")
				}
			})
			h.startup()
			h.tick()
			if n := bd.count(); n != 0 {
				t.Fatalf("%+v: asked %d times", b, n)
			}
		}
	})
}

// On herdr a move binds nothing of its own: Deps.BindPanes answers a
// herdr place as it is (app.BindPanes), and the record is herdr's as every
// build wrote it.
func TestAMoveBetweenHerdrSessionsRecordsHerdrsRecord(t *testing.T) {
	var bd *binder
	h := newHarness(t, withPanesInYours, withBinder(&bd))
	h.reviewedPR(2, "b1")
	h.moveToReviews()
	if err := h.moveTick(); !errors.Is(err, ErrRestartForPanes) {
		t.Fatalf("tick = %v", err)
	}
	if raw, _ := kvValue(h, store.KVHerdrPanes); raw != `{"name":"reviews","socket":"/run/herdr/sessions/reviews/herdr.sock"}` {
		t.Fatalf("record %q", raw)
	}
}
