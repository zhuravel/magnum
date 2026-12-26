package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/user"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/mysqlx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/systemd"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/textx"
)

const doctorUsage = "[--json] [--panes rex|herdr-core]"

func newDoctorCmd(c *Context) *cobra.Command {
	var asJSON bool
	var panes string
	cmd := newCommand(groupInspect, "doctor "+doctorUsage, "check herdr, the agent CLIs, the machine's tools, prompts, gh, the databases, the QA browser, clones, SSH, disk, launchd (or systemd) and the registry",
		"Check everything magnum depends on: config, herdr (the session of magnum's review panes and, while those run in "+
			"[herdr] review_session, yours; a move of the panes that waits or is due; version and socket methods), every agent CLI the "+
			"configured roles use (on PATH in zsh, logged in, shell wrapper), herdr's Codex session hook (the SessionStart hook in "+
			"$CODEX_HOME/hooks.json herdr learns session ids from: missing, disabled in config.toml's [hooks.state], behind a hook "+
			"without a timeout of 10 s or less, or with no trust entry for its place) and the Codex session ids of the registry (a WARN "+
			"when the newest two Codex sessions have none), the trust of every hook in the hooks.json of each Codex home the Codex "+
			"roles read (a WARN naming the hooks with no trust entry in config.toml, for which Codex asks to review the hooks and new "+
			"Codex sessions wait), magnum's own agent hooks (`magnum hooks status`: a WARN while Claude's or a Codex home's are "+
			"missing, outdated, modified or incomplete, or a Codex entry of magnum's has no trust entry), each daemon's hook socket "+
			"(it must accept a ping while its daemon runs, or the daemon polls alone), the judge skill, the fix role, the skill editor "+
			"(whether [learn] editor can run, and why it is off), the Whiteboard "+
			"CLI and server (when a watch has whiteboards on), the role prompts and "+
			"prompts_dir, gh and each identity (and a watch that polls as an App with no gh identity to stand for your login), the Jira token file (when [jira] is on; MAGNUM_LIVE_JIRA=1 also asks Jira whether it "+
			"accepts it), the Linear key file (when [linear] is on; MAGNUM_LIVE_LINEAR=1 also asks Linear whether it takes it), the nudges (when [nudge] is on: the notifier is an executable file, macOS did not refuse its last notification, else a WARN saying where to allow it: "+nudgeAllow+", and the voice names a program; [nudge] needs_command, run once with no terminal, must print `magnum needs --json`'s list within 15 s), MySQL (when a [[pool]] declares databases), the Redis databases the factory's copies need (for each "+
			"[[factory.repo]] whose env uses Redis offsets, CONFIG GET databases on its Redis: a FAIL below the highest copy's "+
			"offset plus 16, a WARN when that Redis does not answer), the sign-in program of each staging env whose QA is on "+
			"(`sign_in` of a `[[factory.repo.staging]]` with qa and url: run once with --check as its last argument, no browser, "+
			"10 s, so that it can name a missing secret itself; a FAIL naming the repository, the env, its exit status and the "+
			"first line it printed), the main clones and their SSH "+
			"origins, a pool's reset_db when it names schema_paths, mise (when a pool, the LaunchAgent or your PATH uses it), the login shell "+
			"(whether the login shell the agents run their tools in, `zsh -lc` on macOS and yours elsewhere, sees mise's shims), each running daemon's PATH from the login "+
			"shell (`[daemon] shell_path`, as the daemons recorded it: a WARN while a daemon's read failed, with its next try's time), "+
			"free disk, the agents' scratch (a WARN when "+
			"a checkout's scratch root is on the home folder's disk while another checkout is on another volume, or when the longest "+
			"scratch folder is longer than macOS's own TMPDIR; the sizes of the scratch roots and the reports folder), the machine's memory "+
			"pressure and swap (a WARN at critical pressure; nothing in magnum acts on it), codex staging, the launchd agent, "+
			"each daemon's launchd job class (its plist's ProcessType, read from the file with no launchctl: a WARN unless "+
			"Interactive, since launchd then throttles its disk and CPU while the machine is busy, with the install that "+
			"rewrites it) and the mise it starts the daemon through (off macOS, in their place, each daemon's systemd unit as "+
			"`systemctl show` reads it: the review daemon's runs, and each loaded unit runs as doctor's account with "+
			"KillMode=process, OOMPolicy=continue, Restart=always and MAGNUM_SUPERVISOR=systemd in its Environment, each fix "+
			"a change in the server's infrastructure "+
			"repository, which writes the units), bin/magnum's code signature (`codesign -dvv` and `security "+
			"find-identity -p codesigning`, read only: when a slot or a factory copy is on a volume other than the boot volume, a WARN "+
			"for a build signed ad hoc, as without the keychain identity `make build` signs with, or signed with an identity that is not "+
			"valid for code signing, such as one whose certificate is not trusted for it, since then each rebuild makes macOS ask again "+
			"for access to that volume and the daemons block until you allow it), "+
			"the terminal's Automation permission on macOS (named, never probed: "+
			"doctor opens no window), the herdr plugin link, the PRs handing over to the factory (a WARN naming those whose fix "+
			"work of magnum's has not ended yet, a held fix aside, which goes with its PR; `magnum fix --drained` says your "+
			"action for each) and the factory's lease of "+
			"the PRs it fixes (a WARN naming those whose lease magnum cannot read: their rounds wait 10 minutes, then magnum "+
			"reviews them without it), the registry, the slots whose save before a discard keeps failing (a WARN each: its "+
			"step discards nothing and retries), and the factory's pause.json and reboot-drain.json "+
			"(a WARN for one its daemon cannot read: an unreadable pause holds nothing, an unreadable drain holds until "+
			"`magnum resume`). "+
			"For each of magnum's own pane servers that [panes] backend or factory selects, and the one --panes names (rex or "+
			"herdr-core, before the config selects it), it checks the server without starting one: Rex's socket path (under 104 "+
			"bytes), the rex CLI and its version, that [rex] state_dir's init.lua has no resume rules (`rex config check`), that "+
			"magnum's server answers (REX_AUTOSTART=0) at API revision 31 or later with every method magnum calls (`rex api list`), "+
			"a WARN when the CLI's version is not the server's or, on macOS, when the server is older than Rex for Mac's own CLI; "+
			"herdr-core's socket path and the core's hello over it (never the hc CLI, which starts a core): protocol generation 1, hc "+
			"0.1.23 or later, every method magnum calls and the status feature; where the factory's agents store records its panes "+
			"against where the config puts them (a WARN when elsewhere); a WARN for Claude Code below 2.1.295 or Codex below 0.163.0, "+
			"whose hook events those panes read; and magnum's agent hooks fail, rather than warn, when not current. herdr's Codex "+
			"session hook is checked only while herdr runs either daemon's panes. "+
			"The machine's tools: git (2.40 or later, and 2.51 or later while a [[factory.repo]] has a staging env), gh (2.17.0 "+
			"or later), clauth (when it is on PATH or a [kinds.*] names it), mise's version, ps and the read of processes' "+
			"working directories (lsof on macOS, /proc elsewhere), and the toolchain each [[pool]] and [[factory.repo]] pins with "+
			"mise (`mise ls --current` in its first checkout, else its main clone: a WARN for a tool not installed, or for config "+
			"files mise does not trust). Every command doctor runs has MISE_OFFLINE=1, so a mise shim installs nothing. Beside MySQL and Redis, each "+
			"PostgreSQL a [[pool]] or [[factory.repo]] lists in its services, and each Redis it lists that no redis row reads (a "+
			"connect closed at once to the address the config names, which can be another host, as the daemons probe it), and Docker when a command of the config runs it or the work needs "+
			"a database on a port (a WARN for a container of one with no restart policy). The browser while QA is "+
			"on: the Chrome the factory starts, found where it looks, its version and, off macOS, one headless run with a profile "+
			"it removes after; and agent-browser, which the QA walker drives it with. SSH when a main clone's remote or submodule "+
			"is an ssh URL or [nudge] needs_command runs ssh: a key the ssh agent holds or ssh would offer each host (counted or "+
			"looked at, never read or printed) and each host's key in a known-hosts file, read with `ssh -G` (a URL's port, "+
			"needs_command's own arguments) and no connection. "+
			"Each check prints PASS, WARN, FAIL or SKIP with the exact fix. Read-only, except that it runs [nudge] needs_command "+
			"once (an ssh there in batch mode: the one host doctor reaches on its own, while the service probes connect where the "+
			"config points, as the daemons do) and, off macOS, the QA browser "+
			"once; exits 1 when a check fails.",
		func(pos []string) int { return runDoctor(c, asJSON, panes, pos) })
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.Flags().StringVar(&panes, "panes", "", "also check magnum's own pane server of this backend (rex or herdr-core) before [panes] selects it")
	return cmd
}

