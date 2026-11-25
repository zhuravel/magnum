package cli

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/dblock"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The factory daemon runs the copies' setup, reset and precheck commands
// itself, so it needs the login shell's PATH as the review daemon does:
// under launchd's PATH alone, talkable's test setup found no DBngin
// redis-server and every copy's setup failed.
func TestTheFactoryDaemonTakesItsPATHFromTheLoginShell(t *testing.T) {
	st := newShellPATHTest(t, "echo '/usr/bin:/Applications/DBngin.app/redis-7.2.4/bin:/bin'")
	c := &Context{Version: "test", Layout: paths.Layout{Home: t.TempDir()}, Config: st.cfg, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	storetest.Seed(t, c.Layout.FactoryAgentsDB())
	registrytest.Seed(t, c.Layout.FactoryDB())

	d, err := startFactoryDaemon(context.Background(), c, slog.LevelInfo)
	if err != nil {
		t.Fatalf("the factory daemon does not start: %v", err)
	}
	d.Close()

	if want := launchdTestPATH + ":/Applications/DBngin.app/redis-7.2.4/bin"; st.env["PATH"] != want {
		t.Fatalf("PATH = %s\nwant   %s", st.env["PATH"], want)
	}
	log, err := os.ReadFile(c.Layout.FactoryLog())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "PATH from zsh: 1 directory added") {
		t.Fatalf("factory.log does not say what the shell added:\n%s", log)
	}
}

// The factory daemon runs rubocop in its copies, which crashes on
// "invalid byte sequence in US-ASCII" without a locale: under launchd's
// environment, which names none, it sets LANG=en_US.UTF-8 and says so.
func TestTheFactoryDaemonSetsAUTF8LocaleWhenLaunchdGivesNone(t *testing.T) {
	st := newShellPATHTest(t, "echo '/usr/bin:/bin'")
	st.cfg.Daemon.ShellPath = false
	c := &Context{Version: "test", Layout: paths.Layout{Home: t.TempDir()}, Config: st.cfg, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	storetest.Seed(t, c.Layout.FactoryAgentsDB())
	registrytest.Seed(t, c.Layout.FactoryDB())

	d, err := startFactoryDaemon(context.Background(), c, slog.LevelInfo)
	if err != nil {
		t.Fatalf("the factory daemon does not start: %v", err)
	}
	d.Close()

	if st.env["LANG"] != "en_US.UTF-8" {
		t.Fatalf("LANG = %q, want en_US.UTF-8", st.env["LANG"])
	}
	log, err := os.ReadFile(c.Layout.FactoryLog())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "LANG=en_US.UTF-8") {
		t.Fatalf("factory.log does not say it set the locale:\n%s", log)
	}
}

// The factory daemon records the PATH it runs with, in its agents store,
// once its environment is ready: launchd's, with the login shell's
// directories under [daemon] shell_path, or launchd's alone with the key
// off. `magnum doctor` weighs a missing redis-cli against it instead of
// rebuilding it from today's configuration, which a daemon started before a
// change of the key, or whose shell did not answer, does not share (C3 of
// T3b's third check). The log never names the directories.
func TestTheFactoryDaemonRecordsThePATHItRunsWith(t *testing.T) {
	for _, tc := range []struct {
		name      string
		shellPath bool
		want      string
	}{
		{"with the login shell's directories", true, launchdTestPATH + ":/Applications/DBngin.app/redis-7.2.4/bin"},
		{"with shell_path off", false, launchdTestPATH},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newShellPATHTest(t, "echo '/usr/bin:/Applications/DBngin.app/redis-7.2.4/bin:/bin'")
			st.cfg.Daemon.ShellPath = tc.shellPath
			c := &Context{Version: "test", Layout: paths.Layout{Home: t.TempDir()}, Config: st.cfg, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
			storetest.Seed(t, c.Layout.FactoryAgentsDB())
			registrytest.Seed(t, c.Layout.FactoryDB())

			d, err := startFactoryDaemon(context.Background(), c, slog.LevelInfo)
			if err != nil {
				t.Fatalf("the factory daemon does not start: %v", err)
			}
			d.Close()

			got, ok := readFactoryDaemonPATH(context.Background(), c.Layout.FactoryAgentsDB())
			if !ok || got.PID != os.Getpid() || got.Path != tc.want {
				t.Fatalf("the recorded PATH = %+v (found %v), want pid %d and PATH %s", got, ok, os.Getpid(), tc.want)
			}
			log, err := os.ReadFile(c.Layout.FactoryLog())
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(log), "DBngin") {
				t.Fatalf("factory.log names a directory of the PATH:\n%s", log)
			}
		})
	}
}

