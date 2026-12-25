package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/nudge"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// The ioreg root entry of an unlocked and of a locked screen.
const (
	ioregUnlocked = `"IOConsoleLocked" = No
"IOConsoleUsers" = ({"kCGSSessionOnConsoleKey"=Yes,"kCGSSessionUserNameKey"="alice","kCGSSessionUserIDKey"=501})`
	ioregLocked = `"IOConsoleLocked" = No
"IOConsoleUsers" = ({"kCGSSessionOnConsoleKey"=Yes,"CGSSessionScreenIsLocked"=Yes,"kCGSSessionUserNameKey"="alice","kCGSSessionUserIDKey"=501})`
	testNotifier = "/opt/bin/terminal-notifier"
)

// nudgeHarness is the daemon group's harness with [nudge] on, a notifier,
// the voice `say`, a clock at noon on a Thursday, the list of what waits
// on you in items, and the log of the loop.
type nudgeHarness struct {
	*daemonGroupTest
	now    time.Time
	items  []needyou.Item
	log    *bytes.Buffer
	locked bool
	reads  int
	// homeUnread is the list's HomeUnread: the factory screen's home was
	// not read in full.
	homeUnread bool
}

func newNudgeHarness(t *testing.T, rules ...execx.Rule) *nudgeHarness {
	t.Helper()
	storetest.Serial(t) // swaps daemonSys and nudgeSys
	h := &nudgeHarness{daemonGroupTest: newDaemonGroupTest(t), now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local), log: &bytes.Buffer{}}
	ioreg := execx.Rule{Prefix: []string{nudgeIoreg}, Fn: func(execx.Cmd) (execx.Result, error) {
		if h.locked {
			return execx.Result{Stdout: []byte(ioregLocked)}, nil
		}
		return execx.Result{Stdout: []byte(ioregUnlocked)}, nil
	}}
	h.fake.Rules = append(append(rules, ioreg, daemonRuleOK([]string{"say"}, ""), daemonRuleOK([]string{testNotifier}, "")), h.fake.Rules...)
	cfg := *h.ctx.preset
	cfg.Nudge.Enabled, cfg.Nudge.Notifier = true, testNotifier
	h.ctx.preset = &cfg
	old := nudgeSys
	t.Cleanup(func() { nudgeSys = old })
	nudgeSys = nudgeDeps{Runner: h.fake, Now: func() time.Time { return h.now }, Needs: func(context.Context, *Context) (needyou.List, error) {
		h.reads++
		return needyou.List{At: h.now, Factory: true, Review: true, HomeUnread: h.homeUnread, Items: slices.Clone(h.items)}, nil
	}, Daemons: func(context.Context, *Context, time.Time) []nudge.DaemonLook { return nil }}
	return h
}

// loop is a loop of the harness's config, logging into h.log.
func (h *nudgeHarness) loop(t *testing.T) *nudgeLoop {
	t.Helper()
	return newNudgeLoop(loaded(t, h.ctx), slog.New(slog.NewTextHandler(h.log, nil)))
}

// said are the lines the voice was given.
func (h *nudgeHarness) said() []string {
	var out []string
	for _, c := range h.fake.CallsWithPrefix("say") {
		out = append(out, strings.TrimSuffix(string(c.Stdin), "\n"))
	}
	return out
}

// talkable is a PR of example/talkable that waits on your call since since.
func talkable(n int, topic string, since time.Time) needyou.Item {
	key := fmt.Sprintf("example/talkable#%d", n)
	return needyou.Item{Key: key, Kind: needyou.KindPR, Line: key + " your call", Wait: "your call", Words: key + " needs you: your call",
		Repo: "example/talkable", PR: n, Since: since, Topic: topic, Daemon: needyou.DaemonReview}
}

// A pass posts one notification per item its line names, grouped by the
// item's key, whose click runs this binary's `goto <key>` (shell-quoted),
// with a sound on the item's first; then it says the line on the voice's
// stdin. The first pass says what is new since the last run as any pass
// does; a new item after is said at once, and so is one that came while
// the run was down.
func TestANudgePassPostsANotificationPerItemThenSaysTheLine(t *testing.T) {
	h := newNudgeHarness(t)
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now.Add(-2*time.Hour))}
	n := h.loop(t)
	n.pass(t.Context())
	if got, want := h.said(), []string{"Heads up. talkable twelve three sixty-three Upgrade Alpine: your call."}; !slices.Equal(got, want) {
		t.Fatalf("said %q, want %q", got, want)
	}
	notes := h.fake.CallsWithPrefix(testNotifier)
	bin := h.ctx.Layout.Binary()
	want := []string{"-title", "talkable #12363 Upgrade Alpine", "-message", "example/talkable#12363 needs you: your call · for 2 hours",
		"-group", "example/talkable#12363", "-execute", execx.ShellQuote(bin) + " goto 'example/talkable#12363'", "-sound", "default"}
	if len(notes) != 1 || !slices.Equal(notes[0].Args, want) {
		t.Fatalf("notifications %v, want one with %q", notes, want)
	}

	h.now = h.now.Add(30 * time.Second)
	h.items = append(h.items, talkable(346, "", h.now))
	n.pass(t.Context())
	if got := h.said(); len(got) != 2 || !strings.HasSuffix(got[1], "talkable three forty-six, your call.") {
		t.Errorf("the new item: %q", got)
	}
	if rec, ok, err := readNudgeRecord(h.ctx.Layout); err != nil || !ok || len(rec.State.Items) != 2 || rec.PID != os.Getpid() {
		t.Errorf("the saved state: %+v %v %v", rec, ok, err)
	}
	// A restart reads the saved state: nothing is new, nothing is said.
	h.now = h.now.Add(30 * time.Second)
	h.loop(t).pass(t.Context())
	if got := h.said(); len(got) != 2 {
		t.Errorf("a restart said it again: %q", got)
	}
	h.now = h.now.Add(time.Minute)
	h.items = append(h.items, talkable(11, "Rename a column", h.now.Add(-30*time.Second)))
	h.loop(t).pass(t.Context())
	if got := h.said(); len(got) != 3 || !strings.HasSuffix(got[2], " talkable eleven Rename a column: your call.") {
		t.Errorf("a restart after a wait came: %q, want it said alone", got)
	}
}

