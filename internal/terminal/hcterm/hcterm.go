// Package hcterm is the terminal contract on herdr-core (`hc`, the core of the
// Herdr app), over the core's own socket: JSON-RPC 2.0, one request and one
// answer per connection, the API `hc schema` describes (protocol generation
// 1). It reaches the core through Endpoint.Socket alone, never through the
// caller's environment (HC_SOCKET, HC_SESSION), and starts no core: every hc
// command starts one when none runs, so the CLI could never report that no
// core runs. The CLI also has no environment for a new terminal (`hc run`
// has no --env) and lists no labels (`hc ls --json`).
//
// The mapping. One core session holds all of magnum's named sessions, each a
// Herdr app space: the Endpoint's Name is the space, its Socket the core's.
// A group is a Herdr app tab and a pane a core terminal: the core has
// neither spaces nor tabs nor splits, so the adapter keeps them as labels on
// each terminal (herdr.space, herdr.tab, which the app places terminals by),
// and the labels of its own for what the app does not read (the group's and
// the pane's display labels). A pane's id is the terminal's address (t7),
// which the core never reuses and keeps across a restart; never its name.
package hcterm

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/terminal"
)

// BackendName is herdr-core's name, as Endpoint.Backend says it.
const BackendName = "herdr-core"

// The labels the adapter keeps on its terminals.
const (
	labelSpace = "herdr.space"  // the Herdr app's space: Endpoint.Name
	labelTab   = "herdr.tab"    // the Herdr app's tab: the group's id
	labelSeen  = "herdr.seen"   // the last turn a person saw: 0 on a terminal a client starts (the app's docs/labels.md)
	labelGroup = "magnum.group" // the group's label, for display: a tab takes no name from its labels
	labelPane  = "magnum.label" // the pane's label, for display
)

// Backend is a space of a herdr-core session as a terminal.Backend.
type Backend struct {
	ep terminal.Endpoint
}

var _ terminal.Backend = (*Backend)(nil)

// New is the backend of the space ep.Name in the core whose socket is
// ep.Socket; its Endpoint names herdr-core as its backend. A space and a
// socket are both needed.
func New(ep terminal.Endpoint) (*Backend, error) {
	if ep.Name == "" || ep.Socket == "" {
		return nil, fmt.Errorf("hcterm: endpoint %+v: a herdr-core endpoint needs its space (Name) and its core's socket", ep)
	}
	ep.Backend = BackendName
	return &Backend{ep: ep}, nil
}

// Endpoint is the space and its core's socket.
func (b *Backend) Endpoint() terminal.Endpoint { return b.ep }

// Traits are herdr-core's: no splits (a tab's layout is the app's own), and a
// core that starts again keeps every terminal's address, labels and program
// (a planned restart, a crash, SIGTERM; not `hc server stop`, a lost holder
// or a reboot).
func (b *Backend) Traits() terminal.Traits {
	return terminal.Traits{Splits: false, IDsSurviveRestart: true, ProgramsSurviveRestart: true}
}

// record is the part of the core's terminal record the adapter reads
// (terminal.get, terminal.list, terminal.run). A null pid reads as 0.
type record struct {
	Address    string            `json:"address"`
	Cwd        string            `json:"cwd"`
	Labels     map[string]string `json:"labels"`
	PID        int               `json:"pid"`
	Foreground *struct {
		PID  int      `json:"pid"`
		Name string   `json:"name"`
		Argv []string `json:"argv"`
		Cwd  string   `json:"cwd"`
	} `json:"foreground"`
	State  string `json:"state"`
	Status *struct {
		App   string `json:"app"`
		State string `json:"state"`
		Kind  string `json:"kind"`
	} `json:"status"`
	Title string `json:"title"`
}

// List is terminal.list of the live terminals labeled with the space: each
// terminal a pane, each tab among them a group, labeled as its first pane
// says. A terminal of the space with no tab keeps an empty group, and no
// group is made up for it.
func (b *Backend) List(ctx context.Context) (terminal.View, error) {
	var res struct {
		Terminals []record `json:"terminals"`
	}
	if err := b.call(ctx, "terminal.list", map[string]any{"labels": map[string]string{labelSpace: b.ep.Name}}, &res); err != nil {
		return terminal.View{}, err
	}
	var v terminal.View
	seen := map[string]bool{}
	for _, r := range res.Terminals {
		if r.State != "live" || r.Labels[labelSpace] != b.ep.Name {
			continue
		}
		p := pane(r)
		if p.Group != "" && !seen[p.Group] {
			seen[p.Group] = true
			v.Groups = append(v.Groups, terminal.Group{ID: p.Group, Label: r.Labels[labelGroup]})
		}
		v.Panes = append(v.Panes, p)
	}
	return v, nil
}

