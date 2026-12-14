package cli

import (
	"context"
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

// testOnCall is [nudge] on_call_command's program in the call tests.
const testOnCall = "/opt/bin/on-call"

// newCallHarness is the nudge harness with [nudge] on_call_command set to
// testOnCall --mic, whose answers rules give (matched first).
func newCallHarness(t *testing.T, rules ...execx.Rule) *nudgeHarness {
	t.Helper()
	h := newNudgeHarness(t, rules...)
	cfg := *h.ctx.preset
	cfg.Nudge.OnCallCommand = []string{testOnCall, "--mic"}
	h.ctx.preset = &cfg
	return h
}

// The runner asks on_call_command only on a pass that would say a line: a
// pass with nothing to say spawns no process. While it exits 0 the pass
// posts its notification with no chime and says nothing; the first pass
// after the call (it exits 1) says what the call held back and posts no
// notification again. The command runs with a timeout of 5 s, and the
// record says the pass was on a call.
func TestTheCallCheckRunsOnlyOnAPassThatWouldSayALine(t *testing.T) {
	code := 0
	h := newCallHarness(t, execx.Rule{Prefix: []string{testOnCall}, Fn: func(execx.Cmd) (execx.Result, error) {
		if code != 0 {
			return execx.Result{Code: code}, &execx.ExitError{Code: code}
		}
		return execx.Result{}, nil
	}})
	n := h.loop(t)
	n.pass(t.Context())
	if calls := h.fake.CallsWithPrefix(testOnCall); len(calls) != 0 {
		t.Fatalf("a pass with nothing to say ran the call check: %v", calls)
	}
	h.now = h.now.Add(30 * time.Second)
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	n.pass(t.Context())
	calls := h.fake.CallsWithPrefix(testOnCall)
	if len(calls) != 1 || !slices.Equal(calls[0].Args, []string{"--mic"}) || calls[0].Timeout != 5*time.Second {
		t.Fatalf("the call check: %+v, want one run of %s --mic with a 5s timeout", calls, testOnCall)
	}
	notes := h.fake.CallsWithPrefix(testNotifier)
	if got := h.said(); len(got) != 0 || len(notes) != 1 || slices.Contains(notes[0].Args, "-sound") {
		t.Fatalf("on a call: said %q, posted %v; want nothing said and the new item's note with no sound", got, notes)
	}
	if rec, _, err := readNudgeRecord(h.ctx.Layout); err != nil || !rec.OnCall || rec.Hold != "" {
		t.Errorf("the record of a pass on a call: %+v %v, want on_call and no full hold", rec, err)
	}
	h.now, code = h.now.Add(30*time.Second), 1
	n.pass(t.Context())
	want := []string{"Heads up. talkable twelve three sixty-three Upgrade Alpine: your call."}
	if got := h.said(); !slices.Equal(got, want) || len(h.fake.CallsWithPrefix(testNotifier)) != 1 {
		t.Errorf("the call's end: said %q, posted %d in all; want %q and no notification again", got,
			len(h.fake.CallsWithPrefix(testNotifier)), want)
	}
	if rec, _, _ := readNudgeRecord(h.ctx.Layout); rec.OnCall {
		t.Errorf("the record after the call: %+v", rec)
	}
	h.now = h.now.Add(30 * time.Second)
	n.pass(t.Context())
	if calls := h.fake.CallsWithPrefix(testOnCall); len(calls) != 2 {
		t.Errorf("the call check ran %d times, want twice: the pass after the line has nothing to say", len(calls))
	}
}

// A call silences everything audible: the voice, the `[nudge] sounds`
// player and a notification's chime. The line after the call plays the
// item's sound before it is said.
func TestACallSilencesTheSoundsPlayerAndTheChime(t *testing.T) {
	code := 0
	h := newCallHarness(t, execx.Rule{Prefix: []string{testOnCall}, Fn: func(execx.Cmd) (execx.Result, error) {
		if code != 0 {
			return execx.Result{Code: code}, &execx.ExitError{Code: code}
		}
		return execx.Result{}, nil
	}}, daemonRuleOK([]string{"afplay"}, ""))
	cfg := *h.ctx.preset
	cfg.Nudge.Sounds, cfg.Nudge.Player = map[string]string{"pr": "/opt/sounds/pr.aiff"}, []string{"afplay"}
	h.ctx.preset = &cfg
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	n := h.loop(t)
	n.pass(t.Context())
	notes := h.fake.CallsWithPrefix(testNotifier)
	if played := h.fake.CallsWithPrefix("afplay"); len(played) != 0 || len(h.said()) != 0 || len(notes) != 1 ||
		slices.Contains(notes[0].Args, "-sound") {
		t.Fatalf("on a call: played %v, said %q, posted %v; want no sound, no word, one note with no chime", played, h.said(), notes)
	}
	h.now, code = h.now.Add(30*time.Second), 1
	n.pass(t.Context())
	if played := h.fake.CallsWithPrefix("afplay"); len(played) != 1 || !slices.Equal(played[0].Args, []string{"/opt/sounds/pr.aiff"}) ||
		len(h.said()) != 1 {
		t.Errorf("after the call: played %v, said %q; want the item's sound, then its line", played, h.said())
	}
}

// With the voice off a call holds nothing, so the runner never asks
// on_call_command: the notifications go out as always, the first with its
// chime.
func TestTheCallCheckIsNotAskedWhileTheVoiceIsOff(t *testing.T) {
	h := newCallHarness(t, daemonRuleOK([]string{testOnCall}, ""))
	cfg := *h.ctx.preset
	cfg.Nudge.Voice = false
	h.ctx.preset = &cfg
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	h.loop(t).pass(t.Context())
	notes := h.fake.CallsWithPrefix(testNotifier)
	if calls := h.fake.CallsWithPrefix(testOnCall); len(calls) != 0 || len(notes) != 1 || !slices.Contains(notes[0].Args, "-sound") {
		t.Errorf("voice off: asked the call check %d times, posted %v; want no check and the note with its chime", len(calls), notes)
	}
}

// on_call_command's exit 0 is a call and 1 none; any other exit, a command
// that does not start or that does not end within 5 s counts as no call,
// and the log says how it failed once an hour, never its command line.
func TestTheCallChecksExitsMapToACallOrNone(t *testing.T) {
	timeout := &execx.RunError{Cmd: execx.Cmd{Name: testOnCall}, Err: context.DeadlineExceeded}
	missing := &execx.RunError{Cmd: execx.Cmd{Name: testOnCall}, Err: exec.ErrNotFound}
	for _, tc := range []struct {
		name   string
		rule   execx.Rule
		onCall bool
		log    string
	}{
		{"exit 0", daemonRuleOK([]string{testOnCall}, ""), true, ""},
		{"exit 1", daemonRuleExit([]string{testOnCall}, 1, ""), false, ""},
		{"exit 2", daemonRuleExit([]string{testOnCall}, 2, "no microphone"), false, "it exited with status 2"},
		{"timeout", execx.Rule{Prefix: []string{testOnCall}, Result: execx.Result{Code: -1}, Err: timeout}, false, "it did not end within 5s"},
		{"not started", execx.Rule{Prefix: []string{testOnCall}, Result: execx.Result{Code: -1}, Err: missing}, false, "it did not start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCallHarness(t, tc.rule)
			h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
			n := h.loop(t)
			n.pass(t.Context())
			said, notes := h.said(), h.fake.CallsWithPrefix(testNotifier)
			if (len(said) == 0) != tc.onCall || len(notes) != 1 {
				t.Errorf("said %q and posted %d; want on a call %v and one notification", said, len(notes), tc.onCall)
			}
			log := h.log.String()
			switch {
			case tc.log == "" && strings.Contains(log, "on_call_command"):
				t.Errorf("an answer was logged as a failure:\n%s", log)
			case tc.log != "" && (!strings.Contains(log, "on_call_command failed") || !strings.Contains(log, tc.log)):
				t.Errorf("the log does not say %q:\n%s", tc.log, log)
			case strings.Contains(log, "--mic") || strings.Contains(log, "no microphone"):
				t.Errorf("the log names the command line or its output:\n%s", log)
			}
			h.now = h.now.Add(30 * time.Second)
			h.items = append(h.items, talkable(346, "", h.now))
			n.pass(t.Context())
			if got := strings.Count(h.log.String(), "on_call_command failed"); tc.log != "" && got != 1 {
				t.Errorf("the failure was logged %d times, want once an hour", got)
			}
		})
	}
}

