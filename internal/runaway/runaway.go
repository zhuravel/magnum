// Package runaway is the guard that stops a runaway process group magnum's
// agents started (DECISIONS "A guard of its own stops a runaway process
// group the agents started"). On 2026-12-24 a reviewer's test runner forked
// itself into 2,039 processes of one group whose leader had exited. The
// machine thrashed (27 GB of swap, a load of 485): ps, lsof and the pane
// server did not answer in time and the daemon's loop stalled. So the guard
// runs on a goroutine of its own, takes no lock, and counts, proves and
// signals with system calls alone: no command, no registry, no pane server.
//
// A group is magnum's only when two facts hold for every live member
// (prove). It carries MAGNUM_SCRATCH with one same value that has the shape
// of a scratch folder, or is a program whose environment macOS hides and
// that parentage ties to such a member (for at most 10% of the members, or
// 3). And it works in that folder or in the checkout the folder was
// made for. One member of which that is not known, and the guard signals
// nothing and warns once. A proven group that is over a limit in two samples
// in a row is frozen (SIGSTOP), proven again, and only then killed (stop).
// signaler refuses what must never be signalled, whatever its caller
// decided.
//
// It imports the standard library, golang.org/x/sys/unix and the leaves
// internal/scratch and internal/fsx.
package runaway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

const (
	// Every is the guard's pace: one read of the process table per sample.
	Every = 5 * time.Second
	// memoryEvery bounds how often the resident memory is read (ps, a
	// command: only the memory rule needs it), memoryTimeout each read.
	memoryEvery   = 15 * time.Second
	memoryTimeout = 5 * time.Second
	// samples is how many samples in a row must match before a stop.
	samples = 2
	// maxNames bounds the command names a record lists, maxName the length
	// of each.
	maxNames = 6
	maxName  = 32
	// maxFreezes is how often a group that a second proof refused is frozen
	// in all (backoff says when).
	maxFreezes = 3
	// slowRetry is how long after a proof that ran out of time the next may
	// come. Such a proof refused nothing: it is tried without an end.
	slowRetry = time.Minute
)

// Proc is one process as the kernel's table shows it.
type Proc struct {
	PID, PPID, PGID, UID int
	// Start is when it started, in the system's own unit (microseconds on
	// macOS, clock ticks since the boot on Linux): with PID it names one
	// process, never a later one that got the same pid.
	Start int64
	// Zombie is a process that ended and waits for its parent; Stopped one
	// that a signal froze.
	Zombie, Stopped bool
	// Name is the command's name, never its arguments.
	Name string
}

// backoff is how long after the nth freeze that a failed proof ended the
// next may come: a STOP can cost a pane's foreground job its terminal, which
// no CONT gives back.
var backoff = [maxFreezes - 1]time.Duration{time.Minute, 5 * time.Minute}

// Reader reads the kernel's process table and one process's marker, each
// with system calls or /proc alone: it never starts a process.
type Reader interface {
	// Table lists this user's processes.
	Table() ([]Proc, error)
	// Group lists the members of process group pgid, of every user.
	Group(pgid int) ([]Proc, error)
	// Env reads pid's marker; ErrHidden when the kernel shows no
	// environment for it.
	Env(pid int) (Env, error)
	// Cwd is pid's working directory, its real path. It may not return
	// while the directory's volume hangs.
	Cwd(pid int) (string, error)
}

// Options are what New builds a Guard from.
type Options struct {
	// Procs is the count rule's limit ([daemon] runaway_procs; 0 = off) and
	// MemoryPercent the memory rule's, in percent of the physical memory
	// ([daemon] runaway_memory_percent; 0 = off).
	Procs, MemoryPercent int
	// Roles are the names of every role a pane may run, of both daemons: a
	// checkout and one of them give a scratch folder's id.
	Roles []string
	// RSS reads each process's resident memory in bytes, by pid. It may run
	// a command: the count rule never waits for it. nil turns the memory
	// rule off.
	RSS func(ctx context.Context) (map[int]int64, error)
	// File is where the records go (paths.Layout.Runaways).
	File string
	Log  *slog.Logger
}

