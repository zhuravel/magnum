package cli

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// notFound is how execx reports a program that is on no PATH.
func notFound(name string) error {
	return &execx.RunError{Cmd: execx.Cmd{Name: name}, Err: &exec.Error{Name: name, Err: exec.ErrNotFound}}
}

// toolsDeps is doctor's deps with fake answers for prefix: a Result, or an
// error when the value is one.
func toolsDeps(cfg *config.Config, rules ...execx.Rule) (doctorDeps, *execx.Fake) {
	if cfg == nil {
		cfg = &config.Config{}
	}
	f := &execx.Fake{Rules: rules}
	return doctorDeps{Config: cfg, Run: f, Getenv: func(string) string { return "" }}, f
}

func out(s string) execx.Result { return execx.Result{Stdout: []byte(s)} }

// git and gh are checked against the oldest versions magnum's features
// need: git 2.40 (`merge-tree --write-tree --merge-base`) fails below, 2.51 (the staging
// hand-off's cat-file %(objectmode)) warns below while a repository has a
// staging env, gh 2.17.0 (`gh auth token`) fails below; a missing one fails.
func TestDoctorChecksGitAndGHAgainstTheVersionsMagnumNeeds(t *testing.T) {
	staging := &config.Config{Factory: config.Factory{Repos: []config.FactoryRepo{{Repo: "example/app",
		Staging: []config.FactoryStaging{{Name: "void", Branch: "staging-void"}}}}}}
	for _, tc := range []struct {
		name, check string
		cfg         *config.Config
		rule        execx.Rule
		status      string
		words       string
	}{
		{"git new enough", "tool git", nil, execx.Rule{Prefix: []string{"git", "version"}, Result: out("git version 2.47.1\n")}, doctorPass, "git 2.47.1 (magnum needs 2.40"},
		{"git too old", "tool git", nil, execx.Rule{Prefix: []string{"git", "version"}, Result: out("git version 2.39.5 (Apple Git-154)\n")}, doctorFail, "older than 2.40"},
		{"git missing", "tool git", nil, execx.Rule{Prefix: []string{"git", "version"}, Err: notFound("git")}, doctorFail, "git does not run"},
		{"git too old for the hand-off", "tool git", staging, execx.Rule{Prefix: []string{"git", "version"}, Result: out("git version 2.47.1\n")}, doctorWarn, "needs 2.51"},
		{"git for the hand-off", "tool git", staging, execx.Rule{Prefix: []string{"git", "version"}, Result: out("git version 2.52.0\n")}, doctorPass, "the staging hand-off 2.51"},
		{"gh new enough", "tool gh", nil, execx.Rule{Prefix: []string{"gh", "--version"}, Result: out("gh version 2.83.1 (2026-11-20)\nhttps://github.com/cli/cli\n")}, doctorPass, "gh 2.83.1"},
		{"gh too old", "tool gh", nil, execx.Rule{Prefix: []string{"gh", "--version"}, Result: out("gh version 2.14.7 (2022-08-25)\n")}, doctorFail, "`gh auth token`"},
		{"gh missing", "tool gh", nil, execx.Rule{Prefix: []string{"gh", "--version"}, Err: notFound("gh")}, doctorFail, "gh does not run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := toolsDeps(tc.cfg, tc.rule)
			var cs []doctorCheck
			if tc.check == "tool git" {
				cs = doctorGitTool(t.Context(), d)
			} else {
				cs = doctorGHTool(t.Context(), d)
			}
			c := doctorByName(cs)[tc.check]
			if c.Status != tc.status || !strings.Contains(c.Detail, tc.words) {
				t.Fatalf("%s = %+v, want %s with %q", tc.check, c, tc.status, tc.words)
			}
			if c.Status != doctorPass && c.Fix == "" {
				t.Fatalf("%s = %+v, want a fix", tc.check, c)
			}
		})
	}
}