// Check statuses.
const (
	doctorPass = "PASS"
	doctorWarn = "WARN"
	doctorFail = "FAIL"
	doctorSkip = "SKIP" // not applicable or not run (no login check, the CLI is missing)
)

// doctorCheck is one PASS/WARN/FAIL line.
type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// doctorHerdr is the part of *herdr.Client doctor uses.
type doctorHerdr interface {
	Ping(ctx context.Context) (herdr.ServerInfo, error)
	Call(ctx context.Context, method string, params, out any) error
}

// doctorAgents is the part of *agents.Manager doctor uses.
type doctorAgents interface {
	Wrapper(ctx context.Context, kind string) (bool, error)
	NoDaemon(ctx context.Context, kind string) (bool, string)
	CodexHome(role config.Role) string
}

// doctorMySQL is the part of *mysqlx.Client doctor uses.
type doctorMySQL interface {
	Ping(ctx context.Context) error
	ListSuffixed(ctx context.Context) ([]mysqlx.Database, error)
}

// doctorDeps are doctor's sources; every check only reads.
type doctorDeps struct {
	Config     *config.Config
	Layout     paths.Layout
	ConfigFile string // the config file that was loaded; "" means Layout.Config()
	Store      *store.Store
	Run        execx.Runner
	// Binding is where magnum's panes are (app.App's Panes.Binding). Herdr
	// is the client of its herdr session, nil off herdr (the herdr checks
	// then skip); Yours is your session's while the panes are elsewhere
	// (nil = the same).
	Herdr   doctorHerdr
	Yours   doctorHerdr
	Binding terminal.Endpoint
	// PaneServers are the backends of magnum's own pane servers doctor
	// checks (doctor_panes.go): those [panes] selects and the one --panes
	// names; none while herdr runs every pane.
	PaneServers []string
	Agents      doctorAgents
	MySQL       doctorMySQL // nil: the DSN is invalid
	Inventory   statusScanner
	Launchd     func(ctx context.Context) (launchd.Info, error)
	// NudgeJob is launchd's view of the nudges' LaunchAgent (doctorNudge);
	// nil: not asked.
	NudgeJob func(ctx context.Context) (launchd.Info, error)
	DiskFree func(path string) (uint64, error)
	Getenv   func(string) string
	UserHome string
	// Systemd reads a daemon's systemd unit off macOS, its state and its
	// options (doctor_systemd.go); nil on macOS, where Launchd and the
	// plists say what runs the daemons. RunUser is the account doctor runs
	// as, which the units' User= must name ("" skips that check).
	Systemd func(ctx context.Context, unit string) (systemd.Unit, error)
	RunUser string
	// Executable reports whether path is an executable file, as a lookup
	// on the daemons' PATH reads it (doctorDaemonLookPath); nil: os.Stat.
	Executable func(path string) bool
	// DaemonPID and FactoryPID read the review and the factory daemon's
	// pidfiles (engine.DaemonPID, factory.DaemonPID); nil: not running.
	DaemonPID  func() (int, error)
	FactoryPID func() (int, error)
	// Device is a path's device (st_dev), which tells the scratch check
	// which volume a checkout is on (doctorScratch); nil: stat's.
	Device func(path string) (uint64, error)
	// Stat is how the scratch check asks whether a folder is there (the
	// scratch roots it sizes with du); nil: os.Stat.
	Stat func(path string) (fs.FileInfo, error)
	// Root is the machine's file system off macOS, where the memory check
	// reads Linux's files (/proc, /sys/fs/cgroup: engine.ReadMemoryIn) and
	// the process check the cwd links of /proc (doctorCwds); nil: this
	// machine's.
	Root fs.FS
	// Volumes names the volumes other than the boot volume that paths are
	// on (stall.Detector.Volumes: the mount table, nothing on a volume
	// opened), which the signature check reads; nil names none.
	Volumes func(paths []string) []string
	// Mounted reports whether a volume Volumes names is mounted now
	// (stall.Detector.Mounted); nil counts each one as mounted.
	Mounted func(volume string) bool
	// ScratchPane opens the volume probe's place on magnum's server of a
	// backend (pane_volumes.go: openScratch); nil probes no server.
	ScratchPane scratchOpener
	// Dial connects to a database the work needs and closes at once, as the
	// daemons' check of the machine's services does (services.Dial);
	// nil probes none (doctor_databases.go).
	Dial services.Dialer
}

