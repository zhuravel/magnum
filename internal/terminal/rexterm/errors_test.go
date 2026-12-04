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
)

const block = "block:01a23f12-3a7c-7835-bdf6-36d43fee04ab"

// canned is a backend whose every rex run answers what answer gives for
// its arguments.
func canned(answer func(args []string, stdin []byte) (stdout, stderr string, exit int, err error)) *rexterm.Backend {
	return rexterm.NewWithRunner(func(_ context.Context, stdin []byte, args []string) ([]byte, []byte, int, error) {
		out, stderr, exit, err := answer(args, stdin)
		return []byte(out), []byte(stderr), exit, err
	}, terminal.Endpoint{Name: "magnum-reviews", Socket: "/tmp/magnum-test-rex/server.sock"})
}

// failing is canned: every run fails with stderr and exit, or err.
func failing(stderr string, exit int, err error) *rexterm.Backend {
	return canned(func([]string, []byte) (string, string, int, error) { return "", stderr, exit, err })
}

var allClasses = []error{terminal.ErrNoServer, terminal.ErrUnavailable, terminal.ErrGone, terminal.ErrBlocked,
	terminal.ErrTimeout, terminal.ErrUncertain, terminal.ErrUnsupported, terminal.ErrInvalidInput}

func classesOf(err error) []error {
	var out []error
	for _, c := range allClasses {
		if errors.Is(err, c) {
			out = append(out, c)
		}
	}
	return out
}

// Each failure rex reports comes in its class, with Rex's own words as the
// message and the *Error in the chain; Run and Keys add ErrUncertain only
// where input may have arrived. The messages marked probed are Rex 1.0.1's,
// as its CLI wrote them on a server of the probe's own.
func TestRexFailuresComeInTheirClass(t *testing.T) {
	unavailable, noServer := []error{terminal.ErrUnavailable}, []error{terminal.ErrNoServer, terminal.ErrUnavailable}
	gone := []error{terminal.ErrGone}
	for _, row := range []struct {
		name    string
		stderr  string
		exit    int
		err     error
		classes []error
		typed   bool // Run and Keys may have typed
	}{
		{"probed: no socket, or a stale one", "Error: no Rex server is running at /tmp/x/server.sock, and REX_AUTOSTART=0 turns autostart off\n", 4, nil, noServer, false},
		{"probed: a socket without permission", "Error: connecting to Rex server unix:///tmp/x/server.sock: dial unix /tmp/x/server.sock: connect: permission denied\n", 4, nil, unavailable, false},
		{"probed: a stopped server process", "Error: connecting to Rex server unix:///tmp/x/server.sock timed out after 1s; increase --timeout: context deadline exceeded\n", 4, nil,
			unavailable, false},
		{"probed: a closed block", "Error: block target \"" + block + "\" not found\n", 3, nil, gone, false},
		{"probed: a closed session", "Error: session target \"magnum-reviews\" not found\n", 3, nil, gone, false},
		{"probed: two sessions of the label", "Error: session target \"magnum-reviews\" is ambiguous\n  magnum-reviews  …c225d1\n  MAGNUM-REVIEWS  …2783a6\n", 3, nil, unavailable, false},
		{"probed: a key rex does not know", "Error: invalid key \"?\": unknown key \"?\"\n", 2, nil, nil, false},
		{"probed: a request rex refused", "Error: stream response \"control-3\" failed: block not found: " + block + " (status=404 code=not_found)\n", 1, nil, gone, false},
		{"probed: a method rex does not have", "Error: netapi: no handler for method \"x\" (status=404 code=method_not_found)\n", 1, nil,
			[]error{terminal.ErrUnsupported}, false},
		{"probed: a bad payload", "Error: input: validating: label contains control character U+0007 (status=400 code=bad_request)\n", 1, nil, nil, false},
		{"a server error", "Error: stream response \"control-3\" failed: write failed (status=500 code=internal)\n", 1, nil, nil, true},
		{"a request that timed out", "Error: request timed out: context deadline exceeded\n", 1, nil, []error{terminal.ErrTimeout}, true},
		{"no message", "", 1, nil, nil, true},
		{"rex killed by the deadline", "", -1, context.DeadlineExceeded, []error{terminal.ErrTimeout}, true},
		{"rex killed by a cancel", "", -1, context.Canceled, nil, true},
		{"no rex binary", "", -1, errors.New("exec: \"rex\": executable file not found in $PATH"), nil, false},
	} {
		b := failing(row.stderr, row.exit, row.err)
		ctx := t.Context()
		_, errProcess := b.Process(ctx, block)
		_, errRead := b.Read(ctx, block, terminal.ReadSpec{})
		for m, err := range map[string]error{"Process": errProcess, "Read": errRead, "Label": b.Label(ctx, block, "judge")} {
			if got := classesOf(err); !slices.Equal(got, row.classes) {
				t.Errorf("%s: %s = %v, classes %v; want %v", row.name, m, err, got, row.classes)
			}
			if e, ok := errors.AsType[*rexterm.Error](err); !ok || (row.err == nil && !strings.Contains(err.Error(), firstLine(row.stderr))) {
				t.Errorf("%s: %s = %v, want rex's *Error with its message", row.name, m, err)
			} else if row.err != nil && !errors.Is(e, row.err) {
				t.Errorf("%s: %s = %v, want %v in the chain", row.name, m, err, row.err)
			}
		}
		want := row.classes
		if row.typed {
			want = slices.Clone(row.classes)
			want = append(want, terminal.ErrUncertain)
			slices.SortFunc(want, func(a, b error) int { return slices.Index(allClasses, a) - slices.Index(allClasses, b) })
		}
		for m, err := range map[string]error{"Run": b.Run(ctx, block, "echo hello"), "Keys": b.Keys(ctx, block, terminal.KeyEnter)} {
			if got := classesOf(err); !slices.Equal(got, want) {
				t.Errorf("%s: %s = %v, classes %v; want %v", row.name, m, err, got, want)
			}
		}
	}
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimPrefix(s, "Error: "), "\n")
	return s
}

