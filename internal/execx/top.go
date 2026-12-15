package execx

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Footprint is a process and the memory it holds: on macOS its physical
// footprint as top's MEM column shows it, compressed memory included (which
// ps's RSS leaves out: the Docker VM's helper held 7.5 GB that way), else
// its resident memory.
type Footprint struct {
	PID   int
	Name  string
	Bytes int64
}

const (
	// topPath is macOS's top, at its absolute path as the memory probe's
	// sysctl is; topTimeout bounds its one sample (about a second of the
	// kernel's time).
	topPath    = "/usr/bin/top"
	topTimeout = 10 * time.Second
)

// topRow is one row of top's `-stats pid,mem,command`: the pid, the size
// with its unit (B, K, M, G, T) and the change mark top may add, and the
// command, which may hold spaces.
var topRow = regexp.MustCompile(`^\s*(\d+)\s+([0-9.]+)([BKMGT])[+-]?\s+(\S.*?)\s*$`)

// TopMemory reads the n processes that hold the most memory, the largest
// first, on goos: on macOS one sample of `top -l 1 -o mem -n <n> -stats
// pid,mem,command` in the C locale; elsewhere the process table's resident
// memory (ProcessTableRSS), zombies left out. A row it cannot read is
// skipped.
func TopMemory(ctx context.Context, r Runner, goos string, n int) ([]Footprint, error) {
	if goos != "darwin" {
		return topResident(ctx, r, n)
	}
	res, err := r.Run(ctx, Cmd{Name: topPath, Args: []string{"-l", "1", "-o", "mem", "-n", strconv.Itoa(n), "-stats", "pid,mem,command"},
		Env: map[string]string{"LC_ALL": "C"}, Timeout: topTimeout, Label: "top by memory", Quiet: true})
	if err != nil {
		return nil, fmt.Errorf("read the processes by memory: %w", err)
	}
	var out []Footprint
	rows := false
	for line := range strings.Lines(string(res.Stdout)) {
		if f := strings.Fields(line); len(f) > 0 && f[0] == "PID" {
			rows = true
			continue
		}
		m := topRow.FindStringSubmatch(line)
		if !rows || m == nil {
			continue
		}
		pid, _ := strconv.Atoi(m[1])
		v, _ := strconv.ParseFloat(m[2], 64)
		shift := map[string]int{"B": 0, "K": 10, "M": 20, "G": 30, "T": 40}[m[3]]
		out = append(out, Footprint{PID: pid, Name: m[4], Bytes: int64(math.Round(v * float64(int64(1)<<shift)))})
	}
	slices.SortStableFunc(out, func(a, b Footprint) int { return cmp.Compare(b.Bytes, a.Bytes) })
	return out[:min(n, len(out))], nil
}

// topResident is TopMemory off macOS: the n largest resident processes of
// the table.
func topResident(ctx context.Context, r Runner, n int) ([]Footprint, error) {
	table, err := ProcessTableRSS(ctx, r)
	if err != nil {
		return nil, err
	}
	var out []Footprint
	for _, p := range table {
		if !p.Zombie {
			out = append(out, Footprint{PID: p.PID, Name: p.Name, Bytes: p.RSS})
		}
	}
	slices.SortStableFunc(out, func(a, b Footprint) int { return cmp.Compare(b.Bytes, a.Bytes) })
	return out[:min(n, len(out))], nil
}
