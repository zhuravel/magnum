package cli

// The `magnum nudge` commands: run (the loop, nudge_run.go), snooze, test,
// status, install and uninstall (its own LaunchAgent, nudgeLabel).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/nudge"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/tui"
)

const (
	nudgeSnoozeUsage    = "nudge snooze <duration>|off"
	nudgeTestUsage      = "nudge test [text]"
	nudgeInstallUsage   = "nudge install [--dry-run]"
	nudgeUninstallUsage = "nudge uninstall [--dry-run]"
	// nudgeTestText is what `magnum nudge test` says with no text.
	nudgeTestText = "Heads up. This is how magnum's nudges sound."
	// nudgeMaxSnooze is the longest snooze `magnum nudge snooze` takes.
	nudgeMaxSnooze = 7 * 24 * time.Hour
)

// nudgeTurnOn says how to turn the nudges on.
func nudgeTurnOn(c *Context) string {
	where := "your config"
	if c.Layout.UserConfig != "" {
		where = c.Layout.UserConfig
	}
	return "set enabled = true under [nudge] in " + where + " (and notifier = the path of terminal-notifier for notifications)"
}

func newNudgeCmd(c *Context) *cobra.Command {
	cmd := newCommand(groupDaemon, "nudge", "say aloud and post a notification when something waits on you, and remind you",
		"Tell you when something new waits on you (what `magnum needs` lists) and remind you until you act: aloud through "+
			"[nudge] voice_command (say by default; magnum writes the line to its stdin), and in a Mac notification through "+
			"terminal-notifier ([nudge] notifier), whose click runs the item's goto as `magnum needs --json` gives it (`magnum "+
			"goto <key>`), which shows where you act on it. A new item, or a PR's item a new wait joined (a PR's waits are one "+
			"item), is said at once (\"Heads up. talkable twelve three sixty-three Upgrade Alpine: your call.\"), then again at each of "+
			"remind_after (15m, 30m, 1h after it was first heard) and every remind_every (1h); several due at once are one line "+
			"(\"Three things wait on you. The oldest, …, for 2 hours.\") and one notification per due item, at most 5. Nothing is "+
			"said or posted in the quiet hours, on a quiet day, while snoozed or while the screen is locked. While [nudge] "+
			"on_call_command finds a call (it exits 0), nothing plays aloud (no voice, no sound, no chime) and the "+
			"notifications still go out, as they would without the call. While [nudge] audio_playing_command finds "+
			"another app's sound (it exits 0; asked only when no call is on), a line is shown as its notifications "+
			"alone, with no chime, and is never said later: the reminders go on at their steps. The end of such a "+
			"hold of remind_after's first step (15m) or longer says one summary line: how many wait and the oldest; it stands "+
			"for the reminder of each wait said before, and a wait that came in the hold gets its notification with it and "+
			"is said next, as new. A shorter "+
			"hold ends with an ordinary pass, which says what it held back. A call's end does the same, and posts no "+
			"notification the call posted already. With [nudge] needs_command set (an ssh to the server where the daemons "+
			"run, which runs `magnum needs --json` there), the list comes from its output instead of this machine's "+
			"registries, a snooze set there holds the nudges here too, and a click on a notification runs nothing. With "+
			"[herdr] urgent_push set, what only you can end (the "+
			"first lines of `magnum needs`: a pause that waits for your login, a PR in needs_attention) also goes to the "+
			"phone, in fixed words: at once, in the quiet hours too, then a pause at the reminders' steps until it ends (at most "+
			"8 messages in 24 hours for one cause), and the PRs in needs_attention after an hour, then once a day, all in one message. A locked screen, a call and audio do not hold it; the quiet "+
			"hours and a snooze hold its repeats. A daemon that stopped or stands still gets a message of its own, unless you "+
			"stopped it or its drained restart is under way. The program must exit 0 only when its server took the message; "+
			"three tries that fail say `Magnum cannot send alerts to your phone` in `magnum needs` and `magnum status`. The nudges run on the Mac. Off by default ([nudge] "+
			"enabled). With no subcommand it prints the status.",
		func(pos []string) int { return runNudgeStatus(c, pos) })
	run := newCommand("", "run", "the nudges' loop, in the foreground (the LaunchAgent runs it)",
		"Every 30 seconds: read [nudge] in the config and what waits on you (this machine's registries, or the output of "+
			"[nudge] needs_command when set: about 15s and 4 MiB at most; one that fails, runs out of time or prints what "+
			"`magnum needs --json` does not leaves what waits on you unknown, never empty: nothing new is said, the waits "+
			"heard are kept for 15 minutes, and each cause is logged once until it answers again), ask the planner what to "+
			"say, post its "+
			"notifications and say it. An edit of [nudge] applies from the next pass, with no `magnum nudge install`; enabled = "+
			"false ends the run, and a config that does not load keeps the settings it has (logged once). A voice, "+
			"a player or a notifier that fails or hangs (60s for the voice) is logged once an hour and never stops the loop; "+
			"while macOS refuses terminal-notifier (it exits 3) the voice goes on. What it said is kept in nudge.json in the "+
			"state directory, so a restart does not say it all again; the first pass after a start says what is new since "+
			"the last run, as any pass does. While the screen is locked (ioreg's IOConsoleLocked or CGSSessionScreenIsLocked) "+
			"nothing is said, and the first pass after the unlock says one summary when the lock lasted remind_after's first "+
			"step (15m) or longer, else what it held back. On a pass that would say a line, it runs [nudge] on_call_command "+
			"(when set, and while the voice is on; about 5s, 10s at most): exit 0 is a call, during which the pass posts its "+
			"notifications with no chime and plays nothing aloud; any "+
			"other answer is no call, and a failure is logged once an hour. With no call, it then runs [nudge] "+
			"audio_playing_command the same way (when set): exit 0 is another app's sound, and the pass shows its line as "+
			"its notifications alone, with no chime, and counts as said each wait whose notification went out. It exits at once while [nudge] enabled is false. While another "+
			"`magnum nudge run` runs (one by hand, or the LaunchAgent's), it says so once and waits, then takes over when that "+
			"one ends.",
		func(pos []string) int { return runNudgeRun(c, pos) })
	snooze := newCommand("", strings.TrimPrefix(nudgeSnoozeUsage, "nudge "), "say and post nothing for a while",
		"Snooze the nudges, the voice and the notifications, for a duration (\"1h\", \"30m\", at most 7d) from now; `off` "+
			"ends the snooze. The end of a snooze of remind_after's first step (15m) or longer says one summary line of what "+
			"still waits, and a wait that came in it gets its notification with it and is said next, as new; a shorter "+
			"one's end says what it held back. Z on "+
			"the PR board and on the factory screen snoozes for 1h; the waits line at the top of both says \"nudges snoozed "+
			"till 14:30\". On the machine of the daemons it also holds the nudges of a Mac that reads them through [nudge] "+
			"needs_command, from its next pass on, and `off` there ends that; while the command gives no list, the last "+
			"snooze it gave stands till its own end. The Mac's nudges hold for the later of that snooze and their own, and "+
			"a snooze there that is no time, or ends later than 7d from now, does not count.",
		func(pos []string) int { return runNudgeSnooze(c, pos) })
	test := newCommand("", strings.TrimPrefix(nudgeTestUsage, "nudge "), "say one line now and post one notification, to try them",
		"Say text (or a line of its own) now through [nudge] voice_command, and post it as a notification through [nudge] "+
			"notifier, to try a voice or to let macOS ask whether terminal-notifier may post. With [herdr] urgent_push and notify set it "+
			"also sends a marked message to the phone, with the voice off and no notifier too (a server without the Mac's "+
			"`say` passes over that default voice), and one that its server "+
			"takes ends a failure of the phone channel that this machine's registry holds (with [nudge] needs_command set "+
			"nothing is recorded: run it on the machine of the daemons). It runs while [nudge] enabled is "+
			"false too, and ignores the quiet hours, the snooze and a call (it does not run on_call_command).",
		func(pos []string) int { return runNudgeTest(c, pos) })
	status := newCommand("", "status", "whether the nudges are on, snoozed or quiet, and what they would say next",
		"Print whether [nudge] is on, its voice and notifier, its LaunchAgent, its last pass, whether it is snoozed (till "+
			"when, and whether on this machine or on the one [nudge] needs_command reads) or quiet now, whether a call is "+
			"on now (it runs [nudge] on_call_command, when set: the voice waits during "+
			"one), whether another app plays sound now (it runs [nudge] audio_playing_command, when set and no call is on: "+
			"a line is shown as its notifications alone meanwhile), whether macOS refused terminal-notifier (and where to "+
			"allow it: "+nudgeAllow+"), and what it "+
			"would say next: the line of a pass now, or when the next reminder falls (with [nudge] needs_command, which it "+
			"runs, that what waits on you is unknown while it gives no list).",
		func(pos []string) int { return runNudgeStatus(c, pos) })
	var dry bool
	install := newCommand("", strings.TrimPrefix(nudgeInstallUsage, "nudge "), "write and load the nudges' launchd agent",
		"Write the LaunchAgent ~/Library/LaunchAgents/"+nudgeLabel+".plist, which runs `magnum nudge run` in your GUI session "+
			"(its output in logs/nudge.log; launchd restarts it after a crash), and load it, which restarts one that runs. It is "+
			"refused while [nudge] enabled is false, and off macOS: the nudges run on the Mac, where [nudge] needs_command "+
			"reads what waits on you from a server. The binary launchd will run checks the configuration first. --dry-run "+
			"prints the plist and the launchctl calls.",
		func(pos []string) int { return runNudgeInstall(c, dry, pos) })
	install.Flags().BoolVar(&dry, "dry-run", false, "print what would be written and run; change nothing")
	var udry bool
	uninstall := newCommand("", strings.TrimPrefix(nudgeUninstallUsage, "nudge "), "unload and delete the nudges' launchd agent",
		"Unload and delete the nudges' LaunchAgent, which stops `magnum nudge run`; nudge.json and the snooze are kept.",
		func(pos []string) int { return runNudgeUninstall(c, udry, pos) })
	uninstall.Flags().BoolVar(&udry, "dry-run", false, "print what would be removed; change nothing")
	cmd.AddCommand(run, snooze, test, status, install, uninstall)
	return cmd
}