// clauth is checked where it runs: on PATH it passes with its version, off
// PATH it is a SKIP, unless a kind the roles use is clauth, which then fails.
func TestDoctorChecksClauthWhereItRunsOrAKindNamesIt(t *testing.T) {
	_, fx, _, _ := doctorFixture(t)
	check := func(rule execx.Rule, kind string) doctorCheck {
		t.Helper()
		d := fx
		cfg := *fx.Config
		if kind != "" {
			cfg.Kinds = map[string]config.Kind{kind: fx.Config.Kinds["codex"]}
			cfg.Roles = append([]config.Role(nil), cfg.Roles...)
			cfg.Roles[0].Kind = kind
		}
		d.Config = &cfg
		d.Run = &execx.Fake{Rules: []execx.Rule{rule}}
		return doctorByName(doctorClauth(t.Context(), d))["tool clauth"]
	}
	missing := execx.Rule{Prefix: []string{"clauth"}, Err: notFound("clauth")}
	if c := check(execx.Rule{Prefix: []string{"clauth", "--version"}, Result: out("clauth 0.18.2\n")}, ""); c.Status != doctorPass ||
		!strings.Contains(c.Detail, "clauth 0.18.2 is on PATH") {
		t.Errorf("clauth on PATH = %+v, want a PASS with its version", c)
	}
	if c := check(missing, ""); c.Status != doctorSkip {
		t.Errorf("no clauth, none named = %+v, want a SKIP", c)
	}
	if c := check(missing, "clauth"); c.Status != doctorFail || !strings.Contains(c.Detail, "[kinds.clauth]") || c.Fix == "" {
		t.Errorf("a kind named clauth, not on PATH = %+v, want a FAIL naming the kind", c)
	}
}

// mise's version is checked wherever something uses it (a pool here): a
// FAIL when it does not run; nothing using it is a SKIP.
func TestDoctorChecksMiseWhereSomethingUsesIt(t *testing.T) {
	pool := &config.Config{Pools: []config.Pool{{Repo: "example/app"}}}
	d, f := toolsDeps(pool, execx.Rule{Prefix: []string{"mise", "--version"}, Result: out("2026.12.1 macos-arm64 (2026-12-10)\n")})
	if c := doctorByName(doctorMiseTool(t.Context(), d))["tool mise"]; c.Status != doctorPass || !strings.Contains(c.Detail, "mise 2026.12.1 (pool slots") {
		t.Errorf("mise with a pool = %+v", c)
	}
	if calls := f.CallsWithPrefix("mise"); len(calls) != 1 || calls[0].Env["MISE_OFFLINE"] != "1" {
		t.Errorf("mise ran as %+v, want MISE_OFFLINE=1: doctor reaches no network through mise", calls)
	}
	d, _ = toolsDeps(pool, execx.Rule{Prefix: []string{"mise"}, Err: notFound("mise")})
	if c := doctorByName(doctorMiseTool(t.Context(), d))["tool mise"]; c.Status != doctorFail || !strings.Contains(c.Fix, "install mise") {
		t.Errorf("no mise with a pool = %+v, want a FAIL", c)
	}
	d, _ = toolsDeps(nil, execx.Rule{Prefix: []string{"/bin/sh"}, Err: &execx.ExitError{Code: 1}})
	if c := doctorByName(doctorMiseTool(t.Context(), d))["tool mise"]; c.Status != doctorSkip {
		t.Errorf("nothing uses mise = %+v, want a SKIP", c)
	}
}