// Rex's message may quote what it was sent; an error never carries the line
// typed into a pane or a pane's environment value.
func TestAnErrorNeverCarriesTheLineOrTheEnvironment(t *testing.T) {
	// Rex's message is cut to its first line, and a batch's arguments hold
	// the script's lines: the quote is of stdin, where the payload is.
	quote := func(_ []string, stdin []byte) string {
		return "refused " + string(stdin) + " (status=400 code=bad_request)"
	}
	// The CLI's own failure, and one call's error in the script's answer
	// (with no session first, so Open's session.create is the call).
	cli := canned(func(args []string, stdin []byte) (string, string, int, error) {
		return "", "Error: " + quote(args, stdin) + "\n", 1, nil
	})
	answer := func(noSession bool) *rexterm.Backend {
		return canned(func(args []string, stdin []byte) (string, string, int, error) {
			if noSession && slices.Contains(args, "-s") {
				return "", "Error: session target \"magnum-reviews\" not found\n", 3, nil
			}
			var in struct{ Calls []json.RawMessage }
			msg, err := json.Marshal("stream response \"control-3\" failed: " + quote(args, stdin))
			if err != nil || json.Unmarshal(stdin, &in) != nil {
				t.Fatalf("the batch's stdin %q: %v", stdin, err)
			}
			results := []string{`{"error":` + string(msg) + `}`}
			for range in.Calls[1:] {
				results = append(results, `{"result":{"blocks":{}}}`)
			}
			return `{"results":[` + strings.Join(results, ",") + `],"session_id":"session:x"}`, "", 0, nil
		})
	}
	ctx := t.Context()
	env := map[string]string{"MAGNUM_AGENT": "mg-talkable-5-judge", "MAGNUM_IDENTITY": "alice-review-bot"}
	open := func(b *rexterm.Backend) error {
		_, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Env: env})
		return err
	}
	split := func(b *rexterm.Backend) error { _, err := b.Split(ctx, block, terminal.PaneSpec{Env: env}); return err }
	for m, err := range map[string]error{
		"Open, rex failed": open(cli), "Open, new_window refused": open(answer(false)), "Open, session.create refused": open(answer(true)),
		"Split, rex failed": split(cli), "Split, new_split refused": split(answer(false)),
		"Run, rex failed": cli.Run(ctx, block, "gh pr view 5 --repo example/repo"),
	} {
		if err == nil || !strings.Contains(err.Error(), "refused") {
			t.Fatalf("%s = %v, want Rex's refusal", m, err)
		}
		for _, secret := range []string{"mg-talkable-5-judge", "alice-review-bot", "gh pr view"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error carries %q: %v", m, secret, err)
			}
		}
	}
}