// stat is d.Stat, or os.Stat when there is no seam.
func (d doctorDeps) stat(path string) (fs.FileInfo, error) {
	if d.Stat != nil {
		return d.Stat(path)
	}
	return os.Stat(path)
}

// doctorDiskFree reads the free bytes of a path (a seam for tests).
var doctorDiskFree = inspDiskFree

// doctorDial is how doctor connects to the databases the work needs: the
// real dial outside a test binary, none in one (a test sets doctorDeps.Dial).
var doctorDial = func() services.Dialer {
	if testing.Testing() {
		return nil
	}
	return services.Dial
}()

func runDoctor(c *Context, asJSON bool, panes string, pos []string) int {
	if len(pos) > 0 {
		return inspUsage(c, "doctor", "takes no arguments", doctorUsage)
	}
	if panes != "" && !slices.Contains(paneServerBackends, panes) {
		return inspUsage(c, "doctor", fmt.Sprintf("--panes takes rex or herdr-core, not %q", panes), doctorUsage)
	}
	a, err := inspOpenApp(c, false, doctorOfflineApp)
	if err != nil {
		return doctorPrint(c, []doctorCheck{doctorOpenFailed(err)}, asJSON)
	}
	defer a.Close()
	ctx, cancel := signalContext()
	defer cancel()
	d := doctorDeps{
		Config: a.Config, Layout: a.Layout, ConfigFile: configFileInUse(c), Store: a.Store, Run: a.Runner, Agents: a.Agents,
		Binding: a.Panes.Binding, Inventory: a.Inventory, PaneServers: doctorPaneServerList(a.Config, panes),
		Launchd: func(ctx context.Context) (launchd.Info, error) {
			return launchd.Status(ctx, a.Runner, os.Getuid(), launchd.DefaultLabel)
		},
		NudgeJob: func(ctx context.Context) (launchd.Info, error) {
			return launchd.Status(ctx, a.Runner, os.Getuid(), nudgeLabel)
		},
		DiskFree: doctorDiskFree, Getenv: os.Getenv, UserHome: inspHome(),
		DaemonPID:  func() (int, error) { return engine.DaemonPID(a.Layout) },
		FactoryPID: func() (int, error) { return factory.DaemonPID(a.Layout) },
		Volumes:    stall.System().Volumes,
		Mounted:    stall.System().Mounted,
		ScratchPane: func(_ context.Context, cfg *config.Config, backend, label string) (scratchPlace, error) {
			return openScratch(cfg, inspHome(), backend, label)
		},
		Dial: doctorDial,
	}
	if daemonSys.underSystemd() { // supervisor.go: systemd units, no launchd job or plist
		d.Launchd = nil
		d.Systemd = doctorUnitShow(a.Runner)
		if u, err := user.Current(); err == nil {
			d.RunUser = u.Username
		}
	}
	if a.MySQL != nil {
		d.MySQL = a.MySQL
	}
	if a.Herdr != nil { // never a nil client in the interface
		d.Herdr = a.Herdr
	}
	if a.Yours != nil {
		d.Yours = a.Yours
	}
	return doctorPrint(c, doctorRun(ctx, d), asJSON)
}

