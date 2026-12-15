package config

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/paths"
)

// The round alarm is on by default at 2h, in Defaults() and in
// config.defaults.toml loaded alone, so a config without the key gets it,
// and a user config turns it off with "0".
func TestTheRoundOverdueAlarmIsTwoHoursByDefaultAndAUserConfigTurnsItOff(t *testing.T) {
	root := repoRoot(t)
	standalone, err := LoadWithOptions(paths.Layout{Home: root}, filepath.Join(root, "config.defaults.toml"), LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatalf("config.defaults.toml does not load standalone: %v", err)
	}
	for name, d := range map[string]Daemon{"Defaults()": Defaults().Daemon, "config.defaults.toml": standalone.Daemon} {
		if d.RoundOverdueAfter.Duration != 2*time.Hour {
			t.Errorf("%s: round_overdue_after = %v, want 2h", name, d.RoundOverdueAfter)
		}
	}
	cfg, err := loadCommittedWithLocal(t, testLocalConfig)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Daemon.RoundOverdueAfter.Duration; got != 2*time.Hour {
		t.Fatalf("a user config without the key: round_overdue_after = %v, want the default 2h", got)
	}
	cfg, err = loadCommittedWithLocal(t, testLocalConfig+"\n[daemon]\nround_overdue_after = \"0\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Daemon.RoundOverdueAfter.Duration; got != 0 {
		t.Fatalf("the overlay that turns it off: round_overdue_after = %v", got)
	}
}

// round_overdue_after is 0 (off) or at least 30m: a shorter bound would
// alarm on the minutes a busy agent or a slot's setup normally takes.
func TestRoundOverdueAfterIsOffOrAtLeastThirtyMinutes(t *testing.T) {
	for _, tc := range []struct {
		name string
		d    time.Duration
		want string
	}{
		{"default", 2 * time.Hour, ""},
		{"off", 0, ""},
		{"the floor", 30 * time.Minute, ""},
		{"below the floor", 10 * time.Minute, "daemon.round_overdue_after must be 0 (off) or at least 30m, got 10m"},
		{"negative", -time.Hour, "daemon.round_overdue_after must be 0 (off) or at least 30m, got -1h"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validPipelineConfig()
			cfg.Daemon.RoundOverdueAfter.Duration = tc.d
			err := cfg.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("valid: %v", err)
				}
				return
			}
			wantError(t, err, tc.want)
		})
	}
}
