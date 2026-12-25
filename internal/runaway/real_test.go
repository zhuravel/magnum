//go:build darwin || linux

package runaway

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/scratch"
)

// sleeper makes this test binary a process that sleeps and ends by itself:
// macOS hides the environment of its own /bin/sleep.
const sleeper = "MAGNUM_TEST_RUNAWAY_SLEEPER"

func TestMain(m *testing.M) {
	switch os.Getenv(sleeper) {
	case "":
		os.Exit(m.Run())
	case "parent": // of two of the system's own sleeps, in its group
		for range 2 {
			if err := exec.Command("/bin/sleep", "20").Start(); err != nil {
				os.Exit(1)
			}
		}
	}
	time.Sleep(20 * time.Second)
}

// sleepers starts n sleepers in a process group of their own with the
// marker folder ("" = none), working in dir, and returns the group's id and the pids. They
// get nothing of this process's environment, and the cleanup kills what is
// left of them by pid.
func sleepers(t *testing.T, n int, folder, dir string) (pgid int, pids []int) {
	t.Helper()
	for range n {
		cmd := exec.Command(os.Args[0])
		cmd.Dir = dir
		cmd.Env = []string{sleeper + "=1", "A=b=c"}
		if folder != "" {
			cmd.Env = append(cmd.Env, envFolder+"="+folder)
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		if pgid == 0 {
			pgid = cmd.Process.Pid
		}
		pids = append(pids, cmd.Process.Pid)
	}
	return pgid, pids
}

// only is the machine's reader with the table cut to the groups the test
// started: a daemon's own agents may run on this machine.
type only struct {
	Reader
	groups []int
}

func (o only) Table() ([]Proc, error) {
	ps, err := o.Reader.Table()
	return slices.DeleteFunc(ps, func(p Proc) bool { return !slices.Contains(o.groups, p.PGID) }), err
}

// The kernel's own reads and kill(2): a group with the marker is stopped,
// one of the same size without it is not, and nothing the test did not
// start is ever signalled.
func TestARealGroupIsStoppedAndAnUnmarkedOneIsNot(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir()) // the kernel gives the real path
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(checkout, "spec")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	folder := "/Volumes/Work/.ms/r/" + scratch.ID(checkout, "codex-review")
	marked, markedPIDs := sleepers(t, 5, folder, sub)
	plain, plainPIDs := sleepers(t, 5, "", sub)
	g := New(Options{Procs: 4, Roles: []string{"claude-judge", "codex-review"}, File: t.TempDir() + "/runaway.jsonl"})
	g.read = only{g.read, []int{marked, plain}}
	g.sig.kill = func(pid int, sig syscall.Signal) error {
		if pid != -marked {
			t.Errorf("%s asked for %d, which is not the marked group", signalName(sig), pid)
			return syscall.EPERM
		}
		return syscall.Kill(pid, sig)
	}
	waitMarked(t, g, markedPIDs, folder)
	looks(t, g, 2)

	live := func(pgid int) int {
		ps, err := g.read.Group(pgid)
		if err != nil {
			t.Fatal(err)
		}
		return len(slices.DeleteFunc(ps, func(p Proc) bool { return p.Zombie || p.Stopped }))
	}
	if n := live(marked); n != 0 {
		t.Errorf("%d members of the marked group live, want none", n)
	}
	if n := live(plain); n != len(plainPIDs) {
		t.Errorf("%d members of the unmarked group run, want %d", n, len(plainPIDs))
	}
	got := map[string]int{}
	for _, r := range records(t, g) {
		got[fmt.Sprintf("%s %d killed %d left %d", r.Kind, r.PGID, r.Killed, r.Left)]++
	}
	if len(got) != 2 || got[fmt.Sprintf("stopped %d killed 5 left 0", marked)] != 1 || got[fmt.Sprintf("kept %d killed 0 left 0", plain)] != 1 {
		t.Errorf("records %v", got)
	}
}

// macOS shows no environment for its own /bin/sleep, though it inherits the
// marker: the reader says hidden, no error, and its parent is the marked
// member of the group. With System Integrity Protection off, as on GitHub's
// runners, the kernel hides nothing and the marker shows.
func TestMacOSHidesTheEnvironmentOfItsOwnPrograms(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS hides an environment")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Dir = dir
	cmd.Env = []string{sleeper + "=parent", envFolder + "=" + folderA}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	parent, read := cmd.Process.Pid, thisSystem().read
	sleeps := func() []Proc {
		ps, _ := read.Group(parent)
		return slices.DeleteFunc(ps, func(p Proc) bool { return p.Name != "sleep" || p.PPID != parent || p.Zombie })
	}
	t.Cleanup(func() {
		for _, p := range sleeps() {
			_ = syscall.Kill(p.PID, syscall.SIGKILL)
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	for deadline := time.Now().Add(10 * time.Second); len(sleeps()) < 2; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the two sleeps did not start")
		}
	}
	status, _ := exec.Command("/usr/bin/csrutil", "status").Output()
	unprotected := strings.Contains(string(status), "disabled")
	for _, p := range sleeps() {
		switch e, err := read.Env(p.PID); {
		case unprotected && err == nil && e.Folder == folderA:
		case !errors.Is(err, ErrHidden):
			t.Errorf("sleep: %+v, %v; want ErrHidden (protection off: %v)", e, err, unprotected)
		}
		if got, err := read.Cwd(p.PID); err != nil || got != dir {
			t.Errorf("sleep works in %q, %v; want %q", got, err, dir)
		}
	}
	if e, err := read.Env(parent); err != nil || e.Folder != folderA {
		t.Errorf("their parent: %+v, %v; want its marker", e, err)
	}
}

// waitMarked waits until each of pids shows the marker: a child has its own
// environment only once it runs its program.
func waitMarked(t *testing.T, g *Guard, pids []int, folder string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for _, pid := range pids {
		for {
			e, err := g.read.Env(pid)
			if err == nil && e.Folder == folder {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the kernel shows no marker for a child that has it: %v", err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// The machine's reader lists this process as it is, and its memory readings
// are plausible where it has them.
func TestTheMachinesReaderKnowsThisProcess(t *testing.T) {
	sys := thisSystem()
	ps, err := sys.read.Table()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ps, func(p Proc) bool { return p.PID == os.Getpid() })
	if i < 0 {
		t.Fatal("the table does not list this process")
	}
	if p := ps[i]; p.PPID != os.Getppid() || p.PGID != syscall.Getpgrp() || p.UID != os.Getuid() || p.Start <= 0 || p.Zombie || p.Stopped || p.Name == "" {
		t.Fatalf("this process reads as %+v", p)
	}
	wd, err := os.Getwd()
	if err == nil {
		wd, err = filepath.EvalSymlinks(wd)
	}
	if got, cerr := sys.read.Cwd(os.Getpid()); err != nil || cerr != nil || got != wd {
		t.Fatalf("this process works in %q, %v; want %q, %v", got, cerr, wd, err)
	}
	if _, err := sys.read.Cwd(1 << 30); !errors.Is(err, syscall.ESRCH) && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no such process: %v", err)
	}
	if sys.pressure != nil {
		if _, err := sys.pressure(); err != nil || sys.physical < gib {
			t.Fatalf("pressure: %v, physical memory %d", err, sys.physical)
		}
	}
}