// A voice that fails is logged once an hour and the loop goes on: each
// tick is a pass, and each pass still says its line.
func TestAFailingVoiceDoesNotStopTheLoop(t *testing.T) {
	h := newNudgeHarness(t, daemonRuleExit([]string{"say"}, 1, "no voice"))
	ticks := make(chan time.Time)
	nudgeSys.Ticker = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	needs := nudgeSys.Needs
	nudgeSys.Needs = func(ctx context.Context, c *Context) (needyou.List, error) {
		h.now = h.now.Add(30 * time.Second)
		h.items = append(h.items, talkable(100+len(h.items), "", h.now))
		return needs(ctx, c)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	n := h.loop(t)
	go func() {
		defer close(done)
		n.loop(ctx)
	}()
	for range 3 {
		ticks <- time.Time{} // taken once the pass before has ended
	}
	cancel()
	<-done
	if h.reads != 4 {
		t.Errorf("the loop made %d passes, want 4", h.reads)
	}
	if got := len(h.fake.CallsWithPrefix("say")); got < 3 {
		t.Errorf("the voice was tried %d times, want each pass", got)
	}
	if got := strings.Count(h.log.String(), "the voice failed"); got != 1 {
		t.Errorf("the failure was logged %d times, want once an hour:\n%s", got, h.log)
	}
	if !strings.Contains(h.log.String(), "exited with status 1") || strings.Contains(h.log.String(), "no voice") {
		t.Errorf("the log says how the voice failed in its own words alone:\n%s", h.log)
	}
}

// While the screen is locked nothing is said nor posted; the first pass
// after the unlock says one line and posts a note per item: here both
// waits came in the lock and were never said, so it says them as new.
func TestALockedScreenHoldsTheLinesAndTheUnlockGivesOneSummary(t *testing.T) {
	h := newNudgeHarness(t)
	h.locked = true
	n := h.loop(t)
	n.pass(t.Context())
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	for range 20 {
		h.now = h.now.Add(30 * time.Second)
		n.pass(t.Context())
		if len(h.items) == 1 {
			h.items = append(h.items, talkable(346, "Fix the footer", h.now))
		}
	}
	if got := h.said(); len(got) != 0 || len(h.fake.CallsWithPrefix(testNotifier)) != 0 {
		t.Fatalf("said %q while the screen was locked", got)
	}
	h.locked = false
	h.now = h.now.Add(30 * time.Second)
	n.pass(t.Context())
	want := []string{"Heads up. Two new things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine: your call."}
	if got := h.said(); !slices.Equal(got, want) || len(h.fake.CallsWithPrefix(testNotifier)) != 2 {
		t.Errorf("the unlock said %q and posted %d, want %q and two notes", got, len(h.fake.CallsWithPrefix(testNotifier)), want)
	}
}

// When macOS refuses terminal-notifier (it exits 3), the voice goes on, the
// refusal is logged once an hour, and `magnum nudge status` says where to
// allow it.
func TestARefusedNotifierIsLoggedOnceAndTheVoiceGoesOn(t *testing.T) {
	h := newNudgeHarness(t, daemonRuleExit([]string{testNotifier}, 3, "Notifications are not allowed for this application\n"),
		daemonRuleExit([]string{"launchctl", "print"}, 113, "Could not find service"))
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now), talkable(346, "Fix the footer", h.now)}
	n := h.loop(t)
	n.pass(t.Context())
	h.now = h.now.Add(30 * time.Second)
	h.items = append(h.items, talkable(11, "", h.now))
	n.pass(t.Context())
	if got := len(h.said()); got != 2 {
		t.Errorf("said %d lines, want both passes'", got)
	}
	if got := len(h.fake.CallsWithPrefix(testNotifier)); got != 2 {
		t.Errorf("posted %d notes, want one try a pass", got)
	}
	if got := strings.Count(h.log.String(), nudgeAllow); got != 1 {
		t.Errorf("the refusal was logged %d times:\n%s", got, h.log)
	}
	if code := h.run("nudge", "status"); code != 0 {
		t.Fatalf("status: %d: %s", code, h.stderr)
	}
	if out := h.stdout.String(); !strings.Contains(out, "macOS refused terminal-notifier") || !strings.Contains(out, nudgeAllow) ||
		!strings.Contains(out, "not loaded") {
		t.Errorf("status:\n%s", out)
	}
}

// Install refuses while [nudge] enabled is false and says how to turn it
// on; once on, its LaunchAgent runs `magnum nudge run` with its own log.
func TestNudgeInstallRefusesWhenNotEnabled(t *testing.T) {
	h := newNudgeHarness(t)
	cfg := *h.ctx.preset
	cfg.Nudge.Enabled = false
	h.ctx.preset = &cfg
	if code := h.run("nudge", "install"); code != 1 {
		t.Fatalf("install while off: %d", code)
	}
	if errs := h.stderr.String(); !strings.Contains(errs, "[nudge] enabled is false") || !strings.Contains(errs, "set enabled = true under [nudge]") {
		t.Errorf("stderr: %s", errs)
	}
	if calls := h.fake.CallsWithPrefix("launchctl"); len(calls) != 0 {
		t.Errorf("launchctl ran: %v", calls)
	}
	cfg.Nudge.Enabled = true
	h.writeBinary(t)
	if code := h.run("nudge", "install", "--dry-run"); code != 0 {
		t.Fatalf("install --dry-run: %d: %s", code, h.stderr)
	}
	out := h.stdout.String()
	// KeepAlive with SuccessfulExit false: a run that exits non-zero for a
	// new build is started again, on the binary a rebuild replaces.
	for _, want := range []string{nudgeLabel + ".plist", "<string>" + h.ctx.Layout.Binary() + "</string>\n\t\t<string>nudge</string>\n\t\t<string>run</string>",
		h.ctx.Layout.NudgeLog(), "<string>Interactive</string>", "<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>"} {
		if !strings.Contains(out, want) {
			t.Errorf("the plist lacks %q:\n%s", want, out)
		}
	}
}

