package cli

// `magnum nudge run`: every 30 s it reads what waits on you (the list of
// `magnum needs`), asks the planner (internal/nudge) what to say, and says
// it through [nudge] voice_command and posts its notifications through
// terminal-notifier, whose click runs `magnum goto <key>`; while [nudge]
// on_call_command finds a call on, it posts them with no chime and plays
// nothing aloud, and while [nudge] audio_playing_command finds another
// app's sound, it shows each line as its notifications alone, the same way.
// Nothing it runs stops the loop: a voice, a player, a notifier, a call
// check or an audio check that fails or hangs is logged once an hour. What
// it said is kept in nudge.json (State), so a restart does not say it all
// again. DECISIONS "magnum nudges you about what waits on you, aloud and in
// a notification", "A call holds the nudges' voice, not their
// notifications" and "Other audio turns a nudge's line into a silent
// notification".

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/nudge"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// nudgeLabel is the LaunchAgent of `magnum nudge run`.
const nudgeLabel = "zhuravel.magnum.nudge"

const (
	// nudgeEvery is how often `magnum nudge run` looks at the list.
	nudgeEvery = 30 * time.Second
	// nudgeVoiceTimeout bounds the voice's line, nudgeSoundTimeout the
	// player's sound and nudgeNotifyTimeout a notification's post.
	nudgeVoiceTimeout  = time.Minute
	nudgeSoundTimeout  = 30 * time.Second
	nudgeNotifyTimeout = 10 * time.Second
	// nudgeCheckTimeout bounds [nudge] on_call_command and
	// audio_playing_command: one that does not end in time counts as no
	// call, or no audio. execx sends SIGTERM at the timeout and SIGKILL
	// killGrace (5 s) later, so a hung check holds a pass about 10 s at most;
	// the two run one after the other, so two hung checks about 20 s.
	nudgeCheckTimeout = 5 * time.Second
	// nudgeWarnEvery is how often one cause of failure is logged at most.
	nudgeWarnEvery = time.Hour
	// nudgeAllow is where macOS lets terminal-notifier post.
	nudgeAllow = "System Settings > Notifications > terminal-notifier > Allow"
	// nudgeIoreg reads whether the screen is locked (nudgeScreenLocked).
	nudgeIoreg = "/usr/sbin/ioreg"
	// nudgeUnreadWarn is how long a daemon's list stays unread before the
	// loop logs it (once in nudgeWarnEvery): a daemon's restart is shorter.
	nudgeUnreadWarn = 5 * time.Minute
	// nudgeStale is how old a saved record's last pass is when a start
	// takes it for a downtime: about two passes.
	nudgeStale = 2 * nudgeEvery
)

// nudgeDeps is what `magnum nudge` reaches outside itself, which tests
// replace (nudgeSys): the runner of the voice, the player, the notifier,
// the call check and ioreg (nil: execx.Real), the clock (nil: time.Now),
// the ticker of the passes (nil: time.NewTicker), the read of what waits on
// you from this machine's registries (nil: nudgeReadNeeds; [nudge]
// needs_command reads it through the runner instead: nudgeNeedsNow) and
// whether the factory daemon runs (nil: the screens' cheap check,
// controlSys.FactoryAlive).
type nudgeDeps struct {
	Runner      execx.Runner
	Now         func() time.Time
	Ticker      func(d time.Duration) (<-chan time.Time, func())
	Needs       func(ctx context.Context, c *Context) (needyou.List, error)
	FactoryRuns func(c *Context) bool
}

var nudgeSys nudgeDeps

func (d nudgeDeps) runner() execx.Runner {
	if d.Runner != nil {
		return d.Runner
	}
	return &execx.Real{}
}

func (d nudgeDeps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d nudgeDeps) ticker(every time.Duration) (<-chan time.Time, func()) {
	if d.Ticker != nil {
		return d.Ticker(every)
	}
	t := time.NewTicker(every)
	return t.C, t.Stop
}

func (d nudgeDeps) factoryRuns(c *Context) bool {
	if d.FactoryRuns != nil {
		return d.FactoryRuns(c)
	}
	return controlSys.FactoryAlive(c.Layout) > 0
}

func (d nudgeDeps) needs(ctx context.Context, c *Context) (needyou.List, error) {
	if d.Needs != nil {
		return d.Needs(ctx, c)
	}
	return nudgeReadNeeds(ctx, c)
}

