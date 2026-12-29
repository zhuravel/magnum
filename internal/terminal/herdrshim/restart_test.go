package herdrshim_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// restartRig is a shim over a fake of backend and traits tr, named by a
// registry (named: at first the agent of the judge's pane), with a PR's
// group of a judge and a shell open and the judge's agent at work in its
// pane.
type restartRig struct {
	*rig
	group string
	judge string
	shell string
	named []herdrshim.Named
}

func newRestartRig(t *testing.T, backend string, tr terminal.Traits) *restartRig {
	t.Helper()
	f := terminaltest.NewFake(terminal.Endpoint{Backend: backend, Name: "reviews", Socket: "/tmp/test.sock"}, tr)
	c := newClock()
	r := &restartRig{rig: &rig{t: t, ctx: t.Context(), fake: f, clock: c}}
	r.group, r.judge, r.shell = r.openPR()
	r.named = []herdrshim.Named{{Name: "mg-talkable-5-judge", Kind: "claude", Pane: r.judge}}
	r.shim = herdrshim.New(f, herdrshim.Options{Programs: programs, Clock: c}).ForNames(func(context.Context) ([]herdrshim.Named, error) {
		return r.named, nil
	})
	r.runs(r.judge, "claude", 4242, terminal.StatusWorking)
	return r
}

func (r *restartRig) openPR() (group, judge, shell string) {
	g, ids := r.open("talkable-5", 2)
	return g, ids[0], ids[1]
}

// snapshot takes a Snapshot through the shim, a minute after the last.
func (r *restartRig) snapshot() {
	r.t.Helper()
	r.clock.mu.Lock()
	r.clock.now = r.clock.now.Add(time.Minute)
	r.clock.mu.Unlock()
	if _, err := r.shim.Snapshot(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

// A restart of the server the shim cannot see through Snapshot alone counts
// once, at the first Snapshot that shows it, with the time of that Snapshot
// and what showed it, and every Snapshot after it shows the same restart:
// on Rex (programs end, the shells come back in the same panes) by the new
// shells, on herdr-core by the panes a holder's loss ended, and on a
// backend that renumbers its ids by its new state. herdr-core's core
// restart keeps every program, and counts none.
func TestTheShimCountsARestartOnceByWhatShowsIt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backend string
		tr      terminal.Traits
		restart func(f *terminaltest.Fake)
		want    string
	}{
		{"rex: the shells come back, the programs are gone", terminal.BackendRex, rexTraits, (*terminaltest.Fake).Restart, herdrshim.WhyNewShells},
		{"herdr-core: a core restart keeps the programs", terminal.BackendHerdrCore, hcTraits, (*terminaltest.Fake).Restart, ""},
		{"herdr-core: a holder's loss ends the panes", terminal.BackendHerdrCore, hcTraits, (*terminaltest.Fake).Lose, herdrshim.WhyPanesGone},
		{"a server that renumbers its ids", terminal.BackendRex, terminal.Traits{Splits: true}, (*terminaltest.Fake).Restart, herdrshim.WhyNewState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRestartRig(t, tc.backend, tc.tr)
			r.snapshot()
			if got := r.shim.Restarts(); got != (herdrshim.Restart{}) {
				t.Fatalf("before any restart the shim counts %+v", got)
			}
			tc.restart(r.fake)
			r.snapshot()
			at := r.clock.Now()
			r.snapshot()
			got := r.shim.Restarts()
			if tc.want == "" {
				if got != (herdrshim.Restart{}) {
					t.Fatalf("a restart that keeps every program counts %+v", got)
				}
				return
			}
			if want := (herdrshim.Restart{N: 1, At: at, Why: tc.want}); got != want {
				t.Fatalf("after a restart and two Snapshots the shim counts %+v, want %+v", got, want)
			}
		})
	}
}

