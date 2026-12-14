package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// linuxMemoryFixtures holds one folder per golden case of the Linux memory
// probe: a root with the files it reads (the user slice's cgroup files
// under sys/fs/cgroup, proc/pressure/memory, proc/meminfo; placeholders
// only) and want.json, the sample and the failures (oid:kind) it reads.
const linuxMemoryFixtures = "testdata/memory/linux"

// fixtureSlice is the fixtures' user slice, of uid 1001.
const fixtureSlice = "user.slice/user-1001.slice"

// linuxProbe is the probe of the Linux way on the fixture root name.
func linuxProbe(name string) memoryProbe {
	return memoryProbe{goos: "linux", root: os.DirFS(filepath.Join(linuxMemoryFixtures, name)), slice: fixtureSlice}
}

// Each golden case reads as its want.json says: the level from the user
// slice's memory.pressure (PSI), else the machine's /proc/pressure/memory;
// the swap from /proc/meminfo; the slice's memory.current against its
// memory.high; a file that is missing or does not parse is unknown with its
// cause, one failure per part. No program runs.
func TestTheLinuxMemoryProbeReadsTheGoldenSamples(t *testing.T) {
	entries, err := os.ReadDir(linuxMemoryFixtures)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	cases := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		cases++
		t.Run(e.Name(), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(linuxMemoryFixtures, e.Name(), "want.json"))
			if err != nil {
				t.Fatal(err)
			}
			var want struct {
				Sample   MemorySample `json:"sample"`
				Failures []string     `json:"failures"`
			}
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			want.Sample.SampledAt = now
			run := &execx.Fake{}
			got, fails := readMemory(t.Context(), run, linuxProbe(e.Name()), now)
			if !reflect.DeepEqual(got, want.Sample) {
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(want.Sample)
				t.Errorf("sample =\n%s\nwant\n%s", gotJSON, wantJSON)
			}
			keys := []string{}
			for _, f := range fails {
				keys = append(keys, f.oid+":"+f.kind)
				if f.missing {
					t.Errorf("failure %s stops the probing; on Linux nothing does", f.oid)
				}
			}
			if !slices.Equal(keys, want.Failures) {
				t.Errorf("failures = %q, want %q", keys, want.Failures)
			}
			if len(run.Calls) != 0 {
				t.Errorf("the Linux probe ran %d commands", len(run.Calls))
			}
		})
	}
	if cases < 8 {
		t.Fatalf("%d golden cases, want the 8 at least", cases)
	}
}

// The three levels of the Mac, from the share of the last minute (avg60)
// that the slice's tasks stalled on memory: warn from 10% for some of them
// (some), critical from 10% for all of them at once (full).
func TestPSIMapsToTheMacsThreeLevels(t *testing.T) {
	for _, c := range []struct {
		some, full float64
		want       int
	}{
		{0, 0, MemoryNormal},
		{9.99, 9.99, MemoryNormal},
		{10, 0, MemoryWarn},
		{80, 9.99, MemoryWarn},
		{10, 10, MemoryCritical},
		{63.4, 27.93, MemoryCritical},
	} {
		if got := (MemoryPSI{Some60: c.some, Full60: c.full}).level(); got != c.want {
			t.Errorf("some %.2f full %.2f = %s, want %s", c.some, c.full, PressureName(got), PressureName(c.want))
		}
	}
	for _, c := range []struct {
		in         string
		some, full float64
		ok         bool
	}{
		{"some avg10=0.00 avg60=0.31 avg300=0.12 total=48211913\nfull avg10=0.00 avg60=0.00 avg300=0.01 total=10423611\n", 0.31, 0, true},
		{"full avg10=1.00 avg60=2.50 avg300=0.00 total=1\nsome avg10=3.00 avg60=4.25 avg300=0.00 total=2\n", 4.25, 2.5, true},
		{"some avg10=0.00 avg60=0.31 avg300=0.12 total=48211913\n", 0, 0, false},
		{"some avg10=0.00 avg60=x avg300=0.12 total=1\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=1\n", 0, 0, false},
		{"", 0, 0, false},
	} {
		p, ok := parsePSI(c.in)
		if ok != c.ok || (ok && (p.Some60 != c.some || p.Full60 != c.full)) {
			t.Errorf("parsePSI(%q) = %+v, %v; want some %.2f full %.2f, %v", c.in, p, ok, c.some, c.full, c.ok)
		}
	}
	for _, c := range []struct {
		in          string
		used, total int64
		ok          bool
	}{
		{"MemTotal: 100 kB\nSwapTotal:  8 kB\nSwapFree:   2 kB\n", 6 << 10, 8 << 10, true},
		{"SwapFree: 0 kB\nSwapTotal: 0 kB\n", 0, 0, true},
		{"MemTotal: 100 kB\nSwapTotal: 8 kB\n", 0, 0, false},
		{"SwapTotal: x kB\nSwapFree: 1 kB\n", 0, 0, false},
		{"SwapTotal: 1 kB\nSwapFree: 2 kB\n", 0, 0, false}, // more free than there is
	} {
		s, ok := parseMeminfo(c.in)
		if ok != c.ok || (ok && (s.UsedBytes != c.used || s.TotalBytes != c.total)) {
			t.Errorf("parseMeminfo(%q) = %+v, %v; want used %d total %d, %v", c.in, s, ok, c.used, c.total, c.ok)
		}
	}
}

