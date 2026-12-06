package rexterm_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// Rex through the adapter keeps the terminal contract, with Linux's process
// tree (the shell is the block's child) and with macOS's (it runs under
// login).
func TestRexKeepsTheTerminalContract(t *testing.T) {
	for _, mac := range []bool{false, true} {
		t.Run(map[bool]string{false: "linux", true: "macos"}[mac], func(t *testing.T) {
			terminaltest.Conformance(t, func(*testing.T) terminaltest.Harness { return newFakeRex(mac).harness() })
		})
	}
}

// opened is a fake with one group of two panes, its runs forgotten.
// agentProc is the program a test's Send prompts, in its pane's foreground:
// Send types nothing where the shell alone runs.
var agentProc = terminal.Proc{PID: 4343, Name: "claude", Argv: []string{"claude"}}

func opened(t *testing.T) (*fakeRex, *rexterm.Backend, terminal.Group, terminal.Pane, terminal.Pane) {
	t.Helper()
	f := newFakeRex(false)
	b := f.backend("magnum-reviews")
	g, root, err := b.Open(t.Context(), terminal.GroupSpec{Label: "talkable-5", Cwd: "/tmp/talkable"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := b.Split(t.Context(), root.ID, terminal.PaneSpec{Place: terminal.Below})
	if err != nil {
		t.Fatal(err)
	}
	f.reset()
	return f, b, g, root, p
}

// Each method runs the rex commands it says, against the endpoint's socket,
// in its session by the id the first call learned, a pane always by its id:
// List and Get one script each, Run one send with the line on stdin, Send one
// batch, Keys one command per run of named keys or characters, a read of the
// last lines or of the screen one tail script, a read of the whole history
// one capture.
func TestEachMethodRunsTheRexCommandsItSays(t *testing.T) {
	f, b, g, root, p := opened(t)
	f.setForeground(root.ID, agentProc) // Send prompts a program, never the shell
	ctx := t.Context()
	sid := f.sessions[0].id
	do := "do -s " + sid + " -e <batch> --args - --json"
	tail := "do -s " + sid + " -e <tail> --args - --json"
	for _, row := range []struct {
		name string
		call func() error
		want []string
	}{
		{"List", func() error { _, err := b.List(ctx); return err }, []string{"do -s " + sid + " -e <list> --args - --json"}},
		{"Get", func() error { _, err := b.Get(ctx, root.ID); return err }, []string{do}},
		{"Label", func() error { return b.Label(ctx, p.ID, "judge") }, []string{do}},
		{"Run", func() error { return b.Run(ctx, root.ID, "echo hello") }, []string{"send -s " + sid + " -b " + root.ID}},
		{"Send", func() error { return b.Send(ctx, root.ID, "hello\nfrom alice") }, []string{do}},
		{"Keys", func() error {
			return b.Keys(ctx, root.ID, terminal.KeyCtrlC, terminal.KeyEsc, "y", "?", terminal.KeyEnter)
		},
			[]string{"send-key -s " + sid + " -b " + root.ID + " ctrl+c escape", "send -s " + sid + " -b " + root.ID,
				"send-key -s " + sid + " -b " + root.ID + " enter"}},
		{"Read recent", func() error {
			_, err := b.Read(ctx, root.ID, terminal.ReadSpec{Source: terminal.Recent, Lines: 3})
			return err
		}, []string{tail}},
		{"Read unwrapped, ANSI", func() error {
			_, err := b.Read(ctx, root.ID, terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 3, ANSI: true})
			return err
		}, []string{tail}},
		{"Read unwrapped, all", func() error { _, err := b.Read(ctx, root.ID, terminal.ReadSpec{}); return err },
			[]string{"capture -s " + sid + " -b " + root.ID + " --unwrap"}},
		{"Read ANSI, all", func() error {
			_, err := b.Read(ctx, root.ID, terminal.ReadSpec{Source: terminal.RecentUnwrapped, ANSI: true})
			return err
		}, []string{"capture -s " + sid + " -b " + root.ID + " --format vt --unwrap"}},
		{"Read visible", func() error { _, err := b.Read(ctx, root.ID, terminal.ReadSpec{Source: terminal.Visible}); return err },
			[]string{tail}},
		{"Process", func() error { _, err := b.Process(ctx, root.ID); return err }, []string{do}},
		{"Focus", func() error { return b.Focus(ctx, p.ID) }, []string{do}},
		{"ClosePane", func() error { return b.ClosePane(ctx, p.ID) }, []string{do}},
		{"CloseGroup", func() error { return b.CloseGroup(ctx, g.ID) }, []string{do}},
	} {
		f.reset()
		if err := row.call(); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if got := f.commands(); !slices.Equal(got, row.want) {
			t.Errorf("%s ran %q, want %q", row.name, got, row.want)
		}
		for _, r := range f.runs {
			if r.args[0] != "-S" || r.args[1] != fakeSocket {
				t.Errorf("%s ran rex with %q, not -S %s first", row.name, r.args, fakeSocket)
			}
		}
	}
}

// The API calls of each batch, in order, with their payloads: what the
// adapter asks Rex to do.
func TestEachBatchMakesTheAPICallsItSays(t *testing.T) {
	f, b, g, root, p := opened(t)
	f.setForeground(root.ID, agentProc) // Send prompts a program, never the shell
	ctx := t.Context()
	env := map[string]string{"MAGNUM_AGENT": "mg-talkable-5-judge"}
	for _, row := range []struct {
		name string
		call func() error
		want string
	}{
		{"Get", func() error { _, err := b.Get(ctx, root.ID); return err },
			`session.list_blocks {} | com.superlogical.terminal.program_status {"args":{},"block_id":"` + root.ID +
				`"} | com.superlogical.terminal.process {"args":{},"block_id":"` + root.ID + `"} | com.superlogical.terminal.title {"args":{},"block_id":"` +
				root.ID + `"}`},
		{"Open", func() error {
			_, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-6", Cwd: "/tmp/talkable", Env: env, Focus: true})
			return err
		}, `session.new_window {"focus":true,"layout":{"block":{"flavor":"com.superlogical.terminal.shell","options":{"cwd":"/tmp/talkable","env":{"MAGNUM_AGENT":"mg-talkable-5-judge"}}}},"window_label":"talkable-6"} | session.list_blocks {}`},
		{"Open with no label, cwd or env", func() error { _, _, err := b.Open(ctx, terminal.GroupSpec{}); return err },
			`session.new_window {"focus":false,"layout":{"block":{"flavor":"com.superlogical.terminal.shell"}}} | session.list_blocks {}`},
		{"Split right", func() error { _, err := b.Split(ctx, root.ID, terminal.PaneSpec{Cwd: "/tmp/talkable"}); return err },
			`session.new_split {"anchor_id":"` + root.ID + `","direction":"horizontal","focus":false,"layout":{"block":{"flavor":"com.superlogical.terminal.shell","options":{"cwd":"/tmp/talkable"}}},"side":"after"} | session.list_blocks {}`},
		{"Split below", func() error {
			_, err := b.Split(ctx, root.ID, terminal.PaneSpec{Place: terminal.Below, Env: env, Focus: true})
			return err
		}, `session.new_split {"anchor_id":"` + root.ID + `","direction":"vertical","focus":true,"layout":{"block":{"flavor":"com.superlogical.terminal.shell","options":{"env":{"MAGNUM_AGENT":"mg-talkable-5-judge"}}}},"side":"after"} | session.list_blocks {}`},
		{"Label", func() error { return b.Label(ctx, p.ID, "") },
			`session.set_block_label {"block_id":"` + p.ID + `","label":""}`},
		{"Process", func() error { _, err := b.Process(ctx, root.ID); return err },
			`com.superlogical.terminal.process {"args":{},"block_id":"` + root.ID + `"}`},
		// Send: the status, the batch ending if it is blocked; the process,
		// the batch ending if it ended or its shell alone runs; the paste; a
		// wait; the status again; then one Enter. The status and the Enter
		// are one script, so no report between them goes unread.
		{"Send", func() error { return b.Send(ctx, root.ID, "hello\n\tfrom alice") },
			`com.superlogical.terminal.program_status {"args":{},"block_id":"` + root.ID + `"} unless blocked | ` +
				`com.superlogical.terminal.process {"args":{},"block_id":"` + root.ID + `"} unless ended unless shell | ` +
				`block.event {"block_id":"` + root.ID + `","event":{"payload":{"text":"hello\n\tfrom alice"},"type":"paste"}} | ` +
				`sleep 0.2 | ` +
				`com.superlogical.terminal.program_status {"args":{},"block_id":"` + root.ID + `"} unless blocked | ` +
				`com.superlogical.terminal.write {"args":{"data":"\r"},"block_id":"` + root.ID + `"}`},
		{"Focus", func() error { return b.Focus(ctx, p.ID) }, `session.focus_block {"block_id":"` + p.ID + `"}`},
		{"ClosePane", func() error { return b.ClosePane(ctx, p.ID) }, `block.close {"block_id":"` + p.ID + `"}`},
		{"CloseGroup", func() error { return b.CloseGroup(ctx, g.ID) }, `session.close_window {"window_id":"` + g.ID + `"}`},
	} {
		f.reset()
		if err := row.call(); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if got := batchCalls(t, f.runs[0].stdin); got != row.want {
			t.Errorf("%s asked\n%s\nwant\n%s", row.name, got, row.want)
		}
	}
}

// batchCalls is a batch's calls as "method payload | ...", each payload
// marked session-bound by the script, not by the adapter; a call that ends
// the batch when it finds a blocked status says "unless blocked", one that
// ends it at a block whose process ended "unless ended", one that ends it at
// a block whose shell alone runs "unless shell", and a wait is "sleep
// <seconds>".
func batchCalls(t *testing.T, stdin string) string {
	t.Helper()
	var in struct {
		Calls []struct {
			Method        string         `json:"method"`
			Session       bool           `json:"session"`
			Payload       map[string]any `json:"payload"`
			Sleep         float64        `json:"sleep"`
			UnlessBlocked bool           `json:"unless_blocked"`
			UnlessEnded   bool           `json:"unless_ended"`
			UnlessShell   bool           `json:"unless_shell"`
		} `json:"calls"`
	}
	if err := json.Unmarshal([]byte(stdin), &in); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range in.Calls {
		if c.Method == "" {
			out = append(out, fmt.Sprintf("sleep %v", c.Sleep))
			continue
		}
		if !c.Session {
			t.Errorf("%s is not bound to the session", c.Method)
		}
		p, err := json.Marshal(c.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if c.Payload == nil {
			p = []byte("{}")
		}
		s := c.Method + " " + string(p)
		if c.UnlessBlocked {
			s += " unless blocked"
		}
		if c.UnlessEnded {
			s += " unless ended"
		}
		if c.UnlessShell {
			s += " unless shell"
		}
		out = append(out, s)
	}
	return strings.Join(out, " | ")
}

// tailArgs are the arguments of the last tail script the fake ran.
func tailArgs(t *testing.T, f *fakeRex) map[string]any {
	t.Helper()
	for _, r := range slices.Backward(f.runs) {
		if slices.Contains(r.args, rexterm.TailScript) {
			var in map[string]any
			if err := json.Unmarshal([]byte(r.stdin), &in); err != nil {
				t.Fatal(err)
			}
			return in
		}
	}
	t.Fatal("no tail script ran")
	return nil
}

// Each read of the last lines or of the screen asks one tail script for the
// format and the bytes it says: the first byte of the format (its length, and
// a result kept for blob_read), then the last back bytes of it, up to Rex's
// largest reply; the screen in the vt format, with its size before and after.
func TestEachReadAsksTheTailItSays(t *testing.T) {
	f, b, _, root, _ := opened(t)
	for _, row := range []struct {
		spec terminal.ReadSpec
		want string
	}{
		{terminal.ReadSpec{Source: terminal.Recent, Lines: 3},
			`{"back":2048,"block_id":"` + root.ID + `","format":{"format":"text","max_bytes":1,"unwrap":false},"max_bytes":983040}`},
		{terminal.ReadSpec{Lines: 20, ANSI: true},
			`{"back":5120,"block_id":"` + root.ID + `","format":{"format":"vt","max_bytes":1,"unwrap":true},"max_bytes":983040}`},
		{terminal.ReadSpec{Source: terminal.Visible},
			`{"back":32768,"block_id":"` + root.ID + `","format":{"format":"vt","max_bytes":1,"unwrap":false},"max_bytes":983040,"size":true}`},
	} {
		if _, err := b.Read(t.Context(), root.ID, row.spec); err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(tailArgs(t, f))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != row.want {
			t.Errorf("Read(%+v) asked\n%s\nwant\n%s", row.spec, got, row.want)
		}
	}
}

// A read of the last lines moves the end of the history, not all of it: over
// a history of thousands of rows, a read of 3 lines takes a few KiB from rex,
// in each source and format, and its text is the history's last 3 lines.
func TestARecentReadMovesTheTailNotTheHistory(t *testing.T) {
	f, b, _, root, _ := opened(t)
	lines := make([]string, 4000)
	for i := range lines {
		lines[i] = fmt.Sprintf("row-%05d of the history alice reads", i+1)
	}
	f.print(root.ID, strings.Join(lines, "\n"))
	history := len(strings.Join(lines, "\n"))
	for _, spec := range []terminal.ReadSpec{{Source: terminal.Recent, Lines: 3}, {Lines: 3}, {Source: terminal.Recent, Lines: 3, ANSI: true}} {
		f.reset()
		s, err := b.Read(t.Context(), root.ID, spec)
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.Join(lines[len(lines)-3:], "\n"); s.Text != want {
			t.Errorf("Read(%+v) = %q, want %q", spec, s.Text, want)
		}
		if moved := f.moved(); moved > 4096 || moved*20 > history {
			t.Errorf("Read(%+v) moved %d bytes of a %d-byte history: the whole history, not its end", spec, moved, history)
		}
	}
}

// A tail that does not hold the lines asked for grows, four times longer each
// time, until it does or it reaches the start of the history: rows longer
// than the first tail's guess still come back whole, and a read of more lines
// than the history has is the whole history.
func TestARecentReadGrowsItsTailUntilItHoldsTheLines(t *testing.T) {
	f, b, _, root, _ := opened(t)
	long := make([]string, 50)
	for i := range long {
		long[i] = fmt.Sprintf("row-%02d ", i+1) + strings.Repeat("x", 1200)
	}
	f.print(root.ID, strings.Join(long, "\n"))
	s, err := b.Read(t.Context(), root.ID, terminal.ReadSpec{Lines: 3})
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Join(long[len(long)-3:], "\n"); s.Text != want {
		t.Fatalf("Read of 3 lines of 1200 characters = %q", s.Text)
	}
	if got := tailArgs(t, f)["back"]; got != float64(4*2048) {
		t.Errorf("the last tail went back %v bytes, want 8192: the first tail of 2048 grew once", got)
	}
	f.reset()
	s, err = b.Read(t.Context(), root.ID, terminal.ReadSpec{Lines: 500})
	if err != nil {
		t.Fatal(err)
	}
	if s.Text != strings.Join(long, "\n") {
		t.Fatalf("Read of 500 lines of a 50-line history = %d bytes, want the whole history", len(s.Text))
	}
	if cmds := f.commands(); slices.ContainsFunc(cmds, func(c string) bool { return strings.HasPrefix(c, "capture") }) {
		t.Errorf("a read past the history's start ran %q: the tail reached the start, so no capture is needed", cmds)
	}
}

// A tail that starts inside the output starts inside a row, here inside a
// two-byte character of it, which Rex reads as U+FFFD: that row is left out,
// never returned cut, and a tail whose whole rows are too few grows. The
// first tail (2 KiB) holds the last 2 rows of 800 bytes and the end of the
// third.
func TestARecentReadLeavesOutTheRowItsTailStartsInside(t *testing.T) {
	f, b, _, root, _ := opened(t)
	rows := make([]string, 50)
	for i := range rows {
		rows[i] = fmt.Sprintf("row-%02d ", i+1) + strings.Repeat("é", 396) + "x"
	}
	f.print(root.ID, strings.Join(rows, "\n"))
	s, err := b.Read(t.Context(), root.ID, terminal.ReadSpec{Lines: 3})
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Join(rows[len(rows)-3:], "\n"); s.Text != want {
		t.Errorf("Read of 3 lines = %q, want the last 3 rows whole", s.Text)
	}
	if got := tailArgs(t, f)["back"]; got != float64(4*2048) {
		t.Errorf("the last tail went back %v bytes, want 8192: the first held 2 whole rows and grew once", got)
	}
}

// The lines of the batch script that keep Send's text out of a dialog and
// out of a shell: a blocked record of any of the program's records, the
// shell alone in the block's foreground (processResult.shell and
// terminal.IdleShell, in Lua), and each check ending the batch before the
// next call. The fake answers the script in Go, so no hermetic test runs
// these lines: a change to them needs a run of the live test
// (MAGNUM_LIVE_REX=1), which sends to a blocked program and to a shell.
func TestTheBatchScriptKeepsItsSafetyLines(t *testing.T) {
	for _, line := range []string{
		"  for _, rec in ipairs(r.records) do\n    if rec.state == \"blocked\" then return true end\n  end",
		"  local sh = r.child\n  if type(sh.pid) ~= \"number\" or sh.pid <= 0 then return false end\n  if sh.name == \"login\" then",
		"    if type(a) ~= \"table\" or #a == 0 or type(a[#a]) ~= \"table\" or a[#a].pid ~= sh.pid then return false end\n" +
			"    if #a == 1 then sh = r.foreground else sh = a[#a - 1] end",
		"  return type(sh) == \"table\" and type(sh.pid) == \"number\" and sh.pid > 0 and r.foreground.pid == sh.pid\nend",
		"    local r, e = rex.call(c.method, p)\n    out[i] = {result = r, error = e}\n    if e then break end\n" +
			"    if c.unless_blocked and blocked(r) then\n      out[i].blocked = true\n      break\n    end\n" +
			"    if c.unless_ended and ended(r) then\n      out[i].ended = true\n      break\n    end\n" +
			"    if c.unless_shell and shell_alone(r) then\n      out[i].shell = true\n      break\n    end\n",
	} {
		if script := rexterm.BatchScript; !strings.Contains(script, line) {
			t.Errorf("the batch script lost the line\n%s", line)
		}
	}
}

// Send types nothing into a block whose shell alone runs, the program it was
// for gone, on Linux (the shell is the block's child) and on macOS (the
// shell is login's): ErrNotReady, certain, and the batch ends at the process
// call, before the paste.
func TestSendTypesNothingIntoABlockWhoseShellAloneRuns(t *testing.T) {
	for _, mac := range []bool{false, true} {
		f := newFakeRex(mac)
		b := f.backend("magnum-reviews")
		_, root, err := b.Open(t.Context(), terminal.GroupSpec{Label: "talkable-5"})
		if err != nil {
			t.Fatal(err)
		}
		f.setForeground(root.ID, agentProc)
		f.report(root.ID, terminal.StatusIdle)
		f.setForeground(root.ID) // the agent exited; its idle record may outlive it
		f.reset()
		err = b.Send(t.Context(), root.ID, "Review PR #12.\nThen post.")
		if !errors.Is(err, terminal.ErrNotReady) || errors.Is(err, terminal.ErrUncertain) || errors.Is(err, terminal.ErrGone) {
			t.Errorf("mac %v: Send to a block whose shell alone runs = %v, want ErrNotReady alone", mac, err)
		}
		if got := f.typedInto(root.ID); len(got) > 0 {
			t.Errorf("mac %v: Send to a block whose shell alone runs typed %q", mac, got)
		}
	}
}

// Send pastes the text and presses Enter once, and a program that reports
// itself blocked after it took the paste (a dialog the paste opened) keeps its
// Enter: Send fails with ErrBlocked and ErrUncertain, the paste typed and no
// Enter, since an Enter in a permission dialog would approve it.
func TestSendHoldsBackEnterWhenThePasteBlocksTheProgram(t *testing.T) {
	f, b, _, root, _ := opened(t)
	f.setForeground(root.ID, agentProc)
	ctx := t.Context()
	if err := b.Send(ctx, root.ID, "Review PR #12.\nThen post."); err != nil {
		t.Fatal(err)
	}
	if got, want := f.typedInto(root.ID), []string{"paste:Review PR #12.\nThen post.", "key:enter"}; !slices.Equal(got, want) {
		t.Fatalf("typed %q, want %q", got, want)
	}
	f.afterPaste = func(b *frBlock) { f.record(b, map[string]any{"state": "blocked", "kind": "permission"}) }
	err := b.Send(ctx, root.ID, "Run the tests.")
	if !errors.Is(err, terminal.ErrBlocked) || !errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Send to a program that blocked on the paste = %v, want ErrBlocked and ErrUncertain", err)
	}
	if got := f.typedInto(root.ID)[2:]; !slices.Equal(got, []string{"paste:Run the tests."}) {
		t.Fatalf("Send to a program that blocked on the paste typed %q, want the paste alone, no Enter", got)
	}
	// A sub-task's record that is blocked (a subagent's dialog) is a dialog
	// too: nothing is typed.
	f.afterPaste = nil
	f.setRecord(root.ID, map[string]any{"state": "working"})
	f.setRecord(root.ID, map[string]any{"state": "blocked", "id": "sub/a"})
	if err := b.Send(ctx, root.ID, "Run the tests."); !errors.Is(err, terminal.ErrBlocked) || errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Send beside a blocked sub-task = %v, want ErrBlocked, nothing typed", err)
	}
	if got := f.typedInto(root.ID)[3:]; len(got) > 0 {
		t.Fatalf("Send beside a blocked sub-task typed %q", got)
	}
}

