package app

import (
	"testing"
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

// A gh identity with gh_config_dir gets a GitHub client in that dir, the
// GitHub tokens of the daemon's environment blanked: approvals and CI
// dispatch as it go through its own login.
func TestAGhIdentitysClientActsInItsOwnDir(t *testing.T) {
	a, _ := testAppWith(t, credentialsConfig, Options{})
	gh := a.GitHub("zhuravel")
	if gh == nil || gh.Env["GH_CONFIG_DIR"] != "/state/gh-self/talkable" || gh.Env["GH_TOKEN"] != "" || gh.Env["GITHUB_TOKEN"] != "" {
		t.Fatalf("gh client env = %+v", gh)
	}
	if env, ok := a.identityEnv("zhuravel"); !ok || env["GH_CONFIG_DIR"] != "/state/gh-self/talkable" {
		t.Errorf("identityEnv(zhuravel) = %v, %v, want its own dir", env, ok)
	}
}
