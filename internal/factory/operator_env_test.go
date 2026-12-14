package factory

import (
	"maps"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
)

// operatorEnvConfig is a server's config: the watch of talkable posts and
// polls as an App, and each owner has a gh identity of its own (its
// gh_config_dir), the watch's auto_approve_as naming talkable's.
func operatorEnvConfig(dir string) *config.Config {
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{
		{Name: "reviewer-app", Kind: "app", Login: "reviewer-app[bot]"},
		{Name: "self-other", Kind: "gh", Login: "zhuravel", GHConfigDir: "/gh/other"},
		{Name: "self-talkable", Kind: "gh", Login: "zhuravel", GHConfigDir: dir},
	}
	cfg.Watches = []config.Watch{{Owner: "talkable", Include: []string{"talkable"}, Identity: "reviewer-app",
		PollIdentity: "reviewer-app", AutoApproveAs: "self-talkable"}}
	return cfg
}

// What acts as you in a repository, the panes of the roles without an
// identity of their own, uses the gh config dir of the owner's gh
// identity, GH_HOST pinned and every GitHub token blank. A gh identity
// without gh_config_dir (gh's default login, a Mac's) or none at all
// leaves the env as before: nil.
func TestOperatorPaneEnvIsTheOwnersGhConfigDir(t *testing.T) {
	got := OperatorPaneEnv(operatorEnvConfig("/gh/talkable"), "talkable/talkable")
	want := map[string]string{"GH_CONFIG_DIR": "/gh/talkable", "GH_HOST": "github.com", "GH_TOKEN": "", "GITHUB_TOKEN": "",
		"GITHUB_PERSONAL_ACCESS_TOKEN": "", "GH_ENTERPRISE_TOKEN": "", "GITHUB_ENTERPRISE_TOKEN": ""}
	if !maps.Equal(got, want) {
		t.Fatalf("OperatorPaneEnv = %v, want %v", got, want)
	}
	for name, tc := range map[string]struct {
		cfg  *config.Config
		repo string
	}{
		"gh's default login":                 {operatorEnvConfig(""), "talkable/talkable"},
		"an owner no gh identity is tied to": {operatorEnvConfig("/gh/talkable"), "stranger/app"},
		"no gh identity":                     {config.Defaults(), "talkable/talkable"},
	} {
		if env := OperatorPaneEnv(tc.cfg, tc.repo); env != nil {
			t.Errorf("%s: OperatorPaneEnv = %v, want nil (the env as before)", name, env)
		}
	}
}

// The overlap's PR reads run as you: with the owner's gh identity's own
// gh config dir on a server, gh reads that dir with the GitHub tokens
// blank, never gh's default login, which is empty there.
func TestTheOverlapReadsAsTheOwnersGhIdentity(t *testing.T) {
	r := newIntakeRig(t)
	task := r.mustStart("PR-12345")
	op := operatorEnvConfig("/gh/talkable")
	r.cfg.Identities, r.cfg.Watches = op.Identities, op.Watches
	r.run.Rules = []execx.Rule{
		{Prefix: []string{"git", "log"}, Result: execx.Result{}},
		{Prefix: []string{"gh", "pr", "list"}, Result: execx.Result{Stdout: []byte(`[]`)}},
	}
	before := len(r.run.CallsWithPrefix("gh", "pr", "list")) // the start's own overlap, under the config before
	if _, err := r.e.Overlap(r.ctx, task, []string{"app/models/credit.rb"}); err != nil {
		t.Fatal(err)
	}
	calls := r.run.CallsWithPrefix("gh", "pr", "list")[before:]
	if len(calls) == 0 {
		t.Fatal("no gh pr list")
	}
	for _, c := range calls {
		if c.Env["GH_CONFIG_DIR"] != "/gh/talkable" || c.Env["GH_HOST"] != "github.com" || c.Env["GH_TOKEN"] != "" {
			t.Errorf("gh %q: env %v, want talkable's gh config dir, github.com and no token", c.Args, c.Env)
		}
		if _, ok := c.Env["GH_TOKEN"]; !ok {
			t.Errorf("gh %q: env %v leaves GH_TOKEN to the daemon's environment", c.Args, c.Env)
		}
	}
}