// doctorOpenFailed is the one check doctor reports when it cannot open the
// config and the registry: a migration the CLI refuses under a running
// daemon (migrateGuard) names the registry and daemon-restart --drain; any
// other failure points at config.toml.
func doctorOpenFailed(err error) doctorCheck {
	if r, ok := errors.AsType[*migrateRefusal](err); ok {
		return doctorFailed("registry", r.reason(), migrateRefusalFix)
	}
	return doctorFailed("config", "config/state: "+err.Error(), "fix config.toml (`magnum config` validates it)")
}

// doctorPrint prints the checks; exit code 1 when any failed.
func doctorPrint(c *Context, cs []doctorCheck, asJSON bool) int {
	counts := map[string]int{}
	for _, ch := range cs {
		counts[ch.Status]++
	}
	if asJSON {
		if err := writeJSON(c.Stdout, cs); err != nil {
			return cmdFail(c, "doctor", err)
		}
	} else {
		for _, ch := range cs {
			fmt.Fprintf(c.Stdout, "%s  %s\n", ch.Status, ch.Detail)
			if ch.Fix != "" {
				fmt.Fprintf(c.Stdout, "      fix: %s\n", ch.Fix)
			}
		}
		summary := fmt.Sprintf("%d PASS, %d WARN, %d FAIL", counts[doctorPass], counts[doctorWarn], counts[doctorFail])
		if counts[doctorSkip] > 0 {
			summary += fmt.Sprintf(", %d SKIP", counts[doctorSkip])
		}
		fmt.Fprintf(c.Stdout, "\n%s\n", summary)
	}
	if counts[doctorFail] > 0 {
		return 1
	}
	return 0
}

