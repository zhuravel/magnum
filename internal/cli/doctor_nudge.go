package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// doctorNudge checks [nudge]: off is a SKIP; on, the nudge check says the
// voice names a program, the notifier is an executable file (when it names
// a path), and macOS did not refuse it at the last post `magnum nudge run`
// made (nudge.json's notifier_denied: a WARN naming where to allow it), the
// first problem winning; and with on_call_command set while the voice is on,
// a check of its own says whether its program is found (doctorNudgeCall),
// so it never hides the notifier's warnings. A problem warns: the nudges go
// on with what works.
func doctorNudge(_ context.Context, d doctorDeps) []doctorCheck {
	const name = "nudge"
	n := d.Config.Nudge
	if !n.Enabled {
		return []doctorCheck{doctorSkipped(name, "the nudges are off ([nudge] enabled is false)")}
	}
	executable := d.Executable
	if executable == nil {
		executable = isExecutableFile
	}
	checks := []doctorCheck{doctorNudgeChannels(d, executable)}
	if c, ok := doctorNudgeCall(d, executable); ok {
		checks = append(checks, c)
	}
	return checks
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

// doctorNudgeCall is the check of [nudge] on_call_command's program: a path
// (one with a slash) must be an executable file, and a bare name is looked
// up on doctor's own PATH (lookInPATH), which the shell you run doctor in
// shares with the login shell the nudges' agent takes its PATH from
// ([daemon] shell_path). A program not found warns: every pass then counts
// as no call. ok is false, with no check, while on_call_command is empty or
// the voice is off (a call holds the voice alone).
func doctorNudgeCall(d doctorDeps, executable func(string) bool) (doctorCheck, bool) {
	const name = "nudge call"
	n := d.Config.Nudge
	if len(n.OnCallCommand) == 0 || !n.Voice {
		return doctorCheck{}, false
	}
	prog := n.OnCallCommand[0]
	const fix = "set on_call_command's first word to your script's full path under [nudge] (and chmod +x it), then run `magnum nudge status`"
	const missed = ": every pass counts as no call, so the voice speaks during your calls"
	if strings.Contains(prog, "/") {
		if !executable(prog) {
			return doctorWarned(name, fmt.Sprintf("[nudge] on_call_command's program %s is not an executable file%s", prog, missed), fix), true
		}
		return doctorOK(name, fmt.Sprintf("on_call_command's program %s is an executable file: the voice waits during your calls", prog)), true
	}
	getenv := d.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	at := lookInPATH(getenv("PATH"), prog, executable)
	if at == "" {
		return doctorWarned(name, fmt.Sprintf("[nudge] on_call_command's program %s is on no directory of doctor's own PATH%s", prog, missed), fix), true
	}
	return doctorOK(name, fmt.Sprintf("on_call_command's program %s is %s on doctor's own PATH: the voice waits during your calls", prog,
		inspTilde(at))), true
}
