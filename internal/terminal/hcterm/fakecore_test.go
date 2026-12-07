package hcterm_test

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// fakeRows is a fake terminal's screen: hc's headless size, 120 rows.
const fakeRows = 120

// fakeHistory is how many lines a fake terminal keeps, screen and history
// together: about what hc 0.1.23 keeps (hc-linux-probe.md, section 5).
const fakeHistory = 2800

// fakeCore is an in-memory herdr-core on a Unix socket: the methods the
// adapter calls, each answering with a record or an error shaped as hc
// 0.1.23 answers (copied from hc-linux-probe.md and from the answers of a
// live core to the same requests). Like the core it answers each line of a
// connection: the adapter sends a hello and then one request, and a request
// on a connection that said no hello first fails the test.
type fakeCore struct {
	t    *testing.T
	path string

	mu         sync.Mutex
	ln         *net.UnixListener
	running    bool
	generation int    // the protocol generation the core speaks: hc 0.1.23's 1
	id         string // the core's id (hello's core.id), new only when its state is wiped
	clock      int64  // the core's clock in ms, a step on at each status that changes
	next       int
	pid        int
	terms      []*fakeTerm
	reqs       []fakeReq // the requests but hellos
	hellos     []fakeReq
	fails      map[string]fakeAnswer
	dead       map[int]bool // pids whose process ended while the core still names them (die)
	looks      []fakeLook   // the looks of the adapter's Sends at a foreground (look)
	afterLook  func()       // runs after each look (onLook)
	helloSays  helloAnswer  // the hello's methods and features (answerHello)
	// afterAnswer runs, with mu held, after the core answered a request of
	// its method (onAnswer): what happens at the core between two calls.
	afterAnswer map[string]func()
}

// onAnswer has fn run, with f.mu held, right after the core answered each
// request of method: what happens at the core between that call and the
// next one of the adapter.
func (f *fakeCore) onAnswer(method string, fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.afterAnswer == nil {
		f.afterAnswer = map[string]func(){}
	}
	f.afterAnswer[method] = fn
}

// fakeLook is one look of a Send at a terminal's foreground: the shell's
// pid, the foreground leader's and its name.
type fakeLook struct {
	shell, fg int
	name      string
}

// fakeTerm is one terminal of the fake core.
type fakeTerm struct {
	address, name, cwd string
	argv               []string
	labels             map[string]string
	pid                int
	keep               bool
	state, reason      string
	status             map[string]any
	statusMS           int64 // when the status's word last changed; 0: it never said
	turn               uint64
	fg                 []terminal.Proc
	lines              []string
	onScreen           int // the last lines that are on the screen, at most fakeRows: fewer after a clear
	dropped            int
	typed              []string
	cols, rows         int // the size terminal.run started it at: hc's headless 200x120 with none asked
}

// fakeReq is one request the core was sent.
type fakeReq struct {
	Method string
	Params map[string]any
}

// fakeAnswer is what a method answers while it fails (fail): a raw answer
// line, no answer until the client goes (hang), the connection closed with
// no answer (drop), its true answer and then the core stopped (stopAfter),
// or its true answer after a wait (delay). With once, the method fails for
// its next request alone; with skip, only after that many more true answers.
type fakeAnswer struct {
	line                        string
	hang, drop, stopAfter, once bool
	delay                       time.Duration
	skip                        int
}