// Get is terminal.get.
func (b *Backend) Get(ctx context.Context, id string) (terminal.Pane, error) {
	r, err := b.live(ctx, id)
	if err != nil {
		return terminal.Pane{}, err
	}
	return pane(r), nil
}

// Open is terminal.run of the core's shell in Cwd with Env, labeled for a new
// tab of the space: its id minted here. Focus is the app's: the core shows
// nothing.
func (b *Backend) Open(ctx context.Context, g terminal.GroupSpec) (terminal.Group, terminal.Pane, error) {
	id := mintGroup()
	r, err := b.run(ctx, id, g.Label, g.Cwd, g.Env)
	if err != nil {
		return terminal.Group{}, terminal.Pane{}, err
	}
	return terminal.Group{ID: id, Label: g.Label}, pane(r), nil
}

// Split is terminal.run of a shell labeled with the anchor's tab, after
// terminal.get of the anchor. Place is checked and then left to the app:
// the core has no layout.
func (b *Backend) Split(ctx context.Context, anchor string, s terminal.PaneSpec) (terminal.Pane, error) {
	if err := terminal.CheckPlace(s.Place); err != nil {
		return terminal.Pane{}, err
	}
	a, err := b.live(ctx, anchor)
	if err != nil {
		return terminal.Pane{}, err
	}
	r, err := b.run(ctx, a.Labels[labelTab], a.Labels[labelGroup], s.Cwd, s.Env)
	if err != nil {
		return terminal.Pane{}, err
	}
	return pane(r), nil
}

// run starts the core's own shell (no argv: what `shell` in hc's config.toml
// names, else the login shell) in cwd with env, labeled for tab of the space,
// a group label when there is one, and a turn seen of 0. It names no
// terminal: a name is unique among live terminals and fixed for life, and a
// label is never an address.
func (b *Backend) run(ctx context.Context, tab, groupLabel, cwd string, env map[string]string) (record, error) {
	labels := map[string]string{labelSpace: b.ep.Name, labelSeen: "0"}
	if tab != "" {
		labels[labelTab] = tab
	}
	if groupLabel != "" {
		labels[labelGroup] = groupLabel
	}
	params := map[string]any{"labels": labels}
	if cwd != "" {
		params["cwd"] = cwd
	}
	if len(env) > 0 {
		params["env"] = env
	}
	var r record
	err := b.call(ctx, "terminal.run", params, &r)
	return r, err
}

// Label is terminal.label of the pane's label ("" removes it), after
// terminal.get.
func (b *Backend) Label(ctx context.Context, id, label string) error {
	r, err := b.live(ctx, id)
	if err != nil {
		return err
	}
	return b.call(ctx, "terminal.label", map[string]any{"terminal": r.Address, "labels": map[string]string{labelPane: label}}, nil)
}

// ClosePane is terminal.kill (hangup, then terminate and kill) and
// terminal.rm of a live terminal of the space, after terminal.get. A
// terminal of the space whose program has finished is removed too, and gone.
func (b *Backend) ClosePane(ctx context.Context, id string) error {
	r, err := b.get(ctx, id)
	if err != nil {
		return err
	}
	if r.State != "live" {
		if err := b.remove(ctx, r.Address); err != nil {
			return err
		}
		return gone("terminal.kill", id, "has finished")
	}
	return b.close(ctx, r.Address)
}

// CloseGroup is terminal.kill and terminal.rm of every terminal of the
// space labeled with the group's tab, after terminal.list of them (finished
// ones too, which it removes). A group with no live terminal is gone.
func (b *Backend) CloseGroup(ctx context.Context, group string) error {
	if group == "" {
		return gone("terminal.list", `""`, "names no group")
	}
	var res struct {
		Terminals []record `json:"terminals"`
	}
	filter := map[string]string{labelSpace: b.ep.Name, labelTab: group}
	if err := b.call(ctx, "terminal.list", map[string]any{"all": true, "labels": filter}, &res); err != nil {
		return err
	}
	live := 0
	for _, r := range res.Terminals {
		if r.Labels[labelSpace] != b.ep.Name || r.Labels[labelTab] != group {
			continue
		}
		if r.State != "live" {
			if err := b.remove(ctx, r.Address); err != nil {
				return err
			}
			continue
		}
		live++
		if err := b.close(ctx, r.Address); err != nil && !errors.Is(err, terminal.ErrGone) {
			return err
		}
	}
	if live == 0 {
		return gone("terminal.list", group, "names no tab with a live terminal in space "+b.ep.Name)
	}
	return nil
}

