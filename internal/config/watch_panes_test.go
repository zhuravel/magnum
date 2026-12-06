package config

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
)

// sandboxWatch is a second watch, of the sandbox alone, on panes.
func sandboxWatch(panes string) string {
	return "[[watch]]\nowner = \"zhuravel\"\ninclude = [\"sandbox\"]\nidentity = \"z\"\npanes = \"" + panes + "\"\n"
}

// [[watch]] panes routes one watch's PRs to a destination of their own
// (bridge S13, D3): "" follows [panes] backend, and so does the backend's
// own name (no route); rex or herdr-core is the review place on that
// backend ([rex] review_session, [herdr_core] review_space), herdr the
// [herdr] review session. Only a watch on another backend than [panes]
// backend is routed, and the destinations in use are listed once each.
func TestAWatchsPanesRouteItsRepositoriesAlone(t *testing.T) {
	two := snapTOML + sandboxWatch("rex") + "\n[rex]\nsocket = \"/tmp/magnum-test-rex.sock\"\n"
	cfg, _, err := loadUser(t, two)
	if err != nil {
		t.Fatal(err)
	}
	example, sandbox := &cfg.Watches[0], &cfg.Watches[1]
	if b := cfg.WatchPanesBackend(example); b != terminal.BackendHerdr || cfg.WatchRouted(example) {
		t.Errorf("a watch with no panes: backend %q routed %v; want herdr's, not routed", b, cfg.WatchRouted(example))
	}
	if got := cfg.WatchPanes(example); got != cfg.ReviewPanes() {
		t.Errorf("a watch with no panes is at %+v, want the review panes %+v", got, cfg.ReviewPanes())
	}
	want := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/tmp/magnum-test-rex.sock"}
	if b, got := cfg.WatchPanesBackend(sandbox), cfg.WatchPanes(sandbox); b != terminal.BackendRex || got != want || !cfg.WatchRouted(sandbox) {
		t.Errorf("panes = \"rex\": backend %q at %+v routed %v; want rex at %+v, routed", b, got, cfg.WatchRouted(sandbox), want)
	}
	if got := cfg.RoutedBackends(); len(got) != 1 || got[0] != terminal.BackendRex {
		t.Errorf("RoutedBackends() = %v, want [rex]", got)
	}
	if got := cfg.WatchFor("zhuravel/sandbox"); got == nil || !cfg.WatchRouted(got) {
		t.Errorf("the sandbox's watch %+v is not routed", got)
	}
	if got := cfg.RepoPanesBackend("zhuravel/sandbox"); got != terminal.BackendRex {
		t.Errorf("the sandbox's PRs are on %q, want rex", got)
	}
	if got := cfg.RepoPanesBackend("example/shop"); got != "" {
		t.Errorf("a PR of the first watch is on %q, want the daemon's own binding (\"\")", got)
	}
	if got := cfg.RepoPanesBackend("elsewhere/x"); got != "" {
		t.Errorf("a PR of no watch is on %q, want the daemon's own binding (\"\")", got)
	}

	// The backend's own name routes nothing; herdr under a Rex backend is
	// the [herdr] review session, routed.
	same, _, err := loadUser(t, snapTOML+sandboxWatch("herdr"))
	if err != nil {
		t.Fatal(err)
	}
	if same.WatchRouted(&same.Watches[1]) || len(same.RoutedBackends()) != 0 {
		t.Errorf("panes = \"herdr\" under the herdr backend: routed %v, destinations %v; want none",
			same.WatchRouted(&same.Watches[1]), same.RoutedBackends())
	}
	back, _, err := loadUser(t, two+"\n[panes]\nbackend = \"rex\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if back.WatchRouted(&back.Watches[1]) || len(back.RoutedBackends()) != 0 {
		t.Errorf("panes = \"rex\" under the rex backend: routed %v, destinations %v; want none",
			back.WatchRouted(&back.Watches[1]), back.RoutedBackends())
	}
	back.Watches[0].Panes = terminal.BackendHerdr
	if !back.WatchRouted(&back.Watches[0]) || back.WatchPanes(&back.Watches[0]) != HerdrPanes(back.ReviewHerdr()) ||
		len(back.RoutedBackends()) != 1 || back.RoutedBackends()[0] != terminal.BackendHerdr {
		t.Errorf("panes = \"herdr\" under the rex backend: routed %v at %+v, destinations %v; want the [herdr] review session, routed",
			back.WatchRouted(&back.Watches[0]), back.WatchPanes(&back.Watches[0]), back.RoutedBackends())
	}
}