// shortTempDir is a folder for a socket, removed when the test ends.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hc") //nolint:usetesting // t.TempDir's path is too long for a Unix socket's (104 bytes on macOS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// newFakeCore is a running fake core with no terminal.
func newFakeCore(t *testing.T) *fakeCore {
	t.Helper()
	dir := shortTempDir(t)
	f := &fakeCore{t: t, path: filepath.Join(dir, "reviews.sock"), generation: 1, id: "a1d33657636bf2d43a9751c4270ab92a",
		clock: 1796365295038, pid: 4100, fails: map[string]fakeAnswer{}, dead: map[int]bool{}, helloSays: fullHello}
	t.Cleanup(func() { // before the folder's removal: cleanups run last first
		f.mu.Lock()
		f.stopLocked()
		f.mu.Unlock()
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listenLocked()
	return f
}

// backend is the adapter on space of the fake core, its Sends' looks at a
// foreground made at the fake core (look) in place of ps.
func (f *fakeCore) backend(space string) *hcterm.Backend {
	f.t.Helper()
	b, err := hcterm.New(terminal.Endpoint{Name: space, Socket: f.path})
	if err != nil {
		f.t.Fatal(err)
	}
	hcterm.SetForegroundCheck(b, f.look)
	return b
}

// look is the fake core's machine as ps would show it to a Send's look at a
// terminal's foreground: fg runs, named name, as the foreground of the live
// terminal whose shell is shell, unless its process ended (die).
func (f *fakeCore) look(_ context.Context, shell, fg int, name string) error {
	f.mu.Lock()
	f.looks = append(f.looks, fakeLook{shell, fg, name})
	err, after := f.lookLocked(shell, fg, name), f.afterLook
	f.mu.Unlock()
	if after != nil {
		after()
	}
	return err
}

// lookLocked is look's answer. f.mu is held.
func (f *fakeCore) lookLocked(shell, fg int, name string) error {
	if f.dead[fg] {
		return errors.New("no process runs with that pid now")
	}
	for _, t := range f.terms {
		if t.state == "live" && t.pid == shell && len(t.fg) > 0 && t.fg[0].PID == fg {
			if t.fg[0].Name != name {
				return fmt.Errorf("the process with that pid is %q now", t.fg[0].Name)
			}
			return nil
		}
	}
	return fmt.Errorf("the terminal's foreground is not process group %d", fg)
}

// onLook has fn run after each look, before the Send goes on: what the
// program does between the look and the send.
func (f *fakeCore) onLook(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.afterLook = fn
}

// die has the program in the terminal's foreground end while the core has
// not sampled the foreground again: the record still names it, with its
// status, but its process no longer runs.
func (f *fakeCore) die(addr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.term(addr)
	if len(t.fg) == 0 {
		f.t.Fatalf("fake core: %s runs no program to end", addr)
	}
	f.dead[t.fg[0].PID] = true
}

// lookedAt are the looks at a foreground since the core started.
func (f *fakeCore) lookedAt() []fakeLook {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.looks)
}

// harness is the adapter on space reviews as the contract suite drives it.
// Restart is the core's own restart (hc server restart), which keeps the
// programs; after Stop (hc server stop) it starts the core again. Typed is
// in the suite's words (suiteTyped), Report a program's OSC 7501 report and
// End its shell's exit.
func (f *fakeCore) harness() terminaltest.Harness {
	return terminaltest.Harness{
		Backend: f.backend("reviews"), Rows: fakeRows,
		Print: f.print, SetForeground: f.setForeground, Stop: f.stop, Restart: f.restart,
		Typed: func(addr string) []string { return suiteTyped(f.typed(addr)) },
		Block: func(addr string) { f.setStatus(addr, map[string]any{"app": "claude", "state": "blocked"}) },
		Report: func(addr string, st terminal.Status) {
			f.setStatus(addr, map[string]any{"app": "claude", "state": string(st)})
		},
		End: f.exit,
	}
}

// suiteTyped is what the core typed in the contract suite's words: a paste
// of one line and the Enter after it are the run of that line ("run:<line>"),
// any other paste stays Send's ("paste:<text>"), and a key stays a key. hc
// types Run's line as it types Send's text (terminal.send: a paste, then
// Enter), so the two are the same bytes and only the line's own shape tells
// them apart.
func suiteTyped(typed []string) []string {
	var out []string
	for i := 0; i < len(typed); i++ {
		text, paste := strings.CutPrefix(typed[i], "paste:")
		if paste && !strings.Contains(text, "\n") && i+1 < len(typed) && typed[i+1] == "key:enter" {
			out = append(out, "run:"+text)
			i++
			continue
		}
		out = append(out, typed[i])
	}
	return out
}

func (f *fakeCore) listenLocked() {
	ln, err := net.Listen("unix", f.path)
	if err != nil {
		f.t.Fatalf("fake core: listen: %v", err)
	}
	f.ln, f.running = ln.(*net.UnixListener), true
	go f.serve(f.ln)
}

// stopLocked closes the socket and removes its file, as the core does when
// it stops.
func (f *fakeCore) stopLocked() {
	if f.running {
		f.ln.Close()
		f.running = false
	}
}

func (f *fakeCore) serve(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go f.serveConn(conn)
	}
}