func runNudgeRun(c *Context, pos []string) int {
	if !daemonGroupNoArgs(c, "nudge run", "nudge run", pos) {
		return 2
	}
	// The build this run compares with (nudgeLoop.newBuild) is the one on
	// disk now, before the config loads: a rebuild in between still ends it.
	started, _ := os.Stat(c.Layout.Binary())
	if !loadDaemonGroupConfig(c, "nudge run") {
		return 1
	}
	if !c.Config.Nudge.Enabled {
		fmt.Fprintf(c.Stderr, "magnum nudge run: [nudge] enabled is false: nothing to do\nfix: %s\n", nudgeTurnOn(c))
		return 0 // a clean exit, which launchd does not restart
	}
	if err := c.Layout.EnsureDirs(); err != nil {
		return cmdFail(c, "nudge run", err)
	}
	ctx, stop := daemonSys.signals()
	defer stop()
	unlock, err := nudgeWaitLock(ctx, c.Layout.NudgeState()+".lock", c.Stderr)
	switch {
	case err != nil:
		return cmdFail(c, "nudge run", err)
	case unlock == nil:
		return 0 // the shutdown ended the wait
	}
	defer unlock()
	// The daemons' environment: a locale, and with [daemon] shell_path the
	// login shell's PATH, which a voice script installed with mise needs,
	// read again in the background while the start's read timed out.
	locale, shell := daemonEnv(ctx, c.Config)
	log := slog.New(slog.NewTextHandler(c.Stderr, nil))
	locale.log(log)
	rctx, cancel := context.WithCancel(ctx)
	retried := nudgeShellPATH(rctx, shell, log)
	defer func() { cancel(); <-retried }()
	log.Info("nudge: started", "voice", c.Config.Nudge.Voice, "notifier", c.Config.Nudge.Notifier != "")
	n := newNudgeLoop(c, log)
	n.binInfo = started
	switch err := n.loop(ctx); {
	case errors.Is(err, errNudgeOff):
		return 0 // a clean exit, which launchd does not restart
	case err != nil:
		return 1
	}
	return 0
}