// A block command (send, send-key, capture) whose learned session id names no
// session any more is run once more by the session's label, as a script is:
// another process made the endpoint's session anew, and its panes are there.
// Rex found no session, so nothing was typed the first time.
func TestABlockCommandRetriesAStaleSessionIDByItsLabel(t *testing.T) {
	ctx := t.Context()
	for name, call := range map[string]func(b *rexterm.Backend, pane string) error{
		"Run":  func(b *rexterm.Backend, pane string) error { return b.Run(ctx, pane, "echo hello") },
		"Keys": func(b *rexterm.Backend, pane string) error { return b.Keys(ctx, pane, terminal.KeyCtrlC) },
		"Keys of characters": func(b *rexterm.Backend, pane string) error {
			return b.Keys(ctx, pane, "y")
		},
		"Read": func(b *rexterm.Backend, pane string) error {
			_, err := b.Read(ctx, pane, terminal.ReadSpec{})
			return err
		},
		"Read of lines": func(b *rexterm.Backend, pane string) error {
			_, err := b.Read(ctx, pane, terminal.ReadSpec{Lines: 3})
			return err
		},
		"Send": func(b *rexterm.Backend, pane string) error { return b.Send(ctx, pane, "hello") },
	} {
		f := newFakeRex(false)
		b := f.backend("magnum-reviews")
		if _, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5"}); err != nil { // b learns the session's id
			t.Fatal(err)
		}
		f.sessions = nil
		_, root, err := f.backend("magnum-reviews").Open(ctx, terminal.GroupSpec{Label: "talkable-6"})
		if err != nil {
			t.Fatal(err)
		}
		f.setForeground(root.ID, agentProc) // Send prompts a program, never the shell
		if err := call(b, root.ID); err != nil {
			t.Errorf("%s in the session made anew, with a stale learned id = %v; want the call by the label", name, err)
		}
	}
}

