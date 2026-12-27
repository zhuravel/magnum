package config

import (
	"fmt"
	"strings"
	"testing"
)

// Answers from Slack are off by default, and on only with the ids of a
// workspace and of one user: an empty or malformed one refuses to load.
func TestAnswersFromSlackAreOffByDefaultAndNeedBothIDs(t *testing.T) {
	const team, user = "T0000000000", "U0000000000"
	if b := Defaults().Buttons; b != (Buttons{}) {
		t.Fatalf("[buttons] defaults to %+v, want off and empty", b)
	}
	for _, tc := range []struct {
		b    Buttons
		want string // the key an error names, "" for none
	}{
		{Buttons{}, ""},
		{Buttons{SlackTeam: "someone"}, ""},
		{Buttons{Enabled: true, SlackTeam: team, SlackUser: user}, ""},
		{Buttons{Enabled: true, SlackTeam: team, SlackUser: "W0000000000"}, ""},
		{Buttons{Enabled: true, SlackUser: user}, "buttons.slack_team"},
		{Buttons{Enabled: true, SlackTeam: team}, "buttons.slack_user"},
		{Buttons{Enabled: true, SlackTeam: "example", SlackUser: user}, "buttons.slack_team"},
		{Buttons{Enabled: true, SlackTeam: team, SlackUser: "@alice"}, "buttons.slack_user"},
		{Buttons{Enabled: true, SlackTeam: user, SlackUser: user}, "buttons.slack_team"},
		{Buttons{Enabled: true, SlackTeam: team, SlackUser: user + "\n"}, "buttons.slack_user"},
	} {
		c := Defaults()
		c.Buttons = tc.b
		errs := fmt.Sprint(c.Validate()) // Defaults alone fails on paths that Load expands: only the buttons' words count
		if tc.want == "" && strings.Contains(errs, "buttons.") || !strings.Contains(errs, tc.want) {
			t.Errorf("%+v: %s, want an error naming %q", tc.b, errs, tc.want)
		}
	}
}

// The user config's [buttons] keys override the built-in ones.
func TestTheUserConfigTurnsAnswersFromSlackOn(t *testing.T) {
	c := Defaults()
	if _, err := c.applyOverlay("config.toml", []byte("[buttons]\nenabled = true\nslack_team = \"T0000000000\"\nslack_user = \"U0000000000\"\n")); err != nil {
		t.Fatal(err)
	}
	if want := (Buttons{Enabled: true, SlackTeam: "T0000000000", SlackUser: "U0000000000"}); c.Buttons != want {
		t.Errorf("[buttons] %+v, want %+v", c.Buttons, want)
	}
}
