package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/tui"
)

// Where each daemon's panes are and a move of them (bridge S11), on
// `magnum status`'s daemon lines and the titles of the board and the
// dashboard. On herdr with no move nothing new shows.

const testRexID = "session:01a2488a-22db-7e57-b58d-58eabe301c6d"

// recordPanes writes rec as the record of where st's panes are
// (store.KVHerdrPanes).
func recordPanes(t *testing.T, st *store.Store, rec terminal.Endpoint) {
	t.Helper()
	raw, err := json.Marshal(rec.Recorded())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(context.Background(), store.KVHerdrPanes, string(raw)); err != nil {
		t.Fatal(err)
	}
}

// holdFactoryPanes writes the factory daemon's hold of a move of its panes
// (holds.json's HoldPanes), with why it waits.
func holdFactoryPanes(t *testing.T, d statusDeps, why string) {
	t.Helper()
	hold, err := json.Marshal([]factory.Hold{{Kind: factory.HoldPanes, Since: time.Now(),
		Reason: "moving the factory's panes to Rex session factory since Dec 6 10:00: nothing new starts; " + why}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(d.Layout.FactoryHolds()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.Layout.FactoryHolds(), hold, 0o600); err != nil {
		t.Fatal(err)
	}
}

func panesStatusFixture(t *testing.T) (*store.Store, *store.Store, statusDeps) {
	t.Helper()
	_, st, d, _ := statusFixture(t)
	cfg := *d.Config
	cfg.Rex.Socket = "/run/magnum/rex/server.sock"
	d.Config = &cfg
	d.Factory = func(context.Context) (daemonControl, bool) {
		return daemonControl{Name: daemonFactory, Running: true, PID: 250}, true
	}
	return st, storetest.OpenFile(t, d.Layout.FactoryAgentsDB()), d
}

// Off herdr, each daemon's line names where its panes are, as its registry
// records them with their server's ids (the review panes' Rex session by
// its full id); on herdr, where nothing moves, the lines are as before.
func TestStatusSaysWhereEachDaemonsPanesAreOffHerdr(t *testing.T) {
	st, fst, d := panesStatusFixture(t)
	ctx := context.Background()
	d.Config.Panes.Backend = terminal.BackendRex
	recordPanes(t, st, terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: d.Config.Rex.Socket, Scope: testRexID})
	recordPanes(t, fst, d.Config.FactoryPanes())
	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Daemons) != 2 || r.Daemons[0].Panes != "panes in Rex session reviews (id "+testRexID+")" ||
		r.Daemons[1].Panes != "panes in Rex session factory" {
		t.Fatalf("daemons %+v, want each line to name its panes' place", r.Daemons)
	}
	var out bytes.Buffer
	statusRender(&out, r)
	if !strings.Contains(out.String(), "factory  running · pid 250 · panes in Rex session factory\n") {
		t.Fatalf("status lacks the factory's panes:\n%s", out.String())
	}

	d.Config.Panes.Backend = terminal.BackendHerdr
	recordPanes(t, st, d.Config.ReviewPanes())
	recordPanes(t, fst, d.Config.FactoryPanes())
	if r, err = statusGather(ctx, d, statusOptions{}); err != nil {
		t.Fatal(err)
	}
	if r.Daemons[0].Panes != "" || r.Daemons[1].Panes != "" {
		t.Fatalf("on herdr the daemons' lines say %q and %q, want nothing new", r.Daemons[0].Panes, r.Daemons[1].Panes)
	}
}

// The factory's line says a move of its panes, which no other line of
// `magnum status` shows: its next start moves them when the config puts
// them elsewhere, and the running daemon's move says why it waits.
func TestStatusSaysTheFactorysMoveOfItsPanes(t *testing.T) {
	_, fst, d := panesStatusFixture(t)
	ctx := context.Background()
	recordPanes(t, fst, config.HerdrPanes(herdr.Session{Name: "factory", Socket: "/run/herdr/factory.sock"}))
	d.Config.Panes.Backend = terminal.BackendRex
	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "panes in herdr session factory; its next start moves them to Rex session factory"; r.Daemons[1].Panes != want {
		t.Fatalf("factory panes %q, want %q", r.Daemons[1].Panes, want)
	}
	holdFactoryPanes(t, d, "a park waits: PR-1: you are in its pane")
	if r, err = statusGather(ctx, d, statusOptions{}); err != nil {
		t.Fatal(err)
	}
	if want := "panes in herdr session factory; moving them to Rex session factory waits: a park waits: PR-1: you are in its pane"; r.Daemons[1].Panes != want {
		t.Fatalf("factory panes %q, want %q", r.Daemons[1].Panes, want)
	}
}

// The titles of the board and the dashboard say a move of either daemon's
// panes that waits, whole and short, as they say a drain.
func TestScreenFactsSayAMoveOfThePanesThatWaits(t *testing.T) {
	st, _, d := panesStatusFixture(t)
	ctx := context.Background()
	if f := screenFacts(ctx, d); len(f.Controls) != 0 {
		t.Fatalf("controls %+v with no move", f.Controls)
	}
	from := config.HerdrPanes(herdr.Session{Name: "default", Socket: "/run/herdr/herdr.sock"})
	to := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: d.Config.Rex.Socket}
	mv := engine.PanesMove{From: from, To: to, Since: time.Now(), Reason: "Rex session reviews cannot be bound: 2 Rex sessions are labeled reviews"}
	raw, err := json.Marshal(mv)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVHerdrPanesMove, string(raw)); err != nil {
		t.Fatal(err)
	}
	holdFactoryPanes(t, d, "no server runs in Rex session factory: magnum panes up rex starts it")
	want := []tui.ControlFact{
		{Full: "review panes moving from herdr session default to Rex session reviews waits: Rex session reviews cannot be bound: 2 Rex sessions are labeled reviews",
			Short: "review panes moving"},
		{Full: "factory panes moving to Rex session factory waits: no server runs in Rex session factory: magnum panes up rex starts it",
			Short: "factory panes moving"},
	}
	if f := screenFacts(ctx, d); len(f.Controls) != 2 || f.Controls[0] != want[0] || f.Controls[1] != want[1] {
		t.Fatalf("controls %+v\nwant %+v", f.Controls, want)
	}
}

// Doctor's panes row names the place of the review panes as the registry
// records it, with their server's ids: the Rex session by its full id,
// the core of herdr-core by its id.
func TestDoctorNamesTheBoundPlaceOfThePanes(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	d.Herdr = nil
	for _, b := range []terminal.Endpoint{
		{Backend: terminal.BackendRex, Name: "reviews", Socket: testRexSocket, Scope: testRexID},
		{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: testHCSocket, Instance: "core-7"},
	} {
		d.Binding = b
		d.PaneServers = []string{b.BackendName()}
		if c := doctorByName(doctorHerdrChecks(context.Background(), d))["panes"]; c.Status != doctorPass ||
			!strings.Contains(c.Detail, "magnum's review panes are in "+b.WhereBound()+" (socket ") {
			t.Fatalf("panes = %+v, want %s", c, b.WhereBound())
		}
	}
}
