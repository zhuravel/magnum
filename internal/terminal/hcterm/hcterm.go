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
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/terminal"
)

// BackendName is herdr-core's name, as Endpoint.Backend says it.
const BackendName = terminal.BackendHerdrCore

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
	ep        terminal.Endpoint
	helloWait time.Duration   // bounds each hello; 0 is callTimeout
	fgCheck   foregroundCheck // Send's and KeysToLeader's look at the foreground on this machine; nil is psForeground
	app       App             // the Herdr app window Focus shows panes in (app.go); zero focuses nothing
	size      terminal.Size   // every new terminal's (WithSize); zero: the core's headless size
}

var (
	_ terminal.Backend     = (*Backend)(nil)
	_ terminal.Binder      = (*Backend)(nil)
	_ terminal.LeaderKeyer = (*Backend)(nil)
)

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

// WithSize has b start every terminal it runs (Open's, Split's) at size,
// terminal.run's initial size, and returns b; the zero Size is the core's
// configured headless size (hc 0.1.23: 200x120 by default). A viewer that
// attaches resizes it to its own window. Call it before b is used.
func (b *Backend) WithSize(size terminal.Size) *Backend {
	b.size = size
	return b
}

// Size is the size b starts its terminals at (WithSize).
func (b *Backend) Size() terminal.Size { return b.size }

// Traits are herdr-core's: no splits (a tab's layout is the app's own); a
// core that starts again keeps every terminal's address, labels and program
// (a planned restart, a crash, SIGTERM; not `hc server stop`, a lost holder
// or a reboot); and each terminal's record says when its program's status
// word last changed (status_ms) and its turn, both kept through a restart.
func (b *Backend) Traits() terminal.Traits {
	return terminal.Traits{Splits: false, IDsSurviveRestart: true, ProgramsSurviveRestart: true, StatusTimes: true, Turns: true,
		SendsOnlyAtRest: true}
}

// record is the part of the core's terminal record the adapter reads
// (terminal.get, terminal.list, terminal.run). A null pid reads as 0, and a
// null status_ms (a program that never said) as nil.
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
	StatusMS *int64 `json:"status_ms"`
	Turn     uint64 `json:"turn"`
	Title    string `json:"title"`
}

