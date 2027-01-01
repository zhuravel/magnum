package agents

import (
	"maps"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
)

// The test runners' worker cap ([daemon] test_workers, Deps.TestEnv)
// reaches the env of every pane, the workspace's first and each split, only
// when it is set; a value the pane's env already holds (the pool's, the
// kind's or the role's) wins, and the env a caller passes is never changed.
func TestTheTestWorkerCapReachesThePaneEnvOnlyWhenSet(t *testing.T) {
	e := newEnv(t)
	vitest := func(env map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range env {
			if strings.HasPrefix(k, "VITEST_") {
				out[k] = v
			}
		}
		return out
	}
	base := map[string]string{"WT_BRANCH": "review1"}
	env, err := e.m.PaneEnv(base, e.spec(RoleSimplify))
	if err != nil {
		t.Fatal(err)
	}
	if got := vitest(env); len(got) != 0 {
		t.Fatalf("pane env without the cap holds %v", got)
	}

	e.m.d.TestEnv = config.Daemon{TestWorkers: 2}.TestWorkerEnv()
	ws, err := e.m.EnsureWorkspace(e.ctx, e.pr, "/Users/x/Projects/talkable.review1", base, "talkable#11920", e.coreRoles())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.EnsurePane(e.ctx, e.pr, ws, "/Users/x/Projects/talkable.review1", nil, e.spec(RoleSimplify)); err != nil {
		t.Fatal(err)
	}
	e.h.mu.Lock()
	envs := []map[string]string{e.h.creates[0].Env}
	for _, s := range e.h.splits {
		envs = append(envs, s.Opts.Env)
	}
	e.h.mu.Unlock()
	want := map[string]string{"VITEST_MAX_WORKERS": "2", "VITEST_MAX_THREADS": "2", "VITEST_MAX_FORKS": "2",
		"VITEST_MIN_THREADS": "1", "VITEST_MIN_FORKS": "1"}
	if len(envs) < 2 {
		t.Fatalf("%d panes made, want the workspace's and a split", len(envs))
	}
	for i, env := range envs {
		if got := vitest(env); !maps.Equal(got, want) {
			t.Fatalf("pane %d's env holds %v, want %v", i, got, want)
		}
	}
	if !maps.Equal(base, map[string]string{"WT_BRANCH": "review1"}) {
		t.Fatalf("the caller's env was changed: %v", base)
	}

	own, err := e.m.PaneEnv(map[string]string{"VITEST_MAX_WORKERS": "4"}, e.spec(RoleSimplify))
	if err != nil {
		t.Fatal(err)
	}
	if own["VITEST_MAX_WORKERS"] != "4" || own["VITEST_MAX_THREADS"] != "2" {
		t.Fatalf("a pane env that sets the cap itself = %v, want its 4 kept and the rest added", vitest(own))
	}
}

// On 2026-12-31 an agent linked its scratch copy's node_modules to the
// slot's and ran `pnpm exec` there: pnpm installed first, by itself, and
// wrote links to the copy into the slot's packages, which pointed nowhere
// once the copy was gone. No pane lets pnpm do that, unless the pane's own
// env says so.
func TestNoPaneLetsPnpmInstallBeforeACommand(t *testing.T) {
	e := newEnv(t)
	const key = "pnpm_config_verify_deps_before_run"
	ws, err := e.m.EnsureWorkspace(e.ctx, e.pr, "/Users/x/Projects/talkable.review1", nil, "talkable#11920", e.coreRoles())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.EnsurePane(e.ctx, e.pr, ws, "/Users/x/Projects/talkable.review1", nil, e.spec(RoleSimplify)); err != nil {
		t.Fatal(err)
	}
	e.h.mu.Lock()
	envs := []map[string]string{e.h.creates[0].Env}
	for _, s := range e.h.splits {
		envs = append(envs, s.Opts.Env)
	}
	e.h.mu.Unlock()
	if len(envs) < 2 {
		t.Fatalf("%d panes made, want the workspace's and a split", len(envs))
	}
	for i, env := range envs {
		if env[key] != "false" {
			t.Errorf("pane %d's env has %s = %q, want false", i, key, env[key])
		}
	}
	own, err := e.m.PaneEnv(map[string]string{key: "warn"}, e.spec(RoleSimplify))
	if err != nil {
		t.Fatal(err)
	}
	if own[key] != "warn" {
		t.Errorf("a pane env that sets it itself has %q, want its own value", own[key])
	}
}
