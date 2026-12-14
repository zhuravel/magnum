package factory

import (
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
)

// A gh identity with gh_config_dir opens the factory's PRs, and reads as
// you, in that dir, whatever GH_CONFIG_DIR the daemon's environment holds:
// on a server each owner's fine-grained token sits in a dir of its own.
func TestTheFactoryOpensThePRInTheGhIdentitysOwnDir(t *testing.T) {
	t.Setenv("GH_CONFIG_DIR", "/the/daemons/dir")
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{{Name: "self", Kind: "gh", Login: "alice", GHConfigDir: "/state/gh-self/example"}}
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"*"}, Identity: "self"}}
	run := &ghRunner{answer: func(execx.Cmd) string { return "https://github.com/example/shop/pull/4501\n" }}
	if _, err := NewGitHub(cfg, run).CreatePR(t.Context(), "example/shop", "master", "b", "t", "/f"); err != nil {
		t.Fatal(err)
	}
	if got := run.cmds[0].Env["GH_CONFIG_DIR"]; got != "/state/gh-self/example" {
		t.Errorf("gh pr create runs in %q, want the identity's gh_config_dir", got)
	}
	env, err := OperatorReadEnv(t.Context(), cfg.Identities[0], run)
	if err != nil || env["GH_CONFIG_DIR"] != "/state/gh-self/example" || env["GH_TOKEN"] != "" {
		t.Errorf("OperatorReadEnv = %v, %v; want the identity's dir, no token", env, err)
	}
}
