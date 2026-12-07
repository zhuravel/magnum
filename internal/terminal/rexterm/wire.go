package rexterm

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
)

// luaList is a JSON array that a Lua script's answer may spell {} when it
// is empty: Rex's Lua tables do not tell an empty array from an empty
// object.
type luaList[T any] []T

func (l *luaList[T]) UnmarshalJSON(b []byte) error {
	if bytes.Equal(bytes.TrimSpace(b), []byte("{}")) {
		*l = nil
		return nil
	}
	return json.Unmarshal(b, (*[]T)(l))
}

// The payloads of the calls that make windows and blocks.
type (
	newWindow struct {
		Label  string `json:"window_label,omitempty"`
		Focus  bool   `json:"focus"`
		Layout layout `json:"layout"`
	}
	// newSession is session.create's payload: its initial windows take no
	// focus (Rex refuses any field but the label and the layout).
	newSession struct {
		Label   string          `json:"label"`
		Windows []initialWindow `json:"initial_windows"`
	}
	initialWindow struct {
		Label  string `json:"window_label,omitempty"`
		Layout layout `json:"layout"`
	}
	// keyedSession is Bind's session.create payload: the label, no window
	// (Rex makes a session with none, probed), and the call's idempotency
	// key (128 bytes at most), with which Rex answers a repeated call with
	// the earlier answer and makes nothing.
	keyedSession struct {
		Label string `json:"label"`
		Key   string `json:"idempotency_key"`
	}
	newSplit struct {
		Anchor    string `json:"anchor_id"`
		Direction string `json:"direction"`
		Side      string `json:"side"`
		Focus     bool   `json:"focus"`
		Layout    layout `json:"layout"`
	}
	layout struct {
		Block layoutBlock `json:"block"`
	}
	layoutBlock struct {
		Flavor  string        `json:"flavor"`
		Options *shellOptions `json:"options,omitempty"`
	}
	shellOptions struct {
		Cwd  string            `json:"cwd,omitempty"`
		Env  map[string]string `json:"env,omitempty"`
		Size *blockSize        `json:"size,omitempty"`
	}
	// blockSize is the shell flavor's starting size (Rex's own with none:
	// 80x24).
	blockSize struct {
		Columns int `json:"columns"`
		Rows    int `json:"rows"`
	}
)

// shellLayout is a layout of one shell block in cwd with env, started at
// size (the zero Size: Rex's own).
func shellLayout(cwd string, env map[string]string, size terminal.Size) layout {
	l := layout{Block: layoutBlock{Flavor: shellFlavor}}
	if cwd != "" || len(env) > 0 || size.Set() {
		l.Block.Options = &shellOptions{Cwd: cwd, Env: env}
	}
	if size.Set() {
		l.Block.Options.Size = &blockSize{Columns: size.Cols, Rows: size.Rows}
	}
	return l
}

// The answers of the calls that make windows, blocks and sessions.
type (
	windowMade struct {
		WindowID string          `json:"window_id"`
		BlockIDs luaList[string] `json:"block_ids"`
	}
	sessionMade struct {
		SessionID string              `json:"session_id"`
		Windows   luaList[windowMade] `json:"initial_windows"`
	}
	splitMade struct {
		BlockIDs luaList[string] `json:"block_ids"`
	}
)

// sessionsResult is session.list's answer (probed, Rex 1.0.1): every
// session's id and label, in the order they were made (session.move
// changes it); {} when there is none.
type sessionsResult struct {
	Sessions luaList[listedSession] `json:"sessions"`
}

type listedSession struct {
	SessionID string `json:"session_id"`
	Label     string `json:"label"`
}

// blocksResult is session.list_blocks's answer.
type blocksResult struct {
	Blocks luaList[listedBlock] `json:"blocks"`
}

type listedBlock struct {
	BlockID  string `json:"block_id"`
	Label    string `json:"label"`
	WindowID string `json:"window_id"`
}

func (r blocksResult) find(id string) (listedBlock, bool) {
	for _, b := range r.Blocks {
		if b.BlockID == id {
			return b, true
		}
	}
	return listedBlock{}, false
}

// listResult is listScript's answer: the session's view and each block's
// details, or the error that ended the script and its call's method.
type listResult struct {
	SessionID string                `json:"session_id"`
	Error     string                `json:"error"`
	Method    string                `json:"method"`
	View      sessionView           `json:"view"`
	Blocks    luaList[blockQueried] `json:"blocks"`
}

