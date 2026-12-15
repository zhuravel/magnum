package engine

// The sweep of stray test processes (DECISIONS "The daemon stops the test
// processes agents leave behind"): on 2026-12-12 an agent's pane killed its
// own test driver by name in the second its test runner started, and nine
// test workers lost their parent (ppid 1, one process group) in a scratch
// copy the pane then removed. They held about 4.5 GB each, and the machine
// swapped for 86 minutes until they were stopped by hand; the round's scratch
// folder and the pane were still there. The health check starts a sweep at
// most once a minute, as the memory sample, on a goroutine of its own (the
// tick never waits for ps, lsof or the signals' wait), and a round's end asks
// for one at the next check: a process group whose every member runs under a
// reaper of orphans (launchd; on Linux pid 1 or the user's systemd manager)
// in a scratch folder that is gone, or whose round ended strayEnded ago,
// gets TERM, then KILL after strayTermWait, each signal only while
// ProcessStart still reads the start each member had.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/dockerx"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// EventStrayStopped is one process group the sweep stopped (warn): its
// processes' names and count, their resident memory, their working
// directory and whether it was gone, the signals sent, and the round or
// pane that owned the scratch folder when magnum knows it (the event's
// subject is then its PR). EventStrayKept is a group the sweep left alone
// although a member of it is a stray, because another member runs outside
// the scratch roots (info, once per group while the daemon runs).
const (
	EventStrayStopped = "machine.stray_stopped"
	EventStrayKept    = "machine.stray_kept"
)

const (
	// strayEvery bounds how often a sweep starts; strayCwdTimeout bounds
	// lsof's read of the working directories on macOS (a slow volume can
	// block it; Linux reads /proc's links, which touch no volume).
	strayEvery      = time.Minute
	strayCwdTimeout = 5 * time.Second
	// strayTermWait is how long a group gets after its TERM before its
	// members that remain get KILL, looked at every strayPoll (StopShell's
	// wait and pace).
	strayTermWait = 10 * time.Second
	strayPoll     = 500 * time.Millisecond
	// strayEnded is how long ago a round must have ended for a process in
	// its scratch folder whose directory still exists to be a stray.
	strayEnded = 10 * time.Minute
	// strayNames bounds the names an event lists.
	strayNames = 6
)

// MachineProcs are the machine's processes as the stray sweep and the memory
// hold's notice read and stop them; FromApp sets them for the daemon's own
// engine (an untagged App with a scratch space). The sweep runs only with
// Table, Cwds, Start, Signal and Folder; the notice names no process group
// without Table, and the hold no top process without Top nor Docker stack
// without Stacks and Folder (memory_hold_why.go).
type MachineProcs struct {
	// Table reads the process table with each process's resident memory and
	// its start in ProcessStart's words (execx.ProcessTableRSS).
	Table func(ctx context.Context) ([]execx.Process, error)
	// Cwds reads the working directories of pids: lsof within
	// strayCwdTimeout on macOS (execx.ProcessCwds), /proc's links on Linux
	// (execx.ProcCwds).
	Cwds func(ctx context.Context, pids []int) (map[int]string, error)
	// Reapers are the pids an orphan of this user is reparented to
	// (execx.OrphanReapers: launchd, or on Linux pid 1 and the user's systemd
	// manager); nil reads execx.OrphanReapers.
	Reapers func() []int
	// Start reads when pid started (execx.ProcessStart).
	Start func(ctx context.Context, pid int) (string, error)
	// Signal sends sig to pid, or to the process group -pid
	// (syscall.Kill).
	Signal func(pid int, sig syscall.Signal) error
	// Folder is the scratch folder a path is in, of a root the scratch
	// package makes on any volume (scratch.Space.FolderOf).
	Folder func(path string) (string, bool)
	// Shell is the pid of the shell of a pane (its process info's
	// ShellPID), which names the pane a process runs under; nil = no pane is
	// named that way.
	Shell func(ctx context.Context, pane string) (int, error)
	// Top reads the processes that hold the most memory, the largest first
	// (execx.TopMemory: their footprint as top shows it on macOS, their
	// resident memory elsewhere).
	Top func(ctx context.Context) ([]execx.Footprint, error)
	// Stacks lists the machine's Docker Compose stacks (App.Stacks; nil
	// without Docker).
	Stacks func(ctx context.Context) ([]dockerx.Stack, error)
}

