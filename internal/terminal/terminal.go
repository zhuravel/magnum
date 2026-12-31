// Package terminal is the contract between magnum and the program that runs
// its panes (herdr, Rex or herdr-core, as [panes] selects): what any such
// backend must do, in magnum's own types. It holds endpoints, groups and
// panes addressed by opaque ids, a one-call listing, layout, shell input,
// pasted text and keys, screen reads, process info, the error classes and
// the key vocabulary. It imports the standard library alone; an adapter
// (internal/terminal/herdrterm, rexterm, hcterm) implements it, and the
// contract suite in internal/terminal/terminaltest holds every adapter to
// it.
//
// The rules every backend keeps:
//   - Ids are opaque and good only on the Endpoint that gave them, and only
//     while List's View.Instance is the one they came with. A label is for
//     display alone: no method takes one as an address, since one backend
//     takes two panes of one label and then finds neither by it. A backend
//     that finds its destination by a name (a Rex session's label) binds
//     it to the backend's own id first (Binder), and a backend of the bound
//     endpoint names it by that id alone.
//   - Run, Send and Keys may block while the backend holds input (a person
//     typing in a viewer); the caller's context bounds them. An error of
//     ErrUncertain says input may have arrived; any other error of theirs
//     proves that nothing was typed.
//   - Input is checked first, before the backend is called. A line, a text,
//     a key or a place that is refused (ErrInvalidInput: CheckLine,
//     CheckText, CheckKeys, CheckPlace) is ErrInvalidInput also when no
//     server runs, never ErrNoServer.
//   - A pane whose root program ended (its shell exited) is gone: every call
//     that names it is ErrGone and List leaves it out, though the backend may
//     still keep its screen (herdr-core's finished terminals). The contract
//     has no pane whose program ended.
//   - A Screen's Revision changes whenever its Text does, for the same
//     ReadSpec; it may also change when the Text did not, so a caller that
//     must know compares the texts. A backend that keeps no revision derives
//     one.
//   - A restart keeps a pane's label, and its group's, where it keeps the
//     pane: its id (Traits.IDsSurviveRestart) or its program. Where it keeps
//     neither, nothing of the pane is promised.
//   - Visible is the screen alone, never the history above it, and a recent
//     read of Lines lines is at most that many lines, from the end.
//   - A Pane's Status is its program's own report: a hint, not the truth.
//     Its StatusAt and Turn tell a newer report from an older one, by the
//     server's own clock and count: a caller compares them with another
//     reading of the same pane, never with magnum's clock.
package terminal

import (
	"cmp"
	"context"
	"path/filepath"
	"strings"
	"time"
)

// The backends' names: Endpoint.Backend, and the values of [panes] backend
// and factory: herdr by default, Rex (rexterm) and herdr-core (hcterm)
// when [panes] selects them; app.OpenPanes opens a daemon's panes on any.
const (
	BackendHerdr     = "herdr"
	BackendRex       = "rex"
	BackendHerdrCore = "herdr-core"
)

// Endpoint is where magnum's panes are, their binding: the backend, the
// name of the destination on its server (`herdr --session <name>` for
// herdr, a Rex session's label, a herdr-core space) and the server's
// socket, and, once bound, the backend's own id of that destination (Scope:
// Rex's full session id, since a label is never an address) and of the
// server's state (Instance: herdr-core's core id, which a wiped state gets
// anew). It is the registry's kv herdr.panes record (Recorded): as every
// build before the backends wrote it, it names no backend and reads as
// herdr's.
type Endpoint struct {
	Backend  string `json:"backend,omitempty"` // "" reads as herdr: kv herdr.panes as every build wrote it
	Name     string `json:"name"`
	Socket   string `json:"socket"`
	Scope    string `json:"scope,omitempty"`    // the destination's own id once bound: "" before, and on herdr
	Instance string `json:"instance,omitempty"` // the server state's id once bound: "" before, and on herdr and Rex
}

// BackendName is the backend the endpoint is of: Backend, else herdr.
func (e Endpoint) BackendName() string { return cmp.Or(e.Backend, BackendHerdr) }

