package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/store"
)

// fakeProcs is the machine's processes as the stray sweep and the memory
// hold see them: a process table, the working directories lsof would print,
// the starts ProcessStart would read and the signals sent, which change the
// table as the test says. No real process is read or signalled.
type fakeProcs struct {
	root string // the scratch root: <root>/<folder>/... is in a scratch folder

	mu       sync.Mutex
	table    []execx.Process
	cwds     map[int]string
	tableErr error
	cwdErr   error
	started  map[int]string // what ProcessStart reads when it is not the table's start
	signals  []string       // "TERM -812", "KILL 812"
	cwdAsked [][]int
	tables   int // the table reads
	hold     chan struct{}
	// ignoreTerm are the pids a TERM leaves running; KILL ends any.
	ignoreTerm map[int]bool
	// afterTerm runs, under mu, once a TERM was sent.
	afterTerm func(f *fakeProcs)
	shells    map[string]int // a pane's shell pid
}

func newFakeProcs(t *testing.T) *fakeProcs {
	t.Helper()
	root := filepath.Join(t.TempDir(), scratch.Top, scratch.Review)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	return &fakeProcs{root: root, cwds: map[int]string{}, started: map[int]string{}, ignoreTerm: map[int]bool{}, shells: map[string]int{}}
}

// install is a harness mod: the engine reads and signals the fake.
func (f *fakeProcs) install(h *harness) {
	h.d.MachineProcs = MachineProcs{Table: f.readTable, Cwds: f.readCwds, Start: f.start, Signal: f.signal, Folder: f.folder, Shell: f.shell}
}

// start is a process's lstart in the fake table.
const fakeStart = "Sat Dec 12 08:00:00 2026"

// add puts processes in the table, each with cwd ("" = lsof shows none).
func (f *fakeProcs) add(cwd string, procs ...execx.Process) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range procs {
		if p.Start == "" {
			p.Start = fakeStart
		}
		f.table = append(f.table, p)
		if cwd != "" {
			f.cwds[p.PID] = cwd
		}
	}
}

// proc is a process of group pgid under parent ppid, holding rss GB.
func proc(pid, ppid, pgid int, name string, gb float64) execx.Process {
	return execx.Process{PID: pid, PPID: ppid, PGID: pgid, Name: name, RSS: int64(gb * (1 << 30))}
}

// dir is a folder of the scratch root (made when made is true).
func (f *fakeProcs) dir(t *testing.T, folder string, made bool, sub ...string) string {
	t.Helper()
	d := filepath.Join(append([]string{f.root, folder}, sub...)...)
	if made {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func (f *fakeProcs) readTable(ctx context.Context) ([]execx.Process, error) {
	f.mu.Lock()
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tables++
	if f.tableErr != nil {
		return nil, f.tableErr
	}
	return slices.Clone(f.table), nil
}

func (f *fakeProcs) readCwds(_ context.Context, pids []int) (map[int]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cwdAsked = append(f.cwdAsked, slices.Sorted(slices.Values(pids)))
	if f.cwdErr != nil {
		return nil, f.cwdErr
	}
	out := map[int]string{}
	for _, pid := range pids {
		if c, ok := f.cwds[pid]; ok {
			out[pid] = c
		}
	}
	return out, nil
}

func (f *fakeProcs) start(_ context.Context, pid int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.started[pid]; ok {
		return s, nil
	}
	for _, p := range f.table {
		if p.PID == pid {
			return p.Start, nil
		}
	}
	return "", errors.New("no such process")
}

func (f *fakeProcs) signal(pid int, sig syscall.Signal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := map[syscall.Signal]string{syscall.SIGTERM: "TERM", syscall.SIGKILL: "KILL"}[sig]
	f.signals = append(f.signals, fmt.Sprintf("%s %d", name, pid))
	f.table = slices.DeleteFunc(f.table, func(p execx.Process) bool {
		switch {
		case pid < 0 && sig == syscall.SIGTERM:
			return p.PGID == -pid && !f.ignoreTerm[p.PID]
		case pid > 0 && sig == syscall.SIGKILL:
			return p.PID == pid
		}
		return false
	})
	if sig == syscall.SIGTERM && f.afterTerm != nil {
		f.afterTerm(f)
	}
	return nil
}

func (f *fakeProcs) folder(path string) (string, bool) {
	rel, err := filepath.Rel(f.root, path)
	if err != nil || !filepath.IsAbs(path) || rel == "." || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return filepath.Join(f.root, strings.Split(rel, string(filepath.Separator))[0]), true
}

func (f *fakeProcs) shell(_ context.Context, pane string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pid, ok := f.shells[pane]; ok {
		return pid, nil
	}
	return 0, errors.New("no such pane")
}

// sent are the signals sent so far.
func (f *fakeProcs) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.signals)
}