// What is no restart counts none: the agent's own exit (its pane back at
// the same shell), one pane gone while others stay, every pane gone where
// the shim itself closed each (a group, two panes), a Snapshot the server
// did not answer, and every Snapshot of a shim made over a server that runs
// (a daemon's restart: nothing to compare with yet).
func TestWhatIsNoRestartCountsNone(t *testing.T) {
	r := newRestartRig(t, terminal.BackendRex, rexTraits)
	r.snapshot()
	r.fake.SetForeground(r.judge) // the agent exits: its shell is the same
	r.snapshot()
	r.runs(r.judge, "claude", 4244, terminal.StatusWorking)
	if err := r.fake.ClosePane(r.ctx, r.shell); err != nil { // another process closed one pane
		t.Fatal(err)
	}
	r.snapshot()
	_, ids := r.open("talkable-6", 2)
	r.runs(ids[0], "codex", 5151, terminal.StatusIdle)
	r.named = append(r.named, herdrshim.Named{Name: "mg-talkable-6-review", Kind: "codex", Pane: ids[0]})
	r.snapshot()
	if err := r.shim.WorkspaceClose(r.ctx, r.group); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := r.shim.PaneClose(r.ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	r.snapshot()
	r.fake.Stop()
	if _, err := r.shim.Snapshot(r.ctx); err == nil {
		t.Fatal("a Snapshot of a stopped server answered")
	}
	if got := r.shim.Restarts(); got != (herdrshim.Restart{}) {
		t.Fatalf("no restart, yet the shim counts %+v", got)
	}

	live := newRestartRig(t, terminal.BackendRex, rexTraits)
	live.fake.Restart() // before this shim was made
	live.runs(live.judge, "claude", 4243, terminal.StatusIdle)
	live.snapshot()
	live.snapshot()
	if got := live.shim.Restarts(); got != (herdrshim.Restart{}) {
		t.Fatalf("a new shim over a running server counts %+v", got)
	}
}

// shellFlip is a backend whose List reads the shell of each pane pids names
// as its pid there (-1: not read), as a read of another process of the
// pane than its shell would; the other panes as the server has them.
type shellFlip struct {
	*terminaltest.Fake
	pids map[string]int
}

func (b *shellFlip) List(ctx context.Context) (terminal.View, error) {
	v, err := b.Fake.List(ctx)
	for i := range v.Panes {
		if pid, ok := b.pids[v.Panes[i].ID]; ok {
			v.Panes[i].Foreground.ShellPID = max(pid, 0)
		}
	}
	return v, err
}

// One pane's shell read anew while another pane keeps its own is no
// restart: a restart that ends the programs gives every pane a new shell.
// A pane whose shell one List did not read keeps the shell it had for the
// next.
func TestOnePaneWithANewShellBesideOneThatKeepsItsOwnCountsNone(t *testing.T) {
	r := newRestartRig(t, terminal.BackendRex, rexTraits)
	flip := &shellFlip{Fake: r.fake, pids: map[string]int{}}
	r.shim = herdrshim.New(flip, herdrshim.Options{Programs: programs, Clock: r.clock}).ForNames(func(context.Context) ([]herdrshim.Named, error) {
		return r.named, nil
	})
	r.snapshot()
	flip.pids[r.judge] = 99999
	r.snapshot()
	if got := r.shim.Restarts(); got != (herdrshim.Restart{}) {
		t.Fatalf("one pane's new shell beside one that kept its own counts %+v", got)
	}

	flip.pids = map[string]int{r.judge: 99999, r.shell: -1} // the shell pane's shell not read
	r.snapshot()
	flip.pids = map[string]int{r.judge: 12345} // the shell pane reads its own shell again
	r.snapshot()
	if got := r.shim.Restarts(); got != (herdrshim.Restart{}) {
		t.Fatalf("a new shell beside one a List did not read, then read the same, counts %+v", got)
	}
}

// A close the shim made that the next List shows undone (the close failed)
// excuses no later loss: the panes of that List are what a loss is told
// against.
func TestACloseTheNextListUndidExcusesNoLaterLoss(t *testing.T) {
	r := newRestartRig(t, terminal.BackendHerdrCore, hcTraits)
	r.snapshot()
	r.fake.Fail("ClosePane", errors.New("hc: the core refused the close"))
	if err := r.shim.PaneClose(r.ctx, r.judge); err == nil {
		t.Fatal("the close went through")
	}
	r.fake.Fail("ClosePane", nil)
	r.snapshot() // the judge's pane is still there
	r.fake.Lose()
	r.snapshot()
	if got := r.shim.Restarts(); got.N != 1 || got.Why != herdrshim.WhyPanesGone {
		t.Fatalf("after the holder's loss the shim counts %+v, want one restart by the panes gone", got)
	}
}

// A restart the server's stop hid from a Snapshot (it failed meanwhile)
// counts once at the first Snapshot that answers after it.
func TestARestartBehindAStoppedServerCountsWhenItAnswersAgain(t *testing.T) {
	r := newRestartRig(t, terminal.BackendRex, rexTraits)
	r.snapshot()
	r.fake.Stop()
	if _, err := r.shim.Snapshot(r.ctx); err == nil {
		t.Fatal("a Snapshot of a stopped server answered")
	}
	r.fake.Restart()
	r.snapshot()
	if got := r.shim.Restarts(); got.N != 1 || got.Why != herdrshim.WhyNewShells {
		t.Fatalf("after the server answered again the shim counts %+v, want one restart by the new shells", got)
	}
}

// A second restart counts as the second: N goes to 2, with the time of the
// Snapshot that showed it and what showed it, so a reader that says each
// restart once (the engine's panes.restarted, the factory's event) says it
// too, as it said the first.
func TestASecondRestartCountsAsTheSecond(t *testing.T) {
	r := newRestartRig(t, terminal.BackendRex, rexTraits)
	r.snapshot()
	r.fake.Restart()
	r.snapshot()
	first := r.clock.Now()
	if got, want := r.shim.Restarts(), (herdrshim.Restart{N: 1, At: first, Why: herdrshim.WhyNewShells}); got != want {
		t.Fatalf("after the first restart the shim counts %+v, want %+v", got, want)
	}
	r.runs(r.judge, "claude", 4243, terminal.StatusWorking) // the judge resumed in its pane
	r.snapshot()
	r.fake.Restart()
	r.snapshot()
	at := r.clock.Now()
	r.snapshot()
	if got, want := r.shim.Restarts(), (herdrshim.Restart{N: 2, At: at, Why: herdrshim.WhyNewShells}); got != want {
		t.Fatalf("after a second restart the shim counts %+v, want %+v", got, want)
	}
}

// Every copy of a shim (ForNames: the daemon's view, each Manager's) counts
// the same restarts, so a restart one copy's Snapshot showed is not counted
// again by another's.
func TestTheCopiesOfAShimShareItsRestarts(t *testing.T) {
	r := newRestartRig(t, terminal.BackendRex, rexTraits)
	other := r.shim.ForNames(func(context.Context) ([]herdrshim.Named, error) { return nil, nil })
	r.snapshot()
	if _, err := other.Snapshot(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.fake.Restart()
	if _, err := other.Snapshot(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.snapshot()
	if a, b := r.shim.Restarts(), other.Restarts(); a.N != 1 || a != b {
		t.Fatalf("the copies count %+v and %+v, want the same one restart", a, b)
	}
}

// On herdr the shim counts no restart: herdr renumbers its ids, and magnum
// adopts the agents herdr restores (agents.StartAgent), as before.
func TestTheShimOverHerdrCountsNoRestart(t *testing.T) {
	r := newRestartRig(t, terminal.BackendHerdr, herdrTraits)
	r.snapshot()
	r.fake.Restart()
	r.snapshot()
	r.fake.Lose()
	r.snapshot()
	if got := r.shim.Restarts(); got != (herdrshim.Restart{}) {
		t.Fatalf("over herdr the shim counts %+v", got)
	}
}

// over puts r's shim over b, a backend in front of its fake.
func (r *restartRig) over(b terminal.Backend) {
	r.shim = herdrshim.New(b, herdrshim.Options{Programs: programs, Clock: r.clock}).ForNames(func(context.Context) ([]herdrshim.Named, error) {
		return r.named, nil
	})
}

// listHook runs after its backend's List was read and before the shim sees
// it: what another goroutine does while a Snapshot is under way.
type listHook struct {
	terminal.Backend
	after func()
}

func (b *listHook) List(ctx context.Context) (terminal.View, error) {
	v, err := b.Backend.List(ctx)
	if f := b.after; f != nil {
		b.after = nil
		f()
	}
	return v, err
}

// A pane list read before magnum closed the last pane, and seen after it,
// still shows the pane. It wiped the note of the close, so the next one,
// without the pane, counted as a server that lost every pane: the factory
// said so ten times in December 2026 while the server ran on.
func TestACloseWhileASnapshotIsUnderWayIsNoRestart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		close func(r *restartRig) error
	}{
		{"its panes one by one", func(r *restartRig) error {
			return errors.Join(r.shim.PaneClose(r.ctx, r.judge), r.shim.PaneClose(r.ctx, r.shell))
		}},
		{"its group", func(r *restartRig) error { return r.shim.WorkspaceClose(r.ctx, r.group) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRestartRig(t, terminal.BackendHerdrCore, hcTraits)
			hook := &listHook{Backend: r.fake}
			r.over(hook)
			r.snapshot()
			hook.after = func() {
				if err := tc.close(r); err != nil {
					t.Error(err)
				}
			}
			r.snapshot() // its List still shows the panes
			r.snapshot() // they are gone
			if got := r.shim.Restarts(); got != (herdrshim.Restart{}) {
				t.Fatalf("closes during a Snapshot count %+v", got)
			}
		})
	}
}

// Two Snapshots at once can be seen in the other order than they were read:
// the older one, whose List still shows a pane that the newer one saw gone,
// changes nothing.
func TestAnOlderSnapshotSeenLateIsNoRestart(t *testing.T) {
	r := newRestartRig(t, terminal.BackendHerdrCore, hcTraits)
	hook := &listHook{Backend: r.fake}
	r.over(hook)
	r.snapshot()
	hook.after = func() {
		if err := r.shim.WorkspaceClose(r.ctx, r.group); err != nil {
			t.Error(err)
		}
		r.snapshot() // read later, seen first: the panes are gone
	}
	r.snapshot()
	r.snapshot()
	if got := r.shim.Restarts(); got != (herdrshim.Restart{}) {
		t.Fatalf("a Snapshot seen late counts %+v", got)
	}
}

// closeHook runs before and after its backend's ClosePane, while the shim's
// close is still under way.
type closeHook struct {
	terminal.Backend
	around func()
}

func (b *closeHook) ClosePane(ctx context.Context, id string) error {
	b.around()
	err := b.Backend.ClosePane(ctx, id)
	b.around()
	return err
}

// A close takes several calls of the core. A Snapshot at its start still
// shows the pane, and one before its end shows it gone: both belong to the
// close.
func TestSnapshotsWhileACloseIsUnderWayAreNoRestart(t *testing.T) {
	r := newRestartRig(t, terminal.BackendHerdrCore, hcTraits)
	if err := r.fake.ClosePane(r.ctx, r.shell); err != nil {
		t.Fatal(err)
	}
	r.over(&closeHook{Backend: r.fake, around: r.snapshot})
	r.snapshot()
	if err := r.shim.PaneClose(r.ctx, r.judge); err != nil {
		t.Fatal(err)
	}
	r.snapshot()
	if got := r.shim.Restarts(); got != (herdrshim.Restart{}) {
		t.Fatalf("Snapshots during a close count %+v", got)
	}
}

// A pane that is still listed shows that the server runs, also one whose
// close is under way: the last other pane may go meanwhile.
func TestAPaneBeingClosedStillShowsTheServerRuns(t *testing.T) {
	r := newRestartRig(t, terminal.BackendHerdrCore, hcTraits)
	once := false
	r.over(&closeHook{Backend: r.fake, around: func() {
		if once {
			return
		}
		once = true
		if err := r.fake.ClosePane(r.ctx, r.judge); err != nil { // by someone else
			t.Error(err)
		}
		r.snapshot()
	}})
	r.snapshot()
	if err := r.shim.PaneClose(r.ctx, r.shell); err != nil {
		t.Fatal(err)
	}
	if got := r.shim.Restarts(); got != (herdrshim.Restart{}) {
		t.Fatalf("a pane gone beside one being closed counts %+v", got)
	}
}
