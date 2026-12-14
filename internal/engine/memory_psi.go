package engine

// The machine's memory on Linux (DECISIONS "On Linux the memory sample reads
// the user slice's PSI"): no sysctl has a pressure level there, and the
// daemons and the agents share one cgroup, the user's slice, whose
// MemoryHigh the server sets. The level comes from that slice's pressure
// stall information (its memory.pressure, else the machine's
// /proc/pressure/memory), mapped to the Mac's three levels so the memory
// hold, the factory's gate and its hold read the same words; the swap
// comes from /proc/meminfo; the slice's memory.current against its
// memory.high is shown beside them. Each is a read of a file: no program
// runs, nothing can hang, and a file that is missing never stops the
// sampling.

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
)

const (
	// psiWarnSome and psiCriticalFull are the levels' thresholds, in percent
	// of the last minute (avg60, the window that spans one sample to the
	// next): warn once some task of the slice stalled on memory for a tenth
	// of it, critical once all of them stalled at once for a tenth of it.
	psiWarnSome     = 10.0
	psiCriticalFull = 10.0
	// cgroupRoot is where cgroup v2 is mounted, machinePSI the machine's
	// pressure file and meminfoPath the swap's, each relative to the
	// probe's root (memoryProbe.root, "/" in the daemon).
	cgroupRoot  = "sys/fs/cgroup"
	machinePSI  = "proc/pressure/memory"
	meminfoPath = "proc/meminfo"
	// The oids of a Linux sample's failures (memoryFailure.oid), which key
	// its warnings: the level's pressure files, and the swap's file.
	psiOID     = "memory.pressure"
	meminfoOID = "/proc/meminfo"
	// memoryFailRead is a file that could not be read.
	memoryFailRead = "read"
	// psiFromMachine is MemoryPSI.From for the machine's pressure file.
	psiFromMachine = "machine"
)

// MemoryPSI is the pressure stall information a Linux level was read from:
// From names its cgroup ("user-1001.slice") or "machine" for
// /proc/pressure/memory; Some60 and Full60 are the shares of the last
// minute, in percent, that some task, or all of them at once, stalled on
// memory.
type MemoryPSI struct {
	From   string  `json:"from"`
	Some60 float64 `json:"some_avg60"`
	Full60 float64 `json:"full_avg60"`
}

// level maps the stall shares to the Mac's levels: critical from
// psiCriticalFull of full, else warn from psiWarnSome of some, else normal.
func (p MemoryPSI) level() int {
	switch {
	case p.Full60 >= psiCriticalFull:
		return MemoryCritical
	case p.Some60 >= psiWarnSome:
		return MemoryWarn
	}
	return MemoryNormal
}

// MemorySlice is a Linux user slice's memory: its name, memory.current and
// memory.high in bytes (HighBytes 0: none, "max").
type MemorySlice struct {
	Name         string `json:"name"`
	CurrentBytes int64  `json:"current_bytes"`
	HighBytes    int64  `json:"high_bytes,omitempty"`
}

// PSIText is the stall shares a Linux level was read from, as the status
// line and the doctor say them: "some 14.8%, full 2.1% of the last minute,
// PSI of user-1001.slice"; "" without them (macOS).
func (s MemorySample) PSIText() string {
	if s.PSI == nil {
		return ""
	}
	from := s.PSI.From
	if from == psiFromMachine {
		from = "the machine"
	}
	return fmt.Sprintf("some %.1f%%, full %.1f%% of the last minute, PSI of %s", s.PSI.Some60, s.PSI.Full60, from)
}

// SliceText is the user slice's memory against its memory.high: "user-1001.slice
// 46.9 of 47.0 GB (memory.high)", "user-1001.slice 21.4 GB (no memory.high)";
// "" without it (macOS).
func (s MemorySample) SliceText() string {
	if s.Slice == nil {
		return ""
	}
	const gb = 1 << 30
	if s.Slice.HighBytes <= 0 {
		return fmt.Sprintf("%s %.1f GB (no memory.high)", s.Slice.Name, float64(s.Slice.CurrentBytes)/gb)
	}
	return fmt.Sprintf("%s %.1f of %.1f GB (memory.high)", s.Slice.Name, float64(s.Slice.CurrentBytes)/gb, float64(s.Slice.HighBytes)/gb)
}

// userSlice is uid's slice under cgroupRoot: "user.slice/user-1001.slice".
func userSlice(uid int) string { return fmt.Sprintf("user.slice/user-%d.slice", uid) }

// linuxDefaults sets the Linux files' root to this machine's / and the
// slice to this uid's, where the probe leaves them unset: the daemons run
// as the user whose slice holds them and the agents (Slice=user-<uid>.slice
// on the server), so the slice is the uid's whichever unit runs the reader.
func (p memoryProbe) linuxDefaults() memoryProbe {
	if p.root == nil {
		p.root = os.DirFS("/")
	}
	if p.slice == "" {
		p.slice = userSlice(os.Getuid())
	}
	return p
}

// readLinux reads s's level, swap and slice from the probe's root: the PSI
// (readPSI), /proc/meminfo, the slice's memory.current and memory.high. A
// part that cannot be read is one failure, never missing.
func (p memoryProbe) readLinux(s *MemorySample) []memoryFailure {
	var fails []memoryFailure
	if psi, f := p.readPSI(); f != nil {
		fails = append(fails, *f)
	} else {
		s.PSI, s.Level = psi, psi.level()
	}
	if swap, f := p.readMeminfo(); f != nil {
		fails = append(fails, *f)
	} else {
		s.Swap = swap
	}
	s.Slice = p.readSlice()
	return fails
}