// A process answer of Rex's maps to the contract's: the shell is the
// block's child, or on macOS the process under login; a tree Rex does not
// give in full has no known shell, so the pane is never an idle shell.
func TestTheShellIsTheBlocksChildOrTheProcessUnderLogin(t *testing.T) {
	login := `{"name":"login","path":"/usr/bin/login","pid":93700,"user":"root","user_id":0}`
	zsh := `{"argv0":"-zsh","cwd":"/tmp/talkable","invoked_path":"/bin/zsh","name":"zsh","path":"/bin/zsh","pid":93714,"user":"alice","user_id":501}`
	bash := `{"argv0":"-bash","cwd":"/tmp/talkable","name":"bash","path":"/usr/bin/bash","pid":4100,"user":"alice","user_id":501}`
	sleep := `{"argv0":"sleep","cwd":"/tmp/talkable/sub","name":"sleep","path":"/bin/sleep","pid":93800,"user":"alice","user_id":501}`
	for _, row := range []struct {
		name   string
		answer string
		want   terminal.Process
		idle   bool
	}{
		{"probed: macOS at the prompt", `{"ancestors":[` + login + `],"child":` + login + `,"foreground":` + zsh + `,"home":"/home/alice"}`,
			terminal.Process{ShellPID: 93714, ForegroundGroup: 93714, Foreground: []terminal.Proc{{PID: 93714, Name: "zsh", Argv: []string{"-zsh"}, Cwd: "/tmp/talkable"}}}, true},
		{"probed: macOS running sleep", `{"ancestors":[` + zsh + `,` + login + `],"child":` + login + `,"foreground":` + sleep + `,"home":"/home/alice"}`,
			terminal.Process{ShellPID: 93714, ForegroundGroup: 93800, Foreground: []terminal.Proc{{PID: 93800, Name: "sleep", Argv: []string{"sleep"}, Cwd: "/tmp/talkable/sub"}}}, false},
		{"Linux at the prompt", `{"child":` + bash + `,"foreground":` + bash + `,"home":"/home/alice"}`,
			terminal.Process{ShellPID: 4100, ForegroundGroup: 4100, Foreground: []terminal.Proc{{PID: 4100, Name: "bash", Argv: []string{"-bash"}, Cwd: "/tmp/talkable"}}}, true},
		{"Linux running sleep", `{"ancestors":[` + bash + `],"child":` + bash + `,"foreground":` + sleep + `,"home":"/home/alice"}`,
			terminal.Process{ShellPID: 4100, ForegroundGroup: 93800, Foreground: []terminal.Proc{{PID: 93800, Name: "sleep", Argv: []string{"sleep"}, Cwd: "/tmp/talkable/sub"}}}, false},
		{"macOS, the ancestors left out", `{"child":` + login + `,"foreground":` + sleep + `,"home":"/home/alice"}`,
			terminal.Process{ForegroundGroup: 93800, Foreground: []terminal.Proc{{PID: 93800, Name: "sleep", Argv: []string{"sleep"}, Cwd: "/tmp/talkable/sub"}}}, false},
		{"no child", `{"foreground":` + zsh + `}`,
			terminal.Process{ForegroundGroup: 93714, Foreground: []terminal.Proc{{PID: 93714, Name: "zsh", Argv: []string{"-zsh"}, Cwd: "/tmp/talkable"}}}, false},
		{"nothing", `{}`, terminal.Process{}, false},
	} {
		b := canned(func([]string, []byte) (string, string, int, error) {
			return `{"results":[{"result":` + row.answer + `}],"session_id":"session:01a23f09-dd58-7173-a9b0-ed5ffb18d907"}`, "", 0, nil
		})
		p, err := b.Process(t.Context(), block)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if fmt.Sprint(p) != fmt.Sprint(row.want) || terminal.IdleShell(p) != row.idle {
			t.Errorf("%s: Process = %+v (idle %v), want %+v (idle %v)", row.name, p, terminal.IdleShell(p), row.want, row.idle)
		}
	}
}