func (f *fakeCore) serveConn(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	saidHello := false
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			f.t.Errorf("fake core: a request that is no JSON (%d bytes)", len(line))
			return
		}
		f.mu.Lock()
		if req.Method == "hello" {
			f.hellos = append(f.hellos, fakeReq{Method: req.Method, Params: req.Params})
			saidHello = true
		} else {
			if !saidHello {
				f.t.Errorf("fake core: %s on a connection that said no hello first", req.Method)
			}
			f.reqs = append(f.reqs, fakeReq{Method: req.Method, Params: req.Params})
		}
		fail, failing := f.fails[req.Method]
		switch {
		case failing && fail.skip > 0:
			fail.skip--
			f.fails[req.Method], failing = fail, false
		case failing && fail.once:
			delete(f.fails, req.Method)
		}
		f.mu.Unlock()
		switch {
		case failing && fail.hang:
			io.Copy(io.Discard, conn) // until the client goes
			return
		case failing && fail.drop:
			return
		case failing && fail.line != "":
			fmt.Fprintf(conn, "%s\n", strings.Replace(fail.line, `"id":1,`, `"id":`+string(req.ID)+",", 1))
			continue
		case failing && fail.delay > 0:
			time.Sleep(fail.delay)
		}
		f.mu.Lock()
		result, herr := f.handle(req.Method, req.Params)
		if failing && fail.stopAfter {
			f.stopLocked()
		}
		if fn := f.afterAnswer[req.Method]; fn != nil {
			fn()
		}
		f.mu.Unlock()
		answer := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if herr != nil {
			answer["error"] = herr
		} else {
			answer["result"] = result
		}
		b, err := json.Marshal(answer)
		if err != nil {
			f.t.Errorf("fake core: %v", err)
			return
		}
		conn.Write(append(b, '\n'))
	}
}

// hcErr is an error answer as hc gives it.
func hcErr(code int, kind, hint, msg string) map[string]any {
	return map[string]any{"code": code, "data": map[string]any{"hint": hint, "kind": kind}, "message": msg}
}

func notFound(name string) map[string]any {
	return hcErr(-32000, "not_found", "see `hc ls --all`", fmt.Sprintf("no terminal %q", name))
}

// handle answers one request. f.mu is held.
func (f *fakeCore) handle(method string, p map[string]any) (any, map[string]any) {
	switch method {
	case "hello":
		return f.hello(p)
	case "terminal.run":
		return f.run(p)
	case "terminal.list":
		return f.list(p), nil
	}
	m, ok := map[string]func(*fakeTerm, map[string]any) (any, map[string]any){
		"terminal.get":   func(t *fakeTerm, _ map[string]any) (any, map[string]any) { return t.record(true), nil },
		"terminal.label": f.label,
		"terminal.read":  f.read,
		"terminal.send":  f.send,
		"terminal.keys":  f.keys,
		"terminal.kill":  f.kill,
		"terminal.rm":    f.rm,
	}[method]
	if !ok {
		return nil, hcErr(-32601, "unknown_method", "see `hc schema`", fmt.Sprintf("unknown method %q", method))
	}
	name, _ := p["terminal"].(string)
	t := f.find(name)
	if t == nil {
		return nil, notFound(name)
	}
	return m(t, p)
}

