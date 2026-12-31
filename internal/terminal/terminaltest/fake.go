// Package terminaltest holds a hermetic terminal.Backend (Fake) and the
// contract suite (Conformance) that the fake, the herdr adapter and every
// later adapter pass.
package terminaltest

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
)

// ScreenRows is the height of a fake pane's screen: a Visible read shows its
// last ScreenRows lines.
const ScreenRows = 24

// historyLines is how many lines a fake pane keeps; a Recent read that asks
// past what was dropped is Truncated.
const historyLines = 1000

// Call is one call made to a Fake: its method, the pane or group it names
// ("" for List and Open), and its other arguments as text.
type Call struct {
	Method string
	Target string
	Args   []string
}

// Fake is an in-memory terminal.Backend. Its ids are g<n> for groups and
// p<n> for panes, its instance fake-<n>. It reads every pane's foreground
// with List and Get (Foreground.Known). With Traits.StatusTimes a status
// that changes moves StatusAt a millisecond on from the last one the fake
// gave; with Traits.Turns Turn counts the times it left working. It is safe
// for concurrent use.
type Fake struct {
	ep terminal.Endpoint
	tr terminal.Traits

	mu       sync.Mutex
	stopped  bool
	instance int
	groups   []*fakeGroup
	panes    []*fakePane
	ngroup   int
	npane    int
	pid      int
	clock    time.Time
	calls    []Call
	fails    map[string]error
	onInput  func(pane string, typed []string)
	binding  *fakeBinding
}

// fakeBinding is the Scope and Instance Bind answers with (SetBinding).
type fakeBinding struct{ scope, instance string }

type fakeGroup struct{ id, label string }

type fakePane struct {
	id, group, label, cwd string
	program               string
	status                terminal.Status
	kind                  string
	lines                 []string
	dropped               int
	rev                   uint64
	statusAt              time.Time
	turn                  uint64
	shell                 int
	fg                    []terminal.Proc
	typed                 []string
}

var (
	_ terminal.Backend = (*Fake)(nil)
	_ terminal.Focuser = (*Fake)(nil)
	_ terminal.Binder  = (*Fake)(nil)
)

// NewFake is a Fake of endpoint ep with traits tr, its server running and
// no pane open.
func NewFake(ep terminal.Endpoint, tr terminal.Traits) *Fake {
	return &Fake{ep: ep, tr: tr, pid: 1000, instance: 1, clock: time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC),
		fails: map[string]error{}}
}

// Harness is the fake as Conformance drives it.
func (f *Fake) Harness() Harness {
	return Harness{
		Backend: f, Rows: ScreenRows,
		Print: f.Print, SetForeground: f.SetForeground, Typed: f.Typed, Stop: f.Stop, Restart: f.Restart,
		Block:  func(pane string) { f.SetStatus(pane, "claude", terminal.StatusBlocked) },
		Report: func(pane string, st terminal.Status) { f.SetStatus(pane, "claude", st) },
		End:    f.End,
	}
}

// Endpoint is the endpoint NewFake was given.
func (f *Fake) Endpoint() terminal.Endpoint { return f.ep }

// Traits are the traits NewFake was given: they decide what Restart keeps.
func (f *Fake) Traits() terminal.Traits { return f.tr }

// call records a call and answers whether it may go on: not while the
// server is stopped (ErrNoServer), nor while its method is told to fail
// (Fail), nor once ctx is done. f.mu is held.
func (f *Fake) call(ctx context.Context, method, target string, args ...string) error {
	return f.callChecked(ctx, nil, method, target, args...)
}

// callChecked is call for a method that checks its input: a refusal (the
// answer of terminal.CheckLine, CheckKeys or CheckPlace) comes before the
// server is asked, as in the contract, since checking input needs no server.
// The refused call is recorded all the same. f.mu is held.
func (f *Fake) callChecked(ctx context.Context, refusal error, method, target string, args ...string) error {
	f.calls = append(f.calls, Call{Method: method, Target: target, Args: args})
	switch {
	case refusal != nil:
		return refusal
	case f.stopped:
		return fmt.Errorf("terminaltest %s: %w: %w", method, terminal.ErrUnavailable, terminal.ErrNoServer)
	case f.fails[method] != nil:
		return f.fails[method]
	}
	return ctx.Err()
}