// nudgeWaitLock takes the lock of `magnum nudge run` at path. While another
// run holds it (one by hand when the LaunchAgent's starts, or the agent's
// when one starts by hand), it says so once on w and tries again at each
// tick, until it takes the lock or ctx ends (unlock nil, no error): the run
// that waits takes over when the other ends. An exit would leave the agent
// down, since launchd does not start again a run that exits 0.
func nudgeWaitLock(ctx context.Context, path string, w io.Writer) (unlock func(), err error) {
	unlock, held, err := engine.AcquireLock(path)
	if err != nil || !held {
		return unlock, err
	}
	fmt.Fprintln(w, "magnum nudge run: another `magnum nudge run` runs; this one waits for it to end, then takes over (ctrl-c ends it)")
	tick, stop := nudgeSys.ticker(nudgeEvery)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return nil, nil
		case <-tick:
		}
		if unlock, held, err = engine.AcquireLock(path); err != nil || !held {
			if err == nil {
				fmt.Fprintln(w, "magnum nudge run: the other run ended; this one takes over")
			}
			return unlock, err
		}
	}
}

// nudgeShellPATH logs what the start's read of the login shell's PATH
// ([daemon] shell_path) did, and while that read answered nothing in time
// reads it again in the background, as the daemons do (shellPATHWatch.run),
// until a read gives the PATH or ctx ends: a voice script that only the
// shell's exports find is found then. The read that gives the PATH is
// logged, never its directories. done is closed when the reads end, at
// once without a read to make again (or with the key off: no watch).
func nudgeShellPATH(ctx context.Context, shell *shellPATHWatch, log *slog.Logger) (done <-chan struct{}) {
	ch := make(chan struct{})
	s := shell.state()
	switch {
	case s == nil:
	case s.Failed != "":
		log.Warn("nudge: " + s.Message())
	default:
		log.Info("nudge: " + s.Message())
	}
	if s == nil || !s.Retrying() {
		close(ch)
		return ch
	}
	go func() {
		defer close(ch)
		shell.run(ctx, func(_ context.Context, s engine.ShellPATH) {
			if s.Failed == "" {
				log.Info("nudge: " + s.Message())
			}
		})
	}()
	return ch
}

