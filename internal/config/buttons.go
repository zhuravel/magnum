package config

import (
	"errors"
	"regexp"
)

// Buttons is [buttons]: clicks in Slack. The factory daemon takes an answer
// to a question and the go-on of a task that waits on you, and the review
// daemon a review of a parked PR or the release of a held slot, only while
// it is on and only from the one Slack user it names, whom each checks
// itself, whatever sent the request. magnum holds no Slack token.
type Buttons struct {
	// Enabled lets the daemons take clicks from Slack; false (the default)
	// refuses every request of that surface.
	Enabled bool `toml:"enabled"`
	// SlackTeam and SlackUser are the ids (not the names) of the workspace
	// and of the one user who may click; both are required while Enabled.
	SlackTeam string `toml:"slack_team"`
	SlackUser string `toml:"slack_user"`
}

// slackTeamRe and slackUserRe are the shapes of Slack's ids of a workspace
// and of a user.
var (
	slackTeamRe = regexp.MustCompile(`^T[A-Z0-9]{2,30}$`)
	slackUserRe = regexp.MustCompile(`^[UW][A-Z0-9]{2,30}$`)
)

// validateButtons checks [buttons]: while it is on, both ids are Slack ids.
func (c *Config) validateButtons() []error {
	if !c.Buttons.Enabled {
		return nil
	}
	var errs []error // neither names the value: a token may have been put there by mistake, and the error reaches the log
	if !slackTeamRe.MatchString(c.Buttons.SlackTeam) {
		errs = append(errs, errors.New("buttons.slack_team must be a Slack team id (T and capital letters or digits) while buttons.enabled is true; "+
			"the value is not shown"))
	}
	if !slackUserRe.MatchString(c.Buttons.SlackUser) {
		errs = append(errs, errors.New("buttons.slack_user must be a Slack user id (U or W and capital letters or digits) while buttons.enabled is true; "+
			"the value is not shown"))
	}
	return errs
}