// A pane or a group is named by Rex's full id alone. Rex's send, send-key and
// capture also find a block by its label in any case, by the end of its id
// or, for "", the focused one (probed), so any other name could type into,
// read or close another pane: it is ErrGone before rex runs, for every
// method that takes one, and a window's id is no pane, a block's no group.
func TestAPaneIsNamedByItsFullIDAlone(t *testing.T) {
	f, b, g, root, p := opened(t)
	ctx := t.Context()
	if err := b.Label(ctx, p.ID, "judge"); err != nil {
		t.Fatal(err)
	}
	f.reset()
	read := func(id string) error { _, err := b.Read(ctx, id, terminal.ReadSpec{}); return err }
	get := func(id string) error { _, err := b.Get(ctx, id); return err }
	errs := map[string]error{
		`Run("judge")`:                 b.Run(ctx, "judge", "echo typed-by-label"),
		`Keys("JUDGE")`:                b.Keys(ctx, "JUDGE", "y"),
		`Read("1")`:                    read("1"),
		"Read of an id's 4 last":       read(p.ID[len(p.ID)-4:]),
		"Keys of an id's 8 last":       b.Keys(ctx, p.ID[len(p.ID)-8:], terminal.KeyEnter),
		`Run("")`:                      b.Run(ctx, "", "echo typed-into-the-focused-block"),
		"Run of a window's id":         b.Run(ctx, g.ID, "echo hello"),
		"Read of an id in capitals":    read(strings.ToUpper(p.ID)),
		"Read of its UUID in capitals": read("block:" + strings.ToUpper(strings.TrimPrefix(p.ID, "block:"))),
		"Run of block: and 8 last":     b.Run(ctx, "block:"+p.ID[len(p.ID)-8:], "echo hello"),
		"Run of the id and an x":       b.Run(ctx, p.ID+"x", "echo hello"),
		"Read of the id and a newline": read(p.ID + "\n"),
		"Keys of a label and the id":   b.Keys(ctx, "judge "+p.ID, "y"),
		`Send("judge")`:                b.Send(ctx, "judge", "hello\nfrom alice"),
		"Send of the id and a space":   b.Send(ctx, p.ID+" ", "hello"),
		`CloseGroup("window:x")`:       b.CloseGroup(ctx, "window:talkable-5"),
		`Get("judge")`:                 get("judge"),
		"Get of a window's id":         get(g.ID),
		`Label("judge")`:               b.Label(ctx, "judge", "x"),
		`ClosePane("judge")`:           b.ClosePane(ctx, "judge"),
		`Focus("judge")`:               b.Focus(ctx, "judge"),
		"Focus of a window's id":       b.Focus(ctx, g.ID),
		"CloseGroup of a block's id":   b.CloseGroup(ctx, root.ID),
		`CloseGroup("talkable-5")`:     b.CloseGroup(ctx, "talkable-5"),
		"CloseGroup of an id's 4 last": b.CloseGroup(ctx, g.ID[len(g.ID)-4:]),
	}
	_, errs[`Split("judge")`] = b.Split(ctx, "judge", terminal.PaneSpec{})
	_, errs[`Process("judge")`] = b.Process(ctx, "judge")
	for name, err := range errs {
		if !errors.Is(err, terminal.ErrGone) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("%s = %v, want ErrGone and certain", name, err)
		}
	}
	if got := f.commands(); len(got) > 0 {
		t.Errorf("names that are no full id ran rex: %q", got)
	}
	if typed := slices.Concat(f.typedInto(root.ID), f.typedInto(p.ID)); len(typed) > 0 {
		t.Errorf("typed %q", typed)
	}
	if w := f.sessions[0].windows; len(w) != 1 || len(w[0].blocks) != 2 || w[0].blocks[1].label != "judge" {
		t.Errorf("the session changed: %d windows", len(w))
	}
}

