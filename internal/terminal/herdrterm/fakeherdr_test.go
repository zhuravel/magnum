package herdrterm_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrterm"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// fakeRows is the height of a fake herdr pane's screen.
const fakeRows = 30

// fakeHerdr is an in-memory herdr server, as the adapter calls it: its
// workspaces (w<n>, each with one tab) and panes (w<n>:p<m>), their screens
// (a visible read shows the last fakeRows lines), what was typed into them,
// and a log of every herdr call with its arguments. A restart numbers the
// workspaces and panes from 1 again, as herdr does, and ends their
// programs; while stopped, every call fails as a dial of a missing socket
// does.
type fakeHerdr struct {
	mu         sync.Mutex
	stopped    bool
	nws, npane int
	pid        int
	workspaces []*fhWorkspace
	panes      []*fhPane
	log        []string
}

type fhWorkspace struct{ id, label string }

type fhPane struct {
	id, ws, label, cwd string
	agent              string
	status             herdr.Status
	lines              []string
	rev                uint64
	shell              int
	fg                 []herdr.Process
	typed              []string
}

var _ herdrterm.Client = (*fakeHerdr)(nil)

func newFakeHerdr() *fakeHerdr { return &fakeHerdr{pid: 2000} }

// harness is the fake behind the adapter, as the contract suite drives it.
func (f *fakeHerdr) harness() terminaltest.Harness {
	return terminaltest.Harness{
		Backend: herdrterm.New(f, herdr.Session{Name: "reviews", Socket: "/tmp/talkable-herdr.sock"}),
		Rows:    fakeRows,
		Print:   f.print, SetForeground: f.setForeground, Typed: f.typedInto, Stop: f.stop, Restart: f.restart,
		Block:  func(pane string) { f.report(pane, terminal.StatusBlocked) },
		Report: f.report,
		End:    f.end,
		NoSend: true,
	}
}

// report has the pane's agent report itself as claude in state st, as
// herdr's agent detection would.
func (f *fakeHerdr) report(pane string, st terminal.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.mustPane(pane)
	p.agent, p.status = "claude", herdr.Status(st)
}

// end has the pane's shell exit: herdr closes such a pane, and the
// workspace with its last.
func (f *fakeHerdr) end(pane string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remove(f.mustPane(pane))
}

// record logs a call and fails it while the server is stopped. f.mu is held.
func (f *fakeHerdr) record(method string, args ...any) error {
	line := method
	for _, a := range args {
		line += " " + fmt.Sprint(a)
	}
	f.log = append(f.log, line)
	if f.stopped {
		return fmt.Errorf("herdr %s: %w: dial unix /tmp/talkable-herdr.sock: %w", method, herdr.ErrUnavailable, syscall.ENOENT)
	}
	return nil
}

func (f *fakeHerdr) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.log)
}

func (f *fakeHerdr) clearLog() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = nil
}

func notFound(method, code, id string) error {
	return &herdr.Error{Method: method, Code: code, Message: id + " not found"}
}

func (f *fakeHerdr) pane(method, id string) (*fhPane, error) {
	for _, p := range f.panes {
		if p.id == id {
			return p, nil
		}
	}
	return nil, notFound(method, herdr.CodePaneNotFound, id)
}

func (f *fakeHerdr) mustPane(id string) *fhPane {
	p, err := f.pane("test", id)
	if err != nil {
		panic(err)
	}
	return p
}

func (f *fakeHerdr) newPane(ws, cwd string) *fhPane {
	f.npane++
	f.pid++
	p := &fhPane{id: ws + ":p" + strconv.Itoa(f.npane), ws: ws, cwd: cwd, shell: f.pid}
	f.panes = append(f.panes, p)
	return p
}

func (p *fhPane) herdr() herdr.Pane {
	return herdr.Pane{ID: p.id, WorkspaceID: p.ws, TabID: p.ws + ":t1", Label: p.label, Agent: p.agent, AgentStatus: p.status,
		Cwd: p.cwd, ForegroundCwd: p.cwd, TerminalTitle: "\x1b]0;" + p.agent, TerminalTitleStripped: p.agent, Revision: p.rev}
}

