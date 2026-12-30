package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/nudge"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// needsNow is what `magnum needs --json` of f prints.
func needsNow(t *testing.T, f *inspFixture) needyou.List {
	t.Helper()
	if code := f.run("needs", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	var l needyou.List
	if err := json.Unmarshal(f.Out.Bytes(), &l); err != nil {
		t.Fatalf("%v\n%s", err, f.Out.String())
	}
	return l
}

// The evening of 2026-12-24: an agent kind paused for a login and a PR in
// needs_attention that Codex had flagged stood in no list. Both lead it
// now, the pause first, in the words of what you do, and so on every reader
// (the board, the factory screen, the factory's status), until each ends. A
// pause that ends by itself waits on nobody.
func TestNeedsLeadsWithAPauseAndAFlaggedPRsAttention(t *testing.T) {
	f, _ := needsFixture(t)
	ctx, st := context.Background(), f.store()
	_, pr := inspSeedPR(t, st, "talkable/talkable", 11990, store.PRNeedsAttention, func(u *store.PRUpdate) {
		u.Set("last_error", "the judge still works on a dialog: Rotate the signing keys?")
	})
	set := func(kv ...string) {
		t.Helper()
		for i := 0; i < len(kv); i += 2 {
			if err := st.SetKV(ctx, kv[i], kv[i+1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	set(store.KVPRCodexFlag(pr.ID), `{"kind":"warning","by":"magnum","fallback":"claude-judge"}`, engine.KVPRAttention(pr.ID), "agent_busy",
		store.KVToolPausedReason("claude"), "login_required", store.KVToolPausedUntil("claude"), store.FormatTime(time.Now().Add(-time.Minute)),
		store.KVToolPausedReason("codex"), "usage_limit", store.KVToolPausedUntil("codex"), store.FormatTime(time.Now().Add(time.Hour)))

	l := needsNow(t, f)
	if len(l.Items) != 7 || !slices.Equal(needKeys(l.Items)[:3], []string{"pause:claude", "talkable/talkable#11970", "talkable/talkable#11990"}) {
		t.Fatalf("needs = %v", needKeys(l.Items))
	}
	if it := l.Items[0]; it.Kind != needyou.KindPause || !strings.HasPrefix(it.Line, "log in to claude: its login expired at ") || it.Since.IsZero() {
		t.Errorf("the pause: %+v", it)
	}
	if it := l.Items[2]; it.Line != "talkable/talkable#11990 needs you: an agent of its last round is stuck" || it.Cause != "agent_busy" {
		t.Errorf("the flagged PR: %+v", it)
	}

	c := loaded(t, f.Ctx)
	want := needKeys(l.Items)
	if s := factoryNeeds(c, needsPID, nil, true); s == nil || !slices.Equal(needKeys(s.Items), want) {
		t.Errorf("factory status's needs_you = %+v, want %v", s, want)
	}
	src := &factoryScreenSource{c: c, now: inspNow}
	defer src.close()
	if got := src.needs(ctx, needsPID, nil, true); !slices.Equal(needKeys(got.Items), want) {
		t.Errorf("the factory screen's list = %v, want %v", needKeys(got.Items), want)
	}
	board := newBoardNeeds(c, statusDeps{Store: st}, nil)
	defer board.close()
	if got := board.list(ctx); !slices.Equal(needKeys(got.Items), want) {
		t.Errorf("the board's list = %v, want %v", needKeys(got.Items), want)
	}

	// A hooks' review and a watch paused after a leak wait on you too; a
	// kind no role launches and a watch that is no more do not.
	set(store.KVToolPausedReason("codex"), engine.HooksReviewPauseReason, store.KVWatchPaused("talkable"), "identity leak on x: posted as alice",
		store.KVToolPausedReason("other"), "login_required", store.KVWatchPaused("gone"), "identity leak")
	if got := needKeys(needsNow(t, f).Items); !slices.Equal(got[:3], []string{"pause:claude", "pause:codex", "pause:watch:talkable"}) {
		t.Errorf("needs = %v", got)
	}
	for _, k := range []string{store.KVToolPausedReason("claude"), store.KVToolPausedReason("codex"), store.KVWatchPaused("talkable")} {
		if err := st.DeleteKV(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	if got := needKeys(needsNow(t, f).Items); got[0] != "talkable/talkable#11970" || len(got) != 6 {
		t.Errorf("the pauses ended: %v", got)
	}
}

// phone gives h's config an [herdr] urgent_push program, which the fake
// runner answers for with err (nil: sent), and returns its messages so far.
func (h *nudgeHarness) phone(t *testing.T, err *error) func() []string {
	t.Helper()
	prog := filepath.Join(t.TempDir(), "phone-push")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.fake.Rules = append([]execx.Rule{{Prefix: []string{prog}, Fn: func(execx.Cmd) (execx.Result, error) { return execx.Result{}, *err }}}, h.fake.Rules...)
	cfg := *h.ctx.preset
	cfg.Herdr.UrgentPush, cfg.Herdr.Notify = prog, true
	h.ctx.preset = &cfg
	return func() (out []string) {
		for _, c := range h.fake.CallsWithPrefix(prog) {
			out = append(out, strings.Join(c.Args, " "))
		}
		return out
	}
}

// stuck is a PR in needs_attention whose title and words hold what the
// phone must not get.
func stuck(n int, since time.Time) needyou.Item {
	it := talkable(n, "Rotate the signing keys", since)
	it.Cause, it.Wait = "blocked", needyou.AttentionWait("blocked")
	it.Line, it.Words = it.Key+" "+it.Wait, it.Key+" needs you: magnum: waits at: Allow this command?"
	return it
}

// A pass sends what only you can end through [herdr] urgent_push, in fixed
// words, also on a call; the next pass and a restart send nothing more
// before the first reminder's step; an ordinary wait never goes there. The
// log says how many, never the words.
func TestANudgePassPushesWhatOnlyYouCanEndToThePhone(t *testing.T) {
	var fail error
	h := newNudgeHarness(t, daemonRuleOK([]string{"on-call"}, "")) // exits 0: a call is on
	pushed := h.phone(t, &fail)
	h.ctx.preset.Nudge.OnCallCommand = []string{"on-call"}
	h.items = []needyou.Item{stuck(7, h.now.Add(-40*time.Minute)), talkable(9, "Topic", h.now)}
	h.loop(t).pass(t.Context())
	const want = "notify --error --strict --source magnum --title Magnum needs you -- talkable#7 needs you: its judge is blocked, for 40 minutes"
	if got := pushed(); !slices.Equal(got, []string{want}) {
		t.Fatalf("pushed %q\nwant   %q", got, want)
	}
	if len(h.said()) != 0 {
		t.Errorf("said %q on a call", h.said())
	}
	h.now = h.now.Add(30 * time.Second)
	h.loop(t).pass(t.Context()) // a restart
	if got := pushed(); len(got) != 1 {
		t.Errorf("a restart pushed again: %q", got)
	}
	h.now = h.now.Add(time.Hour)
	h.loop(t).pass(t.Context())
	if got := pushed(); len(got) != 2 || !strings.HasSuffix(got[1], "for 2 hours") {
		t.Errorf("the one reminder: %q", got)
	}
	if log := h.log.String(); !strings.Contains(log, "nudge: pushed to the phone") || strings.Contains(log, "judge is blocked") {
		t.Errorf("the log:\n%s", log)
	}
}

// registry gives h a registry file, as the daemon keeps it, and returns the
// phone's events in it so far, "level kind alert/key/try/result".
func (h *nudgeHarness) registry(t *testing.T) func() []string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(h.ctx.Layout.DB()), 0o700); err != nil {
		t.Fatal(err)
	}
	storetest.Seed(t, h.ctx.Layout.DB())
	return func() (out []string) {
		st := storetest.OpenFile(t, h.ctx.Layout.DB())
		defer st.Close()
		rows, err := st.DB().QueryContext(t.Context(), "SELECT level, kind, message, data_json FROM events WHERE kind LIKE 'phone.%' ORDER BY id")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var level, kind, msg, data string
			var try store.PhoneTry
			if err := rows.Scan(&level, &kind, &msg, &data); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(data), &try); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprintf("%s %s %s/%s/%d/%s", level, kind, try.Alert, try.Key, try.Try, try.Result))
			if strings.Contains(msg+data, "judge is blocked") {
				t.Errorf("an event holds the message: %s %s", msg, data)
			}
		}
		return out
	}
}

// Each try of a message is recorded; one the server refuses is tried again a
// minute and three minutes later. Then the channel's failure waits on you in
// `magnum needs`, which is no message to the phone, until a try is accepted.
// Without a program nothing is counted as sent, so setting the key sends at
// the next pass, with no restart.
func TestARefusedPhoneMessageIsRecordedTriedAgainAndThenListed(t *testing.T) {
	var fail error = &execx.ExitError{Code: 1}
	h := newNudgeHarness(t)
	events := h.registry(t)
	h.items = []needyou.Item{stuck(7, h.now)}
	n := h.loop(t)
	n.pass(t.Context())
	if len(h.said()) != 1 {
		t.Fatalf("said %q", h.said())
	}
	pushed := h.phone(t, &fail)
	step := func(d time.Duration, want int) {
		t.Helper()
		h.now = h.now.Add(d)
		n.pass(t.Context())
		if got := pushed(); len(got) != want {
			t.Errorf("after %v more: %d tries, want %d", d, len(got), want)
		}
	}
	failed := func() string {
		t.Helper()
		st := storetest.OpenFile(t, h.ctx.Layout.DB())
		defer st.Close()
		cfg := *h.ctx.preset
		items, err := yourPauses(t.Context(), st, &cfg, h.now)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 0 {
			return ""
		}
		return items[0].Key + " " + items[0].Line
	}
	step(30*time.Second, 1)
	step(30*time.Second, 1)
	step(30*time.Second, 2)
	step(2*time.Minute, 2)
	if got := failed(); got != "" {
		t.Errorf("listed before the last try: %q", got)
	}
	step(time.Minute, 3)
	if got := failed(); !strings.HasPrefix(got, "pause:phone ") || !strings.Contains(got, "its server took none of the last tries") {
		t.Errorf("the failed channel: %q", got)
	}
	step(time.Minute, 3)
	fail = nil
	step(time.Hour, 4)
	if got := failed(); got != "" {
		t.Errorf("listed after an accepted message: %q", got)
	}
	key := h.items[0].Key
	want := []string{"warn phone.alert attention/" + key + "/1/refused", "warn phone.alert attention/" + key + "/2/refused",
		"warn phone.alert attention/" + key + "/3/refused", "warn phone.failed attention/" + key + "/3/refused", "info phone.alert attention/" + key + "/1/accepted"}
	if got := events(); !slices.Equal(got, want) {
		t.Errorf("events %q\nwant   %q", got, want)
	}
	h.ctx.preset.Herdr.Notify = false
	step(25*time.Hour, 4)
}

// `magnum status` says since when the messages to the phone fail.
func TestStatusSaysThePhoneChannelFails(t *testing.T) {
	at := time.Date(2026, 12, 25, 9, 0, 0, 0, time.Local)
	var out bytes.Buffer
	statusRenderDaemons(&out, statusReport{GeneratedAt: at, PhoneFailed: &store.PhoneFailure{Since: at.Add(-time.Hour), Result: "timed_out"}})
	if got := out.String(); !strings.HasPrefix(got, "phone ") || !strings.Contains(got, "its last tries got no answer") || !strings.Contains(got, "08:00") {
		t.Errorf("status = %q", got)
	}
	out.Reset()
	statusRenderDaemons(&out, statusReport{GeneratedAt: at})
	if out.Len() != 0 {
		t.Errorf("status with a phone that works = %q", out.String())
	}
}

// `magnum nudge test` also sends a marked message to the phone, and its
// server's word decides the command's end.
func TestNudgeTestTriesThePhone(t *testing.T) {
	var fail error
	h := newNudgeHarness(t)
	events := h.registry(t)
	pushed := h.phone(t, &fail)
	if code := h.run("nudge", "test"); code != 0 || !strings.Contains(h.stdout.String(), "its server took it") {
		t.Errorf("test: %d: %s%s", code, h.stdout, h.stderr)
	}
	fail = &execx.ExitError{Code: 1}
	if code := h.run("nudge", "test"); code != 1 || !strings.Contains(h.stderr.String(), "urgent_push: refused") {
		t.Errorf("a refused test: %d: %s", code, h.stderr)
	}
	if got := pushed(); len(got) != 2 || !strings.HasPrefix(got[0], "notify --error --strict --source magnum --title magnum nudge -- ") {
		t.Errorf("pushed %q", got)
	}
	if got, want := events(), []string{"info phone.alert test/test/1/accepted", "warn phone.alert test/test/1/refused"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

// On a server the voice is off and there is no notifier: the test still
// tries the phone, and a message its server takes ends the failure that
// `magnum needs` names this very test for. With no phone either, there is
// nothing to try.
func TestNudgeTestTriesThePhoneAlone(t *testing.T) {
	var fail error
	h := newNudgeHarness(t)
	h.registry(t)
	cfg := *h.ctx.preset
	cfg.Nudge.Voice, cfg.Nudge.Notifier = false, ""
	h.ctx.preset = &cfg
	if code := h.run("nudge", "test"); code != 1 || !strings.Contains(h.stderr.String(), "nothing to try") || !strings.Contains(h.stderr.String(), "urgent_push") {
		t.Errorf("with nothing to try: %d: %s", code, h.stderr)
	}
	pushed := h.phone(t, &fail)
	st := storetest.OpenFile(t, h.ctx.Layout.DB())
	defer st.Close()
	if err := st.RecordPhoneTries(t.Context(), []store.PhoneTry{{Alert: "pause", Key: "pause:codex", Try: 3, Result: "refused"}}, true); err != nil {
		t.Fatal(err)
	}
	pauses := func() []needyou.Item {
		t.Helper()
		cfg := *h.ctx.preset
		items, err := yourPauses(t.Context(), st, &cfg, h.now)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	if got := pauses(); len(got) != 1 || !strings.HasPrefix(got[0].Line, "Magnum cannot send alerts to your phone since ") ||
		!strings.HasSuffix(got[0].Line, "; pair the phone with the server again, then send a test with `magnum nudge test`") {
		t.Fatalf("the failed channel: %+v", got)
	}
	if code := h.run("nudge", "test"); code != 0 || len(pushed()) != 1 || !strings.Contains(h.stdout.String(), "its server took it") {
		t.Errorf("test: %d, pushed %q: %s%s", code, pushed(), h.stdout, h.stderr)
	}
	if got := pauses(); len(got) != 0 {
		t.Errorf("listed after an accepted test: %+v", got)
	}
	if got := h.said(); len(got) != 0 {
		t.Errorf("said %q with the voice off", got)
	}
}

// A server with no [nudge] section has the voice on, with `say`, which only a
// Mac has: the test goes on to the phone and passes. With nothing else to
// try, on a Mac, or with a voice command of your own, a voice that is not
// there still fails the test.
func TestNudgeTestPassesOverTheMacsVoiceOnAServer(t *testing.T) {
	missing := func(name string) execx.Rule {
		return execx.Rule{Prefix: []string{name}, Result: execx.Result{Code: -1},
			Err: &execx.RunError{Cmd: execx.Cmd{Name: name}, Err: &exec.Error{Name: name, Err: exec.ErrNotFound}}}
	}
	for _, c := range []struct {
		name, host, voice string
		there, phone      bool
		code              int
		says              string
	}{
		{"a server", "linux", "say", false, true, 0, "no voice here"},
		{"a server with a say of its own", "linux", "say", true, true, 0, "said it through say"},
		{"a server with nothing else to try", "linux", "say", false, false, 1, "did not start"},
		{"a server whose own voice is gone", "linux", "espeak", false, true, 1, "did not start"},
		{"a Mac", "darwin", "say", false, true, 1, "did not start"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(execx.SetHostOS(c.host))
			var rules []execx.Rule
			if !c.there {
				rules = append(rules, missing(c.voice))
			}
			h := newNudgeHarness(t, rules...)
			h.registry(t)
			cfg := *h.ctx.preset
			cfg.Nudge.Enabled, cfg.Nudge.Voice, cfg.Nudge.VoiceCommand, cfg.Nudge.Notifier = false, true, []string{c.voice}, ""
			h.ctx.preset = &cfg
			pushed := func() []string { return nil }
			if c.phone {
				var fail error
				pushed = h.phone(t, &fail)
			}
			code := h.run("nudge", "test")
			if out := h.stdout.String() + h.stderr.String(); code != c.code || !strings.Contains(out, c.says) || (len(pushed()) == 1) != c.phone {
				t.Errorf("test: %d, pushed %q, said:\n%s\nwant %d and %q", code, pushed(), out, c.code, c.says)
			}
		})
	}
}

// The phone's server took the test, but the registry did not take the
// record: the old failure still stands, and the command says so.
func TestNudgeTestSaysThatItsResultWasNotRecorded(t *testing.T) {
	var fail error
	h := newNudgeHarness(t)
	h.registry(t)
	pushed := h.phone(t, &fail)
	if err := os.WriteFile(h.ctx.Layout.DB(), []byte("no database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run("nudge", "test"); code != 1 || len(pushed()) != 1 ||
		!strings.Contains(h.stderr.String(), "its server took it") || !strings.Contains(h.stderr.String(), "could not record") {
		t.Errorf("test: %d, pushed %q: %s%s", code, pushed(), h.stdout, h.stderr)
	}
}

// A program that does not start is one to check: pairing the phone again
// would not help.
func TestAMissingPhoneProgramIsOneToCheck(t *testing.T) {
	at := time.Date(2026, 12, 25, 9, 0, 0, 0, time.Local)
	want := "Magnum cannot send alerts to your phone since 08:00: its program does not start; check [herdr] urgent_push, then send a test with `magnum nudge test`"
	if got := needyou.PhonePause("program_missing", at.Add(-time.Hour), at).Line; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

// A daemon that stopped or stands still cannot say so: the nudge job does,
// each in a message of its own within a few minutes, recorded and repeated
// like any other. A daemon you stopped, one whose drained restart is under
// way and one that ticks are no alarm.
func TestTheNudgeJobTellsThePhoneOfADaemonThatStoppedOrStandsStill(t *testing.T) {
	const loaded, unloaded, pid = true, false, 4242
	type daemon struct {
		pid   int
		jobs  bool // launchd knows the job
		tick  time.Duration
		drain int    // the pid of the command that drains it for a restart
		note  string // "stopped": you stopped it, "reboot": it is drained for a reboot, "new": never installed
	}
	ticks := daemon{pid, loaded, 0, 0, ""}
	for name, c := range map[string]struct {
		review, factory daemon
		want            string // the message's title and its alert, "" for none
	}{
		"both tick":                     {ticks, ticks, ""},
		"review stopped":                {daemon{0, loaded, time.Hour, 0, ""}, ticks, "the review daemon stopped review_stopped/daemon:review"},
		"factory stopped":               {ticks, daemon{0, loaded, time.Hour, 0, ""}, "the factory daemon stopped factory_stopped/daemon:factory"},
		"review stands still":           {daemon{pid, loaded, time.Hour, 0, ""}, ticks, "the review daemon stands still review_not_ticking/daemon:review"},
		"factory stands still":          {ticks, daemon{pid, loaded, time.Hour, 0, ""}, "the factory daemon stands still factory_not_ticking/daemon:factory"},
		"you stopped both":              {daemon{0, unloaded, time.Hour, 0, "stopped"}, daemon{0, unloaded, time.Hour, 0, "stopped"}, ""},
		"an install failed, review":     {daemon{0, unloaded, time.Hour, 0, ""}, ticks, "the review daemon stopped review_stopped/daemon:review"},
		"an install failed, factory":    {ticks, daemon{0, unloaded, time.Hour, 0, ""}, "the factory daemon stopped factory_stopped/daemon:factory"},
		"a crash after your last stop":  {daemon{0, loaded, time.Hour, 0, "stopped"}, ticks, "the review daemon stopped review_stopped/daemon:review"},
		"the factory never installed":   {ticks, daemon{0, unloaded, time.Hour, 0, "new"}, ""},
		"drained for a reboot":          {daemon{0, loaded, time.Hour, 0, "reboot"}, ticks, ""},
		"the reboot it waited for came": {daemon{0, loaded, time.Hour, 0, "rebooted"}, ticks, "the review daemon stopped review_stopped/daemon:review"},
		"drained restarts in flight":    {daemon{0, loaded, time.Hour, 77, ""}, daemon{0, loaded, time.Hour, 77, ""}, ""},
		"the restart's command is gone": {daemon{0, loaded, time.Hour, 66, ""}, ticks, "the review daemon stopped review_stopped/daemon:review"},
	} {
		t.Run(name, func(t *testing.T) {
			var fail error
			job := func(label string, d daemon) execx.Rule {
				r := execx.Rule{Prefix: []string{"launchctl", "print", "gui/501/" + label}}
				if d.jobs {
					r.Result.Stdout = []byte(launchctlPrint("running", d.pid))
				} else {
					r.Result.Code, r.Result.Stderr = 113, []byte("Could not find service")
				}
				return r
			}
			h := newNudgeHarness(t, job(launchd.DefaultLabel, c.review), job(factory.LaunchLabel, c.factory))
			events := h.registry(t)
			pushed := h.phone(t, &fail)
			old := controlSys
			t.Cleanup(func() { controlSys = old })
			controlSys.FactoryAlive = func(paths.Layout) int { return c.factory.pid }
			daemonSys.DaemonPID = func(paths.Layout) (int, error) { return c.review.pid, nil }
			nudgeSys.Daemons, nudgeSys.DrainerAlive = nil, func(pid int) bool { return pid == 77 }
			controlSys.Boot = func(context.Context) (engine.BootID, error) { return engine.BootID{Session: "one"}, nil }
			for name, d := range map[string]daemon{needyou.DaemonReview: c.review, needyou.DaemonFactory: c.factory} {
				if d.note == "stopped" {
					markStopped(h.ctx, name)
				}
			}
			start := h.now
			at := func(d daemon) time.Time { // a daemon that ticks does so at each pass
				if d.tick == 0 {
					return h.now
				}
				return start.Add(-d.tick)
			}
			record := func() {
				t.Helper()
				st := storetest.OpenFile(t, h.ctx.Layout.DB())
				defer st.Close()
				kv := map[string]string{store.KVDaemonStartedAt: store.FormatTime(start.Add(-2 * time.Hour)),
					store.KVDaemonLastTick: store.FormatTime(at(c.review)), store.KVDaemonTickEnded: store.FormatTime(at(c.review))}
				if c.review.drain > 0 {
					kv[engine.KVDaemonDraining] = engine.Drain{Since: start, PID: c.review.drain}.Value()
				}
				if boot, ok := map[string]string{"reboot": "one", "rebooted": "the boot before"}[c.review.note]; ok {
					kv[engine.KVDaemonRebootDrain] = engine.RebootDrain{Generation: 1, Since: start, Until: engine.DrainUntilBoot, Boot: engine.BootID{Session: boot}}.Value()
				}
				for k, v := range kv {
					if err := st.SetKV(t.Context(), k, v); err != nil {
						t.Fatal(err)
					}
				}
				if c.factory.drain > 0 {
					if err := factory.WriteDrain(h.ctx.Layout, factory.Drain{Since: start, PID: c.factory.drain}.Value()); err != nil {
						t.Fatal(err)
					}
				}
				if c.factory.note == "new" {
					return
				}
				b, _ := json.Marshal(factory.TickRecord{PID: pid, At: at(c.factory), Ended: at(c.factory)})
				if err := os.MkdirAll(filepath.Dir(h.ctx.Layout.FactoryTick()), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(h.ctx.Layout.FactoryTick(), b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			n := h.loop(t)
			for i := range 11 { // five minutes
				record()
				n.pass(t.Context())
				if got := pushed(); i == 0 && len(got) != 0 {
					t.Errorf("the first look pushed %q", got)
				}
				h.now = h.now.Add(30 * time.Second)
			}
			got := pushed()
			if c.want == "" {
				if len(got) != 0 {
					t.Errorf("pushed %q", got)
				}
				return
			}
			i := strings.LastIndex(c.want, " ")
			title, alert := c.want[:i], c.want[i+1:]
			if len(got) != 1 || !strings.HasPrefix(got[0], "notify --error --strict --source magnum --title Magnum: "+title+" -- the ") {
				t.Fatalf("pushed %q, want one %q", got, title)
			}
			if ev, want := events(), []string{"info phone.alert " + alert + "/1/accepted"}; !slices.Equal(ev, want) {
				t.Errorf("events %q, want %q", ev, want)
			}
			h.now = h.now.Add(4 * time.Minute)
			h.loop(t).pass(t.Context()) // a restart of the job
			if got := pushed(); len(got) != 1 {
				t.Errorf("a restart pushed again: %q", got)
			}
		})
	}
}

// The job claims the daemon's alerts only of a pass that read the review
// daemon's list, and the daemons' own stalls only of one that could look at
// both; else each daemon sends its own.
func TestTheNudgeJobClaimsOnlyWhatItReads(t *testing.T) {
	var fail error
	h := newNudgeHarness(t)
	h.registry(t)
	h.phone(t, &fail)
	review, unknown := true, false
	nudgeSys.Needs = func(context.Context, *Context) (needyou.List, error) {
		return needyou.List{At: h.now, Factory: true, Review: review}, nil
	}
	nudgeSys.Daemons = func(context.Context, *Context, time.Time) []nudge.DaemonLook {
		return []nudge.DaemonLook{{Daemon: needyou.DaemonReview, Unknown: unknown, Running: true, Ticking: true}}
	}
	n := h.loop(t)
	for _, want := range []bool{true, false} {
		review, unknown = want, !want
		n.pass(t.Context())
		if rec, _, err := readNudgeRecord(h.ctx.Layout); err != nil || rec.Phone != want || rec.Watches != want {
			t.Errorf("list read %v: phone %v, watches %v, %v", want, rec.Phone, rec.Watches, err)
		}
	}
}

// An install and daemon-restart's reload take your stop back as they unload
// the job, so one that fails after that is an alarm; a daemon that starts by
// hand (`mise run dev`) leaves the record, and its end is no alarm.
func TestALoadTakesYourStopBack(t *testing.T) {
	noLoad := execx.Rule{Prefix: []string{"launchctl", "bootstrap"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		return execx.Result{Code: 1}, &execx.ExitError{Cmd: c, Code: 1, Stderr: "Bootstrap failed"}
	}}
	check := func(what string, dt *daemonGroupTest, daemon string) {
		t.Helper()
		if _, err := os.Stat(dt.ctx.Layout.DaemonStopped(daemon)); !os.IsNotExist(err) {
			t.Errorf("a failed %s leaves your stop on record: %v", what, err)
		}
	}
	dt := newDaemonGroupTest(t, append([]execx.Rule{noLoad}, installRules(herdrPluginListEmpty)...)...)
	dt.writeBinary(t)
	markStopped(dt.ctx, needyou.DaemonReview)
	if code := dt.run("install"); code == 0 {
		t.Fatalf("install passed: %s", dt.stdout)
	}
	check("install", dt, needyou.DaemonReview)

	dt, _ = factoryInstallTest(t)
	dt.fake.Rules = append([]execx.Rule{noLoad}, dt.fake.Rules...)
	markStopped(dt.ctx, needyou.DaemonFactory)
	if code := dt.run("factory", "install", "--now"); code == 0 {
		t.Fatalf("factory install passed: %s", dt.stdout)
	}
	check("factory install", dt, needyou.DaemonFactory)

	f := newFakeLaunchd()
	f.spawnFails, f.bootstrap = true, execx.Result{Code: 1}
	dt, _, _ = restartSetup(t, f)
	storetest.Seed(t, dt.ctx.Layout.DB())
	markStopped(dt.ctx, needyou.DaemonReview)
	if code := dt.run("daemon-restart"); code == 0 {
		t.Fatalf("daemon-restart passed: %s", dt.stdout)
	}
	check("reload", dt, needyou.DaemonReview)
}

// Your stop is on record until the daemon is installed again.
func TestDaemonStopAndTheUninstallsRecordYourStop(t *testing.T) {
	for cmd, daemon := range map[string]string{"daemon-stop": needyou.DaemonReview, "uninstall": needyou.DaemonReview, "factory uninstall": needyou.DaemonFactory} {
		args := strings.Fields(cmd)
		dt := newDaemonGroupTest(t, daemonRuleExit([]string{"launchctl", "print"}, 113, "Could not find service"), daemonRuleOK([]string{"launchctl"}, ""),
			daemonRuleOK([]string{"herdr"}, herdrPluginListEmpty))
		if code := dt.run(args[0], args[1:]...); code != 0 {
			t.Fatalf("%s: %d: %s", cmd, code, dt.stderr)
		}
		mark := dt.ctx.Layout.DaemonStopped(daemon)
		if _, err := os.Stat(mark); err != nil {
			t.Errorf("%s records no stop: %v", cmd, err)
		}
	}
}

// The job goes on with the schedule of an alert the daemon told the phone of
// while it was down, instead of telling it again.
func TestTheNudgeJobGoesOnFromTheDaemonsMessage(t *testing.T) {
	var fail error
	h := newNudgeHarness(t)
	h.registry(t)
	pushed := h.phone(t, &fail)
	h.items = []needyou.Item{stuck(7, h.now.Add(-5*time.Minute))}
	try := store.PhoneTry{Alert: needyou.AlertAttention, Key: h.items[0].Key, Try: 1, Result: "accepted"}
	if err := loaded(t, h.ctx).recordPhone(t.Context(), h.now.Add(-4*time.Minute), []store.PhoneTry{try}, false); err != nil {
		t.Fatal(err)
	}
	n := h.loop(t)
	n.pass(t.Context())
	if got := pushed(); len(got) != 0 {
		t.Errorf("told again: %q", got)
	}
	h.now = h.now.Add(56 * time.Minute)
	n.pass(t.Context())
	if got := pushed(); len(got) != 1 {
		t.Errorf("the one reminder: %q", got)
	}
}

// One lost login is one item: the PR whose round waits for it is none. The
// PR of an agent magnum could not replace (login.needs_person) is one only
// you can end.
func TestALoginsWaitIsNoItemAndAnAgentStuckOnItIsOne(t *testing.T) {
	f, _ := needsFixture(t)
	ctx, st := context.Background(), f.store()
	before := needKeys(needsNow(t, f).Items)
	inspSeedPR(t, st, "talkable/talkable", 11990, store.PRPaused, func(u *store.PRUpdate) {
		u.Set("last_error", "login_required: judge waits for the login of codex")
	})
	_, stuck := inspSeedPR(t, st, "talkable/talkable", 11991, store.PRNeedsAttention, func(u *store.PRUpdate) {
		u.Set("last_error", "judge of the last round is stuck on its old login; magnum leaves it: the one try to end it failed")
	})
	for k, v := range map[string]string{engine.KVPRAttention(stuck.ID): attention.KindAgentBusy, store.KVToolPausedReason("codex"): "login_required"} {
		if err := st.SetKV(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	items := needsNow(t, f).Items
	var added []string
	for _, it := range items {
		if slices.Contains(before, it.Key) {
			continue
		}
		added = append(added, it.Key)
		if !it.MustAct() {
			t.Errorf("%s is not one only you can end: %+v", it.Key, it)
		}
	}
	if !slices.Equal(added, []string{"pause:codex", "talkable/talkable#11991"}) {
		t.Errorf("the login added %q", added)
	}
}