// hello is hc 0.1.23's handshake (probed): a generation other than the
// core's is refused with unsupported_generation, and the connection stays
// open; none asked is the core's.
func (f *fakeCore) hello(p map[string]any) (any, map[string]any) {
	if g, ok := p["generation"].(float64); ok && int(g) != f.generation {
		return nil, hcErr(-32000, "unsupported_generation", fmt.Sprintf("this core speaks generation %d", f.generation),
			fmt.Sprintf("protocol generation %d not supported", int(g)))
	}
	return map[string]any{"core": map[string]any{"id": f.id, "name": "example"}, "features": f.helloSays.features,
		"framed": false, "generation": f.generation, "keeps_running_after_logout": nil, "logout_linger_user": nil,
		"methods": f.helloSays.methods, "version": "0.1.23"}, nil
}

// find is the terminal of an address, else the live one of that name: hc
// takes both.
func (f *fakeCore) find(name string) *fakeTerm {
	for _, t := range f.terms {
		if t.address == name {
			return t
		}
	}
	for _, t := range f.terms {
		if t.name != "" && t.name == name && t.state == "live" {
			return t
		}
	}
	return nil
}

// term is the terminal of address for a test's own helper, which a terminal
// the core does not have fails: the test named the wrong one.
func (f *fakeCore) term(addr string) *fakeTerm {
	f.t.Helper()
	t := f.find(addr)
	if t == nil || t.address != addr {
		f.t.Fatalf("fake core: no terminal %s", addr)
	}
	return t
}

func (f *fakeCore) run(p map[string]any) (any, map[string]any) {
	f.next++
	addr := "t" + strconv.Itoa(f.next)
	cwd, _ := p["cwd"].(string)
	if cwd == "" {
		cwd = "/home/alice"
	} else if _, err := os.Stat(cwd); err != nil {
		return nil, hcErr(-32000, "spawn_failed", "check the program name and cwd", `cannot start "/bin/zsh": No such file or directory (os error 2)`)
	}
	cols, rows := 200, fakeRows // hc's headless size, InitialSize left out
	if size, ok := p["size"]; ok && size != nil {
		s, _ := size.(map[string]any)
		c, _ := s["cols"].(float64)
		r, _ := s["rows"].(float64)
		if len(s) != 2 || c < 1 || c > 65535 || r < 1 || r > 65535 {
			return nil, hcErr(-32602, "invalid_params", "see `hc schema`", fmt.Sprintf("invalid size %v", size))
		}
		cols, rows = int(c), int(r)
	}
	f.pid++
	t := &fakeTerm{address: addr, cwd: cwd, argv: []string{"/bin/zsh", "-l"}, pid: f.pid, state: "live",
		labels: strMap(p["labels"]), cols: cols, rows: rows}
	t.name, _ = p["name"].(string)
	t.keep, _ = p["keep"].(bool)
	f.terms = append(f.terms, t)
	return t.record(false), nil
}

func (f *fakeCore) list(p map[string]any) any {
	all, _ := p["all"].(bool)
	filter := strMap(p["labels"])
	terms := []any{}
	hidden := 0
	for _, t := range f.terms {
		if !t.carries(filter) {
			continue
		}
		if t.state != "live" && !all {
			hidden++
			continue
		}
		terms = append(terms, t.record(true))
	}
	return map[string]any{"hidden_finished": hidden, "machines": []any{}, "terminals": terms}
}

func (f *fakeCore) label(t *fakeTerm, p map[string]any) (any, map[string]any) {
	for k, v := range strMap(p["labels"]) {
		if v == "" {
			delete(t.labels, k)
		} else {
			t.labels[k] = v
		}
	}
	return t.record(true), nil
}

// read is the lines of text on the screen (all fakeRows of a full screen,
// fewer after a clear), and lines more above it.
func (f *fakeCore) read(t *fakeTerm, p map[string]any) (any, map[string]any) {
	lines, _ := p["lines"].(float64)
	n, how := t.onScreen, "screen"
	if lines > 0 {
		n, how = min(len(t.lines), t.onScreen+int(lines)), "history"
	}
	complete := n == t.onScreen+int(lines) || t.dropped == 0
	return map[string]any{"complete": complete, "how": how, "text": strings.Join(t.lines[len(t.lines)-n:], "\n")}, nil
}

