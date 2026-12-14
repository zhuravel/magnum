package factory

import (
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// With [factory] push_as, the publish pushes the task's branch, and reads
// the remote branch before it, as that App: its gh config dir (the
// identities' PushEnv, which keeps its token fresh), none of the daemon's
// GitHub tokens. The PR still opens as you, in your gh config dir.
func TestThePublishPushesAsTheAppPushAsNames(t *testing.T) {
	storetest.Serial(t)
	ghDir := t.TempDir()
	t.Setenv("GH_CONFIG_DIR", ghDir)
	for _, k := range ghTokens {
		t.Setenv(k, "a-token-of-the-daemon")
	}
	r := newReadyRig(t)
	r.cfg.Identities = append(r.cfg.Identities, config.Identity{Name: "fixer", Kind: "app", Login: "fixer[bot]"})
	r.cfg.Factory.PushAs = "fixer"
	r.e.d.Pushes = &fakePushes{}
	var mu sync.Mutex
	var seen []execx.Cmd
	r.seenGit = func(c execx.Cmd) {
		if slices.Contains(c.Args, "push") || slices.Contains(c.Args, "ls-remote") {
			mu.Lock()
			seen = append(seen, c)
			mu.Unlock()
		}
	}
	task, _ := r.toCard("PR-12376")
	if q := r.decideOn(task.ID, r.card(task.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("push request %s: %q", q.State, q.Result)
	}
	if got := r.published(task.ID); got.State != registry.TaskPublished {
		t.Fatalf("task %s waits %q", got.State, got.WaitsWhat)
	}
	mu.Lock()
	defer mu.Unlock()
	var pushes, reads int
	for _, c := range seen {
		what := "git " + strings.Join(c.Args, " ")
		if c.Env["GH_CONFIG_DIR"] != "/state/gh/fixer" {
			t.Errorf("%s runs with GH_CONFIG_DIR %q, want the App's", what, c.Env["GH_CONFIG_DIR"])
		}
		for _, k := range ghTokens {
			if !slices.Contains(c.Unset, k) {
				t.Errorf("%s keeps %s of the daemon's environment", what, k)
			}
		}
		switch {
		case slices.Contains(c.Args, "push"):
			pushes++
		default:
			reads++
		}
	}
	if pushes == 0 || reads == 0 {
		t.Fatalf("git ran %d pushes and %d reads of the remote branch, want the publish's", pushes, reads)
	}

	run := &ghRunner{answer: func(execx.Cmd) string { return "https://github.com/example/shop/pull/4501\n" }}
	if _, err := NewGitHub(r.cfg, run).CreatePR(r.ctx, "example/shop", "master", task.Branch, "t", "/f"); err != nil {
		t.Fatal(err)
	}
	if got := run.cmds[0].Env["GH_CONFIG_DIR"]; got != ghDir {
		t.Errorf("gh pr create runs in %q, want your gh config dir %s", got, ghDir)
	}
}

// A push_as the daemon cannot push as (no identities wired) fails the
// publish before anything is pushed or opened.
func TestAPushAsWithoutIdentitiesPushesNothing(t *testing.T) {
	r := newReadyRig(t)
	r.cfg.Factory.PushAs = "fixer"
	r.e.d.Pushes = nil
	if _, err := r.e.pushGit(r.ctx, "example/shop", nil); err == nil || !strings.Contains(err.Error(), "push_as names fixer") {
		t.Fatalf("pushGit = %v, want push_as named", err)
	}
}

// The App's push reaches a github.com origin over HTTPS, gh its only
// helper, even where your own git keeps an SSH origin as it is
// (HTTPSFetch off): over SSH it would push with your key, not as the App.
func TestAPushAsPushGoesOverHTTPSWhateverFormOriginHas(t *testing.T) {
	r := newReadyRig(t)
	r.cfg.Factory.PushAs = "fixer"
	r.e.d.Pushes = &fakePushes{}
	own := gitx.New(r.e.run)
	push, err := r.e.pushGit(r.ctx, "example/shop", own)
	if err != nil {
		t.Fatal(err)
	}
	if !push.HTTPSFetch || own.HTTPSFetch {
		t.Errorf("push HTTPSFetch %v (own %v), want the App's push over HTTPS", push.HTTPSFetch, own.HTTPSFetch)
	}
}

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

// A publish whose gh acts as another login says where to log in: in the
// gh identity's own gh_config_dir when it has one, else with a switch of
// gh's default login, as before.
func TestAWrongLoginAtThePublishNamesTheGhIdentitysDir(t *testing.T) {
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{{Name: "self", Kind: "gh", Login: "zhuravel", GHConfigDir: "/state/gh-self/example"}}
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"*"}, Identity: "self"}}
	got := activeLoginWrong(cfg, "example/shop", "alice", "zhuravel")
	if !strings.Contains(got, "gh acts as alice in /state/gh-self/example") ||
		!strings.Contains(got, "GH_CONFIG_DIR=/state/gh-self/example gh auth login --hostname github.com --with-token") {
		t.Errorf("wait = %q", got)
	}
	cfg.Identities[0].GHConfigDir = ""
	if got := activeLoginWrong(cfg, "example/shop", "alice", "zhuravel"); !strings.Contains(got, "gh auth switch --hostname github.com --user zhuravel") {
		t.Errorf("wait without a dir = %q", got)
	}
}
