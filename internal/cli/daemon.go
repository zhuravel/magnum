package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/textx"
)

const daemonUsage = "daemon [--once] [--dry-run [--json]] [--log-level LEVEL]"

func newDaemonCmd(c *Context) *cobra.Command {
	var f daemonFlags
	cmd := newCommand(groupDaemon, daemonUsage, "run the review daemon in the foreground (what launchd runs)",
		"Run the review daemon in the foreground; the launchd agent runs exactly this (through `mise exec` only "+
			"while an App identity reads its key from an environment variable mise provides: private_key_env). It "+
			"polls GitHub, schedules and runs review rounds in herdr panes, answers CLI requests and releases "+
			"storage of closed PRs until SIGTERM or ctrl+c. Only one daemon runs per home: a second one exits "+
			"at once. --once runs startup and one tick, waits for the rounds and heavy jobs it started, then "+
			"exits; --dry-run makes every decision but changes nothing and prints the planned side effects on exit.",
		func(pos []string) int { return runDaemonCmd(c, f, pos) })
	fs := cmd.Flags()
	fs.BoolVar(&f.once, "once", false, "run startup and one tick, wait for the rounds and heavy jobs it started, then exit")
	fs.BoolVar(&f.dry, "dry-run", false, "make every decision but change nothing; print the planned side effects on exit")
	fs.BoolVar(&f.json, "json", false, "with --dry-run: print the plan as JSON")
	fs.StringVar(&f.level, "log-level", "info", "log level: debug, info, warn or error")
	_ = cmd.RegisterFlagCompletionFunc("log-level", cobra.FixedCompletions([]cobra.Completion{"debug", "info", "warn", "error"}, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

// daemonFlags are the raw `magnum daemon` flags.
type daemonFlags struct {
	once, dry, json bool
	level           string
}

// daemonOptions are the parsed `magnum daemon` flags.
type daemonOptions struct {
	Once     bool
	DryRun   bool
	JSON     bool
	LogLevel slog.Level
	// Engine are the engine options runDaemonCmd prepares (daemonEngineOptions).
	Engine engine.Options
}

// daemonDryRunReport is what a dry run would have done: the engine's
// planned side effects and the mutating commands execx.DryRun held back
// (redacted).
type daemonDryRunReport struct {
	Ops      []engine.PlannedOp `json:"ops"`
	Commands []string           `json:"commands"`
}

func runDaemonCmd(c *Context, f daemonFlags, pos []string) int {
	if !daemonGroupNoArgs(c, "daemon", daemonUsage, pos) {
		return 2
	}
	opts := daemonOptions{Once: f.once, DryRun: f.dry, JSON: f.json}
	if err := opts.LogLevel.UnmarshalText([]byte(f.level)); err != nil {
		fmt.Fprintf(c.Stderr, "magnum daemon: --log-level %q: use debug, info, warn or error\n", f.level)
		return 2
	}
	if opts.JSON && !opts.DryRun {
		fmt.Fprintln(c.Stderr, "magnum daemon: --json only applies with --dry-run")
		return 2
	}
	if err := checkConfigAndPrompts(c); err != nil {
		refuseDaemonStart(c, err)
		return 1
	}
	opts.Engine = daemonEngineOptions(c, opts)

	// engine.Run installs the SIGTERM/SIGINT/SIGUSR1 handlers and returns nil
	// on a stop signal and when another daemon already holds the lock, so
	// launchd (KeepAlive SuccessfulExit=false) does not restart those exits.
	rep, err := daemonSys.runEngine(context.Background(), c, opts)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum daemon: %v\n", err)
		return 1
	}
	if opts.DryRun {
		if opts.JSON {
			return writeDaemonDryRunJSON(c, rep)
		}
		renderDaemonDryRun(c.Stdout, rep)
	}
	return 0
}

// refuseDaemonStart reports why the daemon will not start (an invalid
// configuration, a prompt this build cannot render) where a reader looks
// first: stderr, which launchd appends to launchd.log, and the daemon's own
// log as its newest line. launchd restarts a non-zero exit after its
// throttle, so the error repeats there until the configuration is fixed.
func refuseDaemonStart(c *Context, err error) {
	file := c.Layout.Config()
	if file == "" || !fsx.Exists(file) {
		file = c.Layout.UserConfig
	}
	fix := fmt.Sprintf("correct the config file (%s) or the prompt files, check with `magnum config`, then `magnum daemon-restart`", inspTilde(file))
	fmt.Fprintf(c.Stderr, "magnum daemon: refusing to start: %v\nfix: %s\n", err, fix)
	if !c.Layout.Valid() {
		return
	}
	path := c.Layout.DaemonLog()
	if mkErr := os.MkdirAll(filepath.Dir(path), 0o700); mkErr != nil {
		return
	}
	f, ferr := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if ferr != nil {
		fmt.Fprintf(c.Stderr, "magnum daemon: cannot record this in %s: %v\n", path, ferr)
		return
	}
	defer f.Close()
	slog.New(slog.NewJSONHandler(f, nil)).Error("magnum daemon refusing to start", "err", execx.Redact(err.Error()), "fix", fix)
}

// daemonAppOptions are the App options of the daemon process. Daemon is set
// here and nowhere else: the daemon owns daemon.log and is the only process
// that rotates it. So is its scratch space (the review daemon's root, "r",
// on each checkout's volume; none for a dry run): its panes' TMPDIR.
func daemonAppOptions(c *Context, o daemonOptions) app.Options {
	opts := app.Options{DryRun: o.DryRun, LogLevel: o.LogLevel, Daemon: true}
	if c.Stderr != os.Stderr {
		opts.Stderr = c.Stderr // otherwise app mirrors to os.Stderr only when it is a terminal
	}
	if home := inspHome(); !o.DryRun && home != "" && !testing.Testing() { // a test binary never makes folders in the home folder
		opts.Scratch = scratch.New(scratch.Review, home)
		opts.Docker = true // the Docker stacks agents start in their folders end before the folders go
	}
	if !o.DryRun && !testing.Testing() { // the check of the machine's services (engine/services.go): only the daemon dials, a test never
		opts.Services = services.New(services.Dial, os.Getenv("MAGNUM_MYSQL_DSN"), nil)
	}
	return opts
}

// runDaemonEngine is the real RunEngine: one App for the process, the engine
// in the foreground until a stop signal (or after one tick with --once).
func runDaemonEngine(ctx context.Context, c *Context, o daemonOptions) (daemonDryRunReport, error) {
	// engine.Run installs its own handlers; this one covers a stop signal
	// that arrives while app.New is still wiring (Run then returns nil at
	// once instead of the process dying with "killed by signal").
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// A locale when launchd gave none, and with [daemon] shell_path the login
	// shell's PATH, join the daemon's environment before anything runs; the
	// engine records the PATH at its start, and reads it again while it
	// timed out (daemonEngineEnv).
	eo := o.Engine
	eo.Once = o.Once
	locale, eo := daemonEngineEnv(ctx, c.Config, eo)
	// The daemon lock and the agents' hook listener come before the App,
	// whose agents managers give their panes the socket only while a
	// listener reads it (engine.ClaimDaemon); Run holds the lock from here.
	claim, eo, aopts, err := claimDaemon(c, o, eo)
	if err != nil {
		return daemonDryRunReport{}, err
	}
	defer claim.Release()
	unmarkStopped(c, needyou.DaemonReview)
	a, err := daemonApp(ctx, c, o, aopts)
	if err != nil {
		return daemonDryRunReport{}, err
	}
	defer a.Close() // before anything else can return: the registry, the log and the clients
	locale.log(a.Logger)
	defer startRunawayGuard(ctx, o, runawayOptions(c.Config, c.Layout, a.Runner, a.Logger))() // daemon_runaway.go: ends before a.Close
	// An installed binary's herdr plugin copy follows the binary: an upgrade
	// brings new actions to a plugin `magnum install --plugin` wrote.
	if dir := pluginDir(c.Layout); !o.DryRun && dir != c.Layout.Home && fsx.Exists(filepath.Join(dir, "herdr-plugin.toml")) {
		if _, err := writePluginFiles(dir); err != nil {
			fmt.Fprintf(c.Stderr, "magnum daemon: refresh the herdr plugin in %s: %v\n", dir, err)
		}
	}
	e := engine.FromApp(a, daemonGate(c, a), daemonNeeds(c, a), func(d *engine.Deps) {
		if a.Runner != nil {
			d.Boot = machineBoot(a.Runner) // control.go: sysctl on macOS, /proc elsewhere
		}
	})
	err = e.Run(ctx, eo)
	var rep daemonDryRunReport
	if o.DryRun {
		rep.Ops = e.Planned()
		if a.DryRunner != nil {
			for _, cmd := range a.DryRunner.Planned {
				rep.Commands = append(rep.Commands, execx.Redact(cmd.String()))
			}
		}
	}
	return rep, err
}

// daemonApp is the review daemon's App (options aopts) with magnum's own
// servers its panes need brought up: after a reboot nothing else starts
// herdr-core's core. First the server [panes] runs the panes on, before
// the App opens them; then the server of the place the registry records
// while a move from it is owed, which waits for that server to park what
// it holds there. A dry run (o.DryRun) brings none up.
func daemonApp(ctx context.Context, c *Context, o daemonOptions, aopts app.Options) (*app.App, error) {
	paneServerAtStart(ctx, c, "daemon", c.Config.PanesBackend(), o.DryRun)
	watchServersAtStart(ctx, c, o.DryRun) // panes_server.go: bridge S13
	a, err := app.New(c.Config, c.Layout, aopts)
	if err != nil {
		return nil, err
	}
	recordedServerAtStart(ctx, c, "daemon", a.Panes.Binding, c.Config.ReviewPanes(), o.DryRun)
	if a.Router != nil {
		routedServersAtStart(ctx, c, a.Router.Destinations(), o.DryRun)
	}
	return a, nil
}

// daemonEngineEnv readies the review daemon's environment (daemonEnv) and
// gives its engine options eo the start's read of the login shell's PATH
// (engine.Options.ShellPATH) and, while that read answered nothing in time,
// the retry that reads it again (shellPATHWatch.run, the factory daemon's
// too), which the engine runs after it recorded the start's read, through
// its own writer of that record.
func daemonEngineEnv(ctx context.Context, cfg *config.Config, eo engine.Options) (localeSet, engine.Options) {
	locale, shell := daemonEnv(ctx, cfg)
	eo.ShellPATH = shell.state()
	if shell.retrying() {
		eo.ShellPATHRetry = shell.run
	}
	return locale, eo
}

// claimDaemon is the daemon process's claim (engine.ClaimDaemon) with the
// engine options eo and the App's options (daemonAppOptions) that use it:
// Run holds the claim's lock instead of taking it a second time
// (engine.Options.Claim; a second take in the same process finds the lock
// held, and Run would exit as a second daemon does), and the App's panes
// get its listener's socket (app.Options.HookSocket, "" without a listener:
// no pane gets the hook env). A dry run claims nothing, since it takes no
// lock and must leave a live daemon's hook socket alone (the claim replaces
// a socket at its path).
func claimDaemon(c *Context, o daemonOptions, eo engine.Options) (*engine.Claim, engine.Options, app.Options, error) {
	ao := daemonAppOptions(c, o)
	if o.DryRun {
		return nil, eo, ao, nil
	}
	claim, err := engine.ClaimDaemon(c.Layout)
	if err != nil {
		return nil, eo, ao, err
	}
	eo.Claim, ao.HookSocket = claim, claim.HookSocket()
	return claim, eo, ao, nil
}

// daemonEngineOptions are the engine options of the daemon process: its
// build (recorded for the CLI's skew check: the version stamped into this
// binary and the binary launchd starts), the check a new build on disk passes
// before the daemon restarts on it, and whether launchd runs this daemon
// (it sets XPC_SERVICE_NAME to the job's label) or a systemd unit does
// (supervisedBy), which restart_on_new_build needs to start it again.
func daemonEngineOptions(c *Context, o daemonOptions) engine.Options {
	run := daemonSys.runner(false, c.Stdout)
	opts := engine.Options{Once: o.Once, Build: engine.CurrentBuild(c.Version, c.Layout.Binary()),
		Supervised: supervisedBy(daemonSys.Getenv, launchd.DefaultLabel)}
	if !o.DryRun {
		opts.CheckBuild = newBuildCheck(c, run)
	}
	return opts
}

func writeDaemonDryRunJSON(c *Context, rep daemonDryRunReport) int {
	if rep.Ops == nil {
		rep.Ops = []engine.PlannedOp{}
	}
	if rep.Commands == nil {
		rep.Commands = []string{}
	}
	enc := json.NewEncoder(c.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rep); err != nil {
		fmt.Fprintf(c.Stderr, "magnum daemon: %v\n", err)
		return 1
	}
	return 0
}

// renderDaemonDryRun prints the planned side effects as tables.
func renderDaemonDryRun(w io.Writer, rep daemonDryRunReport) {
	fmt.Fprintf(w, "dry run: %s, %s (nothing was changed)\n",
		textx.Count(len(rep.Ops), "planned action", "planned actions"),
		textx.Count(len(rep.Commands), "command", "commands"))
	if len(rep.Ops) > 0 {
		fmt.Fprintln(w)
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "TIME\tSUBJECT\tACTION\tDETAIL")
		for _, op := range rep.Ops {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", op.At.Local().Format("15:04:05"), op.Subject, op.Action,
				strings.ReplaceAll(execx.Redact(op.Detail), "\n", " "))
		}
		_ = tw.Flush()
	}
	if len(rep.Commands) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "COMMANDS")
		for _, cmd := range rep.Commands {
			fmt.Fprintln(w, "  "+cmd)
		}
	}
}
