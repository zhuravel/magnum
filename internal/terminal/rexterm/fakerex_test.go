package rexterm_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The fake's screen: a block is fakeCols wide and fakeRows high, as a block
// no client sized is (com.superlogical.terminal.size: 80 by 24).
const (
	fakeCols = 80
	fakeRows = 24
)

// fakeSocket is the socket the fake server listens on.
const fakeSocket = "/tmp/magnum-test-rex/server.sock"

// fakeRex is an in-memory Rex 1.0.1 server and its CLI, as the adapter runs
// them: `rex -S <socket> do` of the adapter's two Lua scripts, `capture`,
// `send` and `send-key`, with the exit statuses, messages and JSON shapes the
// real ones have (Lua's answers spell an empty array {} and drop nulls, the
// CLI ends its output with a newline unless it ended with one). Sessions,
// windows and blocks have Rex's ids and default labels. -s and -b find their
// target as Rex 1.0.1 does (probed): the full id, then the label in any case,
// then for -b the end of an id (4 characters or more); -b "" is the focused
// block, -s "" the only session; a target two share is refused. The batch
// script stops at its first error, and its calls in a session other than
// -s's need that session attached first (session.attach), as Rex's do. With
// mac set,
// a block's shell runs under login, as on macOS. A restart keeps every id
// and label and starts fresh shells (resume off); while stopped every run
// fails as rex does with no server at the socket.
type fakeRex struct {
	mu       sync.Mutex
	mac      bool
	stopped  bool
	n        int
	pid      int
	control  int
	revision int
	sessions []*frSession
	runs     []fakeRun
}

type fakeRun struct {
	args  []string
	stdin string
}

type frSession struct {
	id, label string
	windows   []*frWindow
}

type frWindow struct {
	id, label string
	blocks    []*frBlock
}

type frBlock struct {
	id, label, cwd string
	env            map[string]string
	lines          []string
	login, shell   int
	fg             *terminal.Proc
	records        []map[string]any
	typed          []string
}

func newFakeRex(mac bool) *fakeRex { return &fakeRex{mac: mac, pid: 3000, control: 2} }

// harness is the fake behind the adapter, as the contract suite drives it.
func (f *fakeRex) harness() terminaltest.Harness {
	return terminaltest.Harness{
		Backend: f.backend("magnum-reviews"),
		Rows:    fakeRows,
		Print:   f.print, SetForeground: f.setForeground, Typed: f.typedInto, Stop: f.stop, Restart: f.restart,
		Block: f.block, NoSend: true,
	}
}

// backend is an adapter on the fake's session named session.
func (f *fakeRex) backend(session string) *rexterm.Backend {
	return rexterm.NewWithRunner(f.run, terminal.Endpoint{Name: session, Socket: fakeSocket})
}

func (f *fakeRex) id(kind string) string {
	f.n++
	return fmt.Sprintf("%s:01a23f%02x-3a7c-7835-bdf6-%012x", kind, f.n%256, 0x36d43fee0000+f.n)
}

func (f *fakeRex) newBlock(cwd string, env map[string]string) *frBlock {
	b := &frBlock{id: f.id("block"), label: "shell", cwd: cwd, env: env}
	f.startShell(b)
	return b
}

func (f *fakeRex) startShell(b *frBlock) {
	f.pid += 2
	b.login, b.shell = f.pid-1, f.pid
}

