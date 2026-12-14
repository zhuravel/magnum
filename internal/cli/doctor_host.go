package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
)

// doctorStagingWarn is the ~/.codex/.tmp/marketplaces/.staging size worth a warning.
const doctorStagingWarn = 1 << 30

// doctorGOOS is the OS doctor checks for (a seam for tests): the one magnum
// acts for (execx.HostOS: macOS in a test binary).
var doctorGOOS = execx.HostOS()

// doctorTerminal names, on macOS, the Automation permission `magnum open`
// and reveal_on_attention need to focus a herdr client in a terminal magnum
// scripts with AppleScript (Terminal, iTerm2, Ghostty). It does not probe
// it: an AppleScript call starts the terminal
// when it is not running, and before the operator decided macOS asks in a
// dialog that takes focus, while doctor must not open windows or take
// focus. Besides, the permission belongs to the app that sends the events:
// the terminal doctor runs in here, the LaunchAgent's program for the
// daemon, so a probe from doctor would not answer for the daemon's
// reveal_on_attention. WezTerm (`wezterm cli`), a custom launcher and a
// generic terminal need no permission: no line.
func doctorTerminal(_ context.Context, d doctorDeps) []doctorCheck {
	if doctorGOOS != "darwin" {
		return nil
	}
	var app string
	switch reveal.DetectKind(d.Config.Terminal.App) {
	case reveal.KindTerminal:
		app = "Terminal"
	case reveal.KindITerm:
		app = "iTerm"
	case reveal.KindGhostty:
		app = "Ghostty"
	default:
		return nil
	}
	return []doctorCheck{{Name: "terminal", Status: doctorSkip,
		Detail: "terminal " + app + ": scripting not probed (an AppleScript call from doctor could start " + app + " or raise macOS's Automation dialog)",
		Fix: "if `magnum open` brings " + app + " forward without focusing the herdr tab: System Settings → Privacy & Security → Automation → allow " + app +
			" for the app that runs magnum (your terminal; the daemon's entry for reveal_on_attention)"}}
}

// doctorLoginShell checks that a non-interactive login shell sees mise's
// tools. Codex and Claude run their tool commands as `zsh -lc …`, which skips
// .zshrc, and macOS's /etc/zprofile puts /usr/bin first, so the Ruby, Node or
// Python a review needs must come from mise shims activated in ~/.zprofile.
// Off macOS they run in the user's login shell (execx.LoginShellOf: $SHELL,
// bash on a server), which reads its own profile (doctorShimsFix).
//
// Without mise (not on PATH, no [[pool]], a LaunchAgent that does not use
// it) there is nothing to check and it reports SKIP.
func doctorLoginShell(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "login shell"
	if doctorMiseUse(ctx, d) == "" {
		return []doctorCheck{doctorSkipped(name, "mise is not on PATH and neither a [[pool]] nor the LaunchAgent uses it: no shims to check")}
	}
	shims := filepath.Join(d.UserHome, ".local", "share", "mise", "shims")
	if d.Getenv != nil {
		if v := d.Getenv("MISE_DATA_DIR"); v != "" {
			shims = filepath.Join(v, "shims")
		}
	}
	shell, script := "zsh", "print -r -- $PATH"
	if doctorGOOS != "darwin" {
		getenv := d.Getenv
		if getenv == nil {
			getenv = func(string) string { return "" }
		}
		shell, script = execx.LoginShellOf(doctorGOOS, getenv), `printf '%s\n' "$PATH"`
	}
	as := "`" + filepath.Base(shell) + " -lc`"
	out, err := doctorExec(ctx, d, 15*time.Second, "", nil, shell, "-lc", script)
	if err != nil {
		return []doctorCheck{doctorWarned(name, "`"+filepath.Base(shell)+" -lc '"+script+"'` failed: "+err.Error(), "")}
	}
	fix := doctorShimsFix(filepath.Base(shell))
	entries := strings.Split(strings.TrimSpace(textx.FirstLine(out)), ":")
	shimsAt, usrBinAt := -1, len(entries)
	for i, e := range entries {
		switch {
		case e == shims && shimsAt < 0:
			shimsAt = i
		case e == "/usr/bin" && usrBinAt == len(entries):
			usrBinAt = i
		}
	}
	switch {
	case shimsAt < 0:
		return []doctorCheck{doctorFailed(name, as+" does not have "+inspTilde(shims)+" on PATH: agents' tool commands see the system Ruby/Node", fix)}
	case shimsAt > usrBinAt:
		return []doctorCheck{doctorFailed(name, as+" lists "+inspTilde(shims)+" after /usr/bin: agents' tool commands see the system Ruby/Node", fix)}
	}
	return []doctorCheck{doctorOK(name, as+" resolves mise shims before /usr/bin")}
}

