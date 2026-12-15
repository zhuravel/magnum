package execx

import (
	"context"
	"slices"
	"testing"
)

// topOut is `top -l 1 -o mem -n 4 -stats pid,mem,command` on macOS: the
// summary, a blank line, the header and the rows, the largest first, each
// command padded to its column (a name with a space, one top cut to 16
// characters), sizes with a unit and at times a change mark.
const topOut = `Processes: 812 total, 5 running, 807 sleeping, 4710 threads
2026/12/15 14:30:00
Load Avg: 9.74, 15.41, 13.03
PhysMem: 45G used (3712M wired, 15G compressor), 2310M unused.
VM: 304T vsize, 57G framework vsize, 1(0) swapins, 2(0) swapouts.

PID    MEM    COMMAND
10762  7680M  OrbStack Helper
45710  5222M+ hook-server
452    3891M  WindowServer
29275  512K   com.apple.WebKit
`

// On macOS the memory a process holds is its footprint as top's MEM column
// shows it, compressed memory included (ps's RSS leaves it out, and the
// Docker VM's helper kept 7.5 GB that way): one sample of top, sorted by
// memory, the largest first, in the C locale with a timeout.
func TestTopMemoryReadsTopsFootprintColumnLargestFirst(t *testing.T) {
	run := &Fake{Rules: []Rule{{Prefix: []string{"/usr/bin/top"}, Result: Result{Stdout: []byte(topOut)}}}}
	got, err := TopMemory(context.Background(), run, "darwin", 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []Footprint{
		{PID: 10762, Name: "OrbStack Helper", Bytes: 7680 << 20},
		{PID: 45710, Name: "hook-server", Bytes: 5222 << 20},
		{PID: 452, Name: "WindowServer", Bytes: 3891 << 20},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("TopMemory = %+v, want %+v", got, want)
	}
	calls := run.CallsWithPrefix("/usr/bin/top")
	if len(calls) != 1 {
		t.Fatalf("%d top runs, want 1", len(calls))
	}
	c := calls[0]
	if !slices.Equal(c.Args, []string{"-l", "1", "-o", "mem", "-n", "3", "-stats", "pid,mem,command"}) ||
		c.Env["LC_ALL"] != "C" || c.Timeout <= 0 || !c.Quiet {
		t.Fatalf("top command = %+v", c)
	}
}

// Elsewhere (Linux) it is the process table's resident memory, the largest
// first, zombies left out.
func TestTopMemoryOffMacOSIsTheLargestResidentMemory(t *testing.T) {
	out := "  1     0     1   9000 Ss   Mon Dec 14 08:00:00 2026 systemd\n" +
		"  20    1    20 7340032 Sl  Mon Dec 14 08:00:00 2026 qemu-system-x86\n" +
		"  30    1    30 2097152 S   Mon Dec 14 08:00:00 2026 postgres\n" +
		"  31    1    31 9999999 Z   Mon Dec 14 08:00:00 2026 node\n" +
		"  40    1    40 4194304 R   Mon Dec 14 08:00:00 2026 node\n"
	run := &Fake{Rules: []Rule{{Prefix: []string{"ps"}, Result: Result{Stdout: []byte(out)}}}}
	got, err := TopMemory(context.Background(), run, "linux", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []Footprint{{PID: 20, Name: "qemu-system-x86", Bytes: 7340032 << 10}, {PID: 40, Name: "node", Bytes: 4194304 << 10}}
	if !slices.Equal(got, want) {
		t.Fatalf("TopMemory = %+v, want %+v", got, want)
	}
}