// run is one rex run: `rex -S <socket> <command> ...`.
func (f *fakeRex) run(ctx context.Context, stdin []byte, args []string) ([]byte, []byte, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil { // exec starts no process for a context that ended
		return nil, nil, -1, rexterm.NotStarted(err)
	}
	f.runs = append(f.runs, fakeRun{args: slices.Clone(args), stdin: string(stdin)})
	if len(args) < 3 || args[0] != "-S" {
		return fail(2, "Error: the fake rex takes -S <socket> and a command")
	}
	if f.stopped || args[1] != fakeSocket {
		return fail(4, fmt.Sprintf("Error: no Rex server is running at %s, and REX_AUTOSTART=0 turns autostart off", args[1]))
	}
	flags, rest, err := parseFlags(args[3:])
	if err != nil {
		return fail(2, "Error: "+err.Error())
	}
	var out []byte
	var code int
	var msg string
	switch args[2] {
	case "do":
		out, code, msg = f.do(flags, stdin)
	case "capture":
		out, code, msg = f.capture(flags)
	case "send":
		code, msg = f.send(flags, stdin)
	case "send-key":
		code, msg = f.sendKey(flags, rest)
	default:
		return fail(2, fmt.Sprintf("Error: unknown command %q for \"rex\"", args[2]))
	}
	if code != 0 {
		return fail(code, msg)
	}
	return cliOut(out), nil, 0, nil
}

func fail(code int, msg string) ([]byte, []byte, int, error) {
	return nil, []byte(msg + "\n"), code, nil
}

// cliOut is what the CLI prints of out: out, and a newline unless it ends
// with one.
func cliOut(out []byte) []byte {
	if bytes.HasSuffix(out, []byte("\n")) {
		return out
	}
	return append(out, '\n')
}

// parseFlags reads the flags the adapter passes: -s, -b, -e, --args,
// --format take a value; --json and --unwrap none.
func parseFlags(args []string) (map[string]string, []string, error) {
	flags := map[string]string{}
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-s", "-b", "-e", "--args", "--format":
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("flag needs an argument: %s", a)
			}
			flags[a] = args[i+1]
			i++
		case "--json", "--unwrap":
			flags[a] = "true"
		default:
			if strings.HasPrefix(a, "-") {
				return nil, nil, fmt.Errorf("unknown flag: %s", a)
			}
			rest = append(rest, a)
		}
	}
	return flags, rest, nil
}

// session resolves -s: an id, or a label (case-insensitive) no other session
// has; "" is the only session.
func (f *fakeRex) session(target string) (*frSession, int, string) {
	if target == "" && len(f.sessions) == 1 {
		return f.sessions[0], 0, ""
	}
	var found []*frSession
	for _, s := range f.sessions {
		if s.id == target {
			return s, 0, ""
		}
		if strings.EqualFold(s.label, target) {
			found = append(found, s)
		}
	}
	switch len(found) {
	case 0:
		return nil, 3, fmt.Sprintf("Error: session target %q not found", target)
	case 1:
		return found[0], 0, ""
	}
	return nil, 3, fmt.Sprintf("Error: session target %q is ambiguous\n  %s  …%s\n  %s  …%s", target, found[0].label, found[0].id[len(found[0].id)-6:],
		found[1].label, found[1].id[len(found[1].id)-6:])
}

// blockIn resolves -b in session s as Rex does (probed): the full id, then
// a label no other block has (in any case), then the end of one block's id
// (4 characters or more); "" is the focused block (the fake's: the first),
// and a window's id is no block.
func blockIn(s *frSession, target string) (*frBlock, int, string) {
	var blocks []*frBlock
	for _, w := range s.windows {
		if w.id == target {
			return nil, 3, fmt.Sprintf("Error: block target %q not found: %q is a window ID, not a block", target, target)
		}
		blocks = append(blocks, w.blocks...)
	}
	if target == "" && len(blocks) > 0 {
		return blocks[0], 0, ""
	}
	if i := slices.IndexFunc(blocks, func(b *frBlock) bool { return b.id == target }); i >= 0 {
		return blocks[i], 0, ""
	}
	found := slices.DeleteFunc(slices.Clone(blocks), func(b *frBlock) bool { return !strings.EqualFold(b.label, target) })
	if len(found) == 0 && len(target) >= 4 {
		found = slices.DeleteFunc(slices.Clone(blocks), func(b *frBlock) bool { return !strings.HasSuffix(b.id, target) })
	}
	switch len(found) {
	case 0:
		return nil, 3, fmt.Sprintf("Error: block target %q not found", target)
	case 1:
		return found[0], 0, ""
	}
	return nil, 3, fmt.Sprintf("Error: block target %q is ambiguous", target)
}