type sessionView struct {
	Windows luaList[viewWindow] `json:"windows"`
}

type viewWindow struct {
	WindowID string             `json:"window_id"`
	Label    string             `json:"label"`
	Layers   luaList[viewLayer] `json:"layers"`
}

type viewLayer struct {
	Blocks luaList[viewBlock] `json:"blocks"`
}

type viewBlock struct {
	BlockID string `json:"block_id"`
	Label   string `json:"label"`
}

// blockQueried is one block's answers to listScript's three methods.
type blockQueried struct {
	BlockID string   `json:"block_id"`
	Status  callDone `json:"com.superlogical.terminal.program_status"`
	Process callDone `json:"com.superlogical.terminal.process"`
	Title   callDone `json:"com.superlogical.terminal.title"`
}

// view is List's answer: each window a group, each block of its layers a
// pane. A block that closed between the view and its own calls is left
// out, and so is one whose process ended (processResult.ended); any other
// error of them fails the list.
func (r listResult) view() (terminal.View, error) {
	details := make(map[string]blockQueried, len(r.Blocks))
	for _, q := range r.Blocks {
		details[q.BlockID] = q
	}
	var v terminal.View
	for _, w := range r.View.Windows {
		v.Groups = append(v.Groups, terminal.Group{ID: w.WindowID, Label: windowLabel(w.WindowID, w.Label)})
		for _, l := range w.Layers {
			for _, vb := range l.Blocks {
				q := details[vb.BlockID]
				q.Status.method, q.Process.method, q.Title.method = methodStatus, methodProcess, methodTitle
				var d blockDetails
				err := errors.Join(q.Status.decode(&d.Status), q.Process.decode(&d.Process), q.Title.decode(&d.Title))
				if err != nil && !errors.Is(err, terminal.ErrGone) {
					return terminal.View{}, err
				}
				if err == nil && !d.Process.ended() {
					v.Panes = append(v.Panes, d.pane(vb.BlockID, w.WindowID, vb.Label))
				}
			}
		}
	}
	return v, nil
}

// blockDetails are what a pane reads of its block besides its place.
type blockDetails struct {
	Status  statusResult
	Process processResult
	Title   struct {
		Title string `json:"title"`
	}
}

// pane is block id of window in the contract's terms: its foreground read
// from the same process answer Process maps, so Shell is IdleShell of it.
func (d blockDetails) pane(id, window, label string) terminal.Pane {
	p := terminal.Pane{ID: id, Group: window, Label: blockLabel(id, label), Title: d.Title.Title}
	if sh := d.Process.shell(); sh != nil {
		p.Cwd = sh.Cwd
	}
	pi := d.Process.process()
	p.Foreground = terminal.Foreground{Known: true, Shell: terminal.IdleShell(pi), ShellPID: pi.ShellPID}
	if fg := d.Process.Foreground; fg != nil {
		p.ForegroundCwd = fg.Cwd
		p.Foreground.Name, p.Foreground.Argv0 = fg.Name, fg.Argv0
	}
	rep := d.Status.report()
	p.Program, p.Status, p.Kind, p.StatusAt = rep.program, rep.status, rep.kind, rep.at
	return p
}

// statusResult is com.superlogical.terminal.program_status's answer: the
// OSC 7501 records the block's programs reported.
type statusResult struct {
	Records luaList[statusRecord] `json:"records"`
}

type statusRecord struct {
	ID           string `json:"id"`
	State        string `json:"state"`
	Kind         string `json:"kind"`
	App          string `json:"app"`
	EffectiveApp string `json:"effective_app"`
	// UpdatedAt is when the record's last report came, by the server's
	// clock, in RFC 3339 (probed: nanoseconds and Z on Linux, microseconds
	// and the local offset on macOS).
	UpdatedAt string `json:"updated_at"`
}

// states are the OSC 7501 states the contract has a status of: all of
// Rex's; any other reads as unknown.
var states = map[string]terminal.Status{
	"idle": terminal.StatusIdle, "working": terminal.StatusWorking, "blocked": terminal.StatusBlocked,
	"done": terminal.StatusDone, "error": terminal.StatusError, "unknown": terminal.StatusUnknown,
}

// statusReport is a program's report of itself in the contract's terms.
type statusReport struct {
	program string
	status  terminal.Status
	kind    string
	at      time.Time
}

