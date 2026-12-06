package rexterm

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/terminal"
)

// runner runs the rex binary with args, stdin on its standard input, and
// returns what it wrote and how it exited. err is set only when rex did not
// run to its own exit: a startError when it never started (the context had
// ended, or exec could not run the binary), else why it ended (the
// context's error, or a signal's).
type runner func(ctx context.Context, stdin []byte, args []string) (out output, err error)

// output is one rex run: its standard output and error, and its exit status.
type output struct {
	stdout, stderr []byte
	exit           int
}

// execRunner runs bin with the environment env makes of magnum's own. The
// context kills rex (exec.CommandContext); a rex that exited on its own is
// its exit status, even when the context ended as it did: what it did is
// done.
func execRunner(bin string) runner {
	return func(ctx context.Context, stdin []byte, args []string) (output, error) {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = env(os.Environ())
		cmd.Stdin = bytes.NewReader(stdin)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		cmd.WaitDelay = 2 * time.Second
		err := cmd.Run()
		out := output{stdout: stdout.Bytes(), stderr: stderr.Bytes(), exit: -1}
		if cmd.ProcessState != nil {
			out.exit = cmd.ProcessState.ExitCode()
		}
		switch {
		case cmd.Process == nil: // exec started nothing: the context had ended, or the binary cannot run
			return out, notStarted(err)
		case out.exit >= 0:
			return out, nil
		case ctx.Err() != nil:
			return out, ctx.Err()
		}
		return out, err
	}
}

// env is magnum's environment without any REX_* variable (REX_SERVER,
// REX_SESSION or REX_BLOCK would retarget a call, REX_AUTOSTART start a
// server) and with REX_AUTOSTART=0: a call to a server that is not running
// fails instead of starting one.
func env(environ []string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		if !rexVar(kv) {
			out = append(out, kv)
		}
	}
	return append(out, EnvAutostart+"=0")
}

// cli runs `rex -S <socket> args...` and returns its standard output, or the
// error of a run that failed in its class. op names the call in the error.
func (b *Backend) cli(ctx context.Context, op string, stdin []byte, args ...string) ([]byte, error) {
	out, err := b.run(ctx, stdin, append([]string{"-S", b.ep.Socket}, args...))
	if err != nil {
		return nil, classify(&Error{Op: op, Exit: -1, err: err})
	}
	if out.exit != 0 {
		e := cliError(op, out)
		if e.sessionMissing() {
			b.forget(e.Target)
		}
		return nil, classify(e)
	}
	return out.stdout, nil
}

// blockCmd runs the block command cmd (send, send-key, capture) on block id
// in the endpoint's session, with stdin and the arguments rest, once more by
// the session's label when a learned id of an unbound backend names no
// session any more (retryByLabel): rex found no session, so the command did
// nothing.
func (b *Backend) blockCmd(ctx context.Context, cmd string, stdin []byte, id string, rest ...string) ([]byte, error) {
	in := func(s string) ([]byte, error) {
		return b.cli(ctx, cmd, stdin, append([]string{cmd, "-s", s, "-b", id}, rest...)...)
	}
	s := b.target()
	out, err := in(s)
	if b.retryByLabel(s, err) {
		out, err = in(b.ep.Name)
	}
	return out, err
}

// input is `rex send` of data to the block, data on stdin: Run's line and
// Enter, or Keys' printable characters.
func (b *Backend) input(ctx context.Context, id string, data []byte) error {
	_, err := b.blockCmd(ctx, "send", data, id)
	return inputErr(err)
}

// sendKeys is `rex send-key` of keys in Rex's spelling.
func (b *Backend) sendKeys(ctx context.Context, id string, names []string) error {
	_, err := b.blockCmd(ctx, "send-key", nil, id, names...)
	return inputErr(err)
}

// keyRun is a run of keys one rex call presses: named and control keys in
// Rex's spelling, or printable characters as text.
type keyRun struct {
	names []string
	text  string
}