func runNudgeSnooze(c *Context, pos []string) int {
	if len(pos) != 1 {
		return inspUsage(c, "nudge snooze", "want one duration, or off", strings.TrimPrefix(nudgeSnoozeUsage, "nudge snooze "))
	}
	if strings.EqualFold(pos[0], "off") {
		if err := writeNudgeSnooze(c.Layout, time.Time{}); err != nil {
			return cmdFail(c, "nudge snooze", err)
		}
		fmt.Fprintln(c.Stdout, "nudges: the snooze is off; the next pass says one summary of what waits if the snooze lasted "+
			"remind_after's first step (15m) or longer, else what it held back")
		// The nudges here hold for the snooze on needs_command's machine
		// too, which only that machine ends.
		now := nudgeSys.now()
		if rec, _, err := readNudgeRecord(c.Layout); err == nil && rec.SnoozedThere.After(now) {
			fmt.Fprintf(c.Stdout, "nudges: the server's snooze goes on till %s, as the last list of needs_command said; `magnum nudge snooze "+
				"off` there ends it\n", nudgeClock(rec.SnoozedThere, now))
		}
		return 0
	}
	d, err := config.ParseDuration(pos[0])
	if err != nil || d <= 0 || d > nudgeMaxSnooze {
		return inspUsage(c, "nudge snooze", fmt.Sprintf("%q is not a duration from 1s to 7d (\"1h\", \"30m\")", pos[0]),
			strings.TrimPrefix(nudgeSnoozeUsage, "nudge snooze "))
	}
	until, err := snoozeNudges(c.Layout, nudgeSys.now(), d)
	if err != nil {
		return cmdFail(c, "nudge snooze", err)
	}
	fmt.Fprintf(c.Stdout, "nudges snoozed till %s; `magnum nudge snooze off` ends it\n", nudgeClock(until, nudgeSys.now()))
	return 0
}

// nudgeClock is t as a person reads it beside now: "14:30" today, "Fri
// 14:30" on another day.
func nudgeClock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}

