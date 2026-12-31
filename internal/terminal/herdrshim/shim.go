// Package herdrshim is herdr's client as magnum's agents call it
// (agents.Herdr) and as a slot guard reads it (herdr.View), over any
// terminal.Backend: the bridge that lets the code written against herdr
// run its panes on another backend, unchanged. Each pane method is the one
// backend call of the same meaning (Snapshot is List, and each pane's
// Process where the List does not show its foreground; PaneGet is Get, and
// its Process where the Get does not), in herdr's types; the waits
// herdr makes on its side (WaitIdleShell, PaneWaitOutput) are polls of
// Process and Read; every error comes back in the shape herdr's client
// gives an error of that meaning (errors.go), so herdr.IsCode,
// herdr.NoServer and herdr.IsTimeout answer as on herdr.
//
// A pane runs an agent while its foreground is not its shell and either its
// Names source names it (the registry's rows: the name and kind magnum
// started it under; a row still starting only where its kind runs in a
// foreground the backend showed) or its program, or a process in its
// foreground by its name or its argv0's base name, is one of
// Options.Programs (an agent magnum did not start). The agent's status is
// the pane's, its program's own report.
//
// The agent calls are the driver (driver.go): AgentStart types the kind and
// its quoted args into a proven idle shell and waits for the agent to be
// ready; AgentPrompt sends a prompt only to an agent that reports no dialog
// and is at rest (idle, done or error), or at work where the backend's Send looks
// at the status again before its Enter (Rex), never into a bare shell the
// backend shows (a shell that takes the foreground after the backend's last
// look still gets it: on herdr-core, a program that ends in the few
// milliseconds between its adapter's look and the paste), and acks it by a
// status newer than the send; AgentStopPrompt sends a note an agent must
// read now, at work or not, pressing esc first and waiting for the agent to
// come to rest where the backend types only into a program at rest
// (herdr-core, StopsToTell); AgentRead and AgentSendKeys find
// the agent's pane by its name; AgentRename does nothing (the registry holds
// the name). It imports the contract and herdr's types alone, reads no
// registry, hook or transcript, and logs nothing of its own.
package herdrshim

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// DefaultPoll paces WaitIdleShell and PaneWaitOutput when Options.Poll is
// zero: herdr's client polls its idle shell this often.
const DefaultPoll = 250 * time.Millisecond

// Named is an agent the registry knows: its name, its kind and its pane, and
// whether its row is still starting (the agent not yet seen running).
type Named struct {
	Name, Kind, Pane string
	Starting         bool
}

// Names lists the agents the registry knows. A Named with no name or no pane
// names nothing; the first Named of a pane names it.
type Names func(ctx context.Context) ([]Named, error)

// Clock is the time the shim's waits keep: Now, and Sleep, which waits d or
// until ctx is done (its error then).
type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

// Options are a Shim's settings.
type Options struct {
	// Programs maps the name of a program, as a pane reports it
	// (terminal.Pane.Program) or as a process of its foreground is named
	// (terminal.Proc.Name), to the agent kind it runs: such a pane runs an
	// agent nobody named.
	Programs map[string]string
	// Poll paces WaitIdleShell and PaneWaitOutput; zero is DefaultPoll.
	Poll time.Duration
	// Clock is the waits' time; nil is the wall clock.
	Clock Clock
}

// Shim is a terminal.Backend as herdr's client: agents.Herdr and
// herdr.View. It is safe for concurrent use as its backend is.
type Shim struct {
	b     terminal.Backend
	o     Options
	names Names
	w     *watch // shared with every copy ForNames makes (Restarts)
}

var (
	_ herdr.View  = (*Shim)(nil)
	_ herdr.Saver = (*Shim)(nil)
)

// New is the shim of backend b. It names no agent until ForNames.
func New(b terminal.Backend, o Options) *Shim {
	o.Programs = maps.Clone(o.Programs)
	o.Poll = cmp.Or(o.Poll, DefaultPoll)
	if o.Clock == nil {
		o.Clock = wallClock{}
	}
	return &Shim{b: b, o: o, w: newWatch()}
}

// ForNames is a copy of s whose agents' names come from n (one Manager's
// registry); s itself is unchanged. The copy counts the same restarts
// (Restarts) as s and every other copy of it.
func (s *Shim) ForNames(n Names) *Shim {
	c := *s
	c.names = n
	return &c
}

// HintBackend names the backend (its Endpoint's) whose programs report
// their own status through the pane (OSC 7501 on Rex and herdr-core),
// which the shim gives as each agent's status: a hint, where herdr's is
// decided. The agents' manager counts its hooks against it in shadow
// (agents.ReadShadowAgreement). Over herdr it is "": the status is herdr's.
func (s *Shim) HintBackend() string {
	if b := s.b.Endpoint().BackendName(); b != terminal.BackendHerdr {
		return b
	}
	return ""
}