// pane is the live pane id, or ErrGone. f.mu is held.
func (f *Fake) pane(method, id string) (*fakePane, error) {
	for _, p := range f.panes {
		if p.id == id {
			return p, nil
		}
	}
	return nil, fmt.Errorf("terminaltest %s: %w: no pane %s", method, terminal.ErrGone, id)
}

// mustPane is the live pane id for a test's own helper, which a pane the
// fake does not have panics: the test named the wrong one.
func (f *Fake) mustPane(helper, id string) *fakePane {
	p, err := f.pane(helper, id)
	if err != nil {
		panic(err)
	}
	return p
}

func (f *Fake) newPane(group, cwd string) *fakePane {
	f.npane++
	f.pid++
	p := &fakePane{id: "p" + strconv.Itoa(f.npane), group: group, cwd: cwd, shell: f.pid}
	f.panes = append(f.panes, p)
	return p
}

func (p *fakePane) view() terminal.Pane {
	fg := terminal.Foreground{Known: true, Shell: len(p.fg) == 0, Name: "zsh", ShellPID: p.shell}
	if !fg.Shell {
		fg.Name = p.fg[0].Name
		if len(p.fg[0].Argv) > 0 {
			fg.Argv0 = p.fg[0].Argv[0]
		}
	}
	return terminal.Pane{ID: p.id, Group: p.group, Label: p.label, Cwd: p.cwd, ForegroundCwd: p.cwd, Program: p.program,
		Status: p.status, StatusAt: p.statusAt, Turn: p.turn, Kind: p.kind, Foreground: fg}
}

// report has the pane's program report itself as program, in state st, of
// kind kind, and moves StatusAt and Turn as the traits say. f.mu is held.
func (f *Fake) report(p *fakePane, program string, st terminal.Status, kind string) {
	if st != p.status && f.tr.StatusTimes {
		f.clock = f.clock.Add(time.Millisecond)
		p.statusAt = f.clock
	}
	if p.status == terminal.StatusWorking && st != terminal.StatusWorking && f.tr.Turns {
		p.turn++
	}
	p.program, p.status, p.kind = program, st, kind
}

// List is every group and every pane, in the order they were made.
func (f *Fake) List(ctx context.Context) (terminal.View, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call(ctx, "List", ""); err != nil {
		return terminal.View{}, err
	}
	v := terminal.View{Instance: "fake-" + strconv.Itoa(f.instance)}
	for _, g := range f.groups {
		v.Groups = append(v.Groups, terminal.Group{ID: g.id, Label: g.label})
	}
	for _, p := range f.panes {
		v.Panes = append(v.Panes, p.view())
	}
	return v, nil
}

// Get is one pane.
func (f *Fake) Get(ctx context.Context, pane string) (terminal.Pane, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call(ctx, "Get", pane); err != nil {
		return terminal.Pane{}, err
	}
	p, err := f.pane("Get", pane)
	if err != nil {
		return terminal.Pane{}, err
	}
	return p.view(), nil
}

// Open makes a group and its root shell.
func (f *Fake) Open(ctx context.Context, g terminal.GroupSpec) (terminal.Group, terminal.Pane, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call(ctx, "Open", "", g.Label, g.Cwd); err != nil {
		return terminal.Group{}, terminal.Pane{}, err
	}
	f.ngroup++
	grp := &fakeGroup{id: "g" + strconv.Itoa(f.ngroup), label: g.Label}
	f.groups = append(f.groups, grp)
	root := f.newPane(grp.id, g.Cwd)
	return terminal.Group{ID: grp.id, Label: grp.label}, root.view(), nil
}

// Split adds a shell to the anchor's group. A place other than Right or
// Below is refused with ErrInvalidInput, also while the server is stopped.
func (f *Fake) Split(ctx context.Context, anchor string, s terminal.PaneSpec) (terminal.Pane, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.callChecked(ctx, terminal.CheckPlace(s.Place), "Split", anchor, string(s.Place), s.Cwd); err != nil {
		return terminal.Pane{}, err
	}
	a, err := f.pane("Split", anchor)
	if err != nil {
		return terminal.Pane{}, err
	}
	return f.newPane(a.group, s.Cwd).view(), nil
}