func runNudgeTest(c *Context, pos []string) int {
	if !loadDaemonGroupConfig(c, "nudge test") {
		return 1
	}
	n := c.Config.Nudge
	text := strings.Join(pos, " ")
	if strings.TrimSpace(text) == "" {
		text = nudgeTestText
	}
	phone := nudgePhone(c.Config)
	if !n.Voice && n.Notifier == "" && phone == "" {
		fmt.Fprintln(c.Stderr, "magnum nudge test: [nudge] voice is false, no notifier is set and no phone channel is on: nothing to try\n"+
			"fix: set voice = true, or notifier = the path of terminal-notifier, under [nudge]; or urgent_push, with notify = true, under [herdr]")
		return 1
	}
	ctx, stop := signalContext()
	defer stop()
	run, failed := nudgeSys.runner(), false
	if n.Notifier != "" {
		res, err := run.Run(ctx, nudgeNotifyCmd(n.Notifier, nudgeClickEnv(), nudgeClickBin(n, c.Layout.Binary()),
			nudge.Note{Key: "magnum-nudge-test", Title: "magnum nudge", Message: text, Sound: true}))
		switch {
		case err == nil:
			fmt.Fprintf(c.Stdout, "posted a notification through %s\n", n.Notifier)
		case nudgeNotifierDenied(res):
			fmt.Fprintf(c.Stderr, "magnum nudge test: macOS does not let terminal-notifier post\nfix: allow it in %s\n", nudgeAllow)
			failed = true
		default:
			fmt.Fprintf(c.Stderr, "magnum nudge test: %s: %s\n", n.Notifier, nudgeFailureText(res, err, nudgeNotifyTimeout))
			failed = true
		}
	}
	if n.Voice {
		err := nudgeSpeak(ctx, run, n.VoiceCommand, text)
		_, notHere := errors.AsType[nudgeNotHere](err)
		switch {
		case err == nil:
			fmt.Fprintf(c.Stdout, "said it through %s\n", strings.Join(n.VoiceCommand, " "))
		case notHere && execx.HostOS() != "darwin" && slices.Equal(n.VoiceCommand, []string{"say"}) && (phone != "" || n.Notifier != ""):
			// The default voice is the Mac's own, which a server does not have.
			fmt.Fprintln(c.Stdout, "no voice here: only a Mac has say")
		default:
			fmt.Fprintf(c.Stderr, "magnum nudge test: the voice (%s): %v\n", strings.Join(n.VoiceCommand, " "), err)
			failed = true
		}
	}
	if phone != "" {
		if nudgeTestPhone(ctx, c, phone) {
			fmt.Fprintln(c.Stdout, "sent a marked message to the phone, and its server took it")
		} else {
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

func runNudgeStatus(c *Context, pos []string) int {
	if !daemonGroupNoArgs(c, "nudge status", "nudge status", pos) {
		return 2
	}
	if !loadDaemonGroupConfig(c, "nudge status") {
		return 1
	}
	ctx, stop := signalContext()
	defer stop()
	w, n, now := c.Stdout, c.Config.Nudge, nudgeSys.now()
	if !n.Enabled {
		fmt.Fprintf(w, "nudges: off ([nudge] enabled is false); %s\n", nudgeTurnOn(c))
	} else {
		fmt.Fprintf(w, "nudges: on; %s\n", nudgeChannels(c.Config))
	}
	fmt.Fprintf(w, "launchd: %s\n", nudgeLaunchdState(ctx))
	rec, ok, err := readNudgeRecord(c.Layout)
	switch {
	case err != nil:
		fmt.Fprintf(w, "last pass: unknown (%v)\n", err)
	case !ok:
		fmt.Fprintln(w, "last pass: none yet")
	default:
		hold := ""
		switch {
		case rec.Hold != "":
			hold = " (" + rec.Hold + ": nothing said)"
		case rec.OnCall:
			hold = " (" + nudge.HoldOnCall + ": nothing said aloud)"
		case rec.Playing:
			hold = " (" + nudge.HoldPlaying + ": nothing said aloud)"
		}
		fmt.Fprintf(w, "last pass: %s by pid %d%s\n", nudgeClock(rec.At, now), rec.PID, hold)
	}
	for _, d := range slices.Sorted(maps.Keys(rec.State.Unread)) {
		since := rec.State.Unread[d]
		kept := "its waits are forgotten (unread " + fmt.Sprint(int(nudge.KeepUnread.Minutes())) + " minutes or longer)"
		if until := since.Add(nudge.KeepUnread); until.After(now) {
			kept = "its waits are kept till " + nudgeClock(until, now)
		}
		fmt.Fprintf(w, "%s list unread since %s: nothing new of it is said, and %s\n", d, nudgeClock(since, now), kept)
	}
	if !rec.NotifierDenied.IsZero() {
		fmt.Fprintf(w, "notifications: macOS refused terminal-notifier at %s; allow it in %s\n", nudgeClock(rec.NotifierDenied, now), nudgeAllow)
	}
	set := n.Settings()
	read, why := nudgeNeedsNow(ctx, c, n, nudgeSys.runner(), now)
	own, there := readNudgeSnooze(c.Layout), nudgeSnoozedThere(n, read, why, rec.SnoozedThere, now)
	fmt.Fprint(w, nudgeSnoozeSaid(own, there, read, why, now))
	quiet := "no"
	switch {
	case set.Quiet.Days[now.Weekday()]:
		quiet = "yes (" + now.Weekday().String() + " is a quiet day)"
	case set.Quiet.In(now):
		quiet = "yes (quiet hours " + n.QuietHours + ")"
	}
	fmt.Fprintf(w, "quiet now: %s\n", quiet)
	onCall, playing := false, false
	if len(n.OnCallCommand) > 0 {
		var said string
		onCall, said = nudgeCallNow(ctx, n)
		fmt.Fprintf(w, "on a call now: %s\n", said)
	}
	if len(n.AudioPlayingCommand) > 0 {
		var said string
		playing, said = nudgeAudioNow(ctx, n, onCall)
		fmt.Fprintf(w, "audio playing now: %s\n", said)
	}
	snoozed := own
	if there.After(own) {
		snoozed = there
	}
	fmt.Fprintf(w, "next: %s\n", nudgeNext(set, rec, nudge.Pass{Now: now, Items: read.Items, Snoozed: snoozed, OnCall: onCall,
		Playing: playing, Unread: nudgeUnread(read.List)}, why))
	return 0
}

// nudgeSnoozeSaid is what `magnum nudge status` says of the snoozes at now,
// one line each: this machine's own till own, and the one on needs_command's
// machine till there (nudgeSnoozedThere of read and why), each with where to
// end it, since the nudges hold until both are over; else that there is
// none, and that needs_command's list gave one that does not count.
func nudgeSnoozeSaid(own, there time.Time, read nudgeNeeds, why error, now time.Time) string {
	said := ""
	if own.After(now) {
		said += fmt.Sprintf("snoozed till %s (`magnum nudge snooze off` ends it)\n", nudgeClock(own, now))
	}
	if there.After(now) {
		last := ""
		if why != nil {
			last = ", as its last list said"
		}
		said += fmt.Sprintf("snoozed till %s on the machine that needs_command reads (`magnum nudge snooze off` there ends it)%s\n",
			nudgeClock(there, now), last)
	}
	switch {
	case said != "":
		return said
	case read.oddSnooze:
		return "snoozed: no (the snooze that needs_command's list gives " + nudgeOddSnooze + ")\n"
	}
	return "snoozed: no\n"
}

// nudgeCallNow asks [nudge] on_call_command whether a call is on now, for
// `magnum nudge status`, and says so: the voice waits during one, while the
// notifications still go out. With the voice off it asks nothing: a call
// holds the voice alone.
func nudgeCallNow(ctx context.Context, n config.Nudge) (onCall bool, said string) {
	if !n.Voice {
		return false, "not asked (the voice is off, and a call holds the voice alone)"
	}
	on, err := nudgeOnCall(ctx, nudgeSys.runner(), n.OnCallCommand)
	switch {
	case err != nil:
		return false, "no: on_call_command failed (" + err.Error() + "), which counts as no call"
	case on:
		return true, "yes: the voice waits till it ends; the notifications still go out"
	}
	return false, "no (the voice waits while on_call_command finds a call)"
}

// nudgeAudioNow asks [nudge] audio_playing_command whether another app
// plays sound now, for `magnum nudge status`, and says so: a line is then
// shown as its notifications alone. As a pass does, it asks nothing with
// the voice off, nor while a call is on (onCall), which holds the voice
// already.
func nudgeAudioNow(ctx context.Context, n config.Nudge, onCall bool) (playing bool, said string) {
	switch {
	case !n.Voice:
		return false, "not asked (the voice is off, and other audio holds the voice alone)"
	case onCall:
		return false, "not asked (a call is on, which holds the voice already)"
	}
	playing, err := nudgeAudioPlaying(ctx, nudgeSys.runner(), n.AudioPlayingCommand)
	switch {
	case err != nil:
		return false, "no: audio_playing_command failed (" + err.Error() + "), which counts as no audio"
	case playing:
		return true, "yes: a line is shown as its notifications alone, with no sound, and is not said later"
	}
	return false, "no (a line is shown as its notifications alone while audio_playing_command finds other audio)"
}

// nudgeChannels says how the nudges tell you: the voice's argv, what holds
// it, and the notifier; whether what only you can end goes to the phone;
// and needs_command's argv when the list comes from it.
func nudgeChannels(cfg *config.Config) string {
	n := cfg.Nudge
	voice := "voice off"
	if n.Voice {
		voice = "voice: " + strings.Join(n.VoiceCommand, " ")
		if len(n.OnCallCommand) > 0 {
			voice += ", held while on_call_command finds a call"
		}
		if len(n.AudioPlayingCommand) > 0 {
			voice += ", a notification alone while audio_playing_command finds other audio"
		}
	}
	notes := "notifications off (no notifier)"
	if n.Notifier != "" {
		notes = "notifications: " + n.Notifier
	}
	if nudgePhone(cfg) != "" {
		notes += "; what only you can end also goes to the phone ([herdr] urgent_push)"
	}
	if len(n.NeedsCommand) > 0 {
		notes += "; the list from needs_command (" + strings.Join(n.NeedsCommand, " ") + ")"
	}
	return voice + "; " + notes
}

// restartNudges restarts the nudges' LaunchAgent when [nudge] is on and it
// is installed, so that it runs the build cmd (daemon-restart, factory
// install) just installed: a landing's new build may have migrated magnum's
// registry, which the old one cannot read. It unloads and loads the job
// (reloadNudges), since launchd can fail every spawn of a rebuilt binary
// after a kickstart (last exit code 78), and says "restarted" only of a job
// that runs by then. It never fails cmd: a failure is a warning with the
// fix, and one event of magnum's registry. Off macOS there are no nudges to
// restart (nudgeMacOnly).
func restartNudges(ctx context.Context, c *Context, run execx.Runner, uid int, cmd string) {
	if !execx.OnMac() {
		return
	}
	if cfg := loadedConfig(c); cfg == nil || !cfg.Nudge.Enabled {
		return
	}
	st, err := launchd.Status(ctx, run, uid, nudgeLabel)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum %s: warning: the nudges' agent: %v\n", cmd, err)
		return
	}
	var path string
	if home, err := daemonSys.UserHome(); err == nil {
		path = launchd.AgentPath(home, nudgeLabel)
	}
	if !st.Loaded() && !fsx.Exists(path) {
		return // never installed, or uninstalled
	}
	failed := reloadNudges(ctx, run, uid, path)
	after, err := waitLaunchdStarted(ctx, run, uid, nudgeLabel, st.PID)
	up, unsure := err == nil, false
	if ctx.Err() != nil { // the wait was cut: one last look
		ctx = context.WithoutCancel(ctx)
		after, err = launchd.Status(ctx, run, uid, nudgeLabel)
		up = err == nil && after.PID > 0 && after.PID != st.PID
		unsure = !up && (err != nil || after.Loaded()) // launchd may start it yet
	}
	switch {
	case up:
		fmt.Fprintf(c.Stdout, "restarted %s on this build (%s)\n", nudgeLabel, describeLaunchdState(after))
		return
	case unsure:
		fmt.Fprintf(c.Stderr, "magnum %s: warning: the restart of the nudges was cut short\nfix: `magnum nudge status` says whether they run\n", cmd)
		return
	}
	why := fmt.Sprintf("the nudges do not run on this build: %s is %s", nudgeLabel, describeLaunchdState(after))
	if failed != nil {
		why += "; " + execx.Redact(failed.Error())
	}
	daemonSys.restartEvent(ctx, c, "warn", "nudge.restart_failed", why)
	fmt.Fprintf(c.Stderr, "magnum %s: warning: %s\nfix: run `magnum nudge install`\n", cmd, why)
}

// reloadNudges unloads the nudges' job and loads it again from its plist at
// path. A load that fails after the unload leaves no job, which nothing
// would start again, so it is tried once more, also after a cancel (ctrl+c)
// during the first: a load bounds itself. A plist that cannot be used
// stops the reload before the unload: the job is then kickstarted.
func reloadNudges(ctx context.Context, run execx.Runner, uid int, path string) error {
	err := launchd.Reload(ctx, run, uid, nudgeLabel, path, nil)
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, launchd.ErrNotReloaded):
		return launchd.Reload(context.WithoutCancel(ctx), run, uid, nudgeLabel, path, nil)
	}
	if kerr := launchd.Kickstart(ctx, run, uid, nudgeLabel); kerr != nil {
		return fmt.Errorf("%w; %w", err, kerr)
	}
	return err
}