// The factory's clone step names the factory in the clone's lock (P3-2 of
// manualclone's review): a clone the copies' slot manager runs (a fix
// claim's, slots.TryClone) holds the path's lock in magnum's state
// directory as "the factory", the holder a clone step of magnum's that finds
// it held names, and a second claim of the factory's says "the factory
// clones …", never magnum. Mutant: CloneBy left out of factoryCopySlots (the
// lock names magnum).
func TestTheFactorysCopiesCloneUnderALockThatNamesTheFactory(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	root := filepath.Join(t.TempDir(), "clones")
	clone := filepath.Join(root, "shop")
	var holder dblock.Holder
	var held bool
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"git", "-c", "credential.helper="}, Fn: func(c execx.Cmd) (execx.Result, error) {
		holder, held = dblock.ReadHolder(l.CloneLock(clone)) // while git clones
		return execx.Result{}, os.MkdirAll(filepath.Join(c.Args[len(c.Args)-1], ".git"), 0o755)
	}}}}
	d := &factoryDaemon{Log: slog.New(slog.DiscardHandler)}
	sm := factoryCopySlots(config.Defaults(), l, d, run, gitx.New(run), nil, nil)
	watch := config.Watch{Owner: "example", Include: []string{"shop"}, CloneRoot: root}
	if err := sm.TryClone(t.Context(), watch, "example/shop", clone); err != nil {
		t.Fatalf("the copies' clone: %v", err)
	}
	if n := len(run.CallsWithPrefix("git", "-c", "credential.helper=")); n != 1 || !gitx.IsRepo(clone) {
		t.Fatalf("%d clones, the clone in place %v: want one", n, gitx.IsRepo(clone))
	}
	if !held || holder.Role != factory.CloneBy || holder.Command != "clone example/shop into "+clone {
		t.Fatalf("the clone's lock named %+v (read %v) while git cloned, want %q", holder, held, factory.CloneBy)
	}
}

// The factory's copies ask the daemon's check of the machine's services
// before a release breaks a copy whose reload failed twice (P3-6 of dbdown's
// review): the copies' slot manager answers a down MySQL for a copy of a
// repository with databases, as the review slots' does, so a copy whose
// reload fails in the first minute of an outage breaks nothing (the slots'
// TestAReleaseWhoseReloadFailsWhileAServiceIsDownBreaksNothing). Mutant:
// ServiceDown left out of factoryCopySlots (the copy breaks).
func TestTheFactorysCopiesAskTheCheckBeforeTheyBreakACopy(t *testing.T) {
	cfg := config.Defaults()
	shop := config.FactoryRepo{Repo: "example/shop", CopyName: "factory{n}", MaxCopies: 1, Databases: []string{"shop_{env}"}}
	cfg.Factory.Repos = append(cfg.Factory.Repos, shop)
	refused := func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("dial tcp 127.0.0.1:3306: connect: connection refused")
	}
	run := &execx.Fake{}
	d := &factoryDaemon{Log: slog.New(slog.DiscardHandler)}
	sm := factoryCopySlots(cfg, paths.Layout{Home: t.TempDir()}, d, run, gitx.New(run), nil, services.New(refused, "", nil))
	if got := sm.ServiceDown(t.Context(), shop.Pool()); got != "MySQL on 127.0.0.1:3306 refuses" {
		t.Fatalf("the copies' manager says %q of a copy whose MySQL refuses, want the service", got)
	}
	if got := factoryCopySlots(cfg, paths.Layout{Home: t.TempDir()}, d, run, gitx.New(run), nil, nil).ServiceDown(t.Context(), shop.Pool()); got != "" {
		t.Fatalf("with no check the copies' manager says %q, want nothing asked", got)
	}
}

// The factory's copies ask the check for the services their repository
// needs (services.ForFactoryRepo, its two blocks' union), not for those the
// Pool their slot manager is handed infers (config.FactoryRepo.Pool, which
// knows the factory block alone): a copy of a repository whose [[pool]]
// alone lists postgres, and whose [[factory.repo]] needs nothing by itself,
// answers a Postgres that refuses, so a reload that fails twice in the first
// minute of an outage breaks no copy, as README says the pool's line alone
// is enough. Mutant: the copies ask PoolsDown (nothing is down for them).
func TestTheFactorysCopiesAskForThePostgresTheirRepositorysPoolLists(t *testing.T) {
	cfg := config.Defaults()
	app := config.FactoryRepo{Repo: "example/app", CopyName: "app-factory{n}", MaxCopies: 1}
	cfg.Factory.Repos = append(cfg.Factory.Repos, app)
	cfg.Pools = append(cfg.Pools, config.Pool{Repo: "example/app", SlotName: "app-review{n}", Max: 1, Services: []string{config.ServicePostgres}})
	refused := func(_ context.Context, _, addr string) (net.Conn, error) {
		return nil, errors.New("dial tcp " + addr + ": connect: connection refused")
	}
	run := &execx.Fake{}
	d := &factoryDaemon{Log: slog.New(slog.DiscardHandler)}
	sm := factoryCopySlots(cfg, paths.Layout{Home: t.TempDir()}, d, run, gitx.New(run), nil, services.New(refused, "", nil))
	if got := sm.ServiceDown(t.Context(), app.Pool()); got != "Postgres on 127.0.0.1:5432 refuses" {
		t.Fatalf("the copies' manager says %q of a copy whose repository's pool lists a Postgres that refuses, want it", got)
	}
}
