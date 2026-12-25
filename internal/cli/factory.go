package cli

// `magnum factory`: the factory daemon's commands. The factory is a second
// daemon in this binary (internal/factory) with its own launchd job, pid,
// lock, log and registry; its commands never touch the review daemon's.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/systemd"
)

const (
	factoryUsage          = "factory [--repo owner/name|name] [--goto key] | factory <daemon|install|uninstall|status|start|answer|override|decide|retry|finish-review|talk|let-go|codex-never|stats|baseline|fix|stack|spans>"
	factoryInstallUsage   = "install [--now | --drain [--timeout D]] [--dry-run]"
	factoryUninstallUsage = "uninstall [--dry-run]"
	factoryStatusUsage    = "status [--json]"
)

func newFactoryCmd(c *Context) *cobra.Command {
	var screen factoryScreenFlags
	cmd := newCommand(groupDaemon, factoryUsage, "the factory: a second daemon that writes code from a Jira key or a prompt",
		"The factory takes a Jira key or a free prompt and works it up to a PR ready for review, with agents in a "+
			"herdr session of its own ([factory] herdr_session). It is a second daemon with its own launchd job "+
			"("+factory.LaunchLabel+"), registry, pid, lock and log (logs/factory.log), apart from the review "+
			"daemon's: `magnum factory install` loads the job (and reloads it once, restarting a running factory "+
			"daemon on this build), `uninstall` removes it, `status` lists the tasks, `start` hands it a task, "+
			"`answer` answers a task's questions, `decide` decides on a task's ready card, `retry` lets a task that "+
			"waits on you go on, `finish-review` ends a task's local review after its round in flight, `talk` starts a task's liaison and steps into its pane, `let-go` lets go of a "+
			"prompt whose delivery is unknown, `codex-never` marks a task never for Codex, `stats` counts what the factory still asks of you against the baseline that "+
			"`baseline` froze, `fix` runs the switch day's checks of its fixes against magnum's, `stack` stacks a task on another's branch, and `daemon` is what the job runs. With no command, in a terminal, `magnum factory` opens "+
			"the factory's screen: one line per task, grouped by who it waits on, and the cards behind them (? lists "+
			"its keys). --goto <key> opens it on the card of that wait on you (`magnum goto` runs it so when no factory "+
			"screen of yours runs).",
		func(pos []string) int {
			if len(pos) == 0 {
				if inspScreen(c) {
					return runFactoryScreen(c, screen)
				}
				return inspUsage(c, "factory", "which factory command?", "<daemon|install|uninstall|status|start|answer|override|decide|retry|finish-review|talk|let-go|codex-never|stats|baseline|fix|stack|spans>")
			}
			return inspUsage(c, "factory", fmt.Sprintf("unknown factory command %q", pos[0]), "<daemon|install|uninstall|status|start|answer|override|decide|retry|finish-review|talk|let-go|codex-never|stats|baseline|fix|stack|spans>")
		})
	cmd.AddCommand(newFactoryDaemonCmd(c), newFactoryInstallCmd(c), newFactoryUninstallCmd(c), newFactoryStatusCmd(c),
		newFactoryStartCmd(c), newFactoryAnswerCmd(c), newFactoryOverrideCmd(c), newFactoryDecideCmd(c), newFactoryRetryCmd(c), newFactoryFinishCmd(c), newFactoryTalkCmd(c), newFactoryLetGoCmd(c), newFactoryCodexNeverCmd(c), newFactoryStatsCmd(c),
		newFactoryBaselineCmd(c), newFactoryFixCmd(c), newFactoryStackCmd(c), newFactorySpansCmd(c))
	addFactoryScreenFlags(c, cmd, &screen)
	return cmd
}

