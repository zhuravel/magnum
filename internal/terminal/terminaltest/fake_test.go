package terminaltest_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The fake keeps the contract with each backend's traits: herdr's (splits,
// ids renumbered and programs ended by a restart), Rex's (ids kept, programs
// ended) and herdr-core's (no splits; ids and programs kept).
func TestTheFakeKeepsTheTerminalContract(t *testing.T) {
	for name, tr := range map[string]terminal.Traits{
		"herdr":      {Splits: true},
		"rex":        {Splits: true, IDsSurviveRestart: true},
		"herdr-core": {IDsSurviveRestart: true, ProgramsSurviveRestart: true},
	} {
		t.Run(name, func(t *testing.T) {
			terminaltest.Conformance(t, func(*testing.T) terminaltest.Harness {
				return terminaltest.NewFake(terminal.Endpoint{Backend: name, Name: "reviews", Socket: "/tmp/talkable.sock"}, tr).Harness()
			})
		})
	}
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
