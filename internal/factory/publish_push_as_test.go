package factory

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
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
// gh identity's own gh_config_dir when it has one, with --insecure-storage
// (on macOS gh keeps a keyring token per host and user, not per config dir,
// so a login without it can replace the default login's token), else with a
// switch of gh's default login, as before.
func TestAWrongLoginAtThePublishNamesTheGhIdentitysDir(t *testing.T) {
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{{Name: "self", Kind: "gh", Login: "zhuravel", GHConfigDir: "/state/gh-self/example"}}
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"*"}, Identity: "self"}}
	got := activeLoginWrong(cfg, "example/shop", "alice", "zhuravel")
	if !strings.Contains(got, "gh acts as alice in /state/gh-self/example") ||
		!strings.Contains(got, "GH_CONFIG_DIR=/state/gh-self/example gh auth login --hostname github.com --with-token --insecure-storage") {
		t.Errorf("wait = %q", got)
	}
	cfg.Identities[0].GHConfigDir = ""
	if got := activeLoginWrong(cfg, "example/shop", "alice", "zhuravel"); !strings.Contains(got, "gh auth switch --hostname github.com --user zhuravel") {
		t.Errorf("wait without a dir = %q", got)
	}
}

// countingMint is the identities' PushEnv that counts the tokens it mints
// and, with err set, fails to mint any.
type countingMint struct {
	fakePushes
	mintMu sync.Mutex
	mints  int
	err    error
}

func (p *countingMint) PushEnv(ctx context.Context, name string) (map[string]string, error) {
	p.mintMu.Lock()
	p.mints++
	err := p.err
	p.mintMu.Unlock()
	if err != nil {
		return nil, err
	}
	return p.fakePushes.PushEnv(ctx, name)
}

func (p *countingMint) minted() int {
	p.mintMu.Lock()
	defer p.mintMu.Unlock()
	return p.mints
}

// pushAsFixer has the publish push as the App "fixer" ([factory] push_as),
// whose PushEnv is the returned fake's.
func (r *readyRig) pushAsFixer() *countingMint {
	r.t.Helper()
	r.cfg.Identities = append(r.cfg.Identities, config.Identity{Name: "fixer", Kind: "app", Login: "fixer[bot]"})
	r.cfg.Factory.PushAs = "fixer"
	p := &countingMint{}
	r.e.d.Pushes = p
	return p
}

// workflowsCard takes a bug task to a ready card whose change also adds a
// workflow file: the task and its head.
func (r *readyRig) workflowsCard(key string) (registry.Task, string) {
	r.t.Helper()
	task := r.codingTask(key, "bug")
	head := r.toCardWith(task, "app/credit.rb\n- .github/workflows/", map[string]string{
		"app/credit.rb":                     strings.Replace(creditRB, "    0\n", "    10\n", 1),
		"spec/models/credit_points_spec.rb": "expect: 10 in app/credit.rb\n",
		".github/workflows/ci.yml":          "name: ci\non: push\n",
	}, "spec/models/credit_points_spec.rb")
	return r.reload(task.ID), head
}

