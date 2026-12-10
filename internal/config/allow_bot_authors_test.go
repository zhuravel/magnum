package config

import (
	"fmt"
	"testing"
)

// allow_bot_authors lists GitHub logins, on a [[watch]] and as an addition
// on a [[repo]] block, validated as auto_approve_skip_authors is: an entry
// that is empty or has whitespace in it is refused, naming the block; logins
// that differ only in case or a "[bot]" suffix are one login, not an error.
func TestAllowBotAuthorsRefusesAnEmptyOrSpacedLogin(t *testing.T) {
	for _, bad := range []string{"", " ", "help er", " helper", "helper[bot]\t"} {
		cfg := autoApproveConfig()
		cfg.Watches[0].AllowBotAuthors = []string{"helper", bad}
		wantError(t, cfg.Validate(), fmt.Sprintf("watch acme: allow_bot_authors entry %q must be a GitHub login", bad))

		cfg = autoApproveConfig()
		cfg.Repos = []Repo{{Repo: "acme/app", AllowBotAuthors: []string{bad}}}
		wantError(t, cfg.Validate(), fmt.Sprintf("repo acme/app: allow_bot_authors entry %q must be a GitHub login", bad))
	}
	cfg := autoApproveConfig()
	cfg.Watches[0].AllowBotAuthors = []string{"helper", "Helper", "helper[bot]"}
	cfg.Repos = []Repo{{Repo: "acme/app", AllowBotAuthors: []string{"other[bot]", "OTHER"}}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("logins that differ in case or [bot]: %v", err)
	}
}

// [github] bots lists the logins of accounts that act as bots though GitHub
// keeps them as users (a company's deploy or status account): none by
// default, loaded from the user's config.toml, and validated as the other
// login lists: an empty, spaced or "app/<name>" entry is refused, naming
// the key.
func TestGitHubBotsListsLoginsAndRefusesAnythingElse(t *testing.T) {
	if got := mustLoad(t, map[string]string{"config.toml": minimalConfig}).GitHub.Bots; len(got) != 0 {
		t.Errorf("[github] bots by default: %q, want none", got)
	}
	cfg := mustLoad(t, map[string]string{"config.toml": minimalConfig + "\n[github]\nbots = [\"example-bot\", \"Other[bot]\"]\n"})
	if got := cfg.GitHub.Bots; len(got) != 2 || got[0] != "example-bot" || got[1] != "Other[bot]" {
		t.Fatalf("[github] bots = %q", got)
	}
	for _, bad := range []string{"", "example bot", "app/example-bot"} {
		cfg := autoApproveConfig()
		cfg.GitHub.Bots = []string{"example-bot", bad}
		wantError(t, cfg.Validate(), fmt.Sprintf("github.bots entry %q must be a GitHub login", bad))
	}
}

// [github] bots never names one of magnum's own accounts: the operator's
// logins (SelfLogins) and every identity's login, in any case and with or
// without "[bot]". github.IsBot would count such a login a bot, and
// github.IsAccount and the pipeline's reviewer check would then miss magnum's
// own reviews and comments.
func TestGitHubBotsRefusesMagnumsOwnLogins(t *testing.T) {
	for _, own := range []string{"z", "Z", "me", "acme[bot]", "ACME"} {
		cfg := autoApproveConfig()
		cfg.GitHub.Bots = []string{"example-bot", own}
		wantError(t, cfg.Validate(), fmt.Sprintf("github.bots entry %q is one of magnum's own logins", own))
	}
	cfg := autoApproveConfig()
	cfg.GitHub.Bots = []string{"example-bot", "Other[bot]"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("logins of no identity: %v", err)
	}
}

// An identity of magnum's that no watch uses (SelfLogins reads only the
// watches' identities and the gh ones) is magnum's own login all the same:
// [github] bots refuses it too, with or without "[bot]". Mutant: the check
// reads SelfLogins alone, which let the app identity's login through.
func TestGitHubBotsRefusesTheLoginOfAnIdentityNoWatchUses(t *testing.T) {
	for _, own := range []string{"spare[bot]", "Spare", "spare"} {
		cfg := autoApproveConfig()
		cfg.Identities = append(cfg.Identities, Identity{Name: "spare", Kind: "app", Login: "spare[bot]", AppID: 3, InstallationID: 4,
			ClientID: "Iv-y", PrivateKeyEnv: "KEY2"})
		cfg.GitHub.Bots = []string{"example-bot", own}
		wantError(t, cfg.Validate(), fmt.Sprintf("github.bots entry %q is one of magnum's own logins", own))
	}
}

// AllowsBotAuthor matches a PR's author against the watch's allow_bot_authors
// and its repository's [[repo]] addition the way the other login lists match
// (github.SameLogin): any case, with or without "[bot]", so a bot's GraphQL
// login ("helper", __typename Bot) and its REST login ("helper[bot]") are
// one. A [[repo]] block that adds nothing keeps the watch's list, a block's
// list adds to the watch's for that repository alone, and a blank login
// matches nothing. The keys load from the user's config.toml.
func TestAllowsBotAuthorMatchesTheListedBots(t *testing.T) {
	cfg := mustLoad(t, map[string]string{"config.toml": minimalConfig + `allow_bot_authors = ["Helper"]
[[repo]]
repo = "acme/app"
stakes = "Internal tooling."
[[repo]]
repo = "acme/web"
allow_bot_authors = ["other[bot]"]
`})
	if got := cfg.Watches[0].AllowBotAuthors; len(got) != 1 || got[0] != "Helper" {
		t.Fatalf("watch allow_bot_authors = %q", got)
	}
	for _, c := range []struct {
		repo, login string
		want        bool
	}{
		{"acme/site", "helper[bot]", true}, {"acme/site", "helper", true}, {"acme/site", "HELPER[BOT]", true},
		{"acme/app", "helper[bot]", true}, {"acme/web", "helper[bot]", true},
		{"acme/web", "other", true}, {"Acme/Web", "Other[bot]", true}, {"acme/app", "other[bot]", false},
		{"acme/site", "other[bot]", false}, {"acme/site", "helper-two[bot]", false}, {"acme/site", "", false},
		{"example/app", "helper[bot]", false},
	} {
		if got := cfg.AllowsBotAuthor(c.repo, c.login); got != c.want {
			t.Errorf("AllowsBotAuthor(%q, %q) = %v, want %v", c.repo, c.login, got, c.want)
		}
	}
}
