package runaway

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	testUID    = 501
	testSelf   = 900
	testParent = 800
	testPGID   = 5000
	folderA    = "/Volumes/Work/.ms/r/abcdefgh"
	folderB    = "/Users/alice/.ms/f/abcdefg2"
	gib        = int64(1) << 30
)

// world is a fake machine: its processes, their environments and what the
// guard sent. Its signals act on the processes as the kernel's do.
type world struct {
	// mu is held by the methods the guard calls, on two goroutines while a
	// proof hangs, and so while a hook (onStop, onKill, onEnv) runs. A test
	// that changes the rest beside a hung proof waits for it first
	// (synctest.Wait).
	mu    sync.Mutex
	t     *testing.T
	procs []Proc
	envs  map[int]Env
	bad   map[int]error // pids whose environment cannot be read
	// cwds are the working directories; one that is not set is in the
	// process's own scratch folder. badCwd are the pids without a readable
	// one, and a read of hangs' waits until the channel is closed.
	cwds   map[int]string
	badCwd map[int]error
	hangs  map[int]chan struct{}
	sent   []string
	// reads counts the reads of an environment.
	reads int
	// onStop and onKill run once, after a signal acted; a KILL kills unless
	// immortal holds the pid.
	onStop   func()
	onKill   func()
	immortal map[int]bool
	// restless is a pid that no STOP freezes (0: none).
	restless int
	tableErr error
	// onEnv runs once, at the next read of an environment.
	onEnv func()
	// slow is how long each read of an environment takes.
	slow time.Duration
	// envPanics makes the next read of an environment panic.
	envPanics bool
	// ghosts are listed by Table alone: they ended before their read.
	ghosts []Proc
}

func newWorld(t *testing.T) *world {
	t.Helper()
	return &world{t: t, envs: map[int]Env{}, bad: map[int]error{}, cwds: map[int]string{}, badCwd: map[int]error{}, hangs: map[int]chan struct{}{}, immortal: map[int]bool{}}
}

// add puts n processes named name in group pgid, orphans of launchd, each
// with folder's marker ("" = none).
func (w *world) add(pgid, n int, name, folder string) {
	for i := range n {
		pid := pgid + 1 + i // the leader has exited: no member has the group's id
		w.procs = append(w.procs, Proc{PID: pid, PPID: 1, PGID: pgid, UID: testUID, Start: int64(1000 + i), Name: name})
		w.envs[pid] = Env{Folder: folder}
	}
}

func (w *world) proc(pid int) *Proc {
	i := slices.IndexFunc(w.procs, func(p Proc) bool { return p.PID == pid })
	if i < 0 {
		w.t.Fatalf("no process %d", pid)
	}
	return &w.procs[i]
}

func (w *world) remove(gone func(Proc) bool) { w.procs = slices.DeleteFunc(w.procs, gone) }

func (w *world) Table() ([]Proc, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.tableErr != nil {
		return nil, w.tableErr
	}
	return append(slices.Clone(w.procs), w.ghosts...), nil
}

func (w *world) Group(pgid int) ([]Proc, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(w.procs), func(p Proc) bool { return p.PGID != pgid }), nil
}

func (w *world) slowness() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.slow
}

func (w *world) Env(pid int) (Env, error) {
	time.Sleep(w.slowness())
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reads++
	if f := w.onEnv; f != nil {
		w.onEnv = nil
		f()
	}
	if w.envPanics {
		w.envPanics = false
		panic("a read that panics")
	}
	if err := w.bad[pid]; err != nil {
		return Env{}, err
	}
	i := slices.IndexFunc(w.procs, func(p Proc) bool { return p.PID == pid })
	if i < 0 || w.procs[i].Zombie {
		return Env{}, syscall.EINVAL // the kernel's word for both
	}
	return w.envs[pid], nil
}

// Cwd fails the test for a process that has no marker: the guard has no
// business with another program's directory, which may hang.
func (w *world) Cwd(pid int) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if f := w.envs[pid].Folder; (f == "" || f == noFolder) && w.bad[pid] == nil {
		w.t.Errorf("the working directory of %d was read, which has no marker", pid)
	}
	if c := w.hangs[pid]; c != nil {
		w.mu.Unlock()
		<-c
		w.mu.Lock()
	}
	if err := w.badCwd[pid]; err != nil {
		return "", err
	}
	if d, ok := w.cwds[pid]; ok {
		return d, nil
	}
	if f := w.envs[pid].Folder; f != "" {
		return f, nil
	}
	return folderA + "/tmp", nil // a hidden one's
}

func (w *world) kill(pid int, sig syscall.Signal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = append(w.sent, fmt.Sprintf("%s %d", signalName(sig), pid))
	hit := false
	for i := range w.procs {
		if p := &w.procs[i]; p.PGID == -pid && !p.Zombie {
			hit = true
			if sig != syscall.SIGKILL {
				p.Stopped = sig == syscall.SIGSTOP && p.PID != w.restless
			}
		}
	}
	if !hit {
		return syscall.ESRCH
	}
	switch {
	case sig == syscall.SIGKILL:
		w.remove(func(p Proc) bool { return p.PGID == -pid && !w.immortal[p.PID] })
		if f := w.onKill; f != nil {
			w.onKill = nil
			f()
		}
	case sig == syscall.SIGSTOP && w.onStop != nil:
		f := w.onStop
		w.onStop = nil
		f()
	}
	return nil
}

func (w *world) pgidOf(pid int) (int, error) {
	switch pid {
	case testSelf, testParent:
		return pid + 10000, nil // neither leads its group
	case 1:
		return 1, nil
	}
	return 0, syscall.ESRCH
}

// guard is a guard of w with the default limits, on a machine of 64 GiB at
// normal pressure, and its log.
func (w *world) guard() (*Guard, *bytes.Buffer) {
	var log bytes.Buffer
	return &Guard{procs: 400, percent: 50, log: slog.New(slog.NewTextHandler(&log, nil)), file: filepath.Join(w.t.TempDir(), "state", "runaway.jsonl"),
		uid: testUID, read: w, physical: 64 * gib, pressure: func() (bool, error) { return false, nil },
		sig: signaler{kill: w.kill, pgidOf: w.pgidOf, members: w.Group, self: testSelf, parent: func() int { return testParent }, uid: testUID}}, &log
}

// looks takes n samples.
func looks(t *testing.T, g *Guard, n int) {
	t.Helper()
	for range n {
		g.look(t.Context())
	}
}

func records(t *testing.T, g *Guard) []Record {
	t.Helper()
	rs, err := ReadSince(g.file, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// wantSent fails unless exactly these signals went out.
func (w *world) wantSent(want ...string) {
	w.t.Helper()
	if !slices.Equal(w.sent, want) {
		w.t.Fatalf("signals sent: %q, want %q", w.sent, want)
	}
}

var errDenied = errors.New("operation not permitted")