// send is hc 0.1.23's terminal.send (probed, and read in its source): an
// "if" other than idle or working is refused before anything else
// (invalid_params: its enum is IdleOrWorking, and "done" is no variant of it,
// probed 2026-12-05); a blocked program refuses it with nothing typed unless
// force; with an "if", a program whose status's word is another, or that
// reports none, refuses it with nothing typed (status_mismatch); else it
// pastes the text ("paste:<text>") and presses Enter ("key:enter", the byte
// terminal.keys' enter types) without a second look at the status.
func (f *fakeCore) send(t *fakeTerm, p map[string]any) (any, map[string]any) {
	if want, ok := p["if"]; ok && want != "idle" && want != "working" {
		return nil, hcErr(-32602, "invalid_params", "see `hc schema`", fmt.Sprintf("unknown variant `%v`, expected `idle` or `working`", want))
	}
	if t.state != "live" {
		return nil, finished(t)
	}
	word, _ := t.status["state"].(string)
	if force, _ := p["force"].(bool); word == "blocked" && !force {
		why, _ := t.status["kind"].(string)
		if why == "" {
			why = "waiting"
		}
		return nil, hcErr(-32000, "blocked", fmt.Sprintf("typing would answer its dialog; read its screen first (hc read %s), or --force", t.address),
			fmt.Sprintf("%s is blocked (%s)", t.address, why))
	}
	if want, ok := p["if"].(string); ok && word != want {
		if word == "" {
			word = "silent"
		}
		return nil, hcErr(-32000, "status_mismatch", "nothing was typed", fmt.Sprintf("%s is %s, not %s", t.address, word, want))
	}
	text, _ := p["text"].(string)
	t.typed = append(t.typed, "paste:"+text, "key:enter")
	if t.status == nil {
		return map[string]any{"started": nil, "status": nil, "turn": t.turn}, nil
	}
	return map[string]any{"started": false, "status": t.status["state"], "turn": t.turn}, nil
}

// hcNamed are the named keys hc 0.1.23 presses that magnum's vocabulary has.
var hcNamed = []string{"enter", "esc", "tab", "up", "down", "left", "right", "backspace"}

func (f *fakeCore) keys(t *fakeTerm, p map[string]any) (any, map[string]any) {
	raw, _ := p["keys"].([]any)
	var keys []string
	for _, k := range raw {
		s, _ := k.(string)
		ctrl := len(s) == len("ctrl+c") && strings.HasPrefix(s, "ctrl+") && s[5] >= 'a' && s[5] <= 'z'
		one := len(s) == 1 && strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789',-./;=[\\]`")
		if !ctrl && !one && !slices.Contains(hcNamed, s) {
			return nil, hcErr(-32602, "invalid_params", "see `hc schema`", fmt.Sprintf("unknown key %q (try enter, esc, up, ctrl+c, alt+x, f5, a)", s))
		}
		keys = append(keys, strings.ToLower(s)) // hc takes a capital as its key: "Y" types y
	}
	if t.state != "live" {
		return nil, finished(t)
	}
	for _, k := range keys {
		t.typed = append(t.typed, "key:"+k)
	}
	return map[string]any{"status": t.status["state"], "turn": t.turn}, nil
}

func (f *fakeCore) kill(t *fakeTerm, _ map[string]any) (any, map[string]any) {
	if t.state == "live" {
		t.state, t.reason, t.fg = "finished", "killed", nil
	}
	return t.record(true), nil
}

func (f *fakeCore) rm(t *fakeTerm, _ map[string]any) (any, map[string]any) {
	if t.state == "live" {
		return nil, hcErr(-32000, "live", "kill it first: hc kill "+t.address, t.address+" is still running")
	}
	f.terms = slices.DeleteFunc(f.terms, func(u *fakeTerm) bool { return u == t })
	return map[string]any{"removed": t.address}, nil
}

func finished(t *fakeTerm) map[string]any {
	return hcErr(-32000, "finished", "hc read "+t.address, t.address+" has finished")
}

