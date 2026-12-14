package execx

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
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