// `magnum nudge status` says whether a call is on now, from the command,
// and that the voice waits then: what a pass now would do is to post its
// notifications and say nothing aloud.
func TestNudgeStatusSaysWhetherACallIsOn(t *testing.T) {
	code := 0
	h := newCallHarness(t, execx.Rule{Prefix: []string{testOnCall}, Fn: func(execx.Cmd) (execx.Result, error) {
		if code != 0 {
			return execx.Result{Code: code}, &execx.ExitError{Code: code}
		}
		return execx.Result{}, nil
	}}, daemonRuleExit([]string{"launchctl", "print"}, 113, "Could not find service"))
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	if c := h.run("nudge", "status"); c != 0 {
		t.Fatalf("status: %d: %s", c, h.stderr)
	}
	out := h.stdout.String()
	if !strings.Contains(out, "on a call now: yes: the voice waits till it ends; the notifications still go out") ||
		!strings.Contains(out, "next: nothing aloud while on a call; 1 notification(s)") {
		t.Errorf("status on a call:\n%s", out)
	}
	h.stdout.Reset()
	code = 1
	if c := h.run("nudge", "status"); c != 0 {
		t.Fatalf("status: %d: %s", c, h.stderr)
	}
	if out := h.stdout.String(); !strings.Contains(out, "on a call now: no (the voice waits while on_call_command finds a call)") ||
		!strings.Contains(out, `next: "Heads up.`) {
		t.Errorf("status with no call:\n%s", out)
	}
}