// Guard looks at the process table every Every (Run) and stops a runaway
// group of magnum's. One goroutine runs it.
type Guard struct {
	procs, percent int
	roles          []string
	log            *slog.Logger
	file           string
	uid            int
	read           Reader
	sig            signaler
	rss            func(ctx context.Context) (map[int]int64, error)
	// pressure reports whether the kernel says that memory is short (warn or
	// critical); physical is the machine's memory in bytes. nil and 0 where
	// the system's reader has none: the memory rule is off.
	pressure func() (bool, error)
	physical int64

	// counted and heavy are the groups the last sample of each rule matched,
	// by pgid.
	counted, heavy map[int]*run
	// warned are the warnings said, by group and reason, and freezes the
	// tries that ended without a kill, by group; both until the group is
	// gone from the table.
	warned  map[warning]bool
	freezes map[int]*freezes
	// helper is closed when the reads of a proof that ran out of time
	// returned; nil when none did (stuck).
	helper chan struct{}
	// later are the log lines and records of a sample, written after its
	// last stop: a disk that hangs holds up no stop.
	later []func()
	// tableBad says that the failure to read the table was logged.
	tableBad bool
	mem      memoryRead
}

// memoryRead is the memory rule's read in flight, on a goroutine of its own.
type memoryRead struct {
	at       time.Time
	inflight bool
	done     chan map[int]int64 // nil: the read failed
	wg       sync.WaitGroup
}

// run is a group over a limit: in how many samples in a row, and the members
// the last one saw.
type run struct {
	n       int
	members map[ident]bool
}

// freezes are the tries to stop a group that ended without a kill: all its
// freezes, those of them that count toward maxFreezes, and when the next try
// may come.
type freezes struct {
	n, failed int
	next      time.Time
}

type warning struct {
	pgid int
	kind string
}

// New is the guard of this machine; its Run says and does nothing more where
// the system has no reader (neither macOS nor Linux).
func New(o Options) *Guard {
	g := &Guard{procs: o.Procs, percent: o.MemoryPercent, roles: o.Roles, log: o.Log, file: o.File, uid: os.Getuid(), rss: o.RSS}
	if g.log == nil {
		g.log = slog.New(slog.DiscardHandler)
	}
	sys := thisSystem()
	g.read, g.pressure, g.physical = sys.read, sys.pressure, sys.physical
	g.sig = signaler{kill: syscall.Kill, pgidOf: syscall.Getpgid, self: os.Getpid(), parent: os.Getppid, uid: g.uid}
	if g.read != nil {
		g.sig.members = g.read.Group
	}
	return g
}

// Run looks at once and then every Every until ctx ends. A group that is
// frozen then is thawed, or its kill finished, before Run returns (a few
// seconds).
func (g *Guard) Run(ctx context.Context) {
	switch {
	case g.procs <= 0 && g.percent <= 0:
		g.log.Info("runaway guard: off (runaway_procs and runaway_memory_percent are 0)")
		return
	case g.read == nil:
		g.log.Warn("runaway guard: off, this system has no reader of the process table")
		return
	case g.percent > 0 && !g.memoryRule():
		g.log.Info("runaway guard: the memory rule is off here (no reading of the memory pressure); the count rule runs")
	}
	g.log.Info("runaway guard: on", "runaway_procs", g.procs, "runaway_memory_percent", g.percent)
	defer g.mem.wg.Wait()
	for {
		g.safeLook(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(Every):
		}
	}
}

// memoryRule reports whether the memory rule can run.
func (g *Guard) memoryRule() bool {
	return g.percent > 0 && g.rss != nil && g.pressure != nil && g.physical > 0
}