// The socket methods of herdr's client, as its errors name them.
const (
	mSnapshot     = "session.snapshot"
	mCreate       = "workspace.create"
	mCloseGroup   = "workspace.close"
	mSplit        = "pane.split"
	mRename       = "pane.rename"
	mRun          = "pane.send_input"
	mWaitOutput   = "pane.wait_for_output"
	mRead         = "pane.read"
	mGet          = "pane.get"
	mKeys         = "pane.send_keys"
	mClosePane    = "pane.close"
	mProcess      = "pane.process_info"
	mAgentStart   = "agent.start"
	mAgentPrompt  = "agent.prompt"
	mAgentRead    = "agent.read"
	mAgentSendKey = "agent.send_keys"
)

// WorkspaceCreate opens a group, its root pane a fresh shell (Open). The
// group is its own workspace's one tab: magnum never uses a tab.
func (s *Shim) WorkspaceCreate(ctx context.Context, o herdr.WorkspaceCreateOptions) (herdr.WorkspaceCreated, error) {
	g, root, err := s.b.Open(ctx, terminal.GroupSpec{Label: o.Label, Cwd: o.Cwd, Env: o.Env, Focus: o.Focus})
	if err != nil {
		return herdr.WorkspaceCreated{}, herdrError(onPane(mCreate), err)
	}
	root.Group = cmp.Or(root.Group, g.ID)
	return herdr.WorkspaceCreated{
		Workspace: herdr.Workspace{ID: g.ID, Label: g.Label, PaneCount: 1, TabCount: 1, ActiveTabID: g.ID},
		Tab:       herdr.Tab{ID: g.ID, WorkspaceID: g.ID, Number: 1, PaneCount: 1},
		RootPane:  shellPane(root),
	}, nil
}

// WorkspaceClose closes a group and its panes (CloseGroup): their going is
// no restart (Restarts).
func (s *Shim) WorkspaceClose(ctx context.Context, workspaceID string) error {
	return herdrError(onWorkspace(mCloseGroup), s.closing(workspaceID, func() error { return s.b.CloseGroup(ctx, workspaceID) }))
}

// PaneSplit adds a fresh shell beside paneID (Split): herdr's right is
// Right, its down Below; any other direction is refused before the backend
// is called.
func (s *Shim) PaneSplit(ctx context.Context, paneID string, o herdr.SplitOptions) (herdr.Pane, error) {
	var place terminal.Place
	switch o.Direction {
	case herdr.SplitRight:
		place = terminal.Right
	case herdr.SplitDown:
		place = terminal.Below
	default:
		return herdr.Pane{}, &herdr.Error{Method: mSplit, Code: herdr.CodeInvalidRequest,
			Message: "direction " + strconv.Quote(o.Direction) + ": a pane splits right or down"}
	}
	p, err := s.b.Split(ctx, paneID, terminal.PaneSpec{Place: place, Cwd: o.Cwd, Env: o.Env, Focus: o.Focus})
	if err != nil {
		return herdr.Pane{}, herdrError(onPane(mSplit), err)
	}
	return shellPane(p), nil
}

// PaneRename sets the pane's label (Label); "" clears it.
func (s *Shim) PaneRename(ctx context.Context, paneID, label string) error {
	return herdrError(onPane(mRename), s.b.Label(ctx, paneID, label))
}

// PaneRun types command and Enter (Run).
func (s *Shim) PaneRun(ctx context.Context, paneID, command string) error {
	return herdrError(onPane(mRun), s.b.Run(ctx, paneID, command))
}

// PaneRead reads the pane (Read): the source as herdr names it ("" is its
// default, recent_unwrapped), the format text or ansi. A source or a format
// the contract has no word for (herdr's detection) is refused before the
// backend is called.
func (s *Shim) PaneRead(ctx context.Context, paneID string, o herdr.ReadOptions) (herdr.ReadResult, error) {
	src, format := cmp.Or(o.Source, herdr.SourceRecentUnwrapped), cmp.Or(o.Format, herdr.FormatText)
	spec, err := readSpec(mRead, src, format, o.Lines)
	if err != nil {
		return herdr.ReadResult{}, err
	}
	scr, err := s.b.Read(ctx, paneID, spec)
	if err != nil {
		return herdr.ReadResult{}, herdrError(onPane(mRead), err)
	}
	return readResult(paneID, src, format, scr), nil
}

// readSpec is the contract's read of herdr's source and format; a word it
// has none for is herdr's invalid_request.
func readSpec(method, src, format string, lines int) (terminal.ReadSpec, error) {
	switch src {
	case herdr.SourceVisible, herdr.SourceRecent, herdr.SourceRecentUnwrapped:
	default:
		return terminal.ReadSpec{}, &herdr.Error{Method: method, Code: herdr.CodeInvalidRequest,
			Message: "source " + strconv.Quote(src) + ": the terminal reads visible, recent or recent_unwrapped"}
	}
	if format != herdr.FormatText && format != herdr.FormatANSI {
		return terminal.ReadSpec{}, &herdr.Error{Method: method, Code: herdr.CodeInvalidRequest,
			Message: "format " + strconv.Quote(format) + ": text or ansi"}
	}
	return terminal.ReadSpec{Source: terminal.Source(src), Lines: lines, ANSI: format == herdr.FormatANSI}, nil
}