// The visible read is the screen's rows alone, from Rex's two captures: the
// vt capture has every row of the screen, blank ones too, so the screen
// starts the screen's height from its end; the text capture leaves the
// blank rows out. Styled rows, a screen that is not full, a full one and
// the alternate screen (no scrollback) all give the screen.
func TestTheVisibleReadIsTheScreenAlone(t *testing.T) {
	const rows = 5
	styled := "\x1b[0m\x1b[38;5;1mred\x1b[0m    x\x1b[8CT"
	for _, row := range []struct {
		name      string
		text, vt  string
		want, vtW string
	}{
		// 3 rows of scrollback, then the screen: 2 rows and 3 blank ones
		// (the vt capture ends in CRLF, so the CLI adds no newline).
		{"a screen not full", "h1\nh2\nh3\nred    x       T\nalice@example work % \n",
			"h1\r\nh2\r\nh3\r\n" + styled + "\r\nalice@example work % \r\n\r\n\r\n",
			"red    x       T\nalice@example work % ", styled + "\nalice@example work % "},
		// 2 rows of scrollback, then 5 full rows (the CLI adds the newline).
		{"a full screen", "h1\nh2\ns1\ns2\ns3\ns4\nalice@example work % \n", "h1\r\nh2\r\ns1\r\ns2\r\ns3\r\ns4\r\nalice@example work % \n",
			"s1\ns2\ns3\ns4\nalice@example work % ", "s1\ns2\ns3\ns4\nalice@example work % "},
		// no scrollback: 2 rows and 3 blank ones.
		{"the alternate screen", "ALT-ONE\nALT-TWO\n", "ALT-ONE\r\nALT-TWO\r\n\r\n\r\n", "ALT-ONE\nALT-TWO", "ALT-ONE\nALT-TWO"},
		{"an empty screen", "\n", "\r\n\r\n\r\n\r\n", "", ""},
	} {
		b := canned(func(args []string, _ []byte) (string, string, int, error) {
			switch {
			case args[2] == "do":
				return fmt.Sprintf(`{"results":[{"result":{"cell_height_px":16,"cell_width_px":8,"columns":80,"desired":{},"rows":%d}}],"session_id":"session:x"}`, rows), "", 0, nil
			case slices.Contains(args, "vt"):
				return row.vt, "", 0, nil
			}
			return row.text, "", 0, nil
		})
		for ansi, want := range map[bool]string{false: row.want, true: row.vtW} {
			s, err := b.Read(t.Context(), block, terminal.ReadSpec{Source: terminal.Visible, ANSI: ansi})
			if err != nil {
				t.Fatal(err)
			}
			if s.Text != want {
				t.Errorf("%s (ANSI %v): visible = %q, want %q", row.name, ansi, s.Text, want)
			}
		}
	}
}