// doctorShimsFix is the login-shell check's fix for the login shell named
// shell: the profile a login shell of it reads, and mise's activation of
// its shims there.
func doctorShimsFix(shell string) string {
	switch shell {
	case "zsh":
		return "add `eval \"$(mise activate zsh --shims)\"` to ~/.zprofile (agent tool shells are `zsh -lc`: no .zshrc, /usr/bin first)"
	case "bash":
		return "add `eval \"$(mise activate bash --shims)\"` to ~/.bash_profile (agent tool shells are `bash -lc`: a login bash reads " +
			"~/.bash_profile, else ~/.profile, never ~/.bashrc)"
	}
	return "put mise's shims first on PATH in the profile your login shell " + shell + " reads (`mise activate " + shell + " --shims`)"
}

// doctorMemory reads the machine's memory pressure level and swap now, as
// the daemon samples them (engine.ReadMemoryIn: two sysctl commands on
// macOS, the user slice's PSI and /proc/meminfo on Linux, with the slice
// against its memory.high): a WARN at critical pressure, which slows every
// agent, and a SKIP when the level cannot be read.
func doctorMemory(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "memory"
	if d.Run == nil {
		return nil
	}
	s := engine.ReadMemoryIn(ctx, d.Run, d.MemoryRoot, time.Now())
	pressure := "memory pressure " + engine.PressureName(s.Level)
	if psi := s.PSIText(); psi != "" {
		pressure += " (" + psi + ")"
	}
	swap, slice := s.SwapText(), ""
	if t := s.SliceText(); t != "" {
		slice = ", " + t
	}
	switch {
	case s.Level == engine.MemoryUnknown:
		return []doctorCheck{doctorSkipped(name, pressure+" ("+s.Cause+"), "+swap+slice)}
	case s.Swap == nil:
		swap += " (" + s.Cause + ")"
	}
	detail := pressure + ", " + swap + slice
	if s.Level == engine.MemoryCritical {
		return []doctorCheck{doctorWarned(name, detail,
			"quit what the machine does not need: it swaps, and every agent and test runs slower; `magnum status` counts magnum's live agents (idle ones park after [daemon] park_idle_after)")}
	}
	return []doctorCheck{doctorOK(name, detail)}
}

func doctorDisk(_ context.Context, d doctorDeps) []doctorCheck {
	minGB := d.Config.Daemon.MinFreeDiskGB
	for _, p := range d.Config.Pools {
		minGB = max(minGB, p.MinFreeDiskGB)
	}
	path := d.UserHome
	if path == "" {
		path = d.Layout.State()
	}
	if d.DiskFree == nil {
		return nil
	}
	free, err := d.DiskFree(path)
	if err != nil {
		return []doctorCheck{doctorWarned("disk", "could not read free disk space: "+err.Error(), "")}
	}
	detail := fmt.Sprintf("%s free on the disk holding %s (min %d GB)", tui.HumanBytes(int64(free)), inspTilde(path), minGB)
	if minGB > 0 && free < uint64(minGB)<<30 {
		return []doctorCheck{doctorFailed("disk", detail+": provisioning is refused",
			"free space: `magnum cleanup`, `magnum cleanup --shrink`, or lower min_free_disk_gb in config.toml")}
	}
	return []doctorCheck{doctorOK("disk", detail)}
}

func doctorStaging(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "codex staging"
	if d.UserHome == "" {
		return nil
	}
	dir := filepath.Join(d.UserHome, ".codex", ".tmp", "marketplaces", ".staging")
	if _, err := os.Stat(dir); err != nil {
		return []doctorCheck{doctorOK(name, inspTilde(dir)+" is absent")}
	}
	out, err := doctorExec(ctx, d, 30*time.Second, "", nil, "du", "-sk", dir)
	if err != nil {
		return []doctorCheck{doctorWarned(name, "could not size "+inspTilde(dir)+": "+err.Error(), "")}
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return []doctorCheck{doctorWarned(name, "could not size "+inspTilde(dir), "")}
	}
	kb, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return []doctorCheck{doctorWarned(name, "could not size "+inspTilde(dir)+": "+err.Error(), "")}
	}
	detail := fmt.Sprintf("Codex marketplace staging %s is %s", inspTilde(dir), tui.HumanBytes(kb*1024))
	if kb*1024 >= doctorStagingWarn {
		return []doctorCheck{doctorWarned(name, detail+" (every Codex start clones into it)",
			"while no Codex runs: rm -rf "+inspTilde(dir))}
	}
	return []doctorCheck{doctorOK(name, detail)}
}