// nudgeReadNeeds is what waits on you, as `magnum needs` reads it: the
// factory daemon's needs.json and magnum's registry, opened for this read
// alone (query only, never migrated), so a daemon's restart on a new
// schema does not hold it. The error says why the registry was not read:
// store.ErrSchemaNewer when a newer build migrated it.
func nudgeReadNeeds(ctx context.Context, c *Context) (needyou.List, error) {
	st, err := nudgeOpenRegistry(c.Layout)
	if st != nil {
		defer st.Close()
	}
	return gatherNeeds(ctx, c, st), err
}

// nudgeOpenRegistry is openMagnumQuery with the reason it opens none.
func nudgeOpenRegistry(l paths.Layout) (*store.Store, error) {
	if !fsx.Exists(l.DB()) {
		return nil, errors.New("magnum's registry does not exist")
	}
	return store.OpenWith(l.DB(), store.Options{QueryOnly: true, BeforeMigrate: func(from, to int) error {
		return fmt.Errorf("magnum's registry is at schema %d and this build reads %d", from, to)
	}})
}

// errNudgeNewBuild ends `magnum nudge run` with a non-zero status, which
// launchd's KeepAlive (SuccessfulExit false) restarts on the new build.
var errNudgeNewBuild = errors.New("magnum's registry is newer than this build, and a new build is installed: exiting for launchd to start it")

// errNudgeRebuilt ends `magnum nudge run` with a non-zero status, which
// launchd's KeepAlive restarts on the new build: with [nudge] needs_command
// set a new build that passes its check is on disk (nudgeLoop.rebuilt).
var errNudgeRebuilt = errors.New("a new build is installed and passes its check: exiting for launchd to start it")

// errNudgeOff ends `magnum nudge run` with status 0, which launchd does not
// restart: the config turned the nudges off while it ran.
var errNudgeOff = errors.New("[nudge] enabled is false: exiting")

// nudgeConfigNow reads the config as it is now (as
// Context.LoadConfig loads it, without keeping it), for a run that
// follows it.
func nudgeConfigNow(c *Context) (*config.Config, error) {
	if c.preset != nil {
		return c.preset, nil
	}
	return config.Load(c.Layout, c.cfgPath)
}

// nudgePhone is the program that sends what only you can end to the phone:
// [herdr] urgent_push, "" without one or while [herdr] notify is off, which
// silences the daemons' toasts and their pushes too.
func nudgePhone(cfg *config.Config) string {
	if !cfg.Herdr.Notify {
		return ""
	}
	return cfg.Herdr.UrgentPush
}

// nudgeUnread are the daemons whose lists l does not hold in full: each
// whose own part was not read, and both when the factory screen's home was
// not (l.HomeUnread), whose rows hold waits of both (a task's, your own
// PR's).
func nudgeUnread(l needyou.List) []string {
	var out []string
	if !l.Factory || l.HomeUnread {
		out = append(out, needyou.DaemonFactory)
	}
	if !l.Review || l.HomeUnread {
		out = append(out, needyou.DaemonReview)
	}
	return out
}

// nudgeRecord is nudge.json: the pid of the `magnum nudge run` that wrote
// it, its last pass and the hold that kept that pass silent, whether that
// pass found a call on (on_call_command exited 0: it said nothing aloud),
// whether it found another app's sound (audio_playing_command exited 0: its
// line was shown as its notifications alone),
// when macOS last refused terminal-notifier (zero once a post went out), and
// the planner's state, which also keeps since when each daemon's list is
// not read (nudge.State.Unread) and what a call held back.
type nudgeRecord struct {
	PID            int         `json:"pid"`
	At             time.Time   `json:"at"`
	Hold           string      `json:"hold,omitempty"`
	OnCall         bool        `json:"on_call,omitempty"`
	Playing        bool        `json:"playing,omitempty"`
	NotifierDenied time.Time   `json:"notifier_denied,omitzero"`
	State          nudge.State `json:"state"`
}

// readNudgeRecord reads nudge.json; ok is false when there is none.
func readNudgeRecord(l paths.Layout) (rec nudgeRecord, ok bool, err error) {
	b, err := fsx.ReadRegular(l.NudgeState(), 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nudgeRecord{}, false, nil
	}
	if err != nil {
		return nudgeRecord{}, false, err
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return nudgeRecord{}, false, fmt.Errorf("%s: %w", l.NudgeState(), err)
	}
	return rec, true, nil
}

// writeNudgeRecord writes nudge.json atomically.
func writeNudgeRecord(l paths.Layout, rec nudgeRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.NudgeState()), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(l.NudgeState(), b, 0o600)
}

// nudgeSnoozeRecord is nudge-snooze.json: until when the nudges are
// snoozed.
type nudgeSnoozeRecord struct {
	Until time.Time `json:"until"`
}