// keyRuns splits keys into runs of named keys and runs of characters.
func keyRuns(keys []terminal.Key) []keyRun {
	var runs []keyRun
	for _, k := range keys {
		name, char := rexKey(k)
		last := len(runs) - 1
		switch {
		case char && last >= 0 && runs[last].text != "":
			runs[last].text += string(k)
		case char:
			runs = append(runs, keyRun{text: string(k)})
		case last >= 0 && runs[last].text == "":
			runs[last].names = append(runs[last].names, name)
		default:
			runs = append(runs, keyRun{names: []string{name}})
		}
	}
	return runs
}

// rexKey is k in Rex's key syntax, or char when k is one printable
// character, which `rex send` types as text. ctrl+i and ctrl+m are tab and
// enter, the keys a terminal sends their bytes for (09 and 0d): Rex 1.0.1's
// send-key types nothing for them (probed).
func rexKey(k terminal.Key) (name string, char bool) {
	switch k {
	case terminal.KeyEsc:
		return "escape", false
	case "ctrl+i":
		return "tab", false
	case "ctrl+m":
		return "enter", false
	}
	if utf8.RuneCountInString(string(k)) == 1 {
		return "", true
	}
	return string(k), false
}

// capture is `rex capture` of the block: text, or vt when vt is set, with
// soft wraps joined when unwrap is.
func (b *Backend) capture(ctx context.Context, id string, vt, unwrap bool) ([]byte, error) {
	var args []string
	if vt {
		args = append(args, "--format", "vt")
	}
	if unwrap {
		args = append(args, "--unwrap")
	}
	return b.blockCmd(ctx, "capture", nil, id, args...)
}

// batchScript runs the calls of rex.args.calls in order, up to the first
// that fails, and returns each one's result or error: one rex process for
// several API calls, none of them made after a failed one. A call marked
// session gets the session's id (-s) in its payload, one with session_of
// the session an earlier call of the script made (its result's). A call
// marked unless_blocked (a program_status call) also ends the batch when one
// of its records is blocked, so no later call runs past a program that
// waits on a dialog; one marked unless_ended (a process call) when the block
// has no process but a last exit (processResult.ended); one marked
// unless_shell (a process call) when the block's shell alone runs in its
// foreground (shell_alone: processResult.shell and terminal.IdleShell in
// Lua, so a text is never typed into a shell); a call of no method but
// sleep waits that many seconds.
const batchScript = `local function blocked(r)
  if type(r) ~= "table" or type(r.records) ~= "table" then return false end
  for _, rec in ipairs(r.records) do
    if rec.state == "blocked" then return true end
  end
  return false
end
local function ended(r)
  return type(r) == "table" and r.child == nil and r.last_exit ~= nil
end
local function shell_alone(r)
  if type(r) ~= "table" or type(r.child) ~= "table" or type(r.foreground) ~= "table" then return false end
  local sh = r.child
  if type(sh.pid) ~= "number" or sh.pid <= 0 then return false end
  if sh.name == "login" then
    local a = r.ancestors
    if type(a) ~= "table" or #a == 0 or type(a[#a]) ~= "table" or a[#a].pid ~= sh.pid then return false end
    if #a == 1 then sh = r.foreground else sh = a[#a - 1] end
  end
  return type(sh) == "table" and type(sh.pid) == "number" and sh.pid > 0 and r.foreground.pid == sh.pid
end
local out = {}
for i, c in ipairs(rex.args.calls) do
  if c.method == nil and c.sleep then
    rex.sleep(c.sleep)
    out[i] = {slept = c.sleep}
  else
    local p = c.payload or {}
    if c.session then p.session_id = rex.session_id end
    if c.session_of then p.session_id = out[c.session_of].result.session_id end
    local r, e = rex.call(c.method, p)
    out[i] = {result = r, error = e}
    if e then break end
    if c.unless_blocked and blocked(r) then
      out[i].blocked = true
      break
    end
    if c.unless_ended and ended(r) then
      out[i].ended = true
      break
    end
    if c.unless_shell and shell_alone(r) then
      out[i].shell = true
      break
    end
  end
end
return {session_id = rex.session_id, results = out}
`