// ps must read the process table as magnum reads it, with doctor's own
// process in it.
func TestDoctorReadsTheProcessTableWithItsOwnRow(t *testing.T) {
	row := func(pid int) string {
		return fmt.Sprintf("%6d     1 %6d S    Mon Dec 14 10:15:00 2026     magnum\n", pid, pid)
	}
	for _, tc := range []struct {
		name   string
		rule   execx.Rule
		status string
	}{
		{"own row", execx.Rule{Prefix: []string{"ps", "-A"}, Result: out(row(1) + row(os.Getpid()))}, doctorPass},
		{"no own row", execx.Rule{Prefix: []string{"ps", "-A"}, Result: out(row(1))}, doctorFail},
		{"no ps", execx.Rule{Prefix: []string{"ps"}, Err: notFound("ps")}, doctorFail},
	} {
		d, _ := toolsDeps(nil, tc.rule)
		c := doctorByName(doctorPS(t.Context(), d))["tool ps"]
		if c.Status != tc.status || (c.Status == doctorFail && !strings.Contains(c.Fix, "procps")) {
			t.Errorf("%s: %+v, want %s", tc.name, c, tc.status)
		}
	}
}

// Processes' working directories are lsof's on macOS and the /proc cwd
// links elsewhere, read for doctor's own process.
func TestDoctorReadsProcessesCwdsByLsofOnMacOSAndProcOffIt(t *testing.T) {
	storetest.Serial(t) // sets the host's system
	pid := os.Getpid()
	d, _ := toolsDeps(nil, execx.Rule{Prefix: []string{"lsof", "-b", "-w", "-a", "-d", "cwd"}, Result: out(fmt.Sprintf("p%d\nfcwd\nn/Users/alice\n", pid))})
	if c := doctorByName(doctorCwds(t.Context(), d))["process cwds"]; c.Status != doctorPass || !strings.Contains(c.Detail, "lsof") {
		t.Errorf("lsof on macOS = %+v", c)
	}
	d, _ = toolsDeps(nil, execx.Rule{Prefix: []string{"lsof"}, Err: notFound("lsof")})
	if c := doctorByName(doctorCwds(t.Context(), d))["process cwds"]; c.Status != doctorFail || !strings.Contains(c.Fix, "/usr/sbin") {
		t.Errorf("no lsof on macOS = %+v, want a FAIL", c)
	}

	t.Cleanup(execx.SetHostOS("linux"))
	d, f := toolsDeps(nil)
	d.Root = fstest.MapFS{fmt.Sprintf("proc/%d/cwd", pid): {Data: []byte("/home/alice"), Mode: fs.ModeSymlink | 0o777}}
	if c := doctorByName(doctorCwds(t.Context(), d))["process cwds"]; c.Status != doctorPass || !strings.Contains(c.Detail, "/proc") {
		t.Errorf("/proc off macOS = %+v", c)
	}
	if len(f.Calls) != 0 {
		t.Errorf("off macOS doctor ran %v, want no program", f.Calls)
	}
	d.Root = fstest.MapFS{"proc/1/cwd": {Data: []byte("/"), Mode: fs.ModeSymlink | 0o777}}
	if c := doctorByName(doctorCwds(t.Context(), d))["process cwds"]; c.Status != doctorFail || !strings.Contains(c.Fix, "hidepid") {
		t.Errorf("own cwd link unreadable off macOS = %+v, want a FAIL", c)
	}
}

