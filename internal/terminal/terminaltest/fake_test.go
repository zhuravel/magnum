package terminaltest_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The fake keeps the contract with each backend's traits: herdr's (splits,
// ids renumbered and programs ended by a restart, no status times), Rex's
// (ids kept, programs ended, status times) and herdr-core's (no splits; ids
// and programs kept, status times and turns), and with the one mix none of
// them has (ids renumbered, programs kept), where the suite finds a pane
// that kept its program by its labels.
func TestTheFakeKeepsTheTerminalContract(t *testing.T) {
	for name, tr := range map[string]terminal.Traits{
		"herdr":                     {Splits: true},
		"rex":                       {Splits: true, IDsSurviveRestart: true, StatusTimes: true},
		"herdr-core":                {IDsSurviveRestart: true, ProgramsSurviveRestart: true, StatusTimes: true, Turns: true, SendsOnlyAtRest: true},
		"renumbered, programs kept": {Splits: true, ProgramsSurviveRestart: true},
	} {
		t.Run(name, func(t *testing.T) {
			terminaltest.Conformance(t, func(*testing.T) terminaltest.Harness {
				return terminaltest.NewFake(terminal.Endpoint{Backend: name, Name: "reviews", Socket: "/tmp/talkable.sock"}, tr).Harness()
			})
		})
	}
}

// The suite asks no more than the contract states, so an honest backend
// that differs where the contract leaves it free passes: a revision that
// moves on every read (it must move only when the text does), labels lost in
// a restart that keeps no id and no program, and a program that comes back
// after a restart whose traits claim programs end (Rex's resume rules).
func TestTheSuiteAsksNoMoreThanTheContractStates(t *testing.T) {
	for name, c := range map[string]struct {
		tr      terminal.Traits
		restart func(f *terminaltest.Fake)
	}{
		"herdr, whose restart drops the labels": {terminal.Traits{Splits: true}, func(f *terminaltest.Fake) {
			f.Restart()
			v, err := f.List(context.Background())
			if err != nil {
				panic(err)
			}
			for _, p := range v.Panes {
				if err := f.Label(context.Background(), p.ID, ""); err != nil {
					panic(err)
				}
			}
		}},
		"rex, whose resume brings a program back": {terminal.Traits{Splits: true, IDsSurviveRestart: true}, func(f *terminaltest.Fake) {
			ctx := context.Background()
			v, err := f.List(ctx)
			if err != nil { // a stopped server: nothing runs to bring back
				f.Restart()
				return
			}
			running := map[string][]terminal.Proc{}
			for _, p := range v.Panes {
				if pi, err := f.Process(ctx, p.ID); err == nil && !terminal.IdleShell(pi) {
					running[p.ID] = pi.Foreground
				}
			}
			f.Restart()
			for id, procs := range running {
				f.SetForeground(id, procs...)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			terminaltest.Conformance(t, func(*testing.T) terminaltest.Harness {
				f := terminaltest.NewFake(terminal.Endpoint{Name: "reviews"}, c.tr)
				h := f.Harness()
				h.Backend = &everyReadMoves{Fake: f}
				h.Restart = func() { c.restart(f) }
				return h
			})
		})
	}
}

// everyReadMoves is the fake with a revision that moves on every read, and
// still whenever the text does.
type everyReadMoves struct {
	*terminaltest.Fake
	reads uint64
}

func (b *everyReadMoves) Read(ctx context.Context, pane string, r terminal.ReadSpec) (terminal.Screen, error) {
	s, err := b.Fake.Read(ctx, pane, r)
	b.reads++
	s.Revision = s.Revision<<32 | b.reads
	return s, err
}

// The fake records every call made to it, a refused one too, with its
// target and arguments, in the order they came.
func TestTheFakeRecordsEveryCallInOrder(t *testing.T) {
	ctx := context.Background()
	f := terminaltest.NewFake(terminal.Endpoint{Name: "reviews"}, terminal.Traits{Splits: true})
	g, root, err := f.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: "/tmp/talkable"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.Split(ctx, root.ID, terminal.PaneSpec{Place: terminal.Below, Cwd: "/tmp/talkable"})
	if err != nil {
		t.Fatal(err)
	}
	must(t, f.Label(ctx, p.ID, "judge"))
	must(t, f.Run(ctx, p.ID, "echo hello"))
	must(t, f.Keys(ctx, p.ID, terminal.KeyCtrlC, "y"))
	f.SetForeground(p.ID, terminal.Proc{PID: 4343, Name: "claude"}) // Send prompts a program, never the shell
	must(t, f.Send(ctx, p.ID, "Review PR #12.\nThen post."))
	if err := f.Keys(ctx, p.ID, "Enter"); err == nil {
		t.Fatal("Keys(Enter) was taken")
	}
	if _, err := f.Read(ctx, p.ID, terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 5, ANSI: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Process(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.List(ctx); err != nil {
		t.Fatal(err)
	}
	must(t, f.ClosePane(ctx, p.ID))
	if _, err := f.Get(ctx, p.ID); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Get of a closed pane = %v, want ErrGone", err)
	}
	must(t, f.CloseGroup(ctx, g.ID))
	want := []terminaltest.Call{
		{Method: "Open", Args: []string{"talkable-5", "/tmp/talkable"}},
		{Method: "Split", Target: root.ID, Args: []string{"below", "/tmp/talkable"}},
		{Method: "Label", Target: p.ID, Args: []string{"judge"}},
		{Method: "Run", Target: p.ID, Args: []string{"echo hello"}},
		{Method: "Keys", Target: p.ID, Args: []string{"ctrl+c", "y"}},
		{Method: "Send", Target: p.ID, Args: []string{"Review PR #12.\nThen post."}},
		{Method: "Keys", Target: p.ID, Args: []string{"Enter"}},
		{Method: "Read", Target: p.ID, Args: []string{"recent_unwrapped", "5", "ansi"}},
		{Method: "Process", Target: p.ID},
		{Method: "List"},
		{Method: "ClosePane", Target: p.ID},
		{Method: "Get", Target: p.ID},
		{Method: "CloseGroup", Target: g.ID},
	}
	if got := f.Calls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls\n got %+v\nwant %+v", got, want)
	}
	if got := f.Typed(p.ID); got != nil {
		t.Errorf("Typed of a closed pane = %q, want none", got)
	}
}

// A method told to fail fails every call with that error, types nothing,
// and works again once its failure is cleared; the other methods work
// meanwhile.
func TestAFailedMethodFailsUntilCleared(t *testing.T) {
	ctx := context.Background()
	f := terminaltest.NewFake(terminal.Endpoint{Name: "reviews"}, terminal.Traits{Splits: true})
	_, root, err := f.Open(ctx, terminal.GroupSpec{Label: "talkable-5"})
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	f.Fail("Run", boom)
	for range 2 {
		if err := f.Run(ctx, root.ID, "echo hello"); !errors.Is(err, boom) {
			t.Fatalf("Run = %v, want boom", err)
		}
	}
	must(t, f.Keys(ctx, root.ID, terminal.KeyEnter))
	if got := f.Typed(root.ID); !reflect.DeepEqual(got, []string{"key:enter"}) {
		t.Fatalf("typed %q, want only the key: a failed Run types nothing", got)
	}
	f.Fail("Run", nil)
	must(t, f.Run(ctx, root.ID, "echo hello"))
	if got := f.Typed(root.ID); !reflect.DeepEqual(got, []string{"key:enter", "run:echo hello"}) {
		t.Fatalf("typed %q after the failure was cleared", got)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The fake is a Focuser: Focus of a live pane is recorded and types
// nothing; a pane it does not have is ErrGone, a stopped server
// ErrNoServer, and a failure Fail sets is Focus's own.
func TestTheFakeFocusesAPaneAndTypesNothing(t *testing.T) {
	ctx := context.Background()
	f := terminaltest.NewFake(terminal.Endpoint{Name: "reviews"}, terminal.Traits{Splits: true})
	var fc terminal.Focuser = f
	_, root, err := f.Open(ctx, terminal.GroupSpec{Label: "talkable-5"})
	if err != nil {
		t.Fatal(err)
	}
	must(t, fc.Focus(ctx, root.ID))
	if got := f.Calls(); got[len(got)-1].Method != "Focus" || got[len(got)-1].Target != root.ID {
		t.Fatalf("calls %+v, want the focus of %s last", got, root.ID)
	}
	if got := f.Typed(root.ID); got != nil {
		t.Fatalf("a focus typed %q", got)
	}
	if err := fc.Focus(ctx, "p99"); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Focus of no pane = %v, want ErrGone", err)
	}
	boom := errors.New("boom")
	f.Fail("Focus", boom)
	if err := fc.Focus(ctx, root.ID); !errors.Is(err, boom) {
		t.Fatalf("Focus told to fail = %v", err)
	}
	f.Fail("Focus", nil)
	f.Stop()
	if err := fc.Focus(ctx, root.ID); !errors.Is(err, terminal.ErrNoServer) {
		t.Fatalf("Focus with the server stopped = %v, want ErrNoServer", err)
	}
}

// Lose ends every pane and group as herdr-core's holder loss does: the
// server answers, lists none, finds no old id, and keeps its instance.
func TestLoseEndsEveryPaneWhileTheServerRunsOn(t *testing.T) {
	ctx := context.Background()
	f := terminaltest.NewFake(terminal.Endpoint{Name: "reviews"}, terminal.Traits{IDsSurviveRestart: true, ProgramsSurviveRestart: true})
	g, root, err := f.Open(ctx, terminal.GroupSpec{Label: "talkable-5"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := f.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.Lose()
	v, err := f.List(ctx)
	if err != nil || len(v.Groups) != 0 || len(v.Panes) != 0 || v.Instance != before.Instance {
		t.Fatalf("after Lose the List is %+v (%v), want none, instance %q", v, err, before.Instance)
	}
	if _, err := f.Get(ctx, root.ID); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Get of the lost pane %s = %v, want ErrGone", root.ID, err)
	}
	if err := f.CloseGroup(ctx, g.ID); err == nil {
		t.Fatalf("the lost group %s closed", g.ID)
	}
}

// The fake binds: Bind answers with its endpoint and the Scope and Instance
// a test gave it (SetBinding; none: the endpoint as NewFake was given it),
// records the call, fails as Fail("Bind", err) says, and is no server while
// the server is stopped.
func TestTheFakeBindsAsTheTestSays(t *testing.T) {
	ctx := context.Background()
	ep := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/tmp/rex.sock"}
	f := terminaltest.NewFake(ep, terminal.Traits{})
	var b terminal.Binder = f
	if got, err := b.Bind(ctx); err != nil || got != ep {
		t.Fatalf("Bind with no binding given = %+v, %v; want %+v", got, err, ep)
	}
	f.SetBinding("session:01a24a7c-2498-795e-87b1-bc883d259fa3", "core-7")
	want := ep
	want.Scope, want.Instance = "session:01a24a7c-2498-795e-87b1-bc883d259fa3", "core-7"
	if got, err := b.Bind(ctx); err != nil || got != want {
		t.Fatalf("Bind with a binding given = %+v, %v; want %+v", got, err, want)
	}
	if f.Endpoint() != ep {
		t.Fatalf("Bind changed the fake's endpoint to %+v", f.Endpoint())
	}
	dup := fmt.Errorf("two sessions of the label: %w", terminal.ErrUnavailable)
	f.Fail("Bind", dup)
	if _, err := b.Bind(ctx); !errors.Is(err, dup) {
		t.Fatalf("Bind told to fail = %v, want %v", err, dup)
	}
	f.Fail("Bind", nil)
	f.Stop()
	if _, err := b.Bind(ctx); !errors.Is(err, terminal.ErrNoServer) || !errors.Is(err, terminal.ErrUnavailable) {
		t.Fatalf("Bind with the server stopped = %v, want ErrNoServer and ErrUnavailable", err)
	}
	if got := f.Calls(); len(got) != 4 || slices.ContainsFunc(got, func(c terminaltest.Call) bool { return c.Method != "Bind" }) {
		t.Fatalf("calls %+v, want four Binds", got)
	}
}