// readNudgeSnooze is until when the nudges are snoozed; zero when they are
// not (no file, or one that does not read).
func readNudgeSnooze(l paths.Layout) time.Time {
	b, err := fsx.ReadRegular(l.NudgeSnooze(), 4096)
	if err != nil {
		return time.Time{}
	}
	var rec nudgeSnoozeRecord
	if json.Unmarshal(b, &rec) != nil {
		return time.Time{}
	}
	return rec.Until
}

// writeNudgeSnooze snoozes the nudges until until; zero ends a snooze.
func writeNudgeSnooze(l paths.Layout, until time.Time) error {
	if until.IsZero() {
		if err := os.Remove(l.NudgeSnooze()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(nudgeSnoozeRecord{Until: until.UTC()})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.NudgeSnooze()), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(l.NudgeSnooze(), b, 0o600)
}

// snoozeNudges snoozes the nudges for d from now (the screens' key and
// `magnum nudge snooze`) and says until when.
func snoozeNudges(l paths.Layout, now time.Time, d time.Duration) (time.Time, error) {
	until := now.Add(d)
	if err := writeNudgeSnooze(l, until); err != nil {
		return time.Time{}, fmt.Errorf("snooze the nudges: %w", err)
	}
	return until, nil
}

// What `ioreg -n Root -d1` says of the screen: the console's
// IOConsoleLocked (the login window, a locked session), and each session
// of IOConsoleUsers: its user's uid (kCGSSessionUserIDKey), whether it is
// on the console (kCGSSessionOnConsoleKey) and whether its screen is
// locked (CGSSessionScreenIsLocked, which macOS sets only then).
var (
	nudgeConsoleLockedRe = regexp.MustCompile(`"IOConsoleLocked"\s*=\s*Yes`)
	nudgeSessionRe       = regexp.MustCompile(`\{[^{}]*\}`)
	nudgeSessionUIDRe    = regexp.MustCompile(`"kCGSSessionUserIDKey"\s*=\s*(\d+)`)
	nudgeOnConsoleRe     = regexp.MustCompile(`"kCGSSessionOnConsoleKey"\s*=\s*(Yes|No)`)
	nudgeSessionLockedRe = regexp.MustCompile(`"CGSSessionScreenIsLocked"\s*=\s*Yes`)
)

// nudgeScreenLocked reads from ioreg's root entry whether the nudges must
// hold for the operator of uid: they speak only while his own session is
// on the console and unlocked. Under fast user switching another user's
// session may be on the console (his PR titles are not read to it), and
// another's left locked in the background says nothing of his; no session
// on the console is the login window. known is false when no session
// reads (no uid, or no on-console key: a macOS that renamed one, or put
// the property on several lines): the caller then counts the screen as
// unlocked, so a layout it cannot read never silences the nudges for good.
func nudgeScreenLocked(ioreg []byte, uid int) (locked, known bool) {
	if nudgeConsoleLockedRe.Match(ioreg) {
		return true, true
	}
	for line := range bytes.Lines(ioreg) {
		if !bytes.Contains(line, []byte(`"IOConsoleUsers"`)) {
			continue
		}
		for _, s := range nudgeSessionRe.FindAll(line, -1) {
			id, on := nudgeSessionUIDRe.FindSubmatch(s), nudgeOnConsoleRe.FindSubmatch(s)
			if id == nil || on == nil {
				continue
			}
			known = true
			if string(on[1]) == "Yes" {
				return string(id[1]) != strconv.Itoa(uid) || nudgeSessionLockedRe.Match(s), true
			}
		}
	}
	return known, known
}

// nudgeLoop is one `magnum nudge run`: its [nudge] settings as the config
// last loaded them (reload), the planner's settings of them, the runner,
// the log, the magnum binary a notification's click runs (and launchd
// runs: what it was at the start), the environment the click carries, the
// record it keeps, and when it last logged each cause of failure.
type nudgeLoop struct {
	c       *Context
	cfg     config.Nudge
	set     nudge.Settings
	phone   string // nudgePhone
	run     execx.Runner
	log     *slog.Logger
	bin     string
	binInfo os.FileInfo
	env     string
	rec     nudgeRecord
	warned  map[string]time.Time
	// factoryOff: this run said that the factory daemon does not run.
	factoryOff bool
	// cfgBroken: this run said that the config does not load.
	cfgBroken bool
	// needsFailed: the causes of needs_command giving no list that this
	// run logged since it last gave one (nudgeLoop.needs).
	needsFailed map[string]bool
	// buildChecked: the modification time of the last new build this run
	// checked (nudgeLoop.rebuilt), so a build is checked once.
	buildChecked time.Time
}

// newNudgeLoop is the loop of c's config, its record read from nudge.json
// (a record that does not read starts afresh).
func newNudgeLoop(c *Context, log *slog.Logger) *nudgeLoop {
	n := &nudgeLoop{c: c, cfg: c.Config.Nudge, set: c.Config.Nudge.Settings(), phone: nudgePhone(c.Config), run: nudgeSys.runner(), log: log,
		bin: c.Layout.Binary(), env: nudgeClickEnv(), warned: map[string]time.Time{}}
	n.binInfo, _ = os.Stat(n.bin)
	rec, _, err := readNudgeRecord(c.Layout)
	if err != nil {
		log.Warn("nudge: the saved state does not read; starting afresh", "err", err)
	}
	// After a downtime the record's unread lists are not this run's: a
	// list unread since then is unread since now, and the pass before is
	// this run's first.
	if nudgeSys.now().Sub(rec.At) > nudgeStale {
		rec.State.Unread = nil
	}
	n.rec = rec
	return n
}

// newBuild reports whether the binary launchd runs is another build than
// the one this loop started on: a rebuild or an upgrade replaced it.
func (n *nudgeLoop) newBuild() bool {
	fi, err := os.Stat(n.bin)
	switch {
	case err != nil:
		return false // being replaced: the next pass looks again
	case n.binInfo == nil:
		return true
	}
	return !os.SameFile(fi, n.binInfo) || !fi.ModTime().Equal(n.binInfo.ModTime()) || fi.Size() != n.binInfo.Size()
}

// rebuilt reports whether a new build that passes its check
// (newBuildCheck: `magnum version`, then `magnum config`) replaced the
// binary this run started on, while [nudge] needs_command is set: the Mac
// then runs no daemon, so no daemon-restart or factory install restarts
// the nudges (restartNudges), and the loop reads no registry a newer build
// could migrate. Each pass looks, as the daemons do (restart_on_new_build);
// a build is checked once, and one that fails its check is logged and left:
// the nudges go on with this one.
func (n *nudgeLoop) rebuilt(ctx context.Context) bool {
	if len(n.cfg.NeedsCommand) == 0 || !n.newBuild() {
		return false
	}
	fi, err := os.Stat(n.bin)
	if err != nil || fi.ModTime().Equal(n.buildChecked) {
		return false
	}
	n.buildChecked = fi.ModTime()
	version, err := newBuildCheck(n.c, n.run)(ctx, n.bin)
	if err != nil {
		n.log.Warn("nudge: a new build is on disk but fails its check; the nudges go on with this one", "binary", n.bin, "err", err)
		return false
	}
	n.log.Info("nudge: "+errNudgeRebuilt.Error(), "binary", n.bin, "version", version)
	return true
}

// nudgeClickEnv is what a notification's click sets before `magnum goto`:
// it runs in LaunchServices' environment, not the agent's, so the agent's
// MAGNUM_HOME and MAGNUM_CONFIG, when set, go on its command line.
func nudgeClickEnv() string {
	var b strings.Builder
	for _, k := range []string{"MAGNUM_HOME", "MAGNUM_CONFIG"} {
		if v := daemonSys.Getenv(k); v != "" {
			b.WriteString(k + "=" + execx.ShellQuote(v) + " ")
		}
	}
	return b.String()
}

// loop runs a pass at once and then at each tick until ctx ends, or until
// a pass asks for a restart on a new build (errNudgeNewBuild,
// errNudgeRebuilt), or the config turned the nudges off (errNudgeOff).
func (n *nudgeLoop) loop(ctx context.Context) error {
	tick, stop := nudgeSys.ticker(nudgeEvery)
	defer stop()
	for {
		if err := n.pass(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick:
		}
	}
}

// pass reads the list, the snooze and the screen's lock, whether a call is
// on and whether another app plays sound (voiceHolds), asks the planner,
// posts and says its line (a line a call holds back, or one shown while
// other audio plays, only posts), and saves the state. A notification that
// did not go out does not count (nudge.Unnote), nor does what it alone told
// of a line shown while other audio plays, and a line the shutdown cut
// short is not saved as said, so the next run says it. A registry a newer
// build migrated ends the loop with errNudgeNewBuild once that build is
// installed in place of this one; until then the pass goes on without the
// review daemon's list, and says so once an hour. The pass first reads
// [nudge] again (reload), then, with needs_command, looks for a new build
// (rebuilt) and ends the loop with errNudgeRebuilt on one. What only you
// can end goes to the phone before the line is said (pushPhone).
func (n *nudgeLoop) pass(ctx context.Context) error {
	now := nudgeSys.now()
	if err := n.reload(); err != nil {
		return err
	}
	if n.rebuilt(ctx) {
		return errNudgeRebuilt
	}
	list, why := n.needs(ctx, now)
	if errors.Is(why, store.ErrSchemaNewer) {
		if n.newBuild() {
			n.log.Error("nudge: "+errNudgeNewBuild.Error(), "binary", n.bin)
			return errNudgeNewBuild
		}
		n.warn(now, "schema", "nudge: magnum's registry is newer than this build: the review daemon's waits are not read until "+
			"the new build is installed", "binary", n.bin)
	}
	p := nudge.Pass{Now: now, Items: list.Items, Snoozed: readNudgeSnooze(n.c.Layout), Locked: n.locked(ctx, now),
		Unread: nudgeUnread(list)}
	p.OnCall, p.Playing = n.voiceHolds(ctx, p, now)
	before := n.rec.State.Clone()
	line, ok := nudge.Plan(n.set, &n.rec.State, p)
	n.trackUnread(list, why, now)
	n.rec.PID, n.rec.At, n.rec.Hold, n.rec.OnCall, n.rec.Playing = os.Getpid(), now, n.set.Hold(p), p.OnCall, p.Playing
	n.pushPhone(ctx, p, before)
	var posted []string
	if ok && ctx.Err() == nil {
		// The log names the items' keys, never the line: it holds PR titles.
		attrs := []any{"why", line.Why, "items", len(line.Keys), "keys", line.Keys, "notes", len(line.Notes)}
		if line.VoiceHold != "" {
			attrs = append(attrs, "held", line.VoiceHold)
		}
		n.log.Info("nudge", attrs...)
		posted = n.deliver(ctx, line, now)
	}
	switch {
	case ok && ctx.Err() != nil:
		nudge.Unsay(&n.rec.State, before, line, posted)
	case ok:
		nudge.Unnote(&n.rec.State, before, line, posted)
	}
	n.save(now)
	return nil
}

// pushPhone sends to the phone what pass p owes it (nudge.PlanPush) through
// [herdr] urgent_push, in fixed words, whatever holds the voice; without a
// program it keeps no schedule, so setting the key sends at the next pass.
// A push that does not go out counts for nothing (before is the state
// before the pass) and is tried again after nudge.PushRetryAfter, or by the
// next run when the shutdown cut it short.
func (n *nudgeLoop) pushPhone(ctx context.Context, p nudge.Pass, before *nudge.State) {
	if n.phone == "" {
		n.rec.State.Pushes = nil
		return
	}
	push, ok := nudge.PlanPush(n.set, &n.rec.State, p)
	if !ok {
		return
	}
	phone := notify.Notifier{Runner: n.run, Enabled: true, UrgentPush: n.phone}
	switch _, err := phone.Push(ctx, push.Title, push.Message); {
	case err == nil:
		n.log.Info("nudge: pushed to the phone", "items", len(push.Keys), "keys", push.Keys)
	case ctx.Err() != nil:
		nudge.Unpush(&n.rec.State, before, time.Time{})
	default:
		nudge.Unpush(&n.rec.State, before, p.Now.Add(nudge.PushRetryAfter))
		if re, ok := errors.AsType[*execx.RunError](err); ok && re.Err != nil {
			err = re.Err // never the command line
		}
		n.warn(p.Now, "phone", "nudge: the phone push failed; it is tried again every "+nudge.PushRetryAfter.String(), "err", execx.Redact(err.Error()))
	}
}

// voiceHolds asks whether a call is on ([nudge] on_call_command) and, only
// when none is, whether another app plays sound ([nudge]
// audio_playing_command), for a pass that would say a line (the planner on
// a copy of the state, with neither): a pass that says nothing spawns no
// process. With the voice off neither holds anything, so nothing is asked.
func (n *nudgeLoop) voiceHolds(ctx context.Context, p nudge.Pass, now time.Time) (onCall, playing bool) {
	if !n.cfg.Voice || len(n.cfg.OnCallCommand) == 0 && len(n.cfg.AudioPlayingCommand) == 0 || ctx.Err() != nil {
		return false, false
	}
	if _, says := nudge.Plan(n.set, n.rec.State.Clone(), p); !says {
		return false, false
	}
	if n.ask(ctx, now, nudgeOnCall, n.cfg.OnCallCommand, "call", "nudge: on_call_command failed, so the pass counts as no call") {
		return true, false
	}
	return false, n.ask(ctx, now, nudgeAudioPlaying, n.cfg.AudioPlayingCommand, "audio",
		"nudge: audio_playing_command failed, so the pass counts as no audio")
}

// ask runs check on argv, one of [nudge]'s checks that hold the voice; no
// while argv is empty or ctx ended. A check that fails is no, logged as msg
// under cause once an hour (one the shutdown cut short is not logged).
func (n *nudgeLoop) ask(ctx context.Context, now time.Time, check func(context.Context, execx.Runner, []string) (bool, error),
	argv []string, cause, msg string) bool {
	if len(argv) == 0 || ctx.Err() != nil {
		return false
	}
	yes, err := check(ctx, n.run, argv)
	if err != nil && ctx.Err() == nil {
		n.warn(now, cause, msg, "err", err)
	}
	return yes
}

// nudgeOnCall runs argv, [nudge] on_call_command: exit 0 is a call on, 1
// none (nudgeCheck).
func nudgeOnCall(ctx context.Context, run execx.Runner, argv []string) (bool, error) {
	return nudgeCheck(ctx, run, argv, "on_call_command", "nudge on call")
}

// nudgeAudioPlaying runs argv, [nudge] audio_playing_command: exit 0 is
// another app's sound playing, 1 none (nudgeCheck).
func nudgeAudioPlaying(ctx context.Context, run execx.Runner, argv []string) (bool, error) {
	return nudgeCheck(ctx, run, argv, "audio_playing_command", "nudge audio playing")
}

// nudgeCheck runs argv, the check of [nudge] key, as label: exit 0 is yes,
// 1 no. Any other exit, a command that does not start or that does not end
// within nudgeCheckTimeout is no too, and the error says how it failed
// (nudgeFailureText), never its command line or its output.
func nudgeCheck(ctx context.Context, run execx.Runner, argv []string, key, label string) (bool, error) {
	if len(argv) == 0 || argv[0] == "" {
		return false, errors.New("[nudge] " + key + " names no program")
	}
	res, err := run.Run(ctx, execx.Cmd{Name: argv[0], Args: argv[1:], Timeout: nudgeCheckTimeout, NoTTY: true, Quiet: true,
		Label: label})
	_, exited := errors.AsType[*execx.ExitError](err)
	switch {
	case err == nil:
		return true, nil
	case exited && res.Code == 1 && ctx.Err() == nil:
		return false, nil
	}
	return false, errors.New(nudgeFailureText(res, err, nudgeCheckTimeout))
}

// reload reads [nudge] and the phone's program (nudgePhone) from the config
// as it is now, so the running agent
// follows an edit without `magnum nudge install`: enabled false ends the
// run (errNudgeOff), before the pass says anything; any other key that
// changed (the voice, the notifier, the quiet hours, the reminders, the
// openers, the names, the sounds) applies from this pass on, and the log
// says so (never the values). A config that does not load keeps the
// settings the run has, which the log says once, until it loads again.
func (n *nudgeLoop) reload() error {
	all, err := nudgeConfigNow(n.c)
	var cfg config.Nudge
	if err == nil {
		cfg = all.Nudge
	}
	switch {
	case err != nil:
		if !n.cfgBroken {
			n.cfgBroken = true
			n.log.Warn("nudge: the config does not load; the nudges go on with the settings they have until it does", "err", err)
		}
		return nil
	case !cfg.Enabled:
		n.log.Info("nudge: " + errNudgeOff.Error())
		return errNudgeOff
	}
	if n.cfgBroken {
		n.cfgBroken = false
		n.log.Info("nudge: the config loads again")
	}
	if phone := nudgePhone(all); phone != n.phone {
		n.phone = phone
		n.log.Info("nudge: [herdr] urgent_push changed; this pass uses it", "phone", phone != "")
	}
	if !reflect.DeepEqual(cfg, n.cfg) {
		n.cfg, n.set = cfg, cfg.Settings()
		n.log.Info("nudge: the [nudge] settings changed; this pass uses them", "voice", cfg.Voice, "notifier", cfg.Notifier != "")
	}
	return nil
}

// nudgeKept is what the log and status say of an unread list's waits, and
// nudgeKeptFor how long they are kept.
var (
	nudgeKeptFor = fmt.Sprintf("%d minutes", int(nudge.KeepUnread.Minutes()))
	nudgeKept    = "nothing new of it is said, and its waits are kept for " + nudgeKeptFor
)

// trackUnread logs a daemon's list that stays unread nudgeUnreadWarn or
// longer (since when: the planner's nudge.State.Unread), once an hour,
// with why (the review daemon's registry did not open); a factory daemon
// that does not run, once; a list whose daemons' own parts were read but
// not the factory screen's home (list.HomeUnread), once an hour in words
// of its own. With needs_command a list it gave without the factory's part
// says the factory daemon does not run where it read it, and a list it did
// not give is logged by its cause alone (nudgeLoop.needs).
func (n *nudgeLoop) trackUnread(list needyou.List, why error, now time.Time) {
	unread := n.rec.State.Unread
	if _, ok := unread[needyou.DaemonFactory]; !ok {
		n.factoryOff = false
	}
	remote := len(n.cfg.NeedsCommand) > 0
	if remote && why != nil {
		return
	}
	for _, d := range slices.Sorted(maps.Keys(unread)) {
		since := unread[d]
		if now.Sub(since) < nudgeUnreadWarn {
			continue
		}
		if d == needyou.DaemonFactory && list.Factory || d == needyou.DaemonReview && list.Review { // home alone
			n.warn(now, "unread home", "nudge: the factory's home is not read in full (the factory's registry or your own PRs): "+
				"its waits are kept for "+nudgeKeptFor, "since", since.Format(time.RFC3339))
			continue
		}
		if d == needyou.DaemonFactory && (remote || !nudgeSys.factoryRuns(n.c)) {
			if !n.factoryOff {
				n.factoryOff = true
				n.log.Info("nudge: the factory daemon does not run: "+nudgeKept+"; this is said once", "since", since.Format(time.RFC3339))
			}
			continue
		}
		attrs := []any{"since", since.Format(time.RFC3339)}
		if d == needyou.DaemonReview && why != nil {
			attrs = append(attrs, "why", execx.Redact(why.Error()))
		}
		n.warn(now, "unread "+d, "nudge: the "+d+" daemon's list is not read: "+nudgeKept, attrs...)
	}
}

// deliver posts line's notifications, then plays its sound and says it,
// unless a call or another app's sound holds the voice (Line.VoiceHold);
// posted are the keys of the notifications that went out.
func (n *nudgeLoop) deliver(ctx context.Context, line nudge.Line, now time.Time) (posted []string) {
	if n.cfg.Notifier != "" {
		for _, note := range line.Notes {
			sent, goOn := n.notify(ctx, note, now)
			if sent {
				posted = append(posted, note.Key)
			}
			if !goOn {
				break
			}
		}
	}
	if !n.cfg.Voice || line.VoiceHold != "" {
		return posted
	}
	if f := n.cfg.Sounds[line.Kind]; f != "" && len(n.cfg.Player) > 0 {
		cmd := execx.Cmd{Name: n.cfg.Player[0], Args: slices.Concat(n.cfg.Player[1:], []string{f}),
			Timeout: nudgeSoundTimeout, NoTTY: true, Quiet: true, Label: "nudge sound"}
		if res, err := n.run.Run(ctx, cmd); err != nil {
			n.warn(now, "sound", "nudge: the player failed; the line is still said", nudgeFailure(res, err, nudgeSoundTimeout)...)
		}
	}
	if err := nudgeSpeak(ctx, n.run, n.cfg.VoiceCommand, line.Text); err != nil {
		n.warn(now, "voice", "nudge: the voice failed; the notifications still go out", "err", err)
	}
	return posted
}

// nudgeSpeak says text through argv, on its stdin; the error says how it
// failed (its exit status, or its timeout), never the text or its output.
func nudgeSpeak(ctx context.Context, run execx.Runner, argv []string, text string) error {
	if len(argv) == 0 || argv[0] == "" {
		return errors.New("[nudge] voice_command names no program")
	}
	res, err := run.Run(ctx, execx.Cmd{Name: argv[0], Args: argv[1:], Stdin: []byte(text + "\n"), Timeout: nudgeVoiceTimeout,
		NoTTY: true, Quiet: true, Label: "nudge voice"})
	if err != nil {
		return errors.New(nudgeFailureText(res, err, nudgeVoiceTimeout))
	}
	return nil
}

// nudgeFailureText says how a command failed: it ran out of time, the
// shutdown cut it short, it exited with a status, it did not start (no
// exit status: a program that is not there), or it failed otherwise. The
// last two name the cause, never the command line (execx.RunError's text):
// a notification's holds a PR's title and words.
func nudgeFailureText(res execx.Result, err error, timeout time.Duration) string {
	_, exited := errors.AsType[*execx.ExitError](err)
	cause := err
	if re, ok := errors.AsType[*execx.RunError](err); ok && re.Err != nil {
		cause = re.Err
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "it did not end within " + timeout.String()
	case errors.Is(err, context.Canceled):
		return "the shutdown cut it short"
	case exited || res.Code > 0:
		return fmt.Sprintf("it exited with status %d", res.Code)
	case res.Code < 0:
		return "it did not start: " + execx.Redact(cause.Error())
	}
	return "it failed: " + execx.Redact(cause.Error())
}

// nudgeFailure is nudgeFailureText as a log attribute.
func nudgeFailure(res execx.Result, err error, timeout time.Duration) []any {
	return []any{"err", nudgeFailureText(res, err, timeout)}
}

// nudgeNotifierDenied reports a post macOS refused: terminal-notifier
// exits 3 and says "Notifications are not allowed for this application".
func nudgeNotifierDenied(res execx.Result) bool {
	return res.Code == 3 || strings.Contains(string(res.Stdout)+string(res.Stderr), "Notifications are not allowed")
}

// notify posts note: sent when it went out, goOn false when macOS
// refuses terminal-notifier (the rest of the line's notes would be refused
// too). The refusal is kept in the record for `magnum nudge status` and
// doctor, and a post that goes out clears it.
func (n *nudgeLoop) notify(ctx context.Context, note nudge.Note, now time.Time) (sent, goOn bool) {
	res, err := n.run.Run(ctx, nudgeNotifyCmd(n.cfg.Notifier, n.env, nudgeClickBin(n.cfg, n.bin), note))
	switch {
	case err == nil:
		n.rec.NotifierDenied = time.Time{}
		return true, true
	case nudgeNotifierDenied(res):
		n.rec.NotifierDenied = now
		n.warn(now, "notifier", "nudge: macOS does not let terminal-notifier post; the voice goes on", "fix", "allow it in "+nudgeAllow)
		return false, false
	}
	n.warn(now, "notifier", "nudge: terminal-notifier failed; the voice goes on", nudgeFailure(res, err, nudgeNotifyTimeout)...)
	return false, true
}

// nudgeNotifyArg is a value terminal-notifier takes as text: one that
// opens with a character it would read as a property list or a flag gets a
// zero-width space in front.
func nudgeNotifyArg(s string) string {
	if s != "" && strings.ContainsRune(`([{<"'-\`, rune(s[0])) {
		return "\u200b" + s
	}
	return s
}

// nudgeNotifyCmd posts note through terminal-notifier: its title and
// message, grouped by its item's key (a newer note of the same wait
// replaces the older), a click that runs the item's goto command as
// `magnum needs --json` gives it (gotoArgv: `<bin> goto <key>`), after env
// (nudgeClickEnv's), shell-quoted since -execute runs a shell (none when
// bin is "": nudgeClickBin), and the default sound on the item's first
// note.
func nudgeNotifyCmd(notifier, env, bin string, note nudge.Note) execx.Cmd {
	args := []string{"-title", nudgeNotifyArg(note.Title), "-message", nudgeNotifyArg(note.Message), "-group", note.Key}
	if bin != "" {
		click := gotoArgv(bin, note.Key)
		args = append(args, "-execute", env+execx.Cmd{Name: click[0], Args: click[1:]}.String())
	}
	if note.Sound {
		args = append(args, "-sound", "default")
	}
	return execx.Cmd{Name: notifier, Args: args, Timeout: nudgeNotifyTimeout, NoTTY: true, Quiet: true, Label: "nudge notification"}
}

// locked reads whether the screen is locked; a read that fails, or whose
// sessions do not read, is logged once an hour and counts as unlocked.
func (n *nudgeLoop) locked(ctx context.Context, now time.Time) bool {
	res, err := n.run.Run(ctx, execx.Cmd{Name: nudgeIoreg, Args: []string{"-n", "Root", "-d1"}, Timeout: 10 * time.Second,
		NoTTY: true, Quiet: true, Label: "ioreg console"})
	if err != nil {
		n.warn(now, "lock", "nudge: ioreg does not say whether the screen is locked; taken as unlocked", nudgeFailure(res, err, 10*time.Second)...)
		return false
	}
	locked, known := nudgeScreenLocked(res.Stdout, daemonSys.UID())
	if !known {
		n.warn(now, "lock layout", "nudge: ioreg does not say whose session is on the console (no session of IOConsoleUsers reads); "+
			"taken as unlocked")
	}
	return locked
}

// save writes the record; a write that fails is logged once an hour.
func (n *nudgeLoop) save(now time.Time) {
	if err := writeNudgeRecord(n.c.Layout, n.rec); err != nil {
		n.warn(now, "state", "nudge: the state is not saved; a restart may say things again", "err", err)
	}
}

// warn logs msg once per cause in nudgeWarnEvery.
func (n *nudgeLoop) warn(now time.Time, cause, msg string, attrs ...any) {
	if last, ok := n.warned[cause]; ok && now.Sub(last) < nudgeWarnEvery {
		return
	}
	n.warned[cause] = now
	n.log.Warn(msg, attrs...)
}