// Focus shows a pane in the fake's app (terminal.Focuser): it records the
// call and changes nothing else. A test that needs a backend with no
// Focuser hides it behind a struct that embeds the Backend alone.
func (f *Fake) Focus(ctx context.Context, pane string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call(ctx, "Focus", pane); err != nil {
		return err
	}
	_, err := f.pane("Focus", pane)
	return err
}

// Label sets a pane's label.
func (f *Fake) Label(ctx context.Context, pane, label string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call(ctx, "Label", pane, label); err != nil {
		return err
	}
	p, err := f.pane("Label", pane)
	if err != nil {
		return err
	}
	p.label = label
	return nil
}

// ClosePane closes one pane; a group whose last pane closes closes with it,
// as herdr's workspace does.
func (f *Fake) ClosePane(ctx context.Context, pane string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call(ctx, "ClosePane", pane); err != nil {
		return err
	}
	p, err := f.pane("ClosePane", pane)
	if err != nil {
		return err
	}
	f.remove(p)
	return nil
}

// remove takes p out, and its group with it when p was its last pane. f.mu
// is held.
func (f *Fake) remove(p *fakePane) {
	f.panes = slices.DeleteFunc(f.panes, func(q *fakePane) bool { return q == p })
	if !slices.ContainsFunc(f.panes, func(q *fakePane) bool { return q.group == p.group }) {
		f.groups = slices.DeleteFunc(f.groups, func(g *fakeGroup) bool { return g.id == p.group })
	}
}

// End has the pane's shell exit: the pane is gone, as the contract has it
// for a pane whose root program ended, and its group with it when it was
// the last.
func (f *Fake) End(pane string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remove(f.mustPane("End", pane))
}

// CloseGroup closes a group and its panes.
func (f *Fake) CloseGroup(ctx context.Context, group string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call(ctx, "CloseGroup", group); err != nil {
		return err
	}
	if !slices.ContainsFunc(f.groups, func(g *fakeGroup) bool { return g.id == group }) {
		return fmt.Errorf("terminaltest CloseGroup: %w: no group %s", terminal.ErrGone, group)
	}
	f.groups = slices.DeleteFunc(f.groups, func(g *fakeGroup) bool { return g.id == group })
	f.panes = slices.DeleteFunc(f.panes, func(p *fakePane) bool { return p.group == group })
	return nil
}

// Run types line and Enter: Typed shows "run:<line>". A line that is not one
// printable line (terminal.CheckLine: a line break or another control byte,
// or text that is not valid UTF-8) is refused with ErrInvalidInput, and
// nothing is typed. The refusal comes before the stopped server's, as the
// contract orders.
func (f *Fake) Run(ctx context.Context, pane, line string) error {
	return f.typeIn(ctx, terminal.CheckLine(line), "Run", pane, []string{line}, func(*fakePane) ([]string, error) {
		return []string{"run:" + line}, nil
	})
}

// Send pastes text and presses Enter: Typed shows "paste:<text>", then
// "key:enter". A text Send may not paste (terminal.CheckText) is refused
// with ErrInvalidInput, also while the server is stopped; a program that
// reports itself blocked refuses it with ErrBlocked; a pane whose shell
// alone runs (SetForeground of none), and, with Traits.SendsOnlyAtRest, a
// program that does not report itself idle, done or error, with ErrNotReady.
// Either way nothing is typed.
func (f *Fake) Send(ctx context.Context, pane, text string) error {
	return f.typeIn(ctx, terminal.CheckText(text), "Send", pane, []string{text}, func(p *fakePane) ([]string, error) {
		switch {
		case p.status == terminal.StatusBlocked:
			return nil, fmt.Errorf("terminaltest Send: %w: %s waits on a dialog", terminal.ErrBlocked, p.program)
		case len(p.fg) == 0:
			return nil, fmt.Errorf("terminaltest Send: %w: only the shell of %s runs", terminal.ErrNotReady, p.id)
		case f.tr.SendsOnlyAtRest && p.status != terminal.StatusIdle && p.status != terminal.StatusDone && p.status != terminal.StatusError:
			return nil, fmt.Errorf("terminaltest Send: %w: %s is %q, not at rest", terminal.ErrNotReady, p.id, p.status)
		}
		return []string{"paste:" + text, "key:" + string(terminal.KeyEnter)}, nil
	})
}