// snooze writes until when, which a pass and status read; off ends it.
func TestNudgeSnoozeHoldsThePassesAndOffEndsIt(t *testing.T) {
	h := newNudgeHarness(t, daemonRuleExit([]string{"launchctl", "print"}, 113, "Could not find service"))
	if code := h.run("nudge", "snooze", "1h"); code != 0 {
		t.Fatalf("snooze: %d: %s", code, h.stderr)
	}
	if got := readNudgeSnooze(h.ctx.Layout); !got.Equal(h.now.Add(time.Hour)) {
		t.Errorf("snoozed until %v, want an hour on", got)
	}
	if !strings.Contains(h.stdout.String(), "nudges snoozed till 13:00") {
		t.Errorf("snooze said: %s", h.stdout)
	}
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	h.loop(t).pass(t.Context())
	if got := h.said(); len(got) != 0 {
		t.Errorf("said %q while snoozed", got)
	}
	if code := h.run("nudge", "snooze", "forever"); code != 2 {
		t.Errorf("a bad duration: %d", code)
	}
	if code := h.run("nudge", "snooze", "off"); code != 0 || !readNudgeSnooze(h.ctx.Layout).IsZero() {
		t.Errorf("snooze off: %d, until %v", code, readNudgeSnooze(h.ctx.Layout))
	}
}

// test says its text through the voice and posts it, even while off.
func TestNudgeTestSaysOneLineAndPostsIt(t *testing.T) {
	h := newNudgeHarness(t)
	cfg := *h.ctx.preset
	cfg.Nudge.Enabled = false
	h.ctx.preset = &cfg
	if code := h.run("nudge", "test", "Hello", "there."); code != 0 {
		t.Fatalf("test: %d: %s", code, h.stderr)
	}
	if got := h.said(); !slices.Equal(got, []string{"Hello there."}) {
		t.Errorf("said %q", got)
	}
	if notes := h.fake.CallsWithPrefix(testNotifier); len(notes) != 1 || !slices.Contains(notes[0].Args, "Hello there.") {
		t.Errorf("posted %v", notes)
	}
}

// ioreg says a screen is locked by the console user's
// CGSSessionScreenIsLocked or the console's IOConsoleLocked.
func TestNudgeScreenLockedReadsIoreg(t *testing.T) {
	for _, tc := range []struct {
		ioreg  string
		locked bool
	}{{ioregUnlocked, false}, {ioregLocked, true}, {`"IOConsoleLocked" = Yes`, true}} {
		if locked, known := nudgeScreenLocked([]byte(tc.ioreg), 501); locked != tc.locked || !known {
			t.Errorf("nudgeScreenLocked(%q) = %v, %v; want %v, known", tc.ioreg, locked, known, tc.locked)
		}
	}
}

// An ioreg whose sessions do not read (a macOS that renames a key, or puts
// the property on several lines) cannot silence the nudges for good: the
// screen counts as unlocked, and the loop says so once an hour.
func TestAnIoregLayoutThatDoesNotReadCountsAsUnlockedAndIsLogged(t *testing.T) {
	h := newNudgeHarness(t, execx.Rule{Prefix: []string{nudgeIoreg}, Result: execx.Result{Stdout: []byte("\"IOConsoleLocked\" = No\n" +
		"\"IOConsoleUsers\" = ({\"kCGSessionOnConsole\"=Yes,\"kCGSessionUID\"=501})\n")}})
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	n := h.loop(t)
	for range 3 {
		n.pass(t.Context())
		h.now = h.now.Add(30 * time.Second)
	}
	if len(h.said()) == 0 {
		t.Error("an ioreg that does not read held the nudges")
	}
	if got := strings.Count(h.log.String(), "ioreg does not say whose session is on the console"); got != 1 {
		t.Errorf("logged %d times, want once:\n%s", got, h.log)
	}
}

// With fast user switching, the nudges speak only to the operator: they
// hold unless the session of his own uid is on the console and unlocked.
// Another user's session on the console holds them (his PR titles are not
// read to it), and another user's locked session in the background does
// not.
func TestNudgeScreenLockedHoldsUnlessTheOperatorsSessionIsOnTheConsole(t *testing.T) {
	session := func(uid int, onConsole, locked bool) string {
		yes := map[bool]string{true: "Yes", false: "No"}
		s := fmt.Sprintf(`{"kCGSSessionOnConsoleKey"=%s,"kCGSSessionUserIDKey"=%d`, yes[onConsole], uid)
		if locked {
			s += `,"CGSSessionScreenIsLocked"=Yes`
		}
		return s + "}"
	}
	users := func(sessions ...string) []byte {
		return []byte("\"IOConsoleLocked\" = No\n\"IOConsoleUsers\" = (" + strings.Join(sessions, ",") + ")\n")
	}
	for _, tc := range []struct {
		name          string
		ioreg         []byte
		locked, known bool
	}{
		{"mine on the console, another locked behind", users(session(502, false, true), session(501, true, false)), false, true},
		{"mine on the console and locked", users(session(502, false, false), session(501, true, true)), true, true},
		{"another user's on the console", users(session(502, true, false), session(501, false, false)), true, true},
		{"no session of mine", users(session(502, true, false)), true, true},
		{"the login window: no session on the console", users(session(501, false, false)), true, true},
		{"no console users at all", []byte(`"IOConsoleLocked" = No`), false, false},
	} {
		if locked, known := nudgeScreenLocked(tc.ioreg, 501); locked != tc.locked || known != tc.known {
			t.Errorf("%s: locked %v, known %v; want %v, %v", tc.name, locked, known, tc.locked, tc.known)
		}
	}
}

