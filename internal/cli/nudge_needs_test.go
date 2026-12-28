package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
)

// testNeedsCommand is [nudge] needs_command as the README shows it: an ssh to
// the server that runs `magnum needs --json` there.
var testNeedsCommand = []string{"ssh", "-o", "BatchMode=yes", "server", "magnum needs --json"}

// needsHarness is the nudges' harness with [nudge] needs_command set, its
// answer scripted by answer (nil: the JSON of list), and a read of this
// machine's registries that fails the test.
type needsHarness struct {
	*nudgeHarness
	list   needyou.List
	answer func(execx.Cmd) (execx.Result, error)
}

func newNeedsHarness(t *testing.T, rules ...execx.Rule) *needsHarness {
	t.Helper()
	nh := &needsHarness{}
	ssh := execx.Rule{Prefix: testNeedsCommand[:1], Fn: func(c execx.Cmd) (execx.Result, error) {
		if nh.answer != nil {
			return nh.answer(c)
		}
		return execx.Result{Stdout: needsJSONText(t, nh.list)}, nil
	}}
	nh.nudgeHarness = newNudgeHarness(t, append(rules, ssh)...)
	cfg := *nh.ctx.preset
	cfg.Nudge.NeedsCommand = slices.Clone(testNeedsCommand)
	nh.ctx.preset = &cfg
	nh.list = needyou.List{At: nh.now, Factory: true, Review: true}
	nudgeSys.Needs = func(context.Context, *Context) (needyou.List, error) {
		t.Error("the nudges read this machine's registries while needs_command is set")
		return needyou.List{}, nil
	}
	return nh
}

// needsJSONText is l as `magnum needs --json` prints it.
func needsJSONText(t *testing.T, l needyou.List) []byte {
	t.Helper()
	b, err := json.Marshal(needsJSONOf(l, nil))
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

// With [nudge] needs_command set, a pass reads what waits on you from the
// command's stdout, in the shape `magnum needs --json` prints, and never
// opens this machine's registries: the nudges stay on the Mac while the
// daemons run on a server. The command runs with no terminal and a timeout
// of its own. A click on a notification runs nothing here (the wait's
// place is the server's), in `magnum nudge test` too.
func TestTheNudgesReadWhatWaitsOnYouFromNeedsCommand(t *testing.T) {
	h := newNeedsHarness(t)
	h.list.Items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now.Add(-2*time.Hour))}
	h.loop(t).pass(t.Context())
	if got, want := h.said(), []string{"Heads up. talkable twelve three sixty-three Upgrade Alpine: your call."}; !slices.Equal(got, want) {
		t.Fatalf("said %q, want %q", got, want)
	}
	calls := h.fake.CallsWithPrefix("ssh")
	if len(calls) != 1 || !slices.Equal(append([]string{calls[0].Name}, calls[0].Args...), testNeedsCommand) ||
		calls[0].Timeout != nudgeNeedsTimeout || !calls[0].NoTTY || calls[0].Stdin != nil {
		t.Fatalf("needs_command ran as %+v, want its argv with no terminal, no stdin and a timeout of %s", calls, nudgeNeedsTimeout)
	}
	notes := h.fake.CallsWithPrefix(testNotifier)
	if len(notes) != 1 || slices.Contains(notes[0].Args, "-execute") || !slices.Contains(notes[0].Args, "example/talkable#12363") {
		t.Fatalf("notifications %v, want one for the item with no click", notes)
	}
	if code := h.run("nudge", "test", "Hello."); code != 0 {
		t.Fatalf("nudge test: %d: %s", code, h.stderr)
	}
	if notes := h.fake.CallsWithPrefix(testNotifier); len(notes) != 2 || slices.Contains(notes[1].Args, "-execute") {
		t.Errorf("nudge test's notification %v, want it with no click", notes)
	}
}