// carries reports whether t has every label of filter.
func (t *fakeTerm) carries(filter map[string]string) bool {
	for k, v := range filter {
		if t.labels[k] != v {
			return false
		}
	}
	return true
}

// record is the terminal as terminal.get answers it: with its foreground
// once sampled (not in terminal.run's answer) and while it runs.
func (t *fakeTerm) record(sampled bool) map[string]any {
	r := map[string]any{
		"address": t.address, "argv": t.argv, "cols": cmp.Or(t.cols, 200), "created_ms": 1796353881149, "cwd": t.cwd,
		"die_with_parent": false, "exit_code": nil, "finished_ms": nil, "identity": "ghostty 1.3.2-dev",
		"keep": t.keep, "labels": maps.Clone(t.labels), "name": nil, "notify": true, "parent": nil, "pid": t.pid,
		"reason": nil, "reported": t.status != nil, "rm": false, "rows": cmp.Or(t.rows, fakeRows), "screen": "exact", "signal": nil,
		"state": t.state, "status": t.status, "status_ms": nil, "template": nil,
		"title": "alice@example: " + t.cwd, "turn": t.turn,
	}
	if t.statusMS != 0 {
		r["status_ms"] = t.statusMS
	}
	if t.name != "" {
		r["name"] = t.name
	}
	if t.pid == 0 {
		r["pid"] = nil
	}
	if t.state != "live" {
		r["reason"], r["finished_ms"], r["status"] = t.reason, 1796354142099, nil
		if t.reason == "exited" {
			r["exit_code"] = 0
		} else {
			r["signal"] = 1
		}
		return r
	}
	if sampled && t.pid != 0 {
		fg := map[string]any{"argv": t.argv, "cwd": t.cwd, "name": "zsh", "pid": t.pid}
		if len(t.fg) > 0 {
			lead := t.fg[0]
			fg = map[string]any{"argv": lead.Argv, "cwd": lead.Cwd, "name": lead.Name, "pid": lead.PID}
		}
		r["foreground"] = fg
	}
	return r
}

func strMap(v any) map[string]string {
	out := map[string]string{}
	m, _ := v.(map[string]any)
	for k, x := range m {
		out[k], _ = x.(string)
	}
	return out
}

// print has the terminal's program write text, a line at a time.
func (f *fakeCore) print(addr, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.term(addr)
	add := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	t.lines, t.onScreen = append(t.lines, add...), min(t.onScreen+len(add), fakeRows)
	if over := len(t.lines) - fakeHistory; over > 0 {
		t.lines, t.dropped = slices.Clone(t.lines[over:]), t.dropped+over
	}
}

// clear has the terminal's program clear its screen (ED2) as a terminal
// stricter than hc 0.1.23: what the screen held goes to the history, and the
// screen holds no text until the program writes more, so a read gets no
// history for the screen's blank rows. hc fills them from its history (the
// live test's clearedRead logs it); the fake holds Read to the stricter one.
func (f *fakeCore) clear(addr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.term(addr).onScreen = 0
}

// setForeground runs procs in the terminal's foreground, the first leading
// its process group; none makes its shell the foreground again, which clears
// the status its program reported, as hc 0.1.23's foreground watch does
// (foreground.rs; the fake at once, hc at its next sample).
func (f *fakeCore) setForeground(addr string, procs ...terminal.Proc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.term(addr)
	if len(procs) == 0 && len(t.fg) > 0 && t.status != nil {
		f.report(t, nil)
	}
	t.fg = slices.Clone(procs)
}

// setStatus has the terminal's program report status (OSC 7501); nil clears
// it.
func (f *fakeCore) setStatus(addr string, status map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.report(f.term(addr), status)
}

// report sets t's status as hc 0.1.23 keeps it (probed): status_ms moves, by
// the core's clock, only when the status's word changes (a report of the
// word it has already leaves it, a clear moves it), and the turn goes up
// each time the word leaves working (a clear too). The clock steps a
// millisecond on at each change, so no two changes share one. f.mu is held.
func (f *fakeCore) report(t *fakeTerm, status map[string]any) {
	was, now := t.status["state"], status["state"]
	if now != was {
		f.clock++
		t.statusMS = f.clock
	}
	if was == "working" && now != "working" {
		t.turn++
	}
	t.status = status
}