// nudgeLaunchdState says whether the nudges' LaunchAgent is loaded and
// runs; off macOS there is none (nudgeMacOnly).
func nudgeLaunchdState(ctx context.Context) string {
	if !execx.OnMac() {
		return "none: " + nudgeMacOnly
	}
	st, err := launchd.Status(ctx, daemonSys.runner(false, io.Discard), daemonSys.UID(), nudgeLabel)
	switch {
	case err != nil:
		return fmt.Sprintf("unknown (%v)", err)
	case !st.Loaded():
		return nudgeLabel + " not loaded (`magnum nudge install` loads it)"
	}
	return nudgeLabel + " " + describeLaunchdState(st)
}

// nudgeNext is what p, a pass now, would say, from the saved state, the
// snooze, the quiet hours, whether a call is on and whether another app
// plays sound (p.OnCall, p.Playing: its notifications alone); when it says
// nothing, why, or when the next reminder falls; and that what waits on you
// is unknown while needs_command gives no list (why).
func nudgeNext(set nudge.Settings, rec nudgeRecord, p nudge.Pass, why error) string {
	if _, unknown := errors.AsType[*nudgeNeedsError](why); unknown {
		return "unknown: " + why.Error() + "; nothing new is said while it gives none, and the waits heard are kept for " + nudgeKeptFor
	}
	st := rec.State.Clone()
	if hold := set.Hold(p); hold != "" {
		step := cmp.Or(strings.TrimPrefix(nudge.Age(set.FirstStep()), "for "), set.FirstStep().String())
		return fmt.Sprintf("nothing while %s; its end says one summary of the %d that wait if it lasted %s or more, "+
			"else what it held back", hold, len(p.Items), step)
	}
	line, said := nudge.Plan(set, st, p)
	switch {
	case said && line.VoiceHold != "":
		return fmt.Sprintf("nothing aloud while %s; %d notification(s)", line.VoiceHold, len(line.Notes))
	case said:
		return fmt.Sprintf("%q (%d notification(s))", line.Text, len(line.Notes))
	case p.OnCall:
		p.OnCall = false
		if _, held := nudge.Plan(set, rec.State.Clone(), p); held {
			return "nothing aloud while " + nudge.HoldOnCall + ", which holds a line back; no notification now"
		}
	}
	if len(p.Items) == 0 {
		return "nothing: nothing waits on you"
	}
	if key, at, due := set.NextDue(st); due {
		return fmt.Sprintf("nothing now; the next reminder at %s (%s)", nudgeClock(at, p.Now), key)
	}
	return "nothing now"
}