func newFactoryInstallCmd(c *Context) *cobra.Command {
	var dry bool
	var f restartFlags
	cmd := newCommand("", factoryInstallUsage, "write and load the factory daemon's launchd agent",
		"Create the state directories, write the factory daemon's launchd agent (~/Library/LaunchAgents/"+
			factory.LaunchLabel+".plist, running `magnum factory daemon`, its launchd output in "+
			"logs/factory-launchd.log) and load it: bootout, then bootstrap, once. A running factory daemon "+
			"drains (it starts no new launch or effect and ends its tick) and launchd starts it again on this "+
			"build. The binary launchd will run checks the configuration first (`<binary> config`); the install "+
			"is refused when it fails. The restart cuts the work the factory daemon runs off its loop, so while a "+
			"round of the local review, a check of a task's head (the proof and the precheck), a claim of a copy "+
			"or a talk with a liaison runs the install is refused, naming them (they would run again from their "+
			"start); --drain starts nothing new in the factory (no launch, effect, round, check, claim or talk), "+
			"waits for those in flight and for the daemon to hold this drain (a line every 15s, at most --timeout, "+
			"default "+factoryDrainTimeout.String()+", past the "+factory.LocalRoundCap.String()+" a round of the local review "+
			"may run), checks the build again, then installs; --now installs at once. While the drain holds, "+
			"`magnum factory status` and the factory's screen show it as a hold. ctrl+c, or closing the terminal, stops "+
			"the wait and lifts the drain, and the factory daemon lifts a drain whose command is gone (its pid and start "+
			"name it). A factory daemon of an older build keeps no record of its work, so the install is refused for it "+
			"unless --now. Once the job is loaded it waits up to 90s for the new factory daemon's first tick to begin, then up to "+
			"5 minutes from that start (three [factory] poll intervals when longer) for it to end (its tick.json, written by a new pid); "+
			"when either does not come it warns that the new daemon has not ticked (or has not ended its first tick), names a volume other than the boot volume the "+
			"factory's copies are on (macOS may be waiting for you to allow magnum access to it), keeps the install and exits 3. "+
			"With [nudge] on, it restarts the nudges' LaunchAgent (`magnum nudge`) on this build too. "+
			"--dry-run prints the plist and the launchctl calls. Off macOS systemd runs the factory daemon ([factory] "+
			"systemd_unit, which the server's infrastructure writes): after the same check and drain install sends SIGTERM to "+
			"the unit's main process, waits for the new one Restart=always starts and for its first tick as above, and "+
			"writes no plist; --dry-run says which process it would signal.",
		func(pos []string) int { return runFactoryInstallCmd(c, dry, f, pos) })
	cmd.Flags().BoolVar(&dry, "dry-run", false, "print what would be written and run; change nothing")
	addRestartFlags(cmd, &f)
	cmd.Flags().Lookup("now").Usage = "install even while the factory daemon runs a local review round, a check, a claim of a copy, a talk or a QA run (they start over)"
	cmd.Flags().Lookup("drain").Usage = "start nothing new in the factory, wait for the work in flight, then install"
	timeout := cmd.Flags().Lookup("timeout")
	f.timeout, timeout.DefValue = factoryDrainTimeout, factoryDrainTimeout.String()
	return cmd
}

func runFactoryInstallCmd(c *Context, dry bool, f restartFlags, pos []string) int {
	if !daemonGroupNoArgs(c, "factory install", "factory "+factoryInstallUsage, pos) ||
		!f.check(c, "factory install", "factory "+factoryInstallUsage) {
		return 2
	}
	if !loadDaemonGroupConfig(c, "factory install") {
		return 1
	}
	ctx, stop := daemonSys.signals()
	defer stop()
	out := c.Stdout
	run := daemonSys.runner(dry, out)
	fail := func(format string, a ...any) int {
		fmt.Fprintf(c.Stderr, "magnum factory install: "+format+"\n", a...)
		return 1
	}
	if !dry {
		if err := c.Layout.EnsureDirs(); err != nil {
			return fail("create %s: %v\nfix: make it writable, then re-run magnum factory install", c.Layout.State(), err)
		}
	}
	bin := c.Layout.Binary()
	if _, err := os.Stat(bin); err != nil && !dry {
		return fail("%s is missing\nfix: build it with `make build` in the checkout (or install magnum), then re-run magnum factory install", bin)
	}
	if daemonSys.underSystemd() {
		return factoryInstallUnit(ctx, c, run, dry, f)
	}
	userHome, err := daemonSys.UserHome()
	if err != nil {
		return fail("find your home directory: %v\nfix: set HOME, then re-run magnum factory install", err)
	}
	prefix := launchPrefix(c.Layout, c.Config, resolveMisePath(ctx, run))
	plist := launchd.Plist(magnumPlistOptions(factory.LaunchLabel, c.Layout, userHome, prefix, c.Config.Factory.HerdrSocket, daemonConfigOverride(c)))
	path := launchd.AgentPath(userHome, factory.LaunchLabel)
	uid := daemonSys.UID()
	if !verifyBuild(ctx, c, run, "factory install") {
		return 1
	}
	if dry {
		fmt.Fprintf(out, "dry-run: would write %s:\n\n%s\n", path, plist)
		fmt.Fprintf(out, "dry-run: would run launchctl bootout gui/%d/%s, launchctl enable gui/%d/%s, launchctl bootstrap gui/%d %s\n",
			uid, factory.LaunchLabel, uid, factory.LaunchLabel, uid, path)
		return 0
	}
	// The restart cuts what the factory daemon runs off its loop: refused
	// while anything runs, unless --now; --drain waits for it.
	lift, ok := guardFactoryRestart(ctx, c, run, factoryInstallHold, f)
	if !ok {
		return 1
	}
	// A drain can wait hours, while the checkout is rebuilt: the build
	// launchd starts is checked again.
	if f.drain && !verifyBuild(ctx, c, run, "factory install") {
		lift()
		return 1
	}
	// first_tick.go: a tick that ends after this moment, under a pid other
	// than the daemon's the install stops, is the new daemon's.
	began := daemonSys.now()
	old, _ := daemonSys.factoryPID(c.Layout)
	unmarkStopped(c, needyou.DaemonFactory) // it is to run again: a load that fails is an alarm
	if err := launchd.Install(ctx, run, uid, path, plist); err != nil {
		lift()
		return fail("%v\nfix: check `launchctl print gui/%d/%s`, %s and %s, then re-run magnum factory install",
			err, uid, factory.LaunchLabel, c.Layout.FactoryLog(), factoryLaunchdLog(c.Layout))
	}
	fmt.Fprintf(out, "launchd: loaded %s from %s\n", factory.LaunchLabel, path)
	if st, err := launchd.Status(ctx, run, uid, factory.LaunchLabel); err == nil {
		fmt.Fprintf(out, "launchd: %s\n", describeLaunchdState(st))
	}
	fmt.Fprintf(out, "logs: %s (launchd's stdout/stderr: %s)\n", c.Layout.FactoryLog(), factoryLaunchdLog(c.Layout))
	restartNudges(ctx, c, run, uid, "factory install")
	return awaitFirstTick(ctx, c, "factory install", factoryFirstTick(c, old), began)
}