// asked are the pid lists lsof was asked about so far.
func (f *fakeProcs) asked() [][]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.cwdAsked)
}

// strayHarness is a harness whose engine reads f, with PR #1 (the baseline)
// in the registry for the sessions that own scratch folders.
func strayHarness(t *testing.T, f *fakeProcs, mods ...func(*harness)) *harness {
	t.Helper()
	h := newHarness(t, append([]func(*harness){f.install}, mods...)...)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	h.e.memWG.Wait() // the tick's own sweep, of an empty table
	return h
}

// scratchSession records a session of PR #1 in state whose pane folder is
// folder, and a run of it in runState that ended at ended (zero: not yet).
func scratchSession(h *harness, role, state, folder, runState string, ended time.Time) store.Session {
	h.t.Helper()
	pane := "p-" + role
	s, err := h.st.CreateSession(h.ctx, store.Session{PRID: h.pr(1).ID, Role: role, State: state, HerdrPaneID: &pane,
		Env: map[string]string{scratch.EnvDir: folder}})
	if err != nil {
		h.t.Fatal(err)
	}
	r := store.Run{PRID: s.PRID, Round: 1, Role: role, SessionID: &s.ID, Kind: store.RunInitial, TargetSHA: "base1", State: runState}
	if !ended.IsZero() {
		r.EndedAt = &ended
	}
	if _, err := h.st.CreateRun(h.ctx, r); err != nil {
		h.t.Fatal(err)
	}
	return s
}

// strayEvents are the machine.stray_stopped events, oldest first: their
// data with their level, message and subject.
func strayEvents(h *harness) []map[string]any {
	h.t.Helper()
	rows, err := h.st.DB().QueryContext(h.ctx, "SELECT level, message, COALESCE(subject, ''), COALESCE(data_json, '{}') FROM events WHERE kind = ? ORDER BY id", EventStrayStopped)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var level, msg, subject, data string
		if err := rows.Scan(&level, &msg, &subject, &data); err != nil {
			h.t.Fatal(err)
		}
		d := map[string]any{}
		if err := json.Unmarshal([]byte(data), &d); err != nil {
			h.t.Fatal(err)
		}
		d["level"], d["message"], d["subject"] = level, msg, subject
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	return out
}

