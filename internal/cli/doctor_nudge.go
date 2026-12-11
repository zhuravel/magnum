package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// doctorNudge checks [nudge]: off is a SKIP; on, the voice names a
// program, on_call_command's program (when set) is an executable file
// (doctorFindsProgram), the notifier is an executable file (when it names a
// path), and macOS did not refuse it at the last post `magnum nudge run`
// made (nudge.json's notifier_denied: a WARN naming where to allow it). A
// problem warns: the nudges go on with what works.
func doctorNudge(_ context.Context, d doctorDeps) []doctorCheck {
	const name = "nudge"
	n := d.Config.Nudge
	if !n.Enabled {
		return []doctorCheck{doctorSkipped(name, "the nudges are off ([nudge] enabled is false)")}
	}
	executable := d.Executable
	if executable == nil {
		executable = func(p string) bool {
			fi, err := os.Stat(p)
			return err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0
		}
	}
	if n.Voice && (len(n.VoiceCommand) == 0 || strings.TrimSpace(n.VoiceCommand[0]) == "") {
		return []doctorCheck{doctorWarned(name, "[nudge] voice is on but voice_command names no program", `set voice_command = ["say"] (or your voice's script) under [nudge]`)}
	}
	if argv := n.OnCallCommand; len(argv) > 0 && !doctorFindsProgram(d, argv[0], executable) {
		where := "is not an executable file"
		if !strings.Contains(argv[0], "/") {
			where = "is on no directory of PATH"
		}
		return []doctorCheck{doctorWarned(name, fmt.Sprintf("[nudge] on_call_command's program %s %s: every pass counts as no call, so "+
			"the voice speaks during your calls", argv[0], where),
			"set on_call_command's first word to your script's full path under [nudge] (and chmod +x it), then run `magnum nudge status`")}
	}
	if n.Notifier != "" && filepath.IsAbs(n.Notifier) && !executable(n.Notifier) {
		return []doctorCheck{doctorWarned(name, fmt.Sprintf("[nudge] notifier %s is not an executable file: no notification goes out", n.Notifier),
			"brew install terminal-notifier, then set notifier to its path (`command -v terminal-notifier`) under [nudge]")}
	}
	if rec, ok, err := readNudgeRecord(d.Layout); err == nil && ok && !rec.NotifierDenied.IsZero() {
		return []doctorCheck{doctorWarned(name, fmt.Sprintf("macOS refused terminal-notifier's notification at %s: the nudges are said, not shown",
			rec.NotifierDenied.Local().Format("Jan 2 15:04")), "allow it in "+nudgeAllow+", then run `magnum nudge test`")}
	}
	return []doctorCheck{doctorOK(name, "the nudges are on; "+nudgeChannels(n))}
}

// doctorFindsProgram reports whether a command's program is an executable
// file: name as it is when it holds a slash, else on a directory of
// doctor's PATH, which the shell you run doctor in shares with the login
// shell the nudges' agent takes its PATH from ([daemon] shell_path).
func doctorFindsProgram(d doctorDeps, name string, executable func(string) bool) bool {
	if strings.Contains(name, "/") {
		return executable(name)
	}
	getenv := d.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	for dir := range strings.SplitSeq(getenv("PATH"), ":") {
		if filepath.IsAbs(dir) && executable(filepath.Join(dir, name)) {
			return true
		}
	}
	return false
}