// systemProcs are the real ps, lsof (macOS) or /proc (Linux), top and
// kill(2) over run, the scratch roots of space, the pane shells h reads
// (nil: none) and the Docker stacks (nil: none), for the system magnum acts
// for (execx.HostOS).
func systemProcs(run execx.Runner, space *scratch.Space, h agents.Herdr, stacks agents.Stacks) MachineProcs {
	return systemProcsOn(execx.HostOS(), os.DirFS("/"), os.Getuid(), run, space, h, stacks)
}

// systemProcsOn is systemProcs on goos with root for the machine's file
// system and uid for the user whose systemd manager reaps orphans: off macOS
// the working directories are its /proc's cwd links (no lsof) and the
// reapers are read from its /proc.
func systemProcsOn(goos string, root fs.FS, uid int, run execx.Runner, space *scratch.Space, h agents.Herdr, stacks agents.Stacks) MachineProcs {
	proc, _ := fs.Sub(root, "proc") // a valid name: never an error
	p := MachineProcs{
		Table: func(ctx context.Context) ([]execx.Process, error) { return execx.ProcessTableRSS(ctx, run) },
		Cwds: func(ctx context.Context, pids []int) (map[int]string, error) {
			return execx.ProcessCwds(ctx, run, pids, strayCwdTimeout)
		},
		Reapers: func() []int { return execx.OrphanReapersOn(goos, proc, uid) },
		Start:   func(ctx context.Context, pid int) (string, error) { return execx.ProcessStart(ctx, run, pid) },
		Signal:  syscall.Kill,
		Folder:  space.FolderOf,
		Top: func(ctx context.Context) ([]execx.Footprint, error) {
			return execx.TopMemory(ctx, run, goos, memoryHoldTop)
		},
	}
	if stacks != nil {
		p.Stacks = stacks.Stacks
	}
	if goos != "darwin" {
		p.Cwds = func(_ context.Context, pids []int) (map[int]string, error) { return execx.ProcCwds(root, pids) }
	}
	if h != nil {
		p.Shell = func(ctx context.Context, pane string) (int, error) {
			pi, err := h.PaneProcessInfo(ctx, pane)
			return pi.ShellPID, err
		}
	}
	return p
}

// strayWatch is the sweep's state (memoryWatch.strays). at is the tick's
// alone; running says a sweep is in flight (at most one) and again that a
// round's end asked for one; the rest is the sweep's own, which one sweep at
// a time reads and writes.
type strayWatch struct {
	at      time.Time
	running atomic.Bool
	again   atomic.Bool
	// tableWarned and cwdWarned say the failure to read the table or the
	// working directories was warned about: the next is a debug line until
	// a read works again.
	tableWarned, cwdWarned bool
	// kept are the groups EventStrayKept recorded (by pgid and start).
	kept map[string]bool
}

// sweepStraysSoon asks for a sweep at the next health check, whenever the
// last began: a round's end, which empties its panes' scratch folders.
func (e *Engine) sweepStraysSoon() { e.mem.strays.again.Store(true) }

