package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// A bound place that is gone is seen at once (the S11 review's P2-1 and
// P3-4): when the bridge counts a new state or every pane gone, when the
// tick's snapshot finds the place gone, or when a layout does, the daemon
// asks its server right then whether the place is there, not up to 10
// minutes later (boundCheckEvery), so nothing is laid out or resumed in a
// new state that no record of the registry's would name.

// The bound places of the review panes.
var (
	boundRex  = terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: rexSock, Scope: rexID1}
	boundCore = terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: coreSock, Instance: "core-1"}
)

// boundOn has the daemon's panes bound at b, where the config puts them.
func boundOn(b terminal.Endpoint) func(*harness) {
	return func(h *harness) {
		h.d.Binding = b
		if b.Backend == terminal.BackendRex {
			h.panesOnRex("reviews")
			return
		}
		h.panesOnHerdrCore()
	}
}

// withRestarts reads the harness's panes through a fake herdr that counts
// the restarts of its server, as the bridge does (herdrshim.Shim.Restarts).
func withRestarts(out **restartHerdr) func(*harness) {
	return func(h *harness) {
		rh := &restartHerdr{fakeHerdr: h.hd}
		h.d.Herdr = rh
		*out = rh
	}
}

// placeGone is what the bridge gives a call in a bound place that is gone
// (hcterm's newState, rexterm's goneSession): terminal.ErrGone as herdr's
// pane_not_found.
func placeGone() error {
	return &herdr.Error{Method: "workspace.create", Code: herdr.CodePaneNotFound,
		Message: "hc terminal.run: herdr-core space reviews is bound to core core-1, and the core at " + coreSock + " is core core-2"}
}

// startsSince are the fake's StartAgent calls since the call at index from.
func startsSince(h *harness, from int) []string {
	return slices.DeleteFunc(slices.Clone(h.ag.all()[from:]), func(c string) bool { return !strings.HasPrefix(c, "start:") })
}

// A round in flight while the core of the bound herdr-core place gets a
// new state (its state wiped, a core started again at the socket): the
// bound backend makes nothing there (hcterm: every call is ErrGone), so the
// round's layout fails, and the daemon asks its server at once, not 10
// minutes later. New work waits, and the next idle tick binds the place
// again with nothing parked and restarts the daemon there. No agent was
// started in between, and once the daemon runs on the new binding the
// judge's conversation is started once.
func TestARoundThatFindsTheBoundCoreInANewStateRebindsAtOnceAndResumesTheJudgeOnce(t *testing.T) {
	var bd *binder
	h := newHarness(t, withPanesInYours, withBinder(&bd), boundOn(boundCore), func(h *harness) {
		h.cfg.Daemon.MinRereviewInterval.Duration = 0 // the push's round within 10 minutes of the last check
	})
	pr := h.reviewedPR(2, "b1")
	h.ag.resumeIDs = map[agents.Role]string{agents.RoleJudge: "conv-judge"}
	h.advance(boundCheckEvery)
	h.tick() // the check every 10 minutes: the place is there

	bd.set(func(b *binder) { b.core = "core-2" })
	h.ag.ensureErr = placeGone()
	binds, calls := bd.count(), len(h.ag.all())
	h.push(2, "b2")
	for i := 0; i < 8 && !slices.ContainsFunc(h.ag.all()[calls:], func(c string) bool { return strings.HasPrefix(c, "ensure_workspace:") }); i++ {
		h.advance(time.Minute) // within 10 minutes of the last check
		h.tick()               // the round's layout finds the place gone
	}
	if !slices.ContainsFunc(h.ag.all()[calls:], func(c string) bool { return strings.HasPrefix(c, "ensure_workspace:"+itoa(pr.ID)) }) {
		t.Fatalf("no round laid out: %v", h.ag.all()[calls:])
	}
	if bd.count() == binds || !strings.Contains(h.e.rebindWhy(), "has a new state (core core-2") {
		t.Fatalf("%d asks after the round's layout failed, rebind %q; want the place asked about at once", bd.count()-binds, h.e.rebindWhy())
	}
	if evs := h.events("herdr.panes_gone"); len(evs) != 1 {
		t.Fatalf("herdr.panes_gone events %+v, want one", evs)
	}
	if s := startsSince(h, calls); len(s) != 0 {
		t.Fatalf("agents started while the place is gone: %v", s)
	}

	h.ag.ensureErr = nil
	if err := h.moveTick(); !errors.Is(err, ErrRestartForPanes) {
		t.Fatalf("the next idle tick = %v, want the rebind's restart", err)
	}
	if s := startsSince(h, calls); len(s) != 0 {
		t.Fatalf("agents started before the restart: %v", s)
	}
	if rec, _ := h.panesRecord(); rec.Instance != "core-2" {
		t.Fatalf("record %+v, want the new core", rec)
	}
	h.restartThere()
	open := h.enqueue(ReqOpen, OpenPayload{PRTarget: PRTarget{Ref: "2"}})
	h.tick()
	if r := h.request(open); r.State != store.RequestDone {
		t.Fatalf("magnum open = %s %q", r.State, deref(r.Result))
	}
	h.advance(10 * time.Minute)
	h.tick()
	judge := slices.DeleteFunc(startsSince(h, calls), func(c string) bool { return !strings.HasPrefix(c, "start:"+itoa(pr.ID)+":codex-judge:") })
	if len(judge) != 1 || judge[0] != "start:"+itoa(pr.ID)+":codex-judge:conv-judge" {
		t.Fatalf("the judge's starts %v, want its conversation resumed once", judge)
	}
}