// Each pool's toolchain is what `mise ls --current` reads in its first
// checkout, else its main clone: installed tools pass, a tool not
// installed warns with the install, config files mise does not trust warn
// with the trust, and a pool with no checkout on disk yet is a SKIP.
func TestDoctorReadsEachPoolsToolchainWithMise(t *testing.T) {
	dir := t.TempDir()
	slot, clone := filepath.Join(dir, "app.review1"), filepath.Join(dir, "app")
	for _, p := range []string{slot, clone} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pool := config.Pool{Repo: "example/app", MainClone: clone, SlotPath: filepath.Join(dir, "app.review{n}"), MiseTools: map[string]string{"node": "22"}}
	check := func(p config.Pool, rule execx.Rule) (doctorCheck, *execx.Fake) {
		t.Helper()
		d, f := toolsDeps(&config.Config{Pools: []config.Pool{p}}, rule)
		return doctorByName(doctorToolchains(t.Context(), d))["toolchain pool example/app"], f
	}
	ls := []string{"mise", "-C", slot, "ls", "--current", "--no-global", "--json"}
	c, f := check(pool, execx.Rule{Prefix: ls, Result: out(`{"node":[{"version":"22.11.0","requested_version":"22","installed":true}],` +
		`"ruby":[{"version":"3.4.1","requested_version":"3.4.1","installed":true}]}`)})
	if c.Status != doctorPass || !strings.Contains(c.Detail, "node 22.11.0, ruby 3.4.1, installed") || !strings.Contains(c.Detail, "first checkout") {
		t.Errorf("installed in the slot = %+v", c)
	}
	// mise resolves an inexact pin that is not installed ("22") from the
	// network and caches the list: offline it reads only what is here.
	if len(f.Calls) != 1 || f.Calls[0].Env["MISE_OFFLINE"] != "1" {
		t.Errorf("mise ls ran as %+v, want MISE_OFFLINE=1", f.Calls)
	}
	c, _ = check(pool, execx.Rule{Prefix: ls, Result: out(`{"ruby":[{"version":"3.4.1","requested_version":"3.4.1","installed":false},` +
		`{"version":"22","requested_version":"22","installed":false}]}`)})
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "ruby 3.4.1, ruby 22, not installed") || c.Fix != "mise -C "+inspTilde(slot)+" install" {
		t.Errorf("not installed = %+v, want a WARN with the install", c)
	}
	c, _ = check(pool, execx.Rule{Prefix: ls, Err: &execx.ExitError{Code: 1,
		Stderr: "mise ERROR Config files in " + slot + "/mise.toml are not trusted.\nTrust them with `mise trust`."}})
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "does not trust") || !strings.Contains(c.Fix, "trust --all") {
		t.Errorf("not trusted = %+v, want a WARN with the trust", c)
	}

	noSlot := pool
	noSlot.SlotPath = filepath.Join(dir, "gone.review{n}")
	c, f = check(noSlot, execx.Rule{Prefix: []string{"mise", "-C", clone, "ls"}, Result: out(`{}`)})
	if c.Status != doctorSkip || !strings.Contains(c.Detail, "main clone") || !strings.Contains(c.Detail, "mise_tools (node)") || len(f.Calls) != 1 {
		t.Errorf("the main clone, no tool = %+v (calls %v), want a SKIP read in the main clone", c, f.Calls)
	}
	noClone := noSlot
	noClone.MainClone = filepath.Join(dir, "missing")
	if c, f := check(noClone, execx.Rule{Prefix: []string{"mise"}, Result: out(`{}`)}); c.Status != doctorSkip || len(f.Calls) != 0 {
		t.Errorf("no checkout on disk = %+v (calls %v), want a SKIP that runs nothing", c, f.Calls)
	}
	d, _ := toolsDeps(nil)
	if cs := doctorToolchains(t.Context(), d); len(cs) != 1 || cs[0].Name != "toolchain" || cs[0].Status != doctorSkip {
		t.Errorf("no pool = %+v, want one SKIP", cs)
	}
}

// The group of tools reads the factory's copies' toolchains too: a
// [[factory.repo]] is a pool of copies.
func TestDoctorReadsTheFactoryCopiesToolchain(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Factory: config.Factory{Repos: []config.FactoryRepo{{Repo: "example/app", Copies: filepath.Join(dir, "copy{n}"),
		CopyName: "copy{n}", MainClone: dir, MaxCopies: 1}}}}
	d, _ := toolsDeps(cfg, execx.Rule{Prefix: []string{"mise", "-C", dir, "ls"}, Result: out(`{"go":[{"version":"1.27.3","installed":true}]}`)})
	c := doctorByName(doctorToolchains(context.Background(), d))["toolchain factory example/app"]
	if c.Status != doctorPass || !strings.Contains(c.Detail, "go 1.27.3") {
		t.Fatalf("the factory's toolchain = %+v", c)
	}
}