// A click on a notification runs `magnum goto` in LaunchServices'
// environment, not the agent's: the command line carries MAGNUM_HOME and
// MAGNUM_CONFIG when they are set, shell-quoted.
func TestAClickRunsGotoWithTheNudgesHomeAndConfig(t *testing.T) {
	h := newNudgeHarness(t)
	env := map[string]string{"MAGNUM_HOME": "/Users/alice/magnum checkout", "MAGNUM_CONFIG": "/Users/alice/c.toml"}
	daemonSys.Getenv = func(k string) string { return env[k] }
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	h.loop(t).pass(t.Context())
	notes := h.fake.CallsWithPrefix(testNotifier)
	want := "MAGNUM_HOME='/Users/alice/magnum checkout' MAGNUM_CONFIG=" + execx.ShellQuote(env["MAGNUM_CONFIG"]) + " " +
		execx.ShellQuote(h.ctx.Layout.Binary()) + " goto 'example/talkable#12363'"
	if len(notes) != 1 || !slices.Contains(notes[0].Args, want) {
		t.Errorf("notifications %v, want the click %q", notes, want)
	}
}

// A click on a notification runs its item's goto command as `magnum needs
// --json` gives it (the item's goto), shell-quoted: the agent's binary,
// goto and the item's key, a key of spaces and a # included.
func TestAClickRunsTheItemsGotoCommandAsMagnumNeedsGivesIt(t *testing.T) {
	h := newNudgeHarness(t)
	oldSelf := gotoSelf
	t.Cleanup(func() { gotoSelf = oldSelf })
	gotoSelf = func() (string, error) { return h.ctx.Layout.Binary(), nil }
	qa := talkable(12363, "Upgrade Alpine", h.now)
	qa.Key, qa.Daemon = "example/talkable#12363 QA on void", needyou.DaemonFactory
	h.items = []needyou.Item{qa}
	h.loop(t).pass(t.Context())
	argv := needsJSONOf(needyou.List{Items: h.items}).Items[0].Goto
	if len(argv) == 0 {
		t.Fatal("magnum needs --json gives the item no goto")
	}
	want := execx.Cmd{Name: argv[0], Args: argv[1:]}.String()
	notes := h.fake.CallsWithPrefix(testNotifier)
	if len(notes) != 1 || !slices.Contains(notes[0].Args, want) {
		t.Errorf("notifications %v, want the click %q", notes, want)
	}
}

// A line that the shutdown cut short was not said: the next run says it.
// Its notification went out, though: the next one has no sound.
func TestALineCutByTheShutdownIsSaidByTheNextRun(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	h := newNudgeHarness(t, execx.Rule{Prefix: []string{"say"}, Fn: func(execx.Cmd) (execx.Result, error) {
		cancel()
		return execx.Result{}, context.Canceled
	}})
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	h.loop(t).pass(ctx)
	if rec, _, _ := readNudgeRecord(h.ctx.Layout); rec.State.Items[h.items[0].Key].Times != 0 {
		t.Errorf("the saved state counts the cut line as said: %+v", rec.State.Items)
	}
	h.fake.Rules = h.fake.Rules[1:]
	h.now = h.now.Add(10 * time.Second)
	h.loop(t).pass(t.Context())
	if got := h.said(); len(got) != 2 || !strings.Contains(got[1], "talkable twelve three sixty-three Upgrade Alpine") {
		t.Errorf("said %q, want the cut line's item said again", got)
	}
	notes := h.fake.CallsWithPrefix(testNotifier)
	if len(notes) != 2 || !slices.Contains(notes[0].Args, "-sound") || slices.Contains(notes[1].Args, "-sound") {
		t.Errorf("notifications %v, want the second without a sound", notes)
	}
}

// A rebuild while `nudge run` starts (its config loads, it takes its lock)
// still ends it: the build it compares with is the one on disk when it
// started.
func TestARebuildWhileNudgeRunStartsStillEndsIt(t *testing.T) {
	h := newNudgeHarness(t)
	h.writeBinary(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	daemonSys.Signals = func() (context.Context, context.CancelFunc) {
		bin := h.ctx.Layout.Binary()
		if err := os.Remove(bin); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n# a new build\n"), 0o755); err != nil {
			t.Error(err)
		}
		return ctx, cancel
	}
	ticks := make(chan time.Time, 3)
	for range 3 {
		ticks <- time.Time{}
	}
	nudgeSys.Ticker = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	passes := 0
	nudgeSys.Needs = func(context.Context, *Context) (needyou.List, error) {
		if passes++; passes == 3 {
			cancel()
		}
		return needyou.List{At: h.now, Factory: true}, fmt.Errorf("store: open: %w", store.ErrSchemaNewer)
	}
	if code := h.run("nudge", "run"); code != 1 || passes != 1 {
		t.Errorf("nudge run: exit %d after %d passes, want 1 after the first; stderr %s", code, passes, h.stderr)
	}
}

// Turning the nudges off in the config ends a running agent: its next
// pass says nothing and exits with status 0, which launchd does not
// restart, so the voice stops as Z on the screens goes off with it.
func TestTurningTheNudgesOffEndsTheRunningAgent(t *testing.T) {
	h := newNudgeHarness(t)
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	daemonSys.Signals = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	ticks := make(chan time.Time, 3)
	for range 3 {
		ticks <- time.Time{}
	}
	nudgeSys.Ticker = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	passes := 0
	nudgeSys.Needs = func(context.Context, *Context) (needyou.List, error) {
		switch passes++; passes {
		case 1:
			h.ctx.preset.Nudge.Enabled = false // the operator turns them off after the first pass
		case 3:
			cancel() // a run that goes on ends here
		}
		h.now = h.now.Add(30 * time.Second)
		return needyou.List{At: h.now, Factory: true, Review: true, Items: slices.Clone(h.items)}, nil
	}
	if code := h.run("nudge", "run"); code != 0 || passes != 1 || len(h.said()) != 1 {
		t.Errorf("nudge run: exit %d after %d passes and %d lines, want 0 after the first pass's line; stderr %s",
			code, passes, len(h.said()), h.stderr)
	}
	if !strings.Contains(h.stderr.String(), "nudge: [nudge] enabled is false") {
		t.Errorf("the log does not say why the run ended:\n%s", h.stderr)
	}
}

