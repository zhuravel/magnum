package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The factory daemon's panes open through the constructor the review
// daemon's open through (app.OpenPanesWith), where [panes] factory puts
// them, and their binding is recorded in its agents store. A fake stands
// in for the Rex or herdr-core server.

// withFactoryBackends makes the factory's panes off herdr open through open
// for the test (factoryBackends), as one at a time.
func withFactoryBackends(t *testing.T, open app.Backends) {
	t.Helper()
	storetest.Serial(t)
	prev := factoryBackends
	factoryBackends = open
	t.Cleanup(func() { factoryBackends = prev })
}

// factoryContext is a factory daemon's context on cfg, its stores seeded.
func factoryContext(t *testing.T, cfg *config.Config) *Context {
	t.Helper()
	c := &Context{Version: "test", Layout: paths.Layout{Home: t.TempDir()}, Config: cfg, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	storetest.Seed(t, c.Layout.FactoryAgentsDB())
	registrytest.Seed(t, c.Layout.FactoryDB())
	return c
}

// Off herdr the factory's runtime drives the terminal bridge, the copies'
// guard reads its agents by the agents store's names and your herdr session
// beside them, the toasts go to your herdr session, and what only herdr has
// (sidebar tokens, the reveal) is not wired. The place is bound to its
// server's ids first, and the binding is recorded with its backend and ids.
func TestTheFactoryDaemonOffHerdrDrivesTheBridge(t *testing.T) {
	for _, tc := range []struct {
		backend string
		set     func(*config.Config)
	}{
		{terminal.BackendRex, func(c *config.Config) { c.Rex.Socket = "/run/rex/server.sock" }},
		{terminal.BackendHerdrCore, func(c *config.Config) { c.HerdrCore.Socket = "/run/hc/magnum/magnum.sock" }},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Herdr.Socket = "/run/herdr/yours.sock"
			cfg.Panes.Factory = tc.backend
			tc.set(cfg)
			place := cfg.FactoryPanes()
			fake := terminaltest.NewFake(place, terminal.Traits{Splits: true, StatusTimes: true})
			fake.SetBinding("session:0123456789abcdef", "core-1")
			want := place
			want.Scope, want.Instance = "session:0123456789abcdef", "core-1"
			var asked []terminal.Endpoint
			withFactoryBackends(t, func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
				asked = append(asked, b)
				return fake, nil
			})
			c := factoryContext(t, cfg)
			d, err := buildFactoryDaemon(c, slog.LevelInfo)
			if err != nil {
				t.Fatalf("the factory daemon does not build on %s: %v", tc.backend, err)
			}
			t.Cleanup(func() { _ = d.Close() })
			if len(asked) != 2 || asked[0] != place || asked[1] != want {
				t.Fatalf("the panes opened on %+v, want %+v to bind it, then the bound %+v", asked, place, want)
			}
			own := d.Runtime.Herdr()
			if _, ok := own.(*herdrshim.Shim); !ok || d.Guard.Own != herdr.View(own) {
				t.Fatalf("the runtime reads %T and the guard %v, want the bound bridge for both", own, d.Guard.Own)
			}
			yours, ok := d.Guard.Yours.(*herdr.Client)
			if !ok || yours.Socket != "/run/herdr/yours.sock" || d.Guard.Review != nil {
				t.Fatalf("the guard reads %+v and %+v beside the factory's, want your herdr session alone", d.Guard.Yours, d.Guard.Review)
			}
			if toasts, ok := d.Notifier.Herdr.(*herdr.Client); !ok || toasts != yours {
				t.Fatalf("toasts go to %v, want your herdr session", d.Notifier.Herdr)
			}
			if d.Sidebar != nil || d.deps.Sidebar != nil || d.deps.Reveal != nil {
				t.Fatalf("herdr's own features off herdr: sidebar %v, tokens %t, reveal %t", d.Sidebar, d.deps.Sidebar != nil, d.deps.Reveal != nil)
			}
			rec, ok, err := app.RecordedPanes(context.Background(), d.Agents)
			if err != nil || !ok || rec != want {
				t.Fatalf("the agents store records %+v (%v, %v), want %+v", rec, ok, err, want)
			}
		})
	}
}