func runNudgeInstall(c *Context, dry bool, pos []string) int {
	if !daemonGroupNoArgs(c, "nudge install", nudgeInstallUsage, pos) {
		return 2
	}
	if !execx.OnMac() {
		fmt.Fprintln(c.Stderr, "magnum nudge install: "+nudgeMacOnly)
		return 1
	}
	if !loadDaemonGroupConfig(c, "nudge install") {
		return 1
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(c.Stderr, "magnum nudge install: "+format+"\n", a...)
		return 1
	}
	if !c.Config.Nudge.Enabled {
		return fail("[nudge] enabled is false, so `magnum nudge run` would exit at once\nfix: %s, then re-run magnum nudge install", nudgeTurnOn(c))
	}
	ctx, stop := daemonSys.signals()
	defer stop()
	out := c.Stdout
	run := daemonSys.runner(dry, out)
	if !dry {
		if err := c.Layout.EnsureDirs(); err != nil {
			return fail("create %s: %v\nfix: make it writable, then re-run magnum nudge install", c.Layout.State(), err)
		}
	}
	userHome, err := daemonSys.UserHome()
	if err != nil {
		return fail("find your home directory: %v\nfix: set HOME, then re-run magnum nudge install", err)
	}
	plist := launchd.Plist(magnumPlistOptions(nudgeLabel, c.Layout, userHome, nil, "", daemonConfigOverride(c)))
	path := launchd.AgentPath(userHome, nudgeLabel)
	uid := daemonSys.UID()
	if !verifyBuild(ctx, c, run, "nudge install") {
		return 1
	}
	if dry {
		fmt.Fprintf(out, "dry-run: would write %s:\n\n%s\n", path, plist)
		fmt.Fprintf(out, "dry-run: would run launchctl bootout gui/%d/%s, launchctl enable gui/%d/%s, launchctl bootstrap gui/%d %s\n",
			uid, nudgeLabel, uid, nudgeLabel, uid, path)
		return 0
	}
	if err := launchd.Install(ctx, run, uid, path, plist); err != nil {
		return fail("%v\nfix: check `launchctl print gui/%d/%s` and %s, then re-run magnum nudge install", err, uid, nudgeLabel, c.Layout.NudgeLog())
	}
	fmt.Fprintf(out, "launchd: loaded %s from %s\n", nudgeLabel, path)
	if st, err := launchd.Status(ctx, run, uid, nudgeLabel); err == nil {
		fmt.Fprintf(out, "launchd: %s\n", describeLaunchdState(st))
	}
	fmt.Fprintf(out, "logs: %s\n", c.Layout.NudgeLog())
	if c.Config.Nudge.Notifier != "" {
		fmt.Fprintf(out, "notifications: `magnum nudge test` posts one; if none shows, allow terminal-notifier in %s\n", nudgeAllow)
	}
	return 0
}

