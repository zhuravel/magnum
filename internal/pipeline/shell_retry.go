package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
)

// A shell role's command whose stop magnum could not prove when it ended
// the run (endShell: herdr failed on the wait or on a key, or a process of
// the command's job outlived its signals) is on the round's books
// (round.unresolved). On 2026-12-24 such a command had in fact stopped: the
// pane's server answered nothing for ten minutes, nothing looked again once
// it did, and the operator aborted the round 26 minutes later. The round
// now tries the stop again while it waits for its other roles (retryStops,
// every shellRetryEvery), once more at its end (lastStops), and at a
// restart as before (retryUnresolved), and a stop proven then writes one
// event (eventShellStopped).

// shellRetryEvery is how long after a stop that proved nothing, the run's
// own or a later try, a waiting round tries it again.
const shellRetryEvery = 30 * time.Second

// eventShellStopped is recorded (info) once for a shell role's run whose
// command magnum could not prove stopped when it ended the run and proved
// stopped later in the round: the role, the run, the seconds since the run's
// end and the tries it took.
const eventShellStopped = "round.shell_stopped"

// unstopped is a shell role's run on the round's books: magnum ended it at
// ended and has not proven since, in tries more tries, that its command
// stopped. err is why the last try of a pass proved nothing
// (stopUnresolved's answer; not kept on the books).
type unstopped struct {
	run   store.Run
	ended time.Time
	tries int
	err   error
}

// keepUnresolved puts run, role's, on the round's books: magnum ended it at
// ended and could not prove that its command stopped. A run already there
// keeps its first end and its tries (a role that panicked after its stop is
// stopped again). The next try of a wait is due shellRetryEvery from now.
func (rd *round) keepUnresolved(role string, run store.Run, ended time.Time) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	if rd.unresolved == nil {
		rd.unresolved = map[string]unstopped{}
	}
	if cur, ok := rd.unresolved[role]; !ok || cur.run.ID != run.ID {
		rd.unresolved[role] = unstopped{run: run, ended: ended}
	}
	rd.retryAt = rd.r.now().Add(shellRetryEvery)
}

// retryDue reports whether a wait's try is due: a run is on the books and
// shellRetryEvery passed since the last stop that proved nothing.
func (rd *round) retryDue() bool {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	return len(rd.unresolved) > 0 && !rd.r.now().Before(rd.retryAt)
}

// retryStops is a wait's look at the round's books before each of its
// sleeps (round.wait): when a try is due it makes a pass over them
// (stopUnresolved) on the waiting goroutine, so its role's next poll waits
// for the pass, which stopShell bounds (its waits, its presses, StopShell).
// One pass runs at a time: the other roles' waits find it in flight and go
// on polling. A try that proves nothing is a log line, not a warning (the
// run's own stop said it once). A wait whose stage was cut makes none: the
// restart or the round's end looks.
func (rd *round) retryStops(ctx context.Context) {
	if ctx.Err() != nil || !rd.retryDue() || !rd.stopMu.TryLock() {
		return
	}
	defer rd.stopMu.Unlock()
	if !rd.retryDue() { // a pass that ended meanwhile
		return
	}
	rd.logUnproven(rd.stopUnresolved(ctx), "")
}

// lastStops is the round's last pass over its books, at its end (done), for
// the runs whose stop no wait proved: a round whose other roles ended
// within shellRetryEvery, or whose only waits were other shell commands',
// looks once all the same. What is still unproven then is the PR's next
// round's to look at, before its checkout (agents.Manager.ClearShellPanes).
// A round whose context ended makes no pass.
func (rd *round) lastStops(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	rd.mu.Lock()
	n := len(rd.unresolved)
	rd.mu.Unlock()
	if n == 0 {
		return
	}
	rd.stopMu.Lock()
	defer rd.stopMu.Unlock()
	rd.logUnproven(rd.stopUnresolved(ctx), " at the round's end")
}

// logUnproven logs the runs a pass left on the books, when (" at the
// round's end", or "" for a wait's try).
func (rd *round) logUnproven(left []unstopped, when string) {
	for _, u := range left {
		rd.logf("pipeline: %s: %s (run %s) is still not proven stopped%s, %s after its run ended (try %d): %s",
			rd.subject, u.run.Role, u.run.ID, when, rd.r.now().Sub(u.ended).Round(time.Second), u.tries, execx.Redact(u.err.Error()))
	}
}

// stopUnresolved makes one pass over the round's books: stopShell again
// for each run on them, in the roles' order. A run whose stop is proven now
// leaves the books and gets its one event (eventShellStopped), which says
// how long after the run's end. It returns the runs still on the books,
// each with why its try proved nothing, and sets when a wait's next try is
// due. The caller holds stopMu: passes never overlap, so no run is stopped
// twice at once and none gets two events.
func (rd *round) stopUnresolved(ctx context.Context) []unstopped {
	rd.mu.Lock()
	books := maps.Clone(rd.unresolved)
	rd.mu.Unlock()
	var left []unstopped
	for _, role := range slices.Sorted(maps.Keys(books)) {
		u := books[role]
		u.err = rd.stopShellSafely(ctx, u.run)
		u.tries++
		rd.mu.Lock()
		cur, ok := rd.unresolved[role]
		if ok = ok && cur.run.ID == u.run.ID; ok { // still the run this pass tried
			if u.err == nil {
				delete(rd.unresolved, role)
			} else {
				cur.tries = u.tries
				rd.unresolved[role] = cur
			}
		}
		rd.mu.Unlock()
		switch {
		case u.err != nil:
			left = append(left, u)
		case ok:
			after := rd.r.now().Sub(u.ended).Round(time.Second)
			rd.event(ctx, "info", eventShellStopped,
				fmt.Sprintf("%s (run %s): its command is proven stopped %s after its run ended", role, u.run.ID, after),
				map[string]any{"run": u.run.ID, "role": role, "seconds": int(after / time.Second), "tries": u.tries})
		}
	}
	rd.mu.Lock()
	rd.retryAt = rd.r.now().Add(shellRetryEvery)
	rd.mu.Unlock()
	return left
}

// stopShellSafely is stopShell for a pass over the books, which runs on a
// waiting role's goroutine or at the round's end: a stop that panics there
// would fail a role that did nothing wrong, or take the daemon down, so it
// is logged with its stack and counts as a stop that proved nothing.
func (rd *round) stopShellSafely(ctx context.Context, run store.Run) (err error) {
	defer func() {
		if r := recover(); r != nil {
			rd.logAt(slog.LevelError, "pipeline: %s: the stop of %s (run %s) panicked: %v\n%s", rd.subject, run.Role, run.ID, r, debug.Stack())
			err = errors.New("the stop panicked")
		}
	}()
	return rd.stopShell(ctx, run)
}
