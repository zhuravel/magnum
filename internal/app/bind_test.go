package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The review daemon's move binds its destination before it records it
// (bridge S11): BindPanes opens the place through its adapter and answers
// the adapter's Bind, Rex's session by its full id, herdr-core's core by
// its id; a place on herdr binds nothing and opens nothing.
func TestBindPanesAnswersTheAdaptersBindAndBindsNothingOnHerdr(t *testing.T) {
	ctx := context.Background()
	cfg := config.Defaults()
	dir := t.TempDir()
	rex := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: filepath.Join(dir, "rex.sock")}
	hc := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: filepath.Join(dir, "magnum.sock")}
	const id = "session:01a2488a-22db-7e57-b58d-58eabe301c6d"
	for _, c := range []struct {
		place, want     terminal.Endpoint
		scope, instance string
	}{
		{rex, terminal.Endpoint{Backend: rex.Backend, Name: rex.Name, Socket: rex.Socket, Scope: id}, id, ""},
		{hc, terminal.Endpoint{Backend: hc.Backend, Name: hc.Name, Socket: hc.Socket, Instance: "core-7"}, "", "core-7"},
	} {
		fake := terminaltest.NewFake(c.place, terminal.Traits{})
		fake.SetBinding(c.scope, c.instance)
		var asked []terminal.Endpoint
		open := func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
			asked = append(asked, b)
			return fake, nil
		}
		got, err := BindPanes(ctx, cfg, c.place, open)
		if err != nil || got != c.want || len(asked) != 1 || asked[0] != c.place {
			t.Fatalf("BindPanes(%s) = %+v, %v (opened %+v); want %+v", c.place.Where(), got, err, asked, c.want)
		}

		refused := fmt.Errorf("two sessions: %w", terminal.ErrUnavailable)
		fake.Fail("Bind", refused)
		if _, err := BindPanes(ctx, cfg, c.place, open); !errors.Is(err, terminal.ErrUnavailable) {
			t.Fatalf("a refused bind of %s = %v, want the adapter's error", c.place.Where(), err)
		}
	}

	herdrPlace := config.HerdrPanes(herdr.Session{Name: "reviews", Socket: filepath.Join(dir, "herdr.sock")})
	got, err := BindPanes(ctx, cfg, herdrPlace, func(*config.Config, terminal.Endpoint) (terminal.Backend, error) {
		t.Error("a herdr place was opened to bind it")
		return nil, errors.New("opened")
	})
	if err != nil || got != herdrPlace {
		t.Fatalf("BindPanes(herdr) = %+v, %v; want the place as it is", got, err)
	}
}

// A place whose adapter cannot be opened, or binds nothing, is no binding:
// the move waits on the error rather than record the place unbound.
func TestBindPanesRefusesAnAdapterThatOpensOrBindsNothing(t *testing.T) {
	ctx := context.Background()
	cfg := config.Defaults()
	rex := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: filepath.Join(t.TempDir(), "rex.sock")}
	_, err := BindPanes(ctx, cfg, rex, func(*config.Config, terminal.Endpoint) (terminal.Backend, error) {
		return nil, fmt.Errorf("no rex binary: %w", terminal.ErrUnavailable)
	})
	if err == nil || !strings.Contains(err.Error(), "open Rex session reviews to bind it: no rex binary") {
		t.Fatalf("an adapter that does not open = %v", err)
	}
	notABinder := struct{ terminal.Backend }{terminaltest.NewFake(rex, terminal.Traits{})}
	_, err = BindPanes(ctx, cfg, rex, func(*config.Config, terminal.Endpoint) (terminal.Backend, error) { return notABinder, nil })
	if err == nil || !strings.Contains(err.Error(), "the rex adapter cannot bind Rex session reviews") {
		t.Fatalf("an adapter with no Bind = %v", err)
	}
}

// The App binds through the backends it opens its panes with
// (Options.Backends), so a test's fake, never a server, answers.
func TestTheAppBindsThroughTheBackendsItOpensWith(t *testing.T) {
	yours := newHerdrServer(t, herdr.Snapshot{})
	rex := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: filepath.Join(t.TempDir(), "rex.sock")}
	fake := terminaltest.NewFake(rex, terminal.Traits{})
	fake.SetBinding("session:01a2488a-22db-7e57-b58d-58eabe301c6d", "")
	open := func(*config.Config, terminal.Endpoint) (terminal.Backend, error) { return fake, nil }
	a, _ := testAppSeeded(t, herdrConfig(yours.socket, ""), Options{Backends: open}, nil)
	if got, err := a.BindPanes(context.Background(), rex); err != nil || got.Scope != "session:01a2488a-22db-7e57-b58d-58eabe301c6d" {
		t.Fatalf("the App's bind = %+v, %v; want the fake's answer", got, err)
	}
}