// Same reports whether e and o are one destination of magnum's panes, whose
// ids are good on both: the binding comparison. A herdr server is its
// socket (each session has its own), so two herdr endpoints are one where
// their sockets are one path, whatever their names, as every comparison of
// herdr sessions was. Rex's sessions and herdr-core's spaces share their
// server's socket, so there the name must match too, and the Scope and the
// Instance where both endpoints have one (an endpoint the config names has
// neither until it is bound). Endpoints of two backends are never one.
func (e Endpoint) Same(o Endpoint) bool {
	if e.BackendName() != o.BackendName() || filepath.Clean(e.Socket) != filepath.Clean(o.Socket) {
		return false
	}
	if e.BackendName() == BackendHerdr {
		return true
	}
	known := func(a, b string) bool { return a == "" || b == "" || a == b }
	return e.Name == o.Name && known(e.Scope, o.Scope) && known(e.Instance, o.Instance)
}

// SameServer reports whether e and o are on one server: one backend and
// one socket, whatever their destinations on it (two Rex sessions, two
// herdr-core spaces). A restart of that server ends both's programs.
func (e Endpoint) SameServer(o Endpoint) bool {
	return e.BackendName() == o.BackendName() && filepath.Clean(e.Socket) == filepath.Clean(o.Socket)
}

// Recorded is e as the registry's kv herdr.panes records it: a herdr
// endpoint names no backend, so its record stays the one every build wrote
// and every build reads; any other names its own.
func (e Endpoint) Recorded() Endpoint {
	if e.BackendName() == BackendHerdr {
		e.Backend = ""
	}
	return e
}

// Where names e in words: "herdr session reviews", "Rex session reviews",
// "herdr-core space reviews".
func (e Endpoint) Where() string {
	switch e.BackendName() {
	case BackendRex:
		return "Rex session " + e.Name
	case BackendHerdrCore:
		return "herdr-core space " + e.Name
	}
	return e.BackendName() + " session " + e.Name
}

// WhereBound is Where with the ids of its server's that e is bound to, when
// it has them: "Rex session reviews (id session:…)", "herdr-core space
// reviews (core 7f3a…)"; Where alone before the bind, and on herdr.
func (e Endpoint) WhereBound() string {
	var ids []string
	if e.Scope != "" {
		ids = append(ids, "id "+e.Scope)
	}
	if e.Instance != "" {
		ids = append(ids, "core "+e.Instance)
	}
	if len(ids) == 0 {
		return e.Where()
	}
	return e.Where() + " (" + strings.Join(ids, ", ") + ")"
}

// Between names a move of magnum's panes from from to to in words: herdr's
// own between two herdr sessions ("herdr session default to reviews"), as
// every build said, both places otherwise ("herdr session default to
// Rex session reviews"), and a place bound again (its bound session gone,
// its core's state a new one) with the ids it was bound to ("Rex session
// reviews (id session:...) to Rex session reviews, bound again").
func Between(from, to Endpoint) string {
	switch {
	case from.BackendName() == BackendHerdr && to.BackendName() == BackendHerdr:
		return from.Where() + " to " + to.Name
	case from.Where() == to.Where():
		return from.WhereBound() + " to " + to.Where() + ", bound again"
	}
	return from.Where() + " to " + to.Where()
}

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
	// StatusTimes: a pane's StatusAt says when its program last reported a
	// status that changed it, by the server's clock: a report that changes
	// the status always moves StatusAt forward, and one that repeats it may
	// too (Rex's moves on every report, herdr-core's only on a change).
	// Without it StatusAt is zero.
	StatusTimes bool
	// Turns: a pane's Turn counts the times its program's status left
	// working. Without it Turn is 0.
	Turns bool
	// SendsOnlyAtRest: Send types only into a program that reports itself
	// at rest, idle, done or error (a turn it ended), and refuses any other status,
	// or none, with nothing typed: blocked with ErrBlocked, as on every
	// backend, and any other with ErrNotReady. herdr-core's: its
	// terminal.send presses Enter about 200 ms after the paste without a
	// second look at the status, so its adapter asks it to type only into a
	// program whose status is still the idle it just read (if), which opens
	// no dialog in between, and into one that reports done or error (which
	// hc's if does not take) only while a second read still shows the same
	// turn's end (see hcterm's Send for what is left). Without it Send types into
	// a program of any status but blocked.
	SendsOnlyAtRest bool
}

