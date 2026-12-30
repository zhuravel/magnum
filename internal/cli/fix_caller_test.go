package cli

import (
	"testing"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// Who `magnum fix --off` takes for a person: only one at a terminal without
// an agent's environment, and whoever answered a screen's y/N. Everybody
// else is an agent's session, by the name it gives, or by what tells: its
// environment's names (never their values), or that it has no terminal.
func TestOnlyAPersonsFixOffIsYours(t *testing.T) {
	for _, tc := range []struct {
		name             string
		env              map[string]string
		noIn, noOut      bool
		o                fixOpts
		surface, session string
	}{
		{name: "you at a terminal", surface: fixwork.OffAtTerminal},
		{name: "you on a screen", noIn: true, env: map[string]string{"CLAUDECODE": "1"}, o: fixOpts{surface: screenSurface}, surface: fixwork.OffOnScreen},
		{name: "Claude Code's shell", env: map[string]string{"CLAUDECODE": "1"}, surface: "cli", session: "Claude Code"},
		{name: "Codex's shell", env: map[string]string{"CODEX_THREAD_ID": "private"}, surface: "cli", session: "Codex"},
		{name: "another agent's", env: map[string]string{"AI_AGENT": "private"}, surface: "cli", session: "an agent"},
		{name: "a session that names itself", env: map[string]string{"CLAUDECODE": "1"}, o: fixOpts{session: "PR  shepherd\n"}, surface: "cli", session: "PR shepherd"},
		{name: "a session over SSH", noIn: true, noOut: true, surface: "cli", session: noTerminalSession},
		{name: "input from a pipe", noIn: true, surface: "cli", session: noTerminalSession},
		{name: "output into a pipe", noOut: true, surface: "cli", session: noTerminalSession},
	} {
		h := newActHarness(t)
		h.env, h.d.StdinTTY, h.d.StdoutTTY = tc.env, !tc.noIn, !tc.noOut
		if surface, session := offCaller(h.d, tc.o); surface != tc.surface || session != tc.session {
			t.Errorf("%s: %q, %q; want %q, %q", tc.name, surface, session, tc.surface, tc.session)
		}
	}
}

// `magnum fix --off` tells both daemons who asks: the review daemon for a PR
// magnum fixes itself, the factory for one it fixes. --session goes with
// --off and --on alone, and names somebody: an empty one would pass for you
// at a terminal.
func TestFixOffTellsBothDaemonsWhoAsks(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, "fix is off") }
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	h.stdin("y\n")
	for _, args := range [][]string{{"5", "--off"}, {"5", "--off", "--yes", "--session", "PR shepherd"}, {"5", "--on", "--yes"},
		{"5", "--on", "--yes", "--session", " PR shepherd "}} {
		if code := h.cmd("fix", args...); code != 0 {
			t.Fatalf("fix %v: exit %d: %s", args, code, h.errb.String())
		}
	}
	reqs := h.requests()
	if len(reqs) != 4 {
		t.Fatalf("requests %+v, want four", reqs)
	}
	for i, want := range [][2]string{{fixwork.OffAtTerminal, ""}, {"cli", "PR shepherd"}, {"", ""}, {"", "PR shepherd"}} {
		if p := actDecode[engine.FixPayload](t, reqs[i].Payload); [2]string{p.OffAt, p.Session} != want {
			t.Errorf("the review daemon's request %d: %+v, want %q", i, p, want)
		}
	}
	for want, all := range map[string][][]string{
		"--session goes with --off or --on alone": {{"5", "--session", "PR shepherd"}, {"--drained", "--session", "PR shepherd"}},
		"--session needs the session's name":      {{"5", "--off", "--session", ""}, {"5", "--off", "--yes", "--session", "  "}},
	} {
		for _, args := range all {
			h.errb.Reset()
			if code := h.cmd("fix", args...); code != 2 {
				t.Errorf("fix %v: exit %d, want 2", args, code)
			}
			actContains(t, h.errb.String(), "magnum fix: "+want)
		}
	}

	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true
	fh.answer = func(registry.Request) (string, string) { return registry.RequestDone, "done" }
	fh.stdin("y\n")
	for _, args := range [][]string{{shopRef, "--off"}, {shopRef, "--off", "--yes", "--session", "PR shepherd"}} {
		if code := fh.cmd("fix", args...); code != 0 {
			t.Fatalf("fix %v: exit %d: %s", args, code, fh.errb.String())
		}
	}
	freqs := fh.freqs()
	if len(freqs) != 2 {
		t.Fatalf("the factory's requests %v, want two", freqKinds(freqs))
	}
	for i, want := range [][2]string{{fixwork.OffAtTerminal, ""}, {"cli", "PR shepherd"}} {
		if p := actDecode[factory.FixSwitchPayload](t, freqs[i].Payload); [2]string{p.Surface, p.Session} != want {
			t.Errorf("the factory's request %d: %+v, want %q", i, p, want)
		}
	}
}