// Run sends the line and a carriage return on rex's stdin, and Keys sends
// its characters there: never in rex's arguments, which any process of the
// machine can read.
func TestTypedTextGoesOnStdinNeverInTheArguments(t *testing.T) {
	f, b, _, root, _ := opened(t)
	ctx := t.Context()
	if err := b.Run(ctx, root.ID, "export TOKEN_NAME=alice"); err != nil {
		t.Fatal(err)
	}
	if got := f.lastStdin(); got != "export TOKEN_NAME=alice\r" {
		t.Fatalf("Run's stdin = %q", got)
	}
	if err := b.Keys(ctx, root.ID, "Y", "?", "é"); err != nil {
		t.Fatal(err)
	}
	if got := f.lastStdin(); got != "Y?é" {
		t.Fatalf("Keys' stdin = %q", got)
	}
	for _, r := range f.runs {
		if slices.ContainsFunc(r.args, func(a string) bool { return strings.Contains(a, "alice") || strings.Contains(a, "?") }) {
			t.Fatalf("typed text in rex's arguments: %q", r.args)
		}
	}
	if got, want := f.typedInto(root.ID), []string{"run:export TOKEN_NAME=alice", "key:Y", "key:?", "key:é"}; !slices.Equal(got, want) {
		t.Fatalf("typed %q, want %q", got, want)
	}
}