// target resolves -s and -b of a block command (send, send-key, capture),
// which names a session it does not find in the block's error (probed).
func (f *fakeRex) target(flags map[string]string) (*frBlock, int, string) {
	s, code, msg := f.session(flags["-s"])
	if code != 0 {
		if strings.Contains(msg, "is ambiguous") {
			return nil, code, msg
		}
		return nil, code, fmt.Sprintf("Error: block target %q not found: session scope: session %q not found", flags["-b"], flags["-s"])
	}
	return blockIn(s, flags["-b"])
}

func (f *fakeRex) do(flags map[string]string, stdin []byte) ([]byte, int, string) {
	if flags["--args"] != "-" || flags["--json"] == "" {
		return nil, 2, "Error: the fake rex do takes --args - and --json"
	}
	var s *frSession
	if target, ok := flags["-s"]; ok {
		var code int
		var msg string
		if s, code, msg = f.session(target); code != 0 {
			return nil, code, msg
		}
	}
	var answer any
	switch flags["-e"] {
	case rexterm.BatchScript:
		var in struct {
			Calls []struct {
				Method    string          `json:"method"`
				Session   bool            `json:"session"`
				SessionOf int             `json:"session_of"`
				Payload   json.RawMessage `json:"payload"`
			} `json:"calls"`
		}
		if err := json.Unmarshal(stdin, &in); err != nil {
			return nil, 2, "Error: invalid JSON in argument"
		}
		results := []any{}
		attached := map[*frSession]bool{s: s != nil} // -s attaches the script to its session
		for _, c := range in.Calls {
			cs, session := s, c.Session
			if c.SessionOf > 0 { // the session an earlier call of the script made
				made := results[c.SessionOf-1].(map[string]any)["result"].(map[string]any)["session_id"]
				cs, _, _ = f.session(made.(string))
				session = true
			}
			var r any
			var err string
			switch {
			case c.Method == "session.attach":
				attached[cs] = true
				r = map[string]any{"client_id": "client:01a23f72-9ef6-7547-98b3-dc1cd13892eb", "view": f.view(cs)}
			case session && cs != nil && !attached[cs]:
				err = fmt.Sprintf("stream is not attached to session %s (status=409 code=conflict)", cs.id)
			default:
				r, err = f.call(cs, c.Method, session, c.Payload)
			}
			if err != "" {
				f.control++
				results = append(results, map[string]any{"error": fmt.Sprintf("stream response \"control-%d\" failed: %s", f.control, err)})
				break
			}
			results = append(results, map[string]any{"result": r})
		}
		answer = map[string]any{"session_id": sessionID(s), "results": results}
	case rexterm.ListScript:
		answer = f.list(s)
	default:
		return nil, 1, "Error: the fake rex runs only the adapter's scripts"
	}
	out, err := json.MarshalIndent(lua(answer), "", "  ")
	if err != nil {
		return nil, 1, "Error: " + err.Error()
	}
	return out, 0, ""
}

func sessionID(s *frSession) string {
	if s == nil {
		return "session:00000000-0000-0000-0000-000000000000"
	}
	return s.id
}

// list is the list script's answer: the view, and each block's answers.
func (f *fakeRex) list(s *frSession) any {
	if s == nil {
		return map[string]any{"session_id": sessionID(s), "error": "session not found (status=404 code=not_found)"}
	}
	blocks := []any{}
	for _, w := range s.windows {
		for _, b := range w.blocks {
			blocks = append(blocks, map[string]any{
				"block_id": b.id,
				"com.superlogical.terminal.program_status": map[string]any{"result": f.statusOf(b)},
				"com.superlogical.terminal.process":        map[string]any{"result": f.processOf(b)},
				"com.superlogical.terminal.title":          map[string]any{"result": map[string]any{"title": ""}},
			})
		}
	}
	return map[string]any{"session_id": s.id, "view": f.view(s), "blocks": blocks}
}