// pushCounter counts the pushes git runs from now on (a read of seenGit).
func (r *readyRig) pushCounter() func() int {
	var mu sync.Mutex
	var n int
	r.seenGit = func(c execx.Cmd) {
		if slices.Contains(c.Args, "push") {
			mu.Lock()
			n++
			mu.Unlock()
		}
	}
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// GitHub refuses the push of a commit that changes a workflow file unless
// the token has the Workflows permission, and an App's token for the
// publish's push never has it. So a publish that pushes as the push_as App a
// branch that changes .github/workflows/ pushes nothing and says so at once,
// naming the App and the permission, not as a generic failure N times over.
func TestAPushAsPublishThatChangesWorkflowsWaitsForTheWorkflowsPermission(t *testing.T) {
	r := newReadyRig(t)
	app := r.pushAsFixer()
	pushes := r.pushCounter()
	task, _ := r.workflowsCard("PR-12380")
	if q := r.decideOn(task.ID, r.card(task.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("push request %s: %q", q.State, q.Result)
	}
	got := r.published(task.ID)
	if got.State != registry.TaskNeedsYou {
		t.Fatalf("task %s at %s waits %q, want you at once", got.State, got.Stage, got.WaitsWhat)
	}
	for _, want := range []string{"fixer[bot]", fixwork.NeedsWorkflowsWords, ".github/workflows/ci.yml", "push_as", "yourself"} {
		if !strings.Contains(got.WaitsWhat, want) {
			t.Errorf("the wait %q lacks %q", got.WaitsWhat, want)
		}
	}
	if strings.Contains(got.WaitsWhat, "failed") {
		t.Errorf("the wait %q is the generic failure of a publish", got.WaitsWhat)
	}
	r.movedBy(task.ID, becauseSetup)
	if pushes() != 0 || r.remoteHead(task.Branch) != "" || len(r.gh.createCalls()) != 0 {
		t.Errorf("%d pushes, remote %q, %d PRs opened; want nothing pushed or opened", pushes(), r.remoteHead(task.Branch), len(r.gh.createCalls()))
	}
	if app.minted() > 1 {
		t.Errorf("the App's token was minted %d times for one try, want at most 1", app.minted())
	}
}

// A workflow change that reaches the branch through a merge of its base
// is in the push too: GitHub compares a merge commit with its first
// parent, so the push_as App's push of a branch that merged a base whose
// workflows moved is refused as well, though the branch's own diff against
// the base leaves them alone. The publish waits, as for its own change.
func TestAPushAsPublishOfAMergedBaseThatChangedWorkflowsWaits(t *testing.T) {
	r := newReadyRig(t)
	r.pushAsFixer()
	pushes := r.pushCounter()
	task := r.codingTask("PR-12384", "bug")
	r.taskFile(task.ID, reportFile, planReport("app/credit.rb", "spec/models/"))
	r.taskFile(task.ID, acceptanceFile, acceptanceJSON)
	r.startStage(task)
	// The writer merges the base, whose workflow moved, then commits.
	r.moveMaster(".github/workflows/ci.yml", "name: ci\non: push\n")
	r.git(r.copyDir, "fetch", "--quiet", "origin")
	r.git(r.copyDir, "merge", "--quiet", "--no-ff", "--no-edit", "origin/master")
	r.commit(task.JiraKey+" its change", map[string]string{
		"app/credit.rb":                     strings.Replace(creditRB, "    0\n", "    10\n", 1),
		"spec/models/credit_points_spec.rb": "expect: 10 in app/credit.rb\n",
	})
	r.taskFile(task.ID, proofFile, `{"specs": ["spec/models/credit_points_spec.rb"]}`)
	r.ended(task, "fx-writer")
	r.toBody(task)
	if got := r.reload(task.ID); got.Stage != "ready" || got.State != registry.TaskNeedsYou {
		t.Fatalf("%s at %s waits %q, want its ready card", got.State, got.Stage, got.WaitsWhat)
	}
	if q := r.decideOn(task.ID, r.card(task.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("push request %s: %q", q.State, q.Result)
	}
	got := r.published(task.ID)
	if got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, ".github/workflows/ci.yml") ||
		!strings.Contains(got.WaitsWhat, fixwork.NeedsWorkflowsWords) {
		t.Fatalf("task %s at %s waits %q, want the Workflows wait naming ci.yml", got.State, got.Stage, got.WaitsWhat)
	}
	if pushes() != 0 || r.remoteHead(task.Branch) != "" {
		t.Errorf("%d pushes, remote %q; want nothing pushed", pushes(), r.remoteHead(task.Branch))
	}
}

// Without push_as the publish pushes as you, who may push workflow files:
// nothing of the check applies.
func TestAPublishWithoutPushAsPushesAChangeToWorkflowsAsYouDo(t *testing.T) {
	r := newReadyRig(t)
	task, head := r.workflowsCard("PR-12381")
	if q := r.decideOn(task.ID, r.card(task.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("push request %s: %q", q.State, q.Result)
	}
	if got := r.published(task.ID); got.State != registry.TaskPublished || r.remoteHead(task.Branch) != head {
		t.Fatalf("task %s waits %q; remote %q, want it published at %s", got.State, got.WaitsWhat, r.remoteHead(task.Branch), head)
	}
}

// A publish with push_as of a change to workflows goes on once you pushed
// the branch yourself, as the wait says: the branch at the approved head on
// origin needs no push, so no App's permission, and the PR opens as you.
func TestAPushAsPublishOfWorkflowsGoesOnOnceYouPushedTheBranch(t *testing.T) {
	r := newReadyRig(t)
	r.pushAsFixer()
	task, head := r.workflowsCard("PR-12382")
	if q := r.decideOn(task.ID, r.card(task.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("push request %s: %q", q.State, q.Result)
	}
	if got := r.published(task.ID); got.State != registry.TaskNeedsYou {
		t.Fatalf("task %s waits %q, want the Workflows wait first", got.State, got.WaitsWhat)
	}
	r.git(r.copyDir, "push", "--quiet", r.origin, head+":refs/heads/"+task.Branch)
	pushes := r.pushCounter()
	r.retryAnswer(task.ID)
	if got := r.published(task.ID); got.State != registry.TaskPublished || len(r.gh.createCalls()) != 1 || pushes() != 0 {
		t.Fatalf("task %s waits %q; %d PRs opened, %d pushes by the factory; want it published with the branch as you pushed it",
			got.State, got.WaitsWhat, len(r.gh.createCalls()), pushes())
	}
}

// A publish whose effect ended ok finishes the task without minting the
// push_as App's token: a mint that fails (GitHub's installation tokens)
// holds back nothing the publish already did.
func TestAPublishCutAfterItsEffectEndedFinishesEvenWhenThePushAppsMintFails(t *testing.T) {
	r := newReadyRig(t)
	app := r.pushAsFixer()
	app.err = errors.New("the App has no installation on example/shop")
	task, head := r.toCard("PR-12383")
	r.pushHeld(task.ID)()
	key := publishKey(task.ID, head)
	if _, _, err := r.reg.BeginEffect(r.ctx, key, "publish", task.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: task.ID, Repo: "example/shop", Number: 4521, Branch: task.Branch, OpenedHead: head,
		ApprovedHead: head}); err != nil {
		t.Fatal(err)
	}
	if err := r.reg.EndEffect(r.ctx, key, registry.EffectOK, "https://github.com/example/shop/pull/4521"); err != nil {
		t.Fatal(err)
	}
	r.restart()
	app.mintMu.Lock()
	app.mints = 0 // what the drain's held tries minted before the cut does not count
	app.mintMu.Unlock()
	got := r.published(task.ID)
	if got.State != registry.TaskPublished || got.PRNumber != 4521 || app.minted() != 0 {
		t.Fatalf("task %s waits %q, PR %d; %d tokens minted; want it published and none minted", got.State, got.WaitsWhat, got.PRNumber, app.minted())
	}
}

// A publish that a drain holds (beginEffect refuses while the daemon
// drains) mints no token: the effect is not begun, so no push is due.
func TestAPublishHeldByADrainMintsNoPushAppToken(t *testing.T) {
	r := newReadyRig(t)
	app := r.pushAsFixer()
	task, _ := r.toCard("PR-12384")
	r.pushHeld(task.ID)
	if app.minted() != 0 {
		t.Fatalf("the App's token was minted %d times while the drain held the publish, want none", app.minted())
	}
}

// A push_as App whose token cannot be minted fails the publish's effect like
// any other failure of a try (begun, then failed, nothing pushed), and the
// stage's own count of failed passes ends it needing you with the cause, as
// it did before the effect began first.
func TestAPushAsPublishWhoseTokenCannotBeMintedFailsItsEffectAndNeedsYou(t *testing.T) {
	r := newReadyRig(t)
	app := r.pushAsFixer()
	app.err = errors.New("the App has no installation on example/shop")
	pushes := r.pushCounter()
	task, head := r.toCard("PR-12385")
	if q := r.decideOn(task.ID, r.card(task.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("push request %s: %q", q.State, q.Result)
	}
	for range 12 {
		if r.reload(task.ID).State == registry.TaskNeedsYou {
			break
		}
		r.clock.Add(2 * time.Minute)
		r.tick()
	}
	got := r.reload(task.ID)
	eff, err := r.reg.EffectByKey(r.ctx, publishKey(task.ID, head))
	if got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, "the token of fixer") ||
		!strings.Contains(got.WaitsWhat, "the App has no installation") || err != nil || eff.State != registry.EffectFail ||
		!strings.Contains(eff.Result, "the App has no installation") {
		t.Fatalf("task %s waits %q; effect %+v (%v); want you with the cause, the publish's effect failed with it", got.State, got.WaitsWhat, eff, err)
	}
	if pushes() != 0 || r.remoteHead(task.Branch) != "" || app.minted() == 0 {
		t.Errorf("%d pushes, remote %q, %d mints; want nothing pushed, the mint tried", pushes(), r.remoteHead(task.Branch), app.minted())
	}
}
