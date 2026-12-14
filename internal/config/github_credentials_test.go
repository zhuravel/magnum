package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// formerApp is an App identity kept only for the logins of the reviews it
// posted: its name, kind and login, marked former.
func formerApp(name string) Identity {
	return Identity{Name: name, Kind: "app", Login: name + "[bot]", Former: true}
}

// An App identity marked former names only its name and login: no key, no
// App or installation id. It loads, IdentityByName finds it (so it still
// counts among a PR's former logins), and nothing mints or polls as it.
// Before, every App had to name a key.
func TestAFormerAppIdentityNeedsNoKey(t *testing.T) {
	cfg := validPipelineConfig()
	cfg.Identities = append(cfg.Identities, formerApp("old-app"))
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate = %v", err)
	}
	if id := cfg.IdentityByName("old-app"); id == nil || !id.Former || id.Login != "old-app[bot]" {
		t.Fatalf("IdentityByName(old-app) = %+v, want the former App", id)
	}
}

// A former identity is never minted, so a key or an App field on it is a
// mistake, refused by name; former is for an App, never your own gh login;
// and an App that is not former still needs its ids and a key source.
func TestAFormerIdentityTakesOnlyItsNameAndLogin(t *testing.T) {
	for name, tc := range map[string]struct {
		id   Identity
		want string
	}{
		"a key file": {func() Identity { i := formerApp("old"); i.PrivateKeyFile = "/k.pem"; return i }(),
			"identity old: a former identity is never minted or polled: it takes only name, kind and login, not private_key_file"},
		"a key env": {func() Identity { i := formerApp("old"); i.PrivateKeyEnv = "OLD_KEY"; return i }(), "not private_key_env"},
		"app ids": {func() Identity { i := formerApp("old"); i.AppID, i.InstallationID, i.ClientID = 1, 2, "Iv1"; return i }(),
			"not app_id, installation_id, client_id"},
		"token keys": {func() Identity { i := formerApp("old"); i.TokenRepositories = []string{"app"}; return i }(), "not token_repositories"},
		"a gh login": {Identity{Name: "old", Kind: "gh", Login: "old", Former: true},
			`identity old: former is for an App identity (kind = "app"), not your own gh login`},
		"an App without a key": {Identity{Name: "app", Kind: "app", Login: "app[bot]", AppID: 1, InstallationID: 2, ClientID: "Iv1"},
			"identity app: app needs app_id, installation_id and private_key_file (or private_key_env, or key_broker)"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validPipelineConfig()
			cfg.Identities = append(cfg.Identities, tc.id)
			cfg.Normalize()
			wantError(t, cfg.Validate(), tc.want)
		})
	}
}

// No watch, role, repository or factory key may act as a former identity:
// it is never polled, never posts and never mints.
func TestNothingMayActAsAFormerIdentity(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*Config)
		want string
	}{
		"a watch's identity":      {func(c *Config) { c.Watches[0].Identity = "old" }, "watch acme: identity names old, a former identity"},
		"a watch's poll_identity": {func(c *Config) { c.Watches[0].PollIdentity = "old" }, "watch acme: poll_identity names old, a former identity"},
		"a watch's fix_identity":  {func(c *Config) { c.Watches[0].FixIdentity = "old" }, "watch acme: fix_identity names old, a former identity"},
		"a repo's ci_dispatch_as": {func(c *Config) {
			c.Repos = append(c.Repos, Repo{Repo: "acme/app", CIDispatch: "ci.yml", CIDispatchAs: "old"})
		}, "repo acme/app: ci_dispatch_as names old, a former identity"},
		"a role's identity": {func(c *Config) { fixRoleOf(c).Identity = "old" }, "role claude-fix: identity names old, a former identity"},
		"factory push_as":   {func(c *Config) { c.Factory.PushAs = "old" }, "factory.push_as names old, a former identity"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validFactoryConfig()
			cfg.Identities = append(cfg.Identities, formerApp("old"))
			tc.edit(cfg)
			cfg.Normalize()
			wantError(t, cfg.Validate(), tc.want, "it is never polled, never posts and never mints")
		})
	}
}

