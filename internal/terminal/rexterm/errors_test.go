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
		{"probed: a block command in a closed session", "Error: block target \"" + block + "\" not found: session scope: session \"magnum-reviews\" not found\n", 3,
			nil, gone, false},
		{"probed: a window's id as a block", "Error: block target \"window:01a23f66-dcbb-743a-8f74-70129c976db3\" not found: \"window:01a23f66-dcbb-743a-8f74-70129c976db3\" is a window ID, not a block\n",
			3, nil, gone, false},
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
		{"rex killed by a signal", "", -1, errors.New("signal: killed"), unavailable, true},
		{"a deadline that ended before rex started", "", -1, rexterm.NotStarted(context.DeadlineExceeded), []error{terminal.ErrTimeout}, false},
		{"a cancel before rex started", "", -1, rexterm.NotStarted(context.Canceled), nil, false},
		{"no rex binary", "", -1, rexterm.NotStarted(errors.New("exec: \"rex\": executable file not found in $PATH")), unavailable, false},
		{"a rex binary that cannot run", "", -1, rexterm.NotStarted(errors.New("fork/exec /opt/rex: permission denied")), unavailable, false},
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
		for m, err := range map[string]error{"Run": b.Run(ctx, block, "echo hello"), "Keys": b.Keys(ctx, block, terminal.KeyEnter),
			"Send": b.Send(ctx, block, "hello\nfrom alice")} {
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
	// The text a Send pastes goes in the batch as JSON writes it: a quote of
	// the batch holds its lines escaped.
	const text = "gh pr view 5 --repo example/repo\n\tthen \"post\" the review"
	for m, err := range map[string]error{
		"Open, rex failed": open(cli), "Open, new_window refused": open(answer(false)), "Open, session.create refused": open(answer(true)),
		"Split, rex failed": split(cli), "Split, new_split refused": split(answer(false)),
		"Run, rex failed":  cli.Run(ctx, block, "gh pr view 5 --repo example/repo"),
		"Send, rex failed": cli.Send(ctx, block, text), "Send, its call refused": answer(false).Send(ctx, block, text),
	} {
		if err == nil || !strings.Contains(err.Error(), "refused") {
			t.Fatalf("%s = %v, want Rex's refusal", m, err)
		}
		for _, secret := range []string{"mg-talkable-5-judge", "alice-review-bot", "gh pr view", "post"} {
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
		// Get reads the same answer as the pane's foreground: the shell alone
		// exactly when Process says an idle shell.
		get := canned(func([]string, []byte) (string, string, int, error) {
			return `{"results":[{"result":{"blocks":[{"block_id":"` + block + `","label":"shell","window_id":"window:w"}]}},{"result":{"records":{}}},` +
				`{"result":` + row.answer + `},{"result":{"title":""}}],"session_id":"session:x"}`, "", 0, nil
		})
		pane, err := get.Get(t.Context(), block)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		want := terminal.Foreground{Known: true, Shell: row.idle, ShellPID: row.want.ShellPID}
		if len(row.want.Foreground) > 0 {
			want.Name, want.Argv0 = row.want.Foreground[0].Name, row.want.Foreground[0].Argv[0]
		}
		if pane.Foreground != want {
			t.Errorf("%s: Get's foreground = %+v, want %+v", row.name, pane.Foreground, want)
		}
	}
}

// tailAnswer is the tail script's answer of a whole output, content (as
// format returns it: with no newline of the CLI's), with the screen's rows
// before and after the read.
func tailAnswer(t *testing.T, content string, rows, rowsAfter int) string {
	t.Helper()
	out, err := json.Marshal(map[string]any{"size": map[string]any{"rows": rows, "columns": 80}, "size_after": map[string]any{"rows": rowsAfter, "columns": 80},
		"offset": 0, "content": content, "eof": true})
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// The visible read is the screen's rows alone, from the vt format, which has
// every row of the screen, blank ones too, so the screen starts the screen's
// height from its end. Styled rows, a screen that is not full, a full one and
// the alternate screen (no scrollback) all give the screen.
func TestTheVisibleReadIsTheScreenAlone(t *testing.T) {
	styled := "\x1b[0m\x1b[38;5;1mred\x1b[0m    x\x1b[8CT"
	history := strings.Repeat("history\r\n", 100)
	for _, row := range []struct {
		name      string
		rows      int // the size call's answer
		vt        string
		want, vtW string
	}{
		// 3 rows of scrollback, then the screen: 2 rows and 3 blank ones
		// (the vt capture ends in CRLF, so the CLI adds no newline).
		{"a screen not full", 5, "h1\r\nh2\r\nh3\r\n" + styled + "\r\nalice@example work % \r\n\r\n\r\n",
			"red    x        T\nalice@example work % ", styled + "\nalice@example work % "},
		// 2 rows of scrollback, then 5 full rows (the CLI adds the newline).
		{"a full screen", 5, "h1\r\nh2\r\ns1\r\ns2\r\ns3\r\ns4\r\nalice@example work % \n",
			"s1\ns2\ns3\ns4\nalice@example work % ", "s1\ns2\ns3\ns4\nalice@example work % "},
		// The alternate screen is the capture alone (probed): what the text
		// capture held a moment before, 100 rows of history, is no part of it.
		{"the alternate screen", 24, "ALT-ONE\r\nALT-TWO\r\n" + strings.Repeat("\r\n", 21), "ALT-ONE\nALT-TWO", "ALT-ONE\nALT-TWO"},
		{"an empty screen", 5, "\r\n\r\n\r\n\r\n", "", ""},
		// The screen grew between the size call and the capture: never more
		// rows than the size said, and the bottom ones.
		{"a screen that grew", 3, history + "g1\r\ng2\r\ng3\r\ng4\r\ng5\n", "g3\ng4\ng5", "g3\ng4\ng5"},
	} {
		// The rows are written as the CLI prints the vt capture, which adds a
		// newline unless the output ends with one; format gives it without.
		content := row.vt
		if !strings.HasSuffix(content, "\r\n") {
			content = strings.TrimSuffix(content, "\n")
		}
		b := canned(func(args []string, _ []byte) (string, string, int, error) {
			if slices.Contains(args, rexterm.TailScript) {
				return tailAnswer(t, content, row.rows, row.rows), "", 0, nil
			}
			t.Errorf("%s: a visible read ran %q, a read of another moment", row.name, args)
			return history, "", 0, nil
		})
		for ansi, want := range map[bool]string{false: row.want, true: row.vtW} {
			s, err := b.Read(t.Context(), block, terminal.ReadSpec{Source: terminal.Visible, ANSI: ansi})
			if err != nil {
				t.Fatal(err)
			}
			if s.Text != want {
				t.Errorf("%s (ANSI %v): visible = %q, want %q", row.name, ansi, s.Text, want)
			}
			if n := strings.Count(s.Text, "\n") + 1; n > row.rows {
				t.Errorf("%s (ANSI %v): %d rows of a %d-row screen", row.name, ansi, n, row.rows)
			}
		}
	}
}

// A screen whose size changed while it was read (a split halves its rows, a
// person resizes the app) is read again, so the rows cut are the screen's of
// the read's own moment; one whose size never settles is cut at the smaller
// height, so no row above the screen shows.
func TestAVisibleReadWhoseSizeChangedIsReadAgain(t *testing.T) {
	const screen = "h1\r\nh2\r\ns1\r\ns2\r\ns3\r\ns4\r\ns5"
	for _, row := range []struct {
		name  string
		sizes [][2]int // each read's rows before and after
		runs  int
		want  string
	}{
		{"steady", [][2]int{{5, 5}}, 1, "s1\ns2\ns3\ns4\ns5"},
		{"resized once", [][2]int{{5, 3}, {3, 3}}, 2, "s3\ns4\ns5"},
		{"never settles", [][2]int{{5, 3}, {3, 5}, {5, 3}}, 3, "s3\ns4\ns5"},
	} {
		runs := 0
		b := canned(func(args []string, _ []byte) (string, string, int, error) {
			s := row.sizes[min(runs, len(row.sizes)-1)]
			runs++
			return tailAnswer(t, screen, s[0], s[1]), "", 0, nil
		})
		s, err := b.Read(t.Context(), block, terminal.ReadSpec{Source: terminal.Visible})
		if err != nil {
			t.Fatal(err)
		}
		if s.Text != row.want || runs != row.runs {
			t.Errorf("%s: visible = %q after %d reads, want %q after %d", row.name, s.Text, runs, row.want, row.runs)
		}
	}
}

// Rex keeps a few of format's results per block (probed: 4), so many reads of
// one pane at once can drop a result between a read's format and its
// blob_read: the read is made again, and a result that keeps going is a busy
// server (ErrUnavailable), never a pane that is gone.
func TestAResultRexDroppedIsReadAgain(t *testing.T) {
	const dropped = `{"error":"stream response \"control-9\" failed: not found: result 7 (status=404 code=not_found)","method":"com.superlogical.terminal.blob_read"}`
	for _, drops := range []int{1, 3} {
		runs := 0
		b := canned(func([]string, []byte) (string, string, int, error) {
			runs++
			if runs <= drops {
				return dropped, "", 0, nil
			}
			return tailAnswer(t, "a\nb\nc", 24, 24), "", 0, nil
		})
		s, err := b.Read(t.Context(), block, terminal.ReadSpec{Lines: 2})
		switch {
		case drops < 3 && (err != nil || s.Text != "b\nc" || runs != drops+1):
			t.Errorf("a result dropped %d times: Read = %q, %v after %d reads; want b and c after %d", drops, s.Text, err, runs, drops+1)
		case drops == 3 && (!errors.Is(err, terminal.ErrUnavailable) || errors.Is(err, terminal.ErrGone) || runs != 3):
			t.Errorf("a result dropped every time: Read = %v (classes %v) after %d reads; want ErrUnavailable after 3", err, classesOf(err), runs)
		}
	}
}

// A tail too long for one of Rex's replies (960 KiB as JSON writes it) is not
// read in parts: the read takes the whole history from `rex capture` and cuts
// its last lines.
func TestARecentReadTooLongForOneReplyReadsTheWholeHistory(t *testing.T) {
	var ran []string
	b := canned(func(args []string, _ []byte) (string, string, int, error) {
		if slices.Contains(args, rexterm.TailScript) {
			ran = append(ran, "tail")
			return `{"offset":1000,"content":"cut short","eof":false}`, "", 0, nil
		}
		ran = append(ran, strings.Join(args[2:], " "))
		return "a\nb\nc\nd\n", "", 0, nil
	})
	s, err := b.Read(t.Context(), block, terminal.ReadSpec{Lines: 2})
	if err != nil || s.Text != "c\nd" {
		t.Fatalf("Read = %q, %v; want the capture's last 2 lines", s.Text, err)
	}
	if want := []string{"tail", "capture -s magnum-reviews -b " + block + " --unwrap"}; !slices.Equal(ran, want) {
		t.Fatalf("ran %q, want %q", ran, want)
	}
}

// Send is one batch: the status, the process, the paste, a wait, the status
// again, Enter. What it says of the input follows the call that ended it:
// before the paste nothing was typed; a paste Rex refused (a 4xx answer: it
// checks a request before it acts) typed nothing; a paste whose answer was
// lost, or that failed in the server, may have arrived; past the paste, the
// paste arrived and the Enter may or may not have. A blocked program refuses
// it with nothing typed, or, blocked once the paste arrived, with the Enter
// held back; a block whose shell ended is gone, with nothing typed.
func TestSendSaysWhatMayHaveArrivedByTheCallThatEndedIt(t *testing.T) {
	const (
		idle    = `{"result":{"records":{}}}`
		blocked = `{"result":{"records":[{"state":"blocked","updated_at":"2026-12-04T10:00:00Z"}]},"blocked":true}`
		ended   = `{"result":{"home":"/home/alice","last_exit":{"exit_code":0}},"ended":true}`
		ready   = idle + `,{"result":{"child":{"pid":3001,"name":"bash"},"foreground":{"pid":3001,"name":"bash"}}}`
		pasted  = `{"result":{}}`
		slept   = `{"slept":0.2}`
		lost    = `{"error":"reading API control: reading control message: failed to get reader: failed to read frame header: EOF"}`
		gone    = `{"error":"stream response \"control-3\" failed: block not found (status=404 code=not_found)"}`
		bad     = `{"error":"stream response \"control-3\" failed: input: validating: text (status=400 code=bad_request)"}`
		broke   = `{"error":"stream response \"control-3\" failed: write failed (status=500 code=internal)"}`
		late    = `{"error":"stream response \"control-3\" failed: request timed out (status=504 code=timeout)"}`
	)
	// certain is an error in classes cls and no other (nil classes: no error).
	certain := func(cls ...error) []error { return append([]error{}, cls...) }
	uncertain := func(cls ...error) []error { return append(cls, terminal.ErrUncertain) }
	for _, row := range []struct {
		name    string
		answer  string
		classes []error
	}{
		{"the program blocked", blocked, certain(terminal.ErrBlocked)},
		{"the pane gone", gone, certain(terminal.ErrGone)},
		{"the connection lost before the paste", lost, certain(terminal.ErrUnavailable)},
		{"the shell ended", idle + "," + ended, certain(terminal.ErrGone)},
		{"the process's answer lost", idle + "," + lost, certain(terminal.ErrUnavailable)},
		{"the paste refused", ready + "," + bad, certain()},
		{"the paste of a pane gone", ready + "," + gone, certain(terminal.ErrGone)},
		{"the paste failed in the server", ready + "," + broke, uncertain()},
		{"the paste's answer lost", ready + "," + lost, uncertain(terminal.ErrUnavailable)},
		{"the paste timed out", ready + "," + late, uncertain(terminal.ErrTimeout)},
		{"the program blocked on the paste", ready + "," + pasted + "," + slept + "," + blocked, uncertain(terminal.ErrBlocked)},
		{"the second status lost", ready + "," + pasted + "," + slept + "," + lost, uncertain(terminal.ErrUnavailable)},
		{"the pane gone after the paste", ready + "," + pasted + "," + slept + "," + gone, uncertain(terminal.ErrGone)},
		{"Enter refused", ready + "," + pasted + "," + slept + "," + idle + "," + bad, uncertain()},
		{"Enter lost", ready + "," + pasted + "," + slept + "," + idle + "," + lost, uncertain(terminal.ErrUnavailable)},
		{"done", ready + "," + pasted + "," + slept + "," + idle + `,{"result":{"bytes_written":1}}`, nil},
		{"an answer of fewer calls with no error", ready + "," + pasted, uncertain()},
	} {
		b := canned(func([]string, []byte) (string, string, int, error) {
			return `{"results":[` + row.answer + `],"session_id":"session:x"}`, "", 0, nil
		})
		err := b.Send(t.Context(), block, "Review PR #12.\nThen post.")
		want := slices.SortedFunc(slices.Values(row.classes), func(a, b error) int { return slices.Index(allClasses, a) - slices.Index(allClasses, b) })
		if got := classesOf(err); !slices.Equal(got, want) || (row.classes == nil) != (err == nil) {
			t.Errorf("%s: Send = %v, classes %v; want %v", row.name, err, got, want)
		}
	}
	unreadable := canned(func([]string, []byte) (string, string, int, error) { return "not json", "", 0, nil })
	if err := unreadable.Send(t.Context(), block, "hello"); !errors.Is(err, terminal.ErrUncertain) {
		t.Errorf("Send whose answer rex wrote but no one can read = %v, want ErrUncertain: the script ran", err)
	}
}

// A row of the vt capture reads as the text capture writes it: no style or
// other control sequence, a run of cells skipped (ESC [ n C) as n spaces.
// The probed pairs are the two captures of one screen of Rex 1.0.1.
func TestAVTRowReadsAsTheTextCaptureHasIt(t *testing.T) {
	for _, row := range []struct{ name, vt, text string }{
		{"probed: a color and a tab", "\x1b[0m\x1b[38;5;1mred\x1b[0m  mid  \x1b[6CTAB|", "red  mid        TAB|"},
		{"probed: wide characters", "漢字 wide 🙂 end", "漢字 wide 🙂 end"},
		{"probed: trailing spaces", "trail   ", "trail   "},
		{"probed: a background color", "\x1b[0m\x1b[48;5;4m      \x1b[0m bg", "       bg"},
		{"probed: tabs", "a\x1b[7Cb\x1b[7Cc", "a       b       c"},
		{"a skip of no count", "a\x1b[Cb\x1b[0Cc", "a b c"},
		{"a link", "\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x07 end", "link end"},
		{"a character set", "\x1b(Bbox\x1b)0", "box"},
		{"a sequence cut at the end", "row\x1b[38;5", "row"},
		{"a lone escape", "row\x1b", "row"},
		{"a control byte", "a\x07b\x7fc", "abc"},
	} {
		if got := rexterm.PlainRow(row.vt); got != row.text {
			t.Errorf("%s: %q reads %q, want %q", row.name, row.vt, got, row.text)
		}
	}
}

// fakeBin is a rex binary that notes each run in the file runs beside it,
// prints the REX_ variables of its environment and its arguments, echoes its
// stdin, exits 3 for a "fail" command, sleeps a minute for a "sleep" one, and
// for a "made" one prints "made" and exits 0 while a child of its holds its
// output open for 2.5 seconds.
func fakeBin(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "rex")
	script := `#!/bin/sh
echo "$*" >> "$(dirname "$0")/runs"
case "$3" in
fail) echo 'Error: block target "x" not found' >&2; exit 3 ;;
sleep) exec sleep 60 ;;
made) echo made; (sleep 2.5 &); exit 0 ;;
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
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 60\n"), 0o700); err != nil {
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

// A context that ends kills rex at once: the run ends with the context's
// error, not when rex would have, a minute later.
func TestTheContextKillsRex(t *testing.T) {
	run := rexterm.ExecRun(fakeBin(t))
	for name, ctxOf := range map[string]func() (context.Context, context.CancelFunc){
		"a deadline": func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(t.Context(), 200*time.Millisecond)
		},
		"a cancel": func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(200*time.Millisecond, cancel)
			return ctx, cancel
		},
	} {
		ctx, cancel := ctxOf()
		start := time.Now()
		_, _, exit, err := run(ctx, nil, []string{"-S", "/tmp/rex.sock", "sleep"})
		took := time.Since(start)
		cancel()
		if took > 5*time.Second {
			t.Errorf("%s: the run took %s, rex was not killed", name, took)
		}
		if err == nil || !errors.Is(err, ctx.Err()) || exit != -1 {
			t.Errorf("%s: the run = exit %d, %v; want the context's error", name, exit, err)
		}
	}
}

// A context that ended before rex started typed nothing: Run and Keys fail
// with the context's error in the chain and its class, never ErrUncertain,
// and rex never ran.
func TestAContextThatEndedBeforeRexStartedTypedNothing(t *testing.T) {
	bin := fakeBin(t)
	b, err := rexterm.New(bin, terminal.Endpoint{Name: "magnum-reviews", Socket: "/tmp/magnum-test-rex/server.sock"})
	if err != nil {
		t.Fatal(err)
	}
	expired, cancelExpired := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancelExpired()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, ctx := range map[string]context.Context{"a deadline": expired, "a cancel": cancelled} {
		for m, err := range map[string]error{"Run": b.Run(ctx, block, "echo hello"), "Keys": b.Keys(ctx, block, "y", terminal.KeyEnter)} {
			if !errors.Is(err, ctx.Err()) || errors.Is(err, terminal.ErrUncertain) ||
				errors.Is(err, terminal.ErrTimeout) != errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Errorf("%s with %s that ended = %v, classes %v; want the context's error, certain", m, name, err, classesOf(err))
			}
		}
	}
	if runs, err := os.ReadFile(filepath.Join(filepath.Dir(bin), "runs")); err == nil {
		t.Errorf("rex ran: %q", runs)
	}
}

// A rex that exited 0 did what it was asked, even when the context ended
// while its output was read: the run is a success, not the context's error.
// The deadline (1s) leaves a loaded machine time to start rex, and the
// child's hold on the output (2.5s) outlasts it.
func TestARexThatSucceededAsTheContextEndedIsASuccess(t *testing.T) {
	run := rexterm.ExecRun(fakeBin(t))
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	out, _, exit, err := run(ctx, nil, []string{"-S", "/tmp/rex.sock", "made"})
	if ctx.Err() == nil {
		t.Fatal("the context did not end during the run: the test proves nothing")
	}
	if err != nil || exit != 0 || !strings.HasPrefix(string(out), "made\n") {
		t.Fatalf("the run = exit %d, %v, output %q; want rex's success", exit, err, out)
	}
}

// A lost connection is a server that cannot be reached: a script's call
// whose error carries no API status (probed: the server stopped while a
// script ran) is ErrUnavailable, whichever call of the script it was.
func TestALostConnectionIsUnavailable(t *testing.T) {
	const lost = "reading API control: reading control message: failed to get reader: failed to read frame header: EOF"
	b := canned(func(args []string, _ []byte) (string, string, int, error) {
		switch {
		case slices.Contains(args, rexterm.ListScript):
			return `{"error":"` + lost + `","method":"com.superlogical.terminal.process","session_id":"session:x"}`, "", 0, nil
		case slices.Contains(args, rexterm.TailScript):
			return `{"error":"` + lost + `","method":"com.superlogical.terminal.format"}`, "", 0, nil
		}
		return `{"results":[{"error":"` + lost + `"}],"session_id":"session:x"}`, "", 0, nil
	})
	ctx := t.Context()
	_, errList := b.List(ctx)
	_, errGet := b.Get(ctx, block)
	_, _, errOpen := b.Open(ctx, terminal.GroupSpec{})
	_, errSplit := b.Split(ctx, block, terminal.PaneSpec{})
	_, errProcess := b.Process(ctx, block)
	_, errRead := b.Read(ctx, block, terminal.ReadSpec{Source: terminal.Visible})
	_, errLines := b.Read(ctx, block, terminal.ReadSpec{Lines: 3})
	for m, err := range map[string]error{"List": errList, "Get": errGet, "Open": errOpen, "Split": errSplit, "Process": errProcess,
		"Read": errRead, "Read of lines": errLines, "Label": b.Label(ctx, block, "judge"), "ClosePane": b.ClosePane(ctx, block),
		"CloseGroup":                     b.CloseGroup(ctx, "window:01a23f66-dcbb-743a-8f74-70129c976db3"),
		"Send, its status's answer lost": b.Send(ctx, block, "hello")} {
		if got := classesOf(err); !slices.Equal(got, []error{terminal.ErrUnavailable}) || !strings.Contains(err.Error(), "EOF") {
			t.Errorf("%s with the connection lost = %v, classes %v; want ErrUnavailable with Rex's message", m, err, got)
		}
	}
}