// call is one API call of the batch script; its error is Rex's message.
func (f *fakeRex) call(s *frSession, method string, session bool, payload json.RawMessage) (any, string) {
	if session && s == nil {
		return nil, "session session:00000000-0000-0000-0000-000000000000 not found (status=404 code=not_found)"
	}
	switch method {
	case "session.create":
		return f.create(payload)
	case "session.view":
		return f.view(s), ""
	case "session.list_blocks":
		return f.listBlocks(s), ""
	case "session.new_window":
		return f.newWindow(s, payload)
	case "session.new_split":
		return f.newSplit(s, payload)
	case "session.set_block_label":
		return f.setLabel(s, payload)
	case "block.close":
		return f.closeBlock(s, payload)
	case "session.close_window":
		return f.closeWindow(s, payload)
	}
	if strings.HasPrefix(method, "com.superlogical.terminal.") {
		return f.blockMethod(s, method, payload)
	}
	return nil, fmt.Sprintf("netapi: no handler for method %q (status=404 code=method_not_found)", method)
}

// strict decodes a payload as Rex validates it: no field it does not know.
func strict(payload json.RawMessage, v any) string {
	d := json.NewDecoder(bytes.NewReader(payload))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return "input: validating: " + err.Error() + " (status=400 code=bad_request)"
	}
	return ""
}

type frLayout struct {
	Block struct {
		Flavor  string `json:"flavor"`
		Options *struct {
			Cwd string            `json:"cwd"`
			Env map[string]string `json:"env"`
		} `json:"options"`
	} `json:"block"`
}

func (f *fakeRex) blockOf(l frLayout) (*frBlock, string) {
	if l.Block.Flavor != "com.superlogical.terminal.shell" {
		return nil, fmt.Sprintf("unknown flavor %q (status=400 code=bad_request)", l.Block.Flavor)
	}
	var cwd string
	var env map[string]string
	if o := l.Block.Options; o != nil {
		cwd, env = o.Cwd, o.Env
	}
	return f.newBlock(cwd, env), ""
}

func (f *fakeRex) newWindowOf(label string, l frLayout) (*frWindow, string) {
	b, err := f.blockOf(l)
	if err != "" {
		return nil, err
	}
	w := &frWindow{id: f.id("window"), label: label, blocks: []*frBlock{b}}
	if w.label == "" {
		w.label = "Window " + w.id[len(w.id)-8:]
	}
	return w, ""
}

func (f *fakeRex) create(payload json.RawMessage) (any, string) {
	var p struct {
		Label   string `json:"label"`
		Windows []struct {
			Label  string   `json:"window_label"`
			Layout frLayout `json:"layout"`
		} `json:"initial_windows"`
	}
	if err := strict(payload, &p); err != "" {
		return nil, err
	}
	s := &frSession{id: f.id("session"), label: p.Label}
	made := []any{}
	for _, iw := range p.Windows {
		w, err := f.newWindowOf(iw.Label, iw.Layout)
		if err != "" {
			return nil, err
		}
		s.windows = append(s.windows, w)
		made = append(made, map[string]any{"window_id": w.id, "block_ids": []any{w.blocks[0].id}, "revision": f.bump()})
	}
	f.sessions = append(f.sessions, s)
	return map[string]any{"session_id": s.id, "initial_windows": made}, ""
}

func (f *fakeRex) bump() int {
	f.revision++
	return f.revision
}