// A backend this build does not have builds no factory daemon, names it,
// and records nothing.
func TestTheFactoryDaemonRefusesABackendItDoesNotHave(t *testing.T) {
	withFactoryBackends(t, nil)
	cfg := config.Defaults()
	cfg.Panes.Factory = "tmux"
	c := factoryContext(t, cfg)
	d, err := buildFactoryDaemon(c, slog.LevelInfo)
	if err == nil {
		d.Close()
		t.Fatal("the factory daemon built with its panes on tmux")
	}
	if !strings.Contains(err.Error(), `backend "tmux"`) {
		t.Fatalf("the build failed with %v, want the backend named", err)
	}
	st := storetest.OpenFile(t, filepath.Join(t.TempDir(), "agents.db"))
	if _, _, err := factoryPanes(context.Background(), cfg, st, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("panes on tmux opened")
	}
	if _, ok, _ := st.GetKV(context.Background(), store.KVHerdrPanes); ok {
		t.Fatal("panes that did not open were recorded")
	}
}

// rowWithIDs gives agents store st a row whose session records ids of the
// panes the factory drove.
func rowWithIDs(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "factory:example/shop", Owner: "factory", Name: "shop", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "factory:task:1", Number: 1, URL: "factory://1",
		HeadSHA: "a1", InitialState: store.PRClaiming, Identity: "factory"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSession(ctx, store.Session{PRID: up.PR.ID, Role: "fx-writer", AgentName: new("mf-pr-1-claude-fx-writer"),
		HerdrWorkspaceID: new("w1"), HerdrPaneID: new("w1:p1"), State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}
}

// The factory follows its config, as every build did, and records where it
// opened its panes: on herdr as every build wrote a herdr record (no
// backend); a record of the same destination lends its ids (Rex's session
// id); one of another destination, or one this build cannot read, is
// replaced while no row holds an id of it. With ids held, a record of
// another destination is a move the daemon owes (bridge S14): its panes
// open where the record says, the record stays until the move records the
// config's, and the move's destination is the config's; an unreadable
// record makes the factory refuse to start.
func TestTheFactoryRecordsWhereItsPanesAre(t *testing.T) {
	withFactoryBackends(t, func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
		return terminaltest.NewFake(b, terminal.Traits{Splits: true}), nil
	})
	ctx := context.Background()
	log := slog.New(slog.DiscardHandler)
	st := storetest.OpenFile(t, filepath.Join(t.TempDir(), "agents.db"))
	record := func() string {
		t.Helper()
		v, _, err := st.GetKV(ctx, store.KVHerdrPanes)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	set := func(v string) {
		t.Helper()
		if err := st.SetKV(ctx, store.KVHerdrPanes, v); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Defaults()
	cfg.Factory.HerdrSession, cfg.Factory.HerdrSocket = "factory", "/run/herdr/factory.sock"
	p, to, err := factoryPanes(ctx, cfg, st, log)
	if err != nil || to != nil || p.Herdr == nil || p.Herdr.Socket != "/run/herdr/factory.sock" {
		t.Fatalf("herdr panes %+v, move to %v, %v; want the factory's session's client", p, to, err)
	}
	if got := record(); got != `{"name":"factory","socket":"/run/herdr/factory.sock"}` {
		t.Fatalf("a herdr record %s, want the one every build wrote", got)
	}

	cfg.Panes.Factory, cfg.Rex.Socket = terminal.BackendRex, "/run/rex/server.sock"
	bound := cfg.FactoryPanes()
	bound.Scope = "session:3"
	raw, _ := json.Marshal(bound)
	set(string(raw))
	if p, to, err = factoryPanes(ctx, cfg, st, log); err != nil || to != nil || p.Binding != bound || p.Herdr != nil {
		t.Fatalf("panes on %+v (herdr %v), move to %v, %v; want the recorded session's id kept: %+v", p.Binding, p.Herdr, to, err, bound)
	}
	if got := record(); got != string(raw) {
		t.Fatalf("the record %s changed, want %s", got, raw)
	}

	other := bound
	other.Name, other.Scope = "reviews", "session:1"
	raw, _ = json.Marshal(other)
	set(string(raw))
	if p, to, err = factoryPanes(ctx, cfg, st, log); err != nil || to != nil || p.Binding != cfg.FactoryPanes() {
		t.Fatalf("panes on %+v, move to %v, %v; want the config's %+v", p.Binding, to, err, cfg.FactoryPanes())
	}
	if rec, _ := app.ParsePanes(record()); rec != cfg.FactoryPanes() {
		t.Fatalf("the record %+v, want the config's %+v", rec, cfg.FactoryPanes())
	}

	set(`{"backend":"tmux","name":"x","socket":"/run/x.sock"}`)
	if p, to, err = factoryPanes(ctx, cfg, st, log); err != nil || to != nil || p.Binding != cfg.FactoryPanes() {
		t.Fatalf("panes on %+v, move to %v, %v over an unreadable record and no id; want the config's", p.Binding, to, err)
	}
	if rec, err := app.ParsePanes(record()); err != nil || rec != cfg.FactoryPanes() {
		t.Fatalf("the record %+v (%v), want the config's", rec, err)
	}

	// A row holds ids of the recorded destination: another session on the
	// same server is another destination, a move the daemon owes.
	rowWithIDs(t, st)
	set(string(raw))
	if p, to, err = factoryPanes(ctx, cfg, st, log); err != nil || p.Binding != other || to == nil || *to != cfg.FactoryPanes() {
		t.Fatalf("panes on %+v, move to %v, %v; want the recorded %+v and a move to the config's %+v", p.Binding, to, err, other,
			cfg.FactoryPanes())
	}
	if got := record(); got != string(raw) {
		t.Fatalf("the record %s changed before the move, want %s", got, raw)
	}

	set(`{"backend":"tmux","name":"x","socket":"/run/x.sock"}`)
	if _, _, err = factoryPanes(ctx, cfg, st, log); err == nil || !strings.Contains(err.Error(), "1 row holds ids of that place") {
		t.Fatalf("factoryPanes over an unreadable record and a row with ids = %v, want a refusal", err)
	}
	if got := record(); got != `{"backend":"tmux","name":"x","socket":"/run/x.sock"}` {
		t.Fatalf("the record %s changed under the refusal", got)
	}
}

// binds is how many times fake was asked to bind its destination.
func binds(fake *terminaltest.Fake) int {
	n := 0
	for _, c := range fake.Calls() {
		if c.Method == "Bind" {
			n++
		}
	}
	return n
}

// The factory binds its panes' place to its server's own ids at its start
// when its agents store records none of them (S13 commit 1, the ruling of
// item 7), as the review daemon's move does: Rex's session by its full id,
// herdr-core's core by its id. Its panes open on the bound place, and the
// record keeps the ids. A bound record is used as it is, with no ask; an
// unbound one of the same place is bound, also while rows hold ids of it (the
// label found that session). A bind that is refused leaves the place unbound
// as every build before, with a warning, and the next start asks again.
func TestTheFactoryBindsItsPanesAtItsStartWhenTheRecordIsUnbound(t *testing.T) {
	for _, tc := range []struct {
		backend         string
		set             func(*config.Config)
		scope, instance string
	}{
		{terminal.BackendRex, func(c *config.Config) { c.Rex.Socket = "/run/rex/server.sock" }, "session:0123456789abcdef", ""},
		{terminal.BackendHerdrCore, func(c *config.Config) { c.HerdrCore.Socket = "/run/hc/magnum/magnum.sock" }, "", "core-1"},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Panes.Factory = tc.backend
			tc.set(cfg)
			place := cfg.FactoryPanes()
			fake := terminaltest.NewFake(place, terminal.Traits{Splits: true})
			fake.SetBinding(tc.scope, tc.instance)
			var opened []terminal.Endpoint
			withFactoryBackends(t, func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
				opened = append(opened, b)
				return fake, nil
			})
			ctx := context.Background()
			var logged bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logged, nil))
			st := storetest.OpenFile(t, filepath.Join(t.TempDir(), "agents.db"))
			bound := place
			bound.Scope, bound.Instance = tc.scope, tc.instance
			start := func(want terminal.Endpoint, asks int) {
				t.Helper()
				before := binds(fake)
				p, to, err := factoryPanes(ctx, cfg, st, log)
				if err != nil || to != nil || p.Binding != want || opened[len(opened)-1] != want {
					t.Fatalf("panes on %+v (opened %+v), move to %v, %v; want them on %+v", p.Binding, opened, to, err, want)
				}
				if got := binds(fake) - before; got != asks {
					t.Fatalf("%d asks to bind, want %d", got, asks)
				}
				if rec, ok, err := app.RecordedPanes(ctx, st); err != nil || !ok || rec != want {
					t.Fatalf("the agents store records %+v (%v, %v), want %+v", rec, ok, err, want)
				}
			}

			start(bound, 1) // no record
			start(bound, 0) // a bound record is used as it is

			unbound, _ := json.Marshal(place)
			if err := st.SetKV(ctx, store.KVHerdrPanes, string(unbound)); err != nil {
				t.Fatal(err)
			}
			rowWithIDs(t, st)
			start(bound, 1) // an unbound record of the same place, ids held

			if err := st.SetKV(ctx, store.KVHerdrPanes, string(unbound)); err != nil {
				t.Fatal(err)
			}
			fake.Fail("Bind", fmt.Errorf("%w: two sessions are labeled %q", terminal.ErrUnavailable, place.Name))
			start(place, 1)
			if !strings.Contains(logged.String(), "two sessions are labeled") {
				t.Fatalf("a refused bind said nothing: %s", logged.String())
			}
			fake.Fail("Bind", nil)
			start(bound, 1) // the next start asks again

			// A move owed: the panes stay where the record says until the
			// move, which binds its destination itself; the old place is
			// asked nothing.
			old := place
			old.Name = "other"
			raw, _ := json.Marshal(old)
			if err := st.SetKV(ctx, store.KVHerdrPanes, string(raw)); err != nil {
				t.Fatal(err)
			}
			before := binds(fake)
			if p, to, err := factoryPanes(ctx, cfg, st, log); err != nil || to == nil || p.Binding != old || binds(fake) != before {
				t.Fatalf("panes on %+v, move to %v, %v, %d asks to bind; want the recorded %+v as it is and a move", p.Binding, to, err,
					binds(fake)-before, old)
			}
		})
	}
}

