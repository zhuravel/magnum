// Package rexterm is the terminal contract on Rex (Superlogical's terminal
// server, 1.0.1), through its CLI: an Endpoint is one Rex session on one
// server, a group is a window of that session, a pane is a block. Every call
// runs the rex binary against the endpoint's socket (-S), autostart off and
// no REX_* variable of magnum's own environment (cli.go). API calls run in a
// fixed Lua script of one rex process (`rex do --json`, every value as JSON
// on its stdin), several to a script, so List is one process however many
// panes there are and Send checks the program's status in the script that
// types; the last lines and the screen come from a script that reads the end
// of the output (screen.go), the whole of it from `rex capture`, Run's and
// Keys' input from `rex send` and `rex send-key`. Rex's own error stays in
// the chain under the contract's class (errors.go). It logs nothing.
//
// The session. An unbound endpoint names its session by its label, which
// Rex lets two sessions share and a person change: the adapter follows the
// id a call learns and falls back to the label. Bind (terminal.Binder)
// finds the session of the label once, or makes it, and gives the endpoint
// its full id (Scope); a backend of that bound endpoint names the session by
// the id alone in every call, and never makes one.
package rexterm

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/zhuravel/magnum/internal/terminal"
)

// BackendRex is Rex's name: Endpoint.Backend of every rexterm backend.
const BackendRex = terminal.BackendRex

// shellFlavor is the block magnum's panes are: a terminal running the
// user's login shell.
const shellFlavor = "com.superlogical.terminal.shell"

// Backend is one Rex session as a terminal.Backend: its windows are the
// groups, their blocks the panes. A bound backend (its endpoint's Scope set,
// Bind's answer) names its session by that full id in every call, never by
// its label; an unbound one by the id a call learned, else by the label.
type Backend struct {
	run  runner
	ep   terminal.Endpoint
	size terminal.Size // every new block's (WithSize); zero: Rex's own

	mu sync.Mutex
	// session is the session's id once a call learned it, "" before: an
	// unbound endpoint names the session by its label, which Rex lets two
	// sessions share and lets a person change, while the id stays.
	session string
	// open serializes Open and Bind, so this backend never makes two
	// sessions of the endpoint's label.
	open sync.Mutex
}

var (
	_ terminal.Backend = (*Backend)(nil)
	_ terminal.Focuser = (*Backend)(nil)
	_ terminal.Binder  = (*Backend)(nil)
)

// New is the backend of the Rex session ep.Name on the server whose socket
// is ep.Socket (a path, or unix:// and a path), run through the rex binary
// bin (a path, or a name on PATH). An unbound endpoint's session need not
// exist: Open makes it. A bound one's (ep.Scope, Bind's answer: a full
// session id, else ErrInvalidInput) must: every call names it by that id,
// and Open in a session that is gone makes nothing.
func New(bin string, ep terminal.Endpoint) (*Backend, error) {
	if err := checkEndpoint(ep); err != nil {
		return nil, err
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("rexterm: the rex binary: %w", err)
	}
	ep.Backend = BackendRex
	return &Backend{run: execRunner(path), ep: ep}, nil
}

// checkEndpoint refuses, as ErrInvalidInput, an endpoint that is not one
// session of a local Rex server by its label: another backend's, no
// session, a name Rex would read as more than a label, a scope that is no
// full session id, or a socket that is not an absolute path (rex -S also
// takes a host's label, which may be remote).
func checkEndpoint(ep terminal.Endpoint) error {
	if ep.Backend != "" && ep.Backend != BackendRex {
		return fmt.Errorf("%w: rexterm: the endpoint is of backend %q, not %s", terminal.ErrInvalidInput, ep.Backend, BackendRex)
	}
	if strings.TrimSpace(ep.Name) == "" {
		return fmt.Errorf("%w: rexterm: the endpoint names no session", terminal.ErrInvalidInput)
	}
	if !LabelOnly(ep.Name) {
		return fmt.Errorf("%w: rexterm: Rex would read the session name %q as more than a label (digits alone, 4 hex characters or more, or a leading -)",
			terminal.ErrInvalidInput, ep.Name)
	}
	if ep.Scope != "" && !fullSessionID(ep.Scope) {
		return fmt.Errorf("%w: rexterm: the endpoint's scope %.80q is no full Rex session id (session: and a UUID)", terminal.ErrInvalidInput, ep.Scope)
	}
	if !filepath.IsAbs(strings.TrimPrefix(ep.Socket, "unix://")) {
		return fmt.Errorf("%w: rexterm: the socket %q is not an absolute path", terminal.ErrInvalidInput, ep.Socket)
	}
	return nil
}

