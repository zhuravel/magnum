package factory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/waits"
)

// Off herdr the local review waits for magnum's review panes on the review
// side's backend in no herdr words: the task's wait names their place, and
// a server that does not run is magnum's own, which `magnum panes up`
// starts (the factory opens no herdr client of it); a round that ended
// while they went away runs again, its event naming their place too.
func TestALocalReviewOffHerdrWaitsForTheReviewPanesInNoHerdrWords(t *testing.T) {
	down := fmt.Errorf("rex: %w", terminal.ErrNoServer)
	for _, tc := range []struct {
		backend, where, start string
		set                   func(*config.Config)
	}{
		{terminal.BackendRex, "Rex session reviews", "`magnum panes up rex`", func(c *config.Config) {
			c.Panes.Backend, c.Rex.Socket = terminal.BackendRex, "/run/rex/magnum.sock"
		}},
		{terminal.BackendHerdrCore, "herdr-core space reviews", "`magnum panes up herdr-core`", func(c *config.Config) {
			c.Panes.Backend, c.HerdrCore.Socket = terminal.BackendHerdrCore, "/run/hc/magnum.sock"
		}},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			r := newReviewRig(t, result())
			tc.set(r.cfg)
			s := &reviewSession{down: down}
			s.wire(r)
			task, _ := r.reviewTask("PR-12395")
			r.run(4, nil)
			got := r.reload(task.ID)
			if len(r.rv.calls()) != 0 || got.WaitsWho != HoldPanes ||
				!strings.Contains(got.WaitsWhat, "no server runs in magnum's review panes ("+tc.where+")") ||
				!strings.Contains(got.WaitsWhat, tc.start) || strings.Contains(strings.ToLower(got.WaitsWhat), "herdr ") {
				t.Fatalf("%d rounds; task waits %q: %q", len(r.rv.calls()), got.WaitsWho, got.WaitsWhat)
			}
			if n := s.opens(); n != 0 {
				t.Fatalf("the factory opened a herdr client of the review panes %d times off herdr", n)
			}
			s.set(fmt.Errorf("rex: %w", terminal.ErrTimeout))
			r.run(1, nil)
			if got := r.reload(task.ID); !strings.Contains(got.WaitsWhat, "magnum's review panes ("+tc.where+") do not answer") {
				t.Fatalf("task waits %q: %q, want the panes that do not answer", got.WaitsWho, got.WaitsWhat)
			}
		})
	}

	// They go away under a round: it runs again, its event in no herdr words.
	s := &reviewSession{}
	r := newReviewRig(t, func(c evalrun.LocalCase) evalrun.LocalResult {
		s.set(down)
		return outcome(pipeline.OutcomeNeedsAttention)(c)
	}, result())
	r.cfg.Panes.Backend, r.cfg.Rex.Socket = terminal.BackendRex, "/run/rex/magnum.sock"
	s.wire(r)
	task, _ := r.reviewTask("PR-12396")
	r.run(6, func() bool { return len(r.rv.calls()) == 1 && r.reload(task.ID).WaitsWho == HoldPanes })
	var said string
	for _, ev := range r.events(task.ID, "review") {
		if strings.Contains(ev.Text, "did not finish while") {
			said = ev.Text
		}
	}
	if !strings.Contains(said, "did not finish while magnum's review panes (Rex session reviews) did not answer") {
		t.Fatalf("the round's event %q, want the review panes named", said)
	}
	s.set(nil)
	r.run(8, func() bool { return r.reload(task.ID).Stage != "local_review" })
	if got := r.reload(task.ID); len(r.rv.calls()) != 2 || got.Stage != "pr_body" {
		t.Fatalf("%d rounds; task %s at %s waits %q", len(r.rv.calls()), got.State, got.Stage, got.WaitsWhat)
	}
}

// moveRuntime is the fake runtime with the runtime's part of a move of the
// factory's panes (panesMover): held is what its park answers held on,
// parkErr its error, forgetErr its forget's; steps are the move's calls in
// order ("park", "forget", and the harness's "record").
type moveRuntime struct {
	*fakeRuntime
	mu        sync.Mutex
	held      string
	parkErr   error
	forgetErr error
	steps     []string
}

func (m *moveRuntime) ParkForMove(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.steps = append(m.steps, "park")
	return m.held, m.parkErr
}

func (m *moveRuntime) ForgetPanes(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.steps = append(m.steps, "forget")
	if m.forgetErr != nil {
		return 0, m.forgetErr
	}
	return 3, nil
}

