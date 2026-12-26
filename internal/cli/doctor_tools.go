package cli

// Doctor's checks of the programs magnum, the factory and QA run on the
// machine (its "machine tools"): git and gh with the oldest version magnum's
// features need, clauth, mise and the toolchain each pool's mise files pin,
// and the reads of the process table and of processes' working directories.
// Each check runs only where the config needs its program, and its probes run
// at once, each within its own timeout, so the group takes about as long as
// its slowest probe. The agent CLIs (claude, codex) are the agent checks'
// (doctor_agents.go), with their versions.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/textx"
)

// doctorToolTimeout bounds one probe of a tool: a version, a table, a read.
const doctorToolTimeout = 10 * time.Second

// doctorToolchainTimeout bounds `mise ls` in a checkout, which may resolve
// the versions of every tool its files pin.
const doctorToolchainTimeout = 30 * time.Second

// The oldest versions magnum needs. gitLeast: base merges and the reads of a
// merge's conflicts run `git merge-tree --write-tree` (gitx's branches.go and
// resolve.go), and the reads of a replay's conflicts its --merge-base, which
// git has from 2.40 on. gitHandOffLeast:
// the staging hand-off of a resolved conflict reads cat-file's
// %(objectmode) (staging's deploygit.go), from git 2.51 on. ghLeast: the
// gh identities' check runs `gh auth token` (identity's gh.go), from gh
// 2.17.0 on.
const (
	gitLeast        = "2.40"
	gitHandOffLeast = "2.51"
	ghLeast         = "2.17.0"
)

// doctorParallel runs each of fns at once and returns their checks in fns'
// order; one that panics is a FAIL of its own, as in doctorRun.
func doctorParallel(ctx context.Context, d doctorDeps, fns ...func(context.Context, doctorDeps) []doctorCheck) []doctorCheck {
	out := make([][]doctorCheck, len(fns))
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					out[i] = []doctorCheck{{Name: fmt.Sprintf("tool check %d", i), Status: doctorFail, Detail: fmt.Sprintf("check crashed: %v", r)}}
				}
			}()
			out[i] = fn(ctx, d)
		})
	}
	wg.Wait()
	return slices.Concat(out...)
}

// doctorTools is the group of the machine's tools.
func doctorTools(ctx context.Context, d doctorDeps) []doctorCheck {
	return doctorParallel(ctx, d, doctorGitTool, doctorGHTool, doctorClauth, doctorMiseTool, doctorPS, doctorCwds)
}

// doctorVersionOf reads the dotted version of a version line: least is the
// oldest that does, c compares it (-1 older, 0 the same, 1 newer), ok false
// when out holds none.
func doctorVersionOf(out, least string) (v string, c int, ok bool) {
	v = textx.Version(textx.FirstLine(out))
	c, ok = textx.CompareVersions(v, least)
	return v, c, ok
}

// doctorGitTool checks git's version: older than gitLeast fails, since
// every base merge and every read of a merge's conflicts needs it; older
// than gitHandOffLeast warns while a [[factory.repo]] has a staging env,
// since the hand-off of a resolved conflict then ends at once.
func doctorGitTool(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "tool git"
	fix := "install git " + gitLeast + " or later (Homebrew's on macOS, the distribution's on Linux)"
	out, err := doctorExecGit(ctx, d, doctorToolTimeout, nil, "version")
	if err != nil {
		return []doctorCheck{doctorFailed(name, "git does not run: "+err.Error(), fix)}
	}
	v, c, ok := doctorVersionOf(out, gitLeast)
	switch {
	case !ok:
		return []doctorCheck{doctorWarned(name, fmt.Sprintf("cannot read git's version from `git version` (%q)", textx.Clip(textx.FirstLine(out), 80)), fix)}
	case c < 0:
		return []doctorCheck{doctorFailed(name, fmt.Sprintf("git %s is older than %s: base merges and the reads of a merge's conflicts run "+
			"`git merge-tree --write-tree --merge-base`, which it lacks", v, gitLeast), fix)}
	}
	detail := fmt.Sprintf("git %s (magnum needs %s or later)", v, gitLeast)
	if doctorStagingEnvs(d.Config) {
		if c, _ := textx.CompareVersions(v, gitHandOffLeast); c < 0 {
			return []doctorCheck{doctorWarned(name, fmt.Sprintf("git %s runs magnum, but the staging hand-off of a resolved conflict needs %s or "+
				"later (cat-file's %%(objectmode)): such a deploy ends at once", v, gitHandOffLeast),
				"install git "+gitHandOffLeast+" or later where the daemons' PATH finds it")}
		}
		detail = fmt.Sprintf("git %s (magnum needs %s or later, the staging hand-off %s)", v, gitLeast, gitHandOffLeast)
	}
	return []doctorCheck{doctorOK(name, detail)}
}