// A line, keys or a place the contract refuses runs no rex at all, with the
// server up or stopped: the refusal is ErrInvalidInput, never ErrNoServer.
func TestRefusedInputRunsNoRex(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		f, b, _, root, _ := opened(t)
		if stopped {
			f.stop()
		}
		ctx := t.Context()
		_, errSplit := b.Split(ctx, root.ID, terminal.PaneSpec{Place: "diagonal"})
		for name, err := range map[string]error{
			"Run with a line break": b.Run(ctx, root.ID, "echo a\necho b"),
			"Run with a CR":         b.Run(ctx, root.ID, "echo a\r"),
			"Keys outside":          b.Keys(ctx, root.ID, "y", "Enter"),
			"Keys none":             b.Keys(ctx, root.ID),
			"Split diagonal":        errSplit,
		} {
			if !errors.Is(err, terminal.ErrInvalidInput) || errors.Is(err, terminal.ErrNoServer) || errors.Is(err, terminal.ErrUncertain) {
				t.Errorf("%s (stopped %v) = %v, want ErrInvalidInput alone", name, stopped, err)
			}
		}
		if got := f.commands(); len(got) > 0 {
			t.Fatalf("refused input ran rex (stopped %v): %q", stopped, got)
		}
	}
}

// ctrl+i and ctrl+m go as tab and enter, the keys whose bytes (09 and 0d) a
// terminal sends for them: Rex 1.0.1's send-key types nothing for them and
// exits 0 (probed: the program read no byte).
func TestCtrlIAndCtrlMGoAsTabAndEnter(t *testing.T) {
	f, b, _, root, _ := opened(t)
	if err := b.Keys(t.Context(), root.ID, "ctrl+i", "ctrl+m", terminal.KeyCtrlC); err != nil {
		t.Fatal(err)
	}
	if got, want := f.typedInto(root.ID), []string{"key:tab", "key:enter", "key:ctrl+c"}; !slices.Equal(got, want) {
		t.Fatalf("typed %q, want %q", got, want)
	}
}

// Keys whose later command fails after an earlier one typed is ErrUncertain
// (with the later failure's class); one whose first command fails is not.
func TestKeysThatFailAfterTypingAreUncertain(t *testing.T) {
	f, b, _, root, _ := opened(t)
	ctx := t.Context()
	n := 0
	failSecond := rexterm.NewWithRunner(func(ctx context.Context, stdin []byte, args []string) ([]byte, []byte, int, error) {
		n++
		if n == 2 {
			return nil, []byte("Error: block target \"" + root.ID + "\" not found\n"), 3, nil
		}
		return f.run(ctx, stdin, args)
	}, b.Endpoint())
	err := failSecond.Keys(ctx, root.ID, terminal.KeyCtrlC, "y", terminal.KeyEnter)
	if !errors.Is(err, terminal.ErrUncertain) || !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Keys whose second command failed = %v, want ErrUncertain and ErrGone", err)
	}
	n = 1 // the next run is the second: the first command fails
	err = failSecond.Keys(ctx, root.ID, "y", terminal.KeyEnter)
	if errors.Is(err, terminal.ErrUncertain) || !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Keys whose first command failed = %v, want ErrGone alone", err)
	}
}

// Open makes the endpoint's session, labeled with its name, when it does not
// exist, and opens later groups in it; another backend of the endpoint finds
// them by the session's label.
func TestOpenMakesTheSessionOnceAndLaterGroupsGoInIt(t *testing.T) {
	f := newFakeRex(false)
	b := f.backend("magnum-reviews")
	ctx := t.Context()
	g1, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Focus: true})
	if err != nil {
		t.Fatal(err)
	}
	cmds := f.commands()
	if len(cmds) < 2 || !strings.HasPrefix(cmds[0], "do -s magnum-reviews ") || !strings.HasPrefix(cmds[1], "do -e <batch>") {
		t.Fatalf("Open with no session ran %q, want a batch in the session, then one with none (session.create)", cmds)
	}
	g2, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-6"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.sessions) != 1 || f.sessions[0].label != "magnum-reviews" || len(f.sessions[0].windows) != 2 {
		t.Fatalf("two Opens made sessions %+v", f.sessions)
	}
	v, err := f.backend("magnum-reviews").List(ctx)
	if err != nil || len(v.Groups) != 2 || v.Groups[0].ID != g1.ID || v.Groups[1].ID != g2.ID {
		t.Fatalf("another backend's List = %+v, %v", v, err)
	}
}