// Magnum's review panes off herdr: the local review asks their server
// through its adapter and opens no herdr window on them, and the copies'
// guard reads them as a third view through the bridge, which names its
// programs' agents.
func TestTheFactoryReadsMagnumsReviewPanesOffHerdr(t *testing.T) {
	cfg := config.Defaults()
	cfg.Herdr.Socket = "/run/herdr/yours.sock"
	cfg.Factory.HerdrSession, cfg.Factory.HerdrSocket = "factory", "/run/herdr/factory.sock"
	cfg.Panes.Backend, cfg.Panes.Factory, cfg.Rex.Socket = terminal.BackendRex, terminal.BackendHerdr, "/run/rex/server.sock"
	review := cfg.ReviewPanes()
	fake := terminaltest.NewFake(review, terminal.Traits{Splits: true})
	withFactoryBackends(t, func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
		if b != review {
			t.Errorf("opened %+v, want magnum's review panes %+v", b, review)
		}
		return fake, nil
	})
	up, open := factoryReviewSession(cfg, &execx.Fake{}, nil)
	if err := up(context.Background()); err != nil || open != nil {
		t.Fatalf("the review panes' ping %v, open %t; want the adapter's answer and no herdr window", err, open != nil)
	}
	if calls := fake.Calls(); len(calls) != 1 || calls[0].Method != "List" {
		t.Fatalf("the ping made %+v, want one listing", calls)
	}

	factory, err := app.OpenPanesWith(cfg, cfg.FactoryPanes(), nil, factoryBackends)
	if err != nil {
		t.Fatal(err)
	}
	g, yours := factoryGuard(cfg, factory, factory.Agents, slog.New(slog.DiscardHandler))
	if _, ok := g.Review.(*herdrshim.Shim); !ok || yours == nil || yours.Socket != "/run/herdr/yours.sock" || g.Yours != herdr.View(yours) {
		t.Fatalf("the guard reads %T as magnum's review panes and %+v as yours", g.Review, g.Yours)
	}
}