// doctorStagingEnvs reports whether a [[factory.repo]] has a staging env,
// whose deploys hand resolved conflicts off.
func doctorStagingEnvs(cfg *config.Config) bool {
	return cfg != nil && slices.ContainsFunc(cfg.Factory.Repos, func(r config.FactoryRepo) bool { return len(r.Staging) > 0 })
}

// doctorGHTool checks gh's version: gh runs every GitHub read magnum makes
// as you, and the gh identities' check needs ghLeast.
func doctorGHTool(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "tool gh"
	fix := "install gh " + ghLeast + " or later (https://cli.github.com)"
	out, err := doctorExec(ctx, d, doctorToolTimeout, "", map[string]string{"GH_PROMPT_DISABLED": "1", "GH_NO_UPDATE_NOTIFIER": "1"}, "gh", "--version")
	if err != nil {
		return []doctorCheck{doctorFailed(name, "gh does not run: "+err.Error(), fix)}
	}
	v, c, ok := doctorVersionOf(out, ghLeast)
	switch {
	case !ok:
		return []doctorCheck{doctorWarned(name, fmt.Sprintf("cannot read gh's version from `gh --version` (%q)", textx.Clip(textx.FirstLine(out), 80)), fix)}
	case c < 0:
		return []doctorCheck{doctorFailed(name, fmt.Sprintf("gh %s is older than %s: the gh identities' check runs `gh auth token`, which it lacks", v, ghLeast), fix)}
	}
	return []doctorCheck{doctorOK(name, fmt.Sprintf("gh %s (magnum needs %s or later)", v, ghLeast))}
}

// doctorClauthName is the account switcher of Claude Code and Codex some
// operators run (it makes $CODEX_HOME/auth.json a link to a profile's).
const doctorClauthName = "clauth"

// doctorClauth checks clauth when it is on doctor's PATH or the config
// names it (doctorClauthNamed): its version, a FAIL when the config names
// it and it is not found, a SKIP when neither.
func doctorClauth(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "tool clauth"
	named := doctorClauthNamed(d.Config)
	out, err := doctorExec(ctx, d, doctorToolTimeout, "", nil, doctorClauthName, "--version")
	switch {
	case errors.Is(err, exec.ErrNotFound) && named == "":
		return []doctorCheck{doctorSkipped(name, "clauth is not on PATH and no [kinds.*] names it")}
	case errors.Is(err, exec.ErrNotFound):
		return []doctorCheck{doctorFailed(name, named+" names clauth, which is not on PATH", "install clauth where the daemons' PATH finds it, or name the agent CLI itself there")}
	case err != nil:
		return []doctorCheck{doctorWarned(name, "`clauth --version` failed: "+err.Error(), "")}
	}
	label := doctorClauthName
	if v := textx.Version(textx.FirstLine(out)); v != "" {
		label += " " + v
	}
	why := "it switches the accounts Claude Code and Codex run as"
	if named != "" {
		why = named + " names it"
	}
	return []doctorCheck{doctorOK(name, label+" is on PATH ("+why+")")}
}