// The backend keeps the session's id once a call answers it: a session a
// person renames stays the endpoint's, and a session that is gone is
// looked up by its label again (List of none is empty, Open makes it).
func TestTheSessionIsFollowedByItsIDThenByItsLabel(t *testing.T) {
	f := newFakeRex(false)
	b := f.backend("magnum-reviews")
	ctx := t.Context()
	g, root, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5"})
	if err != nil {
		t.Fatal(err)
	}
	f.sessions[0].label = "renamed by alice"
	if p, err := b.Get(ctx, root.ID); err != nil || p.Group != g.ID {
		t.Fatalf("Get after a rename = %+v, %v", p, err)
	}
	f.sessions = nil // the session closed
	if _, err := b.Get(ctx, root.ID); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Get of a pane of a closed session = %v, want ErrGone", err)
	}
	if v, err := b.List(ctx); err != nil || len(v.Groups) > 0 {
		t.Fatalf("List after the session closed = %+v, %v", v, err)
	}
	if _, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-6"}); err != nil || len(f.sessions) != 1 ||
		f.sessions[0].label != "magnum-reviews" {
		t.Fatalf("Open after the session closed = %v, sessions %+v", err, f.sessions)
	}
	// The session closes again and another process makes the endpoint's
	// session anew: b's learned id names nothing, and b finds the new
	// session by its label instead of making a second one.
	f.sessions = nil
	g7, _, err := f.backend("magnum-reviews").Open(ctx, terminal.GroupSpec{Label: "talkable-7"})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := b.List(ctx); err != nil || len(v.Groups) != 1 || v.Groups[0].ID != g7.ID {
		t.Fatalf("List after another process made the session anew = %+v, %v; want its group %s", v, err, g7.ID)
	}
	f.sessions[0].id = "session:01a23f0f-0000-7000-8000-000000000099" // and once more, under another id
	_, root8, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-8"})
	if err != nil || len(f.sessions) != 1 || len(f.sessions[0].windows) != 2 {
		t.Fatalf("Open with a learned id that names no session = %v, sessions %+v; want the group in the one session", err, f.sessions)
	}
	// A block command in a session that is gone (Rex names the session in
	// the block's error, probed) forgets the learned id as well: the next one
	// finds the session made anew by its label.
	f.sessions = nil
	_, root9, err := f.backend("magnum-reviews").Open(ctx, terminal.GroupSpec{Label: "talkable-9"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Run(ctx, root8.ID, "echo hello"); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Run in a pane of the closed session = %v, want ErrGone", err)
	}
	if err := b.Run(ctx, root9.ID, "echo hello"); err != nil {
		t.Fatalf("Run in the session made anew = %v", err)
	}
}

