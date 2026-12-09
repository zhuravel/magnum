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

// advance moves the clock by d, as time passing during a call.
func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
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

// unknownForeground is the fake as a backend whose List and Get read no
// foreground (herdr's): the shim asks each pane's Process. hide, when set,
// hides only the panes it holds; nil hides every pane's.
type unknownForeground struct {
	*terminaltest.Fake
	hide map[string]bool
}

func (b unknownForeground) List(ctx context.Context) (terminal.View, error) {
	v, err := b.Fake.List(ctx)
	for i := range v.Panes {
		if b.hide == nil || b.hide[v.Panes[i].ID] {
			v.Panes[i].Foreground = terminal.Foreground{}
		}
	}
	return v, err
}

func (b unknownForeground) Get(ctx context.Context, pane string) (terminal.Pane, error) {
	p, err := b.Fake.Get(ctx, pane)
	if b.hide == nil || b.hide[pane] {
		p.Foreground = terminal.Foreground{}
	}
	return p, err
}

// readsNoForeground makes r's shim one over a backend whose List and Get
// read no foreground of the panes hidden (every pane's when none is named),
// as herdr's do.
func (r *rig) readsNoForeground(hidden ...string) {
	b := unknownForeground{Fake: r.fake}
	if len(hidden) > 0 {
		b.hide = map[string]bool{}
		for _, id := range hidden {
			b.hide[id] = true
		}
	}
	r.shim = herdrshim.New(b, herdrshim.Options{Programs: programs, Clock: r.clock})
}

// eachForeground runs check on a rig whose backend reads the foreground
// with List and Get (Rex, herdr-core) and on one whose backend does not
// (herdr): the shim's answers are the same.
func eachForeground(t *testing.T, check func(t *testing.T, r *rig)) {
	t.Helper()
	t.Run("the list shows the foreground", func(t *testing.T) { check(t, newRig(t)) })
	t.Run("only Process shows the foreground", func(t *testing.T) {
		r := newRig(t)
		r.readsNoForeground()
		check(t, r)
	})
}