// checkStrays starts the sweep (sweepStrays) on a goroutine of its own
// (memWG, which the stop waits for) when the last began strayEvery ago or a
// round's end asked for one, and none runs. Nothing runs in a dry run, with
// [daemon] stray_sweep off or without the reads and the signal.
func (e *Engine) checkStrays(ctx context.Context) {
	p := e.d.MachineProcs
	if e.d.DryRun || !e.cfg.Daemon.StraySweep || p.Table == nil || p.Cwds == nil || p.Start == nil || p.Signal == nil ||
		p.Folder == nil || ctx.Err() != nil {
		return
	}
	w := &e.mem.strays
	now := e.now()
	if !w.at.IsZero() && now.Sub(w.at) < strayEvery && !w.again.Load() {
		return
	}
	if !w.running.CompareAndSwap(false, true) {
		return
	}
	w.again.Store(false)
	w.at = now
	e.memWG.Go(func() {
		defer w.running.Store(false)
		e.safely(ctx, "stray sweep", "", func() { e.sweepStrays(ctx) }, nil)
	})
}

// strayGroup is a process group whose every member runs under a reaper of
// orphans; under names that reaper as the events say it (strayReaper).
type strayGroup struct {
	pgid    int
	members []execx.Process
	under   string
}

// key names the group for EventStrayKept's once: its pgid and its first
// member's start.
func (g strayGroup) key() string { return fmt.Sprintf("%d %s", g.pgid, g.members[0].Start) }

// orphanGroups are the process groups of table whose every member (a
// process that runs: no zombie) has a reaper of orphans for its parent
// (reapers: launchd, ppid 1, on macOS; on Linux pid 1 or the user's systemd
// manager) and a start, by pgid, each with the reaper it runs under as goos
// names it; never pid or group 1, a reaper, nor this process or its group.
func orphanGroups(table []execx.Process, reapers []int, goos string) []strayGroup {
	self, selfGroup := os.Getpid(), syscall.Getpgrp()
	byGroup := map[int][]execx.Process{}
	for _, p := range table {
		if !p.Zombie && p.PGID > 1 {
			byGroup[p.PGID] = append(byGroup[p.PGID], p)
		}
	}
	var out []strayGroup
	for _, pgid := range slices.Sorted(maps.Keys(byGroup)) {
		ms := byGroup[pgid]
		if pgid == selfGroup || slices.ContainsFunc(ms, func(p execx.Process) bool {
			return !slices.Contains(reapers, p.PPID) || p.PID <= 1 || p.PID == self || p.Start == "" || slices.Contains(reapers, p.PID)
		}) {
			continue
		}
		out = append(out, strayGroup{pgid: pgid, members: ms, under: strayReaper(goos, table, ms[0].PPID)})
	}
	return out
}

// strayReaper names the reaper of orphans ppid as the sweep's events say it:
// launchd on macOS; elsewhere "systemd --user" for the user's manager (the
// one reaper but pid 1, execx.OrphanReapersOn), else pid 1's name in table
// ("systemd"), "init" when the table does not show it.
func strayReaper(goos string, table []execx.Process, ppid int) string {
	switch {
	case goos == "darwin":
		return "launchd"
	case ppid != 1:
		return "systemd --user"
	}
	if i := slices.IndexFunc(table, func(p execx.Process) bool { return p.PID == 1 }); i >= 0 && table[i].Name != "" {
		return strayName(table[i].Name)
	}
	return "init"
}

// strayReapers names the reapers of orphans of goos as a warning says them:
// "launchd" on macOS, "pid 1 or the user's systemd manager" elsewhere.
func strayReapers(goos string) string {
	if goos == "darwin" {
		return "launchd"
	}
	return "pid 1 or the user's systemd manager"
}

