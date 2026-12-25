package app

import (
	"context"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
)

// credentialsConfig is testConfig with a former App identity, a gh
// identity of the operator's in a gh config dir of its own, a watch that
// polls as the App and [github] fetch_as_poll on.
const credentialsConfig = `
[herdr]
socket = "/nonexistent/herdr.sock"

[github]
fetch_as_poll = true

[[identity]]
name = "zhuravel"
kind = "gh"
login = "zhuravel"
gh_config_dir = "/state/gh-self/talkable"

[[identity]]
name = "talkable-app"
kind = "app"
login = "talkable[bot]"
app_id = 1
client_id = "Iv-test"
installation_id = 2
private_key_env = "MAGNUM_TEST_KEY"

[[identity]]
name = "old-app"
kind = "app"
login = "old-app[bot]"
former = true

[[watch]]
owner = "talkable"
include = ["talkable"]
identity = "talkable-app"

[[watch]]
owner = "zhuravel"
include = ["*"]
identity = "zhuravel"
`

// A former identity gets no source and no GitHub client: nothing mints,
// checks, refreshes or polls as it (the engine walks App.Identities for
// those), while the config keeps it for the PRs' former logins.
func TestAFormerIdentityIsNeverBuilt(t *testing.T) {
	a, _ := testAppWith(t, credentialsConfig, Options{})
	if src, ok := a.Identities["old-app"]; ok {
		t.Fatalf("former identity built: %T", src)
	}
	if a.GitHub("old-app") != nil || a.Pipeline["old-app"] != nil {
		t.Fatal("former identity got a GitHub client or a pipeline runner")
	}
	if a.Config.IdentityByName("old-app") == nil {
		t.Fatal("the config lost the former identity")
	}
}

// A gh identity with gh_config_dir gets a GitHub client in that dir, the
// GitHub tokens of the daemon's environment blanked: approvals and CI
// dispatch as it go through its own login.
func TestAGhIdentitysClientActsInItsOwnDir(t *testing.T) {
	a, _ := testAppWith(t, credentialsConfig, Options{})
	gh := a.GitHub("zhuravel")
	if gh == nil || gh.Env["GH_CONFIG_DIR"] != "/state/gh-self/talkable" || gh.Env["GH_TOKEN"] != "" || gh.Env["GITHUB_TOKEN"] != "" {
		t.Fatalf("gh client env = %+v", gh)
	}
	if env, err := a.identityEnv("zhuravel"); err != nil || env["GH_CONFIG_DIR"] != "/state/gh-self/talkable" {
		t.Errorf("identityEnv(zhuravel) = %v, %v, want its own dir", env, err)
	}
}

// With [github] fetch_as_poll, the app's git fetches each github.com
// repository as its watch's poll identity: an App's env (its gh config dir,
// its token minted there first), a gh identity's own dir; an owner no
// watch names fetches as before. Off, the git has no FetchAs.
func TestFetchAsPollFetchesAsTheWatchsPollIdentity(t *testing.T) {
	run := &execx.Fake{}
	a, _ := testAppWith(t, credentialsConfig, Options{Runner: run})
	if a.Git.FetchAs == nil {
		t.Fatal("fetch_as_poll on, but the git has no FetchAs")
	}
	ctx := context.Background()
	env, ok, err := a.Git.FetchAs(ctx, "zhuravel", "magnum")
	if err != nil || !ok || env["GH_CONFIG_DIR"] != "/state/gh-self/talkable" {
		t.Errorf("FetchAs(zhuravel/magnum) = %v, %v, %v; want the gh identity's dir", env, ok, err)
	}
	if env, ok, err := a.Git.FetchAs(ctx, "nobody", "x"); ok || err != nil || env != nil {
		t.Errorf("FetchAs(nobody/x) = %v, %v, %v; want none", env, ok, err)
	}
	// The App's env mints its token into its gh config dir first; with no
	// key in this test the mint fails, and so does the fetch, naming it.
	if _, ok, err := a.Git.FetchAs(ctx, "talkable", "talkable"); ok || err == nil {
		t.Errorf("FetchAs(talkable/talkable) = %v, %v; want the App's mint to fail without a key", ok, err)
	}

	off, _ := testApp(t, Options{})
	if off.Git.FetchAs != nil {
		t.Error("fetch_as_poll off, but the git has a FetchAs")
	}
	if slices.ContainsFunc(run.Calls, func(c execx.Cmd) bool { return c.Name == "git" }) {
		t.Errorf("git ran: %v", run.Calls)
	}
}
