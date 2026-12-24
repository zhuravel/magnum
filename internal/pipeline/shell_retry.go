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
	"github.com/zhuravel/magnum/internal/textx"
)

// A shell role's command whose stop magnum could not prove when it ended
// the run (endShell: herdr failed on the wait or on a key, or a process of
// the command's job outlived its signals) is on the round's books
// (round.unresolved). On 2026-12-24 such a command had in fact stopped: the
// pane's server answered nothing for ten minutes, nothing looked again once
// it did, and the operator aborted the round 26 minutes later. The round
// now looks again while it waits for its other roles (retryStops, after
// shellRetryAfter), once more at its end (lastStops), and at a restart as
// before (retryUnresolved), and a stop proven then writes one event
// (eventShellStopped).
//
// A look is not the run's stop over again (lookAgain): it sends no key,
// repeats no event of the stop and ends when the round is cancelled. Where
// it finds nothing of the run's to stop, it reads the pane once. Where it
// finds the run's own job, it signals it and waits up to five seconds after
// each of the two signals. Only a restart, which decides about the checkout,
// stops as the run's end did (stopShell).

// shellRetryAfter is how long after a stop that proved nothing a waiting
// round looks again, for a run that had tries looks so far: 30 seconds
// after the run's own stop, then 1 and 2 minutes after the looks, then
// every 5 minutes. A pane server that was slow for a moment is looked at
// soon; a process that outlives SIGKILL is not signalled twice a minute for
// the length of a judge's turn.
func shellRetryAfter(tries int) time.Duration {
	steps := [...]time.Duration{30 * time.Second, time.Minute, 2 * time.Minute}
	if tries < len(steps) {
		return steps[tries]
	}
	return 5 * time.Minute
}

// eventShellStopped is recorded (info) once for a shell role's run whose
// command magnum could not prove stopped when it ended the run and proved
// stopped later in the round: the role, the run, the seconds since the run's
// end and the looks it took.
const eventShellStopped = "round.shell_stopped"

// unstopped is a shell role's run on the round's books: magnum ended it at
// ended and has not proven since, in tries looks, that its command stopped;
// a wait's next look is due at next. err is why the last look of a pass
// proved nothing (stopUnresolved's answer; not kept on the books).
type unstopped struct {
	run   store.Run
	ended time.Time
	tries int
	next  time.Time
	err   error
}

// pass is who looks at the round's books (stopUnresolved).
type pass int

const (
	// passWait is a waiting role's: the runs whose look is due, each by
	// lookAgain, under the round's cancel.
	passWait pass = iota
	// passEnd is the round's end's: every run, by lookAgain, under the
	// round's cancel.
	passEnd
	// passRestart is a restart's: every run, by stopShell (its waits, its
	// presses, the stop's own events), which ends even when the round does,
	// as the stop at the run's end.
	passRestart
)

// keepUnresolved puts run, role's, on the round's books: magnum ended it at
// ended and could not prove that its command stopped. A run already there
// keeps its first end, its tries and its next look (a role that panicked
// after its stop is stopped again). A wait's first look is due
// shellRetryAfter(0) from now.
func (rd *round) keepUnresolved(role string, run store.Run, ended time.Time) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	if rd.unresolved == nil {
		rd.unresolved = map[string]unstopped{}
	}
	if cur, ok := rd.unresolved[role]; !ok || cur.run.ID != run.ID {
		rd.unresolved[role] = unstopped{run: run, ended: ended, next: rd.r.now().Add(shellRetryAfter(0))}
	}
}

// retryDue reports whether a wait's look is due: a run on the books whose
// next look's time has come.
func (rd *round) retryDue() bool {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	now := rd.r.now()
	for _, u := range rd.unresolved {
		if !now.Before(u.next) {
			return true
		}
	}
	return false
}

// retryStops is a wait's look at the round's books before each of its
// sleeps (round.wait): when a look is due it makes a pass over the runs it
// is due for (stopUnresolved) on the waiting goroutine, so its role's next
// poll waits for the pass. For each such run the pass is one read of its
// pane where nothing of the run's is to stop, and two signals with a wait
// of up to five seconds after each where the run's own job still runs
// (lookAgain). It ends at once when ctx does (a cut stage, an abort, a
// shutdown). One pass runs at a time: the other roles' waits find it in
// flight and go on polling. A look that proves nothing writes a debug line
// and no warning, and no event but a begin or a failed of the stop that the
// run has not recorded yet (lookAgain). A wait whose stage was cut makes
// none: the restart or the round's end looks.
func (rd *round) retryStops(ctx context.Context) {
	if ctx.Err() != nil || !rd.retryDue() || !rd.stopMu.TryLock() {
		return
	}
	defer rd.stopMu.Unlock()
	if !rd.retryDue() { // a pass that ended meanwhile
		return
	}
	for _, u := range rd.stopUnresolved(ctx, passWait) {
		rd.logAt(slog.LevelDebug, "pipeline: %s: %s (run %s) is still not proven stopped, %s after its run ended (look %d): %s",
			rd.subject, u.run.Role, u.run.ID, rd.r.now().Sub(u.ended).Round(time.Second), u.tries, execx.Redact(u.err.Error()))
	}
}

