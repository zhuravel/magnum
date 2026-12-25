package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/textx"
)

// doctorNudge checks [nudge]: off macOS, where the nudges never run
// (nudgeMacOnly), and off, it is a SKIP; on, the nudge check says that
// their LaunchAgent runs (doctorNudgeJob), the voice names a program, the notifier is an executable file (when it names
// a path), and macOS did not refuse it at the last post `magnum nudge run`
// made (nudge.json's notifier_denied: a WARN naming where to allow it), the
// first problem winning; with on_call_command or audio_playing_command set
// while the voice is on, a check of its own for each says whether its
// program is found (doctorNudgeProgram), so it never hides the notifier's
// warnings; and needs_command gets a check of its own (doctorNudgeNeeds),
// a SKIP while it is empty. A problem warns: the nudges go on with what
// works.
func doctorNudge(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "nudge"
	n := d.Config.Nudge
	if !execx.OnMac() {
		return []doctorCheck{doctorSkipped(name, nudgeMacOnly)}
	}
	if !n.Enabled {
		return []doctorCheck{doctorSkipped(name, "the nudges are off ([nudge] enabled is false)")}
	}
	executable := d.Executable
	if executable == nil {
		executable = isExecutableFile
	}
	first, down := doctorNudgeJob(ctx, d)
	if !down {
		first = doctorNudgeChannels(d, executable)
	}
	checks := []doctorCheck{first}
	for _, p := range []doctorNudgeCheck{
		{name: "nudge call", key: "on_call_command", argv: n.OnCallCommand, none: "no call", voiceOnly: true,
			missed: "the voice speaks during your calls", works: "the voice waits during your calls"},
		{name: "nudge audio", key: "audio_playing_command", argv: n.AudioPlayingCommand, none: "no audio", voiceOnly: true,
			missed: "the voice speaks over your music and videos",
			works:  "a line is shown as a notification alone while other audio plays"},
	} {
		if c, ok := doctorNudgeProgram(d, executable, p); ok {
			checks = append(checks, c)
		}
	}
	return append(checks, doctorNudgeNeeds(ctx, d, executable))
}

// doctorNudgeJob is the nudge check's warning while the nudges' LaunchAgent
// has no process: launchd does not know the job, or cannot start it (the
// last exit code says why: 78 for a program launchd could not run). ok is
// false while it runs, or launchctl gives no answer.
func doctorNudgeJob(ctx context.Context, d doctorDeps) (c doctorCheck, ok bool) {
	if d.NudgeJob == nil {
		return doctorCheck{}, false
	}
	st, err := d.NudgeJob(ctx)
	if err != nil || st.PID > 0 || st.State == launchd.Running {
		return doctorCheck{}, false
	}
	return doctorWarned("nudge", fmt.Sprintf("the nudges are on, but their LaunchAgent %s does not run (%s): nothing says what waits on you",
		nudgeLabel, describeLaunchdState(st)), "magnum nudge install (unloads the job and loads it again)"), true
}

// doctorNudgeNeeds is the check of [nudge] needs_command: a SKIP while it is
// empty (the nudges read this machine's registries); its program, as
// doctorNudgeProgram checks it; and, the program found, one run of the
// command as a pass runs it (nudgeRemoteNeeds: no terminal, no stdin,
// nudgeNeedsTimeout), an ssh in batch mode (doctorBatchSSH): a PASS when it
// prints one list in `magnum needs --json`'s shape, naming how many items it
// holds and whether each daemon's part was read, else a WARN with how it
// failed in the nudges' own words, which never quote its command line or
// its output. Its ssh is the one host doctor reaches on its own: it proves
// the Mac's nudges reach the server. The service probes (doctorServiceProbes)
// connect where the config points, as the daemons do.
func doctorNudgeNeeds(ctx context.Context, d doctorDeps, executable func(string) bool) doctorCheck {
	const name = "nudge needs"
	argv := d.Config.Nudge.NeedsCommand
	if len(argv) == 0 {
		return doctorSkipped(name, "[nudge] needs_command is empty: the nudges read what waits on you from this machine's registries")
	}
	c, _ := doctorNudgeProgram(d, executable, doctorNudgeCheck{name: name, key: "needs_command", argv: argv, none: "a list not read",
		missed: "nothing new is said and no new wait is heard", works: "what waits on you is read from it"})
	if c.Status != doctorPass || d.Run == nil {
		return c
	}
	l, err := nudgeRemoteNeeds(ctx, d.Run, doctorBatchSSH(argv), time.Now())
	if err != nil {
		words := err.Error()
		if ne, ok := errors.AsType[*nudgeNeedsError](err); ok {
			words = ne.words
		}
		return doctorWarned(name, fmt.Sprintf("[nudge] needs_command's program %s is found, but one run gave no list (%s): every pass counts as "+
			"a list not read, so nothing new is said and no new wait is heard", argv[0], words),
			"run needs_command by hand: with no terminal it must print `magnum needs --json`'s list within "+nudgeNeedsTimeout.String()+
				" (an ssh needs -o BatchMode=yes and a key its agent holds), then run `magnum nudge status`")
	}
	read := "both daemons' parts read"
	switch {
	case !l.Review && !l.Factory:
		read = "neither daemon's part read"
	case !l.Factory:
		read = "the review daemon's part read, no factory daemon's"
	case !l.Review:
		read = "the factory daemon's part read, not the review daemon's"
	}
	return doctorOK(name, fmt.Sprintf("needs_command (%s) answered one list as `magnum needs --json` prints it: %s, %s",
		argv[0], textx.Count(len(l.Items), "item waits", "items wait"), read))
}

