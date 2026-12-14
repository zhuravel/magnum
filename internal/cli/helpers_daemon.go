package cli

// Shared helpers of the daemon command group: daemon, install, uninstall and
// daemon-restart.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
)

// defaultMisePath is used when `command -v mise` finds nothing.
const defaultMisePath = "/opt/homebrew/bin/mise"

// daemonGroupSys holds the process-level seams of the daemon command group.
// Tests replace daemonSys; production uses the real system.
type daemonGroupSys struct {
	// Runner runs every subprocess; nil means execx.Real.
	Runner execx.Runner
	// UID is the launchd GUI domain owner (os.Getuid).
	UID func() int
	// UserHome is the user's home directory (LaunchAgents, PATH, HOME).
	UserHome func() (string, error)
	// Getenv reads MAGNUM_CONFIG and HERDR_BIN_PATH, and the daemon's SHELL
	// and PATH ([daemon] shell_path).
	Getenv func(string) string
	// Setenv sets the daemon's own PATH ([daemon] shell_path); nil means
	// os.Setenv.
	Setenv func(key, value string) error
	// Kill signals a process (syscall.Kill).
	Kill func(pid int, sig syscall.Signal) error
	// DaemonPID reads the daemon pidfile (engine.DaemonPID); FactoryPID the
	// factory daemon's (factory.DaemonPID, when nil).
	DaemonPID   func(paths.Layout) (int, error)
	FactoryPID  func(paths.Layout) (int, error)
	FactoryKick func(paths.Layout) (int, error)
	// Sleep waits d between polls, and between two reads of the login
	// shell's PATH (shellPATHWatch); it returns ctx's error, at once, when
	// ctx ends first (ctrl+c, the daemon's stop), and nil otherwise; nil
	// means actSleep. Now is the clock of those reads' times; nil means
	// time.Now.
	Sleep func(ctx context.Context, d time.Duration) error
	Now   func() time.Time
	// Signals is the context a command of the group runs under, ended by
	// ctrl+c, SIGTERM or SIGHUP; nil means signalContext.
	Signals func() (context.Context, context.CancelFunc)
	// RunEngine runs the daemon in the foreground (app.New + engine.Run);
	// nil means runDaemonEngine, which reads daemonSys itself.
	RunEngine func(ctx context.Context, c *Context, o daemonOptions) (daemonDryRunReport, error)
	// FocusAgent focuses an agent's pane inside the herdr session on socket
	// (herdr.Client.AgentFocus); nil means the real herdr. It runs on herdr
	// alone: off herdr a pane is shown through its backend (ShowPane).
	FocusAgent func(ctx context.Context, socket, target string) error
	// ShowPane shows a pane of magnum's panes on binding b off herdr, its
	// backend's app raised (showPaneOn on Runner); nil means showPaneOn.
	ShowPane func(ctx context.Context, cfg *config.Config, b terminal.Endpoint, pane string) (app.Shown, error)
	// RestartEvent records an event of daemon-restart's reload, best effort;
	// nil means Context.writeRestartEvent, the registry's write (which may
	// wait for a busy registry).
	RestartEvent func(ctx context.Context, c *Context, level, kind, msg string)
	// ReviewTick reads the begin and the end of the review daemon's last
	// tick and the start and the pid of the daemon running then (the
	// registry's daemon.last_tick, daemon.tick_ended, daemon.started_at and
	// daemon.pid, read-only; zero for none) and FactoryTick the factory
	// daemon's (factory.ReadTick), which daemon-restart and `factory
	// install` wait on (first_tick.go); nil means the real reads.
	ReviewTick  func(ctx context.Context, c *Context) (reviewTick, error)
	FactoryTick func(l paths.Layout) (factory.TickRecord, bool, error)
	// Volumes names the volumes other than the boot volume that paths are
	// on (stall.Detector.Volumes); nil means this machine's mount table.
	Volumes func(paths []string) []string
	// Mounted reports whether a volume Volumes names is mounted now; nil
	// means this machine's mount table (stall.Detector.Mounted).
	Mounted func(volume string) bool
	// ScratchPane opens the volume probe's place on magnum's server of a
	// backend (pane_volumes.go); nil means openScratch, on [rex]'s and
	// [herdr_core]'s sockets.
	ScratchPane scratchOpener
	// HCHello asks the herdr-core core on socket for its hello (panes_server.go);
	// nil means hcterm's, over the socket, which never starts a core.
	HCHello func(ctx context.Context, socket string) (hcterm.Hello, error)
	// IsDir reports whether a folder exists, for the user's /run/user/<uid>
	// off macOS (runtimeDir); nil means this machine's folders.
	IsDir func(path string) bool
	// GOOS is the system the commands run on (runtime.GOOS), which picks
	// what runs the daemons (supervisor.go: launchd on darwin, systemd off
	// it) and where the boot is read; nil means darwin, so a test's
	// daemonGroupSys that sets none takes launchd's paths on any host.
	GOOS func() string
	// ProcRoot is where Linux's /proc is read off macOS (the boot's id and
	// time, control.go: machineBoot); "" means /proc.
	ProcRoot string
}

