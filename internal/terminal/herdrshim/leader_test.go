package herdrshim_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// leaderFake is the fake backend with a look of its own at a pane's
// foreground right before keys (terminal.LeaderKeyer, as herdr-core's
// adapter has): it records the leader each call names and refuses with
// refuse (nothing pressed) while it is set.
type leaderFake struct {
	*terminaltest.Fake
	leaders []int
	refuse  error
}

func (f *leaderFake) KeysToLeader(ctx context.Context, pane string, leader int, keys ...terminal.Key) error {
	f.leaders = append(f.leaders, leader)
	if f.refuse != nil {
		return f.refuse
	}
	return f.Keys(ctx, pane, keys...)
}

// unknownFake is the fake backend whose Process names no foreground group
// (0), as a backend that cannot read it does.
type unknownFake struct{ *terminaltest.Fake }

func (f unknownFake) Process(ctx context.Context, pane string) (terminal.Process, error) {
	p, err := f.Fake.Process(ctx, pane)
	p.ForegroundGroup = 0
	return p, err
}

// A park's and a quit's keys (PaneSendKeysToLeader) go through the
// backend's own look at the leader where it has one (herdr-core's adapter,
// on this machine), with no read of the shim's own; a backend without one
// (Rex) gets a read of the pane's process right before them, which must
// show the leader leading the pane's foreground. A refusal presses nothing
// and is herdr's agent_not_ready; a pane gone is pane_not_found; a key
// outside the vocabulary is invalid_key before any call.
func TestTheShimPressesALeadersKeysOnlyWhileItLeadsTheForeground(t *testing.T) {
	t.Run("a backend with its own look", func(t *testing.T) {
		ctx := t.Context()
		lf := &leaderFake{Fake: terminaltest.NewFake(terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews",
			Socket: "/tmp/hc-test.sock"}, terminal.Traits{SendsOnlyAtRest: true})}
		s := herdrshim.New(lf, herdrshim.Options{Programs: programs})
		_, root, err := lf.Open(ctx, terminal.GroupSpec{Label: "talkable#1", Cwd: "/w"})
		if err != nil {
			t.Fatal(err)
		}
		lf.SetForeground(root.ID, terminal.Proc{PID: 7311, Name: "claude", Argv: []string{"claude"}})
		n := len(lf.Calls())
		if err := s.PaneSendKeysToLeader(ctx, root.ID, 7311, "ctrl+c"); err != nil {
			t.Fatal(err)
		}
		if got := methods(lf.Calls()[n:]); !slices.Equal(got, []string{"Keys"}) || !slices.Equal(lf.leaders, []int{7311}) {
			t.Fatalf("calls %v, leaders %v: want the backend's own look at 7311 and its keys alone", got, lf.leaders)
		}
		lf.refuse = fmt.Errorf("hc terminal.keys: t1 names not process 7311 in its foreground; nothing was typed: %w", terminal.ErrNotReady)
		if err := s.PaneSendKeysToLeader(ctx, root.ID, 7311, "/", "e", "x", "i", "t", "enter"); !herdr.IsCode(err, herdr.CodeAgentNotReady) {
			t.Fatalf("a refused look = %v, want agent_not_ready", err)
		}
		lf.refuse = fmt.Errorf("hc terminal.get: t1: %w", terminal.ErrGone)
		if err := s.PaneSendKeysToLeader(ctx, root.ID, 7311, "ctrl+c"); !herdr.IsCode(err, herdr.CodePaneNotFound) {
			t.Fatalf("a pane gone = %v, want pane_not_found", err)
		}
		lf.refuse = fmt.Errorf("hc terminal.keys: t1: %w: %w", terminal.ErrNotReady, terminal.ErrUncertain)
		if err := s.PaneSendKeysToLeader(ctx, root.ID, 7311, "ctrl+c"); herdr.IsCode(err, herdr.CodeAgentNotReady) {
			t.Fatalf("keys that may have arrived = %v, want them not read as none pressed", err)
		}
		if got := lf.Typed(root.ID); !slices.Equal(got, []string{"key:ctrl+c"}) {
			t.Fatalf("typed %q, want the first ctrl+c alone", got)
		}
	})
	t.Run("a backend without", func(t *testing.T) {
		r := newRig(t)
		_, panes := r.open("talkable#1", 1)
		pane := panes[0]
		r.runs(pane, "claude", 7311, terminal.StatusIdle)
		n := len(r.fake.Calls())
		if err := r.shim.PaneSendKeysToLeader(r.ctx, pane, 7311, "ctrl+c"); err != nil {
			t.Fatal(err)
		}
		if got := methods(r.callsSince(n)); !slices.Equal(got, []string{"Process", "Keys"}) {
			t.Fatalf("calls %v, want the pane's process read right before its keys", got)
		}
		for _, c := range []struct {
			name   string
			leader int
			before func()
			code   string
		}{
			{"another leader", 7312, func() {}, herdr.CodeAgentNotReady},
			{"no leader", 0, func() {}, herdr.CodeAgentNotReady},
			{"the shell alone", 7311, func() { r.fake.SetForeground(pane) }, herdr.CodeAgentNotReady},
			{"a pane gone", 7311, func() { r.fake.Fail("Process", fmt.Errorf("rex: block: %w", terminal.ErrGone)) },
				herdr.CodePaneNotFound},
		} {
			c.before()
			n := len(r.fake.Calls())
			if err := r.shim.PaneSendKeysToLeader(r.ctx, pane, c.leader, "ctrl+c"); !herdr.IsCode(err, c.code) {
				t.Errorf("%s: %v, want %s", c.name, err, c.code)
			}
			if got := methods(r.callsSince(n)); slices.Contains(got, "Keys") {
				t.Errorf("%s: calls %v, want no keys", c.name, got)
			}
		}
		r.fake.Fail("Process", nil)
		n = len(r.fake.Calls())
		if err := r.shim.PaneSendKeysToLeader(r.ctx, pane, 7311, "Y!"); !herdr.IsCode(err, herdr.CodeInvalidKey) || len(r.callsSince(n)) > 0 {
			t.Fatalf("a key outside the vocabulary = %v, calls %v: want invalid_key before any call", err, r.callsSince(n))
		}
		if got := r.fake.Typed(pane); !slices.Equal(got, []string{"key:ctrl+c"}) {
			t.Fatalf("typed %q, want the first ctrl+c alone", got)
		}
	})
	t.Run("a backend that names no foreground group", func(t *testing.T) {
		ctx := t.Context()
		f := terminaltest.NewFake(terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/tmp/rex-test.sock"}, terminal.Traits{})
		s := herdrshim.New(unknownFake{f}, herdrshim.Options{Programs: programs})
		_, root, err := f.Open(ctx, terminal.GroupSpec{Label: "talkable#1", Cwd: "/w"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.PaneSendKeysToLeader(ctx, root.ID, 0, "ctrl+c"); !herdr.IsCode(err, herdr.CodeAgentNotReady) {
			t.Fatalf("no leader where no group is known = %v, want agent_not_ready", err)
		}
		if got := f.Typed(root.ID); len(got) != 0 {
			t.Fatalf("typed %q, want nothing", got)
		}
	})
}
