// Package terminal is the contract between magnum and the program that runs
// its panes (herdr today; Rex and herdr-core are planned): what any such
// backend must do, in magnum's own types. It holds endpoints, groups and
// panes addressed by opaque ids, a one-call listing, layout, shell input
// and keys, screen reads, process info, the error classes and the key
// vocabulary. It imports the standard library alone; an adapter
// (internal/terminal/herdrterm) implements it, and the contract suite in
// internal/terminal/terminaltest holds every adapter to it.
//
// The rules every backend keeps:
//   - Ids are opaque and good only on the Endpoint that gave them. A label
//     is for display alone: no method takes one as an address, since one
//     backend takes two panes of one label and then finds neither by it.
//   - Run and Keys may block while the backend holds input (a person typing
//     in a viewer); the caller's context bounds them. An error of ErrUncertain
//     says input may have arrived; any other error of theirs proves that
//     nothing was typed.
//   - Input is checked first, before the backend is called. A line, a key or
//     a place that is refused (ErrInvalidInput: CheckLine, CheckKeys,
//     CheckPlace) is ErrInvalidInput also when no server runs, never
//     ErrNoServer.
//   - A Screen's Revision changes whenever its Text does, for the same
//     ReadSpec; it may also change when the Text did not, so a caller that
//     must know compares the texts. A backend that keeps no revision derives
//     one.
//   - A restart keeps a pane's label, and its group's, where it keeps the
//     pane: its id (Traits.IDsSurviveRestart) or its program. Where it keeps
//     neither, nothing of the pane is promised.
//   - Visible is the screen alone, never the history above it.
//   - A Pane's Status is its program's own report: a hint, not the truth.
package terminal

import (
	"cmp"
	"context"
)

// BackendHerdr is herdr's name, the only backend built: Endpoint.Backend,
// and the value of [panes] backend.
const BackendHerdr = "herdr"

// Endpoint is one server of a backend: its name (`herdr --session <name>`
// for herdr) and its socket. It is the registry's kv herdr.panes record as
// every build wrote it, which names no backend: that reads as herdr.
type Endpoint struct {
	Backend string `json:"backend,omitempty"` // "" reads as herdr: kv herdr.panes as every build wrote it
	Name    string `json:"name"`
	Socket  string `json:"socket"`
}

// BackendName is the backend the endpoint is of: Backend, else herdr.
func (e Endpoint) BackendName() string { return cmp.Or(e.Backend, BackendHerdr) }

// Traits are the differences between the backends that the contract does not
// hide.
type Traits struct {
	// Splits: a group lays its panes out side by side. Without it Place is a
	// hint and a group is a label the backend keeps on its panes.
	Splits bool
	// IDsSurviveRestart: a pane and a group keep their ids, and their
	// labels, when the server starts again. Without it the ids may start
	// again from the first, so an old id names another pane or none.
	IDsSurviveRestart bool
	// ProgramsSurviveRestart is a hint: what ran in a pane may still run,
	// with its pid, after the server starts again. How the server stopped
	// decides it (herdr-core's programs outlive a restart of its core, but
	// not its server stop or a reboot), and a backend without it may bring a
	// program back (Rex's resume rules), so a caller never starts or skips a
	// program on its strength: it asks the pane's Process first.
	ProgramsSurviveRestart bool
}

// Reader reads a pane's screen: all a read-only mirror (magnum watch) needs.
type Reader interface {
	// Read returns the pane's text as r says. A pane that is gone is
	// ErrGone.
	Read(ctx context.Context, pane string, r ReadSpec) (Screen, error)
}

