package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// doctorNudge checks [nudge]: off is a SKIP; on, the notifier is an
// executable file (when it names a path), macOS did not refuse it at the
// last post `magnum nudge run` made (nudge.json's notifier_denied: a WARN
// naming where to allow it), and the voice names a program. A problem
// warns: the nudges go on with what works.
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