// safeLook is look with a panic logged: the next sample looks again.
func (g *Guard) safeLook(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			g.log.Error("panic recovered in the runaway guard; it looks again", "panic", fmt.Sprint(r))
		}
	}()
	g.look(ctx)
}

// look is one sample: the table, both rules, then each matched group's
// stop, and last what there is to log and to record.
func (g *Guard) look(ctx context.Context) {
	table, err := g.read.Table()
	if err != nil {
		if !g.tableBad {
			g.tableBad = true
			g.log.Warn("runaway guard: cannot read the process table; trying again", "err", err)
		}
		return
	}
	g.tableBad = false
	groups := groupsOf(table)
	maps.DeleteFunc(g.warned, func(w warning, _ bool) bool { return groups[w.pgid] == nil })
	maps.DeleteFunc(g.freezes, func(pgid int, _ *freezes) bool { return groups[pgid] == nil })

	due := g.overCount(groups)
	for _, m := range g.overMemory(ctx, groups) {
		if !slices.ContainsFunc(due, func(d match) bool { return d.pgid == m.pgid }) {
			due = append(due, m)
		}
	}
	for _, m := range due {
		g.handle(ctx, m)
	}
	later := g.later
	g.later = nil // first: a write that panics is not repeated
	for _, f := range later {
		f()
	}
}

// group is a process group's live members (no zombie).
type group struct {
	pgid int
	live []Proc
}

// groupsOf are the process groups of table by pgid, each with a live member.
func groupsOf(table []Proc) map[int]*group {
	out := map[int]*group{}
	for _, p := range table {
		if p.Zombie {
			continue
		}
		g := out[p.PGID]
		if g == nil {
			g = &group{pgid: p.PGID}
			out[p.PGID] = g
		}
		g.live = append(g.live, p)
	}
	return out
}

// match is a group over a limit in samples samples in a row.
type match struct {
	*group
	rule   string
	memory int64 // 0: not read
	// rss is the reading that memory is the sum of, by pid.
	rss map[int]int64
	// churned says that no member was there in the sample before: it may be
	// another group with the same id, so it is never stopped.
	churned bool
}

// overCount are the groups that have held the count rule's limit for samples
// samples in a row.
func (g *Guard) overCount(groups map[int]*group) []match {
	if g.procs <= 0 {
		return nil
	}
	return streak(&g.counted, groups, func(gr *group) (match, bool) {
		return match{group: gr, rule: RuleCount}, len(gr.live) >= g.procs
	})
}

// overMemory is overCount for the memory rule: at most every memoryEvery it
// starts a read of the resident memory while the pressure is up, and a later
// sample judges what that read. At normal pressure, or after a read that
// failed, the count of samples starts again.
func (g *Guard) overMemory(ctx context.Context, groups map[int]*group) []match {
	if !g.memoryRule() {
		return nil
	}
	var rss map[int]int64
	got := false
	select {
	case rss = <-g.mem.done: // a nil channel (no read yet) is never ready
		got, g.mem.inflight = true, false
	default:
	}
	if up, err := g.pressure(); err != nil || !up {
		g.heavy = nil
		return nil
	}
	if !g.mem.inflight && ctx.Err() == nil && (g.mem.at.IsZero() || time.Since(g.mem.at) >= memoryEvery) {
		g.readMemory(ctx)
	}
	if !got {
		return nil
	}
	return streak(&g.heavy, groups, func(gr *group) (match, bool) {
		var sum int64
		for _, p := range gr.live {
			sum += rss[p.PID]
		}
		return match{group: gr, rule: RuleMemory, memory: sum, rss: rss}, sum >= g.memoryLimit()
	})
}

// memoryLimit is the memory rule's limit in bytes.
func (g *Guard) memoryLimit() int64 { return g.physical * int64(g.percent) / 100 }