// doctorNudgeCheck is one of [nudge]'s commands, as doctor checks its
// program: the check's name, the key and its argv, what a pass counts as
// when the program is not found (none) and what that does (missed), what it
// does when found (works), and whether it runs only while the voice is on
// (voiceOnly: the checks that hold the voice).
type doctorNudgeCheck struct {
	name, key, none, missed, works string
	argv                           []string
	voiceOnly                      bool
}

// doctorNudgeChannels is the nudge check: the voice, the notifier and
// macOS's last refusal of it.
func doctorNudgeChannels(d doctorDeps, executable func(string) bool) doctorCheck {
	const name = "nudge"
	n := d.Config.Nudge
	if n.Voice && (len(n.VoiceCommand) == 0 || strings.TrimSpace(n.VoiceCommand[0]) == "") {
		return doctorWarned(name, "[nudge] voice is on but voice_command names no program", `set voice_command = ["say"] (or your voice's script) under [nudge]`)
	}
	if n.Notifier != "" && filepath.IsAbs(n.Notifier) && !executable(n.Notifier) {
		return doctorWarned(name, fmt.Sprintf("[nudge] notifier %s is not an executable file: no notification goes out", n.Notifier),
			"brew install terminal-notifier, then set notifier to its path (`command -v terminal-notifier`) under [nudge]")
	}
	if rec, ok, err := readNudgeRecord(d.Layout); err == nil && ok && !rec.NotifierDenied.IsZero() {
		return doctorWarned(name, fmt.Sprintf("macOS refused terminal-notifier's notification at %s: the nudges are said, not shown",
			rec.NotifierDenied.Local().Format("Jan 2 15:04")), "allow it in "+nudgeAllow+", then run `magnum nudge test`")
	}
	return doctorOK(name, "the nudges are on; "+nudgeChannels(d.Config))
}

// doctorNudgeProgram is the check of the program of [nudge] p.key
// (on_call_command, audio_playing_command, needs_command): a path (one with a slash) must
// be an executable file, and a bare name is looked up on doctor's own PATH
// (lookInPATH), which the shell you run doctor in shares with the login
// shell the nudges' agent takes its PATH from ([daemon] shell_path). A
// program not found warns: every pass then counts as p.none. ok is false,
// with no check, while the key is empty, or the voice is off for a check
// that holds it (a call and other audio hold the voice alone).
func doctorNudgeProgram(d doctorDeps, executable func(string) bool, p doctorNudgeCheck) (doctorCheck, bool) {
	if len(p.argv) == 0 || p.voiceOnly && !d.Config.Nudge.Voice {
		return doctorCheck{}, false
	}
	prog := p.argv[0]
	fix := "set " + p.key + "'s first word to your script's full path under [nudge] (and chmod +x it), then run `magnum nudge status`"
	missed := ": every pass counts as " + p.none + ", so " + p.missed
	if strings.Contains(prog, "/") {
		if !executable(prog) {
			return doctorWarned(p.name, fmt.Sprintf("[nudge] %s's program %s is not an executable file%s", p.key, prog, missed), fix), true
		}
		return doctorOK(p.name, fmt.Sprintf("%s's program %s is an executable file: %s", p.key, prog, p.works)), true
	}
	getenv := d.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	at := lookInPATH(getenv("PATH"), prog, executable)
	if at == "" {
		return doctorWarned(p.name, fmt.Sprintf("[nudge] %s's program %s is on no directory of doctor's own PATH%s", p.key, prog, missed), fix), true
	}
	return doctorOK(p.name, fmt.Sprintf("%s's program %s is %s on doctor's own PATH: %s", p.key, prog, inspTilde(at), p.works)), true
}

// doctorBatchSSH is argv with `-o BatchMode=yes` first when it runs ssh
// without that option already (ssh takes an option's first value, so it
// also wins over a BatchMode=no later on), so doctor's run never waits on a
// password, a passphrase or a new host key; any other argv as it is.
func doctorBatchSSH(argv []string) []string {
	batch := func(a string) bool {
		a = strings.ReplaceAll(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(a)), "-o"), " ", "=")
		return a == "batchmode=yes"
	}
	if !doctorRunsSSH(argv) || slices.ContainsFunc(argv[1:], batch) {
		return argv
	}
	return slices.Concat(argv[:1], []string{"-o", "BatchMode=yes"}, argv[1:])
}
