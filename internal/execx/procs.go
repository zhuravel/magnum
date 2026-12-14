package execx

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Process is one row of the process table (ProcessTable): its id, its
// parent's, its process group's, when it started (ps's lstart, which tells
// a process from a later one that got its id), whether it is a zombie (it
// ended; its parent has not reaped it) and its executable's base name (ps's
// comm, never its arguments). RSS is its resident memory in bytes, which
// only ProcessTableRSS reads.
type Process struct {
	PID    int    `json:"pid"`
	PPID   int    `json:"-"`
	PGID   int    `json:"pgid"`
	Start  string `json:"-"`
	Zombie bool   `json:"-"`
	Name   string `json:"name"`
	RSS    int64  `json:"-"`
}

// Same reports whether p and q are one process: the same id and start (its
// lifetime identity). The process group is not part of it: a process may
// move to another group or session (setsid) and stays itself; the group
// only says what a group signal reaches. A process without a start is never
// the same as another.
func (p Process) Same(q Process) bool {
	return p.PID == q.PID && p.Start != "" && p.Start == q.Start
}

// Find is the process of table that is p (Same) and still runs (no
// zombie).
func Find(table []Process, p Process) (Process, bool) {
	for _, t := range table {
		if t.Same(p) && !t.Zombie {
			return t, true
		}
	}
	return Process{}, false
}

// processTableTimeout bounds one ps of the whole table.
const processTableTimeout = 10 * time.Second

// ProcessTable reads the process table through r (`ps -A -o pid= -o ppid=
// -o pgid= -o stat= -o lstart= -o comm=` in the C locale, on macOS and Linux
// alike: PsColumns). A line it cannot read is skipped.
func ProcessTable(ctx context.Context, r Runner) ([]Process, error) {
	res, err := r.Run(ctx, Cmd{Name: "ps", Args: append([]string{"-A"}, PsColumns("pid", "ppid", "pgid", "stat", "lstart", "comm")...),
		Env: map[string]string{"LC_ALL": "C"}, Timeout: processTableTimeout, Label: "ps process table", Quiet: true})
	if err != nil {
		return nil, fmt.Errorf("read the process table: %w", err)
	}
	var out []Process
	for line := range strings.SplitSeq(string(res.Stdout), "\n") {
		// lstart is five words ("Wed Oct 28 10:15:00 2026"); comm is the
		// last column and may hold spaces (an app bundle's path).
		m := psRow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		pid, _ := strconv.Atoi(m[1])
		ppid, _ := strconv.Atoi(m[2])
		pgid, _ := strconv.Atoi(m[3])
		if pid <= 0 {
			continue
		}
		out = append(out, Process{PID: pid, PPID: ppid, PGID: pgid, Zombie: strings.HasPrefix(m[4], "Z"),
			Start: strings.Join(strings.Fields(m[5]), " "), Name: filepath.Base(strings.TrimSpace(m[6]))})
	}
	return out, nil
}

// ProcessStart is when process pid started, as ProcessTable reads it (ps's
// lstart in the C locale and in UTC, its words joined by one space): with
// the pid, the process's lifetime identity, the same text whatever TZ the
// reader has (the install drain compares the command's read with the
// daemon's). A pid no process has is an error.
func ProcessStart(ctx context.Context, r Runner, pid int) (string, error) {
	res, err := r.Run(ctx, Cmd{Name: "ps", Args: []string{"-p", strconv.Itoa(pid), "-o", "lstart="},
		Env: map[string]string{"LC_ALL": "C", "TZ": "UTC0"}, Timeout: processTableTimeout, Label: "ps process start", Quiet: true})
	if err != nil {
		return "", fmt.Errorf("read the start of pid %d: %w", pid, err)
	}
	start := strings.Join(strings.Fields(res.Out()), " ")
	if start == "" {
		return "", fmt.Errorf("read the start of pid %d: no such process", pid)
	}
	return start, nil
}

// PsColumns is ps's arguments for the columns cols, each under its own -o
// with an empty header ("-o pid= -o ppid="), which prints no header line on
// macOS and Linux alike. One -o of several columns ("-o pid=,ppid=") is not
// safe: procps (Linux) may read a header after "=" to the end of its
// argument, so that list is one column headed ",ppid=" there, which parses
// to no row and no error (its manual: use several -o when in doubt).
func PsColumns(cols ...string) []string {
	args := make([]string, 0, 2*len(cols))
	for _, c := range cols {
		args = append(args, "-o", c+"=")
	}
	return args
}

// psRow is one line of ProcessTable's ps: pid, ppid, pgid, stat, the five
// words of lstart and comm.
var psRow = regexp.MustCompile(`^\s*(\d+)\s+(\d+)\s+(\d+)\s+(\S+)\s+(\S+\s+\S+\s+\S+\s+\S+\s+\S+)\s+(\S.*)$`)

// Descendants are the processes of table under pid: its children, theirs
// and so on, parents before their children; pid itself is not one. A
// process that left pid's process group (a sandbox's child in a session of
// its own) is still one while its parent is.
func Descendants(table []Process, pid int) []Process {
	children := map[int][]Process{}
	for _, p := range table {
		if p.PID != p.PPID {
			children[p.PPID] = append(children[p.PPID], p)
		}
	}
	var out []Process
	seen := map[int]bool{pid: true}
	queue := []int{pid}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		for _, c := range children[next] {
			if seen[c.PID] {
				continue
			}
			seen[c.PID] = true
			out = append(out, c)
			queue = append(queue, c.PID)
		}
	}
	return out
}
