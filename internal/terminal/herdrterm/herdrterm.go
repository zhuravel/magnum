// Package herdrterm is the terminal contract on herdr, by delegation: each
// method makes the one *herdr.Client call magnum makes today for it, with
// the same arguments, and keeps herdr's own error in the chain under the
// contract's class (errors.go). It logs nothing of its own: the client logs
// its calls, the environment's values redacted.
package herdrterm

import (
	"cmp"
	"context"
	"fmt"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// Client is the part of *herdr.Client the adapter calls: 11 of the 18
// methods of agents.Herdr, with their signatures.
type Client interface {
	Snapshot(ctx context.Context) (herdr.Snapshot, error)
	WorkspaceCreate(ctx context.Context, o herdr.WorkspaceCreateOptions) (herdr.WorkspaceCreated, error)
	WorkspaceClose(ctx context.Context, workspaceID string) error
	PaneSplit(ctx context.Context, paneID string, o herdr.SplitOptions) (herdr.Pane, error)
	PaneRename(ctx context.Context, paneID, label string) error
	PaneRun(ctx context.Context, paneID, command string) error
	PaneRead(ctx context.Context, paneID string, o herdr.ReadOptions) (herdr.ReadResult, error)
	PaneGet(ctx context.Context, paneID string) (herdr.Pane, error)
	PaneSendKeys(ctx context.Context, paneID string, keys ...string) error
	PaneClose(ctx context.Context, paneID string) error
	PaneProcessInfo(ctx context.Context, paneID string) (herdr.ProcessInfo, error)
}

var _ Client = (*herdr.Client)(nil)

// Backend is a herdr session as a terminal.Backend: its workspaces are the
// groups, their panes the panes (tabs and herdr's agents are not part of
// the contract).
type Backend struct {
	c  Client
	ep terminal.Endpoint
}

var _ terminal.Backend = (*Backend)(nil)

// New is the backend of session s, which c is a client of.
func New(c Client, s herdr.Session) *Backend {
	return &Backend{c: c, ep: terminal.Endpoint{Backend: terminal.BackendHerdr, Name: s.Name, Socket: s.Socket}}
}

// Endpoint is the herdr session.
func (b *Backend) Endpoint() terminal.Endpoint { return b.ep }

// Traits are herdr's: it splits; a server that starts again restores the
// workspaces under ids numbered from w1, and their programs ended with it.
// Its snapshot says no time of a status and counts no turns.
func (b *Backend) Traits() terminal.Traits { return terminal.Traits{Splits: true} }

// List is session.snapshot: the workspaces as groups and every pane, a pane
// of a workspace the snapshot does not list with its workspace's id. It
// reads no foreground (Process does) and names no instance: herdr's ids are
// w<n> and w<n>:p<m> again after every restart.
func (b *Backend) List(ctx context.Context) (terminal.View, error) {
	s, err := b.c.Snapshot(ctx)
	if err != nil {
		return terminal.View{}, classify(err)
	}
	var v terminal.View
	for _, w := range s.Workspaces {
		v.Groups = append(v.Groups, terminal.Group{ID: w.ID, Label: w.Label})
	}
	for _, p := range s.Panes {
		v.Panes = append(v.Panes, pane(p))
	}
	return v, nil
}

// Get is pane.get.
func (b *Backend) Get(ctx context.Context, id string) (terminal.Pane, error) {
	p, err := b.c.PaneGet(ctx, id)
	if err != nil {
		return terminal.Pane{}, classify(err)
	}
	return pane(p), nil
}

// Open is workspace.create.
func (b *Backend) Open(ctx context.Context, g terminal.GroupSpec) (terminal.Group, terminal.Pane, error) {
	w, err := b.c.WorkspaceCreate(ctx, herdr.WorkspaceCreateOptions{Cwd: g.Cwd, Label: g.Label, Env: g.Env, Focus: g.Focus})
	if err != nil {
		return terminal.Group{}, terminal.Pane{}, classify(err)
	}
	root := pane(w.RootPane)
	root.Group = cmp.Or(root.Group, w.Workspace.ID)
	return terminal.Group{ID: w.Workspace.ID, Label: w.Workspace.Label}, root, nil
}

// Split is pane.split: Right is herdr's "right", Below its "down", and any
// other place is refused (terminal.CheckPlace) before herdr is called.
func (b *Backend) Split(ctx context.Context, anchor string, s terminal.PaneSpec) (terminal.Pane, error) {
	dir, err := direction(s.Place)
	if err != nil {
		return terminal.Pane{}, err
	}
	p, err := b.c.PaneSplit(ctx, anchor, herdr.SplitOptions{Direction: dir, Cwd: s.Cwd, Env: s.Env, Focus: s.Focus})
	if err != nil {
		return terminal.Pane{}, classify(err)
	}
	return pane(p), nil
}

// Label is pane.rename.
func (b *Backend) Label(ctx context.Context, id, label string) error {
	return classify(b.c.PaneRename(ctx, id, label))
}

// ClosePane is pane.close.
func (b *Backend) ClosePane(ctx context.Context, id string) error {
	return classify(b.c.PaneClose(ctx, id))
}

// CloseGroup is workspace.close.
func (b *Backend) CloseGroup(ctx context.Context, group string) error {
	return classify(b.c.WorkspaceClose(ctx, group))
}

// Run is pane.send_input of line and Enter, in one call, once line is one
// printable line (terminal.CheckLine).
func (b *Backend) Run(ctx context.Context, id, line string) error {
	if err := terminal.CheckLine(line); err != nil {
		return err
	}
	return input(b.c.PaneRun(ctx, id, line))
}

// Send is not herdr's: magnum prompts a herdr agent with herdr's own
// agent.prompt, which this adapter does not wrap. A text Send may paste
// (terminal.CheckText) is ErrUnsupported, with no herdr call, so nothing was
// typed; any other is ErrInvalidInput, as on every backend.
func (b *Backend) Send(_ context.Context, _, text string) error {
	if err := terminal.CheckText(text); err != nil {
		return err
	}
	return fmt.Errorf("herdrterm Send: %w: magnum prompts a herdr agent with agent.prompt", terminal.ErrUnsupported)
}

// Keys is pane.send_keys of keys, as magnum spells them (herdr's spelling
// too), once each is in the vocabulary.
func (b *Backend) Keys(ctx context.Context, id string, keys ...terminal.Key) error {
	if err := terminal.CheckKeys(keys...); err != nil {
		return err
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = string(k)
	}
	return input(b.c.PaneSendKeys(ctx, id, names...))
}

// Read is pane.read: the source as herdr names it ("" is herdr's default,
// recent_unwrapped), the format ansi or text.
func (b *Backend) Read(ctx context.Context, id string, r terminal.ReadSpec) (terminal.Screen, error) {
	format := herdr.FormatText
	if r.ANSI {
		format = herdr.FormatANSI
	}
	res, err := b.c.PaneRead(ctx, id, herdr.ReadOptions{Source: string(r.Source), Lines: r.Lines, Format: format})
	if err != nil {
		return terminal.Screen{}, classify(err)
	}
	return terminal.Screen{Text: res.Text, Revision: res.Revision, Truncated: res.Truncated}, nil
}

// Process is pane.process_info: herdr's null pids come as 0.
func (b *Backend) Process(ctx context.Context, id string) (terminal.Process, error) {
	pi, err := b.c.PaneProcessInfo(ctx, id)
	if err != nil {
		return terminal.Process{}, classify(err)
	}
	p := terminal.Process{ShellPID: pi.ShellPID, ForegroundGroup: pi.ForegroundPGID, TTY: pi.TTY}
	for _, q := range pi.Foreground {
		p.Foreground = append(p.Foreground, terminal.Proc{PID: q.PID, Name: q.Name, Argv: q.Argv, Cwd: q.Cwd})
	}
	return p, nil
}

// pane is herdr's pane in the contract's terms: its workspace is its group,
// its agent and the agent's status what its program reports, its title
// herdr's stripped of escapes. herdr reports no blocked program's kind.
func pane(p herdr.Pane) terminal.Pane {
	return terminal.Pane{ID: p.ID, Group: p.WorkspaceID, Label: p.Label, Cwd: p.Cwd, ForegroundCwd: p.ForegroundCwd,
		Title: p.TerminalTitleStripped, Program: p.Agent, Status: terminal.Status(p.AgentStatus)}
}

// direction is herdr's split direction of a place.
func direction(p terminal.Place) (string, error) {
	if err := terminal.CheckPlace(p); err != nil {
		return "", err
	}
	if p == terminal.Below {
		return herdr.SplitDown, nil
	}
	return herdr.SplitRight, nil
}