// runtimeDir is the user's runtime directory off macOS with the
// environment getenv (execx.RuntimeDirOf: XDG_RUNTIME_DIR, else UID's
// /run/user folder when IsDir finds it), "" on macOS and where there is none.
func (s daemonGroupSys) runtimeDir(getenv func(string) string) string {
	uid := os.Getuid
	if s.UID != nil {
		uid = s.UID
	}
	return execx.RuntimeDirOf(execx.HostOS(), getenv, uid(), s.IsDir)
}

// focusAgent focuses the pane of agent target in the herdr session on socket
// (FocusAgent, else herdr's agent focus).
func (s daemonGroupSys) focusAgent(ctx context.Context, socket, target string) error {
	if s.FocusAgent != nil {
		return s.FocusAgent(ctx, socket, target)
	}
	return (&herdr.Client{Socket: socket}).AgentFocus(ctx, target)
}

// showPane shows pane of magnum's panes on binding b off herdr (ShowPane,
// else showPaneOn with the app raised through the commands' runner).
func (s daemonGroupSys) showPane(ctx context.Context, cfg *config.Config, b terminal.Endpoint, pane string) (app.Shown, error) {
	if s.ShowPane != nil {
		return s.ShowPane(ctx, cfg, b, pane)
	}
	return showPaneOn(ctx, cfg, b, s.runner(false, nil), pane, true)
}

// restartEvent records an event of daemon-restart's reload (RestartEvent,
// else c.writeRestartEvent).
func (s daemonGroupSys) restartEvent(ctx context.Context, c *Context, level, kind, msg string) {
	if s.RestartEvent != nil {
		s.RestartEvent(ctx, c, level, kind, msg)
		return
	}
	c.writeRestartEvent(ctx, level, kind, msg)
}

var daemonSys = daemonGroupSys{
	UID:       os.Getuid,
	UserHome:  os.UserHomeDir,
	Getenv:    os.Getenv,
	Setenv:    os.Setenv,
	Kill:      syscall.Kill,
	DaemonPID: engine.DaemonPID,
	Sleep:     actSleep,
	GOOS:      func() string { return runtime.GOOS },
}

// now is the time (Now, else time.Now).
func (s daemonGroupSys) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// factoryPID reads the factory daemon's pidfile (FactoryPID, else
// factory.DaemonPID).
func (s daemonGroupSys) factoryPID(l paths.Layout) (int, error) {
	if s.FactoryPID != nil {
		return s.FactoryPID(l)
	}
	return factory.DaemonPID(l)
}

// signals is the context a command of the group runs under (Signals, else
// signalContext).
func (s daemonGroupSys) signals() (context.Context, context.CancelFunc) {
	if s.Signals != nil {
		return s.Signals()
	}
	return signalContext()
}

