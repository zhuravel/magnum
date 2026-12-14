package execx

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ProcessTableRSS is ProcessTable with each process's resident memory (RSS)
// and its start in UTC, the words ProcessStart reads, so that a row's start
// compares with a later ProcessStart of its pid: `ps -A -o pid= -o ppid= -o
// pgid= -o rss= -o stat= -o lstart= -o comm=` (PsColumns) in the C locale
// and TZ=UTC0. A line it cannot read is skipped.
func ProcessTableRSS(ctx context.Context, r Runner) ([]Process, error) {
	res, err := r.Run(ctx, Cmd{Name: "ps", Args: append([]string{"-A"}, PsColumns("pid", "ppid", "pgid", "rss", "stat", "lstart", "comm")...),
		Env: map[string]string{"LC_ALL": "C", "TZ": "UTC0"}, Timeout: processTableTimeout, Label: "ps process table with memory", Quiet: true})
	if err != nil {
		return nil, fmt.Errorf("read the process table: %w", err)
	}
	var out []Process
	for line := range strings.SplitSeq(string(res.Stdout), "\n") {
		m := psRSSRow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		pid, _ := strconv.Atoi(m[1])
		ppid, _ := strconv.Atoi(m[2])
		pgid, _ := strconv.Atoi(m[3])
		kb, _ := strconv.ParseInt(m[4], 10, 64)
		if pid <= 0 {
			continue
		}
		out = append(out, Process{PID: pid, PPID: ppid, PGID: pgid, RSS: kb << 10, Zombie: strings.HasPrefix(m[5], "Z"),
			Start: strings.Join(strings.Fields(m[6]), " "), Name: filepath.Base(strings.TrimSpace(m[7]))})
	}
	return out, nil
}

// psRSSRow is one line of ProcessTableRSS's ps: pid, ppid, pgid, rss (KiB),
// stat, the five words of lstart and comm.
var psRSSRow = regexp.MustCompile(`^\s*(\d+)\s+(\d+)\s+(\d+)\s+(\d+)\s+(\S+)\s+(\S+\s+\S+\s+\S+\s+\S+\s+\S+)\s+(\S.*)$`)

// ProcessCwds reads the working directory of each of pids through r, a
// probe that timeout bounds: `lsof -b -w -a -d cwd -Fn -p <pids>` in the C
// locale (-b: no kernel call that can block on a volume, -w: no warnings).
// A pid lsof does not show is left out. lsof exits 1 when a pid it was given
// has ended, and what it printed is still read then unless its stderr says
// more than its warnings. macOS's lsof names a directory that was removed by
// the path it had. No pids, no lsof.
func ProcessCwds(ctx context.Context, r Runner, pids []int, timeout time.Duration) (map[int]string, error) {
	if len(pids) == 0 {
		return map[int]string{}, nil
	}
	ids := make([]string, 0, len(pids))
	for _, p := range slices.Sorted(slices.Values(pids)) {
		if s := strconv.Itoa(p); !slices.Contains(ids, s) {
			ids = append(ids, s)
		}
	}
	res, err := r.Run(ctx, Cmd{Name: "lsof", Args: []string{"-b", "-w", "-a", "-d", "cwd", "-Fn", "-p", strings.Join(ids, ",")},
		Env: map[string]string{"LC_ALL": "C"}, Timeout: timeout, Label: "lsof working directories", Probe: true, Quiet: true})
	if e, ok := errors.AsType[*ExitError](err); ok && e.Code == 1 && lsofWarningsOnly(e.Stderr) {
		err = nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the working directories of %d processes: %w", len(ids), err)
	}
	cwd := map[int]string{}
	pid := 0
	for line := range strings.SplitSeq(string(res.Stdout), "\n") {
		switch {
		case strings.HasPrefix(line, "p"):
			pid, _ = strconv.Atoi(line[1:])
		case strings.HasPrefix(line, "n") && pid > 0:
			if _, ok := cwd[pid]; !ok {
				cwd[pid] = line[1:]
			}
		}
	}
	return cwd, nil
}

// procDeleted is the kernel's mark after the path of a working directory
// that was removed, in the link /proc/<pid>/cwd.
const procDeleted = " (deleted)"

// ProcCwds reads the working directory of each of pids from root, the
// machine's file system (Linux), with no program run: the link
// proc/<pid>/cwd, which the kernel resolves without touching the volume. A
// pid whose link cannot be read (it ended, or is another user's) is left
// out. The kernel's mark of a removed directory (" (deleted)") is cut, so
// the path reads as macOS's lsof names it, by the path it had; the mark is
// kept when a folder of the link's very name exists under root, a live
// folder so named. No pids, no read; a root whose proc cannot be read at all
// (nil, or no proc) is an error.
func ProcCwds(root fs.FS, pids []int) (map[int]string, error) {
	cwd := map[int]string{}
	if len(pids) == 0 {
		return cwd, nil
	}
	if root == nil {
		return nil, errors.New("read the working directories: no /proc")
	}
	if _, err := fs.Stat(root, "proc"); err != nil {
		return nil, fmt.Errorf("read the working directories of %d processes: %w", len(pids), err)
	}
	for _, pid := range pids {
		if _, ok := cwd[pid]; ok || pid <= 0 {
			continue
		}
		if dir, err := fs.ReadLink(root, "proc/"+strconv.Itoa(pid)+"/cwd"); err == nil && dir != "" {
			cwd[pid] = procCwd(root, dir)
		}
	}
	return cwd, nil
}

// procCwd is the link target dir as a working directory: without the
// kernel's mark of a removed directory, unless dir itself exists under root.
func procCwd(root fs.FS, dir string) string {
	cut, marked := strings.CutSuffix(dir, procDeleted)
	if !marked {
		return dir
	}
	if fi, err := fs.Stat(root, strings.TrimPrefix(dir, "/")); err == nil && fi.IsDir() {
		return dir
	}
	return cut
}

// lsofWarningsOnly reports whether lsof's stderr holds nothing but its
// warnings ("lsof: WARNING: …").
func lsofWarningsOnly(stderr string) bool {
	for line := range strings.SplitSeq(stderr, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "lsof: WARNING") {
			return false
		}
	}
	return true
}