// gh_config_dir gives a gh identity (your own account) a gh config dir of
// its own, such as one owner's fine-grained token's: ~ and a path relative
// to the user config's directory resolve, as private_key_file's do. It is
// for a gh identity alone: an App's gh config dir is magnum's own.
func TestGhConfigDirIsAGhIdentitysOwnDirectory(t *testing.T) {
	cfg, home, err := loadUser(t, `
[[identity]]
name = "z"
kind = "gh"
login = "z"
gh_config_dir = "gh-self/example"
[[watch]]
owner = "example"
include = ["*"]
identity = "z"
`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.IdentityByName("z").GHConfigDir, filepath.Join(home, "gh-self", "example"); got != want {
		t.Errorf("gh_config_dir = %q, want %q (relative to the user config's directory)", got, want)
	}

	app := validPipelineConfig()
	a := fixerApp("fixer")
	a.GHConfigDir = "/gh/fixer"
	app.Identities = append(app.Identities, a)
	app.Normalize()
	wantError(t, app.Validate(), "identity fixer: gh_config_dir is for kind gh (your own login); magnum keeps an App's gh config dir itself")
}

// [factory] push_as names the App the factory pushes its published
// branches as; a [[factory.repo]] push_as overrides it for its repository.
// It must name a declared App identity that is not former, and one whose
// token_repositories (when set) hold the repository.
func TestPushAsMustNameAnAppThatReachesTheRepository(t *testing.T) {
	ok := validFactoryConfig()
	ok.Identities = append(ok.Identities, fixerApp("fixer"))
	ok.Factory.PushAs = "fixer"
	ok.Factory.Repos[0].Repo = "acme/talkable"
	ok.Normalize()
	if err := ok.Validate(); err != nil {
		t.Fatalf("Validate = %v", err)
	}
	if got := ok.FactoryPushAs("acme/talkable"); got != "fixer" {
		t.Errorf("FactoryPushAs = %q, want the [factory] push_as", got)
	}
	ok.Factory.Repos[0].PushAs = "other"
	if got := ok.FactoryPushAs("acme/talkable"); got != "other" {
		t.Errorf("FactoryPushAs = %q, want the repository's own push_as", got)
	}
	if got := validFactoryConfig().FactoryPushAs("acme/app"); got != "" {
		t.Errorf("FactoryPushAs = %q, want none by default", got)
	}

	for name, tc := range map[string]struct {
		edit func(*Config)
		want string
	}{
		"a gh identity": {func(c *Config) { c.Factory.PushAs = "z" },
			`factory.push_as names z, a gh identity: it must name an App identity (kind = "app"), whose gh config dir the publish pushes with`},
		"an unknown name": {func(c *Config) { c.Factory.PushAs = "ghost" }, `factory.push_as names "ghost", which no [[identity]] declares`},
		"a repo's gh identity": {func(c *Config) { c.Factory.Repos[0].PushAs = "z" },
			"factory.repo acme/app: push_as names z, a gh identity"},
		"an App that does not reach the repository": {func(c *Config) {
			c.Identities = append(c.Identities, fixerApp("fixer"))
			c.Factory.PushAs = "fixer"
		}, `factory.repo acme/app: push_as fixer is an App whose token_repositories leave out "app": GitHub refuses its push there; add "app" to its token_repositories`},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validFactoryConfig()
			tc.edit(cfg)
			cfg.Normalize()
			wantError(t, cfg.Validate(), tc.want)
		})
	}
}

// PollIdentityFor is the identity magnum reads a repository on GitHub as:
// the poll identity of the watch that covers it, else of the first watch of
// its owner (in any case); nil for an owner no watch names. The fetches as
// the poll identity and `magnum git-credential` find it so.
func TestPollIdentityForFindsTheOwnersWatch(t *testing.T) {
	cfg := validPipelineConfig()
	cfg.Identities = append(cfg.Identities, fixerApp("acme-app"), fixerApp("other-app"))
	cfg.Watches = []Watch{
		{Owner: "acme", Include: []string{"web"}, Identity: "z", PollIdentity: "acme-app"},
		{Owner: "other", Include: []string{"*"}, Identity: "z", PollIdentity: "other-app"},
		{Owner: "acme", Include: []string{"api"}, Identity: "z"},
	}
	cfg.Normalize()
	for repo, want := range map[string]string{
		"acme/web":  "acme-app",
		"acme/api":  "z",        // its own watch polls as its identity
		"ACME/gems": "acme-app", // no watch covers it: the owner's first watch
		"other/x":   "other-app",
		"nobody/x":  "",
	} {
		owner, name, _ := strings.Cut(repo, "/")
		got := ""
		if id := cfg.PollIdentityFor(owner, name); id != nil {
			got = id.Name
		}
		if got != want {
			t.Errorf("PollIdentityFor(%s) = %q, want %q", repo, got, want)
		}
	}
}

// [github] fetch_as_poll is off by default (fetches go as they always did)
// and a user config turns it on.
func TestFetchAsPollIsOffByDefault(t *testing.T) {
	if mustLoadBuiltin(t).GitHub.FetchAsPoll {
		t.Error("fetch_as_poll is on in the built-in defaults")
	}
	cfg, _, err := loadUser(t, snapTOML+"[github]\nfetch_as_poll = true\n")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.GitHub.FetchAsPoll {
		t.Error("fetch_as_poll = true did not load")
	}
}

// [jira] api_url is where the API calls go (a scoped token's gateway);
// issue links keep url. It must be https, like url, and needs url.
func TestJiraAPIURLMustBeHTTPS(t *testing.T) {
	base := func() *Config {
		cfg := validPipelineConfig()
		cfg.Jira = Jira{URL: "https://example.atlassian.net", User: "alice@example.com", TokenFile: "/t"}
		return cfg
	}
	ok := base()
	ok.Jira.APIURL = "https://api.example.com/ex/jira/abc"
	if err := ok.Validate(); err != nil {
		t.Fatalf("Validate = %v", err)
	}
	bad := base()
	bad.Jira.APIURL = "http://api.example.com/ex/jira/abc"
	wantError(t, bad.Validate(), "jira.api_url must be")
	alone := validPipelineConfig()
	alone.Jira.APIURL = "https://api.example.com/ex/jira/abc"
	wantError(t, alone.Validate(), "jira.api_url needs jira.url")
}
