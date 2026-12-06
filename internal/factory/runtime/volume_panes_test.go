package runtime

import (
	"errors"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/terminal"
)

// The heal of a server macOS denies the copies' volume decides by where the
// runtime's panes are (Deps.Binding), not by the config: off herdr it never
// stops a server (magnum's own Rex server and herdr-core core restart only
// through `magnum panes restart`), and the line it sends you names that
// server, what to allow and the command that restarts it, in no herdr
// words. The config here names the factory's own herdr session, and the
// runtime's herdr could stop it: only the binding keeps the stop off.
func TestAHealOffHerdrStopsNoServerAndNamesItsServer(t *testing.T) {
	for _, tc := range []struct {
		backend string
		where   string
		words   []string
	}{
		{terminal.BackendRex, "Rex session factory", []string{"magnum's Rex server", "allow Rex and magnum", "`magnum panes restart rex --drain`"}},
		{terminal.BackendHerdrCore, "herdr-core space factory",
			[]string{"magnum's herdr-core core", "allow hc and magnum", "`magnum panes restart herdr-core --drain`"}},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			g := newRig(t)
			g.binding = terminal.Endpoint{Backend: tc.backend, Name: "factory", Socket: "/run/magnum/" + tc.backend + ".sock"}
			g.restart()
			if !ownSession(g.cfg, g.cfg.FactoryPanes()) {
				t.Fatal("the config does not name the factory's own herdr session: the test proves nothing")
			}
			g.h.exitAtStart = deniedScreen
			g.launch("fx-repro")

			_, err := g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-repro"), "reproduce the bug")
			d, ok := errors.AsType[*DeniedError](err)
			if !ok {
				t.Fatalf("Send = %v, want the line for you", err)
			}
			if n := g.h.stopCount(); n != 0 {
				t.Fatalf("%d stops of a server off herdr", n)
			}
			line := d.Error()
			for _, w := range append(tc.words, "/") {
				if !strings.Contains(line, w) {
					t.Errorf("the line %q does not say %q", line, w)
				}
			}
			if strings.Contains(strings.ToLower(line), "herdr server") || strings.Contains(line, "herdr and magnum") {
				t.Errorf("the line %q speaks of herdr's server off herdr", line)
			}
			told := false
			for _, ev := range g.herdrEvents() {
				told = told || (strings.Contains(ev, tc.where+", whose server it never stops") && strings.Contains(ev, d.Error()))
			}
			if !told {
				t.Errorf("herdr events %q, want the place and the line said", g.herdrEvents())
			}
		})
	}
}

// A refusal the daemon shares, off herdr, is said in no herdr words: the
// server of the place the panes are in is not restarted, as no server is
// off herdr anyway.
func TestADenialTheDaemonSharesOffHerdrNamesThePlace(t *testing.T) {
	g := newRig(t)
	g.binding = terminal.Endpoint{Backend: terminal.BackendRex, Name: "factory", Socket: "/run/magnum/rex.sock"}
	g.restart()
	g.unreadable = true
	g.h.exitAtStart = deniedScreen
	g.launch("fx-repro")
	_, _ = g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-repro"), "reproduce the bug")
	evs := g.herdrEvents()
	if len(evs) != 1 || !strings.Contains(evs[0], "so the server of Rex session factory is not restarted") || strings.Contains(evs[0], "herdr") {
		t.Fatalf("herdr events %q, want the place named in no herdr words", evs)
	}
}

// While the runtime drives the factory's own herdr session and the config
// already names another place (a move of the factory's panes waits), the
// heal still knows that session as its own: the binding decides, and its
// words name it as every build did.
func TestTheHealKnowsTheSessionItDrivesWhileAMoveWaits(t *testing.T) {
	c := config.Defaults()
	c.Panes.Factory, c.Rex = terminal.BackendRex, config.DefaultRex()
	ownHerdr := config.HerdrPanes(c.FactoryHerdr())
	if !ownSession(c, ownHerdr) {
		t.Fatal("the factory's own herdr session it drives is not its own while the config names Rex")
	}
	if got, want := notOwnSession(ownHerdr), "the factory's herdr session is not its own, so it never stops its server"; got != want {
		t.Fatalf("on herdr: %q, want %q", got, want)
	}
	if ownSession(c, c.FactoryPanes()) {
		t.Fatal("the factory's Rex session is a herdr session of its own")
	}
}
