package config

import (
	"fmt"
	"testing"

	"github.com/zhuravel/magnum/internal/github"
)

// strictCase is one StrictAuthor question and its answer.
type strictCase struct {
	repo, login string
	want        bool
}

// wantStrict checks StrictAuthor's answers on cfg.
func wantStrict(t *testing.T, cfg *Config, cases []strictCase) {
	t.Helper()
	for _, c := range cases {
		if got := cfg.StrictAuthor(c.repo, c.login); got != c.want {
			t.Errorf("StrictAuthor(%q, %q) = %v, want %v", c.repo, c.login, got, c.want)
		}
	}
}

// teamConfig is autoApproveConfig with alice and rev-ann as the watch's
// team: z and me are its gh identities (the operator), acme[bot] the App it
// posts as.
func teamConfig(t *testing.T) *Config {
	t.Helper()
	cfg := autoApproveConfig()
	cfg.Watches[0].TeamAuthors = []string{"alice", "rev-ann"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// A login team_authors lists gets the usual review; every other human
// author of the watch's PRs gets the strict one.
func TestAnAuthorOutsideTeamAuthorsGetsTheStrictReview(t *testing.T) {
	wantStrict(t, teamConfig(t), []strictCase{
		{"acme/app", "alice", false}, {"acme/web-site", "rev-ann", false},
		{"acme/app", "bob-rev", true}, {"acme/web-site", "bob-rev", true},
	})
}

// A bot (GitHub's "[bot]" or a [github] bots account), the operator's own
// logins (SelfLogins: every gh identity and the watch's posting identity,
// whose PRs are self_authored) and an author GitHub names none of are never
// strict, though team_authors leaves them out.
func TestTeamAuthorsNeverMakesABotTheOperatorOrAnUnknownAuthorStrict(t *testing.T) {
	cfg := teamConfig(t)
	github.SetBots([]string{"deploy-helper"})
	t.Cleanup(func() { github.SetBots(nil) })
	wantStrict(t, cfg, []strictCase{
		{"acme/app", "helper[bot]", false}, {"acme/app", "Dependabot[BOT]", false}, {"acme/app", "Deploy-Helper", false},
		{"acme/app", "z", false}, {"acme/app", "Me", false}, {"acme/app", "", false}, {"acme/app", " ", false},
	})
}

// Without team_authors, or with an empty list, nobody is strict: every
// review renders as before the key existed. A nil configuration makes
// nobody strict either.
func TestWithoutTeamAuthorsNobodyIsStrict(t *testing.T) {
	cfg := autoApproveConfig()
	cfg.Repos = []Repo{{Repo: "acme/app", TeamAuthors: []string{}}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	wantStrict(t, cfg, []strictCase{{"acme/app", "bob-rev", false}, {"acme/web-site", "alice", false}, {"other/app", "bob-rev", false}})
	var none *Config
	if none.StrictAuthor("acme/app", "bob-rev") {
		t.Error("a nil configuration makes an author strict")
	}
}

// team_authors matches logins as the auto-approval lists do: in any case,
// with or without "[bot]" on either side.
func TestTeamAuthorsMatchesLoginsInAnyCaseWithOrWithoutBot(t *testing.T) {
	cfg := autoApproveConfig()
	cfg.Watches[0].TeamAuthors = []string{"Alice", "rev-ann[bot]"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	wantStrict(t, cfg, []strictCase{
		{"acme/app", "alice", false}, {"Acme/App", "ALICE", false}, {"acme/app", "Rev-Ann", false}, {"acme/app", "bob-rev", true},
	})
}

// A [[repo]] block's team_authors replaces the watch's list for that
// repository alone: there only its logins are the team, and the watch's
// other repositories keep the watch's list. A repository's list with no
// watch list makes authors strict on that repository alone.
func TestARepositorysTeamAuthorsReplacesTheWatchsForItAlone(t *testing.T) {
	cfg := teamConfig(t)
	cfg.Repos = []Repo{{Repo: "acme/app", TeamAuthors: []string{"bob-rev"}}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	wantStrict(t, cfg, []strictCase{
		{"acme/app", "bob-rev", false}, {"ACME/app", "Bob-Rev", false}, {"acme/app", "alice", true},
		{"acme/web-site", "alice", false}, {"acme/web-site", "bob-rev", true},
	})

	cfg.Watches[0].TeamAuthors = nil
	wantStrict(t, cfg, []strictCase{{"acme/app", "alice", true}, {"acme/app", "bob-rev", false}, {"acme/web-site", "rev-ann", false}})
}

// team_authors lists GitHub logins on a [[watch]] and a [[repo]] block,
// validated as the other author lists are: an empty entry, one with
// whitespace and an App's URL form are refused, naming the block.
func TestTeamAuthorsRefusesAMalformedLogin(t *testing.T) {
	for _, bad := range []string{"", " ", "al ice", "alice\t", "app/helper"} {
		cfg := autoApproveConfig()
		cfg.Watches[0].TeamAuthors = []string{"alice", bad}
		wantError(t, cfg.Validate(), fmt.Sprintf("watch acme: team_authors entry %q must be a GitHub login", bad))

		cfg = autoApproveConfig()
		cfg.Repos = []Repo{{Repo: "acme/app", TeamAuthors: []string{bad}}}
		wantError(t, cfg.Validate(), fmt.Sprintf("repo acme/app: team_authors entry %q must be a GitHub login", bad))
	}
}

// The lists load from the user's config.toml, on a [[watch]] and a [[repo]].
func TestTeamAuthorsLoads(t *testing.T) {
	cfg := mustLoad(t, map[string]string{"config.toml": minimalConfig + `team_authors = ["alice"]
[[repo]]
repo = "acme/app"
team_authors = ["rev-ann"]
`})
	wantStrict(t, cfg, []strictCase{
		{"acme/app", "rev-ann", false}, {"acme/app", "alice", true}, {"acme/web", "alice", false}, {"acme/web", "rev-ann", true},
	})
}

// A strict author's PR is never approved on magnum's own: the judge's clean
// review of it is a comment (AutoApproveRefusesAuthor, which
// pipeline.JudgeEvents asks), so an identity that approves when clean
// comments there; a team author's PR keeps the approval.
func TestAStrictAuthorIsNeverApprovedOnMagnumsOwn(t *testing.T) {
	cfg := teamConfig(t)
	cfg.Watches[0].AutoApprove, cfg.Watches[0].AutoApproveAs = []string{"*"}, "z"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []allowCase{{"acme/app", "bob-rev", true}, {"acme/app", "alice", false}, {"acme/app", "helper[bot]", false}} {
		if got := cfg.AutoApproveRefusesAuthor(c.repo, c.login); got != c.want {
			t.Errorf("AutoApproveRefusesAuthor(%q, %q) = %v, want %v", c.repo, c.login, got, c.want)
		}
		if got := cfg.CommentsWhenClean(c.repo, "z", c.login); got != c.want {
			t.Errorf("CommentsWhenClean(%q, z, %q) = %v, want %v", c.repo, c.login, got, c.want)
		}
	}
}
