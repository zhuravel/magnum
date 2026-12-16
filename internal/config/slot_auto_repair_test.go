package config

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/paths"
)

// The daemon repairs a broken pool slot by itself by default, the same slot
// at most once in 6h, in Defaults() and in config.defaults.toml loaded
// alone, so a config without the key gets it, and a user config turns it
// off with "0".
func TestTheSlotAutoRepairIsEverySixHoursByDefaultAndAUserConfigTurnsItOff(t *testing.T) {
	root := repoRoot(t)
	standalone, err := LoadWithOptions(paths.Layout{Home: root}, filepath.Join(root, "config.defaults.toml"), LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatalf("config.defaults.toml does not load standalone: %v", err)
	}
	for name, d := range map[string]Daemon{"Defaults()": Defaults().Daemon, "config.defaults.toml": standalone.Daemon} {
		if d.SlotAutoRepairEvery.Duration != 6*time.Hour {
			t.Errorf("%s: slot_auto_repair_every = %v, want 6h", name, d.SlotAutoRepairEvery)
		}
	}
	cfg, err := loadCommittedWithLocal(t, testLocalConfig)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Daemon.SlotAutoRepairEvery.Duration; got != 6*time.Hour {
		t.Fatalf("a user config without the key: slot_auto_repair_every = %v, want the default 6h", got)
	}
	cfg, err = loadCommittedWithLocal(t, testLocalConfig+"\n[daemon]\nslot_auto_repair_every = \"0\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Daemon.SlotAutoRepairEvery.Duration; got != 0 {
		t.Fatalf("the overlay that turns it off: slot_auto_repair_every = %v", got)
	}
}

// slot_auto_repair_every is 0 (off) or positive; a negative value fails to
// load rather than read as off.
func TestSlotAutoRepairEveryIsOffOrPositive(t *testing.T) {
	for _, tc := range []struct {
		name string
		d    time.Duration
		want string
	}{
		{"default", 6 * time.Hour, ""},
		{"off", 0, ""},
		{"a minute", time.Minute, ""},
		{"negative", -time.Hour, "daemon.slot_auto_repair_every must be 0 (off) or positive, got -1h"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validPipelineConfig()
			cfg.Daemon.SlotAutoRepairEvery.Duration = tc.d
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
