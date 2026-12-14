package execx

// What differs between the machines magnum runs on (macOS under launchd,
// Linux under systemd): the system it acts for (HostOS, OnMac), the login
// shell its agents' tool commands run in (LoginShell), the user's runtime
// directory (RuntimeDir) and the processes an orphan is reparented to
// (OrphanReapers).

import (
	"bufio"
	"bytes"
	"io/fs"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// hostOS is HostOS's answer.
var hostOS atomic.Pointer[string]

func init() {
	goos := runtime.GOOS
	if testing.Testing() {
		goos = "darwin"
	}
	hostOS.Store(&goos)
}

// HostOS is the operating system magnum acts for, as runtime.GOOS names
// it: this machine's, but macOS ("darwin") in a test binary, so a test that
// sets nothing tests macOS's ways on any machine, CI's Linux runner too; a
// test of another system's ways sets it with SetHostOS. Code that asks the
// system itself (a ps, /proc) reads runtime.GOOS instead.
func HostOS() string { return *hostOS.Load() }

// OnMac reports whether magnum acts for macOS (HostOS): its launchd, zsh,
// AppleScript, open and the apps on its screen. Off macOS (a server)
// magnum runs no open, osascript or lsappinfo.
func OnMac() bool { return HostOS() == "darwin" }

// SetHostOS makes magnum act for goos (HostOS) until restore is called: for
// a test of another system's ways, which keeps itself serial
// (storetest.Serial, no t.Parallel), since every reader in the binary sees
// it.
func SetHostOS(goos string) (restore func()) {
	old := hostOS.Load()
	hostOS.Store(&goos)
	return func() { hostOS.Store(old) }
}

// RuntimeDir is the user's runtime directory, where hc and Rex keep their
// sockets and systemd its user manager's: RuntimeDirOf the system magnum
// acts for (HostOS), this process's environment and uid, and this
// machine's folders.
func RuntimeDir() string { return RuntimeDirOf(HostOS(), os.Getenv, os.Getuid(), nil) }

// RuntimeDirOf is the runtime directory of user uid on goos with the
// environment getenv: none ("") on macOS; elsewhere $XDG_RUNTIME_DIR, else
// /run/user/<uid> when isDir (nil: this machine's folders) finds that
// folder (systemd-logind makes it at the user's first login, so a caller
// without the variable, a cron job or a sudo -u, still finds the user's
// sockets), else none.
func RuntimeDirOf(goos string, getenv func(string) string, uid int, isDir func(string) bool) string {
	if goos == "darwin" {
		return ""
	}
	if d := getenv("XDG_RUNTIME_DIR"); d != "" {
		return d
	}
	if isDir == nil {
		isDir = dirExists
	}
	if d := "/run/user/" + strconv.Itoa(uid); isDir(d) {
		return d
	}
	return ""
}

// dirExists reports whether path is a folder on this machine.
func dirExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// passwdFile is the user database LoginShell reads a shell from.
const passwdFile = "/etc/passwd"

// LoginShell is the shell the agents' tool commands run in as a login
// shell, and so the one magnum runs such commands in itself (readiness,
// the staging resolver's loads, the wrapper probe, doctor's check, the pane
// servers' SHELL): LoginShellOf the system magnum acts for (HostOS) and
// this process's environment.
func LoginShell() string { return LoginShellOf(HostOS(), os.Getenv) }

// LoginShellOf is the login shell on goos with the environment getenv: zsh
// on macOS, as ever ($SHELL aside: Codex and Claude run their tools in
// `zsh -lc` there); elsewhere the user's own, $SHELL (systemd sets it from
// the user's entry), else the shell of this uid's entry in /etc/passwd,
// else /bin/sh.
func LoginShellOf(goos string, getenv func(string) string) string {
	return loginShell(goos, getenv, passwdFile, os.Getuid())
}

// loginShell is LoginShellOf with the passwd file at passwd and the uid.
func loginShell(goos string, getenv func(string) string, passwd string, uid int) string {
	if goos == "darwin" {
		return "zsh"
	}
	if s := strings.TrimSpace(getenv("SHELL")); s != "" {
		return s
	}
	if s := passwdShell(passwd, uid); s != "" {
		return s
	}
	return "/bin/sh"
}

// passwdShell is the shell of uid's entry in the passwd file at path
// (name:password:uid:gid:gecos:home:shell); "" for no entry, an entry with
// no shell, or no file.
func passwdShell(path string, uid int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	id := strconv.Itoa(uid)
	for line := range strings.Lines(string(b)) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), ":")
		if len(f) == 7 && !strings.HasPrefix(f[0], "#") && f[2] == id {
			return strings.TrimSpace(f[6])
		}
	}
	return ""
}

// OrphanReapers are the pids a process of this user is reparented to when
// its parent ends: OrphanReapersOn the system magnum acts for (HostOS),
// this machine's /proc and this process's uid.
func OrphanReapers() []int { return OrphanReapersOn(HostOS(), os.DirFS("/proc"), os.Getuid()) }

// OrphanReapersOn are the pids an orphaned process of uid's goes to on goos:
// pid 1 (launchd on macOS, init elsewhere) and, off macOS, uid's systemd
// user manager (`systemd --user`), a subreaper, so the orphans of the user
// units it runs (on the server, herdr-core's terminals and the agents in
// them) go to it, not to pid 1. The manager is read from proc (a /proc): a
// process named systemd whose real uid is uid and whose arguments hold
// --user. A nil proc, or none in it, leaves pid 1 alone.
func OrphanReapersOn(goos string, proc fs.FS, uid int) []int {
	out := []int{1}
	if goos == "darwin" || proc == nil {
		return out
	}
	entries, err := fs.ReadDir(proc, ".")
	if err != nil {
		return out
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 || !userManager(proc, e.Name(), uid) {
			continue
		}
		out = append(out, pid)
	}
	slices.Sort(out)
	return out
}

// userManager reports whether process pid of proc (its folder's name) is
// uid's systemd user manager: named systemd (comm, read first: most
// processes stop there), uid its real uid (status' Uid line), --user among
// its arguments (cmdline). A process that ended meanwhile is none.
func userManager(proc fs.FS, pid string, uid int) bool {
	comm, err := fs.ReadFile(proc, pid+"/comm")
	if err != nil || strings.TrimSpace(string(comm)) != "systemd" {
		return false
	}
	status, err := fs.ReadFile(proc, pid+"/status")
	if err != nil {
		return false
	}
	ruid := "" // the real uid, the first of the Uid line's four
	for sc := bufio.NewScanner(bytes.NewReader(status)); sc.Scan(); {
		if rest, ok := strings.CutPrefix(sc.Text(), "Uid:"); ok {
			if f := strings.Fields(rest); len(f) > 0 {
				ruid = f[0]
			}
			break
		}
	}
	if ruid != strconv.Itoa(uid) {
		return false
	}
	cmdline, err := fs.ReadFile(proc, pid+"/cmdline")
	return err == nil && slices.ContainsFunc(bytes.Split(cmdline, []byte{0}), func(a []byte) bool { return string(a) == "--user" })
}