// close kills a terminal and removes it: one that went meanwhile is gone.
func (b *Backend) close(ctx context.Context, addr string) error {
	if err := b.call(ctx, "terminal.kill", map[string]any{"terminal": addr}, nil); err != nil {
		return err
	}
	return b.remove(ctx, addr)
}

// remove is terminal.rm of a finished terminal; one already removed is no
// error.
func (b *Backend) remove(ctx context.Context, addr string) error {
	if err := b.call(ctx, "terminal.rm", map[string]any{"terminal": addr}, nil); err != nil && !isKind(err, "not_found") {
		return err
	}
	return nil
}

// Run is terminal.send of line (a paste, then Enter), after terminal.get,
// once line is one line. hc holds it while a person types in a viewer (up to
// its draft_wait, 60 s by default) and refuses a program that reports itself
// blocked (ErrBlocked) before typing any of it.
func (b *Backend) Run(ctx context.Context, id, line string) error {
	if err := terminal.CheckLine(line); err != nil {
		return err
	}
	r, err := b.live(ctx, id)
	if err != nil {
		return err
	}
	return b.call(ctx, "terminal.send", map[string]any{"terminal": r.Address, "text": line}, nil)
}

// Send is not built yet: after the text's check it is ErrUnsupported, and
// nothing is typed.
func (b *Backend) Send(_ context.Context, _, text string) error {
	if err := terminal.CheckText(text); err != nil {
		return err
	}
	return fmt.Errorf("%s Send: %w", "hcterm", terminal.ErrUnsupported)
}

// Keys is terminal.keys of keys, after terminal.get, once each is in the
// vocabulary and one hc presses (hcKey). magnum's spelling of a named key and
// of ctrl+<a-z> is hc's.
func (b *Backend) Keys(ctx context.Context, id string, keys ...terminal.Key) error {
	if err := terminal.CheckKeys(keys...); err != nil {
		return err
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		if !hcKey(k) {
			return fmt.Errorf("%w: key %q is not one herdr-core presses as it is (a-z, 0-9, one of ',-./;=[\\]`, a named key or ctrl+<a-z>)", terminal.ErrInvalidInput, string(k))
		}
		names[i] = string(k)
	}
	r, err := b.live(ctx, id)
	if err != nil {
		return err
	}
	return b.call(ctx, "terminal.keys", map[string]any{"terminal": r.Address, "keys": names}, nil)
}

// hcKey reports whether hc 0.1.23 presses k, a key of the vocabulary, as
// the character it is: every named key and ctrl+<a-z>, and of one character
// a small letter, a digit or an unshifted sign of a US keyboard. hc refuses
// the shifted signs (!, ?, _) and any character outside ASCII (unknown key,
// invalid_params), and takes a capital letter as the key's name: "Y" types
// y.
func hcKey(k terminal.Key) bool {
	if utf8.RuneCountInString(string(k)) > 1 {
		return true // a named key or ctrl+<a-z>, which ValidKey checked
	}
	if len(k) != 1 {
		return false // one character outside ASCII
	}
	c := k[0]
	return 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte("',-./;=[\\]`", c) >= 0
}