// factoryInstallUnit is `factory install` under systemd, where the
// server's infrastructure writes the factory daemon's unit and magnum
// never does: the build check, the guard of the work in flight (refused
// unless --now, waited for with --drain, and the build checked again after
// a drain), the unit's restart (restartUnit: a SIGTERM to its main process
// and the wait for the new one Restart=always starts), then the wait for
// the new factory daemon's first tick. A unit systemd does not load is
// refused, with nothing stopped.
func factoryInstallUnit(ctx context.Context, c *Context, run execx.Runner, dry bool, f restartFlags) int {
	if !verifyBuild(ctx, c, run, "factory install") {
		return 1
	}
	d := factoryUnitDaemon(c)
	read := func() (systemd.Unit, bool) {
		u, err := showUnit(ctx, run, d.unit)
		switch {
		case err != nil:
			fmt.Fprintf(c.Stderr, "magnum factory install: %v\nfix: check that systemctl answers (`systemctl show %s`), then re-run magnum factory install\n", err, d.unit)
			return u, false
		case !u.Loaded():
			fmt.Fprint(c.Stderr, unitNotLoaded("factory install", d.unit, u))
			return u, false
		}
		return u, true
	}
	u, ok := read()
	if !ok {
		return 1
	}
	if dry {
		fmt.Fprintln(c.Stdout, unitDryRun(d, u))
		return 0
	}
	lift, ok := guardFactoryRestart(ctx, c, run, factoryInstallHold, f)
	if !ok {
		return 1
	}
	// A drain can wait hours, while the checkout is rebuilt and the unit
	// changes: the build and the unit are read again.
	if f.drain {
		if u, ok = read(); !ok || !verifyBuild(ctx, c, run, "factory install") {
			lift()
			return 1
		}
	}
	// first_tick.go: a tick that ends after this moment, under a pid other
	// than the daemon's the install stops, is the new daemon's.
	began := daemonSys.now()
	old, _ := daemonSys.factoryPID(c.Layout)
	if _, code := restartUnit(context.WithoutCancel(ctx), c, run, "factory install", d, u, time.Time{}); code != 0 {
		lift()
		return code
	}
	fmt.Fprintf(c.Stdout, "logs: %s (systemd's capture of its output: %s)\n", d.log, d.journal())
	return awaitFirstTick(ctx, c, "factory install", factoryFirstTick(c, old), began)
}

func newFactoryUninstallCmd(c *Context) *cobra.Command {
	var dry bool
	cmd := newCommand("", factoryUninstallUsage, "unload and delete the factory daemon's launchd agent (keeps its state)",
		"Unload and delete the factory daemon's launchd agent, which stops the factory daemon it runs (it drains "+
			"first). The factory's registry, task directories, copies and log are kept, and the review daemon's job "+
			"is left alone. Off macOS systemd runs the factory daemon, and only the server's admin may stop or remove "+
			"its unit: uninstall refuses and names the admin's helper verb.",
		func(pos []string) int { return runFactoryUninstallCmd(c, dry, pos) })
	cmd.Flags().BoolVar(&dry, "dry-run", false, "print what would be removed; change nothing")
	return cmd
}