// Keys presses keys: Typed shows "key:<key>" for each. A key outside the
// vocabulary (or no key) refuses them all with ErrInvalidInput, also while
// the server is stopped.
func (f *Fake) Keys(ctx context.Context, pane string, keys ...terminal.Key) error {
	args := make([]string, len(keys))
	typed := make([]string, len(keys))
	for i, k := range keys {
		args[i], typed[i] = string(k), "key:"+string(k)
	}
	return f.typeIn(ctx, terminal.CheckKeys(keys...), "Keys", pane, args, func(*fakePane) ([]string, error) { return typed, nil })
}

// typeIn is a call of method that types into pane: recorded with args, it
// fails as call does (refusal, the refusal of its input, first), then as the
// pane does, then as input does (what it types, or why it types nothing);
// what it typed goes into Typed. Once f.mu is let go, the OnInput hook gets
// it, before the call returns.
func (f *Fake) typeIn(ctx context.Context, refusal error, method, pane string, args []string, input func(p *fakePane) ([]string, error)) error {
	f.mu.Lock()
	typed, hook, err := func() ([]string, func(string, []string), error) {
		if err := f.callChecked(ctx, refusal, method, pane, args...); err != nil {
			return nil, nil, err
		}
		p, err := f.pane(method, pane)
		if err != nil {
			return nil, nil, err
		}
		typed, err := input(p)
		if err != nil {
			return nil, nil, err
		}
		p.typed = append(p.typed, typed...)
		return typed, f.onInput, nil
	}()
	f.mu.Unlock()
	if hook != nil {
		hook(pane, typed)
	}
	return err
}

// OnInput has fn run after each Run, Send and Keys that typed into a pane,
// with what it typed in Typed's words ("run:<line>"; "paste:<text>" and
// "key:enter"; "key:<key>" for each key), before the call returns and
// outside the fake's lock: a test's program reacts to its input there (a
// launch line starts it, SetForeground; a prompt has it report working,
// SetStatus). nil removes it.
func (f *Fake) OnInput(fn func(pane string, typed []string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onInput = fn
}

// Read returns what Print printed: a Visible read the last ScreenRows lines
// (Lines aside), any other the last Lines lines kept (0: all of them).
func (f *Fake) Read(ctx context.Context, pane string, r terminal.ReadSpec) (terminal.Screen, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	format := "text"
	if r.ANSI {
		format = "ansi"
	}
	if err := f.call(ctx, "Read", pane, string(r.Source), strconv.Itoa(r.Lines), format); err != nil {
		return terminal.Screen{}, err
	}
	p, err := f.pane("Read", pane)
	if err != nil {
		return terminal.Screen{}, err
	}
	n, truncated := len(p.lines), false
	switch r.Source {
	case terminal.Visible:
		n = min(n, ScreenRows)
	case "", terminal.Recent, terminal.RecentUnwrapped:
		if r.Lines > 0 && r.Lines <= n {
			n = r.Lines
		} else {
			truncated = p.dropped > 0
		}
	default:
		return terminal.Screen{}, fmt.Errorf("terminaltest Read: unknown source %q", r.Source)
	}
	return terminal.Screen{Text: strings.Join(p.lines[len(p.lines)-n:], "\n"), Revision: p.rev, Truncated: truncated}, nil
}

// Process is the pane's shell, and in its foreground what SetForeground
// put there, else the shell.
func (f *Fake) Process(ctx context.Context, pane string) (terminal.Process, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call(ctx, "Process", pane); err != nil {
		return terminal.Process{}, err
	}
	p, err := f.pane("Process", pane)
	if err != nil {
		return terminal.Process{}, err
	}
	pi := terminal.Process{ShellPID: p.shell, ForegroundGroup: p.shell, TTY: "/dev/ttys" + strconv.Itoa(p.shell),
		Foreground: []terminal.Proc{{PID: p.shell, Name: "zsh", Argv: []string{"-zsh"}, Cwd: p.cwd}}}
	if len(p.fg) > 0 {
		pi.ForegroundGroup, pi.Foreground = p.fg[0].PID, slices.Clone(p.fg)
	}
	return pi, nil
}

// Print writes text to the pane's screen, a line at a time, and moves its
// revision.
func (f *Fake) Print(pane, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.mustPane("Print", pane)
	p.lines = append(p.lines, strings.Split(strings.TrimSuffix(text, "\n"), "\n")...)
	if over := len(p.lines) - historyLines; over > 0 {
		p.lines, p.dropped = slices.Clone(p.lines[over:]), p.dropped+over
	}
	p.rev++
}

// SetForeground puts procs in the pane's foreground, the first one leading
// its process group; none makes it an idle shell again.
func (f *Fake) SetForeground(pane string, procs ...terminal.Proc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mustPane("SetForeground", pane).fg = slices.Clone(procs)
}

// SetStatus has the pane's program report itself as program, in state st,
// with no kind.
func (f *Fake) SetStatus(pane, program string, st terminal.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.report(f.mustPane("SetStatus", pane), program, st, "")
}

// SetBlocked has the pane's program report itself blocked, of kind kind
// (permission, question or auth).
func (f *Fake) SetBlocked(pane, program, kind string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.report(f.mustPane("SetBlocked", pane), program, terminal.StatusBlocked, kind)
}

// Typed is what Run ("run:<line>"), Send ("paste:<text>", "key:enter") and
// Keys ("key:<key>") typed into the pane, in order; nil for a pane the fake
// does not have.
func (f *Fake) Typed(pane string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.pane("Typed", pane)
	if err != nil {
		return nil
	}
	return slices.Clone(p.typed)
}

// Fail makes every call of method (a Backend method's name: "Read") fail
// with err, until Fail(method, nil).
func (f *Fake) Fail(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.fails, method)
		return
	}
	f.fails[method] = err
}