// doctorRun runs every check group concurrently, each command offline for
// mise (doctorOfflineRunner), and returns the checks in a fixed order.
func doctorRun(ctx context.Context, d doctorDeps) []doctorCheck {
	d.Run = doctorOfflineRun(d.Run)
	groups := []func(context.Context, doctorDeps) []doctorCheck{
		doctorConfig, doctorHerdrChecks, doctorPaneServers, doctorAgentChecks, doctorSessionHooks, doctorHooksTrust, doctorAgentHooks, doctorHookSocket, doctorSkill, doctorFixRole, doctorWhiteboard, doctorPrompts, doctorGH, doctorIdentities, doctorJira, doctorLinear, doctorNudge, doctorMySQLCheck, doctorRedis, doctorDatabases, doctorQASignIn,
		doctorBrowser, doctorClones, doctorSSH, doctorClonePaths, doctorFixerPushURL, doctorFixerRepos, doctorSchemaReset, doctorTools, doctorMise, doctorToolchains, doctorMiseTools, doctorLoginShell, doctorShellPATH, doctorDisk, doctorScratch, doctorMemory, doctorStaging, doctorLaunchd, doctorSystemd, doctorLaunchdClass, doctorLaunchdMise, doctorSignature, doctorTerminal, doctorPluginCheck,
		doctorLearnEditor, doctorFixHandover, doctorSaves, doctorRegistry, doctorControls,
		doctorCodexProof,
	}
	out := make([][]doctorCheck, len(groups))
	var wg sync.WaitGroup
	for i, g := range groups {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					out[i] = []doctorCheck{{Name: fmt.Sprintf("check %d", i), Status: doctorFail, Detail: fmt.Sprintf("check crashed: %v", r)}}
				}
			}()
			out[i] = g(ctx, d)
		})
	}
	wg.Wait()
	var all []doctorCheck
	for _, cs := range out {
		all = append(all, cs...)
	}
	return all
}

func doctorOK(name, detail string) doctorCheck {
	return doctorCheck{Name: name, Status: doctorPass, Detail: detail}
}
func doctorWarned(name, detail, fix string) doctorCheck {
	return doctorCheck{Name: name, Status: doctorWarn, Detail: detail, Fix: fix}
}
func doctorFailed(name, detail, fix string) doctorCheck {
	return doctorCheck{Name: name, Status: doctorFail, Detail: detail, Fix: fix}
}
func doctorSkipped(name, detail string) doctorCheck {
	return doctorCheck{Name: name, Status: doctorSkip, Detail: detail}
}

// doctorExec runs a read-only probe and returns trimmed stdout.
// doctorExecGit runs git with the redirecting GIT_* variables scrubbed, like
// every other git call magnum makes.
func doctorExecGit(ctx context.Context, d doctorDeps, timeout time.Duration, env map[string]string, args ...string) (string, error) {
	return doctorCmd(ctx, d, execx.Cmd{Name: "git", Args: args, Env: env, Unset: gitx.ScrubbedEnv(), Timeout: timeout, Label: "doctor"})
}

