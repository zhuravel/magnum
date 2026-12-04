package herdrshim_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// t0 is the test clock's start.
var t0 = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

// programs are the agent kinds a test's shim knows by their programs' names.
var programs = map[string]string{"claude": "claude", "codex": "codex"}

// testClock is a Clock whose Sleep moves it at once; onSleep, when set, runs
// after each sleep with its count (it may change the panes).
type testClock struct {
	mu      sync.Mutex
	now     time.Time
	slept   []time.Duration
	onSleep func(n int)
}

func newClock() *testClock { return &testClock{now: t0} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.slept = append(c.slept, d)
	n, hook := len(c.slept), c.onSleep
	c.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return ctx.Err()
}

func (c *testClock) sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.slept)
}

// rig is a shim over a fresh fake (herdr's traits), its clock a testClock.
type rig struct {
	t     *testing.T
	ctx   context.Context
	fake  *terminaltest.Fake
	clock *testClock
	shim  *herdrshim.Shim
}

func newRig(t *testing.T) *rig {
	t.Helper()
	f := terminaltest.NewFake(terminal.Endpoint{Backend: "rex", Name: "reviews", Socket: "/tmp/rex-test.sock"}, terminal.Traits{Splits: true})
	c := newClock()
	return &rig{t: t, ctx: t.Context(), fake: f, clock: c, shim: herdrshim.New(f, herdrshim.Options{Programs: programs, Clock: c})}
}

// open opens a group labeled label on the fake itself, with n panes in it
// (its root and n-1 splits); it returns the group's id and its panes' ids.
func (r *rig) open(label string, n int) (string, []string) {
	r.t.Helper()
	g, root, err := r.fake.Open(r.ctx, terminal.GroupSpec{Label: label, Cwd: "/w/" + label})
	if err != nil {
		r.t.Fatal(err)
	}
	ids := []string{root.ID}
	for range n - 1 {
		p, err := r.fake.Split(r.ctx, root.ID, terminal.PaneSpec{Place: terminal.Below, Cwd: "/w/" + label})
		if err != nil {
			r.t.Fatal(err)
		}
		ids = append(ids, p.ID)
	}
	return g.ID, ids
}

// calls are the fake's calls since the n-th.
func (r *rig) callsSince(n int) []terminaltest.Call { return r.fake.Calls()[n:] }

// methods are the methods of calls, in order.
func methods(calls []terminaltest.Call) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = c.Method
	}
	return out
}

// runs puts program in the pane's foreground (pid pid), reporting itself
// as program with status st.
func (r *rig) runs(pane, program string, pid int, st terminal.Status) {
	r.fake.SetForeground(pane, terminal.Proc{PID: pid, Name: program, Argv: []string{program, "--flag"}, Cwd: "/w"})
	r.fake.SetStatus(pane, program, st)
}