// Reader reads a pane's screen: all a read-only mirror (magnum watch) needs.
type Reader interface {
	// Read returns the pane's text as r says. A pane that is gone is
	// ErrGone.
	Read(ctx context.Context, pane string, r ReadSpec) (Screen, error)
}

// Backend runs magnum's panes. Every method that takes an id fails with
// ErrGone when the pane or group is not there (closed, or its root program
// ended); with no server running every method fails with ErrNoServer (and
// ErrUnavailable), but for the input that is refused first (Run, Send, Keys
// and Split: ErrInvalidInput).
type Backend interface {
	Reader
	// Endpoint is the server this backend talks to; its ids are good only
	// there.
	Endpoint() Endpoint
	// Traits are the backend's differences from the others.
	Traits() Traits
	// List is every group and every pane, in one call, each pane with its
	// foreground where the backend reads it (Pane.Foreground). A pane whose
	// group the backend does not list keeps its Group, and no group is made
	// up for it. A pane whose root program ended is left out.
	List(ctx context.Context) (View, error)
	// Get is one pane, as List shows it.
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
	// Run types line, one line with no control character (tab passes), and
	// then Enter. A line with a line break or any other control byte (^O,
	// ESC, DEL, a C1 control) or text that is not valid UTF-8 is refused
	// (ErrInvalidInput, CheckLine) before any of it is typed. It may fail
	// with ErrBlocked where the backend refuses a program that waits on a
	// dialog. It never reports that a program started.
	Run(ctx context.Context, pane, line string) error
	// Send pastes text, which may hold line breaks (\n), as one paste
	// (bracketed where the program asked for it, so no line of it runs
	// alone; a program that did not ask reads each line as typed, its line
	// break as Enter), and then presses Enter once: a prompt to an agent. A
	// text that is empty, or has a control byte other than \n and tab (\r
	// too), or is not valid UTF-8, is refused (ErrInvalidInput, CheckText)
	// before any of it is typed. Where the program reports itself blocked on a
	// dialog (its Status), Send types nothing and fails with ErrBlocked: an
	// Enter in Claude Code's permission dialog approves it, and magnum never
	// approves an agent. A backend checks the status in the same step as it
	// types and, where it can, again before the Enter (herdr-core cannot:
	// its terminal.send presses Enter about 200 ms after the paste without a
	// second look, so there Send types only into a program that reports
	// itself at rest, idle, done or error, Traits.SendsOnlyAtRest, which opens no
	// dialog in between; see hcterm's Send). Where the pane's shell alone
	// runs (the program ended: the shell would run each line as a command),
	// Send types nothing and fails with ErrNotReady; a backend checks that
	// in the same step as it types too, or right before (herdr-core samples
	// the foreground only every half second, so its adapter looks at the
	// program the core names on this machine right before the paste, and
	// refuses one that ended, and any terminal of another machine). Each
	// check holds where the backend sees what it checks: a dialog the
	// program does not report gets the text, and so does a shell that
	// takes the foreground between herdr-core's look and its paste (a
	// program that ends within those few milliseconds). An error of
	// ErrUncertain says the
	// paste may have arrived and the Enter may or may not have; any other
	// error proves that nothing was typed. A backend without it (herdr,
	// which keeps its own agent.prompt) fails with ErrUnsupported, after the
	// text's check.
	Send(ctx context.Context, pane, text string) error
	// Keys presses keys, in order. A key outside the vocabulary (ValidKey)
	// is refused (ErrInvalidInput, CheckKeys) before any is pressed.
	Keys(ctx context.Context, pane string, keys ...Key) error
	// Process is the pane's shell and what runs in its foreground, as much
	// as the backend knows of it (see Process).
	Process(ctx context.Context, pane string) (Process, error)
}