// readPSI reads the slice's memory.pressure, else the machine's: a failure
// of both is one failure of psiOID, of the machine file's kind, with both
// causes.
func (p memoryProbe) readPSI() (*MemoryPSI, *memoryFailure) {
	file := path.Join(cgroupRoot, p.slice, "memory.pressure")
	psi, kind, why := readPSIFile(p.root, file)
	if kind == "" {
		psi.From = path.Base(p.slice)
		return psi, nil
	}
	machine, mkind, mwhy := readPSIFile(p.root, machinePSI)
	if mkind == "" {
		machine.From = psiFromMachine
		return machine, nil
	}
	return nil, &memoryFailure{oid: psiOID, kind: mkind, text: why + "; " + mwhy}
}

// readPSIFile reads one pressure file: its stall shares, or the kind of
// failure (memoryFailRead, memoryFailParse) and why.
func readPSIFile(root fs.FS, file string) (*MemoryPSI, string, string) {
	b, err := fs.ReadFile(root, file)
	if err != nil {
		return nil, memoryFailRead, "/" + file + ": " + readCause(err)
	}
	psi, ok := parsePSI(string(b))
	if !ok {
		return nil, memoryFailParse, "/" + file + ` has no "some" and "full" lines with an avg60`
	}
	return &psi, "", ""
}

// parsePSI reads a pressure file ("some avg10=0.00 avg60=0.31 avg300=0.12
// total=48211913", then the full line): the avg60 of both lines, which it
// needs.
func parsePSI(text string) (MemoryPSI, bool) {
	var p MemoryPSI
	var some, full bool
	for sc := bufio.NewScanner(strings.NewReader(text)); sc.Scan(); {
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		v, ok := psiAvg60(f[1:])
		switch {
		case !ok:
		case f[0] == "some":
			p.Some60, some = v, true
		case f[0] == "full":
			p.Full60, full = v, true
		}
	}
	return p, some && full
}

// psiAvg60 is the avg60= value among a pressure line's fields.
func psiAvg60(fields []string) (float64, bool) {
	for _, f := range fields {
		if v, ok := strings.CutPrefix(f, "avg60="); ok {
			n, err := strconv.ParseFloat(v, 64)
			return n, err == nil && n >= 0 && n <= 100
		}
	}
	return 0, false
}

// readMeminfo reads the swap from /proc/meminfo.
func (p memoryProbe) readMeminfo() (*MemorySwap, *memoryFailure) {
	b, err := fs.ReadFile(p.root, meminfoPath)
	if err != nil {
		return nil, &memoryFailure{oid: meminfoOID, kind: memoryFailRead, text: "/" + meminfoPath + ": " + readCause(err)}
	}
	swap, ok := parseMeminfo(string(b))
	if !ok {
		return nil, &memoryFailure{oid: meminfoOID, kind: memoryFailParse, text: "/" + meminfoPath + " has no SwapTotal and SwapFree lines in kB"}
	}
	return swap, nil
}

// parseMeminfo reads /proc/meminfo's SwapTotal and SwapFree (kB): the swap
// in use is their difference, as free(1) counts it.
func parseMeminfo(text string) (*MemorySwap, bool) {
	vals := map[string]int64{}
	for sc := bufio.NewScanner(strings.NewReader(text)); sc.Scan(); {
		key, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok || (key != "SwapTotal" && key != "SwapFree") {
			continue
		}
		f := strings.Fields(rest)
		if len(f) != 2 || f[1] != "kB" {
			return nil, false
		}
		n, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil || n < 0 {
			return nil, false
		}
		vals[key] = n << 10
	}
	total, okTotal := vals["SwapTotal"]
	free, okFree := vals["SwapFree"]
	if !okTotal || !okFree || free > total {
		return nil, false
	}
	return &MemorySwap{UsedBytes: total - free, TotalBytes: total}, true
}

// readSlice reads the slice's memory.current and memory.high ("max", or
// none: HighBytes 0); nil when memory.current cannot be read (no slice, no
// memory controller), which is no failure: the level does not need it.
func (p memoryProbe) readSlice() *MemorySlice {
	dir := path.Join(cgroupRoot, p.slice)
	current, ok := readCgroupBytes(p.root, path.Join(dir, "memory.current"))
	if !ok {
		return nil
	}
	high, _ := readCgroupBytes(p.root, path.Join(dir, "memory.high"))
	return &MemorySlice{Name: path.Base(p.slice), CurrentBytes: current, HighBytes: high}
}

// readCgroupBytes reads a cgroup file of one number of bytes; "max" is 0.
func readCgroupBytes(root fs.FS, file string) (int64, bool) {
	b, err := fs.ReadFile(root, file)
	if err != nil {
		return 0, false
	}
	v := strings.TrimSpace(string(b))
	if v == "max" {
		return 0, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil && n >= 0
}

// readCause is why a file could not be read, without its path (the caller
// names it): "no such file or directory".
func readCause(err error) string {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return pe.Err.Error()
	}
	return err.Error()
}