// Every command of a whole doctor run carries MISE_OFFLINE=1, whatever
// builds it: a mise shim on PATH (clauth and agent-browser here, or any tool
// a checkout pins) installs a pinned version that is missing when it runs,
// and doctor installs nothing. So no mise call resolves a version from the
// network either, and a `mise exec` of a tool that is not installed fails
// with the install as its fix.
func TestDoctorRunsEveryCommandOffline(t *testing.T) {
	const chrome = "/opt/chrome/chrome"
	_, d, _, _ := doctorFixture(t)
	cfg := *d.Config
	cfg.Factory.Repos = append(slices.Clone(cfg.Factory.Repos), config.FactoryRepo{Repo: "example/app", QA: &config.FactoryQA{}})
	cfg.Factory.Browser = chrome
	d.Config = &cfg
	d.Executable = func(p string) bool { return p == chrome }
	f := d.Run.(*execx.Fake)
	f.Rules = append([]execx.Rule{
		{Prefix: []string{"clauth", "--version"}, Result: out("clauth 1.4.0\n")},
		{Prefix: []string{chrome, "--version"}, Result: out("Google Chrome 143.0.7499.40\n")},
		{Prefix: []string{agentBrowser, "--version"}, Result: out("agent-browser 0.9.1\n")},
	}, f.Rules...)
	doctorRun(t.Context(), d)
	for _, prefix := range [][]string{{"clauth", "--version"}, {agentBrowser, "--version"}, {"git", "version"}, {"ps", "-A"}} {
		if len(f.CallsWithPrefix(prefix...)) == 0 {
			t.Errorf("doctor did not run %q", prefix)
		}
	}
	if calls := f.CallsWithPrefix("mise"); len(calls) < 3 {
		t.Errorf("doctor ran mise %d times (%v), want its version, the slot's toolchain and its exec", len(calls), calls)
	}
	for _, c := range f.Calls {
		if c.Env["MISE_OFFLINE"] != "1" {
			t.Errorf("doctor ran %s %q without MISE_OFFLINE=1", c.Name, c.Args)
		}
	}
}

// A probe that runs outside a whole run is offline too (doctorCmd), and the
// env its caller gives it stays: clauth's and agent-browser's versions, which
// are mise shims on many machines.
func TestDoctorRunsAProbeOfflineAlone(t *testing.T) {
	d, f := toolsDeps(nil, execx.Rule{Prefix: []string{"clauth", "--version"}, Result: out("clauth 1.4.0\n")})
	if c := doctorClauth(t.Context(), d)[0]; c.Status != doctorPass {
		t.Fatalf("clauth = %+v", c)
	}
	d2, f2 := toolsDeps(qaConfig(""), execx.Rule{Prefix: []string{agentBrowser, "--version"}, Result: out("agent-browser 0.9.1\n")})
	if c := doctorAgentBrowser(t.Context(), d2, "QA of example/app")[0]; c.Status != doctorPass {
		t.Fatalf("agent-browser = %+v", c)
	}
	env := map[string]string{"GH_CONFIG_DIR": "/gh/acme"}
	if _, err := doctorExec(t.Context(), d, doctorToolTimeout, "", env, "clauth", "--version"); err != nil {
		t.Fatal(err)
	}
	calls := slices.Concat(f.Calls, f2.Calls)
	if len(calls) != 3 {
		t.Fatalf("calls = %v, want clauth twice and agent-browser once", calls)
	}
	for _, c := range calls {
		if c.Env["MISE_OFFLINE"] != "1" {
			t.Errorf("doctor ran %s %q without MISE_OFFLINE=1", c.Name, c.Args)
		}
	}
	if got := calls[1].Env; got["GH_CONFIG_DIR"] != "/gh/acme" || len(env) != 1 {
		t.Errorf("the caller's env = %v, the run's %v: want the run to keep it and the caller's map unchanged", env, got)
	}
}