// fakeBin is a rex binary that prints the REX_ variables of its environment
// and its arguments, echoes its stdin, exits 3 for a "fail" command and
// sleeps for a "sleep" one.
func fakeBin(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "rex")
	script := `#!/bin/sh
case "$3" in
fail) echo 'Error: block target "x" not found' >&2; exit 3 ;;
sleep) exec sleep 10 ;;
esac
env | grep '^REX_' | sort
printf 'args:'; printf ' [%s]' "$@"; echo
cat
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

// The rex the backend runs gets none of magnum's REX_ variables (one could
// point it at another server, session or block, or start a server) and
// REX_AUTOSTART=0; its exit status comes back as it is, and a run the
// context ends is the context's error.
func TestRexRunsWithoutMagnumsRexVariables(t *testing.T) {
	for k, v := range map[string]string{"REX_SERVER": "/tmp/other.sock", "REX_SESSION": "other", "REX_BLOCK": block, "REX_AUTOSTART": "1"} {
		t.Setenv(k, v)
	}
	run := rexterm.ExecRun(fakeBin(t))
	out, stderr, exit, err := run(t.Context(), []byte("hello from stdin"), []string{"-S", "/tmp/rex.sock", "ls", "--json"})
	if err != nil || exit != 0 || len(stderr) > 0 {
		t.Fatalf("run = exit %d, %v, stderr %q", exit, err, stderr)
	}
	want := "REX_AUTOSTART=0\nargs: [-S] [/tmp/rex.sock] [ls] [--json]\nhello from stdin"
	if string(out) != want {
		t.Fatalf("rex saw\n%s\nwant\n%s", out, want)
	}
	if _, stderr, exit, err = run(t.Context(), nil, []string{"-S", "/tmp/rex.sock", "fail"}); err != nil || exit != 3 ||
		!strings.Contains(string(stderr), "not found") {
		t.Fatalf("a failing rex = exit %d, %v, stderr %q", exit, err, stderr)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, _, _, err = run(ctx, nil, []string{"-S", "/tmp/rex.sock", "sleep"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a rex the deadline ended = %v", err)
	}
	if env := rexterm.Env([]string{"PATH=/usr/bin", "REX_CLIENT=x", "HOME=/home/alice"}); !slices.Equal(env,
		[]string{"PATH=/usr/bin", "HOME=/home/alice", "REX_AUTOSTART=0"}) {
		t.Fatalf("Env = %q", env)
	}
}

// A Run whose rex the deadline ends may have typed: ErrTimeout and
// ErrUncertain.
func TestARunTheDeadlineEndsIsUncertain(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "rex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 10\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := rexterm.New(bin, terminal.Endpoint{Name: "magnum-reviews", Socket: "/tmp/magnum-test-rex/server.sock"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err = b.Run(ctx, block, "echo hello")
	if !errors.Is(err, terminal.ErrTimeout) || !errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Run past its deadline = %v, want ErrTimeout and ErrUncertain", err)
	}
}

// Rex's Lua answers spell an empty array {} (probed: a block with no status
// record answers "records": {}, a session with no window no "windows"):
// the adapter reads either as none.
func TestAnEmptyLuaListReadsAsNone(t *testing.T) {
	b := canned(func(args []string, _ []byte) (string, string, int, error) {
		if slices.Contains(args, rexterm.ListScript) {
			return `{"blocks":{},"session_id":"session:x","view":{"label":"magnum-reviews","revision":3,"session_id":"session:x"}}`, "", 0, nil
		}
		return `{"results":[{"result":{"blocks":[{"block_id":"` + block + `","label":"shell","window_id":"window:w"}]}},` +
			`{"result":{"records":{}}},{"result":{"child":{"name":"bash","pid":7},"foreground":{"name":"bash","pid":7}}},` +
			`{"result":{"title":""}}],"session_id":"session:x"}`, "", 0, nil
	})
	if v, err := b.List(t.Context()); err != nil || len(v.Groups)+len(v.Panes) > 0 {
		t.Fatalf("List of a session with no window = %+v, %v", v, err)
	}
	p, err := b.Get(t.Context(), block)
	if err != nil || p.Status != "" || p.Program != "" || p.Group != "window:w" {
		t.Fatalf("Get of a block with no record = %+v, %v", p, err)
	}
}