// runEngine runs the daemon in the foreground (RunEngine, else
// runDaemonEngine).
func (s daemonGroupSys) runEngine(ctx context.Context, c *Context, o daemonOptions) (daemonDryRunReport, error) {
	if s.RunEngine != nil {
		return s.RunEngine(ctx, c, o)
	}
	return runDaemonEngine(ctx, c, o)
}

// runner returns the subprocess runner for one command. Under --dry-run it
// is wrapped in execx.DryRun, so read-only commands still run and mutating
// ones are printed to out instead.
func (s daemonGroupSys) runner(dry bool, out io.Writer) execx.Runner {
	base := s.Runner
	if base == nil {
		base = &execx.Real{}
	}
	if !dry {
		return base
	}
	return &execx.DryRun{Inner: base, Out: daemonGroupPrinter{w: out}}
}

// daemonGroupPrinter writes execx.DryRun's "would run" lines to a command's
// stdout (the lines arrive already redacted).
type daemonGroupPrinter struct{ w io.Writer }

func (p daemonGroupPrinter) Printf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	line = strings.Replace(line, " (dir=)", "", 1)
	fmt.Fprintln(p.w, strings.TrimRight(line, "\n"))
}

// daemonGroupNoArgs refuses positional arguments; false means the command
// returns 2.
func daemonGroupNoArgs(c *Context, name, usage string, pos []string) bool {
	if len(pos) > 0 {
		fmt.Fprintf(c.Stderr, "magnum %s: unexpected argument %q\nusage: magnum %s\n", name, pos[0], usage)
		return false
	}
	return true
}

// loadDaemonGroupConfig loads config.toml and explains the fix on failure.
func loadDaemonGroupConfig(c *Context, cmd string) bool {
	if err := c.LoadConfig(); err != nil {
		file := c.Layout.Config()
		if file == "" || !fsx.Exists(file) {
			file = c.Layout.UserConfig
		}
		fmt.Fprintf(c.Stderr, "magnum %s: %v\nfix: correct the config file (%s), then check it with `magnum config`\n",
			cmd, err, inspTilde(file))
		return false
	}
	return true
}

// daemonConfigOverride is the config file the daemon must be told about: the
// --config flag or $MAGNUM_CONFIG, made absolute, or "" for the layout's
// default config.toml.
func daemonConfigOverride(c *Context) string {
	file := c.cfgPath
	if file == "" {
		file = daemonSys.Getenv("MAGNUM_CONFIG")
	}
	if file == "" {
		return ""
	}
	file = paths.Expand(file)
	if abs, err := filepath.Abs(file); err == nil {
		file = abs
	}
	if file == c.Layout.Config() {
		return ""
	}
	return file
}

// configFileInUse is the config file config.Load reads for c (--config,
// else $MAGNUM_CONFIG, else the layout's config.toml), made absolute: the
// file `magnum config` and `magnum doctor` report as validated.
func configFileInUse(c *Context) string {
	if f := daemonConfigOverride(c); f != "" {
		return f
	}
	return c.Layout.Config()
}

// resolveMisePath finds mise the way the brief asks (`command -v mise` in a
// plain sh, read-only), falling back to Homebrew's location.
func resolveMisePath(ctx context.Context, run execx.Runner) string {
	res, err := run.Run(ctx, execx.Cmd{
		Name:    "/bin/sh",
		Args:    []string{"-c", "command -v mise"},
		Timeout: 10 * time.Second,
		Label:   "command -v mise",
	})
	if err == nil {
		if p := res.Out(); filepath.IsAbs(p) && !strings.ContainsAny(p, "\n") {
			return p
		}
	}
	return defaultMisePath
}

// miseConfigNames are the files at a checkout's root that give it a mise
// environment: the shared and the local config, each undotted or dotted, as
// mise reads both (https://mise.jdx.dev/configuration.html).
var miseConfigNames = []string{"mise.toml", ".mise.toml", "mise.local.toml", ".mise.local.toml"}