func (m *moveRuntime) step(s string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.steps = append(m.steps, s)
}

func (m *moveRuntime) setForget(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.forgetErr = err
}

func (m *moveRuntime) set(held string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.held, m.parkErr = held, err
}

func (m *moveRuntime) calls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.steps)
}

// moveHarness is a harness whose daemon owes a move of its panes from
// from to to: its runtime parks for the move (moveRuntime), to answers
// toErr, and recorded are the destinations the move recorded.
type moveHarness struct {
	*harness
	mr       *moveRuntime
	mu       sync.Mutex
	toErr    error
	recorded []terminal.Endpoint
}

func newMoveHarness(t *testing.T, from, to terminal.Endpoint, supervised bool) *moveHarness {
	t.Helper()
	m := &moveHarness{}
	m.harness = newHarness(t, func(d *Deps) {
		d.Panes = from
		d.PanesMove = &PanesMove{From: from, To: to, Supervised: supervised,
			ToUp: func(context.Context) error {
				m.mu.Lock()
				defer m.mu.Unlock()
				return m.toErr
			},
			Record: func(context.Context) error {
				m.mr.step("record") // the one list of the move's steps, in their order
				m.mu.Lock()
				defer m.mu.Unlock()
				m.recorded = append(m.recorded, to)
				return nil
			}}
	})
	m.mr = &moveRuntime{fakeRuntime: m.rt}
	m.deps.Runtime = m.mr
	m.restart()
	return m
}

func (m *moveHarness) records() []terminal.Endpoint {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.recorded)
}

func (m *moveHarness) setTo(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.toErr = err
}

var (
	herdrFactory = terminal.Endpoint{Name: "factory", Socket: "/run/herdr/factory.sock"}
	hcFactory    = terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "factory", Socket: "/run/hc/magnum.sock"}
	rexFactory   = terminal.Endpoint{Backend: terminal.BackendRex, Name: "factory", Socket: "/run/rex/magnum.sock"}
)

// A daemon that owes a move of its panes starts nothing new and sends no
// prompt while it waits: a launch is held and says the move, the runtime's
// starts and prompts are held, and holds.json shows the move. Once nothing
// is in flight it parks every row's sessions where its panes are, forgets
// their ids, records the new destination, in that order and once, and the
// tick says it moved (ErrPanesMoved): launchd starts the daemon there.
func TestADaemonThatOwesAMoveHoldsNewWorkThenParksForgetsAndRecords(t *testing.T) {
	for _, tc := range []struct{ from, to terminal.Endpoint }{
		{herdrFactory, hcFactory}, {hcFactory, rexFactory}, {rexFactory, herdrFactory},
	} {
		t.Run(tc.from.BackendName()+" to "+tc.to.BackendName(), func(t *testing.T) {
			m := newMoveHarness(t, tc.from, tc.to, true)
			writer := m.task("PR-12500", registry.TaskActive, "coding")
			var launchErr error
			launched := 0
			m.stage(config.FactoryStageAgents, func(ctx context.Context, t registry.Task, _ config.FactoryStage) (bool, error) {
				launchErr = m.e.launch(ctx, t, registry.Attempt{}, Copy{}, nil)
				if launchErr == nil {
					launched++
				}
				return false, nil
			})
			m.sendTo(writer, "coding", "fx-writer") // a turn the daemon before this one sent

			m.tickAndWait()
			if !errors.Is(launchErr, ErrHeld) || !strings.Contains(launchErr.Error(), "the factory's panes move from "+tc.from.Where()) {
				t.Fatalf("launch %v under the move, want it held, naming the move", launchErr)
			}
			if _, what, ok := m.e.MayPrompt(); ok || !strings.Contains(what, "panes move") {
				t.Fatalf("a prompt may go under the move (%q)", what)
			}
			if _, _, ok := m.e.MayLaunch(); ok {
				t.Fatal("the runtime may start a role under the move")
			}
			if got := m.holdKinds(); !slices.Contains(got, HoldPanes) {
				t.Fatalf("holds.json shows %q, want the move", got)
			}
			if steps := m.mr.calls(); len(steps) != 0 {
				t.Fatalf("the move parked while a turn was in flight: %q", steps)
			}

			m.rt.endRuns("fx-writer")
			err := m.e.Tick(m.ctx)
			if !errors.Is(err, ErrPanesMoved) {
				t.Fatalf("the tick after the turn ended = %v, want the move done", err)
			}
			if steps := m.mr.calls(); !slices.Equal(steps, []string{"park", "forget", "record"}) {
				t.Fatalf("the move's steps %q, want one park, one forget, then the record", steps)
			}
			if rec := m.records(); len(rec) != 1 || rec[0] != tc.to {
				t.Fatalf("recorded %+v, want %+v once", rec, tc.to)
			}
			if launched != 0 {
				t.Fatalf("%d launches under the move", launched)
			}
			var done string
			for _, ev := range m.events(0, "panes") {
				if ev.Phase == registry.PhaseOK {
					done = ev.Text
				}
			}
			if !strings.Contains(done, "moved from "+tc.from.Where()+" to "+tc.to.Where()) || !strings.Contains(done, "3 sessions") ||
				!strings.Contains(done, "restarts there") {
				t.Fatalf("the move's event %q, want both places, the sessions and the restart", done)
			}
		})
	}
}

