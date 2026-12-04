package hcterm_test

import (
	"bufio"
	"encoding/json"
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
	generation int // the protocol generation the core speaks: hc 0.1.23's 1
	next       int
	pid        int
	terms      []*fakeTerm
	reqs       []fakeReq // the requests but hellos
	hellos     []fakeReq
	fails      map[string]fakeAnswer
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
	fg                 []terminal.Proc
	lines              []string
	dropped            int
	typed              []string
}

// fakeReq is one request the core was sent.
type fakeReq struct {
	Method string
	Params map[string]any
}

// fakeAnswer is what a method answers while it fails (fail): a raw answer
// line, no answer until the client goes (hang), the connection closed with
// no answer (drop), or its true answer and then the core stopped (stopAfter).
// With once, the method fails for its next request alone.
type fakeAnswer struct {
	line                        string
	hang, drop, stopAfter, once bool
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
	f := &fakeCore{t: t, path: filepath.Join(dir, "reviews.sock"), generation: 1, pid: 4100, fails: map[string]fakeAnswer{}}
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

// backend is the adapter on space of the fake core.
func (f *fakeCore) backend(space string) *hcterm.Backend {
	f.t.Helper()
	b, err := hcterm.New(terminal.Endpoint{Name: space, Socket: f.path})
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}

// harness is the adapter on space reviews as the contract suite drives it.
// Restart is the core's own restart (hc server restart), which keeps the
// programs; after Stop (hc server stop) it starts the core again.
func (f *fakeCore) harness() terminaltest.Harness {
	return terminaltest.Harness{
		Backend: f.backend("reviews"), Rows: fakeRows,
		Print: f.print, SetForeground: f.setForeground, Typed: f.typed, Stop: f.stop, Restart: f.restart,
		Block:  func(addr string) { f.setStatus(addr, map[string]any{"app": "claude", "state": "blocked"}) },
		NoSend: true,
	}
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
		if failing && fail.once {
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
		}
		f.mu.Lock()
		result, herr := f.handle(req.Method, req.Params)
		if failing && fail.stopAfter {
			f.stopLocked()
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
	return map[string]any{"core": map[string]any{"id": "a1d33657636bf2d43a9751c4270ab92a", "name": "example"}, "features": []string{},
		"framed": false, "generation": f.generation, "keeps_running_after_logout": nil, "logout_linger_user": nil,
		"methods": []string{"hello", "terminal.run", "terminal.list", "terminal.get"}, "version": "0.1.23"}, nil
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
	f.pid++
	t := &fakeTerm{address: addr, cwd: cwd, argv: []string{"/bin/zsh", "-l"}, pid: f.pid, state: "live",
		labels: strMap(p["labels"])}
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

// read is the screen, its last fakeRows lines, and lines more above it.
func (f *fakeCore) read(t *fakeTerm, p map[string]any) (any, map[string]any) {
	lines, _ := p["lines"].(float64)
	n, how := min(len(t.lines), fakeRows), "screen"
	if lines > 0 {
		n, how = min(len(t.lines), fakeRows+int(lines)), "history"
	}
	complete := n == fakeRows+int(lines) || t.dropped == 0
	return map[string]any{"complete": complete, "how": how, "text": strings.Join(t.lines[len(t.lines)-n:], "\n")}, nil
}

func (f *fakeCore) send(t *fakeTerm, p map[string]any) (any, map[string]any) {
	if t.state != "live" {
		return nil, finished(t)
	}
	if t.status["state"] == "blocked" {
		why, _ := t.status["kind"].(string)
		if why == "" {
			why = "waiting"
		}
		return nil, hcErr(-32000, "blocked", fmt.Sprintf("typing would answer its dialog; read its screen first (hc read %s), or --force", t.address),
			fmt.Sprintf("%s is blocked (%s)", t.address, why))
	}
	text, _ := p["text"].(string)
	t.typed = append(t.typed, "run:"+text)
	if t.status == nil {
		return map[string]any{"started": nil, "status": nil, "turn": 0}, nil
	}
	return map[string]any{"started": false, "status": t.status["state"], "turn": 0}, nil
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
	return map[string]any{"status": t.status["state"], "turn": 0}, nil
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
		"address": t.address, "argv": t.argv, "cols": 200, "created_ms": 1796353881149, "cwd": t.cwd,
		"die_with_parent": false, "exit_code": nil, "finished_ms": nil, "identity": "ghostty 1.3.2-dev",
		"keep": t.keep, "labels": maps.Clone(t.labels), "name": nil, "notify": true, "parent": nil, "pid": t.pid,
		"reason": nil, "reported": t.status != nil, "rm": false, "rows": fakeRows, "screen": "exact", "signal": nil,
		"state": t.state, "status": t.status, "status_ms": nil, "template": nil,
		"title": "alice@example: " + t.cwd, "turn": 0,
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
	t.lines = append(t.lines, strings.Split(strings.TrimSuffix(text, "\n"), "\n")...)
	if over := len(t.lines) - fakeHistory; over > 0 {
		t.lines, t.dropped = slices.Clone(t.lines[over:]), t.dropped+over
	}
}

// setForeground runs procs in the terminal's foreground, the first leading
// its process group; none makes its shell the foreground again.
func (f *fakeCore) setForeground(addr string, procs ...terminal.Proc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.term(addr).fg = slices.Clone(procs)
}

// setStatus has the terminal's program report status (OSC 7501); nil clears
// it.
func (f *fakeCore) setStatus(addr string, status map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.term(addr).status = status
}

// exit has the terminal's program exit on its own.
func (f *fakeCore) exit(addr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.term(addr)
	t.state, t.reason, t.fg, t.status = "finished", "exited", nil, nil
}

// typed is what send ("run:<text>") and keys ("key:<key>") typed into the
// terminal, in order.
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