// The 2026-12-12 case: a group of test workers under launchd (ppid 1)
// whose working directory, in a scratch folder, was removed gets TERM as a
// group, and the member that is still there after the wait gets KILL; the
// event names the processes, their memory, the folder and the round that
// owned it. lsof is asked only about the processes under launchd, and a
// process under launchd outside the scratch roots is left alone.
func TestAStrayGroupInARemovedScratchFolderGetsTermThenKill(t *testing.T) {
	f := newFakeProcs(t)
	var mu sync.Mutex
	var polls time.Duration
	h := strayHarness(t, f, func(h *harness) {
		h.d.Sleep = func(ctx context.Context, d time.Duration) error {
			if d == strayPoll {
				mu.Lock()
				polls += d
				mu.Unlock()
			}
			return ctx.Err()
		}
	})
	folder := f.dir(t, "AAAA1111", true)
	scratchSession(h, "claude-review", store.SessionLive, folder, store.RunEnded, h.clock.Now().Add(-time.Minute))
	gone := f.dir(t, "AAAA1111", false, "own-head")
	f.add(gone, proc(812, 1, 812, "node", 0.5), proc(813, 1, 812, "vitest", 4.5), proc(814, 1, 812, "vitest", 4.5))
	f.add("/Users/alice/tmp-gone", proc(900, 1, 900, "vitest", 4))
	f.add(folder, proc(950, 77, 950, "node", 1)) // a child of a live process: not asked about
	f.ignoreTerm[812] = true

	h.e.sweepStrays(h.ctx)

	if got, want := f.sent(), []string{"TERM -812", "KILL 812"}; !slices.Equal(got, want) {
		t.Fatalf("signals = %q, want %q", got, want)
	}
	mu.Lock()
	waited := polls
	mu.Unlock()
	if waited != strayTermWait {
		t.Fatalf("the KILL came after %s of waiting, want %s", waited, strayTermWait)
	}
	if got := f.asked(); len(got) != 1 || !slices.Equal(got[0], []int{812, 813, 814, 900}) {
		t.Fatalf("lsof was asked about %v, want only the processes under launchd", got)
	}
	evs := strayEvents(h)
	if len(evs) != 1 {
		t.Fatalf("%d stray events, want 1: %v", len(evs), evs)
	}
	ev := evs[0]
	want := "stopped 3 stray processes under launchd (vitest ×2, node, 9.5 GB, process group 812) in " + gone +
		" (removed): TERM, then KILL to 1 after 10s; its scratch folder is talkable/talkable#1 claude-review's"
	if ev["level"] != "warn" || ev["message"] != want || ev["subject"] != "pr:talkable/talkable#1" {
		t.Fatalf("event = %v\nwant message %q", ev, want)
	}
	if ev["count"] != 3.0 || ev["rss_bytes"] != float64(int64(9.5*(1<<30))) || ev["cwd"] != gone || ev["cwd_gone"] != true ||
		ev["folder"] != folder || ev["role"] != "claude-review" || ev["killed"] != 1.0 {
		t.Fatalf("event data = %v", ev)
	}
	for _, k := range []string{"args", "command"} {
		if _, ok := ev[k]; ok {
			t.Fatalf("the event records a command line (%s): %v", k, ev)
		}
	}
}

// A process under launchd whose working directory still exists in the
// folder of a live round is no stray: not while a run of the folder's
// session is in flight, nor within 10 minutes of its round's end. Past
// them, it is.
func TestAProcessInALiveRoundsScratchFolderIsNotStopped(t *testing.T) {
	f := newFakeProcs(t)
	h := strayHarness(t, f)
	folder := f.dir(t, "BBBB2222", true, "own-head")
	s := scratchSession(h, "claude-review", store.SessionLive, filepath.Dir(folder), store.RunWorking, time.Time{})
	f.add(folder, proc(820, 1, 820, "vitest", 4.5))

	h.e.sweepStrays(h.ctx)
	if got := f.sent(); len(got) != 0 {
		t.Fatalf("signals with the round in flight = %q, want none", got)
	}

	if _, err := h.st.DB().ExecContext(h.ctx, "UPDATE runs SET state = ?, ended_at = ? WHERE session_id = ?", store.RunEnded,
		store.FormatTime(h.clock.Now()), s.ID); err != nil {
		t.Fatal(err)
	}
	h.advance(9 * time.Minute)
	h.e.sweepStrays(h.ctx)
	if got := f.sent(); len(got) != 0 {
		t.Fatalf("signals 9 minutes after the round ended = %q, want none", got)
	}

	h.advance(2 * time.Minute)
	h.e.sweepStrays(h.ctx)
	if got, want := f.sent(), []string{"TERM -820"}; !slices.Equal(got, want) {
		t.Fatalf("signals 11 minutes after the round ended = %q, want %q", got, want)
	}
	if evs := strayEvents(h); len(evs) != 1 || evs[0]["cwd_gone"] != false ||
		!strings.Contains(evs[0]["message"].(string), "(its round ended over 10m ago): TERM;") {
		t.Fatalf("events = %v", evs)
	}
}