// listScript reads the session's view and, for each block in it, its
// program status, process and title: List in one rex process. A block's
// call that Rex answered with an error (one with an API status: the block
// closed meanwhile) is kept with the block; a call the server never
// answered (no status: the connection broke) ends the script with it.
const listScript = `local sid = rex.session_id
local view, err = rex.call("session.view", {session_id = sid})
if err then return {session_id = sid, error = err, method = "session.view"} end
local blocks = {}
for _, w in ipairs(view.windows or {}) do
  for _, l in ipairs(w.layers or {}) do
    for _, b in ipairs(l.blocks or {}) do
      local q = {block_id = b.block_id}
      for _, m in ipairs(rex.args.methods) do
        local r, e = rex.call(m, {session_id = sid, block_id = b.block_id, args = {}})
        if e and not string.find(e, "(status=", 1, true) then
          return {session_id = sid, error = e, method = m}
        end
        q[m] = {result = r, error = e}
      end
      blocks[#blocks + 1] = q
    end
  end
end
return {session_id = sid, view = view, blocks = blocks}
`

// zeroSession is rex.session_id in a script run without -s.
const zeroSession = "session:00000000-0000-0000-0000-000000000000"

// The block methods the adapter calls.
const (
	methodStatus   = "com.superlogical.terminal.program_status"
	methodProcess  = "com.superlogical.terminal.process"
	methodTitle    = "com.superlogical.terminal.title"
	methodWrite    = "com.superlogical.terminal.write"
	methodBlobRead = "com.superlogical.terminal.blob_read"
)

// call is one API call of batchScript: in the -s session, or (SessionOf,
// counted from 1) in the session the SessionOf-th call made; UnlessBlocked
// ends the batch at a blocked status record, UnlessEnded at a block whose
// process ended, UnlessShell at a block whose shell alone runs. A call with
// no method but Sleep waits that many seconds.
type call struct {
	Method        string  `json:"method,omitempty"`
	Session       bool    `json:"session,omitempty"`
	SessionOf     int     `json:"session_of,omitempty"`
	Payload       any     `json:"payload,omitempty"`
	UnlessBlocked bool    `json:"unless_blocked,omitempty"`
	UnlessEnded   bool    `json:"unless_ended,omitempty"`
	UnlessShell   bool    `json:"unless_shell,omitempty"`
	Sleep         float64 `json:"sleep,omitempty"`
}

// blockCall is a call of one of a terminal block's methods.
func blockCall(method, id string) call {
	return call{Method: method, Session: true, Payload: blockArgs{BlockID: id, Args: struct{}{}}}
}

// listBlocks is the call of session.list_blocks.
func listBlocks() call { return call{Method: "session.list_blocks", Session: true} }

type blockArgs struct {
	BlockID string   `json:"block_id"`
	Args    struct{} `json:"args"`
}

// batchResult is batchScript's answer.
type batchResult struct {
	SessionID string            `json:"session_id"`
	Results   luaList[callDone] `json:"results"`
}

// callDone is one call's result, or its error as Rex words it; Blocked says
// an unless_blocked call found a blocked record and ended the batch, Ended an
// unless_ended call a block whose process ended, Shell an unless_shell call
// a block whose shell alone runs.
type callDone struct {
	Result  json.RawMessage `json:"result"`
	Error   string          `json:"error"`
	Blocked bool            `json:"blocked"`
	Ended   bool            `json:"ended"`
	Shell   bool            `json:"shell"`
	method  string
}

// err is the call's error, in its class.
func (c callDone) err() error { return classify(apiError(c.method, c.Error)) }

// decode reads the i-th call's result into v, or returns its error in its
// class.
func (r batchResult) decode(i int, v any) error {
	if i < 0 || i >= len(r.Results) {
		return fmt.Errorf("rexterm: the batch answered %d calls, not %d", len(r.Results), i+1)
	}
	return r.Results[i].decode(v)
}

func (c callDone) decode(v any) error {
	if c.Error != "" {
		return c.err()
	}
	if len(c.Result) == 0 {
		return fmt.Errorf("rexterm: %s answered neither a result nor an error", c.method)
	}
	if err := json.Unmarshal(c.Result, v); err != nil {
		return fmt.Errorf("rexterm: reading rex's answer to %s: %w", c.method, err)
	}
	return nil
}