func runNudgeUninstall(c *Context, dry bool, pos []string) int {
	if !daemonGroupNoArgs(c, "nudge uninstall", nudgeUninstallUsage, pos) {
		return 2
	}
	userHome, err := daemonSys.UserHome()
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum nudge uninstall: find your home directory: %v\nfix: set HOME, then re-run magnum nudge uninstall\n", err)
		return 1
	}
	uid := daemonSys.UID()
	path := launchd.AgentPath(userHome, nudgeLabel)
	if dry {
		fmt.Fprintf(c.Stdout, "dry-run: would unload gui/%d/%s and delete %s\n", uid, nudgeLabel, path)
		return 0
	}
	if err := launchd.Uninstall(context.Background(), daemonSys.runner(false, c.Stdout), uid, nudgeLabel, path); err != nil {
		fmt.Fprintf(c.Stderr, "magnum nudge uninstall: %v\nfix: run `launchctl bootout gui/%d/%s`, then re-run magnum nudge uninstall\n",
			err, uid, nudgeLabel)
		return 1
	}
	fmt.Fprintf(c.Stdout, "launchd: unloaded gui/%d/%s and removed %s (kept %s)\n", uid, nudgeLabel, path, c.Layout.NudgeState())
	return 0
}

// screenNudges are the screens' reader of the nudges' snooze (for the
// waits line) and their Z: a snooze of tui.NudgeSnoozeFor from now, or
// the snooze already set when it lasts longer (Z never cuts
// `magnum nudge snooze 1d` short). Both are nil where nothing holds for a
// snooze (nudgesHeard): the screens then say the nudges are not available.
func screenNudges(c *Context) (snoozed func() time.Time, snooze func(context.Context) (time.Time, error)) {
	if !nudgesHeard(c) {
		return nil, nil
	}
	snoozed = func() time.Time { return screenNudgeSnoozed(c, nudgeSys.now()) }
	snooze = func(context.Context) (time.Time, error) {
		now := nudgeSys.now()
		if until := nudgeSnoozedUntil(c.Layout, now); until.After(now.Add(tui.NudgeSnoozeFor)) {
			return until, nil
		}
		return snoozeNudges(c.Layout, now, tui.NudgeSnoozeFor)
	}
	return snoozed, snooze
}

// nudgesHeard reports whether some nudges hold for a snooze made here: those
// of this machine ([nudge] enabled), or, off macOS, those of a Mac that reads
// the list here (needs_command). A server runs no nudges of its own, so
// [nudge] is off in its config, and it does not know who reads its list.
func nudgesHeard(c *Context) bool { return c.Config.Nudge.Enabled || !execx.OnMac() }

// screenNudgeSnoozed is until when the nudges are snoozed, for the screens'
// waits line; zero when they are not, and where no nudges hold for it
// (nudgesHeard).
func screenNudgeSnoozed(c *Context, now time.Time) time.Time {
	if !nudgesHeard(c) {
		return time.Time{}
	}
	return nudgeSnoozedUntil(c.Layout, now)
}

// nudgeSnoozedUntil is until when the nudges are snoozed, for the screens'
// waits line; zero when they are not.
func nudgeSnoozedUntil(l paths.Layout, now time.Time) time.Time {
	if u := readNudgeSnooze(l); u.After(now) {
		return u
	}
	return time.Time{}
}