// launchPrefix is what a bare environment (the LaunchAgent, the gh
// extension) puts before the binary: `mise -C <checkout> exec --` while an
// App identity reads its key from an env var (private_key_env without
// private_key_file) that the checkout's mise environment provides, else
// nothing, so an install whose keys are files runs the binary directly.
func launchPrefix(layout paths.Layout, cfg *config.Config, misePath string) []string {
	if layout.Home == "" || cfg == nil || misePath == "" {
		return nil
	}
	if !slices.ContainsFunc(miseConfigNames, func(name string) bool { return fsx.Exists(filepath.Join(layout.Home, name)) }) {
		return nil
	}
	for _, id := range cfg.Identities {
		if id.Kind == "app" && id.PrivateKeyFile == "" && id.PrivateKeyEnv != "" {
			return []string{misePath, "-C", layout.Home, "exec", "--"}
		}
	}
	return nil
}

// launchdPATH is the PATH the LaunchAgent gets (launchd's own is bare).
// It carries mise's shims (codex, claude, node installed with mise), which a
// launchd job running the binary directly, not through `mise exec`, gets no
// other way: the daemon runs `codex login status` and the like itself.
func launchdPATH(userHome string) string {
	shims := filepath.Join(userHome, ".local", "share", "mise", "shims")
	if d := daemonSys.Getenv("MISE_DATA_DIR"); filepath.IsAbs(d) {
		shims = filepath.Join(d, "shims")
	}
	return strings.Join([]string{
		filepath.Join(userHome, ".local", "bin"), shims,
		"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin",
	}, ":")
}

// magnumPlistOptions describes the LaunchAgent of the job label: the review
// daemon's (launchd.DefaultLabel), `<prefix> <binary> daemon`, the
// factory daemon's (factory.LaunchLabel), `<prefix> <binary> factory
// daemon` (prefix: launchPrefix), or the nudges' (nudgeLabel), `<binary>
// nudge run`, its log logs/nudge.log, restarted only after an abnormal exit.
// Each daemon writes and rotates its own log (logs/daemon.log,
// logs/factory.log); launchd's capture of a job's stdout/stderr (crashes,
// output before the logger exists) goes to a file of its own
// (logs/launchd.log, logs/factory-launchd.log) so no two writers share one
// file. HERDR_SOCKET_PATH is herdrSocket when it is set (the factory's
// herdr_socket may be empty: its named session's own socket). MAGNUM_HOME
// is set only for the checkout layout, which it selects. configFile is
// non-empty only for a non-default config (see daemonConfigOverride). Both
// jobs are Interactive (launchd.ProcessTypeInteractive): with no
// ProcessType, or Standard, launchd throttles the CPU and the disk of the
// daemon and of every git, clone and setup command it starts while the
// machine is busy, and Adaptive needs XPC connections the daemons do not
// have. Never put secrets here: the plist is world-readable; keys are files
// or come from mise.
func magnumPlistOptions(label string, layout paths.Layout, userHome string, prefix []string, herdrSocket, configFile string) launchd.Options {
	env := map[string]string{
		"PATH": launchdPATH(userHome),
		"HOME": userHome,
	}
	if herdrSocket != "" {
		env["HERDR_SOCKET_PATH"] = herdrSocket
	}
	if layout.CheckoutLayout() && layout.Home != "" {
		env["MAGNUM_HOME"] = layout.Home
	}
	workDir := layout.Home
	if workDir == "" {
		workDir = userHome
	}
	if configFile != "" {
		env["MAGNUM_CONFIG"] = configFile
	}
	// launchd gives the daemon Apple's ssh-agent socket, not the shell's: a
	// user whose keys live in another agent (1Password, Strongbox, a forwarded
	// agent) gets "Permission denied (publickey)" on every fetch. Carry the
	// installing shell's socket over unless it is Apple's own listener, which
	// launchd provides anyway.
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" && !strings.Contains(sock, "/com.apple.launchd.") {
		env["SSH_AUTH_SOCK"] = sock
	}
	args, capture := []string{"daemon"}, launchd.LogPath(layout.Logs())
	switch label {
	case factory.LaunchLabel:
		args, capture = []string{"factory", "daemon"}, factoryLaunchdLog(layout)
	case nudgeLabel:
		args, capture = []string{"nudge", "run"}, layout.NudgeLog()
	}
	return launchd.Options{
		Label:            label,
		ProgramArguments: append(append(slices.Clone(prefix), layout.Binary()), args...),
		WorkingDir:       workDir,
		Env:              env,
		StdoutPath:       capture,
		StderrPath:       capture,
		KeepAlive:        true,
		ThrottleSeconds:  int(launchdThrottle / time.Second),
		ProcessType:      launchd.ProcessTypeInteractive,
	}
}

