package cli

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The ioreg root entry of an unlocked and of a locked screen.
const (
	ioregUnlocked = `"IOConsoleLocked" = No
"IOConsoleUsers" = ({"kCGSSessionOnConsoleKey"=Yes,"kCGSSessionUserNameKey"="alice"})`
	ioregLocked = `"IOConsoleLocked" = No
"IOConsoleUsers" = ({"kCGSSessionOnConsoleKey"=Yes,"CGSSessionScreenIsLocked"=Yes,"kCGSSessionUserNameKey"="alice"})`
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
	nudgeSys = nudgeDeps{Runner: h.fake, Now: func() time.Time { return h.now }, Needs: func(context.Context, *Context) needyou.List {
		h.reads++
		return needyou.List{At: h.now, Factory: true, Review: true, Items: slices.Clone(h.items)}
	}}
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
// stdin. The first pass sums up what already waits; a new item after is
// said at once.
func TestANudgePassPostsANotificationPerItemThenSaysTheLine(t *testing.T) {
	h := newNudgeHarness(t)
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now.Add(-2*time.Hour))}
	n := h.loop(t)
	n.pass(t.Context())
	if got, want := h.said(), []string{"One thing waits on you: talkable twelve three sixty-three Upgrade Alpine, for 2 hours."}; !slices.Equal(got, want) {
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
}

// A voice that fails is logged once an hour and the loop goes on: each
// tick is a pass, and each pass still says its line.
func TestAFailingVoiceDoesNotStopTheLoop(t *testing.T) {
	h := newNudgeHarness(t, daemonRuleExit([]string{"say"}, 1, "no voice"))
	ticks := make(chan time.Time)
	nudgeSys.Ticker = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	needs := nudgeSys.Needs
	nudgeSys.Needs = func(ctx context.Context, c *Context) needyou.List {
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
// after the unlock says one summary and posts a note per item.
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
	want := []string{"Two things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine, for 10 minutes."}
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
	for _, want := range []string{nudgeLabel + ".plist", "<string>nudge</string>\n\t\t<string>run</string>", h.ctx.Layout.NudgeLog(), "<string>Interactive</string>"} {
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
	if nudgeScreenLocked([]byte(ioregUnlocked)) || !nudgeScreenLocked([]byte(ioregLocked)) ||
		!nudgeScreenLocked([]byte(`"IOConsoleLocked" = Yes`)) {
		t.Error("nudgeScreenLocked misreads ioreg")
	}
}