func (f *fakeRex) view(s *frSession) any {
	v := map[string]any{"revision": f.revision, "session_id": s.id, "label": s.label}
	if len(s.windows) == 0 {
		return v
	}
	windows := []any{}
	for _, w := range s.windows {
		blocks := []any{}
		for _, b := range w.blocks {
			blocks = append(blocks, map[string]any{"block_id": b.id, "label": b.label, "creator_name": "com.superlogical.terminal",
				"flavor": "com.superlogical.terminal.shell", "host_id": "315579f8-8cc6-41f6-bcf2-290e93042873"})
		}
		windows = append(windows, map[string]any{"window_id": w.id, "label": w.label, "focused_block_id": w.blocks[0].id,
			"layers": []any{map[string]any{"layer_id": "layer:" + w.id[len("window:"):], "kind": "tiled", "bounds": []any{0, 0, 1, 1},
				"layout": layoutOf(w.blocks), "blocks": blocks}}})
	}
	v["active_window_id"] = s.windows[0].id
	v["windows"] = windows
	return v
}

func layoutOf(blocks []*frBlock) any {
	if len(blocks) == 1 {
		return map[string]any{"rect": []any{0, 0, 1, 1}, "block_id": blocks[0].id}
	}
	return map[string]any{"rect": []any{0, 0, 1, 1}, "split": map[string]any{"split_id": "split:" + blocks[1].id[len("block:"):],
		"direction": "vertical", "ratio": 0.5, "before": layoutOf(blocks[:1]), "after": layoutOf(blocks[1:])}}
}

func (f *fakeRex) listBlocks(s *frSession) any {
	blocks := []any{}
	for _, w := range s.windows {
		for _, b := range w.blocks {
			blocks = append(blocks, map[string]any{"block_id": b.id, "label": b.label, "creator_name": "com.superlogical.terminal",
				"flavor": "com.superlogical.terminal.shell", "host_id": "315579f8-8cc6-41f6-bcf2-290e93042873",
				"placement": "placed", "window_id": w.id})
		}
	}
	return map[string]any{"blocks": blocks}
}

func (f *fakeRex) newWindow(s *frSession, payload json.RawMessage) (any, string) {
	var p struct {
		SessionID string   `json:"session_id"`
		Label     string   `json:"window_label"`
		Focus     bool     `json:"focus"`
		Layout    frLayout `json:"layout"`
	}
	if err := strict(payload, &p); err != "" {
		return nil, err
	}
	w, err := f.newWindowOf(p.Label, p.Layout)
	if err != "" {
		return nil, err
	}
	s.windows = append(s.windows, w)
	return map[string]any{"block_ids": []any{w.blocks[0].id}, "revision": f.bump(), "window_id": w.id}, ""
}

// find is block id of session s, and its window.
func find(s *frSession, id string) (*frWindow, int) {
	for _, w := range s.windows {
		for i, b := range w.blocks {
			if b.id == id {
				return w, i
			}
		}
	}
	return nil, -1
}

func (f *fakeRex) newSplit(s *frSession, payload json.RawMessage) (any, string) {
	var p struct {
		SessionID string   `json:"session_id"`
		Anchor    string   `json:"anchor_id"`
		Direction string   `json:"direction"`
		Side      string   `json:"side"`
		Focus     bool     `json:"focus"`
		Layout    frLayout `json:"layout"`
	}
	if err := strict(payload, &p); err != "" {
		return nil, err
	}
	if p.Direction != "horizontal" && p.Direction != "vertical" || p.Side != "before" && p.Side != "after" {
		return nil, "input: validating: direction or side (status=400 code=bad_request)"
	}
	w, i := find(s, p.Anchor)
	if w == nil {
		return nil, fmt.Sprintf("block %s not found in any window (status=404 code=not_found)", p.Anchor)
	}
	b, err := f.blockOf(p.Layout)
	if err != "" {
		return nil, err
	}
	w.blocks = slices.Insert(w.blocks, i+1, b)
	return map[string]any{"anchor_id": p.Anchor, "block_ids": []any{b.id}, "revision": f.bump(),
		"split_ids": []any{"split:" + b.id[len("block:"):]}}, ""
}