// doctorShellProbe asks an interactive doctorShell (`zsh -ic script` on
// macOS) what the user's shell config defines, detached from the terminal
// doctor runs in (NoTTY), as the daemon asks it under launchd.
func doctorShellProbe(ctx context.Context, d doctorDeps, timeout time.Duration, script string) (string, error) {
	return doctorCmd(ctx, d, execx.Cmd{Name: doctorShell(d), Args: []string{"-ic", script}, Timeout: timeout, NoTTY: true, Label: "doctor"})
}

// doctorShell is the shell doctor asks what the user's shell config
// defines, the agents' panes' own: zsh on macOS, elsewhere the user's login
// shell (execx.LoginShellOf: $SHELL, bash on a server).
func doctorShell(d doctorDeps) string {
	if execx.OnMac() {
		return "zsh"
	}
	getenv := d.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	return execx.LoginShellOf(execx.HostOS(), getenv)
}

func doctorExec(ctx context.Context, d doctorDeps, timeout time.Duration, dir string, env map[string]string, name string, args ...string) (string, error) {
	return doctorCmd(ctx, d, execx.Cmd{Name: name, Args: args, Dir: dir, Env: env, Timeout: timeout, Label: "doctor"})
}

// doctorCmd runs a read-only probe cmd through doctor's runner, offline for
// mise (doctorOffline), and returns trimmed stdout; a failed exit's error is
// the first line of its stderr, redacted, when it wrote one.
func doctorCmd(ctx context.Context, d doctorDeps, cmd execx.Cmd) (string, error) {
	if d.Run == nil {
		return "", errors.New("no runner")
	}
	res, err := d.Run.Run(ctx, doctorOffline(cmd))
	if err != nil {
		var ee *execx.ExitError
		if errors.As(err, &ee) && strings.TrimSpace(ee.Stderr) != "" {
			return res.Out(), fmt.Errorf("%s", textx.FirstLine(execx.Redact(ee.Stderr)))
		}
		return res.Out(), err
	}
	return res.Out(), nil
}

// doctorOffline returns cmd with MISE_OFFLINE=1 in a copy of its env, the
// caller's keys kept. Doctor installs nothing, and a mise shim on PATH
// (clauth, agent-browser, any tool a checkout pins) installs a pinned version
// that is missing when it runs; offline, mise answers with what this machine
// has and reaches no network. A program that is not mise ignores it.
func doctorOffline(cmd execx.Cmd) execx.Cmd {
	env := make(map[string]string, len(cmd.Env)+1)
	maps.Copy(env, cmd.Env)
	env["MISE_OFFLINE"] = "1"
	cmd.Env = env
	return cmd
}

// doctorOfflineRunner runs every command with doctorOffline: the ones
// doctor runs without doctorCmd and the ones other packages build on its
// runner (git, the process table, needs_command, the app's clients).
type doctorOfflineRunner struct{ inner execx.Runner }

func (r doctorOfflineRunner) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	return r.inner.Run(ctx, doctorOffline(c))
}

// doctorOfflineRun is run wrapped in doctorOfflineRunner once; nil stays nil.
func doctorOfflineRun(run execx.Runner) execx.Runner {
	if _, ok := run.(doctorOfflineRunner); ok || run == nil {
		return run
	}
	return doctorOfflineRunner{run}
}

// doctorOfflineApp gives the App doctor opens a runner that is offline for
// mise, so the commands its own clients run (launchctl, the inventory's
// git, the identities' gh) are too: the runner a test put in opts, else
// app.New's own.
func doctorOfflineApp(opts *app.Options) {
	if opts.Runner == nil {
		opts.Runner = &execx.Real{Log: app.Printf{Logger: opts.Logger, Level: slog.LevelInfo, Src: "exec"}}
	}
	opts.Runner = doctorOfflineRun(opts.Runner)
}