// Open that Rex did is Open even when the context ends as rex answers: the
// group exists, so Open returns it rather than an error that leaves it
// behind, in a session that exists and in one Open makes.
func TestAnOpenRexDidIsReturnedAsTheContextEnds(t *testing.T) {
	for _, made := range []bool{false, true} {
		f := newFakeRex(false)
		if made {
			if _, _, err := f.backend("magnum-reviews").Open(t.Context(), terminal.GroupSpec{}); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		b := rexterm.NewWithRunner(func(c context.Context, stdin []byte, args []string) ([]byte, []byte, int, error) {
			out, stderr, code, err := f.run(c, stdin, args)
			if err == nil && code == 0 && (strings.Contains(string(stdin), "session.create") || strings.Contains(string(stdin), "session.new_window")) {
				cancel() // the context ends as rex answers
			}
			return out, stderr, code, err
		}, terminal.Endpoint{Name: "magnum-reviews", Socket: fakeSocket})
		g, root, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5"})
		cancel()
		if err != nil || g.ID == "" || root.Group != g.ID || root.Label != "shell" {
			t.Fatalf("Open (the session made before: %v) as the context ended = %+v, %+v, %v; want the group Rex made", made, g, root, err)
		}
		if _, i := find(f.sessions[0], root.ID); i < 0 {
			t.Fatalf("Open's pane %s is not in the session", root.ID)
		}
	}
}

// Two sessions whose labels differ only in case are one ambiguous target:
// the backend cannot tell which is its own, so it is unavailable, not gone.
func TestAnAmbiguousSessionIsUnavailable(t *testing.T) {
	f := newFakeRex(false)
	ctx := t.Context()
	if _, _, err := f.backend("magnum-reviews").Open(ctx, terminal.GroupSpec{}); err != nil {
		t.Fatal(err)
	}
	f.sessions = append(f.sessions, &frSession{id: f.id("session"), label: "MAGNUM-REVIEWS"}) // made by hand
	_, err := f.backend("magnum-reviews").List(ctx)
	if !errors.Is(err, terminal.ErrUnavailable) || errors.Is(err, terminal.ErrGone) || errors.Is(err, terminal.ErrNoServer) {
		t.Fatalf("List with two sessions of the label = %v, want ErrUnavailable alone", err)
	}
}

// The status is the program's anonymous OSC 7501 record: a sub-task's
// record (one with an id) is not the program's, a state Rex may add later
// reads as unknown, the kind counts only while blocked, the program is the
// record's app, and StatusAt is the record's updated_at, Rex's clock when the
// report came, in either shape Rex writes it (probed: nanoseconds and Z on
// Linux, microseconds and the local offset on macOS).
func TestTheStatusIsTheProgramsOwnRecord(t *testing.T) {
	const linuxAt, macAt = "2026-12-03T22:17:19.160383794Z", "2026-12-04T08:20:25.315081+02:00"
	wantLinux, wantMac := time.Date(2026, time.December, 3, 22, 17, 19, 160383794, time.UTC), time.Date(2026, time.December, 4, 6, 20, 25, 315081000, time.UTC)
	for _, row := range []struct {
		name    string
		records []map[string]any
		program string
		status  terminal.Status
		kind    string
		at      time.Time
	}{
		{"none", nil, "", "", "", time.Time{}},
		{"working", []map[string]any{{"state": "working", "updated_at": linuxAt}}, "fakeagent", terminal.StatusWorking, "", wantLinux},
		{"blocked on a permission", []map[string]any{{"state": "blocked", "kind": "permission", "updated_at": macAt}}, "fakeagent", terminal.StatusBlocked,
			"permission", wantMac},
		{"a kind while working", []map[string]any{{"state": "working", "kind": "permission", "updated_at": linuxAt}}, "fakeagent", terminal.StatusWorking, "",
			wantLinux},
		{"a sub-task alone", []map[string]any{{"state": "blocked", "id": "sub/a", "updated_at": macAt}}, "", "", "", time.Time{}},
		{"a sub-task beside", []map[string]any{{"state": "blocked", "id": "sub/a", "updated_at": macAt}, {"state": "done", "updated_at": linuxAt}},
			"fakeagent", terminal.StatusDone, "", wantLinux},
		{"a new state", []map[string]any{{"state": "thinking", "updated_at": macAt}}, "fakeagent", terminal.StatusUnknown, "", wantMac},
		{"the effective app", []map[string]any{{"state": "idle", "app": "claude", "effective_app": "claude-code", "updated_at": linuxAt}}, "claude-code",
			terminal.StatusIdle, "", wantLinux},
		{"a time that is no RFC 3339", []map[string]any{{"state": "idle", "updated_at": "yesterday"}}, "fakeagent", terminal.StatusIdle, "", time.Time{}},
	} {
		f, b, _, root, _ := opened(t)
		for _, r := range row.records {
			f.setRecord(root.ID, r)
		}
		p, err := b.Get(t.Context(), root.ID)
		if err != nil {
			t.Fatal(err)
		}
		v, err := b.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		lp := v.Panes[slices.IndexFunc(v.Panes, func(q terminal.Pane) bool { return q.ID == root.ID })]
		for _, q := range []terminal.Pane{p, lp} {
			if q.Program != row.program || q.Status != row.status || q.Kind != row.kind || !q.StatusAt.Equal(row.at) || q.Turn != 0 {
				t.Errorf("%s: pane = program %q, status %q, kind %q, at %v, turn %d; want %q, %q, %q, %v, 0", row.name, q.Program, q.Status, q.Kind,
					q.StatusAt, q.Turn, row.program, row.status, row.kind, row.at)
			}
		}
	}
}

// List and Get read each pane's foreground with it, from the process call
// they make anyway: known, the shell alone exactly when Process says an idle
// shell, the foreground's name, and the shell's pid.
func TestListAndGetReadTheForegroundProcessDoes(t *testing.T) {
	for _, mac := range []bool{false, true} {
		f := newFakeRex(mac)
		b := f.backend("magnum-reviews")
		_, root, err := b.Open(t.Context(), terminal.GroupSpec{Label: "talkable-5"})
		if err != nil {
			t.Fatal(err)
		}
		for _, fg := range []*terminal.Proc{nil, {PID: 4242, Name: "claude", Argv: []string{"claude"}}, {PID: 4243, Name: "2.1.336", Argv: []string{"claude"}}} {
			f.mu.Lock()
			f.pane(root.ID).fg = fg
			f.mu.Unlock()
			pi, err := b.Process(t.Context(), root.ID)
			if err != nil {
				t.Fatal(err)
			}
			lead := pi.Foreground[0]
			want := terminal.Foreground{Known: true, Shell: terminal.IdleShell(pi), Name: lead.Name, Argv0: lead.Argv[0], ShellPID: pi.ShellPID}
			p, err := b.Get(t.Context(), root.ID)
			if err != nil {
				t.Fatal(err)
			}
			v, err := b.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if p.Foreground != want || len(v.Panes) != 1 || v.Panes[0].Foreground != want {
				t.Errorf("mac %v, foreground %v: Get says %+v, List %+v; Process %+v says %+v", mac, fg, p.Foreground, v.Panes, pi, want)
			}
		}
	}
}

// A label Rex made up for a block or a window with none ("Block" or
// "Window" and the id's last 8 digits) reads as no label; any other label,
// "shell" (a new block's) too, reads as it is.
func TestRexsDefaultLabelsReadAsNone(t *testing.T) {
	f, b, _, root, p := opened(t)
	ctx := t.Context()
	g, _, err := b.Open(ctx, terminal.GroupSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Label(ctx, p.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := f.sessions[0].windows[0].blocks[1].label; !strings.HasPrefix(got, "Block ") {
		t.Fatalf("the fake keeps %q, not Rex's default label", got)
	}
	v, err := b.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{}
	for _, q := range v.Panes {
		labels[q.ID] = q.Label
	}
	for _, q := range v.Groups {
		labels[q.ID] = q.Label
	}
	if labels[p.ID] != "" || labels[g.ID] != "" || labels[root.ID] != "shell" {
		t.Fatalf("labels = %q: want the cleared block and the unlabeled window empty, the root shell", labels)
	}
}

// A block that closes between List's view and its own calls is left out of
// the list, not an error of it.
// A block whose shell exited in its first moments Rex keeps, with no process
// in it, only the last exit (probed: within about a quarter second of the
// block's start, exit status 0 too). The pane is gone to List (its group
// stays), to Get and to Process, and Send stops before its paste: ErrGone
// alone, certain, nothing typed. Run and Read answer as Rex does: rex send
// types into nothing and exits 0, and the screen stays.
func TestAPaneWhoseShellEndedAtOnceIsGone(t *testing.T) {
	f, b, g, root, p := opened(t)
	ctx := t.Context()
	f.endAtOnce(p.ID)
	v, err := b.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(v.Panes))
	for _, q := range v.Panes {
		ids = append(ids, q.ID)
	}
	if !slices.Equal(ids, []string{root.ID}) || len(v.Groups) != 1 || v.Groups[0].ID != g.ID {
		t.Errorf("List with a pane whose shell ended at once = groups %+v, panes %q; want the group and its root alone", v.Groups, ids)
	}
	_, errGet := b.Get(ctx, p.ID)
	_, errProcess := b.Process(ctx, p.ID)
	errSend := b.Send(ctx, p.ID, "hello\nfrom alice")
	for m, err := range map[string]error{"Get": errGet, "Process": errProcess, "Send": errSend} {
		if got := classesOf(err); !slices.Equal(got, []error{terminal.ErrGone}) {
			t.Errorf("%s of a pane whose shell ended at once = %v, classes %v; want ErrGone alone", m, err, got)
		}
	}
	if err := b.Run(ctx, p.ID, "echo hello"); err != nil {
		t.Errorf("Run of a pane whose shell ended at once = %v, want Rex's answer: nil", err)
	}
	if _, err := b.Read(ctx, p.ID, terminal.ReadSpec{Lines: 3}); err != nil {
		t.Errorf("Read of a pane whose shell ended at once = %v, want Rex's answer: its screen", err)
	}
}

func TestAPaneThatClosesDuringListIsLeftOut(t *testing.T) {
	f, b, _, root, p := opened(t)
	listed := rexterm.NewWithRunner(func(ctx context.Context, stdin []byte, args []string) ([]byte, []byte, int, error) {
		out, stderr, code, err := f.run(ctx, stdin, args)
		var res map[string]any
		if err != nil || code != 0 || json.Unmarshal(out, &res) != nil || res["blocks"] == nil {
			return out, stderr, code, err
		}
		for _, q := range res["blocks"].([]any) {
			if q := q.(map[string]any); q["block_id"] == p.ID {
				gone := map[string]any{"error": "stream response \"control-9\" failed: block not found: " + p.ID + " (status=404 code=not_found)"}
				q["com.superlogical.terminal.program_status"], q["com.superlogical.terminal.process"] = gone, gone
				q["com.superlogical.terminal.title"] = gone
			}
		}
		out, _ = json.Marshal(res)
		return out, stderr, code, nil
	}, b.Endpoint())
	v, err := listed.List(t.Context())
	if err != nil || len(v.Panes) != 1 || v.Panes[0].ID != root.ID {
		t.Fatalf("List with a block gone during it = %+v, %v; want the root alone", v, err)
	}
}

// New takes only one session of a local server: an absolute socket (or
// unix:// and one), a session name Rex reads as a label alone, a rex binary
// that exists, and no other backend's endpoint. Rex finds a session by the
// end of its id too and reads a leading - as a flag, so a name of digits,
// of 4 hex characters or more, or with a leading - is refused before any
// call.
func TestNewRefusesAnEndpointItCannotUse(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "rex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		bin  string
		ep   terminal.Endpoint
		ok   bool
	}{
		{"a path", bin, terminal.Endpoint{Name: "magnum-reviews", Socket: "/tmp/rex.sock"}, true},
		{"a unix URL", bin, terminal.Endpoint{Backend: "rex", Name: "magnum-reviews", Socket: "unix:///tmp/rex.sock"}, true},
		{"a relative socket", bin, terminal.Endpoint{Name: "magnum-reviews", Socket: "rex.sock"}, false},
		{"a host's label", bin, terminal.Endpoint{Name: "magnum-reviews", Socket: "staging-a"}, false},
		{"no session", bin, terminal.Endpoint{Socket: "/tmp/rex.sock"}, false},
		{"herdr's endpoint", bin, terminal.Endpoint{Backend: "herdr", Name: "magnum-reviews", Socket: "/tmp/rex.sock"}, false},
		{"no binary", filepath.Join(t.TempDir(), "rex"), terminal.Endpoint{Name: "magnum-reviews", Socket: "/tmp/rex.sock"}, false},
		{"a name of 3 hex characters", bin, terminal.Endpoint{Name: "add", Socket: "/tmp/rex.sock"}, true},
		{"a word with hex characters", bin, terminal.Endpoint{Name: "factory", Socket: "/tmp/rex.sock"}, true},
		{"a name of digits", bin, terminal.Endpoint{Name: "42", Socket: "/tmp/rex.sock"}, false},
		{"a name of 4 hex characters", bin, terminal.Endpoint{Name: "cafe", Socket: "/tmp/rex.sock"}, false},
		{"a name of hex characters in capitals", bin, terminal.Endpoint{Name: "BEEF1", Socket: "/tmp/rex.sock"}, false},
		{"a name of 8 hex characters", bin, terminal.Endpoint{Name: "2ee3b805", Socket: "/tmp/rex.sock"}, false},
		{"a name with a leading -", bin, terminal.Endpoint{Name: "-reviews", Socket: "/tmp/rex.sock"}, false},
	} {
		b, err := rexterm.New(row.bin, row.ep)
		if (err == nil) != row.ok {
			t.Errorf("New of %s = %v", row.name, err)
		}
		if err != nil && row.bin == bin && !errors.Is(err, terminal.ErrInvalidInput) {
			t.Errorf("New of %s = %v, want ErrInvalidInput", row.name, err)
		}
		if err == nil && (b.Endpoint().Backend != rexterm.BackendRex || b.Endpoint().Socket != row.ep.Socket) {
			t.Errorf("New of %s: endpoint %+v", row.name, b.Endpoint())
		}
	}
}

// The traits: Rex splits, keeps ids and labels across a restart, claims
// nothing of the programs (its resume rules are the server's configuration),
// times each status report by its clock, and counts no turns.
func TestTheTraitsAreRexs(t *testing.T) {
	_, b, _, _, _ := opened(t)
	if got, want := b.Traits(), (terminal.Traits{Splits: true, IDsSurviveRestart: true, StatusTimes: true}); got != want {
		t.Fatalf("Traits = %+v, want %+v", got, want)
	}
}

// Focus is one session.focus_block: Rex makes the block's window the
// session's active window and the block its focused one, in the session of
// the endpoint alone, and types nothing. A block that closed is ErrGone, as
// is a block of another session; a server that is not running is
// ErrNoServer.
func TestFocusMakesTheBlocksWindowActiveAndTypesNothing(t *testing.T) {
	f, b, g, root, p := opened(t)
	ctx := t.Context()
	g2, other, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-6"})
	if err != nil {
		t.Fatal(err)
	}
	var fc terminal.Focuser = b
	if err := fc.Focus(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if w, bl := f.focusOf("magnum-reviews"); w != g.ID || bl != p.ID {
		t.Fatalf("after Focus(%s): window %s, block %s; want %s, %s", p.ID, w, bl, g.ID, p.ID)
	}
	if err := fc.Focus(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if w, bl := f.focusOf("magnum-reviews"); w != g2.ID || bl != other.ID {
		t.Fatalf("after Focus(%s): window %s, block %s; want %s, %s", other.ID, w, bl, g2.ID, other.ID)
	}
	if typed := slices.Concat(f.typedInto(root.ID), f.typedInto(p.ID), f.typedInto(other.ID)); len(typed) > 0 {
		t.Fatalf("a focus typed %q", typed)
	}
	if err := b.ClosePane(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := fc.Focus(ctx, p.ID); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Focus of a closed block = %v, want ErrGone", err)
	}
	elsewhere := f.backend("magnum-factory")
	if _, _, err := elsewhere.Open(ctx, terminal.GroupSpec{Label: "task-7"}); err != nil {
		t.Fatal(err)
	}
	if err := elsewhere.Focus(ctx, root.ID); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Focus of another session's block = %v, want ErrGone", err)
	}
	if w, bl := f.focusOf("magnum-reviews"); w != g2.ID || bl != other.ID {
		t.Fatalf("a refused focus moved the focus: window %s, block %s", w, bl)
	}
	f.stop()
	if err := fc.Focus(ctx, root.ID); !errors.Is(err, terminal.ErrNoServer) {
		t.Fatalf("Focus with no server = %v, want ErrNoServer", err)
	}
}