// doctorClauthNamed names the key of the config that runs clauth: a kind the
// roles use whose name or login_check's program is clauth; "" for none.
func doctorClauthNamed(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	for _, kind := range doctorKinds(cfg) {
		if kind == doctorClauthName {
			return "[kinds." + kind + "]"
		}
		k, _ := cfg.KindSpec(kind)
		if argv := k.LoginArgv(); len(argv) > 0 && filepath.Base(argv[0]) == doctorClauthName {
			return "[kinds." + kind + "] login_check"
		}
	}
	return ""
}

// doctorMiseTool checks mise's version wherever something uses it
// (doctorMiseUse): a FAIL when it does not run, since then neither a slot's
// tools nor a copy's run; a SKIP when nothing uses it.
func doctorMiseTool(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "tool mise"
	why := doctorMiseUse(ctx, d)
	if why == "" {
		return []doctorCheck{doctorSkipped(name, "nothing uses mise: no [[pool]] or [[factory.repo]], and it is not on PATH")}
	}
	out, err := doctorExec(ctx, d, doctorToolTimeout, "", nil, "mise", "--version")
	if err != nil {
		return []doctorCheck{doctorFailed(name, "mise does not run ("+why+"): "+err.Error(), "install mise (https://mise.jdx.dev) where doctor's and the daemons' PATH find it")}
	}
	label := "mise"
	if v := textx.Version(textx.FirstLine(out)); v != "" {
		label += " " + v
	}
	return []doctorCheck{doctorOK(name, label+" ("+why+")")}
}

// doctorPS checks that ps reads the process table as magnum reads it
// (execx.ProcessTable: one -o per column, so BSD's ps and procps alike), with
// doctor's own process in it: the shells' stops, db-lock, the stray sweep
// and the stop of the factory's Chrome read it.
func doctorPS(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "tool ps"
	if d.Run == nil {
		return nil
	}
	fix := "install ps where the daemons' PATH finds it (procps on Linux)"
	table, err := execx.ProcessTable(ctx, d.Run)
	if err != nil {
		return []doctorCheck{doctorFailed(name, "ps does not read the process table: "+err.Error(), fix)}
	}
	if !slices.ContainsFunc(table, func(p execx.Process) bool { return p.PID == os.Getpid() }) {
		return []doctorCheck{doctorFailed(name, fmt.Sprintf("ps answered, but magnum reads no row of doctor's own process from it (%s read): "+
			"the shells' stops, db-lock and the stray sweep would see no process", textx.Count(len(table), "row", "rows")), fix)}
	}
	return []doctorCheck{doctorOK(name, fmt.Sprintf("ps reads the process table (%s)", textx.Count(len(table), "process", "processes")))}
}

// doctorCwds checks the read of processes' working directories the stray
// sweep finds a test process's checkout by: lsof on macOS
// (execx.ProcessCwds), the /proc/<pid>/cwd links elsewhere (execx.ProcCwds,
// doctorDeps.Root), each asked for doctor's own process.
func doctorCwds(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "process cwds"
	pid := os.Getpid()
	if execx.OnMac() {
		if d.Run == nil {
			return nil
		}
		cwds, err := execx.ProcessCwds(ctx, d.Run, []int{pid}, doctorToolTimeout)
		fix := "lsof ships with macOS in /usr/sbin: put /usr/sbin on the daemons' PATH"
		switch {
		case err != nil:
			return []doctorCheck{doctorFailed(name, "lsof does not read processes' working directories: "+err.Error(), fix)}
		case cwds[pid] == "":
			return []doctorCheck{doctorWarned(name, "lsof answered without doctor's own working directory: the stray sweep may miss a test process's checkout", fix)}
		}
		return []doctorCheck{doctorOK(name, "lsof reads processes' working directories")}
	}
	cwds, err := execx.ProcCwds(doctorRootFS(d), []int{pid})
	fix := "mount /proc where magnum's account reads its own processes' cwd links (no hidepid that hides them)"
	switch {
	case err != nil:
		return []doctorCheck{doctorFailed(name, "/proc does not give processes' working directories: "+err.Error(), fix)}
	case cwds[pid] == "":
		return []doctorCheck{doctorFailed(name, fmt.Sprintf("/proc/%d/cwd, doctor's own, cannot be read: the stray sweep would see no checkout", pid), fix)}
	}
	return []doctorCheck{doctorOK(name, "/proc gives processes' working directories (their cwd links), with no lsof")}
}

