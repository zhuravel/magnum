package config

// The strict review: team_authors on a [[watch]] (a [[repo]] block's list
// replaces it there) names the operator's team, and every other human
// author's PRs get a review that asks why first, holds the author to every
// written convention and writes very politely (the judge's and the claude
// reviewer's prompts, under .Strict). Its clean verdict approves nothing
// (AutoApproveRefusesAuthor). Nothing magnum posts names the list or the
// strict review.

import (
	"strings"

	"github.com/zhuravel/magnum/internal/github"
)

// StrictAuthor reports whether repository fullName's ("owner/name") PRs by
// login get the strict review: the team_authors that applies (the
// repository's [[repo]] list when it is set, which replaces the watch's
// there, else the covering watch's) is set and does not name login (any
// case, with or without "[bot]", as the auto-approval lists match), login
// is no bot (github.IsBot of a login in Account form: "[bot]", or a
// [github] bots account) and none of SelfLogins (the operator's own PRs,
// which a round counts self_authored). An empty or missing list, a blank
// login and a nil c make nobody strict.
func (c *Config) StrictAuthor(fullName, login string) bool {
	if c == nil || strings.TrimSpace(login) == "" || github.IsBot("", strings.ToLower(login)) || c.SelfMatch()(login) {
		return false
	}
	var team []string
	if r := c.RepoFor(fullName); r != nil && len(r.TeamAuthors) > 0 {
		team = r.TeamAuthors
	} else if w := c.WatchFor(fullName); w != nil {
		team = w.TeamAuthors
	}
	return len(team) > 0 && !listsLogin(team, login)
}