// readMemory starts a read of the resident memory on its own goroutine.
func (g *Guard) readMemory(ctx context.Context) {
	if g.mem.done == nil {
		g.mem.done = make(chan map[int]int64, 1) // at most one read in flight: its send never blocks
	}
	g.mem.at, g.mem.inflight = time.Now(), true
	done, read, log := g.mem.done, g.rss, g.log
	g.mem.wg.Go(func() {
		var rss map[int]int64
		defer func() {
			if r := recover(); r != nil {
				rss = nil
				log.Error("panic recovered in the runaway guard's memory read", "panic", fmt.Sprint(r))
			}
			done <- rss
		}()
		ctx, cancel := context.WithTimeout(ctx, memoryTimeout)
		defer cancel()
		m, err := read(ctx)
		if err != nil {
			log.Debug("runaway guard: no resident memory this time; the count rule goes on", "err", err)
			return
		}
		rss = m
	})
}

// streak counts the samples in a row over has matched each group in seen,
// and returns those that reached samples, by pgid. A stop needs a member in
// common with the sample before: while one lives the kernel gives the
// group's id to no other. Without one the count goes on, and the match is
// churned. After a match that is not, the count starts again.
func streak(seen *map[int]*run, groups map[int]*group, over func(*group) (match, bool)) []match {
	next := map[int]*run{}
	var due []match
	for _, pgid := range slices.Sorted(maps.Keys(groups)) {
		m, ok := over(groups[pgid])
		if !ok {
			continue
		}
		r := &run{n: 1, members: identsOf(m.live)}
		if last := (*seen)[pgid]; last != nil {
			r.n = last.n + 1
			m.churned = !slices.ContainsFunc(m.live, func(p Proc) bool { return last.members[p.ident()] })
		}
		if r.n >= samples {
			due = append(due, m)
		}
		if r.n < samples || m.churned {
			next[pgid] = r
		}
	}
	*seen = next
	return due
}

// handle proves m's group and stops it, or warns once that it is not
// certainly magnum's. A panic on the way is logged with what was sent and
// recorded.
func (g *Guard) handle(ctx context.Context, m match) {
	if f := g.freezes[m.pgid]; f != nil && (f.failed >= maxFreezes || time.Now().Before(f.next)) {
		return
	}
	rec := Record{PGID: m.pgid, Procs: len(m.live), Rule: m.rule, MemoryBytes: m.memory, Names: names(m.live)}
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		what, stack, sent := fmt.Sprint(r), string(debug.Stack()), slices.Clone(rec.Signals)
		g.later = append(g.later, func() {
			g.log.Error("panic recovered in the runaway guard; it looks again", "pgid", m.pgid, "signals", sent, "panic", what, "stack", stack)
		})
		why := errors.New("the guard panicked: daemon.log has the stack")
		if slices.Contains(rec.Signals, killName) {
			rec.Why = why.Error()
			g.stopped(rec)
			return
		}
		g.kept(rec, "panic", why)
	}()
	if m.churned {
		g.kept(rec, "churned", errors.New("no process of it was there in two samples in a row: it may be another group with the same id"))
		return
	}
	if g.stuck() {
		g.kept(rec, "stuck", errors.New("the guard waits for a read of an earlier proof that is stuck and can prove no group meanwhile"))
		return
	}
	pr, err := bounded(ctx, g, func(ctx context.Context, found func(error)) (proof, error) {
		return g.prove(ctx, m.live, "", map[ident]facts{}, found)
	})
	rec.Folder, rec.PR, rec.Accepted = pr.Folder, pr.PR, pr.accepted
	if errors.Is(err, errSlow) && !errors.Is(err, errUnproven) {
		g.kept(rec, "slow", err)
		return
	} else if err != nil {
		g.kept(rec, "unproven", err)
		return
	}
	if err := g.stop(ctx, m, pr.Env, &rec); err != nil {
		g.kept(rec, "kept", err)
		return
	}
	g.stopped(rec)
}