// The words of a Linux sample, as status and doctor say them; a macOS
// sample has none.
func TestALinuxSampleSaysItsPSIAndItsSlice(t *testing.T) {
	s, _ := readMemory(t.Context(), &execx.Fake{}, linuxProbe("slice-warn"), time.Now())
	if got, want := s.PSIText(), "some 14.8%, full 2.1% of the last minute, PSI of user-1001.slice"; got != want {
		t.Errorf("PSIText = %q, want %q", got, want)
	}
	if got, want := s.SliceText(), "user-1001.slice 46.9 of 47.0 GB (memory.high)"; got != want {
		t.Errorf("SliceText = %q, want %q", got, want)
	}
	s, _ = readMemory(t.Context(), &execx.Fake{}, linuxProbe("slice-without-psi"), time.Now())
	if got, want := s.PSIText(), "some 0.0%, full 0.0% of the last minute, PSI of the machine"; got != want {
		t.Errorf("PSIText of the machine = %q, want %q", got, want)
	}
	if got, want := s.SliceText(), "user-1001.slice 21.4 GB (no memory.high)"; got != want {
		t.Errorf("SliceText without memory.high = %q, want %q", got, want)
	}
	if mac := (MemorySample{Level: MemoryWarn}); mac.PSIText() != "" || mac.SliceText() != "" {
		t.Errorf("a macOS sample says %q, %q", mac.PSIText(), mac.SliceText())
	}
}

// On Linux the health check samples the user slice's PSI instead of running
// sysctl, and the levels it reads drive the same events, toast and hold as
// on macOS: warn for memory_hold_after holds new automatic rounds, critical
// toasts once, two normal samples end the hold.
func TestOnLinuxThePSILevelsDriveTheMemoryHold(t *testing.T) {
	run := &execx.Fake{}
	h := newHarness(t, func(h *harness) { h.d.MemoryRunner = run })
	sample := func(name string) {
		t.Helper()
		h.e.mem.probe = linuxProbe(name)
		h.advance(time.Minute)
		memoryCheck(h)
	}
	sample("slice-normal")
	if got := memorySample(h); got.Level != MemoryNormal || got.PSI == nil || got.PSI.From != "user-1001.slice" || got.Slice == nil || got.Swap == nil {
		t.Fatalf("first sample = %+v", got)
	}
	for range 11 {
		sample("slice-warn")
	}
	if _, ok := memoryHeld(h); !ok {
		t.Fatal("eleven minutes at warn held nothing")
	}
	sample("slice-critical")
	critical := 0
	for _, toast := range h.nh.all() {
		if strings.HasPrefix(toast, "magnum: memory pressure critical | ") {
			critical++
		}
	}
	if critical != 1 {
		t.Fatalf("a critical sample toasted %d times, want once: %q", critical, h.nh.all())
	}
	sample("slice-normal")
	sample("slice-normal")
	if _, ok := memoryHeld(h); ok {
		t.Fatal("two normal samples did not end the hold")
	}
	evs := h.events(EventMemoryPressure)
	var levels []string
	for _, ev := range evs {
		levels = append(levels, ev.Level)
	}
	if want := []string{"info", "warn", "info"}; !slices.Equal(levels, want) {
		t.Fatalf("pressure events %q, want %q (the first reading, warn, back to normal; one critical sample counts not)", levels, want)
	}
	if len(run.Calls) != 0 {
		t.Fatalf("the Linux probe ran %d commands: %v", len(run.Calls), run.Calls)
	}
}

// On Linux, as on macOS, each part that cannot be read is warned about
// once per cause (its file and kind of failure) since the daemon started,
// later ones are debug lines, and the sampling never stops: a file that
// comes back is read again.
func TestOnLinuxEveryWarningOfTheMemoryProbeIsOncePerCause(t *testing.T) {
	h, logs := quietHarness(t, func(h *harness) { h.d.MemoryRunner = &execx.Fake{} })
	sample := func(name string) {
		t.Helper()
		h.e.mem.probe = linuxProbe(name)
		memoryCheck(h)
		h.advance(time.Minute)
	}
	for range 3 {
		sample("no-psi")
	}
	const msg = "cannot read the machine's memory"
	if n := logLines(logs, "WARN", msg); n != 1 {
		t.Fatalf("%d warnings over three samples without PSI, want 1:\n%s", n, logs.String())
	}
	if n := logLines(logs, "DEBUG", msg); n != 2 {
		t.Fatalf("%d debug lines, want the two repeats", n)
	}
	sample("bad-psi")
	sample("bad-psi")
	sample("no-meminfo")
	sample("no-meminfo")
	w := warnLines(logs)
	if len(w) != 3 {
		t.Fatalf("warnings:\n%s", strings.Join(w, "\n"))
	}
	for i, want := range []string{"/proc/pressure/memory: no such file or directory", "has no \\\"some\\\" and \\\"full\\\" lines", "/proc/meminfo: no such file or directory"} {
		if !strings.Contains(w[i], msg) || !strings.Contains(w[i], want) {
			t.Errorf("warning %d = %s, want the cause %q", i, w[i], want)
		}
	}
	if h.e.mem.off {
		t.Fatal("a missing file stopped the sampling")
	}
	sample("slice-normal")
	if got := memorySample(h); got.Level != MemoryNormal || got.Swap == nil || got.Cause != "" {
		t.Fatalf("the sample once the files are back = %+v", got)
	}
}