// sweepStrays is one sweep: the process table, then the working directories
// of the members of the groups whose every member runs under a reaper of
// orphans (no other pid is asked about), then each such group's verdict
// (vetStrays) and the stop of a stray one (stopStrays). A table or a lookup
// that fails stops nothing and is warned about once until a read works
// again.
func (e *Engine) sweepStrays(ctx context.Context) {
	p, w, goos := e.d.MachineProcs, &e.mem.strays, execx.HostOS()
	table, err := p.Table(ctx)
	if err != nil {
		e.strayWarn(ctx, &w.tableWarned, "stray sweep: cannot read the process table; nothing was stopped", err)
		return
	}
	w.tableWarned = false
	reapers := execx.OrphanReapers
	if p.Reapers != nil {
		reapers = p.Reapers
	}
	groups := orphanGroups(table, reapers(), goos)
	if len(groups) == 0 {
		return
	}
	var pids []int
	for _, g := range groups {
		for _, m := range g.members {
			pids = append(pids, m.PID)
		}
	}
	cwds, err := p.Cwds(ctx, pids)
	if err != nil {
		e.strayWarn(ctx, &w.cwdWarned, "stray sweep: cannot read the working directories of the processes under "+strayReapers(goos)+"; nothing was stopped", err)
		return
	}
	w.cwdWarned = false
	owners := strayOwners{e: e, ctx: ctx, now: e.now()}
	for _, g := range groups {
		if ctx.Err() != nil {
			return
		}
		if v, ok := e.vetStrays(ctx, g, cwds, &owners); ok {
			e.stopStrays(ctx, g, v)
		}
	}
}

// strayWarn warns about a failed read once until a read works again (warned
// says it was), and logs a later one at debug; a sweep the stop cut says
// nothing.
func (e *Engine) strayWarn(ctx context.Context, warned *bool, msg string, err error) {
	switch {
	case ctx.Err() != nil:
	case *warned:
		e.log.Debug(msg, "err", err)
	default:
		*warned = true
		e.log.Warn(msg, "err", err)
	}
}

// strayVerdict is what the sweep knows of a stray group: the working
// directory of its first member, whether that is gone, its scratch folder,
// that folder's owner and the reaper the group runs under
// (strayGroup.under).
type strayVerdict struct {
	cwd, folder, under string
	gone               bool
	owner              strayOwner
}

// vetStrays decides whether g is a stray group: every member's working
// directory is under a scratch root (MachineProcs.Folder) and either no longer
// exists or is under the folder of a round that ended strayEnded ago. A
// member whose directory is unknown keeps the group. A group with a member
// in a scratch root and another outside every root is recorded once
// (EventStrayKept) and kept.
func (e *Engine) vetStrays(ctx context.Context, g strayGroup, cwds map[int]string, owners *strayOwners) (strayVerdict, bool) {
	p := e.d.MachineProcs
	v := strayVerdict{under: g.under}
	var inRoot, outside []execx.Process
	stray := true
	for _, m := range g.members {
		cwd := cwds[m.PID]
		if cwd == "" {
			return v, false
		}
		folder, ok := p.Folder(cwd)
		if !ok {
			outside = append(outside, m)
			continue
		}
		if owners.paneShell(m.PID) {
			return v, false // a live pane's shell is never a stray, whatever its parent
		}
		inRoot = append(inRoot, m)
		gone := dirGone(cwd)
		if v.cwd == "" {
			v.cwd, v.folder, v.gone = cwd, folder, gone
		}
		if !gone && !owners.of(folder).endedBefore(owners.now.Add(-strayEnded)) {
			stray = false
		}
	}
	if len(outside) > 0 {
		if len(inRoot) > 0 {
			e.keptStrays(ctx, g, inRoot, outside, cwds)
		}
		return v, false
	}
	if !stray {
		return v, false
	}
	v.owner = owners.of(v.folder)
	return v, true
}

// dirGone reports whether dir no longer exists (another failure to read it
// says nothing: it is kept).
func dirGone(dir string) bool {
	_, err := os.Lstat(dir)
	return errors.Is(err, fs.ErrNotExist)
}

