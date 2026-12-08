package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// [herdr] urgent_push is off by default; set, it names one program, by its
// name on PATH or by an absolute path (~ expands), which an urgent toast runs
// with no shell (notify.Notifier.UrgentPush).
func TestUrgentPushIsOffByDefaultAndNamesOneProgram(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Herdr.UrgentPush != "" {
		t.Fatalf("urgent_push defaults to %q, want off", cfg.Herdr.UrgentPush)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home folder to expand ~ in")
	}
	for value, want := range map[string]string{
		"phone-push":                "phone-push",
		"/opt/push/bin/phone-push":  "/opt/push/bin/phone-push",
		"~/bin/phone-push":          filepath.Join(home, "bin", "phone-push"),
		"/Applications/A B/phone-p": "/Applications/A B/phone-p",
	} {
		cfg, err := loadCommittedWithLocal(t, testLocalConfig+"\n[herdr]\nurgent_push = \""+value+"\"\n")
		if err != nil {
			t.Errorf("urgent_push %q: %v", value, err)
			continue
		}
		if cfg.Herdr.UrgentPush != want {
			t.Errorf("urgent_push %q loads as %q, want %q", value, cfg.Herdr.UrgentPush, want)
		}
	}
}

// A relative path, or a command line where one program belongs, is refused:
// magnum never runs the value through a shell, and a relative path would
// depend on the daemon's working folder.
func TestUrgentPushRefusesARelativePathOrACommandLine(t *testing.T) {
	for _, bad := range []string{"bin/phone-push", "./phone-push", "phone-push notify", "phone-push --silent"} {
		_, err := loadCommittedWithLocal(t, testLocalConfig+"\n[herdr]\nurgent_push = \""+bad+"\"\n")
		if err == nil || !strings.Contains(err.Error(), "herdr.urgent_push") {
			t.Errorf("urgent_push %q: err = %v, want a herdr.urgent_push error", bad, err)
		}
	}
}