// The move waits for the work off the loop (a local review round, a talk)
// as for a turn, and names it; it never parks under it.
func TestAMoveWaitsForALocalRoundInFlight(t *testing.T) {
	m := newMoveHarness(t, herdrFactory, hcFactory, true)
	m.stage(config.FactoryStageAgents, idleStage)
	end := m.e.beginWork(WorkRound, 7, "local review round 1 of PR-12501")
	m.tickAndWait()
	if steps := m.mr.calls(); len(steps) != 0 {
		t.Fatalf("the move parked under a local round: %q", steps)
	}
	hs, err := ReadHolds(m.layout)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(hs, func(h Hold) bool { return h.Kind == HoldPanes })
	if i < 0 || !strings.Contains(hs[i].Reason, "local review round 1 of PR-12501") || !strings.Contains(hs[i].Reason, hcFactory.Where()) {
		t.Fatalf("holds %+v, want the move held on the round", hs)
	}
	end()
	if err := m.e.Tick(m.ctx); !errors.Is(err, ErrPanesMoved) {
		t.Fatalf("the tick after the round ended = %v, want the move done", err)
	}
}

// The move waits while the old server does not run and ids are recorded,
// naming the command that starts it; while a park is held (you in a pane);
// and while the new destination is not one (a Rex label two sessions
// share): it never guesses, and records nothing. Each wait is said once,
// and after holdNeedsYou it needs you.
func TestAMoveWaitsForTheOldServerAParkAndANewDestinationItCannotTell(t *testing.T) {
	m := newMoveHarness(t, hcFactory, rexFactory, true)
	m.stage(config.FactoryStageAgents, idleStage)

	m.setTo(fmt.Errorf("rex: session %q is ambiguous: %w", "factory", terminal.ErrUnavailable))
	m.tickAndWait()
	m.tickAndWait()
	if steps := m.mr.calls(); len(steps) != 0 || len(m.records()) != 0 {
		t.Fatalf("the move went on into a destination it cannot tell: steps %q, records %+v", steps, m.records())
	}
	if why := m.moveReason(); !strings.Contains(why, "Rex session factory is not one destination") || !strings.Contains(why, "ambiguous") {
		t.Fatalf("the move's wait %q, want the new destination refused", why)
	}

	m.setTo(fmt.Errorf("rex: no server: %w", terminal.ErrNoServer)) // the next daemon's hold waits for magnum's Rex server
	m.mr.set("", fmt.Errorf("herdr-core: %w", terminal.ErrNoServer))
	m.tickAndWait()
	if why := m.moveReason(); !strings.Contains(why, "no server runs in herdr-core space factory") ||
		!strings.Contains(why, "`magnum panes up herdr-core`") {
		t.Fatalf("the move's wait %q, want the old server named with its start", why)
	}

	m.mr.set("PR-12502's liaison: you are in its pane", nil)
	m.tickAndWait()
	if why := m.moveReason(); !strings.Contains(why, "a park waits: PR-12502's liaison: you are in its pane") {
		t.Fatalf("the move's wait %q, want the park's", why)
	}
	if len(m.records()) != 0 || slices.Contains(m.mr.calls(), "forget") {
		t.Fatalf("a held park forgot or recorded: steps %q, records %+v", m.mr.calls(), m.records())
	}
	var waits []string
	for _, ev := range m.events(0, "panes") {
		if ev.Phase == registry.PhaseInfo {
			waits = append(waits, ev.Text)
		}
	}
	if len(waits) != 3 {
		t.Fatalf("wait events %q, want each of the three waits said once", waits)
	}
	if len(m.e.Blocking()) != 0 {
		t.Fatalf("blockers %q before the move waited half an hour", m.e.Blocking())
	}
	m.clock.Add(holdNeedsYou)
	m.tickAndWait()
	if b := m.e.Blocking(); len(b) != 1 || !strings.Contains(b[0], "wait to move to Rex session factory") {
		t.Fatalf("blockers %q, want the move's after half an hour", b)
	}

	m.mr.set("", nil)
	if err := m.e.Tick(m.ctx); !errors.Is(err, ErrPanesMoved) || len(m.records()) != 1 {
		t.Fatalf("the tick = %v with records %+v, want the move done", err, m.records())
	}
	if len(m.e.Blocking()) != 0 {
		t.Fatalf("blockers %q after the move, want none", m.e.Blocking())
	}
}