func (f *fakeRex) setLabel(s *frSession, payload json.RawMessage) (any, string) {
	var p struct {
		SessionID string `json:"session_id"`
		BlockID   string `json:"block_id"`
		Label     string `json:"label"`
	}
	if err := strict(payload, &p); err != "" {
		return nil, err
	}
	w, i := find(s, p.BlockID)
	if w == nil {
		return nil, "block not found (status=404 code=not_found)"
	}
	for _, r := range p.Label {
		if unicode.IsControl(r) {
			return nil, fmt.Sprintf("input: validating: label contains control character U+%04X (status=400 code=bad_request)", r)
		}
	}
	if utf8.RuneCountInString(p.Label) > 128 {
		return nil, "input: validating: label is longer than 128 characters (status=400 code=bad_request)"
	}
	b := w.blocks[i]
	b.label = strings.TrimSpace(p.Label)
	if b.label == "" {
		b.label = "Block " + b.id[len(b.id)-8:]
	}
	return map[string]any{"revision": f.bump()}, ""
}

func (f *fakeRex) closeBlock(s *frSession, payload json.RawMessage) (any, string) {
	var p struct {
		SessionID string `json:"session_id"`
		BlockID   string `json:"block_id"`
	}
	if err := strict(payload, &p); err != "" {
		return nil, err
	}
	w, i := find(s, p.BlockID)
	if w == nil {
		return nil, fmt.Sprintf("block not found: %s (status=404 code=not_found)", p.BlockID)
	}
	w.blocks = slices.Delete(w.blocks, i, i+1)
	if len(w.blocks) == 0 { // a window closes with its last block; the session stays
		s.windows = slices.DeleteFunc(s.windows, func(x *frWindow) bool { return x == w })
	}
	return map[string]any{"block_id": p.BlockID, "revision": f.bump()}, ""
}

func (f *fakeRex) closeWindow(s *frSession, payload json.RawMessage) (any, string) {
	var p struct {
		SessionID string `json:"session_id"`
		WindowID  string `json:"window_id"`
	}
	if err := strict(payload, &p); err != "" {
		return nil, err
	}
	i := slices.IndexFunc(s.windows, func(w *frWindow) bool { return w.id == p.WindowID })
	if i < 0 {
		return nil, fmt.Sprintf("window %s not found (status=404 code=not_found)", p.WindowID)
	}
	s.windows = slices.Delete(s.windows, i, i+1)
	return map[string]any{"revision": f.bump()}, ""
}

func (f *fakeRex) blockMethod(s *frSession, method string, payload json.RawMessage) (any, string) {
	var p struct {
		SessionID string         `json:"session_id"`
		BlockID   string         `json:"block_id"`
		Args      map[string]any `json:"args"`
	}
	if err := strict(payload, &p); err != "" {
		return nil, err
	}
	w, i := find(s, p.BlockID)
	if w == nil {
		return nil, fmt.Sprintf("block not found: %s (status=404 code=not_found)", p.BlockID)
	}
	b := w.blocks[i]
	switch strings.TrimPrefix(method, "com.superlogical.terminal.") {
	case "program_status":
		return f.statusOf(b), ""
	case "process":
		return f.processOf(b), ""
	case "title":
		return map[string]any{"title": ""}, ""
	case "size":
		return map[string]any{"columns": fakeCols, "rows": fakeRows, "cell_width_px": 8, "cell_height_px": 16, "owner": nil,
			"desired": []any{}}, ""
	}
	return nil, fmt.Sprintf("netapi: no handler for method %q (status=404 code=method_not_found)", method)
}

func (f *fakeRex) statusOf(b *frBlock) any {
	records := []any{}
	for _, r := range b.records {
		records = append(records, r)
	}
	return map[string]any{"records": records}
}

