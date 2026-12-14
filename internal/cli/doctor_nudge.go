package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zhuravel/magnum/internal/execx"
)

// doctorNudge checks [nudge]: off macOS, where the nudges never run
// (nudgeMacOnly), and off, it is a SKIP; on, the nudge check says the
// voice names a program, the notifier is an executable file (when it names
// a path), and macOS did not refuse it at the last post `magnum nudge run`
// made (nudge.json's notifier_denied: a WARN naming where to allow it), the
// first problem winning; and with on_call_command or audio_playing_command
// set while the voice is on, and with needs_command set, a check of its
// own for each says whether its program is found (doctorNudgeProgram), so
// it never hides the notifier's warnings. A problem warns: the nudges go on
// with what works.
func doctorNudge(_ context.Context, d doctorDeps) []doctorCheck {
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
	checks := []doctorCheck{doctorNudgeChannels(d, executable)}
	for _, p := range []doctorNudgeCheck{
		{name: "nudge call", key: "on_call_command", argv: n.OnCallCommand, none: "no call", voiceOnly: true,
			missed: "the voice speaks during your calls", works: "the voice waits during your calls"},
		{name: "nudge audio", key: "audio_playing_command", argv: n.AudioPlayingCommand, none: "no audio", voiceOnly: true,
			missed: "the voice speaks over your music and videos",
			works:  "a line is shown as a notification alone while other audio plays"},
		{name: "nudge needs", key: "needs_command", argv: n.NeedsCommand, none: "a list not read",
			missed: "nothing new is said and no new wait is heard", works: "what waits on you is read from it"},
	} {
		if c, ok := doctorNudgeProgram(d, executable, p); ok {
			checks = append(checks, c)
		}
	}
	return checks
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
	return doctorOK(name, "the nudges are on; "+nudgeChannels(n))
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