func (f *fakeHerdr) Snapshot(context.Context) (herdr.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("Snapshot"); err != nil {
		return herdr.Snapshot{}, err
	}
	s := herdr.Snapshot{Version: "0.9.9", Protocol: herdr.Protocol}
	for i, w := range f.workspaces {
		s.Workspaces = append(s.Workspaces, herdr.Workspace{ID: w.id, Number: i + 1, Label: w.label, TabCount: 1})
		s.Tabs = append(s.Tabs, herdr.Tab{ID: w.id + ":t1", WorkspaceID: w.id, Number: 1})
	}
	for _, p := range f.panes {
		s.Panes = append(s.Panes, p.herdr())
		if p.agent != "" {
			s.Agents = append(s.Agents, herdr.AgentInfo{PaneID: p.id, WorkspaceID: p.ws, Agent: p.agent, AgentStatus: p.status})
		}
	}
	return s, nil
}

func (f *fakeHerdr) WorkspaceCreate(_ context.Context, o herdr.WorkspaceCreateOptions) (herdr.WorkspaceCreated, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("WorkspaceCreate", o); err != nil {
		return herdr.WorkspaceCreated{}, err
	}
	f.nws++
	w := &fhWorkspace{id: "w" + strconv.Itoa(f.nws), label: o.Label}
	f.workspaces = append(f.workspaces, w)
	root := f.newPane(w.id, o.Cwd)
	return herdr.WorkspaceCreated{Workspace: herdr.Workspace{ID: w.id, Label: w.label, TabCount: 1},
		Tab: herdr.Tab{ID: w.id + ":t1", WorkspaceID: w.id}, RootPane: root.herdr()}, nil
}

func (f *fakeHerdr) WorkspaceClose(_ context.Context, workspaceID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("WorkspaceClose", workspaceID); err != nil {
		return err
	}
	if !slices.ContainsFunc(f.workspaces, func(w *fhWorkspace) bool { return w.id == workspaceID }) {
		return notFound("workspace.close", herdr.CodeWorkspaceNotFound, workspaceID)
	}
	f.workspaces = slices.DeleteFunc(f.workspaces, func(w *fhWorkspace) bool { return w.id == workspaceID })
	f.panes = slices.DeleteFunc(f.panes, func(p *fhPane) bool { return p.ws == workspaceID })
	return nil
}

func (f *fakeHerdr) PaneSplit(_ context.Context, paneID string, o herdr.SplitOptions) (herdr.Pane, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("PaneSplit", paneID, o); err != nil {
		return herdr.Pane{}, err
	}
	a, err := f.pane("pane.split", paneID)
	if err != nil {
		return herdr.Pane{}, err
	}
	if o.Direction != herdr.SplitRight && o.Direction != herdr.SplitDown {
		return herdr.Pane{}, &herdr.Error{Method: "pane.split", Code: herdr.CodeInvalidRequest, Message: "direction"}
	}
	return f.newPane(a.ws, o.Cwd).herdr(), nil
}

func (f *fakeHerdr) PaneRename(_ context.Context, paneID, label string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("PaneRename", paneID, label); err != nil {
		return err
	}
	p, err := f.pane("pane.rename", paneID)
	if err != nil {
		return err
	}
	p.label = label
	return nil
}

func (f *fakeHerdr) PaneRun(_ context.Context, paneID, command string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("PaneRun", paneID, command); err != nil {
		return err
	}
	p, err := f.pane("pane.send_input", paneID)
	if err != nil {
		return err
	}
	p.typed = append(p.typed, "run:"+command)
	return nil
}

func (f *fakeHerdr) PaneRead(_ context.Context, paneID string, o herdr.ReadOptions) (herdr.ReadResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("PaneRead", paneID, o); err != nil {
		return herdr.ReadResult{}, err
	}
	p, err := f.pane("pane.read", paneID)
	if err != nil {
		return herdr.ReadResult{}, err
	}
	n := len(p.lines)
	switch {
	case o.Source == herdr.SourceVisible:
		n = min(n, fakeRows)
	case o.Lines > 0:
		n = min(n, o.Lines)
	}
	return herdr.ReadResult{PaneID: p.id, WorkspaceID: p.ws, Source: o.Source, Format: o.Format,
		Text: strings.Join(p.lines[len(p.lines)-n:], "\n"), Revision: p.rev}, nil
}