// keptStrays records, once per group while the daemon runs, that a group
// with members in a scratch root also holds processes outside every root,
// so the sweep stops none of it.
func (e *Engine) keptStrays(ctx context.Context, g strayGroup, inRoot, outside []execx.Process, cwds map[int]string) {
	w := &e.mem.strays
	if w.kept[g.key()] {
		return
	}
	if w.kept == nil {
		w.kept = map[string]bool{}
	}
	w.kept[g.key()] = true
	o := outside[0]
	e.event(context.WithoutCancel(ctx), "info", "", EventStrayKept,
		fmt.Sprintf("process group %d left alone: %s under %s in a scratch folder, but %s (pid %d) runs outside the scratch roots, in %s",
			g.pgid, strayNamesText(inRoot), g.under, strayName(o.Name), o.PID, strayPath(cwds[o.PID])),
		map[string]any{"pgid": g.pgid, "in_scratch": len(inRoot), "outside": len(outside), "outside_pid": o.PID,
			"outside_name": strayName(o.Name), "outside_cwd": strayPath(cwds[o.PID])})
}

// stopStrays stops stray group g: it reads the group again and goes on only
// while its members are the ones vetted (a process that joined since was
// not), sends the group TERM once ProcessStart still reads every member's
// start, waits up to strayTermWait for them to end, then sends KILL to each
// that remains, again only while its start is the same, and records the
// stop (EventStrayStopped). Nothing it cannot prove is sent.
func (e *Engine) stopStrays(ctx context.Context, g strayGroup, v strayVerdict) {
	p := e.d.MachineProcs
	table, err := p.Table(ctx)
	if err != nil {
		e.log.Info("stray sweep: the group was not read again; nothing was sent", "pgid", g.pgid, "err", err)
		return
	}
	now := alive(table, g.pgid)
	if len(now) == 0 {
		return
	}
	if joined := slices.IndexFunc(now, func(m execx.Process) bool { return !slices.ContainsFunc(g.members, m.Same) }); joined >= 0 {
		e.log.Info("stray sweep: a process joined the group since it was vetted; nothing was sent", "pgid", g.pgid, "pid", now[joined].PID)
		return
	}
	if !e.sameStarts(ctx, now) {
		e.log.Info("stray sweep: a member's start changed before the TERM; nothing was sent", "pgid", g.pgid)
		return
	}
	var fails []string
	if err := p.Signal(-g.pgid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		fails = append(fails, fmt.Sprintf("TERM to group %d: %v", g.pgid, err))
	}
	left := slices.Clone(now) // DeleteFunc below keeps now whole
	for i := 0; i < int(strayTermWait/strayPoll) && len(left) > 0; i++ {
		if e.d.Sleep(ctx, strayPoll) != nil {
			break
		}
		if t, err := p.Table(ctx); err == nil {
			left = slices.DeleteFunc(left, func(m execx.Process) bool { _, ok := execx.Find(t, m); return !ok })
		}
	}
	killed := 0
	for _, m := range left {
		if !e.sameStarts(ctx, []execx.Process{m}) {
			continue
		}
		if err := p.Signal(m.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			fails = append(fails, fmt.Sprintf("KILL to %s (pid %d): %v", strayName(m.Name), m.PID, err))
			continue
		}
		killed++
	}
	e.strayStopped(context.WithoutCancel(ctx), g.pgid, now, v, killed, fails)
}

// alive are the members of process group pgid in table that run (no
// zombie).
func alive(table []execx.Process, pgid int) []execx.Process {
	var out []execx.Process
	for _, p := range table {
		if p.PGID == pgid && !p.Zombie {
			out = append(out, p)
		}
	}
	return out
}

// sameStarts reports whether ProcessStart reads, right now, the start each
// of procs had: a pid that ended or went to another process is not.
func (e *Engine) sameStarts(ctx context.Context, procs []execx.Process) bool {
	for _, m := range procs {
		start, err := e.d.MachineProcs.Start(ctx, m.PID)
		if err != nil || start != m.Start {
			return false
		}
	}
	return true
}