// processOf is the process call's answer: Linux's shape (the shell is the
// child; the ancestors are left out while the shell is the foreground), or
// macOS's (the child is login, the shell under it).
func (f *fakeRex) processOf(b *frBlock) any {
	shellName := "bash"
	if f.mac {
		shellName = "zsh"
	}
	shell := map[string]any{"pid": b.shell, "user_id": 501, "user": "alice", "name": shellName, "path": "/bin/" + shellName,
		"invoked_path": "/bin/" + shellName, "argv0": "-" + shellName, "cwd": b.cwd}
	child, ancestors := shell, []any{shell}
	if f.mac {
		login := map[string]any{"pid": b.login, "user_id": 0, "user": "root", "name": "login", "path": "/usr/bin/login"}
		child, ancestors = login, []any{shell, login}
	}
	out := map[string]any{"last_exit": nil, "child": child, "home": "/home/alice"}
	if b.fg == nil {
		out["foreground"] = shell
		if f.mac {
			out["ancestors"] = ancestors[1:]
		}
		return out
	}
	fg := map[string]any{"pid": b.fg.PID, "user_id": 501, "user": "alice", "name": b.fg.Name, "cwd": cmpOr(b.fg.Cwd, b.cwd)}
	if len(b.fg.Argv) > 0 {
		fg["argv0"] = b.fg.Argv[0]
	}
	out["foreground"], out["ancestors"] = fg, ancestors
	return out
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// lua is v as Rex's Lua answers spell it: an empty array is {}, a null is
// left out.
func lua(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			if e != nil {
				out[k] = lua(e)
			}
		}
		return out
	case []any:
		if len(x) == 0 {
			return map[string]any{}
		}
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = lua(e)
		}
		return out
	}
	return v
}

// rowsOf are the block's rows: its lines, wrapped at fakeCols unless
// unwrap.
func rowsOf(b *frBlock, unwrap bool) []string {
	var rows []string
	for _, l := range b.lines {
		r := []rune(l)
		for !unwrap && len(r) > fakeCols {
			rows = append(rows, string(r[:fakeCols]))
			r = r[fakeCols:]
		}
		rows = append(rows, string(r))
	}
	return rows
}

// capture is `rex capture`: the text format (trailing blank rows left out)
// or vt (every row of the screen, blank ones too, joined by CRLF).
func (f *fakeRex) capture(flags map[string]string) ([]byte, int, string) {
	b, code, msg := f.target(flags)
	if code != 0 {
		return nil, code, msg
	}
	rows := rowsOf(b, flags["--unwrap"] != "")
	switch flags["--format"] {
	case "", "text":
		return []byte(strings.Join(rows, "\n")), 0, ""
	case "vt":
		for len(rows) < fakeRows {
			rows = append(rows, "")
		}
		return []byte(strings.Join(rows, "\r\n")), 0, ""
	}
	return nil, 2, fmt.Sprintf("Error: invalid format %q", flags["--format"])
}

// send is `rex send`: stdin's bytes, exactly. Typed shows a line ended by a
// carriage return as "run:<line>", else each character as "key:<c>".
func (f *fakeRex) send(flags map[string]string, stdin []byte) (int, string) {
	b, code, msg := f.target(flags)
	if code != 0 {
		return code, msg
	}
	s := string(stdin)
	if line, ok := strings.CutSuffix(s, "\r"); ok && !strings.ContainsAny(line, "\r\n") {
		b.typed = append(b.typed, "run:"+line)
		return 0, ""
	}
	for _, r := range s {
		b.typed = append(b.typed, "key:"+string(r))
	}
	return 0, ""
}

// rexKeys are the named keys send-key takes (as magnum spells them).
var rexKeys = map[string]string{"escape": "esc", "esc": "esc", "enter": "enter", "up": "up", "down": "down", "left": "left",
	"right": "right", "tab": "tab", "backspace": "backspace", "space": "space"}