// LabelOnly reports whether -s reads name as a label alone: Rex finds a
// session by its position too, and by the end of its id (4 characters or
// more, probed for blocks), and a leading - is a flag. The config checks
// [rex]'s session names by it.
func LabelOnly(name string) bool {
	return !strings.HasPrefix(name, "-") && !digitsRe.MatchString(name) && !hexRe.MatchString(name)
}

var (
	digitsRe = regexp.MustCompile(`^[0-9]+$`)
	hexRe    = regexp.MustCompile(`^[0-9a-fA-F]{4,}$`)
	// idRe is a full Rex id as Rex prints it: its kind and a UUID.
	idRe = regexp.MustCompile(`^(block|window|session):[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// fullID is nil when id is a full Rex id of kind (block, window), else
// ErrGone: Rex's send, send-key and capture also find a block by its label,
// by the end of its id or, for "", the focused one (probed), so any other
// name could reach another pane. It is checked before rex runs.
func fullID(kind, id string) error {
	if m := idRe.FindStringSubmatch(id); m != nil && m[1] == kind {
		return nil
	}
	return classed(fmt.Errorf("rexterm: %.80q is no full Rex %s id (%s: and a UUID)", id, kind, kind), []error{terminal.ErrGone})
}

// Endpoint is the Rex session.
func (b *Backend) Endpoint() terminal.Endpoint { return b.ep }

// WithSize has b start every block it makes (Open's, Split's, a new
// session's first) at size, the shell flavor's starting size, and returns
// b; the zero Size is Rex's own, 80x24. A client that views the block and
// owns it resizes it to its own window; one that only watches does not.
// Call it before b is used.
func (b *Backend) WithSize(size terminal.Size) *Backend {
	b.size = size
	return b
}

// Size is the size b starts its blocks at (WithSize).
func (b *Backend) Size() terminal.Size { return b.size }

// Traits are Rex's: it splits; its ids and labels outlive a server restart;
// whether a program comes back after one is Rex's resume rules, magnum's
// server's configuration, so it is not claimed. Each status record carries
// the time its last report came, by the server's clock (StatusTimes); Rex
// counts no turns.
func (b *Backend) Traits() terminal.Traits {
	return terminal.Traits{Splits: true, IDsSurviveRestart: true, StatusTimes: true}
}

// List is one Lua script: session.view, then each block's program status,
// process (the pane's Foreground too) and title. A session that does not
// exist yet has no groups, and so has a bound one that is gone: nil and no
// groups (Bind and Open tell that it is gone). The view's Instance is "":
// Rex's ids are UUIDs that no other state reuses, and server.status's
// instance_id is new on every run of the server (a restart that keeps the
// ids too), so it is no identity of the state the ids belong to. A block
// whose shell exited is not listed:
// Rex closes it, and its window with its last block (probed: within 50 ms).
// One whose shell exited within about a quarter second of the block's start
// Rex keeps, with no process in it, only its last exit (probed, exit status 0
// too). That pane is ended all the same: List leaves it out (its window stays
// listed), Get and Process answer ErrGone, and Send stops before its paste
// with ErrGone, nothing typed. Run, Keys, Read, Label and Split on it answer
// as Rex does (probed: rex send and send-key type into nothing and exit 0,
// the screen reads), so on Rex the contract's ErrGone of every call on an
// ended pane holds for such a block in List, Get, Process and Send alone. The
// adapter never closes it.
func (b *Backend) List(ctx context.Context) (terminal.View, error) {
	out, err := b.listed(ctx)
	if errors.Is(err, errNoSession) {
		return terminal.View{}, nil
	}
	if err != nil {
		return terminal.View{}, err
	}
	return out.view()
}

// Get is session.list_blocks, for the block's window and label, and the
// block's program status, process and title, in one script. A block whose
// process ended (see List) is ErrGone.
func (b *Backend) Get(ctx context.Context, id string) (terminal.Pane, error) {
	if err := fullID("block", id); err != nil {
		return terminal.Pane{}, err
	}
	res, err := b.batch(ctx, listBlocks(), blockCall(methodStatus, id), blockCall(methodProcess, id),
		blockCall(methodTitle, id))
	if err != nil {
		return terminal.Pane{}, err
	}
	var bl blocksResult
	if err := res.decode(0, &bl); err != nil {
		return terminal.Pane{}, err
	}
	lb, ok := bl.find(id)
	if !ok {
		return terminal.Pane{}, goneBlock(id)
	}
	var d blockDetails
	if err := errors.Join(res.decode(1, &d.Status), res.decode(2, &d.Process), res.decode(3, &d.Title)); err != nil {
		return terminal.Pane{}, err
	}
	if d.Process.ended() {
		return terminal.Pane{}, endedBlock(id)
	}
	return d.pane(lb.BlockID, lb.WindowID, lb.Label), nil
}

// Open is session.new_window in the endpoint's session, its root block a
// shell in g.Cwd with g.Env; when the session does not exist, session.create
// makes it with that window. A bound endpoint's session that does not exist
// is gone, and Open makes nothing: ErrGone, which says so.
func (b *Backend) Open(ctx context.Context, g terminal.GroupSpec) (terminal.Group, terminal.Pane, error) {
	b.open.Lock()
	defer b.open.Unlock()
	spec := newWindow{Label: g.Label, Focus: g.Focus, Layout: shellLayout(g.Cwd, g.Env, b.size)}
	res, err := b.batch(ctx, call{Method: "session.new_window", Session: true, Payload: spec}, listBlocks())
	if errors.Is(err, errNoSession) && b.ep.Scope != "" {
		return terminal.Group{}, terminal.Pane{}, fmt.Errorf("rexterm: open: %w; nothing was made: %w", goneSession(b.ep), redactEnv(err, g.Env))
	}
	if errors.Is(err, errNoSession) {
		return b.create(ctx, g)
	}
	if err != nil {
		return terminal.Group{}, terminal.Pane{}, redactEnv(err, g.Env)
	}
	var w windowMade
	if err := res.decode(0, &w); err != nil {
		return terminal.Group{}, terminal.Pane{}, err
	}
	return b.opened(res, w, g)
}

// create is Open in a session that does not exist yet, in one script:
// session.create of the endpoint's label with the window, session.attach of
// the new session (a script without -s may call nothing of a session it is
// not attached to, probed: status 409), and its blocks. The session's id is
// learned from it; its window takes no focus.
func (b *Backend) create(ctx context.Context, g terminal.GroupSpec) (terminal.Group, terminal.Pane, error) {
	w := initialWindow{Label: g.Label, Layout: shellLayout(g.Cwd, g.Env, b.size)}
	res, err := b.batchIn(ctx, "", call{Method: "session.create", Payload: newSession{Label: b.ep.Name, Windows: []initialWindow{w}}},
		call{Method: "session.attach", SessionOf: 1}, call{Method: "session.list_blocks", SessionOf: 1})
	if err == nil {
		err = res.firstError()
	}
	if err != nil {
		return terminal.Group{}, terminal.Pane{}, redactEnv(err, g.Env)
	}
	var made sessionMade
	if err := res.decode(0, &made); err != nil {
		return terminal.Group{}, terminal.Pane{}, err
	}
	if len(made.Windows) != 1 {
		return terminal.Group{}, terminal.Pane{}, fmt.Errorf("rexterm: session.create made %d windows, want 1", len(made.Windows))
	}
	b.learn(made.SessionID)
	return b.opened(res, made.Windows[0], g)
}

// opened is Open's answer from the window Rex made and the list of blocks
// read right after (the batch's last call): the root's label is Rex's.
func (b *Backend) opened(res batchResult, w windowMade, g terminal.GroupSpec) (terminal.Group, terminal.Pane, error) {
	if len(w.BlockIDs) != 1 || w.WindowID == "" {
		return terminal.Group{}, terminal.Pane{}, fmt.Errorf("rexterm: the new window has %d blocks, want 1", len(w.BlockIDs))
	}
	var bl blocksResult
	if err := res.decode(len(res.Results)-1, &bl); err != nil {
		return terminal.Group{}, terminal.Pane{}, err
	}
	root := terminal.Pane{ID: w.BlockIDs[0], Group: w.WindowID, Cwd: g.Cwd, ForegroundCwd: g.Cwd}
	if lb, ok := bl.find(root.ID); ok {
		root.Label = blockLabel(lb.BlockID, lb.Label)
	}
	return terminal.Group{ID: w.WindowID, Label: g.Label}, root, nil
}

// Split is session.new_split of the anchor: Right beside it (Rex's
// horizontal), Below under it (vertical), after it either way. Any other
// place is refused (CheckPlace) before rex runs.
func (b *Backend) Split(ctx context.Context, anchor string, s terminal.PaneSpec) (terminal.Pane, error) {
	if err := terminal.CheckPlace(s.Place); err != nil {
		return terminal.Pane{}, err
	}
	if err := fullID("block", anchor); err != nil {
		return terminal.Pane{}, err
	}
	res, err := b.batch(ctx, call{Method: "session.new_split", Session: true, Payload: newSplit{
		Anchor: anchor, Direction: direction(s.Place), Side: "after", Focus: s.Focus, Layout: shellLayout(s.Cwd, s.Env, b.size),
	}}, listBlocks())
	if err != nil {
		return terminal.Pane{}, redactEnv(err, s.Env)
	}
	var made splitMade
	if err := res.decode(0, &made); err != nil {
		return terminal.Pane{}, err
	}
	if len(made.BlockIDs) != 1 {
		return terminal.Pane{}, fmt.Errorf("rexterm: the split made %d blocks, want 1", len(made.BlockIDs))
	}
	var bl blocksResult
	if err := res.decode(1, &bl); err != nil {
		return terminal.Pane{}, err
	}
	lb, ok := bl.find(made.BlockIDs[0])
	if !ok {
		return terminal.Pane{}, goneBlock(made.BlockIDs[0])
	}
	return terminal.Pane{ID: lb.BlockID, Group: lb.WindowID, Label: blockLabel(lb.BlockID, lb.Label), Cwd: s.Cwd,
		ForegroundCwd: s.Cwd}, nil
}

// Label is session.set_block_label. Rex keeps no empty label: "" gives the
// block its default ("Block" and its id's last 8 digits), which reads as "".
func (b *Backend) Label(ctx context.Context, id, label string) error {
	if err := fullID("block", id); err != nil {
		return err
	}
	_, err := b.batch(ctx, call{Method: "session.set_block_label", Session: true,
		Payload: map[string]string{"block_id": id, "label": label}})
	return err
}

// Focus is session.focus_block of the block in the endpoint's session
// (terminal.Focuser): Rex makes the block's window the session's active
// window and the block its focused one, which every client of the session
// shows (probed, Rex 1.0.1: session.view's active_window_id and the
// window's focused_block_id), and nothing else changes. A block the session
// does not hold is ErrGone (Rex's not_found). It does not bring Rex for Mac
// to the front, nor make it show the session: the caller raises the app.
func (b *Backend) Focus(ctx context.Context, id string) error {
	if err := fullID("block", id); err != nil {
		return err
	}
	_, err := b.batch(ctx, call{Method: "session.focus_block", Session: true, Payload: map[string]string{"block_id": id}})
	return err
}

// ClosePane is block.close: the program in it ends; a window whose last
// block closes closes with it.
func (b *Backend) ClosePane(ctx context.Context, id string) error {
	if err := fullID("block", id); err != nil {
		return err
	}
	_, err := b.batch(ctx, call{Method: "block.close", Session: true, Payload: map[string]string{"block_id": id}})
	return err
}

// CloseGroup is session.close_window. The session stays when its last
// window closes.
func (b *Backend) CloseGroup(ctx context.Context, group string) error {
	if err := fullID("window", group); err != nil {
		return err
	}
	_, err := b.batch(ctx, call{Method: "session.close_window", Session: true,
		Payload: map[string]string{"window_id": group}})
	return err
}

// Destroy is session.destroy of the endpoint's session, named as every
// call names it (its Scope, else the id Open learned, else its label): the
// session goes with every window and block in it. A session that is gone
// is ErrGone. Nothing of magnum's panes calls it: it takes away a scratch
// session of the caller's own (the volume probe's).
func (b *Backend) Destroy(ctx context.Context) error {
	_, err := b.batch(ctx, call{Method: "session.destroy", Session: true})
	return err
}

// Run is one `rex send` of line and a carriage return (Enter), the text on
// rex's stdin, never in its arguments, once CheckLine takes the line (one
// printable line) and id is a full block id.
func (b *Backend) Run(ctx context.Context, id, line string) error {
	if err := terminal.CheckLine(line); err != nil {
		return err
	}
	if err := fullID("block", id); err != nil {
		return err
	}
	return redact(b.input(ctx, id, []byte(line+"\r")), line)
}

// Keys presses keys in order: each run of named and control keys is one
// `rex send-key` (Rex's spelling: escape for esc), each run of printable
// characters one `rex send` of the characters, since send-key reads them on
// a US keyboard (Y comes as y, ? is no key). After a call that typed, a
// failure is also ErrUncertain.
func (b *Backend) Keys(ctx context.Context, id string, keys ...terminal.Key) error {
	if err := terminal.CheckKeys(keys...); err != nil {
		return err
	}
	if err := fullID("block", id); err != nil {
		return err
	}
	for i, r := range keyRuns(keys) {
		var err error
		if r.text != "" {
			err = b.input(ctx, id, []byte(r.text))
		} else {
			err = b.sendKeys(ctx, id, r.names)
		}
		if err != nil {
			if i > 0 {
				err = typedSome(err)
			}
			return err
		}
	}
	return nil
}

// Read is the block's output in Rex's text format, or its vt format with
// ANSI: Recent its last Lines rows as the screen wraps them, RecentUnwrapped
// (and "") its last Lines lines with soft wraps joined, Visible the rows of
// the screen alone. The revision is a hash of the text: Rex keeps none per
// read.
//
// What a read moves from Rex: Rex has no read of the last lines or of the
// screen alone, and its format method renders the whole scrollback for every
// read; what is bounded is what crosses the socket and what magnum parses.
// A read of Lines lines is one tailScript per try: the format's first byte
// (its length, and a result Rex keeps for blob_read) and the last B bytes of
// it, B from 256 a line (2 KiB at least), four times more each try until the
// tail holds Lines rows or reaches the output's start; past five tries, or a
// tail longer than one of Rex's replies (960 KiB as JSON writes it), it is
// the whole output by `rex capture`. Lines 0 is the whole output by `rex
// capture`, Rex's default. Visible is one tailScript per try too: the size,
// the vt format's last 32 KiB (four times more each try until it holds the
// screen's rows), and the size again, read again when the size changed (three
// tries; then the rows of the smaller height). Each tail leaves its rendered
// output in Rex, which keeps the newest few of a block (probed: 4) and drops
// the rest; a tail whose result was dropped before its read is read again,
// three tries in all, then ErrUnavailable.
func (b *Backend) Read(ctx context.Context, id string, r terminal.ReadSpec) (terminal.Screen, error) {
	if err := fullID("block", id); err != nil {
		return terminal.Screen{}, err
	}
	var (
		text string
		err  error
	)
	switch r.Source {
	case terminal.Visible:
		text, err = b.visible(ctx, id, r.ANSI)
	case terminal.Recent, terminal.RecentUnwrapped, "":
		text, err = b.recent(ctx, id, r.Source != terminal.Recent, r.ANSI, r.Lines)
	default:
		return terminal.Screen{}, fmt.Errorf("rexterm: read: unknown source %q", string(r.Source))
	}
	if err != nil {
		return terminal.Screen{}, err
	}
	return terminal.Screen{Text: text, Revision: revision(text)}, nil
}

// Process is com.superlogical.terminal.process: the shell is the process
// the block started (on macOS, the one under login), the foreground Rex's
// foreground process, with its first argument alone (Rex returns no other).
// A block whose process ended (see List) is ErrGone.
func (b *Backend) Process(ctx context.Context, id string) (terminal.Process, error) {
	if err := fullID("block", id); err != nil {
		return terminal.Process{}, err
	}
	res, err := b.batch(ctx, blockCall(methodProcess, id))
	if err != nil {
		return terminal.Process{}, err
	}
	var p processResult
	if err := res.decode(0, &p); err != nil {
		return terminal.Process{}, err
	}
	if p.ended() {
		return terminal.Process{}, endedBlock(id)
	}
	return p.process(), nil
}

// direction is Rex's split direction of a place CheckPlace took: vertical
// stacks the new block under its anchor, horizontal puts it beside.
func direction(p terminal.Place) string {
	if p == terminal.Below {
		return "vertical"
	}
	return "horizontal"
}

// goneBlock is the error of a block the session does not list.
func goneBlock(id string) error {
	return classed(&Error{Op: "session.list_blocks", Exit: 0, Msg: fmt.Sprintf("block %s is not in the session", id),
		Code: "not_found"}, []error{terminal.ErrGone})
}

// target is what -s names: a bound endpoint's Scope, else the session's id
// once learned, else its label.
func (b *Backend) target() string {
	if b.ep.Scope != "" {
		return b.ep.Scope
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return cmp.Or(b.session, b.ep.Name)
}

// learn keeps the session's id that a call answered with.
func (b *Backend) learn(id string) {
	if id == "" || id == zeroSession {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.session = id
}

// forget drops the learned id when -s named it and Rex found no such
// session: the next call of an unbound backend names the session by its
// label again. A bound backend's Scope is no learned id: nothing forgets it.
func (b *Backend) forget(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session == id {
		b.session = ""
	}
}

// Bind binds the endpoint to its Rex session's full id (terminal.Binder),
// from session.list, one batch in no session. An endpoint whose Scope names
// a session comes back as it is while that session is on the server,
// whatever its label is now (a person may rename it); when it is gone, Bind
// is ErrGone, with nothing made. With no Scope, the one session whose label
// is ep.Name in any case is the endpoint's, as Rex's -s finds a session by
// its label: a session "Reviews" is the label "reviews"'s, and a second one
// made beside it would leave every lookup by the label (the factory's
// record, a tagged App's, eval's) ambiguous, Rex's exit 3. Two or more are
// refused, never guessed between: ErrUnavailable, naming the label, the
// socket and the ids. None: Bind makes it (makeSession). The backend itself
// stays as New made it: the caller opens panes on a backend of the bound
// endpoint, which names the session by that id alone.
func (b *Backend) Bind(ctx context.Context) (terminal.Endpoint, error) {
	b.open.Lock() // a session this backend's Open makes meanwhile is no second one
	defer b.open.Unlock()
	sessions, err := b.sessions(ctx)
	if err != nil {
		return terminal.Endpoint{}, fmt.Errorf("rexterm: bind: %w", err)
	}
	ep := b.ep
	if ep.Scope != "" {
		if !slices.ContainsFunc(sessions, func(s listedSession) bool { return s.SessionID == ep.Scope }) {
			return terminal.Endpoint{}, fmt.Errorf("rexterm: bind: %w", goneSession(ep))
		}
		return ep, nil
	}
	var ids []string
	for _, s := range sessions {
		if strings.EqualFold(s.Label, ep.Name) {
			ids = append(ids, s.SessionID)
		}
	}
	switch len(ids) {
	case 0:
		if ep.Scope, err = b.makeSession(ctx); err != nil {
			return terminal.Endpoint{}, err
		}
	case 1:
		ep.Scope = ids[0]
	default:
		return terminal.Endpoint{}, classed(fmt.Errorf("rexterm: bind: %d Rex sessions on %s are labeled %q in any case (%s): rename all but one of them, and magnum binds to the one left",
			len(ids), ep.Socket, ep.Name, strings.Join(ids, ", ")), []error{terminal.ErrUnavailable})
	}
	if !fullSessionID(ep.Scope) {
		return terminal.Endpoint{}, fmt.Errorf("rexterm: bind: Rex named the session of %q %.80q, no full session id", ep.Name, ep.Scope)
	}
	return ep, nil
}

// sessions is session.list: every session on the server, its id and its
// label, in the order they were made.
func (b *Backend) sessions(ctx context.Context) ([]listedSession, error) {
	res, err := b.batchIn(ctx, "", call{Method: "session.list"})
	if err == nil {
		err = res.firstError()
	}
	if err != nil {
		return nil, err
	}
	var list sessionsResult
	if err := res.decode(0, &list); err != nil {
		return nil, err
	}
	return list.Sessions, nil
}

// makeSession is session.create of a session labeled ep.Name with no window
// (Rex makes a session with none when it is given none, and Open's
// session.new_window makes its first; probed, Rex 1.0.1), and returns its
// id. The call carries an idempotency key of its own, new for each Bind:
// Rex answers a call that repeats the key of an earlier one, a short time
// later, with the earlier answer and makes nothing. So a create whose
// outcome is uncertain (mayHaveMade: rex was killed or timed out, or its
// answer could not be read) is tried once more with the same key, and the
// session it may have made is the one bound, never a second one.
func (b *Backend) makeSession(ctx context.Context) (string, error) {
	key := "magnum-bind-" + rand.Text()
	id, err := b.createKeyed(ctx, key)
	if err != nil && mayHaveMade(err) {
		id, err = b.createKeyed(ctx, key)
	}
	if err != nil {
		return "", fmt.Errorf("rexterm: bind: session.create of the label %q: %w", b.ep.Name, err)
	}
	return id, nil
}

// createKeyed is one session.create of the endpoint's label with key, one
// batch in no session.
func (b *Backend) createKeyed(ctx context.Context, key string) (string, error) {
	res, err := b.batchIn(ctx, "", call{Method: "session.create", Payload: keyedSession{Label: b.ep.Name, Key: key}})
	if err == nil {
		err = res.firstError()
	}
	if err != nil {
		return "", err
	}
	var made sessionMade
	if err := res.decode(0, &made); err != nil {
		return "", err
	}
	return made.SessionID, nil
}

// mayHaveMade reports whether a session.create that failed with err may
// have made the session: unless rex never started, refused its command line
// (exit 2), found no target (3) or reached no server (4), or the server
// refused the call (a 4xx answer: it checks a call before it acts), as for
// input (mayHaveArrived). An answer that could not be read came from a
// script that ran.
func mayHaveMade(err error) bool {
	e, ok := errors.AsType[*Error](err)
	return !ok || mayHaveArrived(e)
}

// goneSession is the error of a bound endpoint whose session is not on the
// server: ErrGone, named by its id and the label it was bound for.
func goneSession(ep terminal.Endpoint) error {
	return classed(fmt.Errorf("the Rex session %s, bound for label %s, is gone", ep.Scope, ep.Name), []error{terminal.ErrGone})
}

// fullSessionID reports whether id is a full Rex session id, "session:" and
// a UUID as Rex prints it, and not the zero one a script without -s runs
// in: what an endpoint's Scope must be, since -s also finds a session by its
// label, its position and the end of its id.
func fullSessionID(id string) bool {
	m := idRe.FindStringSubmatch(id)
	return m != nil && m[1] == "session" && id != zeroSession
}
