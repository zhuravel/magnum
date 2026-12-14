package execx

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"
)

// A test binary acts for macOS whatever machine it runs on, so a test that
// sets nothing tests macOS's ways on CI's Linux runner too; SetHostOS
// makes it act for another system until its restore.
func TestATestBinaryActsForMacOSUntilATestSaysOtherwise(t *testing.T) {
	if HostOS() != "darwin" || !OnMac() {
		t.Fatalf("a test binary acts for %q, want darwin", HostOS())
	}
	restore := SetHostOS("linux")
	if HostOS() != "linux" || OnMac() {
		t.Fatalf("after SetHostOS(linux): %q, OnMac %v", HostOS(), OnMac())
	}
	restore()
	if HostOS() != "darwin" {
		t.Fatalf("after the restore: %q, want darwin", HostOS())
	}
}

// The login shell is zsh on macOS, as ever, whatever $SHELL says; off
// macOS it is $SHELL, else the shell of the user's passwd entry, else
// /bin/sh.
func TestTheLoginShellIsZshOnMacOSAndTheUsersOwnElsewhere(t *testing.T) {
	passwd := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(passwd, []byte("root:x:0:0:root:/root:/bin/bash\n"+
		"# a comment\n"+
		"magnum:x:1001:1001::/home/magnum:/usr/bin/fish\n"+
		"nologin:x:1002:1002::/home/nologin:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := func(shell string) func(string) string {
		return func(k string) string {
			if k == "SHELL" {
				return shell
			}
			return ""
		}
	}
	for _, c := range []struct {
		name, goos, shell, passwd string
		uid                       int
		want                      string
	}{
		{"macOS ignores $SHELL", "darwin", "/bin/bash", passwd, 1001, "zsh"},
		{"Linux takes $SHELL", "linux", "/bin/bash", passwd, 1001, "/bin/bash"},
		{"else the passwd entry's", "linux", "", passwd, 1001, "/usr/bin/fish"},
		{"an entry with no shell", "linux", "", passwd, 1002, "/bin/sh"},
		{"a uid with no entry", "linux", "", passwd, 4242, "/bin/sh"},
		{"no passwd file", "linux", "", filepath.Join(t.TempDir(), "none"), 1001, "/bin/sh"},
	} {
		if got := loginShell(c.goos, env(c.shell), c.passwd, c.uid); got != c.want {
			t.Errorf("%s: loginShell = %q, want %q", c.name, got, c.want)
		}
	}
	if got := LoginShell(); got != "zsh" {
		t.Errorf("LoginShell in a test binary (macOS) = %q, want zsh", got)
	}
	if got := LoginShellOf("linux", env("/bin/bash")); got != "/bin/bash" {
		t.Errorf("LoginShellOf(linux, SHELL=/bin/bash) = %q", got)
	}
}

// An orphan of the user goes to pid 1 on macOS (launchd); off macOS also to
// the user's systemd manager, a subreaper, found in /proc by its name
// (systemd), its real uid and its --user argument: another user's manager,
// the system's and a process that only carries the name are not it.
func TestTheReapersOfAnOrphanAreInitAndTheUsersSystemdManager(t *testing.T) {
	proc := fstest.MapFS{
		"1/comm":        {Data: []byte("systemd\n")},
		"1/status":      {Data: []byte("Name:\tsystemd\nUid:\t0\t0\t0\t0\n")},
		"1/cmdline":     {Data: []byte("/sbin/init\x00splash\x00")},
		"812/comm":      {Data: []byte("systemd\n")},
		"812/status":    {Data: []byte("Name:\tsystemd\nPPid:\t1\nUid:\t1001\t1001\t1001\t1001\n")},
		"812/cmdline":   {Data: []byte("/usr/lib/systemd/systemd\x00--user\x00")},
		"900/comm":      {Data: []byte("systemd\n")},
		"900/status":    {Data: []byte("Name:\tsystemd\nUid:\t1002\t1002\t1002\t1002\n")},
		"900/cmdline":   {Data: []byte("/usr/lib/systemd/systemd\x00--user\x00")},
		"950/comm":      {Data: []byte("systemd\n")},
		"950/status":    {Data: []byte("Name:\tsystemd\nUid:\t1001\t1001\t1001\t1001\n")},
		"950/cmdline":   {Data: []byte("/home/magnum/bin/systemd\x00--version\x00")},
		"960/comm":      {Data: []byte("bash\n")},
		"960/status":    {Data: []byte("Name:\tbash\nUid:\t1001\t1001\t1001\t1001\n")},
		"960/cmdline":   {Data: []byte("bash\x00--user\x00")},
		"self/comm":     {Data: []byte("magnum\n")},
		"sys/kernel/x":  {Data: []byte("1\n")},
		"1200/cmdline":  {Data: []byte("")}, // a process that ended between the listing and the read
		"pressure/high": {Data: []byte("")},
	}
	if got := OrphanReapersOn("linux", proc, 1001); !slices.Equal(got, []int{1, 812}) {
		t.Errorf("reapers of uid 1001 on Linux = %v, want 1 and its manager 812", got)
	}
	if got := OrphanReapersOn("linux", proc, 1003); !slices.Equal(got, []int{1}) {
		t.Errorf("reapers of a uid with no manager = %v, want 1 alone", got)
	}
	if got := OrphanReapersOn("darwin", proc, 1001); !slices.Equal(got, []int{1}) {
		t.Errorf("reapers on macOS = %v, want launchd (1) alone", got)
	}
	if got := OrphanReapersOn("linux", nil, 1001); !slices.Equal(got, []int{1}) {
		t.Errorf("reapers with no /proc = %v, want 1 alone", got)
	}
	if got := OrphanReapers(); !slices.Equal(got, []int{1}) {
		t.Errorf("OrphanReapers in a test binary (macOS) = %v, want 1", got)
	}
}

// The user's runtime directory is none on macOS, $XDG_RUNTIME_DIR
// elsewhere, else /run/user/<uid> when that folder exists (systemd-logind
// makes it at login, and a caller without the variable, a cron job or a
// sudo -u, still finds the user's sockets there), else none.
func TestTheRuntimeDirectoryIsXDGsElseTheUsersRunFolder(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	run := map[string]bool{"/run/user/1001": true}
	isDir := func(p string) bool { return run[p] }
	for _, c := range []struct {
		name, goos string
		env        map[string]string
		uid        int
		want       string
	}{
		{"macOS has none", "darwin", map[string]string{"XDG_RUNTIME_DIR": "/tmp/run"}, 1001, ""},
		{"the variable", "linux", map[string]string{"XDG_RUNTIME_DIR": "/run/user/1001"}, 1001, "/run/user/1001"},
		{"the variable wins", "linux", map[string]string{"XDG_RUNTIME_DIR": "/tmp/run"}, 1001, "/tmp/run"},
		{"the user's run folder", "linux", nil, 1001, "/run/user/1001"},
		{"another user's has none", "linux", nil, 1002, ""},
	} {
		if got := RuntimeDirOf(c.goos, env(c.env), c.uid, isDir); got != c.want {
			t.Errorf("%s: RuntimeDirOf = %q, want %q", c.name, got, c.want)
		}
	}
	if got := RuntimeDir(); got != "" {
		t.Errorf("a test binary acts for macOS, but RuntimeDir = %q", got)
	}
}