// Binder is a Backend that binds its endpoint to the backend's own ids of
// it (optional): Bind returns the Endpoint as the server has it now, its
// Backend, Name and Socket as given, Scope the destination's own id (Rex's
// full session id) and Instance the id of the server's state (herdr-core's
// core id), each "" where the backend has none. A caller records the bound
// endpoint before it opens panes there, and opens them on a backend of the
// bound endpoint, so a label is never an address once a binding is
// recorded. A destination whose Scope the endpoint already names must still
// be there, whatever its label is now (a person may rename it), else Bind
// is ErrGone; with no Scope the backend finds its destination by Name, and
// refuses to guess between two of one name (ErrUnavailable, never
// ErrNoServer). With no server running Bind fails with ErrNoServer (and
// ErrUnavailable), as every method does. herdr binds nothing: a herdr
// session is its socket, so herdrterm has no Bind.
type Binder interface {
	Bind(ctx context.Context) (Endpoint, error)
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

// View is List's answer: every group and every pane, and the identity of
// the server's state they belong to. Instance changes when the server's
// state is a new one (herdr-core's core id, which a wiped state gets anew
// while it numbers its ids from t1 again): an id kept from a View of
// another Instance may name another pane. A restart that keeps the ids
// (Traits.IDsSurviveRestart) keeps the Instance. "" is a backend that has
// no such identity: herdr (whose restart renumbers the ids anyway) and Rex
// (whose ids are UUIDs no other state reuses).
type View struct {
	Groups   []Group
	Panes    []Pane
	Instance string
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
// StatusBlocked and the backend reports a kind. StatusAt is when the status
// was last reported, by the server's clock, a report that changed it always
// counting (zero without Traits.StatusTimes, or before any report), and Turn
// how many times it left working (0 without Traits.Turns): a reading whose
// StatusAt or Turn is past another's is the newer. Foreground is what List
// and Get read of the pane's foreground.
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
	StatusAt      time.Time
	Turn          uint64
	Foreground    Foreground
}

// Foreground is what List and Get say of a pane's foreground, so a listing
// of every pane and what runs in it is one call. Known says the backend
// reads it with them (Rex, herdr-core); then Shell is IdleShell of the
// pane's Process at that moment (nothing but its shell runs: a foreground
// the backend does not know yet is no shell), Name is the name of the
// foreground's leader as the system has it ("codex", "node", "zsh"; a native
// Claude Code's is its version, "2.1.336"; "" when none is known), and Argv0
// the first argument the leader was started with, as its Process gives it
// ("claude", or a path to it; "" when none is known), and ShellPID the
// pid of the pane's shell, its Process's ShellPID (0 when the backend does
// not know it). A server restart that ends the programs gives each pane it
// keeps a new shell (Rex), so a pane whose ShellPID changed under the same
// id was restarted: an agent's own exit leaves the same shell. A backend
// that does not read it (herdr) leaves it zero, and a caller asks Process.
type Foreground struct {
	Known    bool
	Shell    bool
	Name     string
	Argv0    string
	ShellPID int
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
// last Lines lines, at most that many (0: the backend's default, which may
// be the whole history: Rex's), while Visible is the whole screen and a
// caller passes it no Lines (magnum's visible reads pass none); with the
// terminal's color escapes when ANSI is set. A read of Lines lines moves no
// more of the history than it must, where the backend can say how much (each
// adapter's Read says what it reads to answer it).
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

// Process is a pane's shell and its foreground, as much as the backend
// knows: a pid it does not know is 0, a TTY it does not report "". It
// promises no more than IdleShell needs. ForegroundGroup is the foreground
// process group's id only where the backend reads one (herdr); elsewhere it
// is the pid of the foreground's leader (Rex's foreground process,
// herdr-core's group leader), which may lead no group, so a caller never
// signals it as a group. Foreground is every process of the group with its
// whole argv on herdr, but one process on Rex (its first argument alone) and
// on herdr-core (the group's leader): a caller that needs a group's every
// member or a whole command line (proof that a run is magnum's own) cannot
// have it there, and fails closed.
type Process struct {
	ShellPID        int
	ForegroundGroup int
	TTY             string
	Foreground      []Proc
}

// Proc is one process in a pane's foreground: Argv is what the backend
// knows of its command line, perhaps its first argument alone.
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