// Backend runs magnum's panes. Every method that takes an id fails with
// ErrGone when the pane or group is not there; with no server running every
// method fails with ErrNoServer (and ErrUnavailable), but for the input that
// is refused first (Run, Keys and Split: ErrInvalidInput).
type Backend interface {
	Reader
	// Endpoint is the server this backend talks to; its ids are good only
	// there.
	Endpoint() Endpoint
	// Traits are the backend's differences from the others.
	Traits() Traits
	// List is every group and every pane, in one call. A pane whose group
	// the backend does not list keeps its Group, and no group is made up
	// for it.
	List(ctx context.Context) (View, error)
	// Get is one pane.
	Get(ctx context.Context, pane string) (Pane, error)
	// Open makes a group and its root pane, which runs a fresh shell.
	Open(ctx context.Context, g GroupSpec) (Group, Pane, error)
	// Split adds a pane, a fresh shell, to the anchor's group, placed as p
	// says. A place other than Right or Below is refused (ErrInvalidInput,
	// CheckPlace) before the backend is called.
	Split(ctx context.Context, anchor string, p PaneSpec) (Pane, error)
	// Label sets the pane's label; "" clears it.
	Label(ctx context.Context, pane, label string) error
	// ClosePane closes one pane and ends what runs in it; the other panes of
	// its group stay.
	ClosePane(ctx context.Context, pane string) error
	// CloseGroup closes a group and every pane in it, and no other.
	CloseGroup(ctx context.Context, group string) error
	// Run types line, one printable line (tab and every printable character
	// pass), and then Enter. A line with a line break or any other control
	// byte (^O, ESC, DEL, a C1 control) or text that is not valid UTF-8 is
	// refused (ErrInvalidInput, CheckLine) before any of it is typed. It may
	// fail with ErrBlocked where the backend refuses a program that waits on
	// a dialog. It never reports that a program started.
	Run(ctx context.Context, pane, line string) error
	// Keys presses keys, in order. A key outside the vocabulary (ValidKey)
	// is refused (ErrInvalidInput, CheckKeys) before any is pressed.
	Keys(ctx context.Context, pane string, keys ...Key) error
	// Process is the pane's shell and what runs in its foreground.
	Process(ctx context.Context, pane string) (Process, error)
}

// GroupSpec is what Open makes: a group labeled Label whose root shell starts
// in Cwd with Env. Focus brings it to the front.
type GroupSpec struct {
	Label string
	Cwd   string
	Env   map[string]string
	Focus bool
}

// PaneSpec is what Split makes: a shell in Cwd with Env, placed as Place says
// beside its anchor. Focus brings it to the front.
type PaneSpec struct {
	Place Place
	Cwd   string
	Env   map[string]string
	Focus bool
}

// Place is where Split puts a new pane: Right (the zero value too) or Below.
// Any other place is refused (ErrInvalidInput, CheckPlace) before the
// backend is called. Without Traits.Splits it is a hint.
type Place string

// The places of Split.
const (
	Right Place = "right"
	Below Place = "below"
)

// View is List's answer: every group and every pane.
type View struct {
	Groups []Group
	Panes  []Pane
}

// Group is a set of panes the backend shows together: a herdr workspace. Its
// label is for display alone; two groups may share one.
type Group struct {
	ID    string
	Label string
}

// Pane is one terminal and what runs in it. Group is the id of its group.
// Program, Status and Kind are what the program reports of itself, a hint:
// Program its name ("" when none reports), Status its state, and Kind why
// it is blocked (permission, question or auth), "" unless Status is
// StatusBlocked and the backend reports a kind.
type Pane struct {
	ID            string
	Group         string
	Label         string
	Cwd           string
	ForegroundCwd string
	Title         string
	Program       string
	Status        Status
	Kind          string
}

// Status is the state a pane's program reports of itself: "" when it
// reports none.
type Status string

// The statuses a program reports.
const (
	StatusIdle    Status = "idle"
	StatusWorking Status = "working"
	StatusBlocked Status = "blocked"
	StatusDone    Status = "done"
	StatusError   Status = "error"
	StatusUnknown Status = "unknown"
)

// Source is the part of a pane Read returns: the screen alone (Visible), or
// its last lines with the history above it (Recent, as the screen wraps
// them; RecentUnwrapped, the lines as the program wrote them). "" reads as
// RecentUnwrapped.
type Source string

// The sources of Read.
const (
	Visible         Source = "visible"
	Recent          Source = "recent"
	RecentUnwrapped Source = "recent_unwrapped"
)

// ReadSpec is what Read returns: Source; for Recent and RecentUnwrapped its
// last Lines lines (0: the backend's default), while Visible is the whole
// screen and a caller passes it no Lines (magnum's visible reads pass none);
// with the terminal's color escapes when ANSI is set.
type ReadSpec struct {
	Source Source
	Lines  int
	ANSI   bool
}

// Screen is Read's answer. Revision changes whenever Text does (for the same
// ReadSpec), and may change when it did not; Truncated says the backend kept
// fewer lines than the read asked for.
type Screen struct {
	Text      string
	Revision  uint64
	Truncated bool
}

// Process is a pane's shell and its foreground process group. A pid the
// backend does not know is 0.
type Process struct {
	ShellPID        int
	ForegroundGroup int
	TTY             string
	Foreground      []Proc
}

// Proc is one process in a pane's foreground.
type Proc struct {
	PID  int
	Name string
	Argv []string
	Cwd  string
}

// IdleShell reports whether nothing but the pane's shell is in its
// foreground, so a program may be started in it. A pid the backend does not
// know is never an idle shell.
func IdleShell(p Process) bool {
	return p.ShellPID > 0 && p.ForegroundGroup == p.ShellPID
}