// Calls is every call made so far, in order.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// Stop stops the server: every call fails with ErrNoServer until Restart.
func (f *Fake) Stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
}

// Restart starts the server again, with its groups and panes. Without
// Traits.IDsSurviveRestart they get new ids, numbered from 1 again in the
// reverse order, so an old id names another pane or none, and the instance
// changes; without Traits.ProgramsSurviveRestart every pane is a fresh shell
// (a new pid) with no program and no status.
func (f *Fake) Restart() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = false
	if !f.tr.IDsSurviveRestart {
		f.instance++
		f.renumber()
	}
	if !f.tr.ProgramsSurviveRestart {
		for _, p := range f.panes {
			f.pid++
			p.shell, p.fg, p.program, p.status, p.statusAt, p.turn, p.kind = f.pid, nil, "", "", time.Time{}, 0, ""
		}
	}
}

// Lose ends every pane and every group while the server runs on, as the
// loss of herdr-core's holder (a stop of its server, a reboot) finishes
// every terminal of its session: the panes are gone, and their ids name
// none. The instance stays.
func (f *Fake) Lose() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groups, f.panes = nil, nil
}

// renumber gives every group and pane a new id, from 1 in the reverse
// order. f.mu is held.
func (f *Fake) renumber() {
	ids := map[string]string{}
	f.ngroup, f.npane = 0, 0
	for _, g := range slices.Backward(f.groups) {
		f.ngroup++
		ids[g.id], g.id = "g"+strconv.Itoa(f.ngroup), "g"+strconv.Itoa(f.ngroup)
	}
	for _, p := range slices.Backward(f.panes) {
		f.npane++
		p.id, p.group = "p"+strconv.Itoa(f.npane), ids[p.group]
	}
}

// Bind is the fake's endpoint with the Scope and Instance SetBinding gave
// (terminal.Binder), and before any SetBinding the endpoint as NewFake was
// given it. It fails as every call does: with ErrNoServer while the server
// is stopped, and as Fail("Bind", err) says (a refusal of two destinations
// of one name, a destination that is gone).
func (f *Fake) Bind(ctx context.Context) (terminal.Endpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call(ctx, "Bind", ""); err != nil {
		return terminal.Endpoint{}, err
	}
	ep := f.ep
	if f.binding != nil {
		ep.Scope, ep.Instance = f.binding.scope, f.binding.instance
	}
	return ep, nil
}

// SetBinding has Bind answer with the fake's endpoint bound to scope (the
// destination's own id, Rex's full session id) and instance (the server
// state's id, herdr-core's core id). The fake's own Endpoint stays as NewFake
// was given it.
func (f *Fake) SetBinding(scope, instance string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.binding = &fakeBinding{scope: scope, instance: instance}
}