// readResult is a screen as herdr's pane.read answers it.
func readResult(paneID, src, format string, scr terminal.Screen) herdr.ReadResult {
	return herdr.ReadResult{PaneID: paneID, Source: src, Format: format, Text: scr.Text, Revision: scr.Revision,
		Truncated: scr.Truncated}
}

// PaneSendKeys presses keys (Keys), spelled as magnum spells them to herdr.
func (s *Shim) PaneSendKeys(ctx context.Context, paneID string, keys ...string) error {
	return herdrError(onKeys(mKeys), s.b.Keys(ctx, paneID, toKeys(keys)...))
}

// PaneSendKeysToLeader is PaneSendKeys while process leader leads the
// pane's foreground right before the keys, as the backend shows it: its own
// look where it has one (terminal.LeaderKeyer: herdr-core's adapter, which
// looks on this machine, since the core's sample can name a program that
// has just ended), else a read of the pane's process right before them
// (Process: Rex reads it when asked). Anything else presses nothing and is
// herdr's agent_not_ready; a key outside the vocabulary is invalid_key
// before any call.
func (s *Shim) PaneSendKeysToLeader(ctx context.Context, paneID string, leader int, keys ...string) error {
	ks := toKeys(keys)
	if lk, ok := s.b.(terminal.LeaderKeyer); ok {
		err := lk.KeysToLeader(ctx, paneID, leader, ks...)
		if errors.Is(err, terminal.ErrNotReady) && !errors.Is(err, terminal.ErrUncertain) {
			return agentErr(mKeys, herdr.CodeAgentNotReady, "pane %s took no key: %v", paneID, err)
		}
		return herdrError(onKeys(mKeys), err)
	}
	if err := terminal.CheckKeys(ks...); err != nil {
		return herdrError(onKeys(mKeys), err)
	}
	p, err := s.b.Process(ctx, paneID)
	switch {
	case err != nil:
		return herdrError(onPane(mProcess), err)
	case leader <= 0 || p.ForegroundGroup != leader:
		return agentErr(mKeys, herdr.CodeAgentNotReady, "pane %s took no key: process %d does not lead its foreground (%d does)",
			paneID, leader, p.ForegroundGroup)
	}
	return herdrError(onKeys(mKeys), s.b.Keys(ctx, paneID, ks...))
}

// toKeys is keys, as magnum spells them to herdr, in the contract's type.
func toKeys(keys []string) []terminal.Key {
	ks := make([]terminal.Key, len(keys))
	for i, k := range keys {
		ks[i] = terminal.Key(k)
	}
	return ks
}

// PaneClose closes one pane (ClosePane): its going is no restart
// (Restarts).
func (s *Shim) PaneClose(ctx context.Context, paneID string) error {
	return herdrError(onPane(mClosePane), s.closing(paneID, func() error { return s.b.ClosePane(ctx, paneID) }))
}

// PaneProcessInfo is the pane's shell and foreground (Process); a pid the
// backend does not know is 0, as herdr's null.
func (s *Shim) PaneProcessInfo(ctx context.Context, paneID string) (herdr.ProcessInfo, error) {
	p, err := s.b.Process(ctx, paneID)
	if err != nil {
		return herdr.ProcessInfo{}, herdrError(onPane(mProcess), err)
	}
	return processInfo(paneID, p), nil
}

// processInfo is a pane's process in herdr's terms.
func processInfo(paneID string, p terminal.Process) herdr.ProcessInfo {
	pi := herdr.ProcessInfo{PaneID: paneID, ShellPID: p.ShellPID, ForegroundPGID: p.ForegroundGroup, TTY: p.TTY}
	for _, f := range p.Foreground {
		hp := herdr.Process{PID: f.PID, Name: f.Name, Argv: slices.Clone(f.Argv), Cmdline: strings.Join(f.Argv, " "), Cwd: f.Cwd}
		if len(f.Argv) > 0 {
			hp.Argv0 = f.Argv[0]
		}
		pi.Foreground = append(pi.Foreground, hp)
	}
	return pi
}

// wallClock is the wall clock: Sleep is a timer ctx cuts short.
type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

func (wallClock) Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Saved is what a slot guard reads of the shim while its backend runs no
// server (herdr.Saver): an error, so the guard holds off. The shim keeps no
// saved state, and a backend's programs may outlive their server
// (herdr-core's holder keeps them through a restart of its core) or come
// back with it (Rex's resume rules): no server is never no panes
// (terminal.ErrNoServer).
func (s *Shim) Saved() (herdr.Snapshot, error) {
	return herdr.Snapshot{}, fmt.Errorf("herdrshim: the %s server is not running, and its programs may still run or come back: no saved state says which",
		cmp.Or(s.b.Endpoint().Backend, "terminal"))
}