// stopped logs and records rec, a group that got the KILL.
func (g *Guard) stopped(rec Record) {
	rec.Kind, rec.At = KindStopped, time.Now().UTC()
	if f := g.freezes[rec.PGID]; f != nil && f.n > 0 {
		rec.Tries = f.n + 1
	}
	g.later = append(g.later, func() {
		g.log.Warn("runaway guard: stopped a runaway process group of magnum's agents", rec.attrs()...)
		g.save(rec)
	})
}

// kept logs and records rec as the warning that why kept the group from
// being killed, once for each group and kind. A freeze that ended so counts
// (tried): a later one says nothing new, and its record takes the place of
// the one before with the tries counted. A group that is gone or no longer
// over its limit is no news.
func (g *Guard) kept(rec Record, kind string, why error) {
	if errors.Is(why, errGone) || errors.Is(why, errUnder) {
		return
	}
	rec.Kind, rec.Why, rec.At = KindKept, why.Error(), time.Now().UTC()
	if rec.Tries = g.tried(rec, why); rec.Tries > 1 {
		g.later = append(g.later, func() { g.save(rec) })
		return
	}
	w := warning{rec.PGID, kind}
	if g.warned[w] {
		return
	}
	if g.warned == nil {
		g.warned = map[warning]bool{}
	}
	g.warned[w] = true
	g.later = append(g.later, func() {
		g.log.Warn("runaway guard: a process group is over the limit and was not killed", rec.attrs()...)
		g.save(rec)
	})
}

// tried notes rec's try and when the group's next may come, and returns the
// freezes of the group so far when this one froze it, else 0. A slow proof
// comes again after slowRetry, however often; a freeze that ended for
// another reason counts toward maxFreezes, also when the proof found that
// reason and then ran out of time. A refusal before a freeze costs nothing
// and is not noted, but for a slow one, which holds up the other groups.
func (g *Guard) tried(rec Record, why error) int {
	froze := slices.Contains(rec.Signals, stopName)
	slow := errors.Is(why, errSlow) && !(froze && errors.Is(why, errUnproven))
	if !froze && !slow {
		return 0
	}
	f := g.freezes[rec.PGID]
	if f == nil {
		f = &freezes{}
		if g.freezes == nil {
			g.freezes = map[int]*freezes{}
		}
		g.freezes[rec.PGID] = f
	}
	if slow {
		f.next = time.Now().Add(slowRetry)
	} else if f.failed++; f.failed < maxFreezes {
		f.next = time.Now().Add(backoff[f.failed-1])
	}
	if !froze {
		return 0
	}
	f.n++
	return f.n
}

// save puts rec in the record file; a failure is logged.
func (g *Guard) save(rec Record) {
	if err := putRecord(g.file, rec); err != nil {
		g.log.Warn("runaway guard: the record was not saved for magnum status", "err", err)
	}
}

// cleanName is a program's name for a record or a log line: a pull request's
// code can name its programs, so what does not print becomes a "?" and the
// length is bounded.
func cleanName(name string) string {
	out := []rune(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, name))
	return string(out[:min(len(out), maxName)])
}

// names are the command names of ps with their counts, the most frequent
// first, at most maxNames: "node x2039, esbuild x3".
func names(ps []Proc) string {
	n := map[string]int{}
	for _, p := range ps {
		n[cleanName(p.Name)]++
	}
	ks := slices.SortedFunc(maps.Keys(n), func(a, b string) int {
		return cmp.Or(cmp.Compare(n[b], n[a]), strings.Compare(a, b))
	})
	more := len(ks) - maxNames
	out := make([]string, 0, maxNames+1)
	for _, k := range ks[:min(len(ks), maxNames)] {
		out = append(out, fmt.Sprintf("%s x%d", k, n[k]))
	}
	if more > 0 {
		out = append(out, fmt.Sprintf("%d more", more))
	}
	return strings.Join(out, ", ")
}