// strayStopped records the stop of a group (EventStrayStopped): its
// members' names and count, their resident memory, the working directory
// and whether it was gone, the folder's owner (the event's subject is its
// PR) and the signals. Names and paths pass through the secret scrub; no
// command line is read.
func (e *Engine) strayStopped(ctx context.Context, pgid int, members []execx.Process, v strayVerdict, killed int, fails []string) {
	var rss int64
	for _, m := range members {
		rss += m.RSS
	}
	where := strayPath(v.cwd)
	if v.gone {
		where += " (removed)"
	} else {
		where += " (its round ended over " + humanDuration(strayEnded) + " ago)"
	}
	signals := "TERM"
	if killed > 0 {
		signals += fmt.Sprintf(", then KILL to %d after %s", killed, humanDuration(strayTermWait))
	}
	msg := fmt.Sprintf("stopped %s under %s (%s, %s, process group %d) in %s: %s", textx.Count(len(members), "stray process", "stray processes"),
		v.under, strayNamesText(members), memSizeText(rss), pgid, where, signals)
	if w := v.owner.words(); w != "" {
		msg += "; its scratch folder is " + w + "'s"
	}
	if len(fails) > 0 {
		msg += "; " + strings.Join(fails, "; ")
	}
	data := map[string]any{"pgid": pgid, "count": len(members), "names": strayNameList(members, strayNames), "rss_bytes": rss,
		"cwd": strayPath(v.cwd), "cwd_gone": v.gone, "folder": v.folder, "killed": killed}
	if v.owner.role != "" {
		data["role"] = v.owner.role
	}
	if len(fails) > 0 {
		data["failures"] = fails
	}
	e.event(ctx, "warn", v.owner.subject, EventStrayStopped, msg, data)
}

// strayName is a process's name as an event says it: through the secret
// scrub, cut to 40 characters.
func strayName(name string) string { return textx.Clip(scrub.Secrets(name), 40) }

// strayPath is a working directory as an event says it: through the secret
// scrub, cut to 200 characters.
func strayPath(path string) string { return textx.Clip(scrub.Secrets(path), 200) }

// strayNameList are the distinct names of procs, the most common first
// (then by name), each with its count when more than one runs: "node ×8",
// "esbuild"; at most n, then "and N more".
func strayNameList(procs []execx.Process, n int) []string {
	count := map[string]int{}
	for _, p := range procs {
		count[strayName(p.Name)]++
	}
	names := slices.SortedFunc(maps.Keys(count), func(a, b string) int { return cmp.Or(cmp.Compare(count[b], count[a]), cmp.Compare(a, b)) })
	var out []string
	for i, name := range names {
		if i == n {
			out = append(out, fmt.Sprintf("and %d more", len(names)-n))
			break
		}
		if count[name] > 1 {
			name += fmt.Sprintf(" ×%d", count[name])
		}
		out = append(out, name)
	}
	return out
}

// strayNamesText is strayNameList of at most strayNames joined: "node ×8,
// esbuild".
func strayNamesText(procs []execx.Process) string {
	return strings.Join(strayNameList(procs, strayNames), ", ")
}

// memSizeText is a resident size as the factory's memory hold says it:
// "2.5 GB" from 1 GiB, else "512 MB".
func memSizeText(b int64) string {
	if b >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	}
	return fmt.Sprintf("%d MB", b>>20)
}

// strayOwner is what the registry says of a scratch folder, from the
// sessions that name it (scratch.EnvDir in their pane env), newest first:
// the PR subject and role of the newest (known: one names it), whether one
// is starting or has a run in flight (live), and when the newest session
// with an ended run ended its last (ended).
type strayOwner struct {
	subject, role string
	known, live   bool
	ended         time.Time
}

// endedBefore reports whether the folder's round ended before t: no session
// that names it is starting or has a run in flight, and its last run ended
// before t. A folder no session names is no ended round.
func (o strayOwner) endedBefore(t time.Time) bool {
	return o.known && !o.live && !o.ended.IsZero() && o.ended.Before(t)
}