// doctorWhiteboard checks what the whiteboard job needs once a watch has
// whiteboards on (config.WhiteboardFor; off everywhere is a SKIP that runs
// nothing): the `whiteboard` CLI on PATH, with the version it reports
// (`whiteboard version --json`), and a Whiteboard server that answers
// (engine.WhiteboardStatusCmd: Whiteboard Desktop, or `whiteboard server
// start`). A missing CLI fails: the job cannot run at all. A server that is
// down only warns: the daemon skips the whiteboard of each review it posts
// until one runs, and the next posted review is the next chance.
func doctorWhiteboard(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "whiteboard"
	cfg := d.Config
	var on []string
	for i := range cfg.Watches {
		if cfg.WhiteboardFor(&cfg.Watches[i]) {
			on = append(on, cfg.Watches[i].Owner)
		}
	}
	if len(on) == 0 {
		return []doctorCheck{doctorSkipped(name, "whiteboards are off (whiteboard = false in [pipeline] and every [[watch]])")}
	}
	who := fmt.Sprintf("whiteboards are on for %s %s", textx.Plural(len(on), "watch", "watches"), strings.Join(on, ", "))
	out, err := doctorCmd(ctx, d, execx.Cmd{Name: engine.WhiteboardCommand, Args: []string{"version", "--json"}, Timeout: 15 * time.Second, Probe: true, Label: "doctor"})
	if err != nil {
		return []doctorCheck{doctorFailed(name, fmt.Sprintf("`whiteboard` is not on PATH (%s): %s", who, err.Error()),
			"install dev.fast Whiteboard and put its `whiteboard` CLI on PATH")}
	}
	label := engine.WhiteboardCommand
	var v struct {
		Version string `json:"version"`
	}
	if json.Unmarshal([]byte(out), &v) == nil && strings.TrimSpace(v.Version) != "" {
		label += " " + textx.FirstLine(strings.TrimSpace(v.Version))
	}
	if _, err := doctorCmd(ctx, d, engine.WhiteboardStatusCmd()); err != nil {
		return []doctorCheck{doctorWarned(name, fmt.Sprintf("Whiteboard is not running: the job skips whiteboards until Whiteboard Desktop or `whiteboard server start` runs (%s is on PATH; %s; %s)",
			label, who, err.Error()), "start Whiteboard Desktop, or run `whiteboard server start`")}
	}
	return []doctorCheck{doctorOK(name, fmt.Sprintf("%s is on PATH and Whiteboard runs (%s)", label, who))}
}

func doctorConfig(ctx context.Context, d doctorDeps) []doctorCheck {
	cfg := d.Config
	sources := configSources(cfg, d.ConfigFile, d.Layout)
	detail := fmt.Sprintf("config %s: %d watches, %d identities, %d pools", sources, len(cfg.Watches),
		len(cfg.Identities), len(cfg.Pools))
	if d.Store != nil {
		if v, err := d.Store.SchemaVersion(ctx); err == nil {
			detail += fmt.Sprintf("; registry %s (schema v%d)", inspTilde(d.Layout.DB()), v)
		}
	}
	out := []doctorCheck{doctorOK("config", detail)}
	for _, s := range cfg.Sources {
		if legacy := d.Layout.Config(); legacy != "" && s == legacy {
			out = append(out, doctorWarned("config location", inspTilde(s)+" replaces the built-in defaults (a checkout from before they were built in)",
				"keep your settings in "+inspTilde(d.Layout.UserConfig)+" and remove "+inspTilde(s)+" unless it is a complete config on purpose"))
		}
	}
	for _, w := range cfg.Warnings() {
		out = append(out, doctorWarned("config warning", w, ""))
	}
	if _, err := os.Stat(d.Layout.Binary()); err != nil {
		fix := "brew reinstall zhuravel/tap/magnum"
		if d.Layout.Home != "" {
			fix = "cd " + inspTilde(d.Layout.Home) + " && go build -o bin/magnum ./cmd/magnum"
		}
		runs := "launchd"
		if d.Systemd != nil {
			runs = "its systemd unit"
		}
		out = append(out, doctorWarned("binary", "no binary at "+inspTilde(d.Layout.Binary())+" ("+runs+" runs it)", fix))
	}
	return out
}

// configSources names what the configuration was read from: "base + user"
// (cfg.Sources), else the file given, else the layout's default.
func configSources(cfg *config.Config, file string, l paths.Layout) string {
	if cfg != nil && len(cfg.Sources) > 0 {
		parts := make([]string, len(cfg.Sources))
		for i, s := range cfg.Sources {
			parts[i] = inspTilde(s)
		}
		return strings.Join(parts, " + ")
	}
	if file != "" {
		return inspTilde(file)
	}
	return config.BuiltinDefaults
}