// `magnum nudge test` is a try by hand: a call does not hold it, and it
// does not ask on_call_command.
func TestNudgeTestIsNotHeldByACall(t *testing.T) {
	h := newCallHarness(t, daemonRuleOK([]string{testOnCall}, ""))
	if c := h.run("nudge", "test", "Hello."); c != 0 {
		t.Fatalf("test: %d: %s", c, h.stderr)
	}
	if got := h.said(); !slices.Equal(got, []string{"Hello."}) || len(h.fake.CallsWithPrefix(testOnCall)) != 0 {
		t.Errorf("said %q, asked the call check %d times; want it said and no check", got, len(h.fake.CallsWithPrefix(testOnCall)))
	}
}

// Doctor checks on_call_command's program in a check of its own while it
// is set and the voice is on: a path that is no executable file warns, and
// so does a bare name on no directory of doctor's own PATH (which the
// warning names), since every pass would then count as no call. It never
// hides the nudge check's own warning of the notifier, and with the voice
// off (a call holds nothing) there is no such check.
func TestDoctorChecksTheCallCommandsProgram(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	checks := func(argv []string, voice bool, executable ...string) (nudge, call doctorCheck, hasCall bool) {
		t.Helper()
		n := config.DefaultNudge()
		n.Enabled, n.Voice, n.Notifier, n.OnCallCommand = true, voice, "/opt/bin/terminal-notifier", argv
		d := doctorDeps{Config: &config.Config{Nudge: n}, Layout: l,
			Executable: func(p string) bool { return slices.Contains(executable, p) },
			Getenv: func(k string) string {
				if k == "PATH" {
					return "/usr/bin:/opt/tools"
				}
				return ""
			}}
		for _, c := range doctorNudge(t.Context(), d) {
			switch c.Name {
			case "nudge":
				nudge = c
			case "nudge call":
				call, hasCall = c, true
			case "nudge needs": // its own test
			default:
				t.Fatalf("a check of another name: %+v", c)
			}
		}
		if nudge.Name == "" {
			t.Fatal("no nudge check")
		}
		return nudge, call, hasCall
	}
	const notifier = "/opt/bin/terminal-notifier"
	if n, c, ok := checks([]string{testOnCall}, true, notifier, testOnCall); n.Status != doctorPass || !ok || c.Status != doctorPass ||
		!strings.Contains(c.Detail, testOnCall) {
		t.Errorf("an executable path: %+v %+v", n, c)
	}
	if n, c, ok := checks([]string{testOnCall}, true); n.Status != doctorWarn || !strings.Contains(n.Detail, "notifier") || !ok ||
		c.Status != doctorWarn || !strings.Contains(c.Detail, testOnCall) || !strings.Contains(c.Fix, "on_call_command") {
		t.Errorf("a path that is no executable file and a notifier that is none: %+v %+v, want both warnings", n, c)
	}
	if _, c, ok := checks([]string{"on-call", "--mic"}, true, notifier, "/opt/tools/on-call"); !ok || c.Status != doctorPass ||
		!strings.Contains(c.Detail, "/opt/tools/on-call") {
		t.Errorf("a bare name on PATH: %+v", c)
	}
	if _, c, ok := checks([]string{"on-call"}, true, notifier); !ok || c.Status != doctorWarn || !strings.Contains(c.Detail, "doctor's own PATH") {
		t.Errorf("a bare name on no directory of PATH: %+v", c)
	}
	if n, c, ok := checks([]string{testOnCall}, false, notifier); ok || n.Status != doctorPass {
		t.Errorf("voice off: %+v, call check %+v (%v); want no call check", n, c, ok)
	}
	if n, c, ok := checks(nil, true, notifier); ok || n.Status != doctorPass || strings.Contains(n.Detail, "on_call_command") {
		t.Errorf("no call check: %+v %+v %v", n, c, ok)
	}
}