// report is the program's report of itself: the anonymous record's (a
// record with an id is a sub-task's, such as a subagent's), its app as the
// program, its kind only while it is blocked, and the time of its last
// report, in UTC (zero when Rex wrote none that reads as RFC 3339). Rex moves
// that time on every report, one of the same state too, so a newer StatusAt
// is a newer report, not always a new status. No record is no report.
func (r statusResult) report() statusReport {
	for _, rec := range r.Records {
		if rec.ID != "" {
			continue
		}
		rep := statusReport{program: cmp.Or(rec.EffectiveApp, rec.App), status: cmp.Or(states[rec.State], terminal.StatusUnknown)}
		if rep.status == terminal.StatusBlocked {
			rep.kind = rec.Kind
		}
		if at, err := time.Parse(time.RFC3339Nano, rec.UpdatedAt); err == nil {
			rep.at = at.UTC()
		}
		return rep
	}
	return statusReport{}
}

// processResult is com.superlogical.terminal.process's answer. LastExit is
// how the block's process last exited.
type processResult struct {
	Child      *rexProc          `json:"child"`
	Foreground *rexProc          `json:"foreground"`
	Ancestors  luaList[*rexProc] `json:"ancestors"`
	LastExit   *struct {
		ExitCode int `json:"exit_code"`
	} `json:"last_exit"`
}

// ended reports whether the block's process ended and Rex kept the block: no
// child, only the last exit. Rex closes a block whose process exits, but
// keeps one whose process exited within about a quarter second of the
// block's start (probed, exit status 0 too), so its screen can be read.
func (p processResult) ended() bool { return p.Child == nil && p.LastExit != nil }

// endedBlock is the error of a block whose process ended (processResult.ended):
// the pane is gone, though Rex still lists the block.
func endedBlock(id string) error {
	return classed(fmt.Errorf("rexterm: block %s has no process: its shell exited at once and Rex kept the block", id),
		[]error{terminal.ErrGone})
}

type rexProc struct {
	PID   int    `json:"pid"`
	Name  string `json:"name"`
	Argv0 string `json:"argv0"`
	Cwd   string `json:"cwd"`
}

// shell is the block's shell: the process the block started or, on macOS
// where that is login, the process login started, which is the foreground
// when the ancestors are login alone and the one above login in them
// otherwise. Nil when Rex does not say (it leaves the ancestors out past 16
// or when one of them exited).
func (p processResult) shell() *rexProc {
	if p.Child == nil || p.Child.PID <= 0 {
		return nil
	}
	if p.Child.Name != "login" {
		return p.Child
	}
	n := len(p.Ancestors)
	if n == 0 || p.Ancestors[n-1] == nil || p.Ancestors[n-1].PID != p.Child.PID {
		return nil
	}
	if n == 1 {
		return p.Foreground
	}
	return p.Ancestors[n-2]
}

// process is the contract's Process: Rex names the foreground process, not
// its group, so its pid stands for the group (the shell at its prompt leads
// its group, so an idle shell reads as one). The process Rex names is the
// group's leader, not a child of it: while sh's child sleep ran in sh's
// group, every answer named sh, the terminal's foreground group by ps (the
// live test's childForeground, bridge T7). Rex returns no argument past the
// first, and no tty.
func (p processResult) process() terminal.Process {
	var out terminal.Process
	if sh := p.shell(); sh != nil {
		out.ShellPID = sh.PID
	}
	if fg := p.Foreground; fg != nil && fg.PID > 0 {
		out.ForegroundGroup = fg.PID
		proc := terminal.Proc{PID: fg.PID, Name: fg.Name, Cwd: fg.Cwd}
		if fg.Argv0 != "" {
			proc.Argv = []string{fg.Argv0}
		}
		out.Foreground = []terminal.Proc{proc}
	}
	return out
}

// blockLabel is a block's label as magnum set it: Rex keeps no empty label
// and gives a block whose label was cleared "Block" and its id's last 8
// digits, which reads as "".
func blockLabel(id, label string) string { return defaultLabel("Block ", id, label) }

// windowLabel is blockLabel of a window ("Window" and 8 digits).
func windowLabel(id, label string) string { return defaultLabel("Window ", id, label) }

func defaultLabel(prefix, id, label string) string {
	if len(id) >= 8 && label == prefix+id[len(id)-8:] {
		return ""
	}
	return label
}
