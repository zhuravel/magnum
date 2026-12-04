package rexterm

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"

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
		Cwd string            `json:"cwd,omitempty"`
		Env map[string]string `json:"env,omitempty"`
	}
)

// shellLayout is a layout of one shell block in cwd with env.
func shellLayout(cwd string, env map[string]string) layout {
	l := layout{Block: layoutBlock{Flavor: shellFlavor}}
	if cwd != "" || len(env) > 0 {
		l.Block.Options = &shellOptions{Cwd: cwd, Env: env}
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
// out; any other error of them fails the list.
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
				if errors.Is(err, terminal.ErrGone) {
					continue
				}
				if err != nil {
					return terminal.View{}, err
				}
				v.Panes = append(v.Panes, d.pane(vb.BlockID, w.WindowID, vb.Label))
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

// pane is block id of window in the contract's terms.
func (d blockDetails) pane(id, window, label string) terminal.Pane {
	p := terminal.Pane{ID: id, Group: window, Label: blockLabel(id, label), Title: d.Title.Title}
	if sh := d.Process.shell(); sh != nil {
		p.Cwd = sh.Cwd
	}
	if fg := d.Process.Foreground; fg != nil {
		p.ForegroundCwd = fg.Cwd
	}
	p.Program, p.Status, p.Kind = d.Status.report()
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
}

// states are the OSC 7501 states the contract has a status of: all of
// Rex's; any other reads as unknown.
var states = map[string]terminal.Status{
	"idle": terminal.StatusIdle, "working": terminal.StatusWorking, "blocked": terminal.StatusBlocked,
	"done": terminal.StatusDone, "error": terminal.StatusError, "unknown": terminal.StatusUnknown,
}

// report is the program's report of itself: the anonymous record's (a
// record with an id is a sub-task's, such as a subagent's), its app as the
// program, its kind only while it is blocked. No record is no report.
func (r statusResult) report() (program string, status terminal.Status, kind string) {
	for _, rec := range r.Records {
		if rec.ID != "" {
			continue
		}
		status = cmp.Or(states[rec.State], terminal.StatusUnknown)
		if status == terminal.StatusBlocked {
			kind = rec.Kind
		}
		return cmp.Or(rec.EffectiveApp, rec.App), status, kind
	}
	return "", "", ""
}

// processResult is com.superlogical.terminal.process's answer.
type processResult struct {
	Child      *rexProc          `json:"child"`
	Foreground *rexProc          `json:"foreground"`
	Ancestors  luaList[*rexProc] `json:"ancestors"`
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
// its group, so an idle shell reads as one); Rex returns no argument past
// the first, and no tty.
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