func doctorLaunchd(ctx context.Context, d doctorDeps) []doctorCheck {
	if d.Launchd == nil {
		return nil
	}
	info, err := d.Launchd(ctx)
	label := launchd.DefaultLabel
	switch {
	case err != nil:
		return []doctorCheck{doctorWarned("launchd", "could not ask launchctl about "+label+": "+err.Error(), "")}
	case info.State == launchd.Running:
		return []doctorCheck{doctorOK("launchd", fmt.Sprintf("launchd job %s running (pid %d)", label, info.PID))}
	case info.State == launchd.NotLoaded:
		return []doctorCheck{doctorWarned("launchd", "launchd job "+label+" is not loaded: the daemon does not run in the background",
			"magnum install (writes the LaunchAgent and starts it)")}
	}
	detail := fmt.Sprintf("launchd job %s is %s", label, info.State)
	if info.Exited {
		detail += fmt.Sprintf(" (last exit code %d)", info.LastExitCode)
	}
	return []doctorCheck{doctorWarned("launchd", detail, "read `magnum logs` and "+inspTilde(launchd.LogPath(d.Layout.Logs()))+
		" (launchd's capture of crashes), then `launchctl kickstart -k gui/"+strconv.Itoa(os.Getuid())+"/"+label+"`")}
}

// doctorLaunchdJobs are the daemons whose launchd job class doctor reads:
// who names the daemon, label its job, install the command that writes its
// plist and loads the job again.
var doctorLaunchdJobs = []struct{ who, label, install string }{
	{"the review daemon", launchd.DefaultLabel, "magnum install"},
	{"the factory daemon", factory.LaunchLabel, "magnum factory install"},
}

// doctorLaunchdClass reads each daemon's plist on disk (launchd.AgentPath of
// its label) and checks its job's class, the ProcessType: PASS for
// Interactive, a WARN for none or another class, since launchd then throttles
// the daemon's disk and CPU, and those of every git and setup command it
// starts, while the machine is busy. It runs no launchctl: install writes the
// plist and loads it at once, so the file is what launchd loaded unless that
// load failed, which install reported. A missing plist is a SKIP (launchd does
// not run the daemon); one it cannot read or parse is a WARN of its own.
func doctorLaunchdClass(_ context.Context, d doctorDeps) []doctorCheck {
	const name = "launchd class"
	if d.UserHome == "" || d.Systemd != nil { // off macOS systemd units run the daemons (doctor_systemd.go)
		return nil
	}
	out := make([]doctorCheck, 0, len(doctorLaunchdJobs))
	for _, j := range doctorLaunchdJobs {
		path := launchd.AgentPath(d.UserHome, j.label)
		shown := inspTilde(path)
		fix := fmt.Sprintf("%s --drain (writes the plist with ProcessType %s and loads the job again)", j.install, launchd.ProcessTypeInteractive)
		b, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			out = append(out, doctorSkipped(name, fmt.Sprintf("%s is not installed by launchd (no %s; `%s` writes it)", j.who, shown, j.install)))
			continue
		}
		if err != nil {
			out = append(out, doctorWarned(name, fmt.Sprintf("cannot read %s's plist %s, so its job's class is unknown: %v", j.who, shown, err), fix))
			continue
		}
		class, err := launchd.PlistProcessType(b)
		if err != nil {
			out = append(out, doctorWarned(name, fmt.Sprintf("cannot parse %s's plist %s, so its job's class is unknown: %v", j.who, shown, err), fix))
			continue
		}
		throttled := "launchd throttles its disk and CPU while the machine is busy, and those of every git and setup command it starts"
		switch class {
		case launchd.ProcessTypeInteractive:
			out = append(out, doctorOK(name, fmt.Sprintf("%s's job is %s (%s): launchd does not throttle it", j.who, class, shown)))
		case "":
			out = append(out, doctorWarned(name, fmt.Sprintf("%s's plist %s sets no ProcessType: %s", j.who, shown, throttled), fix))
		default:
			out = append(out, doctorWarned(name, fmt.Sprintf("%s's plist %s sets ProcessType %s, not %s: %s", j.who, shown, class, launchd.ProcessTypeInteractive, throttled), fix))
		}
	}
	return out
}
