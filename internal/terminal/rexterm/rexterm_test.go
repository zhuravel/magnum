package rexterm_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
// List and Get one script each, Run one send with the line on stdin, Keys
// one command per run of named keys or characters, Read one capture (a
// visible read the size and the vt capture).
func TestEachMethodRunsTheRexCommandsItSays(t *testing.T) {
	f, b, g, root, p := opened(t)
	ctx := t.Context()
	sid := f.sessions[0].id
	do := "do -s " + sid + " -e <batch> --args - --json"
	for _, row := range []struct {
		name string
		call func() error
		want []string
	}{
		{"List", func() error { _, err := b.List(ctx); return err }, []string{"do -s " + sid + " -e <list> --args - --json"}},
		{"Get", func() error { _, err := b.Get(ctx, root.ID); return err }, []string{do}},
		{"Label", func() error { return b.Label(ctx, p.ID, "judge") }, []string{do}},
		{"Run", func() error { return b.Run(ctx, root.ID, "echo hello") }, []string{"send -s " + sid + " -b " + root.ID}},
		{"Keys", func() error {
			return b.Keys(ctx, root.ID, terminal.KeyCtrlC, terminal.KeyEsc, "y", "?", terminal.KeyEnter)
		},
			[]string{"send-key -s " + sid + " -b " + root.ID + " ctrl+c escape", "send -s " + sid + " -b " + root.ID,
				"send-key -s " + sid + " -b " + root.ID + " enter"}},
		{"Read recent", func() error {
			_, err := b.Read(ctx, root.ID, terminal.ReadSpec{Source: terminal.Recent, Lines: 3})
			return err
		},
			[]string{"capture -s " + sid + " -b " + root.ID}},
		{"Read unwrapped", func() error { _, err := b.Read(ctx, root.ID, terminal.ReadSpec{}); return err },
			[]string{"capture -s " + sid + " -b " + root.ID + " --unwrap"}},
		{"Read ANSI", func() error {
			_, err := b.Read(ctx, root.ID, terminal.ReadSpec{Source: terminal.RecentUnwrapped, ANSI: true})
			return err
		}, []string{"capture -s " + sid + " -b " + root.ID + " --format vt --unwrap"}},
		{"Read visible", func() error { _, err := b.Read(ctx, root.ID, terminal.ReadSpec{Source: terminal.Visible}); return err },
			[]string{do, "capture -s " + sid + " -b " + root.ID + " --format vt"}},
		{"Process", func() error { _, err := b.Process(ctx, root.ID); return err }, []string{do}},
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
		{"Read visible", func() error { _, err := b.Read(ctx, root.ID, terminal.ReadSpec{Source: terminal.Visible}); return err },
			`com.superlogical.terminal.size {"args":{},"block_id":"` + root.ID + `"}`},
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
// marked session-bound by the script, not by the adapter.
func batchCalls(t *testing.T, stdin string) string {
	t.Helper()
	var in struct {
		Calls []struct {
			Method  string         `json:"method"`
			Session bool           `json:"session"`
			Payload map[string]any `json:"payload"`
		} `json:"calls"`
	}
	if err := json.Unmarshal([]byte(stdin), &in); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range in.Calls {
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
		out = append(out, c.Method+" "+string(p))
	}
	return strings.Join(out, " | ")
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
		`CloseGroup("window:x")`:       b.CloseGroup(ctx, "window:talkable-5"),
		`Get("judge")`:                 get("judge"),
		"Get of a window's id":         get(g.ID),
		`Label("judge")`:               b.Label(ctx, "judge", "x"),
		`ClosePane("judge")`:           b.ClosePane(ctx, "judge"),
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
// reads as unknown, the kind counts only while blocked, and the program is
// the record's app.
func TestTheStatusIsTheProgramsOwnRecord(t *testing.T) {
	for _, row := range []struct {
		name    string
		records []map[string]any
		program string
		status  terminal.Status
		kind    string
	}{
		{"none", nil, "", "", ""},
		{"working", []map[string]any{{"state": "working"}}, "fakeagent", terminal.StatusWorking, ""},
		{"blocked on a permission", []map[string]any{{"state": "blocked", "kind": "permission"}}, "fakeagent", terminal.StatusBlocked, "permission"},
		{"a kind while working", []map[string]any{{"state": "working", "kind": "permission"}}, "fakeagent", terminal.StatusWorking, ""},
		{"a sub-task alone", []map[string]any{{"state": "blocked", "id": "sub/a"}}, "", "", ""},
		{"a sub-task beside", []map[string]any{{"state": "blocked", "id": "sub/a"}, {"state": "done"}}, "fakeagent", terminal.StatusDone, ""},
		{"a new state", []map[string]any{{"state": "thinking"}}, "fakeagent", terminal.StatusUnknown, ""},
		{"the effective app", []map[string]any{{"state": "idle", "app": "claude", "effective_app": "claude-code"}}, "claude-code", terminal.StatusIdle, ""},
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
			if q.Program != row.program || q.Status != row.status || q.Kind != row.kind {
				t.Errorf("%s: pane = program %q, status %q, kind %q; want %q, %q, %q", row.name, q.Program, q.Status, q.Kind,
					row.program, row.status, row.kind)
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

// The traits: Rex splits, keeps ids and labels across a restart, and
// claims nothing of the programs (its resume rules are the server's
// configuration).
func TestTheTraitsAreRexs(t *testing.T) {
	_, b, _, _, _ := opened(t)
	if got, want := b.Traits(), (terminal.Traits{Splits: true, IDsSurviveRestart: true}); got != want {
		t.Fatalf("Traits = %+v, want %+v", got, want)
	}
}