func runFactoryUninstallCmd(c *Context, dry bool, pos []string) int {
	if !daemonGroupNoArgs(c, "factory uninstall", "factory "+factoryUninstallUsage, pos) {
		return 2
	}
	if daemonSys.underSystemd() {
		fmt.Fprintf(c.Stderr, "magnum factory uninstall: %s\n", factoryUnitDaemon(c).adminOnly(
			"systemd runs the factory daemon from a unit the server's infrastructure writes: magnum neither stops nor removes it", "stop"))
		return 1
	}
	userHome, err := daemonSys.UserHome()
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory uninstall: find your home directory: %v\nfix: set HOME, then re-run magnum factory uninstall\n", err)
		return 1
	}
	uid := daemonSys.UID()
	path := launchd.AgentPath(userHome, factory.LaunchLabel)
	if dry {
		fmt.Fprintf(c.Stdout, "dry-run: would unload gui/%d/%s and delete %s\n", uid, factory.LaunchLabel, path)
		return 0
	}
	if err := launchd.Uninstall(context.Background(), daemonSys.runner(false, c.Stdout), uid, factory.LaunchLabel, path); err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory uninstall: %v\nfix: run `launchctl bootout gui/%d/%s`, then re-run magnum factory uninstall\n",
			err, uid, factory.LaunchLabel)
		return 1
	}
	markStopped(c, needyou.DaemonFactory)
	fmt.Fprintf(c.Stdout, "launchd: unloaded gui/%d/%s and removed %s\n", uid, factory.LaunchLabel, path)
	return 0
}