func (f *fakeHerdr) PaneGet(_ context.Context, paneID string) (herdr.Pane, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("PaneGet", paneID); err != nil {
		return herdr.Pane{}, err
	}
	p, err := f.pane("pane.get", paneID)
	if err != nil {
		return herdr.Pane{}, err
	}
	return p.herdr(), nil
}

func (f *fakeHerdr) PaneSendKeys(_ context.Context, paneID string, keys ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("PaneSendKeys", paneID, keys); err != nil {
		return err
	}
	p, err := f.pane("pane.send_keys", paneID)
	if err != nil {
		return err
	}
	for _, k := range keys {
		p.typed = append(p.typed, "key:"+k)
	}
	return nil
}

func (f *fakeHerdr) PaneClose(_ context.Context, paneID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("PaneClose", paneID); err != nil {
		return err
	}
	p, err := f.pane("pane.close", paneID)
	if err != nil {
		return err
	}
	f.remove(p)
	return nil
}

// remove takes p out, and its workspace with it when p was its last pane.
// f.mu is held.
func (f *fakeHerdr) remove(p *fhPane) {
	f.panes = slices.DeleteFunc(f.panes, func(q *fhPane) bool { return q == p })
	if !slices.ContainsFunc(f.panes, func(q *fhPane) bool { return q.ws == p.ws }) {
		f.workspaces = slices.DeleteFunc(f.workspaces, func(w *fhWorkspace) bool { return w.id == p.ws })
	}
}

func (f *fakeHerdr) PaneProcessInfo(_ context.Context, paneID string) (herdr.ProcessInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("PaneProcessInfo", paneID); err != nil {
		return herdr.ProcessInfo{}, err
	}
	p, err := f.pane("pane.process_info", paneID)
	if err != nil {
		return herdr.ProcessInfo{}, err
	}
	pi := herdr.ProcessInfo{PaneID: p.id, ShellPID: p.shell, ForegroundPGID: p.shell, TTY: "/dev/ttys" + strconv.Itoa(p.shell),
		Foreground: []herdr.Process{{PID: p.shell, Name: "zsh", Argv: []string{"-zsh"}, Cwd: p.cwd}}}
	if len(p.fg) > 0 {
		pi.ForegroundPGID, pi.Foreground = p.fg[0].PID, slices.Clone(p.fg)
	}
	return pi, nil
}

func (f *fakeHerdr) print(pane, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.mustPane(pane)
	p.lines = append(p.lines, strings.Split(strings.TrimSuffix(text, "\n"), "\n")...)
	p.rev++
}

func (f *fakeHerdr) setForeground(pane string, procs ...terminal.Proc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.mustPane(pane)
	p.fg = nil
	for _, q := range procs {
		p.fg = append(p.fg, herdr.Process{PID: q.PID, Name: q.Name, Argv: q.Argv, Argv0: q.Name, Cmdline: strings.Join(q.Argv, " "), Cwd: q.Cwd})
	}
}

func (f *fakeHerdr) typedInto(pane string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.mustPane(pane).typed)
}

func (f *fakeHerdr) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
}

// restart starts the server again: its workspaces and panes come back
// numbered from 1, in their order, each a fresh shell.
func (f *fakeHerdr) restart() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = false
	f.nws, f.npane = 0, 0
	ids := map[string]string{}
	for _, w := range f.workspaces {
		f.nws++
		ids[w.id], w.id = "w"+strconv.Itoa(f.nws), "w"+strconv.Itoa(f.nws)
	}
	for _, p := range f.panes {
		f.npane++
		f.pid++
		p.ws = ids[p.ws]
		p.id, p.shell, p.fg, p.agent, p.status = p.ws+":p"+strconv.Itoa(f.npane), f.pid, nil, "", ""
	}
}