// A park that fails other than for a server that is down (a read that
// times out) and a forget that fails stop the move where they are: what
// follows them never runs, nothing is recorded, the daemon goes on (no
// ErrPanesMoved), and the wait names the failure. A record of the new
// place while rows keep the old server's ids, or while live agents were
// never parked, is S5's bug: the next daemon would drive the new place with
// the old ids and start a second of a live role beside it.
func TestAMoveStopsWhereItsParkOrForgetFails(t *testing.T) {
	m := newMoveHarness(t, hcFactory, rexFactory, true)
	m.stage(config.FactoryStageAgents, idleStage)

	m.mr.set("", fmt.Errorf("herdr-core: read the panes: %w", terminal.ErrTimeout))
	if err := m.e.Tick(m.ctx); err != nil {
		t.Fatalf("the tick = %v under a park that timed out, want a wait", err)
	}
	if steps := m.mr.calls(); !slices.Equal(steps, []string{"park"}) || len(m.records()) != 0 {
		t.Fatalf("a park that timed out went on: steps %q, records %+v", steps, m.records())
	}
	if why := m.moveReason(); !strings.Contains(why, hcFactory.Where()+" does not answer") || !strings.Contains(why, "read the panes") {
		t.Fatalf("the move's wait %q, want the old place that does not answer", why)
	}

	m.mr.set("", nil)
	m.mr.setForget(errors.New("the agents store is busy"))
	if err := m.e.Tick(m.ctx); err != nil {
		t.Fatalf("the tick = %v under a forget that failed, want a wait", err)
	}
	if steps := m.mr.calls(); !slices.Equal(steps, []string{"park", "park", "forget"}) || len(m.records()) != 0 {
		t.Fatalf("a forget that failed went on: steps %q, records %+v", steps, m.records())
	}
	if why := m.moveReason(); !strings.Contains(why, "the agents store is busy") {
		t.Fatalf("the move's wait %q, want the forget's failure", why)
	}

	m.mr.setForget(nil)
	if err := m.e.Tick(m.ctx); !errors.Is(err, ErrPanesMoved) {
		t.Fatalf("the tick = %v once the forget works, want the move done", err)
	}
	if steps := m.mr.calls(); !slices.Equal(steps[len(steps)-3:], []string{"park", "forget", "record"}) {
		t.Fatalf("the move's steps %q, want it done in its order at last", steps)
	}
}

