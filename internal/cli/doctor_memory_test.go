package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// `magnum doctor` has one memory line: the machine's pressure level and
// swap read now, as the daemon samples them, a WARN at critical pressure,
// and a SKIP when the level cannot be read (no such sysctl off macOS).
func TestDoctorSaysTheMachinesMemory(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	fake := d.Run.(*execx.Fake)
	base := fake.Rules
	const swap = "total = 51200.00M  used = 50281.62M  free = 918.38M  (encrypted)\n"
	answers := func(level execx.Rule) {
		fake.Rules = append([]execx.Rule{level,
			{Prefix: []string{"/usr/sbin/sysctl", "-n", "vm.swapusage"}, Result: execx.Result{Stdout: []byte(swap)}}}, base...)
	}
	prints := func(level string) execx.Rule {
		return execx.Rule{Prefix: []string{"/usr/sbin/sysctl", "-n", "kern.memorystatus_vm_pressure_level"}, Result: execx.Result{Stdout: []byte(level)}}
	}
	check := func() doctorCheck {
		t.Helper()
		var found []doctorCheck
		for _, c := range doctorRun(context.Background(), d) {
			if c.Name == "memory" {
				found = append(found, c)
			}
		}
		if len(found) != 1 {
			t.Fatalf("%d memory checks: %+v", len(found), found)
		}
		return found[0]
	}

	for level, want := range map[string]string{"1\n": "memory pressure normal, swap 49.1 of 50.0 GB used", "2\n": "memory pressure warn, swap 49.1 of 50.0 GB used"} {
		answers(prints(level))
		if c := check(); c.Status != doctorPass || c.Detail != want || c.Fix != "" {
			t.Errorf("level %q = %+v, want PASS %q", level, c, want)
		}
	}

	answers(prints("4\n"))
	if c := check(); c.Status != doctorWarn || c.Detail != "memory pressure critical, swap 49.1 of 50.0 GB used" || !strings.Contains(c.Fix, "magnum status") {
		t.Errorf("critical = %+v, want a WARN with a fix", c)
	}

	answers(execx.Rule{Prefix: []string{"/usr/sbin/sysctl", "-n", "kern.memorystatus_vm_pressure_level"},
		Result: execx.Result{Code: 1, Stderr: []byte("sysctl: unknown oid 'kern.memorystatus_vm_pressure_level'\n")}})
	if c := check(); c.Status != doctorSkip ||
		c.Detail != "memory pressure unknown (sysctl kern.memorystatus_vm_pressure_level failed: sysctl: unknown oid 'kern.memorystatus_vm_pressure_level'), swap 49.1 of 50.0 GB used" {
		t.Errorf("unreadable level = %+v, want a SKIP with the cause", c)
	}
}

// Off macOS the memory check reads the user slice's PSI, the swap of
// /proc/meminfo and the slice against its memory.high, with no sysctl: a
// PASS with the level and the PSI it came from, a WARN at critical, a SKIP
// with the cause when no pressure file can be read.
func TestDoctorOffMacOSReadsTheMemoryFromTheUserSlicesPSI(t *testing.T) {
	storetest.Serial(t) // swaps the host's system
	t.Cleanup(execx.SetHostOS("linux"))
	root := t.TempDir()
	slice := fmt.Sprintf("user-%d.slice", os.Getuid())
	write := func(rel, data string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := "sys/fs/cgroup/user.slice/" + slice
	write("proc/meminfo", "MemTotal:       65771340 kB\nSwapTotal:       8388608 kB\nSwapFree:        2097152 kB\n")
	write(dir+"/memory.current", "50398412800\n")
	write(dir+"/memory.high", "50512388096\n")
	psi := func(some, full string) {
		write(dir+"/memory.pressure", "some avg10=0.00 avg60="+some+" avg300=0.00 total=1\nfull avg10=0.00 avg60="+full+" avg300=0.00 total=1\n")
	}
	run := &execx.Fake{}
	d := doctorDeps{Run: run, MemoryRoot: os.DirFS(root)}
	check := func() doctorCheck {
		t.Helper()
		checks := doctorMemory(context.Background(), d)
		if len(checks) != 1 {
			t.Fatalf("%d memory checks: %+v", len(checks), checks)
		}
		return checks[0]
	}
	rest := ", swap 6.0 of 8.0 GB used, " + slice + " 46.9 of 47.0 GB (memory.high)"

	psi("14.82", "2.10")
	if c, want := check(), "memory pressure warn (some 14.8%, full 2.1% of the last minute, PSI of "+slice+")"+rest; c.Status != doctorPass || c.Detail != want {
		t.Errorf("warn = %+v\nwant PASS %q", c, want)
	}
	psi("63.40", "27.93")
	if c := check(); c.Status != doctorWarn || !strings.HasPrefix(c.Detail, "memory pressure critical (some 63.4%, full 27.9%") || !strings.Contains(c.Fix, "magnum status") {
		t.Errorf("critical = %+v, want a WARN with a fix", c)
	}
	if err := os.Remove(filepath.Join(root, dir, "memory.pressure")); err != nil {
		t.Fatal(err)
	}
	if c := check(); c.Status != doctorSkip || !strings.Contains(c.Detail, "memory pressure unknown (/"+dir+"/memory.pressure: no such file or directory; "+
		"/proc/pressure/memory: no such file or directory)") {
		t.Errorf("no PSI = %+v, want a SKIP with the cause", c)
	}
	if len(run.Calls) != 0 {
		t.Errorf("the check ran %d commands off macOS: %v", len(run.Calls), run.Calls)
	}
}