func newFactoryStatusCmd(c *Context) *cobra.Command {
	var asJSON bool
	cmd := newCommand("", factoryStatusUsage, "the factory daemon and its tasks",
		"Print whether the factory daemon runs, the holds of the machine it keeps (herdr or infra down, the disk, the "+
			"memory, a drain of `magnum factory install --drain`) and the work it runs that a restart would cut, and list "+
			"the factory's tasks: each one's key (its Jira key, or "+
			"`task <id>` for a free prompt), kind, state, stage and what it waits on. An active task that names no wait "+
			"of its own waits on the hold that stops every stage (herdr down, the machine's infrastructure hold): "+
			"`held: MySQL does not answer (since 17:03)`. A commit the factory kept of a PR it fixes (the fixer's commits "+
			"on no remote that a stop, a release or a claim's switch left on no branch) has a line of its own, `kept commit "+
			"owner/repo#N: …`, with the ref in the repository's main clone and the git command that takes it "+
			"(`kept_commits` in --json). --json prints the same as "+
			"JSON, with that hold as the task's `held_by`, and `needs_you` while the daemon runs: the list `magnum needs --json` "+
			"prints, what the daemon's toast counts as \"N need you\" (needs.json, its last list), the rows its screen's home "+
			"puts in NEEDS YOU and the open PRs magnum's registry says wait on you, one item per PR, what only you can end first, then the oldest, the parts it "+
			"read as `magnum needs --json` says them (factory, review, home_unread: true when the screen's home was not read "+
			"in full, its registry or your own PRs), each with "+
			"its key (a task's id, a PR's owner/repo#N, owner/repo#N QA on <env> for your own PR's staging QA that waits on "+
			"you, factory: and a blocker's), its kind, daemon, line and short wait (each wait of a PR in waits, the key of "+
			"each in keys), its words, its topic, the fixer's report of a PR held for you, its repository, task and PR, since "+
			"when it waits, and the lane (qa or fix) of home's item of your own PR whose wait is the factory's. It "+
			"never creates the factory's registry, and it refuses to migrate one while a factory daemon of an older build "+
			"runs on it.",
		func(pos []string) int { return runFactoryStatusCmd(c, asJSON, pos) })
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// factoryStatusJSON is `magnum factory status --json`. CodexFlags are the
// PRs whose fix work the factory runs no Codex on and no other judge
// reviews, in the board's words (factory.CodexFlagLines: "example/shop#7:
// Codex flagged · never reviewed again"). Fixes are the look's verdicts of fixing or needs you of the
// PRs the factory fixes, in its words (factoryFixItems). KeptCommits are the
// commits the factory kept of the PRs it fixes, each with the git command
// that takes it, in the status's lines (factoryKeptCommits).
type factoryStatusJSON struct {
	Daemon      factoryDaemonJSON `json:"daemon"`
	Daemons     []daemonControl   `json:"daemons"`
	Tasks       []factoryTaskJSON `json:"tasks"`
	CodexFlags  []string          `json:"codex_flags,omitempty"`
	Fixes       []string          `json:"fixes,omitempty"`
	KeptCommits []string          `json:"kept_commits,omitempty"`
	// NeedsYou is what waits on you while the factory daemon runs, the
	// list `magnum needs` prints (factoryNeeds): the items it last listed
	// (needs.json, which its toast's "N need you" counts), its home's rows
	// in NEEDS YOU and the open PRs magnum's registry says wait on you; nil
	// when no daemon runs or the record is another pid's.
	NeedsYou *factoryNeedsJSON `json:"needs_you,omitempty"`
	// Rows are the rows of the factory screen's home, in its order
	// (factoryStatusRows): empty when it has none, left out when they could
	// not be read.
	Rows []factoryRowJSON `json:"rows,omitzero"`
}

// factoryNeedsJSON is factoryStatusJSON's needs_you: when the daemon
// listed what waits on you, which parts of the list were read (the
// factory daemon's list, magnum's registry, the factory screen's home in
// full), as `magnum needs --json` says them, how many there are and each
// of them, what only you can end first, then the oldest wait.
type factoryNeedsJSON struct {
	At         time.Time      `json:"at"`
	Factory    bool           `json:"factory"`
	Review     bool           `json:"review"`
	HomeUnread bool           `json:"home_unread"`
	Count      int            `json:"count"`
	Items      []needyou.Item `json:"items"`
}

// factoryNeeds is what waits on you while the factory daemon pid runs: the
// list it last listed joined with the rows its screen's home puts in NEEDS
// YOU (home: tui.HomeNeeds of the status's own read of home, homeOK when
// it read) and with what
// magnum's registry says waits on you (needs.go: the one list the screens'
// waits lines and `magnum needs` count), at the time the daemon listed it;
// nil for no daemon, no record or another pid's (a daemon that stopped
// left it), with a warning for a record that cannot be read.
func factoryNeeds(c *Context, pid int, home []needyou.Item, homeOK bool) *factoryNeedsJSON {
	if pid <= 0 {
		return nil
	}
	rec, ok, err := factory.ReadNeeds(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory status: warning: %v\n", err)
	}
	if !ok || rec.PID != pid {
		return nil
	}
	review := newReviewNeedsRows(c, nil)
	defer review.close()
	l := needsOf(rec.Items, true, home, homeOK, review.waits(context.Background(), inspNow()), inspNow())
	if l.Items == nil {
		l.Items = []needyou.Item{}
	}
	return &factoryNeedsJSON{At: rec.At, Factory: l.Factory, Review: l.Review, HomeUnread: l.HomeUnread, Count: l.Len(), Items: l.Items}
}

type factoryDaemonJSON struct {
	Running bool              `json:"running"`
	PID     int               `json:"pid,omitempty"`
	Holds   []factoryHoldJSON `json:"holds,omitempty"`
	Work    []factoryWorkJSON `json:"work,omitempty"`
	// ShellPATH is what the running factory daemon took from the login
	// shell's PATH, at its start or on a retry since, as its record in the
	// agents store says it (factoryDaemonPATH.Shell); nil with [daemon]
	// shell_path off and for an older daemon's record.
	ShellPATH *engine.ShellPATH `json:"shell_path,omitempty"`
}

// factoryShellPATH is the running factory daemon pid's read of the login
// shell's PATH, from its record in the agents store; nil for none (the key
// off, an older daemon's record, another pid's).
func factoryShellPATH(c *Context, pid int) *engine.ShellPATH {
	if pid <= 0 {
		return nil
	}
	rec, ok := readFactoryDaemonPATH(context.Background(), c.Layout.FactoryAgentsDB())
	if !ok || rec.PID != pid {
		return nil
	}
	return rec.Shell
}

// factoryHoldJSON is a hold of the machine the running factory daemon keeps:
// repo names the repository an infrastructure hold of its copies holds
// alone (none: the whole machine).
type factoryHoldJSON struct {
	Kind   string    `json:"kind"`
	Repo   string    `json:"repo,omitempty"`
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}

// factoryWorkJSON is work the running factory daemon runs that a restart
// would cut.
type factoryWorkJSON struct {
	Kind  string    `json:"kind"`
	Task  int64     `json:"task"`
	What  string    `json:"what"`
	Since time.Time `json:"since"`
}

// factoryDaemonState reads the holds and the work of the running factory
// daemon pid (holds.json, and work.json when it is pid's); what it cannot
// read is a warning on stderr, and the status goes on.
func factoryDaemonState(c *Context, pid int) ([]factory.Hold, []factory.WorkItem) {
	hs, err := factory.ReadHolds(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory status: warning: %v\n", err)
	}
	rec, ok, err := factory.ReadWork(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory status: warning: %v\n", err)
	}
	if !ok || rec.PID != pid {
		return hs, nil
	}
	return hs, rec.Work
}

type factoryTaskJSON struct {
	ID      int64  `json:"id"`
	Key     string `json:"key"`
	JiraKey string `json:"jira_key,omitempty"`
	Kind    string `json:"kind"`
	Repo    string `json:"repo"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Stage   string `json:"stage"`
	// WaitsWho and WaitsWhat are the task's wait: its own, else the daemon's
	// hold that stops it (HeldBy), as "held" and "MySQL does not answer (since
	// 17:03)".
	WaitsWho  string    `json:"waits_who,omitempty"`
	WaitsWhat string    `json:"waits_what,omitempty"`
	Branch    string    `json:"branch,omitempty"`
	Copy      string    `json:"copy,omitempty"`
	PRNumber  int       `json:"pr_number,omitempty"`
	Updated   time.Time `json:"updated"`
	// HeldBy is the hold of the running factory daemon that stops the task's
	// next step, for an active task that names no wait of its own
	// (factory.StoppingHold): a hold that stops every stage (herdr's, the
	// machine's infrastructure hold), else a drain (`magnum factory install
	// --drain`'s, the one for a reboot); none for any other.
	HeldBy *factoryHoldJSON `json:"held_by,omitempty"`
}

func runFactoryStatusCmd(c *Context, asJSON bool, pos []string) int {
	if !daemonGroupNoArgs(c, "factory status", "factory "+factoryStatusUsage, pos) {
		return 2
	}
	pid := runningFactoryDaemon(c)
	var holds []factory.Hold
	var work []factory.WorkItem
	if pid > 0 {
		holds, work = factoryDaemonState(c, pid)
	}
	var tasks []registry.Task
	var reg *registry.Registry // kept open for the rows of --json
	if fsx.Exists(c.Layout.FactoryDB()) {
		var err error
		if reg, err = openFactoryRegistry(c.Layout); err != nil {
			fmt.Fprintf(c.Stderr, "magnum factory status: %v\n", err)
			return 1
		}
		defer reg.Close()
		tasks, err = reg.Tasks(context.Background())
		if err != nil {
			fmt.Fprintf(c.Stderr, "magnum factory status: %v\n", err)
			return 1
		}
	}
	daemons := factoryStatusDaemons(context.Background(), c, pid) // status_daemons.go
	now := time.Now()
	factoryStatusStalls(context.Background(), c, daemons, now) // status_stall.go: a loop that stopped ticking
	// The fix loops at work (R7): what install waits for beside the
	// daemon's own work, from the factory's registry, read only.
	jobs, err := factoryread.FixJobs(context.Background(), c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory status: warning: %v\n", err)
	}
	autofix := factoryAutofixHolds(c, now) // what keeps autofix off a PR: your stop's hold, a failed start's backoff
	kept := factoryKeptCommits(c)          // the commits a stop, a release or a claim's switch kept (factory_kept.go)
	flags := factoryCodexFlags(c)          // the PRs whose work runs no Codex: magnum's flag, the factory's mark
	fixes := factoryFixItems(c)            // what the factory's fixers work on each PR, and what a final cycle left you
	for _, j := range jobs {               // a loop that has sent no turn yet waits to start (factory_drain.go: fixJobState)
		work = append(work, factory.WorkItem{Kind: factory.WorkFix, Since: j.Since,
			What: fmt.Sprintf("fix loop of %s#%d (%s)", j.Repo, j.Number, fixJobState(j))})
	}
	shell := factoryShellPATH(c, pid)
	if asJSON {
		out := factoryStatusJSON{Daemon: factoryDaemonJSON{Running: pid > 0, PID: pid, ShellPATH: shell}, Daemons: daemons, Tasks: []factoryTaskJSON{},
			CodexFlags: flags, Fixes: fixes, KeptCommits: kept}
		for _, h := range holds {
			out.Daemon.Holds = append(out.Daemon.Holds, factoryHoldJSON{Kind: h.Kind, Repo: h.Repo, Reason: h.Reason, Since: h.Since})
		}
		for _, w := range work {
			out.Daemon.Work = append(out.Daemon.Work, factoryWorkJSON{Kind: w.Kind, Task: w.Task, What: w.What, Since: w.Since})
		}
		for _, t := range tasks {
			j := factoryTaskJSON{ID: t.ID, Key: factory.TaskKey(t), JiraKey: t.JiraKey, Kind: t.Kind,
				Repo: t.Repo, Title: t.Title, State: t.State, Stage: t.Stage, WaitsWho: t.WaitsWho, WaitsWhat: t.WaitsWhat,
				Branch: t.Branch, Copy: t.Copy, PRNumber: t.PRNumber, Updated: t.Updated}
			if h, ok := factory.StoppingHold(holds, t); ok { // no wait of its own: the daemon's hold stops it
				j.WaitsWho, j.WaitsWhat = factory.HoldWait(h, now)
				j.HeldBy = &factoryHoldJSON{Kind: h.Kind, Repo: h.Repo, Reason: h.Reason, Since: h.Since}
			}
			out.Tasks = append(out.Tasks, j)
		}
		var home []needyou.Item
		var homeOK bool
		out.Rows, home, homeOK = factoryStatusRows(c, reg, pid, now) // factory_status_rows.go: the screen's home
		out.NeedsYou = factoryNeeds(c, pid, home, homeOK)
		if err := writeJSON(c.Stdout, out); err != nil {
			fmt.Fprintf(c.Stderr, "magnum factory status: %v\n", err)
			return 1
		}
		return 0
	}
	for _, dc := range daemons {
		fmt.Fprintln(c.Stdout, statusSafe(dc.line(now), 0))
	}
	if pid > 0 {
		line := fmt.Sprintf("factory daemon: running (pid %d)", pid)
		if shell != nil {
			line += ", " + statusSafe(shellPATHText(*shell, now), 0) // daemon_path_retry.go
		}
		fmt.Fprintln(c.Stdout, line)
		for _, h := range holds {
			switch line := h.ServiceLine(now); {
			case line != "": // a service of the machine down past its grace: only you can start it
				fmt.Fprintf(c.Stdout, "needs you: %s\n", statusSafe(line, 0))
			case h.Service.Valid(): // within its grace: its work waits, nothing needs you yet
				_, what := factory.HoldWait(h, now)
				fmt.Fprintf(c.Stdout, "held: %s\n", statusSafe(what, 0))
			case h.Kind == factory.HoldPanes: // a move's reason names its start (factory/panes_move.go)
				fmt.Fprintf(c.Stdout, "held: %s: %s\n", h.Label(), h.Reason)
			case factoryHoldShown(h):
				fmt.Fprintf(c.Stdout, "held: %s: %s (since %s)\n", h.Label(), h.Reason, inspClock(now, h.Since))
			}
		}
		for _, w := range work {
			fmt.Fprintf(c.Stdout, "in flight: %s (since %s)\n", w.What, inspClock(now, w.Since))
		}
	} else {
		fmt.Fprintln(c.Stdout, "factory daemon: not running (`magnum factory install` loads it)")
		for _, w := range work { // the fix loops a daemon that stopped left at work: the next one goes on from them
			fmt.Fprintf(c.Stdout, "in flight, no daemon runs it: %s (the next daemon takes it once its lease ran out)\n", w.What)
		}
	}
	for _, line := range autofix {
		fmt.Fprintln(c.Stdout, "autofix holds "+statusSafe(line, 0))
	}
	for _, line := range kept {
		fmt.Fprintln(c.Stdout, "kept commit "+statusSafe(line, 0))
	}
	for _, line := range flags {
		fmt.Fprintln(c.Stdout, "codex flag "+statusSafe(line, 0))
	}
	for _, line := range fixes {
		fmt.Fprintln(c.Stdout, "fix "+statusSafe(line, 0))
	}
	if len(tasks) == 0 {
		fmt.Fprintln(c.Stdout, "no tasks")
		return 0
	}
	tw := inspTable(c.Stdout)
	fmt.Fprintln(tw, "\nID\tKEY\tKIND\tSTATE\tSTAGE\tWAITS ON")
	for _, t := range tasks {
		waits := "-"
		if h, ok := factory.StoppingHold(holds, t); ok { // no wait of its own: the daemon's hold stops it
			who, what := factory.HoldWait(h, now)
			waits = who + ": " + what
		} else if t.WaitsWho != "" || t.WaitsWhat != "" {
			waits = t.WaitsWho + ": " + t.WaitsWhat
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", t.ID, factory.TaskKey(t), t.Kind, t.State, orDash(t.Stage), waits)
	}
	_ = tw.Flush()
	return 0
}

// factoryAutofixHolds are the PRs the factory fixes whose autofix is held,
// in words with the hold's end, from the look's ledger in the factory's
// registry (read only): your stop's hold of a head and a failed start's
// backoff while it runs ("example/shop#7: you stopped its fix loop at
// b2c3d4e: autofix starts none until …"). A registry that cannot be read
// names none.
func factoryAutofixHolds(c *Context, now time.Time) []string {
	if !fsx.Exists(c.Layout.FactoryDB()) {
		return nil
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		return nil
	}
	defer reg.Close()
	ws, err := reg.PRWorkIn(context.Background(), registry.PRWorkIdle, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview,
		registry.PRWorkPushing, registry.PRWorkReviewing, registry.PRWorkHeld)
	if err != nil {
		return nil
	}
	var out []string
	for _, w := range ws {
		label := fmt.Sprintf("%s#%d: ", w.Repo, w.Number)
		if h := w.Ledger.Stopped; h != nil {
			out = append(out, label+h.Words())
		}
		if f := w.Ledger.StartFail; f != nil && now.Before(f.Next) {
			out = append(out, label+f.Words(now))
		}
	}
	return out
}

// factoryFixItems are the PRs the factory fixes whose look's verdict
// (open.json in each PR work's folder, read only) is fixing or needs you, in
// its words, with what a loop at work's fixers work and what an earlier
// loop's final cycle left you (factory.FixItemsLeft): "example/shop#7:
// fixing: starts a fix loop on 6 threads of people; 1 item waits for you: 1
// review body of a person". A registry that cannot be read, and a verdict
// that does not read, name none.
func factoryFixItems(c *Context) []string {
	if !fsx.Exists(c.Layout.FactoryDB()) {
		return nil
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		return nil
	}
	defer reg.Close()
	ws, err := reg.PRWorkIn(context.Background(), registry.PRWorkIdle, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview,
		registry.PRWorkPushing, registry.PRWorkReviewing, registry.PRWorkHeld)
	if err != nil {
		return nil
	}
	var out []string
	for _, w := range ws {
		b, err := os.ReadFile(filepath.Join(c.Layout.FactoryPRWork(w.Repo, w.Number), "open.json"))
		if err != nil {
			continue
		}
		v, ok := fixwork.ParseOpenVerdict(string(b))
		if !ok || v.Verdict != fixwork.OpenFixing && v.Verdict != fixwork.OpenNeedsYou {
			continue
		}
		out = append(out, fmt.Sprintf("%s#%d: %s: %s%s", w.Repo, w.Number, v.Verdict, v.Why, factory.FixItemsLeft(v, true)))
	}
	return out
}

// factoryCodexFlags are the PRs whose fix work the factory runs no Codex
// on and no other judge reviews, in the board's words (factory.CodexFlagLines: magnum's flag, read
// only, else the factory's own mark on the work), from the factory's
// registry (read only); a registry that cannot be read names none.
func factoryCodexFlags(c *Context) []string {
	if !fsx.Exists(c.Layout.FactoryDB()) {
		return nil
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		return nil
	}
	defer reg.Close()
	return factory.CodexFlagLines(context.Background(), c.Config, reg, factory.NewMagnum(c.Layout, c.Config))
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// runningFactoryDaemon is the pid of the running factory daemon, 0 for
// none: a pidfile whose process ps shows as something else is stale (its
// pid was reused).
func runningFactoryDaemon(c *Context) int {
	pid, err := factoryDaemonPID(context.Background(), c, daemonSys.runner(false, nil))
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory status: warning: %v\n", err)
		return 0
	}
	return pid
}

// openFactoryRegistry opens the factory's registry for a CLI command: one
// that needs a migration is refused while a factory daemon runs on it
// (refuseWhileDaemonRuns).
func openFactoryRegistry(l paths.Layout) (*registry.Registry, error) {
	return registry.Open(l.FactoryDB(), registry.Options{BeforeMigrate: refuseWhileDaemonRuns(l)})
}

// refuseWhileDaemonRuns is the factory CLI's registry.Options.BeforeMigrate:
// a build that needs a newer factory schema must not migrate the registry
// under a running factory daemon, whose queries target the old one. A stale
// pidfile naming a process that is not a factory daemon does not count; a
// live pid that ps cannot identify does; a pidfile that cannot be read
// names no daemon, as the review CLI's migrateGuard reads it. The factory
// daemon migrates the file itself when it starts on the new build.
func refuseWhileDaemonRuns(l paths.Layout) func(from, to int) error {
	return func(from, to int) error {
		pid, _ := daemonSys.factoryPID(l) // an unreadable pidfile names no daemon
		if pid == 0 {
			return nil
		}
		comm, args, err := engine.ProcessCommand(context.Background(), daemonSys.runner(false, nil), pid)
		if err == nil && !factory.LooksLikeFactoryDaemon(comm, args) {
			return nil
		}
		return fmt.Errorf("the factory registry is at schema %d and this build needs %d, but the factory daemon (pid %d) "+
			"still runs on it; migrating now would break the daemon's queries\nfix: run `magnum factory install --drain` (it "+
			"waits for the work in flight and restarts the factory daemon on this build, which migrates), then retry", from, to, pid)
	}
}
