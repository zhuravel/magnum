package execx

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
)

// The process table is ps's pid, ppid, pgid, stat, lstart and comm, read in
// the C locale, each column under its own -o (psColumns); a comm with
// spaces (an app bundle's path) keeps them, and the name is its base. The
// tree under a process holds a child that left its process group, and
// nothing under another parent.
func TestProcessTableAndTheTreeUnderAProcess(t *testing.T) {
	f := &Fake{Rules: []Rule{{Prefix: []string{"ps", "-A", "-o", "pid=", "-o", "ppid=", "-o", "pgid=", "-o", "stat=", "-o", "lstart=", "-o", "comm="}, Result: Result{Stdout: []byte(
		"    1     0     1 Ss   Tue Oct 27 03:25:51 2026     /sbin/launchd\n" +
			"  201   200   200 S+   Wed Oct 28 10:15:00 2026     /opt/magnum/bin/magnum\n" +
			"  202   201   200 S+   Wed Oct 28 10:15:01 2026     /usr/local/bin/codex\n" +
			"  300   202   300 Ss   Wed Oct 28 10:15:02 2026     /usr/bin/sandbox-exec\n" +
			"  301   300   300 Z    Wed Oct 28 10:15:03 2026     /bin/sh\n" +
			"  400     1   400 S    Wed Oct 28  9:01:00 2026     /Applications/Some App.app/Contents/MacOS/Some App\n" +
			"garbage line\n")}}}}
	table, err := ProcessTable(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Calls[0].Env["LC_ALL"]; got != "C" {
		t.Errorf("ps ran with LC_ALL=%q, want C (lstart's words)", got)
	}
	want := Process{PID: 400, PPID: 1, PGID: 400, Start: "Wed Oct 28 9:01:00 2026", Name: "Some App"}
	if len(table) != 6 || table[5] != want || !table[4].Zombie || table[3].Zombie {
		t.Fatalf("table = %+v", table)
	}
	var pids []int
	for _, p := range Descendants(table, 201) {
		pids = append(pids, p.PID)
	}
	if !slices.Equal(pids, []int{202, 300, 301}) {
		t.Errorf("the tree under 201 = %v, want 202, 300 and 301", pids)
	}
	if got := Descendants(table, 999); len(got) != 0 {
		t.Errorf("the tree under a process the table lacks = %+v", got)
	}
}

// A process is the one captured only with the same id and start: a later
// process that got its id (another start), one without a start and a
// zombie are not it. One that moved to another process group or session
// (setsid after the capture) still is: the group only says what a group
// signal reaches.
func TestAProcessIsItsIDAndStart(t *testing.T) {
	captured := Process{PID: 300, PGID: 300, Start: "Wed Oct 28 10:15:02 2026", Name: "sandbox-exec"}
	for name, tc := range map[string]struct {
		now  Process
		same bool
	}{
		"itself, reparented":    {Process{PID: 300, PPID: 1, PGID: 300, Start: "Wed Oct 28 10:15:02 2026", Name: "sandbox-exec"}, true},
		"itself, another group": {Process{PID: 300, PGID: 301, Start: "Wed Oct 28 10:15:02 2026", Name: "sandbox-exec"}, true},
		"its id, a later start": {Process{PID: 300, PGID: 300, Start: "Wed Oct 28 10:15:07 2026", Name: "sandbox-exec"}, false},
		"no start":              {Process{PID: 300, PGID: 300, Name: "sandbox-exec"}, false},
		"a zombie":              {Process{PID: 300, PGID: 300, Start: "Wed Oct 28 10:15:02 2026", Zombie: true}, false},
	} {
		if _, ok := Find([]Process{tc.now}, captured); ok != tc.same {
			t.Errorf("%s: Find = %t, want %t", name, ok, tc.same)
		}
	}
	if (Process{PID: 300, PGID: 300}).Same(Process{PID: 300, PGID: 300}) {
		t.Error("two processes without a start are the same")
	}
}

// The install drain compares ProcessStart's text read by the command with
// the one read by the daemon: ps prints lstart in the TZ of its environment,
// so a command and a daemon with different TZ values would never agree.
func TestProcessStartReadsTheStartInUTC(t *testing.T) {
	f := &Fake{Rules: []Rule{{Prefix: []string{"ps"}, Fn: func(Cmd) (Result, error) {
		return Result{Stdout: []byte("Sat Nov  7 15:38:15 2026\n")}, nil
	}}}}
	if _, err := ProcessStart(context.Background(), f, 42); err != nil {
		t.Fatal(err)
	}
	if len(f.Calls) != 1 || f.Calls[0].Env["TZ"] != "UTC0" || f.Calls[0].Env["LC_ALL"] != "C" {
		t.Fatalf("ps env = %v, want TZ=UTC0 and LC_ALL=C", f.Calls)
	}
}

// The process table and the one with memory ask ps for one column per -o:
// procps (Linux) reads a header after "=" to the end of its argument, so
// "-o pid=,ppid=" can be one column headed ",ppid=" there, which parses to
// no row and no error (shell stops, db-lock and QA's Chrome start then see
// no process). Several -o, each with an empty header, print no header line
// on macOS and Linux alike.
func TestTheProcessTablesAskPsForOneColumnPerOption(t *testing.T) {
	f := &Fake{}
	_, _ = ProcessTable(context.Background(), f)
	_, _ = ProcessTableRSS(context.Background(), f)
	for _, c := range f.Calls {
		for i, a := range c.Args {
			if a == "-o" && (i+1 >= len(c.Args) || strings.Count(c.Args[i+1], "=") != 1 || !strings.HasSuffix(c.Args[i+1], "=")) {
				t.Errorf("ps %v: -o %q is not one column with an empty header", c.Args, c.Args[i+1:])
			}
		}
	}
	if len(f.Calls) != 2 {
		t.Fatalf("%d ps calls, want 2", len(f.Calls))
	}
}

// The real ps of this machine (macOS's, or procps on Linux) gives both
// tables with this test's own row: its pid, its parent, a start and a
// name, and the memory table a resident size. A read, never a signal.
func TestTheRealProcessTablesHoldThisProcess(t *testing.T) {
	for name, read := range map[string]func(context.Context, Runner) ([]Process, error){
		"ProcessTable": ProcessTable, "ProcessTableRSS": ProcessTableRSS,
	} {
		table, err := read(context.Background(), &Real{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		i := slices.IndexFunc(table, func(p Process) bool { return p.PID == os.Getpid() })
		if i < 0 {
			t.Fatalf("%s: %d rows, none of this test's pid %d", name, len(table), os.Getpid())
		}
		p := table[i]
		if p.PPID != os.Getppid() || p.PGID <= 0 || p.Start == "" || p.Name == "" || p.Zombie {
			t.Errorf("%s: this test's row %+v, want its parent %d, a group, a start and a name", name, p, os.Getppid())
		}
		if name == "ProcessTableRSS" && p.RSS <= 0 {
			t.Errorf("%s: this test's row has no resident size: %+v", name, p)
		}
		if start, err := ProcessStart(context.Background(), &Real{}, os.Getpid()); name == "ProcessTableRSS" && (err != nil || start != p.Start) {
			t.Errorf("ProcessStart of this test = %q, %v; want the memory table's start %q (both in UTC)", start, err, p.Start)
		}
	}
}