// List is terminal.list of the live terminals labeled with the space: each
// terminal a pane, each tab among them a group, labeled as its first pane
// says. A terminal of the space with no tab keeps an empty group, and no
// group is made up for it; one whose program finished is left out. Its
// Instance is the id of the core that answered (the hello's core.id on the
// same connection), which a core keeps through a restart and gets anew only
// when its state is wiped, its addresses then starting from t1 again. A
// backend bound to a core (its endpoint's Instance) that reaches another
// core lists nothing of it, with nothing sent but the hello (newState): an
// empty view whose Instance is the other core's, as Rex's List of a session
// that is gone is empty, so the bridge counts the new state
// (herdrshim.WhyNewState) and the daemon marks the sessions of the bound
// place lost at once and asks whether the place is still there; every other
// call of the bound backend there is ErrGone.
func (b *Backend) List(ctx context.Context) (terminal.View, error) {
	var res struct {
		Terminals []record `json:"terminals"`
	}
	core, err := b.callCore(ctx, "terminal.list", map[string]any{"labels": map[string]string{labelSpace: b.ep.Name}}, &res)
	if err != nil && b.ep.Instance != "" && core != "" && core != b.ep.Instance {
		return terminal.View{Instance: core}, nil // a new state of the core (newState): nothing of the bound place is there
	}
	if err != nil {
		return terminal.View{}, err
	}
	v := terminal.View{Instance: core}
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
	if b.size.Set() {
		params["size"] = map[string]int{"cols": b.size.Cols, "rows": b.size.Rows}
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

// Destroy takes the endpoint's space away: terminal.list of every terminal
// labeled with it, finished ones too, then terminal.kill and terminal.rm of
// each live one (one that went meanwhile is no error) and terminal.rm of
// each finished one, whatever its tab: also a terminal the core made for an
// Open whose answer never came, whose group the caller never learned. A
// space with nothing left is no error. Nothing of magnum's panes calls it:
// it takes away a scratch space of the caller's own (the volume probe's, by
// its nonce label), as rexterm's Destroy takes its session.
func (b *Backend) Destroy(ctx context.Context) error {
	var res struct {
		Terminals []record `json:"terminals"`
	}
	if err := b.call(ctx, "terminal.list", map[string]any{"all": true, "labels": map[string]string{labelSpace: b.ep.Name}}, &res); err != nil {
		return err
	}
	for _, r := range res.Terminals {
		if r.Labels[labelSpace] != b.ep.Name {
			continue
		}
		var err error
		if r.State == "live" {
			err = b.close(ctx, r.Address)
		} else {
			err = b.remove(ctx, r.Address)
		}
		if err != nil && !errors.Is(err, terminal.ErrGone) {
			return err
		}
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

// Run is send of line, once line is one line (CheckLine): on hc a line run is
// a paste of it and then Enter, the bytes Send of that line would type. It
// asks no status: a line goes to a shell, which reports none.
func (b *Backend) Run(ctx context.Context, id, line string) error {
	if err := terminal.CheckLine(line); err != nil {
		return err
	}
	return b.send(ctx, id, line, false)
}

// Send is send of text, once it is a text Send may paste (CheckText; nothing
// is asked of the core, not even a hello, when it is not), to a program that
// reports itself at rest alone: idle, done or error (Traits.SendsOnlyAtRest).
//
// What hc 0.1.23 promises of terminal.send, and what it does not (probed):
//   - It looks at the program's status in the same step as it types the
//     paste, and refuses one that reports itself blocked (kind blocked:
//     ErrBlocked, nothing typed). It is never forced.
//   - It pastes the text whole, bracketed when the program turned bracketed
//     paste on (raw otherwise: a program that did not reads its lines as
//     typed), and presses Enter once, about 200 ms later.
//   - It does not look at the status again before its Enter: a program that
//     reports itself blocked in that moment (the probe's did as the paste
//     ended) gets the Enter. The contract's second look, before the Enter,
//     is not kept on herdr-core.
//   - It holds the paste while a person types in a viewer (until they send
//     or clear their draft, at most draft_wait, 60 s, after their last key),
//     and answers once the program went working, or about 5 s after the
//     Enter when it reports a status and did not (at once when it reports
//     none). The caller's context alone bounds it: one that ends after the
//     request went out is ErrUncertain, with the text perhaps typed.
//   - Its if takes idle or working alone (the enum IdleOrWorking): "done" is
//     refused, invalid_params, with nothing typed.
//   - It samples a terminal's foreground about twice a second, and clears a
//     program's status once it finds the shell back there: a program that
//     ended within the last half second still reads as its last status
//     (probed: a fake agent's pid was gone about 0.2 s after the Enter that
//     quit it, and hc named it with its status for up to 0.42 s more).
//
// So Send types only into a program at rest, and never on the core's sample
// alone:
//   - The terminal is read (terminal.get), and the foreground it names is
//     looked at on this machine right before the send (checkForeground: ps
//     says the process runs, is no zombie, has the name the core gave and
//     leads the foreground of the terminal's shell now). A record with no
//     foreground, with the shell alone, of another machine's terminal
//     (machine/t7), or whose program the look finds gone or changed, is
//     ErrNotReady, nothing typed. This closes the core's half second: a
//     program that ended between the look and the paste (a few
//     milliseconds) still gets the text, and its shell then reads it. With
//     a person typing in a viewer, that window includes hc's hold of the
//     paste for their draft (up to 60 s after their last key): the look
//     comes before the hold, and hc's own check after it reads the status
//     of a program that just ended as its last one for up to half a second.
//   - A program that reports idle gets the text only while its status is
//     still idle (if "idle", checked in the same step as the paste, after a
//     person's draft is held): a program at rest at its prompt opens no
//     dialog between the paste and the Enter, and one that went working
//     meanwhile (a person sent their draft) is refused.
//   - A program that reports done (a turn it ended), or error (a turn that
//     ended on one, as Claude Code's on an API error), has no if that hc takes:
//     it is read again right after the look, and gets the text only when the
//     second read still shows that status, of the same turn, with the same
//     foreground (anything else is ErrNotReady, nothing typed), and then with
//     no if: hc's own refusal of a blocked program stays, in the same step as
//     the paste. What is left: a turn that starts between that read and the
//     paste (a person's draft that hc held the paste for, or the program's
//     own), which gets the paste, and its Enter about 200 ms later: a dialog
//     that turn opens within those 200 ms gets the Enter, which is a Yes on
//     Claude Code and Codex. A model's answer takes longer than that, and hc
//     still refuses a program blocked at the moment of the paste, so it is
//     practically unreachable, but it is the one case SendsOnlyAtRest
//     exists to exclude.
//   - Any other status, or none, is asked for idle, which hc refuses
//     (status_mismatch): ErrNotReady with nothing typed. A program that
//     reports working, or reports nothing, is never prompted here.
func (b *Backend) Send(ctx context.Context, id, text string) error {
	if err := terminal.CheckText(text); err != nil {
		return err
	}
	return b.send(ctx, id, text, true)
}

// send is terminal.send of text (a paste, then Enter), never forced, after
// terminal.get of a live terminal of the space; atRest is Send's: the look at
// the foreground on this machine (checkForeground) first, then the status
// hc is asked to type at (restIf). An answer of a kind hc gives before it
// types (blocked, status_mismatch, finished, not_found, invalid_params)
// proves nothing was typed; any other failure after the request went out is
// ErrUncertain (call, kindClasses), but for hc's refusal of a Send to a
// terminal that is still starting (stillStarting): ErrNotReady, nothing typed.
func (b *Backend) send(ctx context.Context, id, text string, atRest bool) error {
	r, err := b.live(ctx, id)
	if err != nil {
		return err
	}
	params := map[string]any{"terminal": r.Address, "text": text, "force": false}
	if atRest {
		if err := b.checkForeground(ctx, "terminal.send", r); err != nil {
			return err
		}
		word, err := b.restIf(ctx, id, r)
		if err != nil {
			return err
		}
		if word != "" {
			params["if"] = word
		}
	}
	err = b.call(ctx, "terminal.send", params, nil)
	if atRest && stillStarting(err) {
		return notReady("terminal.send", r.Address, terminal.StillStarting)
	}
	return err
}

// restIf is the status Send asks hc to type at, for r, the terminal as read
// before the look at its foreground: idle for a program that reports
// anything but a turn it ended (hc refuses any status but idle then), and
// none for one that reports such an end (done or error), once a second read
// shows the same status, of the same turn and with the same foreground (hc
// takes neither as its if); a second read that shows anything else is
// ErrNotReady.
func (b *Backend) restIf(ctx context.Context, id string, r record) (string, error) {
	if r.Status == nil || r.Status.State != string(terminal.StatusDone) && r.Status.State != string(terminal.StatusError) {
		return string(terminal.StatusIdle), nil
	}
	again, err := b.live(ctx, id)
	if err != nil {
		return "", err
	}
	if again.Status == nil || again.Status.State != r.Status.State || again.Turn != r.Turn ||
		again.Foreground == nil || again.Foreground.PID != r.Foreground.PID {
		return "", notReady("terminal.send", r.Address, "changed while magnum looked at its foreground (it reported "+r.Status.State+")")
	}
	return "", nil
}

// Keys is terminal.keys of keys, after terminal.get, once each is in the
// vocabulary and one hc presses (hcKeys). magnum's spelling of a named key
// and of ctrl+<a-z> is hc's.
func (b *Backend) Keys(ctx context.Context, id string, keys ...terminal.Key) error {
	names, err := hcKeys(keys)
	if err != nil {
		return err
	}
	r, err := b.live(ctx, id)
	if err != nil {
		return err
	}
	return b.call(ctx, "terminal.keys", map[string]any{"terminal": r.Address, "keys": names}, nil)
}

// KeysToLeader is terminal.LeaderKeyer's: Keys, once the terminal's record
// names leader as its foreground's leader and the look at that program on
// this machine (checkForeground, as Send's) finds it still leading the
// foreground of the terminal's shell. The core samples the foreground about
// twice a second, so its record alone can name a program that has just
// ended: then, as for a record that names another leader, the shell alone,
// no foreground or a terminal of another machine, nothing is pressed
// (ErrNotReady).
func (b *Backend) KeysToLeader(ctx context.Context, id string, leader int, keys ...terminal.Key) error {
	names, err := hcKeys(keys)
	if err != nil {
		return err
	}
	r, err := b.live(ctx, id)
	if err != nil {
		return err
	}
	if fg := r.Foreground; fg == nil || fg.PID != leader { // a leader of 0 or under is none: checkForeground refuses a pid of 0
		return notReady("terminal.keys", r.Address, fmt.Sprintf("names not process %d in its foreground", leader))
	}
	if err := b.checkForeground(ctx, "terminal.keys", r); err != nil {
		return err
	}
	return b.call(ctx, "terminal.keys", map[string]any{"terminal": r.Address, "keys": names}, nil)
}

// hcKeys is keys as hc names them, once each is in the vocabulary and one
// hc presses (hcKey); any other is ErrInvalidInput.
func hcKeys(keys []terminal.Key) ([]string, error) {
	if err := terminal.CheckKeys(keys...); err != nil {
		return nil, err
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		if !hcKey(k) {
			return nil, fmt.Errorf("%w: key %q is not one herdr-core presses as it is (a-z, 0-9, one of ',-./;=[\\]`, a named key or ctrl+<a-z>)", terminal.ErrInvalidInput, string(k))
		}
		names[i] = string(k)
	}
	return names, nil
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

// Read is terminal.read, after terminal.get. hc answers, as one text, the
// screen and the `lines` lines of history above it that the read asks for:
// the last rows + lines lines of text the terminal holds (rows the screen's
// height: the size it started at (WithSize), 120 headless when none; blank
// rows left out). Visible asks for no lines: the
// screen, at most rows lines. Recent and RecentUnwrapped (and "") ask for
// Lines lines of history above the screen and keep the last Lines lines of
// what comes back: at most Lines lines returned, of at most Lines + rows
// lines moved. With no Lines they are hc's default, the screen.
//
// The read asks for all Lines lines above the screen, never only the Lines
// past its rows. hc 0.1.23 fills a screen that a clear left part blank from
// its history, but a core that counted the blank rows would answer a smaller
// ask short of Lines without being Truncated, which could hide a done
// marker. The cost is at most rows lines more moved.
//
// hc's text is unwrapped and plain, so Recent reads as RecentUnwrapped and
// ANSI gives no escapes. The revision is the text's own hash: the core keeps
// none. Truncated is hc's incomplete read (history it no longer keeps, or the
// screen alone of a full-screen program at work) that holds fewer lines than
// asked.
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
	return process(r), nil
}

// process is the record's pid and foreground as Process says them.
func process(r record) terminal.Process {
	p := terminal.Process{ShellPID: r.PID}
	if fg := r.Foreground; fg != nil {
		p.ForegroundGroup = fg.PID
		p.Foreground = []terminal.Proc{{PID: fg.PID, Name: fg.Name, Argv: fg.Argv, Cwd: fg.Cwd}}
	}
	return p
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
// program status (OSC 7501) its program, status and kind, the time its word
// last changed (status_ms, by the core's clock in milliseconds: a report of
// the word it has already does not move it, so two changes within one
// millisecond share it) its StatusAt, the core's turn its Turn, and its
// foreground what the record says (foreground).
func pane(r record) terminal.Pane {
	p := terminal.Pane{ID: r.Address, Group: r.Labels[labelTab], Label: r.Labels[labelPane], Cwd: r.Cwd, Title: r.Title,
		Turn: r.Turn, Foreground: foreground(r)}
	if fg := r.Foreground; fg != nil {
		p.ForegroundCwd = fg.Cwd
	}
	if r.StatusMS != nil {
		p.StatusAt = time.UnixMilli(*r.StatusMS)
	}
	if st := r.Status; st != nil {
		p.Program, p.Status = st.App, status(st.State)
		if p.Status == terminal.StatusBlocked {
			p.Kind = st.Kind
		}
	}
	return p
}

// foreground is what List and Get say of the record's foreground: always
// known, since the core reads it with them. Shell is IdleShell of Process of
// the same record, so the two never disagree; Name is the leader's name and
// Argv0 the first of its argv (the record's foreground carries both). A
// foreground the core has not sampled yet (none for about a quarter of a
// second after a start) is no shell and has no name: the answer Process
// would give, which knows no more than the record, so a caller gains nothing
// by asking it. The core samples the leader about twice a second, so for up
// to about half a second after a program starts (the live test's sleep) it
// may still read as the shell, as Process does.
func foreground(r record) terminal.Foreground {
	pi := process(r)
	fg := terminal.Foreground{Known: true, Shell: terminal.IdleShell(pi), ShellPID: pi.ShellPID}
	if r.Foreground != nil {
		fg.Name = r.Foreground.Name
		if len(r.Foreground.Argv) > 0 {
			fg.Argv0 = r.Foreground.Argv[0]
		}
	}
	return fg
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
