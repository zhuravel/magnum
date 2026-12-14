package cli

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
)

// Doctor checks [nudge]: off is a SKIP; on, a notifier that is no
// executable file warns, and so does a notification macOS refused at the
// last post, naming where to allow terminal-notifier; else it passes.
func TestDoctorSaysWhereToAllowARefusedNotifier(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	check := func(n config.Nudge, executable bool) doctorCheck {
		t.Helper()
		d := doctorDeps{Config: &config.Config{Nudge: n}, Layout: l, Executable: func(string) bool { return executable }}
		// needs_command's check is its own (TestDoctorRunsTheNeedsCommandOnceAndReadsItsList).
		cs := slices.DeleteFunc(doctorNudge(t.Context(), d), func(c doctorCheck) bool { return c.Name == "nudge needs" })
		if len(cs) != 1 || cs[0].Name != "nudge" {
			t.Fatalf("checks = %+v, want one nudge check", cs)
		}
		return cs[0]
	}
	on := config.DefaultNudge()
	on.Enabled, on.Notifier = true, "/opt/bin/terminal-notifier"
	if c := check(config.DefaultNudge(), true); c.Status != doctorSkip {
		t.Errorf("off: %+v", c)
	}
	if c := check(on, true); c.Status != doctorPass || !strings.Contains(c.Detail, "notifications: /opt/bin/terminal-notifier") {
		t.Errorf("on: %+v", c)
	}
	if c := check(on, false); c.Status != doctorWarn || !strings.Contains(c.Fix, "brew install terminal-notifier") {
		t.Errorf("a notifier that is no file: %+v", c)
	}
	if err := writeNudgeRecord(l, nudgeRecord{PID: 1, At: time.Now(), NotifierDenied: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if c := check(on, true); c.Status != doctorWarn || !strings.Contains(c.Fix, nudgeAllow) {
		t.Errorf("a refused notifier: %+v", c)
	}
}

// Doctor runs [nudge] needs_command once, as a pass runs it (no terminal,
// nudgeNeedsTimeout), and reads its stdout as `magnum needs --json` prints
// the list: a list passes and says how many items wait and which daemons'
// parts were read; output that is not that list, a non-zero exit and a run
// past the timeout warn in the nudges' own words, never quoting the
// command's output. An empty needs_command is a SKIP that runs nothing.
func TestDoctorRunsTheNeedsCommandOnceAndReadsItsList(t *testing.T) {
	const secret = "token-ab12cd34"
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	list := needyou.List{At: at, Review: true, Items: []needyou.Item{talkable(12363, "Upgrade Alpine", at.Add(-time.Hour))}}
	check := func(argv []string, answer func(execx.Cmd) (execx.Result, error)) (doctorCheck, *execx.Fake) {
		t.Helper()
		n := config.DefaultNudge()
		n.Enabled, n.NeedsCommand = true, argv
		fake := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"/usr/bin/ssh"}, Fn: answer}}}
		d := doctorDeps{Config: &config.Config{Nudge: n}, Layout: paths.Layout{Home: t.TempDir()}, Run: fake,
			Executable: func(p string) bool { return p == "/usr/bin/ssh" }}
		for _, c := range doctorNudge(t.Context(), d) {
			if c.Name == "nudge needs" {
				return c, fake
			}
		}
		t.Fatal("no nudge needs check")
		return doctorCheck{}, nil
	}
	argv := []string{"/usr/bin/ssh", "-o", "BatchMode=yes", "server", "magnum needs --json"}
	answers := func(out string, code int, err error) func(execx.Cmd) (execx.Result, error) {
		return func(execx.Cmd) (execx.Result, error) {
			if err == nil && code != 0 {
				err = &execx.ExitError{Code: code, Stderr: secret}
			}
			return execx.Result{Stdout: []byte(out), Code: code}, err
		}
	}
	c, fake := check(argv, answers(string(needsJSONText(t, list)), 0, nil))
	if c.Status != doctorPass || !strings.Contains(c.Detail, "1 item waits") || !strings.Contains(c.Detail, "the review daemon's part read, no factory daemon's") {
		t.Fatalf("a list = %+v, want a PASS naming its item and the parts read", c)
	}
	calls := fake.CallsWithPrefix("/usr/bin/ssh")
	if len(calls) != 1 || !calls[0].NoTTY || calls[0].Timeout != nudgeNeedsTimeout || calls[0].Mutates || !slices.Equal(calls[0].Args, argv[1:]) {
		t.Fatalf("needs_command ran as %+v, want once, as it is, with no terminal and the nudges' timeout", calls)
	}
	// An ssh with no BatchMode of its own runs in batch mode: it never asks
	// for a password, a passphrase or a host key, and fails instead.
	_, fake = check([]string{"/usr/bin/ssh", "server", "magnum needs --json"}, answers(string(needsJSONText(t, list)), 0, nil))
	if calls := fake.CallsWithPrefix("/usr/bin/ssh"); len(calls) != 1 ||
		!slices.Equal(calls[0].Args, []string{"-o", "BatchMode=yes", "server", "magnum needs --json"}) {
		t.Fatalf("an ssh with no BatchMode ran as %+v, want -o BatchMode=yes first", calls)
	}
	for _, tc := range []struct {
		name   string
		answer func(execx.Cmd) (execx.Result, error)
		words  string
	}{
		{"not JSON", answers("Welcome to the server, "+secret+"\n", 0, nil), "is not JSON of one list"},
		{"another shape", answers(`{"items":[],"count":0,"note":"`+secret+`"}`, 0, nil), `has no "at"`},
		{"exit 255", answers("", 255, nil), "exited with status 255"},
		{"timeout", answers("", -1, context.DeadlineExceeded), "did not end within 15s"},
	} {
		c, _ := check(argv, tc.answer)
		if c.Status != doctorWarn || !strings.Contains(c.Detail, tc.words) || strings.Contains(c.Detail+c.Fix, secret) ||
			!strings.Contains(c.Fix, "magnum needs --json") {
			t.Errorf("%s: %+v, want a WARN saying %q that quotes no output", tc.name, c, tc.words)
		}
	}
	c, fake = check(nil, answers("", 0, nil))
	if c.Status != doctorSkip || len(fake.Calls) != 0 {
		t.Fatalf("an empty needs_command = %+v after %d runs, want a SKIP that runs nothing", c, len(fake.Calls))
	}
}
