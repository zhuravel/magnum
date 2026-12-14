package identity

import (
	"context"
	"maps"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
)

// selfIdentity is your own account with a gh config dir of its own: one
// owner's fine-grained token, apart from gh's default login.
func selfIdentity() config.Identity {
	id := ghIdentity()
	id.GHConfigDir = "/state/gh-self/example"
	return id
}

// A gh identity with gh_config_dir acts in that dir: its env names it and
// blanks the GitHub tokens of the daemon's environment, which gh would
// read first, as an App's env does. Without one the env stays as before:
// gh's default login, GH_HOST alone.
func TestAGhIdentityWithItsOwnDirActsThere(t *testing.T) {
	env, err := NewGH(selfIdentity(), &execx.Fake{}).Env(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"GH_CONFIG_DIR": "/state/gh-self/example", "GH_TOKEN": "", "GITHUB_TOKEN": "", "GH_HOST": "github.com"}
	if !maps.Equal(env, want) {
		t.Errorf("Env = %v, want %v", env, want)
	}
	if env, _ := NewGH(ghIdentity(), &execx.Fake{}).Env(context.Background()); !maps.Equal(env, map[string]string{"GH_HOST": "github.com"}) {
		t.Errorf("Env without gh_config_dir = %v, want GH_HOST alone", env)
	}
}

// The check of a gh identity with gh_config_dir runs its gh calls in that
// dir, so it checks the login the identity acts as, and its fix names the
// dir; without one the calls run with no env, as before.
func TestTheCheckOfAGhIdentityReadsItsOwnDir(t *testing.T) {
	run := &execx.Fake{Rules: []execx.Rule{{
		Prefix: []string{"gh", "auth", "token"},
		Result: execx.Result{Code: 1, Stderr: []byte("no oauth token found for github.com")},
	}}}
	r, err := NewGH(selfIdentity(), run).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, r, "     fix: GH_CONFIG_DIR=/state/gh-self/example gh auth login --hostname github.com (as zhuravel)")
	if len(run.Calls) != 1 || run.Calls[0].Env["GH_CONFIG_DIR"] != "/state/gh-self/example" {
		t.Fatalf("calls = %+v, want gh in the identity's dir", run.Calls)
	}

	run = &execx.Fake{Rules: []execx.Rule{tokenRule, {
		Prefix: []string{"gh", "api", "user"}, Result: execx.Result{Stdout: []byte("zhuravel\n")},
	}}}
	if _, err := NewGH(ghIdentity(), run).Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range run.Calls {
		if c.Env != nil {
			t.Errorf("%s ran with env %v, want none without gh_config_dir", c.String(), c.Env)
		}
	}
}

// DirEnv selects an identity's gh config dir without minting anything:
// an App's in the layout's gh root, which its daemon keeps fresh; a gh
// identity's own gh_config_dir; none for a gh identity without one (gh's
// default login). `magnum git-credential`, which agents' processes run,
// answers from it.
func TestDirEnvSelectsTheDirWithoutMinting(t *testing.T) {
	l := newLayout(t)
	app := appIdentity()
	if got, want := DirEnv(app, l), appEnv(l.GhConfigDir(app.Name)); !maps.Equal(got, want) {
		t.Errorf("DirEnv(app) = %v, want %v", got, want)
	}
	if got := DirEnv(selfIdentity(), l); got["GH_CONFIG_DIR"] != "/state/gh-self/example" || got["GH_TOKEN"] != "" {
		t.Errorf("DirEnv(gh with dir) = %v", got)
	}
	if got := DirEnv(ghIdentity(), l); !maps.Equal(got, map[string]string{"GH_HOST": "github.com"}) {
		t.Errorf("DirEnv(gh) = %v, want GH_HOST alone", got)
	}
}

// PollDirEnv finds the poll identity of a repository's watch and selects
// its gh config dir, minting nothing; an owner no watch names, and a
// watch's former identity, get none.
func TestPollDirEnvFindsTheOwnersPollIdentity(t *testing.T) {
	l := newLayout(t)
	cfg := &config.Config{
		Identities: []config.Identity{appIdentity(), selfIdentity(), {Name: "old", Kind: "app", Login: "old[bot]", Former: true}},
		Watches: []config.Watch{
			{Owner: "talkable", Include: []string{"*"}, Identity: appIdentity().Name},
			{Owner: "example", Include: []string{"*"}, Identity: "zhuravel"},
			{Owner: "gone", Include: []string{"*"}, Identity: "old"},
		},
	}
	if env, ok := PollDirEnv(cfg, l, "talkable", "gems"); !ok || env["GH_CONFIG_DIR"] != l.GhConfigDir(appIdentity().Name) {
		t.Errorf("PollDirEnv(talkable/gems) = %v, %v; want the App's dir", env, ok)
	}
	if env, ok := PollDirEnv(cfg, l, "Example", "x"); !ok || env["GH_CONFIG_DIR"] != "/state/gh-self/example" {
		t.Errorf("PollDirEnv(Example/x) = %v, %v; want the gh identity's dir", env, ok)
	}
	for _, owner := range []string{"nobody", "gone"} {
		if env, ok := PollDirEnv(cfg, l, owner, "x"); ok || env != nil {
			t.Errorf("PollDirEnv(%s/x) = %v, %v; want none", owner, env, ok)
		}
	}
	fetchAs := DirFetchAs(cfg, l)
	if env, ok, err := fetchAs(context.Background(), "talkable", "talkable"); !ok || err != nil || env["GH_CONFIG_DIR"] == "" {
		t.Errorf("DirFetchAs = %v, %v, %v", env, ok, err)
	}
}