// Read is terminal.read, after terminal.get. Visible asks for no lines: the
// screen. Recent and RecentUnwrapped (and "") ask for Lines lines of history
// above the screen and keep the last Lines lines of what comes back; with
// no Lines, hc's default, the screen. hc's text is unwrapped and plain, so
// Recent reads as RecentUnwrapped and ANSI gives no escapes. The revision is
// the text's own hash: the core keeps none. Truncated is hc's incomplete
// read (history it no longer keeps, or the screen alone of a full-screen
// program at work) that holds fewer lines than asked.
func (b *Backend) Read(ctx context.Context, id string, rs terminal.ReadSpec) (terminal.Screen, error) {
	lines := 0
	switch rs.Source {
	case terminal.Visible:
	case "", terminal.Recent, terminal.RecentUnwrapped:
		lines = max(rs.Lines, 0)
	default:
		return terminal.Screen{}, fmt.Errorf("hcterm: read: unknown source %q (visible, recent or recent_unwrapped)", string(rs.Source))
	}
	r, err := b.live(ctx, id)
	if err != nil {
		return terminal.Screen{}, err
	}
	params := map[string]any{"terminal": r.Address}
	if lines > 0 {
		params["lines"] = lines
	}
	var res struct {
		Text     string `json:"text"`
		Complete bool   `json:"complete"`
	}
	if err := b.call(ctx, "terminal.read", params, &res); err != nil {
		return terminal.Screen{}, err
	}
	text, have := lastLines(res.Text, lines)
	h := fnv.New64a()
	h.Write([]byte(text))
	return terminal.Screen{Text: text, Revision: h.Sum64(), Truncated: !res.Complete && (lines == 0 || have < lines)}, nil
}

// lastLines is the last n lines of text (all of it for n 0) and how many
// lines that is.
func lastLines(text string, n int) (string, int) {
	if text == "" {
		return "", 0
	}
	all := strings.Split(text, "\n")
	if n > 0 && len(all) > n {
		all = all[len(all)-n:]
	}
	return strings.Join(all, "\n"), len(all)
}

// Process is terminal.get's pid, the shell's, and its foreground: the leader
// of the terminal's foreground process group, which hc samples about twice
// a second and reports none of for a moment after the start (0, never an
// idle shell). hc reports no TTY.
func (b *Backend) Process(ctx context.Context, id string) (terminal.Process, error) {
	r, err := b.live(ctx, id)
	if err != nil {
		return terminal.Process{}, err
	}
	p := terminal.Process{ShellPID: r.PID}
	if fg := r.Foreground; fg != nil {
		p.ForegroundGroup = fg.PID
		p.Foreground = []terminal.Proc{{PID: fg.PID, Name: fg.Name, Argv: fg.Argv, Cwd: fg.Cwd}}
	}
	return p, nil
}

// get is terminal.get of id when id is the address of a terminal of the
// space, live or finished; anything else is gone. hc also finds a terminal by
// its name: the address it answers with tells the two apart.
func (b *Backend) get(ctx context.Context, id string) (record, error) {
	if id == "" {
		return record{}, gone("terminal.get", `""`, "names no terminal")
	}
	var r record
	if err := b.call(ctx, "terminal.get", map[string]any{"terminal": id}, &r); err != nil {
		return record{}, err
	}
	switch {
	case r.Address != id:
		return record{}, gone("terminal.get", id, "is not a terminal's address")
	case r.Labels[labelSpace] != b.ep.Name:
		return record{}, gone("terminal.get", id, "is not in space "+b.ep.Name)
	}
	return r, nil
}

// live is get of a terminal whose program still runs: one that finished is
// gone.
func (b *Backend) live(ctx context.Context, id string) (record, error) {
	r, err := b.get(ctx, id)
	if err == nil && r.State != "live" {
		return record{}, gone("terminal.get", id, "has finished")
	}
	return r, err
}

// pane is a terminal in the contract's terms: its tab is its group, its
// program status (OSC 7501) its program, status and kind.
func pane(r record) terminal.Pane {
	p := terminal.Pane{ID: r.Address, Group: r.Labels[labelTab], Label: r.Labels[labelPane], Cwd: r.Cwd, Title: r.Title}
	if fg := r.Foreground; fg != nil {
		p.ForegroundCwd = fg.Cwd
	}
	if st := r.Status; st != nil {
		p.Program, p.Status = st.App, status(st.State)
		if p.Status == terminal.StatusBlocked {
			p.Kind = st.Kind
		}
	}
	return p
}

// status is the contract's status of an OSC 7501 state: hc passes the
// program's word on as it is, so a word outside the protocol's five is
// unknown.
func status(state string) terminal.Status {
	switch s := terminal.Status(state); s {
	case terminal.StatusIdle, terminal.StatusWorking, terminal.StatusBlocked, terminal.StatusDone, terminal.StatusError:
		return s
	case "":
		return ""
	}
	return terminal.StatusUnknown
}

// mintGroup is a new group's id, 128 random bits: the Herdr app makes a new
// tab for an id it does not know.
func mintGroup() string { return "mg-" + strings.ToLower(rand.Text()) }