// doctorPool is a pool doctor reads a checkout of: a [[pool]], or the pool of
// a [[factory.repo]]'s copies (config.FactoryRepo.Pool), and what doctor
// calls it.
type doctorPool struct {
	pool config.Pool
	what string
}

// doctorPools are cfg's pools: the [[pool]]s, then each [[factory.repo]]'s
// copies.
func doctorPools(cfg *config.Config) []doctorPool {
	if cfg == nil {
		return nil
	}
	out := make([]doctorPool, 0, len(cfg.Pools)+len(cfg.Factory.Repos))
	for _, p := range cfg.Pools {
		out = append(out, doctorPool{p, "pool " + p.Repo})
	}
	for _, r := range cfg.Factory.Repos {
		out = append(out, doctorPool{r.Pool(), "factory " + r.Repo})
	}
	return out
}

// doctorToolchains checks, for each pool (doctorPools), the toolchain its
// mise files pin (doctorToolchain), every pool at once; none is a SKIP.
func doctorToolchains(ctx context.Context, d doctorDeps) []doctorCheck {
	pools := doctorPools(d.Config)
	if len(pools) == 0 {
		return []doctorCheck{doctorSkipped("toolchain", "no [[pool]] and no [[factory.repo]]: no checkout's toolchain to read")}
	}
	out := make([]doctorCheck, len(pools))
	var wg sync.WaitGroup
	for i, p := range pools {
		wg.Go(func() { out[i] = doctorToolchain(ctx, d, p) })
	}
	wg.Wait()
	return out
}

// miseTool is one version of a tool `mise ls --json` lists: its version,
// what was asked for, whether it is installed, and the file that asks.
type miseTool struct {
	Version   string `json:"version"`
	Requested string `json:"requested_version"`
	Installed bool   `json:"installed"`
	Source    struct {
		Path string `json:"path"`
	} `json:"source"`
}

// doctorMiseTools says, for each pool with mise_tools, which newer installed
// version does not work there yet and which one its slots stay on
// (slots.ToolNotes). It is no warning: the slots work.
func doctorMiseTools(ctx context.Context, d doctorDeps) []doctorCheck {
	if d.Config == nil || d.Store == nil {
		return nil
	}
	var out []doctorCheck
	for _, p := range d.Config.Pools {
		if len(p.MiseTools) == 0 {
			continue
		}
		name := "mise_tools " + p.Repo
		notes, err := slots.ToolNotes(ctx, d.Store, p)
		switch {
		case err != nil:
			out = append(out, doctorWarned(name, fmt.Sprintf("cannot read the tool versions of %s: %v", p.Repo, err), ""))
		case len(notes) > 0:
			out = append(out, doctorOK(name, strings.Join(notes, "; ")))
		default:
			out = append(out, doctorOK(name, "no newer installed version failed its trial in "+p.Repo))
		}
	}
	return out
}