// The move's NEEDS YOU counts only the time it waits on something you can
// act on (the old server down, you in a pane, a destination refused), never
// turns in flight, which end by themselves (a writer's turn of more than
// half an hour is ordinary at a switch); and its line follows the current
// reason: a new reason clears the blocker, which comes again naming it.
func TestTheMovesNeedsYouCountsOnlyWaitsYouCanActOnAndNamesTheCurrentOne(t *testing.T) {
	m := newMoveHarness(t, hcFactory, rexFactory, true)
	writer := m.task("PR-12503", registry.TaskActive, "coding")
	m.stage(config.FactoryStageAgents, idleStage)
	m.sendTo(writer, "coding", "fx-writer")

	m.tickAndWait()
	m.clock.Add(holdNeedsYou + time.Minute)
	m.tickAndWait()
	if why := m.moveReason(); !strings.Contains(why, "what is in flight ends first") {
		t.Fatalf("the move's wait %q, want the turn in flight", why)
	}
	if b := m.e.Blocking(); len(b) != 0 {
		t.Fatalf("blockers %q while a turn is in flight, want none: nothing of yours helps", b)
	}

	m.rt.endRuns("fx-writer")
	m.mr.set("", fmt.Errorf("herdr-core: %w", terminal.ErrNoServer))
	m.tickAndWait()
	if b := m.e.Blocking(); len(b) != 0 {
		t.Fatalf("blockers %q as the old server's wait begins, want none before half an hour of it", b)
	}
	m.clock.Add(holdNeedsYou)
	m.tickAndWait()
	if b := m.e.Blocking(); len(b) != 1 || !strings.Contains(b[0], "no server runs in herdr-core space factory") {
		t.Fatalf("blockers %q, want the old server's after half an hour of it", b)
	}

	m.mr.set("PR-12503's liaison: you are in its pane", nil)
	m.tickAndWait()
	if b := m.e.Blocking(); len(b) != 1 || !strings.Contains(b[0], "you are in its pane") || strings.Contains(b[0], "no server") {
		t.Fatalf("blockers %q, want the line of the current reason", b)
	}

	m.sendTo(writer, "coding", "fx-writer") // work in flight again: nothing of yours helps
	m.mr.set("", nil)
	m.tickAndWait()
	if b := m.e.Blocking(); len(b) != 0 {
		t.Fatalf("blockers %q while a turn is in flight again, want none", b)
	}

	m.rt.endRuns("fx-writer") // the turn ended: the count of a wait of yours starts over
	m.mr.set("", fmt.Errorf("herdr-core: %w", terminal.ErrNoServer))
	m.tickAndWait()
	if b := m.e.Blocking(); len(b) != 0 {
		t.Fatalf("blockers %q as a wait of yours begins again, want its half hour counted anew", b)
	}
}

// moveReason is the reason of the move's hold in holds.json.
func (m *moveHarness) moveReason() string {
	m.t.Helper()
	hs, err := ReadHolds(m.layout)
	if err != nil {
		m.t.Fatal(err)
	}
	for _, h := range hs {
		if h.Kind == HoldPanes {
			return h.Reason
		}
	}
	return ""
}

// A daemon launchd does not run exits all the same once it moved, and says
// to start it again by hand; RunLocked ends with the move.
func TestADaemonByHandSaysToStartItAgainOnceItMoved(t *testing.T) {
	m := newMoveHarness(t, herdrFactory, rexFactory, false)
	m.stage(config.FactoryStageAgents, idleStage)
	err := m.e.Tick(m.ctx)
	if !errors.Is(err, ErrPanesMoved) || !strings.Contains(err.Error(), "by hand (`magnum factory daemon`)") {
		t.Fatalf("the tick = %v, want the move done and the start by hand said", err)
	}
}

// A daemon that owes no move holds nothing for one: no hold, prompts go,
// and the drain's words are the restart's.
func TestADaemonWithNoMoveHoldsNothingForOne(t *testing.T) {
	h := newHarness(t)
	h.stage(config.FactoryStageAgents, idleStage)
	h.tickAndWait()
	if slices.Contains(h.holdKinds(), HoldPanes) || h.e.drainsHeld() {
		t.Fatal("a daemon that owes no move holds for one")
	}
	if _, _, ok := h.e.MayPrompt(); !ok {
		t.Fatal("a daemon that owes no move holds the prompts")
	}
}

// Off herdr the hold of the factory's panes names their place and no herdr:
// its reason, its event, its label and the screen's line; a server that does
// not run is magnum's own, which `magnum panes up` starts. On herdr the
// words are herdr's, as every build said.
func TestTheHoldOfTheFactorysPanesOffHerdrSaysNoHerdr(t *testing.T) {
	down := fmt.Errorf("rex: %w", terminal.ErrNoServer)
	h := newHarness(t, func(d *Deps) {
		d.Panes = rexFactory
		d.HerdrUp = func(context.Context) error { return down }
		d.Reveal = func(context.Context) error { t.Error("the factory opened a herdr client off herdr"); return nil }
	})
	h.stage(config.FactoryStageAgents, idleStage)
	h.tickAndWait()
	hs, err := ReadHolds(h.layout)
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) != 1 || hs[0].Kind != HoldHerdr || hs[0].Label() != "panes" ||
		hs[0].Reason != "no server runs in Rex session factory: `magnum panes up rex` starts it" {
		t.Fatalf("holds %+v, want the panes' hold naming Rex's session and its start", hs)
	}
	for _, ev := range h.events(0, "hold") {
		if strings.Contains(strings.ToLower(ev.Text), "herdr") {
			t.Fatalf("the hold's event %q speaks of herdr off herdr", ev.Text)
		}
	}
	short, long := blockingLines(hs, h.clock.Now())
	if len(short) != 1 || short[0] != "panes down: every stage waits" || strings.Contains(long[0], "herdr") {
		t.Fatalf("the screen says %q / %q, want no herdr", short, long)
	}

	h.clock.Add(holdNeedsYou)
	h.tickAndWait()
	if b := h.e.Blocking(); len(b) != 1 || !strings.HasPrefix(b[0], "panes: no server runs in Rex session factory") {
		t.Fatalf("blockers %q, want the panes' hold in no herdr words", b)
	}
}