// factoryLaunchdLog is launchd's capture of the factory daemon's stdout and
// stderr, beside the review daemon's (launchd.LogName).
func factoryLaunchdLog(l paths.Layout) string { return filepath.Join(l.Logs(), "factory-launchd.log") }

// herdrPluginEntry is the part of one `herdr plugin list --json` entry magnum
// reads.
type herdrPluginEntry struct {
	ID       string `json:"plugin_id"`
	Root     string `json:"plugin_root"`
	Manifest string `json:"manifest_path"`
	Enabled  bool   `json:"enabled"`
	Version  string `json:"version"`
	Source   struct {
		Kind string `json:"kind"`
	} `json:"source"`
}

// herdrPluginBin is the herdr binary: $HERDR_BIN_PATH (set inside plugin actions)
// or herdr on PATH.
func herdrPluginBin() string {
	if p := daemonSys.Getenv("HERDR_BIN_PATH"); p != "" {
		return p
	}
	return "herdr"
}

// herdrPluginCmd builds a herdr CLI call aimed at the configured server socket.
func herdrPluginCmd(socket string, mutates bool, args ...string) execx.Cmd {
	cmd := execx.Cmd{
		Name:    herdrPluginBin(),
		Args:    args,
		Timeout: time.Minute,
		Mutates: mutates,
		Label:   "herdr " + strings.Join(args[:min(2, len(args))], " "),
	}
	if socket != "" {
		cmd.Env = map[string]string{"HERDR_SOCKET_PATH": socket}
	}
	return cmd
}