// exit has the terminal's program, its shell, exit on its own: the terminal
// is finished, as hc keeps it (its screen read, every input refused).
func (f *fakeCore) exit(addr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.term(addr)
	f.report(t, nil)
	t.state, t.reason, t.fg = "finished", "exited", nil
}

// typed is what send (its paste "paste:<text>", then its Enter "key:enter")
// and keys ("key:<key>") typed into the terminal, in order.
func (f *fakeCore) typed(addr string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t := f.find(addr); t != nil {
		return slices.Clone(t.typed)
	}
	return nil
}

// stop is hc server stop: the socket goes, every terminal's program ends,
// and a kept one waits for the next start.
func (f *fakeCore) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopLocked()
	for _, t := range f.terms {
		if t.state != "live" {
			continue
		}
		t.fg, t.status = nil, nil
		if t.keep {
			t.pid = 0
			continue
		}
		t.state, t.reason = "finished", "server_stop"
	}
}

// restart is hc server restart: the core starts again and every program
// keeps running (the holder keeps them). After stop it is hc server start: a
// kept terminal comes back as a fresh shell.
func (f *fakeCore) restart() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopLocked()
	for _, t := range f.terms {
		if t.state == "live" && t.pid == 0 {
			f.pid++
			t.pid = f.pid
		}
	}
	f.listenLocked()
}

// fail makes every later request of method answer as a says.
func (f *fakeCore) fail(method string, a fakeAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fails[method] = a
}

// requests are the requests sent since the last clearRequests.
func (f *fakeCore) requests() []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

func (f *fakeCore) clearRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs, f.hellos = nil, nil
}

// helloes are the hellos the core was sent since the last clearRequests.
func (f *fakeCore) helloes() []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.hellos)
}

// speak makes the core speak protocol generation g.
func (f *fakeCore) speak(g int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.generation = g
}

// wipe is a core whose state was wiped and that started again: a new id, no
// terminal, and addresses from t1 again.
func (f *fakeCore) wipe() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.id, f.terms, f.next = "5f0c2be1d8a9437e6b02c1f4a7d3e980", nil, 0
}

// runAs starts a terminal as someone else's client would: argv, labels and a
// name the adapter never gives.
func (f *fakeCore) runAs(name string, labels map[string]string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := map[string]any{"labels": anyMap(labels)}
	if name != "" {
		p["name"] = name
	}
	r, herr := f.run(p)
	if herr != nil {
		f.t.Fatalf("fake core: run: %v", herr)
	}
	return r.(map[string]any)["address"].(string)
}

func anyMap(m map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// helloAnswer is what the fake's hello says it has: its methods and its
// features.
type helloAnswer struct {
	methods, features []string
}

// fullHello is hc 0.1.23's hello (probed): its 9 features, and the first 32
// of its 36 methods (the probe's record of the answer was cut there).
var fullHello = helloAnswer{
	methods: []string{"hello", "server.status", "server.stop", "server.restart", "terminal.run", "templates.list", "terminal.list",
		"terminal.get", "terminal.kill", "terminal.rm", "terminal.keep", "terminal.label", "terminal.read", "terminal.attach",
		"terminal.send", "terminal.wait", "terminal.keys", "terminal.interrupt", "terminal.put", "terminal.put_begin",
		"terminal.put_chunk", "terminal.put_finish", "terminal.put_abort", "machine.exec", "file.read", "file.write", "file.edit",
		"doc.get", "doc.set", "events.subscribe", "machine.add", "machine.list"},
	features: []string{"framed", "attach", "events", "status", "shell", "resize_notifications", "automatic_input",
		"restart_environment", "put_chunks"},
}

// answerHello makes the core's hello say it has a's methods and features.
func (f *fakeCore) answerHello(a helloAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.helloSays = a
}
