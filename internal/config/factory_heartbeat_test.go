package config

import (
	"strings"
	"testing"
)

// The factory's heartbeat runs by default with every rule on; enabled =
// false turns it off, and off names the rules it skips: only the rules it
// has, each once, naming the key otherwise. A user's lone key merges into
// the built-in table.
func TestFactoryHeartbeatIsOnByDefaultAndTakesItsRulesOff(t *testing.T) {
	for _, hb := range []FactoryHeartbeat{Defaults().Factory.Heartbeat, mustLoadDefaults(t).Factory.Heartbeat} {
		if !hb.Enabled || len(hb.Off) != 0 {
			t.Errorf("heartbeat = %+v, want it on with no rule off", hb)
		}
		for _, rule := range HeartbeatRules {
			if !hb.On(rule) {
				t.Errorf("rule %s is off by default", rule)
			}
		}
	}
	want := []string{BeatDeadLease, BeatRereviewPosted, BeatDefaultProven, BeatMovedOn, BeatReviewWaits, BeatRaiseGone}
	if strings.Join(HeartbeatRules, ",") != strings.Join(want, ",") {
		t.Errorf("HeartbeatRules = %v, want %v", HeartbeatRules, want)
	}
	loaded, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.heartbeat]\noff = [\"default_proven\"]\n")
	if err != nil {
		t.Fatal(err)
	}
	if hb := loaded.Factory.Heartbeat; !hb.Enabled || hb.On(BeatDefaultProven) || !hb.On(BeatDeadLease) {
		t.Errorf("heartbeat = %+v, want it on without default_proven", hb)
	}
	loaded, err = loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.heartbeat]\nenabled = false\n")
	if err != nil {
		t.Fatal(err)
	}
	if hb := loaded.Factory.Heartbeat; hb.Enabled || hb.On(BeatDeadLease) {
		t.Errorf("heartbeat = %+v, want it off", hb)
	}
	cfg := validFactoryConfig()
	for _, bad := range [][]string{{"lease"}, {BeatMovedOn, BeatMovedOn}, {""}} {
		cfg.Factory.Heartbeat.Off = bad
		wantError(t, cfg.Validate(), "factory.heartbeat.off")
	}
}