// Each sign that the bound place may be gone has the daemon ask its server
// at once: the bridge counting every pane gone or a new state, the tick's
// snapshot or an open's layout finding the place gone. A restart that
// leaves the place there (every pane a new shell: Rex's own restart) asks
// nothing.
func TestAGoneBoundPlaceIsSeenAtOnce(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name   string
		bound  terminal.Endpoint
		parked bool // the PR's sessions parked, so an open lays out its panes again
		gone   func(b *binder)
		sign   func(h *harness, rh *restartHerdr)
		why    string // "" for no rebind
	}{
		{"a Rex session closed: the bridge counts every pane gone", boundRex, false,
			func(b *binder) { b.gone[rexID1], b.ids["reviews"] = true, rexID2 },
			func(h *harness, rh *restartHerdr) { rh.restarted(1, h.clock.Now(), herdrshim.WhyPanesGone) },
			"Rex session reviews (id " + rexID1 + "), whose ids the registry holds, is gone"},
		{"a Rex session closed: an open's layout", boundRex, true,
			func(b *binder) { b.gone[rexID1], b.ids["reviews"] = true, rexID2 },
			func(h *harness, _ *restartHerdr) {
				h.ag.ensureErr = placeGone()
				h.enqueue(ReqOpen, OpenPayload{PRTarget: PRTarget{Ref: "2"}})
			},
			"Rex session reviews (id " + rexID1 + "), whose ids the registry holds, is gone"},
		{"a Rex session closed: an open's on-demand pane", boundRex, true,
			func(b *binder) { b.gone[rexID1], b.ids["reviews"] = true, rexID2 },
			func(h *harness, _ *restartHerdr) {
				h.ag.paneErr = placeGone()
				h.enqueue(ReqOpen, OpenPayload{PRTarget: PRTarget{Ref: "2"}, Role: "claude-simplify"}) // runs = "first": no part of the layout
			},
			"Rex session reviews (id " + rexID1 + "), whose ids the registry holds, is gone"},
		{"a layout that fails otherwise", boundRex, true,
			func(b *binder) { b.gone[rexID1], b.ids["reviews"] = true, rexID2 },
			func(h *harness, _ *restartHerdr) {
				h.ag.ensureErr = &herdr.Error{Method: "workspace.create", Code: herdr.CodeInvalidRequest, Message: "refused"}
				h.enqueue(ReqOpen, OpenPayload{PRTarget: PRTarget{Ref: "2"}})
			},
			""},
		{"a core with a new state: the bridge counts it", boundCore, false,
			func(b *binder) { b.core = "core-2" },
			func(h *harness, rh *restartHerdr) { rh.restarted(1, h.clock.Now(), herdrshim.WhyNewState) },
			"has a new state (core core-2"},
		{"a core with a new state: the tick's snapshot", boundCore, false,
			func(b *binder) { b.core = "core-2" },
			func(h *harness, _ *restartHerdr) {
				h.hd.mu.Lock()
				h.hd.err = placeGone()
				h.hd.mu.Unlock()
			},
			"has a new state (core core-2"},
		{"Rex's own restart", boundRex, false,
			func(*binder) {},
			func(h *harness, rh *restartHerdr) { rh.restarted(1, h.clock.Now(), herdrshim.WhyNewShells) },
			""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bd *binder
			var rh *restartHerdr
			h := newHarness(t, withPanesInYours, withBinder(&bd), boundOn(tc.bound), withRestarts(&rh))
			if tc.parked {
				h.parkedPR()
			} else {
				h.reviewedPR(2, "b1")
			}
			bd.set(tc.gone)
			asked := bd.count()
			tc.sign(h, rh)
			h.tick()
			switch {
			case tc.why == "" && (bd.count() != asked || h.e.rebindWhy() != ""):
				t.Fatalf("%d asks, rebind %q; want none", bd.count()-asked, h.e.rebindWhy())
			case tc.why != "" && (bd.count() == asked || !strings.Contains(h.e.rebindWhy(), tc.why)):
				t.Fatalf("%d asks, rebind %q; want the place asked about at once and %q", bd.count()-asked, h.e.rebindWhy(), tc.why)
			}
		})
	}
}