// batch runs calls in the endpoint's session and returns the first call's
// error, in its class: ErrGone (and errNoSession) when the session does not
// exist.
func (b *Backend) batch(ctx context.Context, calls ...call) (batchResult, error) {
	res, err := b.batchLearned(ctx, calls...)
	if err != nil {
		return res, err
	}
	return res, res.firstError()
}

// batchLearned runs calls in the endpoint's session and returns each one's
// answer, its calls' errors among them. A learned session id of an unbound
// backend that names no session any more is tried once more as the
// endpoint's label (the calls never ran; retryByLabel).
func (b *Backend) batchLearned(ctx context.Context, calls ...call) (batchResult, error) {
	s := b.target()
	res, err := b.batchIn(ctx, s, calls...)
	if b.retryByLabel(s, err) {
		res, err = b.batchIn(ctx, b.ep.Name, calls...)
	}
	return res, err
}

// retryByLabel reports whether a call to session s failed only because s, a
// learned id, names no session any more. A bound backend never tries its
// label: its session is the one of its Scope, and a session that took the
// label since is another one.
func (b *Backend) retryByLabel(s string, err error) bool {
	return b.ep.Scope == "" && s != b.ep.Name && errors.Is(err, errNoSession)
}

// doIn runs script in session s (none when s is ""), args as JSON on its
// stdin, and returns what it answered.
func (b *Backend) doIn(ctx context.Context, s, script string, args any) ([]byte, error) {
	stdin, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("rexterm: the script's arguments: %w", err)
	}
	cmd := []string{"do"}
	if s != "" {
		cmd = append(cmd, "-s", s)
	}
	return b.cli(ctx, "do", stdin, append(cmd, "-e", script, "--args", "-", "--json")...)
}

// batchIn runs calls in session s, or in none when s is "".
func (b *Backend) batchIn(ctx context.Context, s string, calls ...call) (batchResult, error) {
	out, err := b.doIn(ctx, s, batchScript, map[string]any{"calls": calls})
	if err != nil {
		return batchResult{}, err
	}
	var res batchResult
	if err := json.Unmarshal(out, &res); err != nil {
		return batchResult{}, fmt.Errorf("rexterm: reading rex's answer: %w", err)
	}
	if n := len(res.Results); n == 0 || n > len(calls) || n < len(calls) && !res.Results[n-1].stopped() {
		return batchResult{}, fmt.Errorf("rexterm: the batch answered %d calls of %d", n, len(calls))
	}
	for i := range res.Results {
		res.Results[i].method = calls[i].Method
	}
	if s != "" {
		b.learn(res.SessionID)
	}
	return res, nil
}

// stopped reports whether the call ended its batch: it failed, or found a
// blocked program or a block whose process ended.
func (c callDone) stopped() bool { return c.Error != "" || c.Blocked || c.Ended || c.Shell }

// firstError is the first call's error, in its class.
func (r batchResult) firstError() error {
	for _, c := range r.Results {
		if c.Error != "" {
			return c.err()
		}
	}
	return nil
}

// listed runs listScript in the endpoint's session, once more by its label
// when a learned id of an unbound backend names no session any more
// (retryByLabel).
func (b *Backend) listed(ctx context.Context) (listResult, error) {
	s := b.target()
	res, err := b.listedIn(ctx, s)
	if b.retryByLabel(s, err) {
		res, err = b.listedIn(ctx, b.ep.Name)
	}
	return res, err
}

func (b *Backend) listedIn(ctx context.Context, s string) (listResult, error) {
	out, err := b.doIn(ctx, s, listScript, map[string]any{"methods": []string{methodStatus, methodProcess, methodTitle}})
	if err != nil {
		return listResult{}, err
	}
	var res listResult
	if err := json.Unmarshal(out, &res); err != nil {
		return listResult{}, fmt.Errorf("rexterm: reading rex's answer: %w", err)
	}
	if res.Error != "" {
		return listResult{}, classify(apiError(cmp.Or(res.Method, "session.view"), res.Error))
	}
	b.learn(res.SessionID)
	return res, nil
}