// lastStops is the round's last pass over its books, at its end (done), for
// the runs whose stop no wait proved: a round whose other roles ended
// before a look was due, or whose only waits were other shell commands',
// looks once all the same. A run still unproven then gets one warning that
// says so, with its looks; it is the PR's next round's to look at, before
// its checkout (agents.Manager.ClearShellPanes). A round whose context
// ended makes no pass, and one cancelled during the pass says nothing.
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
	left := rd.stopUnresolved(ctx, passEnd)
	rd.stopMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	for _, u := range left {
		rd.warn(ctx, "%s (run %s) is still not proven stopped at the round's end, %s after its run ended (%s): %s",
			u.run.Role, u.run.ID, rd.r.now().Sub(u.ended).Round(time.Second), textx.Count(u.tries, "look", "looks"), execx.Redact(u.err.Error()))
	}
}

// stopUnresolved makes one pass over the round's books, as p says: for each
// run in the roles' order (passWait: each whose look is due), lookAgain, or
// stopShell for a restart. A run whose stop is proven now leaves the books
// and gets its one event (eventShellStopped), which says how long after the
// run's end. It returns the runs it looked at that are still on the books,
// each with why its look proved nothing, and sets when a wait's next look
// at each is due (shellRetryAfter). A look that the round's cancel cut
// (passWait, passEnd) ends the pass and counts as none. The caller holds
// stopMu: passes never overlap, so no run is stopped twice at once and none
// gets two events.
func (rd *round) stopUnresolved(ctx context.Context, p pass) []unstopped {
	rd.mu.Lock()
	books := maps.Clone(rd.unresolved)
	rd.mu.Unlock()
	now := rd.r.now()
	stop := rd.lookAgain
	if p == passRestart {
		stop = rd.stopShell
	}
	var left []unstopped
	for _, role := range slices.Sorted(maps.Keys(books)) {
		u := books[role]
		if p == passWait && now.Before(u.next) {
			continue
		}
		if p != passRestart && ctx.Err() != nil {
			break
		}
		u.err = rd.stopShellSafely(ctx, stop, u.run)
		if u.err != nil && p != passRestart && ctx.Err() != nil {
			break // the round's cancel cut the look: it says nothing about the command
		}
		u.tries++
		rd.mu.Lock()
		cur, ok := rd.unresolved[role]
		if ok = ok && cur.run.ID == u.run.ID; ok { // still the run this pass looked at
			if u.err == nil {
				delete(rd.unresolved, role)
			} else {
				cur.tries, cur.next = u.tries, rd.r.now().Add(shellRetryAfter(u.tries))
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
	return left
}

// lookAgain is a later look at run, whose stop the round could not prove:
// Agents.StopShellAgain. Unlike the run's stop (stopShell) it sends no key:
// the run's end made its presses, and InterruptShell's plain ctrl+c for a
// custom role's line without the run token would key whatever runs in the
// role's pane at every look.
//
// A look that finds nothing of the run's to stop reads the run's pane once.
// It proves the stop where the pane is an idle shell, or gone, and the job
// captured for the run is gone too; a pane it cannot read, or one that runs
// what is not the run's, is sent nothing.
//
// A look that finds the run's own job (a command under the run's token in
// the pane's foreground, or captured processes still alive behind an idle
// shell) signals it as agents' StopShell does, with no ctrl+c first:
// SIGTERM, then SIGKILL, to the job's process group and to each captured
// process the table shows as itself (pid and start). After each of the two
// it waits up to five seconds for an idle shell and the job's processes
// gone, which is four reads of the pane's process and two idle-shell waits
// per look, and a pane that SIGKILL leaves busy is replaced.
//
// It repeats no event of the stop: a look records pr.shell_stop_begin only
// when the run has none yet, and pr.shell_stop_failed only for a cause the
// run has not failed with, so the looks of a run write at most one begin
// and one failed per cause. A later look that signals again writes no
// event: the wait's debug line and the round-end warning carry it. It runs
// under ctx: a round that is cancelled ends it at once.
func (rd *round) lookAgain(ctx context.Context, run store.Run) error {
	if !rd.r.Agents.ShellLaunched(run.ID) {
		return nil
	}
	return rd.r.Agents.StopShellAgain(ctx, run)
}

// stopShellSafely is stop (lookAgain, stopShell) for a pass over the books,
// which runs on a waiting role's goroutine or at the round's end: a stop
// that panics there would fail a role that did nothing wrong, or take the
// daemon down, so it is logged with its stack and counts as a stop that
// proved nothing.
func (rd *round) stopShellSafely(ctx context.Context, stop func(context.Context, store.Run) error, run store.Run) (err error) {
	defer func() {
		if r := recover(); r != nil {
			rd.logAt(slog.LevelError, "pipeline: %s: the stop of %s (run %s) panicked: %v\n%s", rd.subject, run.Role, run.ID, r, debug.Stack())
			err = errors.New("the stop panicked")
		}
	}()
	return stop(ctx, run)
}