// A needs_command that gives no list (it exits non-zero, runs out of time,
// does not start, prints more than the cap, prints what is not JSON, or
// JSON that is not the list `magnum needs --json` prints, or names a key
// magnum never makes) leaves what waits on you unknown, never empty: both
// daemons' lists count as unread, so nothing new is said, no wait heard is
// forgotten and none is said again when the list is back. Each cause (its
// exit, its timeout, its start, its size, its JSON, its shape) is logged
// once, in words of its own that never quote its output, and so is its
// answer again.
func TestANeedsCommandThatGivesNoListLeavesTheWaitsUnknown(t *testing.T) {
	h := newNeedsHarness(t)
	item := talkable(12363, "Upgrade Alpine", h.now.Add(-2*time.Hour))
	h.list.Items = []needyou.Item{item}
	n := h.loop(t)
	n.pass(t.Context())
	if got := h.said(); len(got) != 1 {
		t.Fatalf("the first pass said %q, want the item", got)
	}
	good := string(needsJSONText(t, h.list))
	shaped := func(edit func(m map[string]any)) string {
		var m map[string]any
		if err := json.Unmarshal([]byte(good), &m); err != nil {
			t.Fatal(err)
		}
		edit(m)
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	item0 := func(m map[string]any) map[string]any { return m["items"].([]any)[0].(map[string]any) }
	out := func(s string) func(execx.Cmd) (execx.Result, error) {
		return func(execx.Cmd) (execx.Result, error) { return execx.Result{Stdout: []byte(s)}, nil }
	}
	failed := func(res execx.Result, err error) func(execx.Cmd) (execx.Result, error) {
		return func(c execx.Cmd) (execx.Result, error) {
			if re, ok := errors.AsType[*execx.RunError](err); ok {
				re.Cmd = c
			}
			return res, err
		}
	}
	for _, tc := range []struct {
		name   string
		answer func(execx.Cmd) (execx.Result, error)
		words  string
	}{
		{"ssh fails", failed(execx.Result{Code: 255, Stderr: []byte("SECRET-STDERR")}, &execx.ExitError{Code: 255}), "exited with status 255"},
		{"too slow", failed(execx.Result{Code: -1}, &execx.RunError{Err: context.DeadlineExceeded}), "did not end within 15s"},
		{"not there", failed(execx.Result{Code: -1}, &execx.RunError{Err: &exec.Error{Name: "ssh", Err: exec.ErrNotFound}}), "did not start"},
		{"too much", out(good[:len(good)-2] + strings.Repeat(" ", nudgeNeedsMax) + "}"), "more than 4 MiB"},
		{"not JSON", out("Welcome to SECRET-BANNER\n" + good), "not JSON"},
		{"two values", out(good + good), "not JSON"},
		{"no items", out(shaped(func(m map[string]any) { delete(m, "items") })), `no "items"`},
		{"no review", out(shaped(func(m map[string]any) { delete(m, "review") })), `no "review"`},
		{"a count that is not the items'", out(shaped(func(m map[string]any) { m["count"] = 0 })), "count"},
		{"a key that reads as a flag", out(shaped(func(m map[string]any) { item0(m)["key"] = "--config=/tmp/SECRET" })), "key"},
		{"a key over two lines", out(shaped(func(m map[string]any) { item0(m)["key"] = "example/talkable#1\nSECRET" })), "key"},
		{"no key", out(shaped(func(m map[string]any) { item0(m)["key"] = "" })), "key"},
		{"an unknown daemon", out(shaped(func(m map[string]any) { item0(m)["daemon"] = "SECRET-daemon" })), "daemon"},
	} {
		h.answer = tc.answer
		for range 2 {
			h.now = h.now.Add(15 * time.Second)
			if err := n.pass(t.Context()); err != nil {
				t.Fatalf("%s: the pass ended the loop: %v", tc.name, err)
			}
		}
		l, err := nudgeRemoteNeeds(t.Context(), h.fake, testNeedsCommand, h.now)
		if ne, ok := errors.AsType[*nudgeNeedsError](err); !ok || !strings.Contains(ne.words, tc.words) || strings.Contains(ne.words, "SECRET") ||
			l.Len() != 0 || l.Factory || l.Review {
			t.Errorf("%s: the read gave %+v, %v; want no item, neither list read, and words that say %q", tc.name, l, err, tc.words)
		}
		rec, ok, err := readNudgeRecord(h.ctx.Layout)
		if err != nil || !ok {
			t.Fatalf("%s: the record: %v %v", tc.name, ok, err)
		}
		if _, kept := rec.State.Items[item.Key]; !kept || len(rec.State.Unread) != 2 {
			t.Errorf("%s: the state %+v, want the item kept and both lists unread", tc.name, rec.State)
		}
	}
	if got := h.said(); len(got) != 1 {
		t.Errorf("said %q while the list was unknown, want nothing more", got)
	}
	// One line per cause: its exit, its timeout, its start, its size, its JSON and its shape.
	if got := strings.Count(h.log.String(), "needs_command gave no list"); got != 6 {
		t.Errorf("the failures were logged %d times, want once per cause (6):\n%s", got, h.log)
	}
	if strings.Contains(h.log.String(), "SECRET") || strings.Contains(h.log.String(), "server") {
		t.Errorf("the log holds the command's output or its command line:\n%s", h.log)
	}
	h.answer = nil
	for range 2 {
		h.now = h.now.Add(30 * time.Second)
		n.pass(t.Context())
	}
	if got := h.said(); len(got) != 1 {
		t.Errorf("the list back said %q again, want nothing new", got)
	}
	if rec, _, _ := readNudgeRecord(h.ctx.Layout); len(rec.State.Unread) != 0 {
		t.Errorf("the lists are still unread after the list came back: %+v", rec.State.Unread)
	}
	if got := strings.Count(h.log.String(), "needs_command gives the list again"); got != 1 {
		t.Errorf("the answer again was logged %d times, want once:\n%s", got, h.log)
	}
}

// A list needs_command gives without the factory daemon's part says the
// factory daemon does not run there, once, whatever runs on this machine,
// and a list it does not give logs nothing more than its cause.
func TestAFactoryOffOnTheServerIsSaidOnce(t *testing.T) {
	h := newNeedsHarness(t)
	h.list.Factory = false
	nudgeSys.FactoryRuns = func(*Context) bool { return true } // this machine's own factory daemon runs: not the server's
	n := h.loop(t)
	for range 14 {
		n.pass(t.Context())
		h.now = h.now.Add(time.Minute)
	}
	if got := strings.Count(h.log.String(), "the factory daemon does not run"); got != 1 {
		t.Errorf("the factory being off was said %d times, want once:\n%s", got, h.log)
	}
	h.answer = func(execx.Cmd) (execx.Result, error) { return execx.Result{Code: 255}, &execx.ExitError{Code: 255} }
	for range 14 {
		n.pass(t.Context())
		h.now = h.now.Add(time.Minute)
	}
	if log := h.log.String(); strings.Count(log, "needs_command gave no list") != 1 || strings.Contains(log, "list is not read") {
		t.Errorf("an unknown list was logged more than once, or as a daemon's list not read:\n%s", log)
	}
}

// With needs_command set the Mac runs no daemon, so no daemon-restart or
// factory install restarts the nudges, and the loop reads no registry that
// a newer build could migrate: each pass looks at the binary on disk, as
// the daemons do. A new build that passes its check (`magnum version`,
// then `magnum config`) ends the run non-zero, for launchd to start it; one
// that fails its check is logged once, and the nudges go on with this
// build. The same build is never checked twice.
func TestANewBuildRestartsTheNudgesThatReadNeedsCommand(t *testing.T) {
	checkFails := false
	h := newNeedsHarness(t)
	bin := h.ctx.Layout.Binary()
	h.fake.Rules = append([]execx.Rule{{Prefix: []string{bin}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if checkFails && slices.Equal(c.Args, []string{"version"}) {
			return execx.Result{Code: 2}, &execx.ExitError{Cmd: c, Code: 2, Stderr: "dyld: broken"}
		}
		return execx.Result{Stdout: []byte("magnum v9.9.9\n")}, nil
	}}}, h.fake.Rules...)
	h.writeBinary(t)
	n := h.loop(t)
	for range 3 {
		if err := n.pass(t.Context()); err != nil {
			t.Fatalf("a pass on the same build: %v", err)
		}
		h.now = h.now.Add(30 * time.Second)
	}
	if calls := h.fake.CallsWithPrefix(bin); len(calls) != 0 {
		t.Fatalf("checked the build it runs: %v", calls)
	}
	rebuild := func(content string) {
		if err := os.Remove(bin); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n# "+content+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	checkFails = true
	rebuild("a broken build")
	for range 3 {
		if err := n.pass(t.Context()); err != nil {
			t.Fatalf("a pass after a build that fails its check: %v", err)
		}
		h.now = h.now.Add(30 * time.Second)
	}
	if got := len(h.fake.CallsWithPrefix(bin, "version")); got != 1 {
		t.Errorf("the broken build was checked %d times, want once", got)
	}
	if got := strings.Count(h.log.String(), "fails its check"); got != 1 {
		t.Errorf("the failed check was logged %d times, want once:\n%s", got, h.log)
	}
	if got := h.said(); len(got) != 0 {
		t.Errorf("said %q", got)
	}

	checkFails = false
	rebuild("a good build")
	if err := n.pass(t.Context()); !errors.Is(err, errNudgeRebuilt) {
		t.Fatalf("a pass after a good build: %v, want errNudgeRebuilt", err)
	}
	if calls := h.fake.CallsWithPrefix(bin, "config"); len(calls) != 1 {
		t.Errorf("the good build's configuration check ran %d times, want once", len(calls))
	}

	nudgeSys.Ticker = func(time.Duration) (<-chan time.Time, func()) {
		rebuild("a newer build") // after the run's start: its first pass finds it
		return make(chan time.Time), func() {}
	}
	daemonSys.Signals = func() (context.Context, context.CancelFunc) { // a run that misses it ends, never hangs
		return context.WithTimeout(t.Context(), 20*time.Second)
	}
	if code := h.run("nudge", "run"); code != 1 {
		t.Errorf("nudge run: exit %d, want 1 for launchd to start the new build; stderr %s", code, h.stderr)
	}
}

// `magnum nudge status` names needs_command as where the list comes from,
// and while it gives none says that what waits on you is unknown, with its
// cause, never that nothing waits.
func TestNudgeStatusSaysTheListIsUnknownWhileNeedsCommandFails(t *testing.T) {
	h := newNeedsHarness(t, daemonRuleExit([]string{"launchctl", "print"}, 113, "Could not find service"))
	h.list.Items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	if code := h.run("nudge", "status"); code != 0 {
		t.Fatalf("status: %d: %s", code, h.stderr)
	}
	out := h.stdout.String()
	if !strings.Contains(out, "the list from needs_command ("+strings.Join(testNeedsCommand, " ")+")") ||
		!strings.Contains(out, `next: "Heads up.`) {
		t.Errorf("status with the list:\n%s", out)
	}
	h.stdout.Reset()
	h.answer = func(execx.Cmd) (execx.Result, error) { return execx.Result{Code: 255}, &execx.ExitError{Code: 255} }
	if code := h.run("nudge", "status"); code != 0 {
		t.Fatalf("status: %d: %s", code, h.stderr)
	}
	if out := h.stdout.String(); !strings.Contains(out, "next: unknown: needs_command gave no list (it exited with status 255)") ||
		strings.Contains(out, "nothing waits") {
		t.Errorf("status while needs_command fails:\n%s", out)
	}
}

// Off macOS the nudges do not run: `magnum nudge install` refuses in one
// line that says they run on the Mac, and writes and loads nothing; doctor
// skips them with that reason, enabled or not; a daemon's restart leaves
// them alone.
func TestTheNudgesRunOnTheMacOnly(t *testing.T) {
	h := newNudgeHarness(t)
	h.writeBinary(t)
	t.Cleanup(execx.SetHostOS("linux"))
	if code := h.run("nudge", "install"); code != 1 {
		t.Fatalf("install off macOS: %d", code)
	}
	if errs := h.stderr.String(); strings.Count(errs, "\n") != 1 || !strings.Contains(errs, "the nudges run on the Mac") {
		t.Errorf("stderr: %q, want one line saying the nudges run on the Mac", errs)
	}
	if len(h.fake.Calls) != 0 {
		t.Errorf("install off macOS ran %v", h.fake.Calls)
	}
	restartNudges(t.Context(), loaded(t, h.ctx), h.fake, 501, "daemon-restart")
	if len(h.fake.Calls) != 0 || h.stdout.Len() != 0 {
		t.Errorf("a daemon's restart off macOS ran %v and said %q", h.fake.Calls, h.stdout)
	}
	for _, enabled := range []bool{true, false} {
		n := config.DefaultNudge()
		n.Enabled, n.Notifier = enabled, "/opt/bin/terminal-notifier"
		cs := doctorNudge(t.Context(), doctorDeps{Config: &config.Config{Nudge: n}, Layout: paths.Layout{Home: t.TempDir()},
			Executable: func(string) bool { return false }})
		if len(cs) != 1 || cs[0].Status != doctorSkip || !strings.Contains(cs[0].Detail, "the nudges run on the Mac") {
			t.Errorf("doctor off macOS, enabled %v: %+v, want one SKIP saying the nudges run on the Mac", enabled, cs)
		}
	}
}

// Doctor checks needs_command's program while it is set, whether the voice
// is on or not: a path that is no executable file warns, and so does a
// bare name on no directory of doctor's own PATH, since no pass would then
// read what waits on you.
func TestDoctorChecksTheNeedsCommandsProgram(t *testing.T) {
	const notifier = "/opt/bin/terminal-notifier"
	check := func(argv []string, voice bool, executable ...string) (doctorCheck, bool) {
		t.Helper()
		n := config.DefaultNudge()
		n.Enabled, n.Voice, n.Notifier, n.NeedsCommand = true, voice, notifier, argv
		d := doctorDeps{Config: &config.Config{Nudge: n}, Layout: paths.Layout{Home: t.TempDir()},
			Executable: func(p string) bool { return p == notifier || slices.Contains(executable, p) },
			Getenv: func(k string) string {
				if k == "PATH" {
					return "/usr/bin:/opt/tools"
				}
				return ""
			}}
		for _, c := range doctorNudge(t.Context(), d) {
			if c.Name == "nudge needs" {
				return c, true
			}
		}
		return doctorCheck{}, false
	}
	if c, ok := check(testNeedsCommand, false, "/usr/bin/ssh"); !ok || c.Status != doctorPass || !strings.Contains(c.Detail, "/usr/bin/ssh") {
		t.Errorf("ssh on PATH with the voice off: %+v %v", c, ok)
	}
	if c, ok := check(testNeedsCommand, true); !ok || c.Status != doctorWarn || !strings.Contains(c.Detail, "doctor's own PATH") ||
		!strings.Contains(c.Fix, "needs_command") {
		t.Errorf("ssh on no directory of PATH: %+v %v", c, ok)
	}
	if c, ok := check([]string{"/opt/bin/server-needs"}, true); !ok || c.Status != doctorWarn || !strings.Contains(c.Detail, "not an executable file") {
		t.Errorf("a path that is no executable file: %+v %v", c, ok)
	}
	if c, ok := check(nil, true); !ok || c.Status != doctorSkip || !strings.Contains(c.Detail, "needs_command is empty") {
		t.Errorf("no needs_command: %+v %v, want a SKIP saying it is empty", c, ok)
	}
}