// A watch's panes takes the values [panes] backend takes, each with its
// section's checks: another value is refused with the watch named, and a
// selected backend's socket that no unix socket can be is refused once,
// however many sides and watches select it.
func TestAWatchsPanesIsCheckedAsTheBackendIs(t *testing.T) {
	for _, v := range []string{"Rex", "tmux", "yours"} {
		_, _, err := loadUser(t, snapTOML+sandboxWatch(v))
		for _, want := range []string{`watch zhuravel: panes "` + v + `"`, `"herdr", "rex" or "herdr-core"`} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("panes %q: err = %v, want one containing %s", v, err, want)
			}
		}
	}
	long := "/tmp/" + strings.Repeat("s", 100) + ".sock"
	for _, c := range []struct{ backend, section, key string }{
		{terminal.BackendRex, "[rex]\nsocket", "rex.socket"},
		{terminal.BackendHerdrCore, "[herdr_core]\nsocket", "herdr_core.socket"},
	} {
		watch := sandboxWatch(c.backend)
		for _, more := range []string{"", "[[watch]]\nowner = \"zhuravel\"\ninclude = [\"shop\"]\nidentity = \"z\"\npanes = \"" + c.backend + "\"\n",
			"\n[panes]\nfactory = \"" + c.backend + "\"\n"} {
			_, _, err := loadUser(t, snapTOML+watch+more+"\n"+c.section+" = \""+long+"\"\n")
			if err == nil || !strings.Contains(err.Error(), c.key) || strings.Count(err.Error(), "at most 103") != 1 {
				t.Errorf("a watch on %s with a long %s (and %q): err = %v, want the socket refused once, named", c.backend, c.key, more, err)
			}
		}
	}
	for _, b := range []string{"", terminal.BackendHerdr, terminal.BackendRex, terminal.BackendHerdrCore} {
		c := validPipelineConfig()
		c.Watches[0].Panes = b
		if err := c.Validate(); err != nil {
			t.Errorf("panes %q built in code: Validate() = %v", b, err)
		}
	}
}

// Each watch has a name of its owner and its includes (sorted, in
// brackets), and " #n" for the n-th watch of a name: two watches of one
// owner, such as a routed one that includes one repository beside the
// owner's main one, never share the record of their panes' move or a row
// of status and doctor (the S13 review's P3-3).
func TestEachWatchHasANameOfItsOwnerAndItsIncludes(t *testing.T) {
	c := &Config{Watches: []Watch{
		{Owner: "talkable"},
		{Owner: "talkable", Include: []string{"sandbox", "app"}},
		{Owner: "zhuravel"},
		{Owner: "talkable", Include: []string{"app", "sandbox"}},
		{Owner: "talkable", Exclude: []string{"shop"}},
	}}
	want := []string{"talkable", "talkable [app, sandbox]", "zhuravel", "talkable [app, sandbox] #2", "talkable #2"}
	for i := range c.Watches {
		if got := c.WatchName(&c.Watches[i]); got != want[i] {
			t.Errorf("watch %d: name %q, want %q", i+1, got, want[i])
		}
	}
	if got := c.WatchName(&Watch{Owner: "example", Include: []string{"shop"}}); got != "example [shop]" {
		t.Errorf("a watch of no config: name %q, want its owner and includes", got)
	}
	if got := c.WatchName(nil); got != "" {
		t.Errorf("no watch: name %q, want none", got)
	}
}
