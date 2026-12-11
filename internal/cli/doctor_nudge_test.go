package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/paths"
)

// Doctor checks [nudge]: off is a SKIP; on, a notifier that is no
// executable file warns, and so does a notification macOS refused at the
// last post, naming where to allow terminal-notifier; else it passes.
func TestDoctorSaysWhereToAllowARefusedNotifier(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	check := func(n config.Nudge, executable bool) doctorCheck {
		t.Helper()
		d := doctorDeps{Config: &config.Config{Nudge: n}, Layout: l, Executable: func(string) bool { return executable }}
		cs := doctorNudge(t.Context(), d)
		if len(cs) != 1 || cs[0].Name != "nudge" {
			t.Fatalf("checks = %+v, want one nudge check", cs)
		}
		return cs[0]
	}
	on := config.DefaultNudge()
	on.Enabled, on.Notifier = true, "/opt/bin/terminal-notifier"
	if c := check(config.DefaultNudge(), true); c.Status != doctorSkip {
		t.Errorf("off: %+v", c)
	}
	if c := check(on, true); c.Status != doctorPass || !strings.Contains(c.Detail, "notifications: /opt/bin/terminal-notifier") {
		t.Errorf("on: %+v", c)
	}
	if c := check(on, false); c.Status != doctorWarn || !strings.Contains(c.Fix, "brew install terminal-notifier") {
		t.Errorf("a notifier that is no file: %+v", c)
	}
	if err := writeNudgeRecord(l, nudgeRecord{PID: 1, At: time.Now(), NotifierDenied: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if c := check(on, true); c.Status != doctorWarn || !strings.Contains(c.Fix, nudgeAllow) {
		t.Errorf("a refused notifier: %+v", c)
	}
}