// sendKey is `rex send-key`: every key is checked before any is sent; a
// printable key is read on a US keyboard, so Y comes as y and ? is no key.
func (f *fakeRex) sendKey(flags map[string]string, keys []string) (int, string) {
	b, code, msg := f.target(flags)
	if code != 0 {
		return code, msg
	}
	if len(keys) == 0 {
		return 2, "Error: requires at least 1 arg(s), only received 0"
	}
	typed := make([]string, 0, len(keys))
	for _, k := range keys {
		name, ok := rexKeys[strings.ToLower(k)]
		switch {
		case k == "ctrl+i" || k == "ctrl+m": // Rex 1.0.1 types nothing for them (probed)
			continue
		case ok:
		case len(k) == 6 && strings.HasPrefix(k, "ctrl+") && k[5] >= 'a' && k[5] <= 'z':
			name = k
		case len(k) == 1 && (k[0] >= 'a' && k[0] <= 'z' || k[0] >= 'A' && k[0] <= 'Z' || k[0] >= '0' && k[0] <= '9' || k[0] == '/'):
			name = strings.ToLower(k)
		default:
			return 2, fmt.Sprintf("Error: invalid key %q: unknown key %q", k, k)
		}
		typed = append(typed, "key:"+name)
	}
	b.typed = append(b.typed, typed...)
	return 0, ""
}

// pane is the block of id in any session.
func (f *fakeRex) pane(id string) *frBlock {
	for _, s := range f.sessions {
		if w, i := find(s, id); w != nil {
			return w.blocks[i]
		}
	}
	panic("fakeRex: no block " + id)
}

func (f *fakeRex) print(pane, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.pane(pane)
	b.lines = append(b.lines, strings.Split(text, "\n")...)
}

func (f *fakeRex) setForeground(pane string, procs ...terminal.Proc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.pane(pane)
	b.fg = nil
	if len(procs) > 0 {
		b.fg = &procs[0]
	}
}

func (f *fakeRex) typedInto(pane string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.pane(pane).typed)
}

func (f *fakeRex) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
}

// restart starts the server again on its state: every session, window and
// block with its id and label, and a fresh shell in each block.
func (f *fakeRex) restart() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = false
	for _, s := range f.sessions {
		for _, w := range s.windows {
			for _, b := range w.blocks {
				b.lines, b.records, b.fg, b.typed = nil, nil, nil, nil
				f.startShell(b)
			}
		}
	}
}

// block has the pane's program report itself blocked (OSC 7501), with no
// kind.
func (f *fakeRex) block(pane string) {
	f.setRecord(pane, map[string]any{"state": "blocked"})
}

// setRecord sets the pane's anonymous OSC 7501 record to rec, with the app
// and the fields Rex adds.
func (f *fakeRex) setRecord(pane string, rec map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.pane(pane)
	full := map[string]any{"app": "fakeagent", "effective_app": "fakeagent", "updated_at": "2026-12-04T10:00:00.000000000Z",
		"owner": map[string]any{"pid": b.shell, "name": "bash"}}
	maps.Copy(full, rec)
	b.records = slices.DeleteFunc(b.records, func(r map[string]any) bool { return r["id"] == full["id"] })
	b.records = append(b.records, full)
}

// commands are the rex commands run so far, each as its arguments after the
// socket, a script as <batch> or <list>.
func (f *fakeRex) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.runs))
	for _, r := range f.runs {
		args := slices.Clone(r.args[min(2, len(r.args)):])
		for i, a := range args {
			switch a {
			case rexterm.BatchScript:
				args[i] = "<batch>"
			case rexterm.ListScript:
				args[i] = "<list>"
			}
		}
		out = append(out, strings.Join(args, " "))
	}
	return out
}

// lastStdin is the last run's standard input.
func (f *fakeRex) lastStdin() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs[len(f.runs)-1].stdin
}

// reset forgets the runs so far.
func (f *fakeRex) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = nil
}