// findHerdrPlugin looks the plugin up with `herdr plugin list --plugin <id>
// --json` (read-only).
func findHerdrPlugin(ctx context.Context, run execx.Runner, socket, id string) (herdrPluginEntry, bool, error) {
	res, err := run.Run(ctx, herdrPluginCmd(socket, false, "plugin", "list", "--plugin", id, "--json"))
	if err != nil {
		return herdrPluginEntry{}, false, fmt.Errorf("herdr plugin list: %w", err)
	}
	var out struct {
		Result struct {
			Plugins []herdrPluginEntry `json:"plugins"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.Stdout, &out); err != nil {
		return herdrPluginEntry{}, false, fmt.Errorf("herdr plugin list: unexpected output: %w", err)
	}
	for _, p := range out.Result.Plugins {
		if p.ID == id {
			return p, true, nil
		}
	}
	return herdrPluginEntry{}, false, nil
}

// linkedFrom reports whether the plugin entry is this checkout (link mode
// keeps the checkout itself as plugin_root).
func (p herdrPluginEntry) linkedFrom(dir string) bool {
	return sameResolvedPath(p.Root, dir) || (p.Manifest != "" && sameResolvedPath(filepath.Dir(p.Manifest), dir))
}

// sameResolvedPath compares two directories after resolving symlinks.
func sameResolvedPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	norm := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		}
		return filepath.Clean(p)
	}
	return norm(a) == norm(b)
}

// tabBarSnippet is the optional herdr tab-bar entry that shows
// state/tabbar.txt. magnum only prints it; herdr's config.toml is the user's.
func tabBarSnippet(tabBarFile string) string {
	entry := fmt.Sprintf("{ type = 'command', command = %s, interval_seconds = 6, timeout_seconds = 2 },",
		tabBarTOMLString(tabBarCommand(tabBarFile)))
	return "Optional: show magnum's status in herdr's tab bar. Add this entry to the tab_bar_right array\n" +
		"under [ui] in ~/.config/herdr/config.toml (magnum never edits that file); it shows \"magnum down\"\n" +
		"when the daemon stopped writing the file (an entry that only runs `cat` keeps the last line):\n\n  " + entry + "\n"
}

// tabBarCommand is the sh command herdr runs for the tab bar: the status line
// of the file engine.WriteTabBarFile writes ("<written> <max age>" then the
// line), or "magnum down" when the file is missing, has no timestamp (an
// older daemon) or is older than its max age (three poll intervals, which
// the daemon writes into the file): the daemon is not ticking.
func tabBarCommand(tabBarFile string) string {
	return "f=" + tabBarShellQuote(tabBarFile) + `; { read -r at max && IFS= read -r line; } 2>/dev/null <"$f"; ` +
		`case "$at$max" in ""|*[!0-9]*) echo "magnum down";; *) if [ $(( $(date +%s) - at )) -gt "$max" ]; ` +
		`then echo "magnum down"; else printf "%s\n" "$line"; fi;; esac`
}

// tabBarShellQuote quotes s for sh inside double quotes.
func tabBarShellQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")
	return `"` + r.Replace(s) + `"`
}

// tabBarTOMLString renders s as a TOML literal string when possible, else as a
// basic string.
func tabBarTOMLString(s string) string {
	if !strings.ContainsAny(s, "'\n\r") {
		return "'" + s + "'"
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`)
	return `"` + r.Replace(s) + `"`
}

// migrateGuard is the CLI's store.Options.BeforeMigrate. A build that expects
// a newer registry schema must not migrate the file while a magnum daemon runs
// on it: the daemon exits when the schema changes under it
// (store.SchemaChanged), launchd restarts it at once, and the restart cuts the
// agent turns of its rounds and preempts any drain. The new build takes over
// through `daemon-restart --drain`, which never migrates (it writes one kv
// row) and whose new daemon migrates on start. A stale pidfile naming a
// recycled pid does not count; a live pid that ps cannot identify does. Its
// refusal is a *migrateRefusal, which app.New and the store wrap.
func migrateGuard(layout paths.Layout) func(from, to int) error {
	return func(from, to int) error {
		pid, err := daemonSys.DaemonPID(layout)
		if err != nil || pid == 0 {
			return nil
		}
		comm, args, err := engine.ProcessCommand(context.Background(), daemonSys.runner(false, nil), pid)
		if err == nil && !engine.LooksLikeDaemon(comm, args) {
			return nil
		}
		return &migrateRefusal{from: from, to: to, pid: pid}
	}
}

// migrateRefusal is migrateGuard's refusal to migrate the registry from
// schema from to to while the daemon pid runs on it. Commands print it
// whole (the reason, then its fix); doctor reports the two apart.
type migrateRefusal struct{ from, to, pid int }

// migrateRefusalFix is how the operator gets past a migrateRefusal.
const migrateRefusalFix = "run `magnum daemon-restart --drain` (it waits for the rounds in flight and restarts the daemon on this build, which migrates), then retry"

// reason is the refusal without its fix.
func (e *migrateRefusal) reason() string {
	return fmt.Sprintf("the registry is at schema %d and this build needs %d, but the daemon (pid %d) still runs on it; "+
		"migrating now would make it exit mid-round", e.from, e.to, e.pid)
}

func (e *migrateRefusal) Error() string { return e.reason() + "\nfix: " + migrateRefusalFix }
