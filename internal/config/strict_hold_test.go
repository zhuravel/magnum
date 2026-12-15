package config

import "testing"

// [pipeline] strict_hold is off by default, in the built-in defaults and in a
// config that does not write it: a strict review posts at once. A config that
// writes true turns the hold on.
func TestStrictHoldIsOffUnlessTheConfigTurnsItOn(t *testing.T) {
	if Defaults().Pipeline.StrictHold {
		t.Fatal("Defaults(): strict_hold is on")
	}
	if mustLoad(t, map[string]string{"config.toml": minimalConfig}).Pipeline.StrictHold {
		t.Fatal("unset: strict_hold is on")
	}
	if mustLoad(t, map[string]string{"config.toml": "[pipeline]\nstrict_hold = false\n" + minimalConfig}).Pipeline.StrictHold {
		t.Fatal("strict_hold = false loads as on")
	}
	if !mustLoad(t, map[string]string{"config.toml": "[pipeline]\nstrict_hold = true\n" + minimalConfig}).Pipeline.StrictHold {
		t.Fatal("strict_hold = true loads as off")
	}
}
