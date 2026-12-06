package runtime

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// The heal stops a herdr server only when the session is the factory's own:
// never herdr's default session, never yours ([terminal] session), never the
// review daemon's ([herdr] review_session), by name or by socket, even when a
// config names one of them as the factory's. The sockets compare as
// bindings (terminal.Endpoint.Same), and panes off herdr are in no herdr
// session of the factory's.
func TestTheHealStopsOnlyTheFactorysOwnHerdrSession(t *testing.T) {
	cfg := func(factory, factorySocket, terminal, review, yourSocket string) *config.Config {
		c := &config.Config{}
		c.Factory.HerdrSession, c.Factory.HerdrSocket = factory, factorySocket
		c.Terminal.Session, c.Herdr.ReviewSession, c.Herdr.Socket = terminal, review, yourSocket
		return c
	}
	for _, tc := range []struct {
		name string
		c    *config.Config
		own  bool
	}{
		{"the factory's own session", cfg("factory", "", "", "reviews", ""), true},
		{"herdr's default session", cfg("", "", "", "reviews", ""), false},
		{"named default", cfg("default", "", "", "reviews", ""), false},
		{"the review daemon's session", cfg("reviews", "", "", "reviews", ""), false},
		{"your terminal's session", cfg("work", "", "work", "reviews", ""), false},
		{"your session's socket", cfg("factory", "/tmp/x/herdr.sock", "", "reviews", "/tmp/x/herdr.sock"), false},
		{"your session's socket, spelled otherwise", cfg("factory", "/tmp/x/../x/herdr.sock", "", "reviews", "/tmp/x/herdr.sock"), false},
		{"your named session's own socket", cfg("factory", herdr.SessionSocket("work"), "work", "reviews", ""), false},
		{"the review session's socket", func() *config.Config {
			c := cfg("factory", "/tmp/r/herdr.sock", "", "reviews", "")
			c.Herdr.ReviewSocket = "/tmp/r/herdr.sock"
			return c
		}(), false},
		{"the factory's panes on Rex", func() *config.Config {
			c := cfg("factory", "", "", "reviews", "")
			c.Panes.Factory, c.Rex = terminal.BackendRex, config.DefaultRex()
			return c
		}(), false},
		{"the factory's panes on herdr-core", func() *config.Config {
			c := cfg("factory", "", "", "reviews", "")
			c.Panes.Factory, c.HerdrCore = terminal.BackendHerdrCore, config.DefaultHerdrCore()
			return c
		}(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ownSession(tc.c, tc.c.FactoryPanes()); got != tc.own {
				t.Errorf("ownSession = %v, want %v", got, tc.own)
			}
		})
	}
}

// Why a heal stops no server names where the factory's panes are: herdr's
// words on herdr, as every build said, the backend's place off it.
func TestAHealThatStopsNoServerSaysWhereThePanesAre(t *testing.T) {
	c := &config.Config{}
	c.Factory.HerdrSession = "factory"
	if got, want := notOwnSession(c.FactoryPanes()), "the factory's herdr session is not its own, so it never stops its server"; got != want {
		t.Fatalf("on herdr: %q, want %q", got, want)
	}
	c.Panes.Factory, c.Rex = terminal.BackendRex, config.DefaultRex()
	if got := notOwnSession(c.FactoryPanes()); !strings.Contains(got, "Rex session factory") || strings.Contains(got, "herdr session") {
		t.Fatalf("on Rex: %q, want the Rex session named", got)
	}
}