// A process outside the scratch roots is never stopped, whatever its name
// and whether its directory is gone; a group with members in a scratch
// root and outside every root is left alone too, and said once.
func TestAProcessOutsideTheScratchRootsIsNeverStopped(t *testing.T) {
	f := newFakeProcs(t)
	h := strayHarness(t, f)
	f.add("/Users/alice/gone/own-head", proc(900, 1, 900, "vitest", 4.5))
	f.add(filepath.Join(filepath.Dir(f.root), "AAAA1111"), proc(901, 1, 901, "vitest", 4.5)) // beside the root, not in it
	f.add(f.dir(t, "CCCC3333", false), proc(830, 1, 830, "vitest", 4.5))
	f.add("/Users/alice/project", proc(831, 1, 830, "node", 0.2))

	h.e.sweepStrays(h.ctx)
	h.advance(time.Minute)
	h.e.sweepStrays(h.ctx)

	if got := f.sent(); len(got) != 0 {
		t.Fatalf("signals = %q, want none", got)
	}
	kept := h.events(EventStrayKept)
	if len(kept) != 1 || kept[0].Level != "info" || !strings.Contains(kept[0].Message,
		"process group 830 left alone: vitest under launchd in a scratch folder, but node (pid 831) runs outside the scratch roots, in /Users/alice/project") {
		t.Fatalf("kept events = %+v, want one for group 830", kept)
	}
}

// A group with a member that is no candidate keeps every member: one whose
// parent is not launchd, one whose directory lsof does not show, or one in
// the folder of a round still at work beside one in a removed folder; and a
// live pane's shell is never a stray, whatever its parent and folder.
func TestAGroupWithOneMemberThatIsNoCandidateIsNotStopped(t *testing.T) {
	f := newFakeProcs(t)
	h := strayHarness(t, f)
	live := f.dir(t, "DDDD4444", true)
	scratchSession(h, "claude-review", store.SessionLive, live, store.RunWorking, time.Time{})
	f.shells["p-claude-review"] = 846
	gone := f.dir(t, "EEEE5555", false)
	f.add(gone, proc(840, 1, 840, "vitest", 4.5), proc(841, 840, 840, "vitest", 4.5)) // 841's parent is 840
	f.add(gone, proc(842, 1, 842, "vitest", 4.5))
	f.add("", proc(843, 1, 842, "vitest", 4.5)) // lsof shows no directory
	f.add(gone, proc(844, 1, 844, "vitest", 4.5))
	f.add(live, proc(845, 1, 844, "vitest", 4.5))
	f.add(gone, proc(846, 1, 846, "zsh", 0.01))

	h.e.sweepStrays(h.ctx)

	if got := f.sent(); len(got) != 0 {
		t.Fatalf("signals = %q, want none", got)
	}
	if got := f.asked(); len(got) != 1 || !slices.Equal(got[0], []int{842, 843, 844, 845, 846}) {
		t.Fatalf("lsof was asked about %v, want the groups whose every member is under launchd", got)
	}
}