// While a rebind is due (here it waits on a label two Rex sessions share),
// a session that a restart of the pane server ended resumes nothing in its
// pane, a shell again: the pane is of a place the daemon leaves, and the
// PR's next round on the new binding resumes it. An event says so.
func TestARestartsSessionsResumeNothingWhileARebindIsDue(t *testing.T) {
	var bd *binder
	var rh *restartHerdr
	h := newHarness(t, withPanesInYours, withBinder(&bd), boundOn(boundRex), withRestarts(&rh))
	h.ag.resumeParked = true
	pr := h.reviewedPR(2, "b1")
	bd.set(func(b *binder) { b.gone[rexID1], b.ids["reviews"] = true, "" })
	h.e = New(h.d)
	h.startup()
	if h.e.rebindWhy() == "" {
		t.Fatal("no rebind due")
	}
	calls := len(h.ag.all())
	at := h.clock.Now()
	rh.restarted(1, at, herdrshim.WhyNewShells)
	lost := restartLost(t, h, rh, 2, true, &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: at, Why: herdrshim.WhyNewShells})
	if err := h.moveTick(); err != nil {
		t.Fatalf("tick = %v, want the rebind to wait", err)
	}
	if s := startsSince(h, calls); len(s) != 0 {
		t.Fatalf("resumed while the rebind is due: %v", s)
	}
	evs := h.events(evResumeWaits)
	if len(evs) != len(lost) || !strings.Contains(evs[0].Message, "bound again") {
		t.Fatalf("%s events %+v, want one per lost session of PR %d saying the panes are bound again", evResumeWaits, evs, pr.Number)
	}
}

// A check under `magnum daemon --once`, or by an engine with no agents or
// no herdr, owes no move (panesMoveDue), so it asks nothing and announces no
// hold that never comes.
func TestACheckThatHoldsNothingAsksNothing(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		set  func(h *harness)
	}{
		{"--once", func(h *harness) { h.e.once = true }},
		{"no agents", func(h *harness) { h.e.d.Agents = nil }},
		{"no herdr", func(h *harness) { h.e.d.Herdr = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bd *binder
			h := newHarness(t, withPanesInYours, withBinder(&bd), boundOn(boundRex))
			bd.set(func(b *binder) { b.gone[rexID1] = true })
			tc.set(h)
			h.e.checkBound(h.ctx, false)
			h.e.checkBound(h.ctx, true)
			if n := bd.count(); n != 0 || h.e.rebindWhy() != "" || len(h.events("herdr.panes_gone")) != 0 {
				t.Fatalf("%d asks, rebind %q, events %+v; want none", n, h.e.rebindWhy(), h.events("herdr.panes_gone"))
			}
		})
	}
}

// No engine code lays out panes but through ensureWorkspace and ensurePane,
// so every layout that finds the bound place gone asks about it at once:
// Agents.EnsureWorkspace and EnsurePane are called once each, there.
func TestEveryLayoutOfTheEngineAsksWhetherTheBoundPlaceIsGone(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string][]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			for _, call := range []string{"d.Agents.EnsureWorkspace(", "d.Agents.EnsurePane("} {
				if strings.Contains(line, call) && !strings.HasPrefix(strings.TrimSpace(line), "//") {
					calls[call] = append(calls[call], fmt.Sprintf("%s:%d", f, i+1))
				}
			}
		}
	}
	for _, call := range []string{"d.Agents.EnsureWorkspace(", "d.Agents.EnsurePane("} {
		if got := calls[call]; len(got) != 1 || !strings.HasPrefix(got[0], "pane_move.go:") {
			t.Errorf("%s is called at %v: want once, in pane_move.go's wrapper", call, got)
		}
	}
}