// Magnum's review panes are one session however their socket is spelled: a
// factory whose panes are in them reads them once, as its own, and a review
// session at your socket is yours, which the local review never opens a
// window of.
func TestTheReviewPanesSpelledOtherwiseAreOneSession(t *testing.T) {
	cfg := config.Defaults()
	cfg.Herdr.Socket = "/run/herdr/yours.sock"
	cfg.Herdr.ReviewSession, cfg.Herdr.ReviewSocket = "reviews", "/run/herdr/reviews.sock"
	cfg.Factory.HerdrSession, cfg.Factory.HerdrSocket = "factory", "/run/herdr/../herdr/reviews.sock"
	p, err := app.OpenPanes(cfg, cfg.FactoryPanes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := factoryGuard(cfg, p, p.Agents, slog.New(slog.DiscardHandler)); g.Review != nil {
		t.Fatalf("the guard reads the factory's own session again as magnum's review panes: %+v", g.Review)
	}

	cfg.Herdr.ReviewSocket = "/run/herdr/../herdr/yours.sock"
	if _, open := factoryReviewSession(cfg, &execx.Fake{}, nil); open != nil {
		t.Fatal("the local review opens a window of a review session at your socket")
	}
}

// Off macOS no herdr client opens on a screen (reveal.Reveal runs nothing
// there), so the factory has no opener of its herdr session nor of magnum's
// review session: a session that does not answer is said with the command
// that starts it, never "opened" twice an hour.
func TestOffMacOSTheFactoryOpensNoHerdrSession(t *testing.T) {
	storetest.Serial(t) // swaps the host's system
	cfg := config.Defaults()
	cfg.Herdr.Socket = "/run/herdr/yours.sock"
	cfg.Herdr.ReviewSession, cfg.Herdr.ReviewSocket = "reviews", "/run/herdr/reviews.sock"
	if _, open := factoryReviewSession(cfg, &execx.Fake{}, nil); open == nil || factoryRevealSession(cfg, "factory", &execx.Fake{}) == nil {
		t.Fatal("on macOS the factory has no opener of magnum's review session or of its own")
	}
	t.Cleanup(execx.SetHostOS("linux"))
	if _, open := factoryReviewSession(cfg, &execx.Fake{}, nil); open != nil {
		t.Fatal("off macOS the local review opens a herdr client of magnum's review session")
	}
	if factoryRevealSession(cfg, "factory", &execx.Fake{}) != nil {
		t.Fatal("off macOS the factory opens a herdr client of its own session")
	}
}

// The factory in your herdr session is one view of it, whatever the
// spelling of its socket (a binding comparison: one socket, one server), and
// its toasts go to that session's client.
func TestTheFactoryInYourSessionReadsItOnce(t *testing.T) {
	cfg := config.Defaults()
	cfg.Herdr.Socket = "/run/herdr/yours.sock"
	cfg.Factory.HerdrSocket = "/run/herdr/../herdr/yours.sock"
	p, err := app.OpenPanes(cfg, cfg.FactoryPanes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	g, yours := factoryGuard(cfg, p, p.Agents, slog.New(slog.DiscardHandler))
	if g.Yours != nil || g.Review != nil || yours != p.Herdr {
		t.Fatalf("the guard reads %+v and %+v beside the factory's, toasts on %v; want your session once", g.Yours, g.Review, yours)
	}
}