// A pid whose start is not the one the table read (it ended and its pid
// went to another process) gets no signal: none before the TERM, and no
// KILL when it changed during the wait.
func TestAPidWhoseStartChangedIsNotSignalled(t *testing.T) {
	f := newFakeProcs(t)
	h := strayHarness(t, f)
	gone := f.dir(t, "FFFF6666", false)
	f.add(gone, proc(850, 1, 850, "vitest", 4.5), proc(851, 1, 850, "vitest", 4.5))
	f.started[851] = "Sat Dec 12 09:00:00 2026"

	h.e.sweepStrays(h.ctx)
	if got := f.sent(); len(got) != 0 {
		t.Fatalf("signals with a member's start changed = %q, want none", got)
	}
	if evs := strayEvents(h); len(evs) != 0 {
		t.Fatalf("events = %v, want none", evs)
	}

	delete(f.started, 851)
	f.ignoreTerm[850], f.ignoreTerm[851] = true, true
	f.afterTerm = func(f *fakeProcs) { f.started[851] = "Sat Dec 12 09:00:00 2026" }
	h.e.sweepStrays(h.ctx)
	if got, want := f.sent(), []string{"TERM -850", "KILL 850"}; !slices.Equal(got, want) {
		t.Fatalf("signals = %q, want %q: no KILL to the pid whose start changed during the wait", got, want)
	}
}

// A working-directory lookup that times out (a slow volume) stops nothing
// and is warned about once while it keeps failing; a table that cannot be
// read stops nothing either.
func TestACwdLookupThatTimesOutStopsNothingAndWarnsOnce(t *testing.T) {
	var logs syncBuffer
	f := newFakeProcs(t)
	h := strayHarness(t, f, func(h *harness) { h.d.Logger = newTeeLogger(t, &logs) })
	f.add(f.dir(t, "GGGG7777", false), proc(860, 1, 860, "vitest", 4.5))
	f.cwdErr = fmt.Errorf("lsof: %w", context.DeadlineExceeded)

	h.e.sweepStrays(h.ctx)
	h.advance(time.Minute)
	h.e.sweepStrays(h.ctx)

	if got := f.sent(); len(got) != 0 {
		t.Fatalf("signals = %q, want none", got)
	}
	if n := logLines(&logs, "WARN", "stray sweep: cannot read the working directories"); n != 1 {
		t.Fatalf("%d warnings, want 1:\n%s", n, logs.String())
	}

	f.tableErr = errors.New("ps: timed out")
	h.e.sweepStrays(h.ctx)
	if got := f.sent(); len(got) != 0 {
		t.Fatalf("signals without a table = %q, want none", got)
	}
}

// The health check starts a sweep at most once a minute, on a goroutine of
// its own that it never waits for, one at a time; a round's end asks for
// the next at once; with [daemon] stray_sweep off none runs.
func TestTheSweepRunsOffTheTickAtMostOnceAMinute(t *testing.T) {
	f := newFakeProcs(t)
	h := strayHarness(t, f)
	f.mu.Lock()
	base := f.tables
	f.mu.Unlock()
	reads := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.tables - base
	}

	h.advance(time.Minute)
	release := make(chan struct{})
	f.mu.Lock()
	f.hold = release
	f.mu.Unlock()
	returned := make(chan struct{})
	go func() {
		h.e.checkStrays(h.ctx)
		h.e.checkStrays(h.ctx) // one in flight: no second
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(30 * time.Second):
		close(release)
		t.Fatal("the health check waited for the sweep")
	}
	close(release)
	h.e.memWG.Wait()
	if n := reads(); n != 1 {
		t.Fatalf("%d table reads, want the one sweep", n)
	}
	f.mu.Lock()
	f.hold = nil
	f.mu.Unlock()

	h.advance(30 * time.Second)
	h.e.checkStrays(h.ctx)
	h.e.memWG.Wait()
	if n := reads(); n != 1 {
		t.Fatalf("%d table reads within the minute, want 1", n)
	}
	h.e.tidyScratch(h.ctx, h.pr(1)) // a round's end
	h.e.checkStrays(h.ctx)
	h.e.memWG.Wait()
	if n := reads(); n != 2 {
		t.Fatalf("%d table reads after a round's end, want 2", n)
	}

	h.e.cfg.Daemon.StraySweep = false
	h.advance(time.Hour)
	h.e.checkStrays(h.ctx)
	h.e.memWG.Wait()
	if n := reads(); n != 2 {
		t.Fatalf("%d table reads with the sweep off, want 2", n)
	}
}
