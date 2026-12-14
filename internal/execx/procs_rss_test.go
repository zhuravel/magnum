package execx

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"
	"testing"
	"testing/fstest"
	"time"
)

// The table with memory is ps's pid, ppid, pgid, rss, stat, lstart and
// comm, read in the C locale and in UTC (ProcessStart's words), each column
// under its own -o, the RSS in bytes.
func TestTheProcessTableWithMemoryReadsRSSAndAStartInUTC(t *testing.T) {
	f := &Fake{Rules: []Rule{{Prefix: []string{"ps", "-A", "-o", "pid=", "-o", "ppid=", "-o", "pgid=", "-o", "rss=", "-o", "stat=", "-o", "lstart=", "-o", "comm="}, Result: Result{Stdout: []byte(
		"    1     0     1   9000 Ss   Tue Oct 27 03:25:51 2026     /sbin/launchd\n" +
			"  410     1   410 4718592 S    Sat Dec 12 08:01:00 2026     /usr/local/bin/node (vitest 1)\n" +
			"  411     1   410      0 Z    Sat Dec 12 08:01:01 2026     /usr/local/bin/node\n" +
			"garbage line\n")}}}}
	table, err := ProcessTableRSS(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if env := f.Calls[0].Env; env["LC_ALL"] != "C" || env["TZ"] != "UTC0" {
		t.Errorf("ps ran with %v, want LC_ALL=C and TZ=UTC0 (ProcessStart's words)", env)
	}
	want := Process{PID: 410, PPID: 1, PGID: 410, RSS: 4718592 << 10, Start: "Sat Dec 12 08:01:00 2026", Name: "node (vitest 1)"}
	if len(table) != 3 || table[1] != want || !table[2].Zombie || table[0].RSS != 9000<<10 {
		t.Fatalf("table = %+v", table)
	}
}

// The working directories are lsof's n lines under each p line, of the
// pids asked once each, bounded by the timeout, with -b so that lsof makes
// no call that can block on a volume. An exit 1 with no more than warnings
// (a pid that ended) still reads what lsof printed; another failure, a
// timeout among them, is an error. No pids run no lsof.
func TestProcessCwdsReadsLsofsNames(t *testing.T) {
	out := "p410\nfcwd\nn/Volumes/Work/.ms/r/abcdefgh/copy\np412\nfcwd\nn/Users/alice/.ms/r/bcdefghi\n"
	f := &Fake{Rules: []Rule{{Prefix: []string{"lsof"}, Fn: func(c Cmd) (Result, error) {
		return Result{Code: 1, Stdout: []byte(out)}, &ExitError{Cmd: c, Code: 1}
	}}}}
	got, err := ProcessCwds(context.Background(), f, []int{412, 410, 412, 999}, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]string{410: "/Volumes/Work/.ms/r/abcdefgh/copy", 412: "/Users/alice/.ms/r/bcdefghi"}
	if !maps.Equal(got, want) {
		t.Fatalf("cwds = %v, want %v", got, want)
	}
	c := f.Calls[0]
	if !slices.Equal(c.Args, []string{"-b", "-w", "-a", "-d", "cwd", "-Fn", "-p", "410,412,999"}) || c.Timeout != 3*time.Second || !c.Probe || c.Mutates {
		t.Errorf("lsof %v (timeout %s, probe %v, mutates %v)", c.Args, c.Timeout, c.Probe, c.Mutates)
	}

	failing := &Fake{Rules: []Rule{{Prefix: []string{"lsof"}, Fn: func(c Cmd) (Result, error) {
		return Result{Code: 1}, &ExitError{Cmd: c, Code: 1, Stderr: "lsof: no such option\n"}
	}}}}
	if _, err := ProcessCwds(context.Background(), failing, []int{410}, time.Second); err == nil {
		t.Error("an exit 1 with an error on stderr read as an answer")
	}
	slow := &Fake{Rules: []Rule{{Prefix: []string{"lsof"}, Err: context.DeadlineExceeded}}}
	if _, err := ProcessCwds(context.Background(), slow, []int{410}, time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a timeout = %v, want it", err)
	}
	none := &Fake{}
	if got, err := ProcessCwds(context.Background(), none, nil, time.Second); err != nil || len(got) != 0 || len(none.Calls) != 0 {
		t.Errorf("no pids: %v, %v, %d calls", got, err, len(none.Calls))
	}
}

// On Linux the working directories are the links proc/<pid>/cwd of the
// machine's file system, read without lsof: the kernel's mark of a removed
// directory (" (deleted)") is cut, so the path reads as macOS's lsof names
// it, unless a folder of that very name (" (deleted)" and all) exists, which
// is a live folder so named; a pid whose link cannot be read (it ended, or
// is another user's) is left out. No pids read nothing; a /proc that cannot
// be read is an error.
func TestProcCwdsReadsTheCwdLinksOfProc(t *testing.T) {
	link := func(target string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte(target), Mode: fs.ModeSymlink | 0o777}
	}
	root := fstest.MapFS{
		"proc/410/cwd":  link("/home/alice/.ms/r/abcdefgh/copy"),
		"proc/411/cwd":  link("/home/alice/.ms/r/bcdefghi/own-head (deleted)"),
		"proc/412/comm": {Data: []byte("node\n")}, // a process whose cwd link is not readable: left out
		"proc/413/cwd":  {Data: []byte("not a link")},
		"proc/414/cwd":  link("/home/alice/.ms/r/cdefghij/live (deleted)"),
		"home/alice/.ms/r/cdefghij/live (deleted)": {Mode: fs.ModeDir | 0o755}, // a live folder so named
		"proc/415/cwd": link("/home/alice/.ms/r/defghijk/gone (deleted) (deleted)"), // such a folder, removed
	}
	got, err := ProcCwds(root, []int{411, 410, 412, 413, 414, 415, 999, 410})
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]string{410: "/home/alice/.ms/r/abcdefgh/copy", 411: "/home/alice/.ms/r/bcdefghi/own-head",
		414: "/home/alice/.ms/r/cdefghij/live (deleted)", 415: "/home/alice/.ms/r/defghijk/gone (deleted)"}
	if !maps.Equal(got, want) {
		t.Fatalf("cwds = %v, want %v", got, want)
	}
	if got, err := ProcCwds(root, nil); err != nil || len(got) != 0 {
		t.Errorf("no pids: %v, %v", got, err)
	}
	if _, err := ProcCwds(nil, []int{410}); err == nil {
		t.Error("no file system read as an answer")
	}
	if _, err := ProcCwds(os.DirFS(t.TempDir()), []int{410}); err == nil {
		t.Error("a /proc that does not exist read as an answer")
	}
}