// doctorToolchain reads the toolchain p's mise files pin, as mise reads them
// in p's first checkout on disk (slot or copy 1, where its tools run, with
// a pool's mise_tools rendered in; else its main clone): `mise -C <dir> ls
// --current --no-global --json`, which only reads. A PASS names each tool
// and its version; a tool not installed warns (the first `mise exec`
// installs it, minutes into a round); config files mise does not trust
// warn (it refuses to read them, and `mise exec` fails there); a checkout
// not on disk yet, or no mise, is a SKIP (the clone and the tool checks
// say so).
func doctorToolchain(ctx context.Context, d doctorDeps, p doctorPool) doctorCheck {
	name := "toolchain " + p.what
	dir, where := p.pool.Path(1), "first checkout"
	if _, err := d.stat(dir); p.pool.SlotPath == "" || err != nil {
		dir, where = p.pool.MainClone, "main clone"
		if _, err := d.stat(dir); dir == "" || err != nil {
			return doctorSkipped(name, fmt.Sprintf("%s has no checkout on disk yet (main clone %s)", p.what, inspTilde(dir)))
		}
	}
	if d.Run == nil {
		return doctorSkipped(name, "no runner")
	}
	res, err := d.Run.Run(ctx, doctorOffline(execx.Cmd{Name: "mise", Args: []string{"-C", dir, "ls", "--current", "--no-global", "--json"},
		Timeout: doctorToolchainTimeout, NoTTY: true, Label: "doctor"}))
	at := fmt.Sprintf("%s's %s %s", p.what, where, inspTilde(dir))
	if err != nil {
		return doctorToolchainFailed(name, at, dir, err)
	}
	var tools map[string][]miseTool
	if err := json.Unmarshal(res.Stdout, &tools); err != nil {
		return doctorWarned(name, fmt.Sprintf("cannot read what mise pins in %s: `mise ls --json` printed no list (%v)", at, err), "")
	}
	var have, missing []string
	for _, tool := range slices.Sorted(maps.Keys(tools)) {
		for _, v := range tools[tool] {
			if v.Installed {
				have = append(have, tool+" "+v.Version)
			} else {
				missing = append(missing, tool+" "+cmp.Or(v.Version, v.Requested))
			}
		}
	}
	rendered := ""
	if where == "main clone" && len(p.pool.MiseTools) > 0 {
		rendered = fmt.Sprintf("; mise_tools (%s) go into each slot's local mise file", strings.Join(slices.Sorted(maps.Keys(p.pool.MiseTools)), ", "))
	}
	switch {
	case len(missing) > 0:
		return doctorWarned(name, fmt.Sprintf("%s pins %s, not installed: the first `mise exec` there installs %s, minutes into a round%s",
			at, strings.Join(missing, ", "), textx.Plural(len(missing), "it", "them"), rendered),
			"mise -C "+inspTilde(dir)+" install")
	case len(have) == 0:
		return doctorSkipped(name, fmt.Sprintf("%s pins no tool with mise: its commands run the tools on PATH%s", at, rendered))
	}
	return doctorOK(name, fmt.Sprintf("%s pins %s, installed%s", at, strings.Join(have, ", "), rendered))
}

// doctorToolchainFailed is the toolchain check of dir (at, in words) when
// `mise ls` failed: config files mise does not trust warn with the trust as
// the fix, a mise not found is a SKIP (the tool check fails it), anything
// else warns with mise's first line.
func doctorToolchainFailed(name, at, dir string, err error) doctorCheck {
	ee, exited := errors.AsType[*execx.ExitError](err)
	switch {
	case exited && strings.Contains(ee.Stderr, "not trusted"):
		return doctorWarned(name, fmt.Sprintf("mise does not trust the config files of %s: it refuses to read them, and `mise exec` fails there", at),
			"read them, then `mise -C "+inspTilde(dir)+" trust --all`")
	case errors.Is(err, exec.ErrNotFound):
		return doctorSkipped(name, "mise is not on PATH (the tool mise check says so): the toolchain of "+at+" is not read")
	case exited && strings.TrimSpace(ee.Stderr) != "":
		return doctorWarned(name, fmt.Sprintf("`mise ls --current` failed in %s: %s", at, textx.FirstLine(execx.Redact(ee.Stderr))), "")
	}
	return doctorWarned(name, fmt.Sprintf("`mise ls --current` failed in %s: %v", at, err), "")
}

// doctorRootFS is d.Root, else this machine's file system.
func doctorRootFS(d doctorDeps) fs.FS {
	if d.Root != nil {
		return d.Root
	}
	return os.DirFS("/")
}
