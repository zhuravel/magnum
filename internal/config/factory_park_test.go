package config

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/paths"
)

// [factory] park_idle_after is 15m by default, in Defaults() and in
// config.defaults.toml loaded alone: a factory agent that does nothing does
// not stay alive on a server whose memory is shared (the review daemon's
// [daemon] park_idle_after has the same default).
func TestFactoryParkIdleAfterDefaultsToFifteenMinutes(t *testing.T) {
	if got := Defaults().Factory.ParkIdleAfter.Duration; got != 15*time.Minute {
		t.Fatalf("Defaults().Factory.ParkIdleAfter = %v, want 15m", got)
	}
	root := repoRoot(t)
	standalone, err := LoadWithOptions(paths.Layout{Home: root}, filepath.Join(root, "config.defaults.toml"), LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatalf("config.defaults.toml does not load standalone: %v", err)
	}
	if got := standalone.Factory.ParkIdleAfter.Duration; got != 15*time.Minute {
		t.Fatalf("config.defaults.toml alone parks the factory's idle agents after %v, want 15m", got)
	}
}

// 0 turns the idle park off; any other value below a minute is refused, as
// the review daemon's key refuses it: a park every few seconds would quit
// agents that only paused between two prompts.
func TestValidateFactoryParkIdleAfter(t *testing.T) {
	for _, tc := range []struct {
		name string
		park time.Duration
		want string
	}{
		{name: "default", park: 15 * time.Minute},
		{name: "off", park: 0},
		{name: "one minute", park: time.Minute},
		{name: "too short", park: 30 * time.Second, want: "factory.park_idle_after must be 0 (off) or at least 1m, got 30s"},
		{name: "negative", park: -time.Minute, want: "factory.park_idle_after must be 0 (off) or at least 1m, got -1m0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validFactoryConfig()
			cfg.Factory.ParkIdleAfter.Duration = tc.park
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