// While another `magnum nudge run` holds the lock (one run by hand when the
// LaunchAgent's starts), a run says so once and waits, trying again at each
// tick, and takes over when the other ends: an exit would leave no run at
// all, since launchd does not start again a run that exits 0.
func TestASecondRunWaitsForTheFirstAndTakesOverWhenItEnds(t *testing.T) {
	h := newNudgeHarness(t)
	if err := h.ctx.Layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	unlock, held, err := engine.AcquireLock(h.ctx.Layout.NudgeState() + ".lock")
	if err != nil || held {
		t.Fatalf("the first run's lock: held %v, %v", held, err)
	}
	var released atomic.Bool
	t.Cleanup(func() {
		if !released.Load() {
			unlock()
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	daemonSys.Signals = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	ticks := make(chan time.Time)
	nudgeSys.Ticker = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	var passes atomic.Int32
	nudgeSys.Needs = func(context.Context, *Context) (needyou.List, error) {
		if !released.Load() {
			t.Error("a pass ran while the other run held the lock")
		}
		passes.Add(1)
		cancel()
		return needyou.List{At: h.now, Factory: true, Review: true}, nil
	}
	done := make(chan int, 1)
	go func() { done <- h.run("nudge", "run") }()
	code, sent := -1, 0
	for code < 0 {
		select {
		case ticks <- time.Time{}:
			if sent++; sent == 2 { // two tries while the other run still runs
				released.Store(true)
				unlock()
			}
		case code = <-done:
		}
	}
	if code != 0 || passes.Load() == 0 || sent < 2 {
		t.Errorf("nudge run: exit %d after %d passes and %d ticks, want 0 after it took over; stderr %s", code, passes.Load(), sent, h.stderr)
	}
	if errs := h.stderr.String(); strings.Count(errs, "waits for it to end") != 1 || !strings.Contains(errs, "takes over") {
		t.Errorf("the log says the wait once and the takeover:\n%s", errs)
	}
}

// The running agent follows [nudge] in the config file: a change applies
// from the next pass, without `magnum nudge install` (here the voice's
// command, then the quiet hours), and a config that does not load keeps
// the settings the run has, which the log says once.
func TestTheNudgesFollowTheirSettingsInTheConfigFile(t *testing.T) {
	h := newNudgeHarness(t, daemonRuleOK([]string{"/opt/voice/speak"}, ""))
	t.Setenv("MAGNUM_CONFIG", "")
	user := filepath.Join(t.TempDir(), "config.toml")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(user, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	nudgeOn := "[nudge]\nenabled = true\nnotifier = \"" + testNotifier + "\"\n"
	write(nudgeOn)
	h.ctx.preset, h.ctx.Layout.UserConfig = nil, user
	n := h.loop(t)
	step := func(n *nudgeLoop, num int) {
		t.Helper()
		h.now = h.now.Add(30 * time.Second)
		h.items = append(h.items, talkable(num, "", h.now))
		if err := n.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	step(n, 12363)
	write(nudgeOn + "voice_command = [\"/opt/voice/speak\"]\n")
	step(n, 346)
	if says, speaks := len(h.said()), len(h.fake.CallsWithPrefix("/opt/voice/speak")); says != 1 || speaks != 1 {
		t.Errorf("said %d through say and %d through the new voice_command, want one each", says, speaks)
	}
	write(nudgeOn + "voice_command = [\"/opt/voice/speak\"]\nquiet_hours = \"11:00-13:00\"\n")
	step(n, 11)
	write("this is [not toml\n")
	step(n, 12)
	step(n, 13)
	if speaks, notes := len(h.fake.CallsWithPrefix("/opt/voice/speak")), len(h.fake.CallsWithPrefix(testNotifier)); speaks != 1 || notes != 2 {
		t.Errorf("in the quiet hours set in the file, and while it does not load: said %d and posted %d, want none since", speaks-1, notes-2)
	}
	if log := h.log.String(); strings.Count(log, "the [nudge] settings changed") != 2 || strings.Count(log, "does not load") != 1 {
		t.Errorf("the log says each change, and once that the config does not load:\n%s", log)
	}
}

// After a downtime the saved record's unread lists are stale: a restart
// starts them afresh, so it does not warn at once with an old since. A
// factory daemon that does not run is said once, not every hour.
func TestARestartStartsTheUnreadListsAfreshAndAFactoryThatIsOffIsSaidOnce(t *testing.T) {
	h := newNudgeHarness(t)
	old := h.now.Add(-3 * time.Hour)
	if err := writeNudgeRecord(h.ctx.Layout, nudgeRecord{At: h.now.Add(-time.Hour),
		State: nudge.State{Unread: map[string]time.Time{needyou.DaemonReview: old, needyou.DaemonFactory: old}}}); err != nil {
		t.Fatal(err)
	}
	nudgeSys.Needs = func(context.Context, *Context) (needyou.List, error) {
		return needyou.List{At: h.now}, errors.New("magnum's registry is at schema 3 and this build reads 4")
	}
	start, n := h.now, h.loop(t)
	n.pass(t.Context())
	if rec, _, _ := readNudgeRecord(h.ctx.Layout); !rec.State.Unread[needyou.DaemonReview].Equal(start) {
		t.Errorf("unread since %v after the restart, want %v", rec.State.Unread, start)
	}
	if strings.Contains(h.log.String(), "not read") || strings.Contains(h.log.String(), "does not run") {
		t.Errorf("the first pass after the restart warned:\n%s", h.log)
	}
	for _, at := range []time.Duration{5 * time.Minute, 66 * time.Minute, 127 * time.Minute} {
		h.now = start.Add(at)
		n.pass(t.Context())
	}
	if got := strings.Count(h.log.String(), "the factory daemon does not run"); got != 1 {
		t.Errorf("the factory being off was said %d times, want once:\n%s", got, h.log)
	}
	if got := strings.Count(h.log.String(), "the review daemon's list is not read"); got != 3 {
		t.Errorf("the review list was logged %d times, want once an hour:\n%s", got, h.log)
	}
}

// A registry that a newer build migrated cannot be read by this one: the
// review daemon's waits would go silent for good. Once a new build is
// installed in place of this one, `nudge run` exits non-zero, and launchd
// (KeepAlive, SuccessfulExit false) starts the new build; while the build
// on disk is this one, it goes on with the factory's waits and says so
// once an hour.
func TestANewerRegistryRestartsTheNudgesOnTheNewBuild(t *testing.T) {
	h := newNudgeHarness(t)
	h.writeBinary(t)
	newer := fmt.Errorf("store: open: %w", store.ErrSchemaNewer)
	nudgeSys.Needs = func(context.Context, *Context) (needyou.List, error) {
		h.reads++
		return needyou.List{At: h.now, Factory: true, Items: slices.Clone(h.items)}, newer
	}
	n := h.loop(t)
	for range 3 {
		if err := n.pass(t.Context()); err != nil {
			t.Fatalf("a pass on the same build: %v", err)
		}
		h.now = h.now.Add(30 * time.Second)
	}
	if got := strings.Count(h.log.String(), "newer than this build"); got != 1 {
		t.Errorf("logged %d times, want once:\n%s", got, h.log)
	}
	rebuild := func() {
		bin := h.ctx.Layout.Binary()
		if err := os.Remove(bin); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n# a new build\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rebuild()
	if err := n.pass(t.Context()); !errors.Is(err, errNudgeNewBuild) {
		t.Errorf("a pass after the new build: %v, want errNudgeNewBuild", err)
	}

	nudgeSys.Needs = func(context.Context, *Context) (needyou.List, error) {
		rebuild()
		return needyou.List{At: h.now, Factory: true}, newer
	}
	if code := h.run("nudge", "run"); code != 1 {
		t.Errorf("nudge run: exit %d, want 1 for launchd to restart it; stderr %s", code, h.stderr)
	}
}

// While a daemon's list is not read, nothing new of it is said and its
// waits are kept for nudge.KeepUnread: after 5 minutes that is logged,
// once an hour, with why, and `magnum nudge status` says since when, and
// till when its waits are kept.
func TestAnUnreadListIsLoggedAndStatusSaysSinceWhen(t *testing.T) {
	h := newNudgeHarness(t, daemonRuleExit([]string{"launchctl", "print"}, 113, "Could not find service"))
	why := errors.New("magnum's registry is at schema 3 and this build reads 4")
	nudgeSys.Needs = func(context.Context, *Context) (needyou.List, error) {
		return needyou.List{At: h.now, Factory: true}, why
	}
	start, n := h.now, h.loop(t)
	for range 11 {
		n.pass(t.Context())
		h.now = h.now.Add(30 * time.Second)
	}
	logged := func() int { return strings.Count(h.log.String(), "the review daemon's list is not read") }
	if got := logged(); got != 1 || !strings.Contains(h.log.String(), "schema 3") ||
		!strings.Contains(h.log.String(), "its waits are kept for 15 minutes") {
		t.Errorf("logged %d times in 5 minutes:\n%s", got, h.log)
	}
	if code := h.run("nudge", "status"); code != 0 {
		t.Fatalf("status: %d: %s", code, h.stderr)
	}
	if out, kept := h.stdout.String(), nudgeClock(start.Add(nudge.KeepUnread), h.now); !strings.Contains(out, "its waits are kept till "+kept) {
		t.Errorf("status at 5 minutes, want the waits kept till %s:\n%s", kept, out)
	}
	h.stdout.Reset()
	h.now = start.Add(30 * time.Minute)
	n.pass(t.Context())
	h.now = start.Add(66 * time.Minute)
	n.pass(t.Context())
	if got := logged(); got != 2 {
		t.Errorf("logged %d times in 66 minutes, want 2", got)
	}
	if code := h.run("nudge", "status"); code != 0 {
		t.Fatalf("status: %d: %s", code, h.stderr)
	}
	if out := h.stdout.String(); !strings.Contains(out, "review list unread since "+nudgeClock(start, h.now)) ||
		!strings.Contains(out, "its waits are forgotten") {
		t.Errorf("status:\n%s", out)
	}
}

// What a nudge says of a wait is the waits line's words of it, what is
// yours: home's wait of your own PR in magnum's words ("magnum: fix", which
// reads as if magnum fixes it), of any class (a fixer's decision call gives
// the row its own), is said as needs attention with its cause, and a
// verdict of one thread magnum stopped arguing in as "the thread is yours".
func TestANudgeSaysWhatIsYoursInTheWaitsLinesWords(t *testing.T) {
	h := newNudgeHarness(t)
	n := h.loop(t)
	n.pass(t.Context())
	for i, tc := range []struct {
		class waits.Class
		short string
		want  string
	}{
		{waits.ClassAttention, "magnum: fix", tui.WaitNeedsAttention + ": fix"},
		{waits.ClassFixerCalls, "magnum: judge blocked", tui.WaitNeedsAttention + ": judge blocked"},
		{waits.ClassVerdictYou, "magnum stopped arguing in 1 thread", "the thread is yours"},
	} {
		row := tui.FactoryRow{ID: int64(-4806 - i), Group: tui.GroupNeedsYou, Class: string(tc.class), Repo: "example/talkable",
			GitHub: fmt.Sprintf("#%d", 12363+i), Title: "Upgrade Alpine", Began: h.now.Add(-time.Hour),
			WaitsOn: []tui.WaitsOn{{Who: "you", What: tc.short, Short: tc.short, OnYou: true}}}
		h.items = append(h.items, tui.HomeNeeds([]tui.FactoryRow{row})...)
		h.now = h.now.Add(30 * time.Second)
		n.pass(t.Context())
		said := h.said()
		if len(said) != i+1 || !strings.HasSuffix(said[i], ": "+tc.want+".") || strings.Contains(said[i], "magnum") {
			t.Errorf("%s: said %q, want the waits line's words %q", tc.short, said, tc.want)
		}
	}
}

// A list that did not read the factory screen's home in full (its registry
// at another schema, or your own PRs) may miss home's waits of both
// daemons: they are kept as an unread list's are, and that is logged after
// 5 minutes in its own words. A task home lists again is not new.
func TestAHomeNotReadInFullKeepsItsWaits(t *testing.T) {
	h := newNudgeHarness(t)
	h.items = []needyou.Item{{Key: "13", Kind: needyou.KindTask, Line: "13 questions", Wait: "questions", Task: 13,
		Topic: "Upgrade Alpine", Daemon: needyou.DaemonFactory}}
	task, n := h.items, h.loop(t)
	n.pass(t.Context())
	h.items, h.homeUnread = nil, true
	for range 12 {
		h.now = h.now.Add(30 * time.Second)
		n.pass(t.Context())
	}
	h.now = h.now.Add(30 * time.Second)
	h.items, h.homeUnread = task, false
	n.pass(t.Context())
	if got := h.said(); len(got) != 1 {
		t.Errorf("said %q, want the first pass's summary alone", got)
	}
	if !strings.Contains(h.log.String(), "the factory's home is not read in full") ||
		strings.Contains(h.log.String(), "daemon's list is not read") {
		t.Errorf("log, want home not read in full, and no daemon's list unread:\n%s", h.log)
	}
}

// A command of the nudges that did not start (a voice script removed) is
// said as such, not as "exited with status -1", and its words never carry
// its command line: a notification's holds a PR's title.
func TestANudgeCommandThatDidNotStartIsSaidSoWithoutItsCommandLine(t *testing.T) {
	cmd := execx.Cmd{Name: "/Users/alice/bin/my-voice", Args: []string{"-title", "Upgrade Alpine"}}
	for _, tc := range []struct {
		res  execx.Result
		err  error
		want string
	}{
		{execx.Result{Code: -1}, &execx.RunError{Cmd: cmd, Err: &exec.Error{Name: cmd.Name, Err: exec.ErrNotFound}},
			`it did not start: exec: "/Users/alice/bin/my-voice": executable file not found in $PATH`},
		{execx.Result{}, &execx.RunError{Cmd: cmd, Err: exec.ErrWaitDelay}, "it failed: exec: WaitDelay expired before I/O complete"},
		{execx.Result{Code: 2}, &execx.ExitError{Cmd: cmd, Code: 2}, "it exited with status 2"},
		{execx.Result{Code: -1}, &execx.RunError{Cmd: cmd, Err: context.DeadlineExceeded}, "it did not end within 1m0s"},
		{execx.Result{Code: -1}, &execx.RunError{Cmd: cmd, Err: context.Canceled}, "the shutdown cut it short"},
	} {
		if got := nudgeFailureText(tc.res, tc.err, time.Minute); got != tc.want || strings.Contains(got, "Upgrade Alpine") {
			t.Errorf("nudgeFailureText(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// A notification macOS refused does not count: once terminal-notifier is
// allowed, the item's first notification that shows plays the sound.
func TestARefusedNotificationLeavesTheSoundToTheFirstThatShows(t *testing.T) {
	denied := true
	h := newNudgeHarness(t, execx.Rule{Prefix: []string{testNotifier}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if denied {
			return execx.Result{Code: 3}, &execx.ExitError{Cmd: c, Code: 3}
		}
		return execx.Result{}, nil
	}})
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	n := h.loop(t)
	n.pass(t.Context())
	denied = false
	h.now = h.now.Add(15 * time.Minute)
	n.pass(t.Context())
	notes := h.fake.CallsWithPrefix(testNotifier)
	if len(notes) != 2 || !slices.Contains(notes[0].Args, "-sound") || !slices.Contains(notes[1].Args, "-sound") {
		t.Errorf("notifications %v, want the refused one and the first that shows, both with the sound", notes)
	}
}

// Z on the screens: nothing while [nudge] enabled is false (the screens
// then say the nudges are not available, and the waits line says no
// snooze), and a snooze already longer than an hour is kept, not cut.
func TestTheScreensSnoozeIsOffWithTheNudgesAndKeepsALongerOne(t *testing.T) {
	h := newNudgeHarness(t)
	c := loaded(t, h.ctx)
	snoozed, snooze := screenNudges(c)
	if snoozed == nil || snooze == nil {
		t.Fatal("no snooze on the screens with the nudges on")
	}
	day := h.now.Add(24 * time.Hour)
	if err := writeNudgeSnooze(c.Layout, day); err != nil {
		t.Fatal(err)
	}
	if until, err := snooze(t.Context()); err != nil || !until.Equal(day) || !readNudgeSnooze(c.Layout).Equal(day) {
		t.Errorf("Z over a day's snooze: %v %v, file %v; want the day's kept", until, err, readNudgeSnooze(c.Layout))
	}
	if err := writeNudgeSnooze(c.Layout, h.now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if until, err := snooze(t.Context()); err != nil || !until.Equal(h.now.Add(time.Hour)) {
		t.Errorf("Z over a 10 minutes' snooze: %v %v, want an hour from now", until, err)
	}
	c.Config.Nudge.Enabled = false
	if snoozed, snooze := screenNudges(c); snoozed != nil || snooze != nil {
		t.Error("the screens snooze the nudges while [nudge] enabled is false")
	}
	if got := screenNudgeSnoozed(c, h.now); !got.IsZero() {
		t.Errorf("the factory screen's waits line says a snooze till %v while the nudges are off", got)
	}
}

// `magnum nudge run` reads the login shell's PATH as the daemons do: a
// read that answered nothing in time at the start is logged and made
// again in the background, and the one that gives the PATH is logged
// once, without its directories.
func TestTheNudgesReadTheLoginShellsPATHAgainAfterATimeout(t *testing.T) {
	shell := &fakeShell{answerAt: 3, path: "/usr/bin:/opt/voice/bin:/bin"}
	st, _ := newRetryTest(t, shell)
	_, watch := daemonEnv(t.Context(), st.cfg)
	var log bytes.Buffer
	select {
	case <-nudgeShellPATH(t.Context(), watch, slog.New(slog.NewTextHandler(&log, nil))):
	case <-time.After(30 * time.Second):
		t.Fatal("the retry did not end")
	}
	if want := launchdTestPATH + ":/opt/voice/bin"; st.get("PATH") != want {
		t.Errorf("PATH after the retry = %s, want %s", st.get("PATH"), want)
	}
	out := log.String()
	if !strings.Contains(out, "The launchd PATH stays") || strings.Count(out, "PATH from zsh: 1 directory added on a retry") != 1 ||
		strings.Contains(out, "/opt/voice") {
		t.Errorf("the log does not say the start's timeout and the retry's PATH once, or names a directory:\n%s", out)
	}
}

// The nudges' agent may start before the factory daemon writes its list
// (needs.json): the review daemon's item of a PR is said then, and the
// factory's task of the same PR, which hides it once the list is there,
// goes on with its schedule; it is not said again, nor posted with a
// sound. A restart of the factory daemon later moves the PR back and forth
// the same way, and says nothing either.
func TestAPRsWaitIsNotSaidAgainWhenTheFactorysListComesAndGoes(t *testing.T) {
	h := newNudgeHarness(t)
	task := needyou.Item{Key: "PR-12340", Kind: needyou.KindTask, Task: 7, Wait: "your call", Repo: "example/talkable", PR: 12363,
		Topic: "Upgrade Alpine"}
	review := talkable(12363, "Upgrade Alpine", h.now)
	factoryRead := false
	nudgeSys.Needs = func(context.Context, *Context) (needyou.List, error) {
		var fitems []needyou.Item
		if factoryRead {
			fitems = []needyou.Item{task}
		}
		return needyou.List{At: h.now, Factory: factoryRead, Review: true, Items: needyou.Merge(fitems, []needyou.Item{review})}, nil
	}
	n := h.loop(t)
	n.pass(t.Context())
	if got := h.said(); len(got) != 1 {
		t.Fatalf("the first pass said %q, want the review item", got)
	}
	for _, read := range []bool{true, false, false, true} {
		factoryRead = read
		h.now = h.now.Add(30 * time.Second)
		n.pass(t.Context())
	}
	if got := h.said(); len(got) != 1 || len(h.fake.CallsWithPrefix(testNotifier)) != 1 {
		t.Errorf("said %q and posted %d while the factory's list came and went, want nothing more", got,
			len(h.fake.CallsWithPrefix(testNotifier)))
	}
}

// nudgeRestartRules answer launchd for the nudges' agent: loaded and
// running, and its kickstart.
func nudgeRestartRules() []execx.Rule {
	return []execx.Rule{
		daemonRuleOK([]string{"launchctl", "print", "gui/501/" + nudgeLabel}, launchctlPrint("running", 60)),
		daemonRuleOK([]string{"launchctl", "kickstart", "-k", "gui/501/" + nudgeLabel}, ""),
	}
}

// nudgeOn turns [nudge] on in dt's config.
func nudgeOn(dt *daemonGroupTest) {
	cfg := *dt.ctx.preset
	cfg.Nudge.Enabled = true
	dt.ctx.preset = &cfg
}

// daemon-restart restarts the nudges' agent too, when [nudge] is on and
// launchd has it, so that it runs the build just installed (which may have
// migrated the registry); with [nudge] off it does not look for it.
func TestDaemonRestartRestartsTheNudges(t *testing.T) {
	for _, on := range []bool{true, false} {
		dt := newDaemonGroupTest(t, append(nudgeRestartRules(),
			launchctlPrintSequence(launchctlPrint("running", 100), launchctlPrint("running", 100), launchctlPrint("running", 200)),
			daemonRuleOK([]string{"launchctl", "kickstart", "-k", "gui/501/zhuravel.magnum"}, ""))...)
		if on {
			nudgeOn(dt)
		}
		daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
		if code := dt.run("daemon-restart"); code != 0 {
			t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
		}
		kicks := len(dt.fake.CallsWithPrefix("launchctl", "kickstart", "-k", "gui/501/"+nudgeLabel))
		looked := len(dt.fake.CallsWithPrefix("launchctl", "print", "gui/501/"+nudgeLabel))
		switch {
		case on && (kicks != 1 || !strings.Contains(dt.stdout.String(), "restarted "+nudgeLabel)):
			t.Errorf("nudges on: %d kickstarts, stdout %s", kicks, dt.stdout)
		case !on && kicks+looked != 0:
			t.Errorf("nudges off: %d kickstarts, %d looks", kicks, looked)
		}
	}
}

// factory install restarts the nudges' agent too, when [nudge] is on.
func TestFactoryInstallRestartsTheNudges(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	dt.fake.Rules = append(nudgeRestartRules(), dt.fake.Rules...)
	nudgeOn(dt)
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
	if code := dt.run("factory", "install"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if kicks := len(dt.fake.CallsWithPrefix("launchctl", "kickstart", "-k", "gui/501/"+nudgeLabel)); kicks != 1 {
		t.Errorf("%d kickstarts of the nudges, want 1; stdout %s", kicks, dt.stdout)
	}
}