// On herdr the hold of the factory's panes says what every build said; a
// move from another herdr session names and opens that session.
func TestTheHoldOfTheFactorysPanesOnHerdrIsHerdrs(t *testing.T) {
	down := fmt.Errorf("herdr session.snapshot: %w", herdr.ErrUnavailable)
	for _, tc := range []struct {
		name  string
		panes terminal.Endpoint
		want  string
	}{
		{"the config's session", terminal.Endpoint{}, "factory"},
		{"a move from another herdr session", terminal.Endpoint{Name: "old", Socket: "/run/herdr/old.sock"}, "old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opened := 0
			h := newHarness(t, func(d *Deps) {
				d.Config.Factory.HerdrSession = "factory"
				d.Panes = tc.panes
				d.HerdrUp = func(context.Context) error { return down }
				d.Reveal = func(context.Context) error { opened++; return nil }
			})
			h.stage(config.FactoryStageAgents, idleStage)
			h.tickAndWait()
			hs, err := ReadHolds(h.layout)
			if err != nil {
				t.Fatal(err)
			}
			if len(hs) != 1 || hs[0].Kind != HoldHerdr || hs[0].Backend != "" || hs[0].Label() != HoldHerdr ||
				hs[0].Reason != "the "+tc.want+" session does not answer" {
				t.Fatalf("holds %+v, want herdr's words naming %s", hs, tc.want)
			}
			var texts []string
			for _, ev := range h.events(0, "hold") {
				texts = append(texts, ev.Text)
			}
			if opened != 1 || !slices.Contains(texts, "herdr: opened `herdr --session "+tc.want+"`") {
				t.Fatalf("opened %d, events %q; want `herdr --session %s` opened once", opened, texts, tc.want)
			}
		})
	}
}

// The move's hold is a drain's to the tasks it stops: a task with no wait
// of its own shows the move as its wait, and a task whose local review
// waits for magnum's review panes off herdr (who HoldPanes) is held by the
// factory on the screen, a wait the next launch that goes through clears.
func TestTheMovesHoldIsTheWaitOfATaskWithNoneAndAFactoryHold(t *testing.T) {
	hs := []Hold{{Kind: HoldPanes, Reason: "moving the factory's panes to Rex session factory since Dec 6 10:00: nothing new starts"}}
	task := registry.Task{ID: 1, State: registry.TaskActive}
	if h, ok := StoppingHold(hs, task); !ok || h.Kind != HoldPanes {
		t.Fatalf("the hold that stops a task with no wait = %+v, %v; want the move's", h, ok)
	}
	if short, long := blockingLines(hs, time.Now()); !slices.Equal(short, []string{"panes moving: new work waits"}) ||
		long[0] != "panes moving: new work waits ("+hs[0].Reason+")" {
		t.Fatalf("the screen says %q / %q, want the move", short, long)
	}
	task.WaitsWho, task.WaitsWhat = HoldPanes, "magnum's review panes (Rex session reviews) do not answer; the local review waits for them"
	if got := waitClass(task); got != waits.ClassFactoryHeld || !heldWait(task.WaitsWho) {
		t.Fatalf("a wait for the review panes off herdr is %v (a held wait: %v), want the factory's hold", got, heldWait(task.WaitsWho))
	}
}

// A daemon whose move is done ends its run with ErrPanesMoved, an exit
// launchd answers by starting it again (KeepAlive on a failed exit), now on
// the new destination: it never ticks on over panes whose ids it forgot.
func TestTheDaemonEndsItsRunOnceItsPanesMoved(t *testing.T) {
	m := newMoveHarness(t, hcFactory, rexFactory, true)
	m.captureSignals()
	done := make(chan error, 1)
	go func() { done <- m.e.Run(m.ctx) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrPanesMoved) {
			t.Fatalf("Run = %v, want ErrPanesMoved", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run went on after its move")
	}
	if rec := m.records(); len(rec) != 1 || rec[0] != rexFactory {
		t.Fatalf("recorded %+v, want %+v once", rec, rexFactory)
	}
}