// words name the owner as a notice says it: "example/shop#7 claude-review",
// "" when unknown.
func (o strayOwner) words() string {
	return strings.TrimSpace(strings.TrimPrefix(o.subject, "pr:") + " " + o.role)
}

// strayOwners reads the folders' owners for one sweep or notice: the
// sessions and the runs in flight once (a failed read leaves every folder
// unknown), each folder's owner once, and the live panes' shells once.
type strayOwners struct {
	e      *Engine
	ctx    context.Context
	now    time.Time
	read   bool
	byDir  map[string][]store.Session
	active map[int64]bool
	cache  map[string]strayOwner
	shells map[int]store.Session // nil until read
}

// panes are the live sessions by their pane shell's pid
// (MachineProcs.Shell), read once; a session whose shell cannot be read is
// left out, and none without Shell.
func (o *strayOwners) panes() map[int]store.Session {
	if o.shells != nil {
		return o.shells
	}
	o.shells = map[int]store.Session{}
	shellOf := o.e.d.MachineProcs.Shell
	if shellOf == nil {
		return o.shells
	}
	live, err := o.e.st.LiveSessions(o.ctx)
	if err != nil {
		o.e.log.Info("stray sweep: the live sessions were not read; no pane shell is known", "err", err)
		return o.shells
	}
	for _, s := range live {
		if deref(s.HerdrPaneID) == "" {
			continue
		}
		if pid, err := shellOf(o.ctx, *s.HerdrPaneID); err == nil && pid > 1 {
			o.shells[pid] = s
		}
	}
	return o.shells
}

// paneShell reports whether pid is a live session's pane shell.
func (o *strayOwners) paneShell(pid int) bool {
	_, ok := o.panes()[pid]
	return ok
}

// load reads the sessions and the runs in flight once.
func (o *strayOwners) load() {
	if o.read {
		return
	}
	o.read, o.byDir, o.active, o.cache = true, map[string][]store.Session{}, map[int64]bool{}, map[string]strayOwner{}
	sessions, err := o.e.st.SessionsInStates(o.ctx, store.SessionStarting, store.SessionLive, store.SessionLost, store.SessionParked, store.SessionClosed)
	if err != nil {
		o.e.log.Info("stray sweep: the sessions were not read; no scratch folder has a known round", "err", err)
		return
	}
	runs, err := o.e.st.ActiveRuns(o.ctx)
	if err != nil {
		o.e.log.Info("stray sweep: the runs in flight were not read; no scratch folder has a known round", "err", err)
		return
	}
	for _, r := range runs {
		if r.State != store.RunEnded && r.SessionID != nil {
			o.active[*r.SessionID] = true
		}
	}
	for _, s := range sessions {
		if d := s.Env[scratch.EnvDir]; d != "" {
			d = filepath.Clean(d)
			o.byDir[d] = append(o.byDir[d], s)
		}
	}
}

// of is the owner of folder.
func (o *strayOwners) of(folder string) strayOwner {
	o.load()
	if own, ok := o.cache[folder]; ok {
		return own
	}
	var own strayOwner
	for _, s := range slices.Backward(o.byDir[folder]) { // newest first
		if !own.known {
			own.known, own.role, own.subject = true, s.Role, o.subject(s.PRID)
		}
		if s.State == store.SessionStarting || o.active[s.ID] {
			own.live = true
		}
		if own.ended.IsZero() {
			if r, err := o.e.st.LastEndedRun(o.ctx, s.PRID, s.ID); err == nil && r.EndedAt != nil {
				own.ended = *r.EndedAt
			}
		}
	}
	o.cache[folder] = own
	return own
}

// subject is the PR subject of prID, "" when the registry cannot say.
func (o *strayOwners) subject(prID int64) string {
	pr, err := o.e.st.PRByID(o.ctx, prID)
	if err != nil {
		return ""
	}
	repo, err := o.e.st.RepoByID(o.ctx, pr.RepoID)
	if err != nil {
		return ""
	}
	return prSubject(repo, pr.Number)
}
