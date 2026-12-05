package cli

// `magnum factory install`'s guard of the work the factory daemon runs: a
// restart cuts the work it runs off its loop (a round of the local review,
// a check of a head, a claim of a copy, a talk with a liaison, a QA run), so install
// reads the record the daemon keeps of it (factory.ReadWork) and refuses
// while anything runs, unless --now; with --drain it asks the daemon for a
// drain (factory.WriteDrain) and waits until the daemon holds it and
// nothing runs, as daemon-restart and install do for the review daemon
// (daemon_drain.go). A backoff repair of a broken copy holds neither back:
// the restart cuts it, the copy stays broken as it was, and the restarted
// daemon repairs it again after its guard (cutRepairs says so). A fix loop
// on one of your PRs that holds an agent or a push (a PR work row of the
// factory's registry in phase fixing, local_review or pushing,
// factoryread.FixJobs) is work in flight too: install refuses while one
// runs and --drain waits for it, as for a local review round. A queued,
// reviewing or held loop holds neither, and install does not wait for it,
// nor for a loop the daemon's record names as one that waits on its drain
// itself (factory.DrainWait: its next local round or its fixer's next
// prompt, which the drain holds back; drainWaiters says so), which the
// restarted daemon goes on with.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// factoryRounds counts the local review rounds in flight (inFlight.count).
const factoryRounds = "local review round(s)"

// factoryDrainTimeout is factory install's default --timeout: longer than a
// round of the local review may run (factory.LocalRoundCap).
const factoryDrainTimeout = factory.LocalRoundCap + 30*time.Minute

// errNoFactoryRecord is a factory daemon that keeps no record of its work:
// a build before the record, or one that could not write it.
var errNoFactoryRecord = errors.New("no record of the factory daemon's work")

// errFixLoopsUnread is a factory registry whose fix loops cannot be read.
var errFixLoopsUnread = errors.New("the factory's fix loops cannot be read")

// factoryDaemonPID is the pid of the running factory daemon, 0 for none: a
// pidfile whose process ps shows as something else is stale (its pid was
// reused); one ps cannot read counts as the daemon.
func factoryDaemonPID(ctx context.Context, c *Context, run execx.Runner) (int, error) {
	pid, err := daemonSys.factoryPID(c.Layout)
	if err != nil || pid == 0 {
		return 0, err
	}
	comm, args, err := engine.ProcessCommand(ctx, run, pid)
	if err == nil && !factory.LooksLikeFactoryDaemon(comm, args) {
		return 0, nil
	}
	return pid, nil
}

// factoryInFlight reads what the factory daemon pid runs that a restart
// would cut, from its record: the local review rounds and the other work
// ("precheck of PR-12345 (since 15:04)"), none of it a backoff repair
// (cutRepairs), and the record itself (its drain); and, from its registry
// (read only), the fix loops at work ("fix loop of owner/repo#N (fixing,
// cycle 1, since 15:04)"). A record that is missing or another daemon's is
// errNoFactoryRecord, a registry whose fix loops cannot be read
// errFixLoopsUnread: the caller cannot tell, and fails closed.
func factoryInFlight(c *Context, pid int) (inFlight, factory.WorkRecord, error) {
	rec, ok, err := factory.ReadWork(c.Layout)
	switch {
	case err != nil:
		return inFlight{}, rec, err
	case !ok || rec.PID != pid:
		return inFlight{}, rec, errNoFactoryRecord
	}
	now := time.Now()
	var out inFlight
	for _, w := range rec.Work {
		what := factoryWorkWords(now, w)
		switch w.Kind {
		case factory.WorkRepair:
		case factory.WorkRound:
			out.rounds = append(out.rounds, what)
		default:
			out.work = append(out.work, what)
		}
	}
	jobs, err := factoryread.FixJobs(context.Background(), c.Layout)
	if err != nil {
		return inFlight{}, rec, fmt.Errorf("%w: %w", errFixLoopsUnread, err)
	}
	for _, j := range jobs {
		if drainWaiting(rec, j) {
			continue
		}
		out.work = append(out.work, fixLoopWords(now, j))
	}
	return out, rec, nil
}

// drainWaiting says whether fix loop j waits on the drain the daemon holds,
// as rec, its record that install trusts (its pid), names it: its PR work
// in the phase it waits in (factory.DrainWait). Such a loop holds no agent
// and no push, and the restarted daemon goes on with it, so the drain does
// not wait for it. A loop the record does not name, or names in another
// phase than the registry's (it went on since), is in flight.
func drainWaiting(rec factory.WorkRecord, j factoryread.FixJob) bool {
	return slices.ContainsFunc(rec.DrainWaits, func(d factory.DrainWait) bool { return d.Work == j.ID && d.Phase == j.Phase })
}

// drainWaiters says which fix loops the restart that follows finds waiting
// on the drain, from the factory daemon's record: none of them holds the
// restart back, and the restarted daemon goes on with each.
func drainWaiters(c *Context) {
	rec, ok, err := factory.ReadWork(c.Layout)
	if err != nil || !ok {
		return
	}
	for _, d := range rec.DrainWaits {
		fmt.Fprintf(c.Stdout, "magnum factory install: the fix loop of %s#%d waits for the drain (%s): the restarted factory daemon goes "+
			"on with it\n", d.Repo, d.Number, d.What)
	}
}

// fixLoopWords is fix loop j in words: "fix loop of owner/repo#N (fixing,
// cycle 1, since 15:04)" (fixJobState).
func fixLoopWords(now time.Time, j factoryread.FixJob) string {
	what := fmt.Sprintf("fix loop of %s#%d (%s", j.Repo, j.Number, fixJobState(j))
	if !j.Since.IsZero() {
		what += ", since " + inspClock(now, j.Since)
	}
	return what + ")"
}

// fixJobState is fix loop j's state in words: its phase and cycle
// ("fixing, cycle 1"), or, for a loop that has sent no turn yet, that it
// waits to start, with why ("starting, cycle 1: its checkout is not free
// yet": fixwork.StartingCycle), never fixing.
func fixJobState(j factoryread.FixJob) string {
	if j.Starting {
		return fixwork.StartingCycle(j.StartWait, j.Cycle, 0)
	}
	return fmt.Sprintf("%s, cycle %d", j.Phase, j.Cycle)
}

// factoryWorkWords is work w in words, with since when it runs.
func factoryWorkWords(now time.Time, w factory.WorkItem) string {
	if w.Since.IsZero() {
		return w.What
	}
	return w.What + " (since " + inspClock(now, w.Since) + ")"
}

// cutRepairs says which backoff repairs of broken copies the restart that
// follows cuts, from the factory daemon's record: a repair holds no install
// back, since the copy stays broken as it was and the restarted daemon
// repairs it again after its guard.
func cutRepairs(c *Context) {
	rec, ok, err := factory.ReadWork(c.Layout)
	if err != nil || !ok {
		return
	}
	now := time.Now()
	for _, w := range rec.Work {
		if w.Kind == factory.WorkRepair {
			fmt.Fprintf(c.Stdout, "magnum factory install: cuts the %s: the copy stays broken as it was, and the restarted factory "+
				"daemon repairs it again\n", factoryWorkWords(now, w))
		}
	}
}

// factoryCutShort says what restarting the factory daemon now does to the
// work in flight, by its kinds.
func factoryCutShort(work []factory.WorkItem) string {
	var parts []string
	for _, k := range []struct{ kind, words string }{
		{factory.WorkRound, "a local review round runs again from its start (its agents' turns are lost)"},
		{factory.WorkCheck, "a proof or a precheck runs again"},
		{factory.WorkClaim, "a claim of a copy runs its steps again"},
		{factory.WorkTalk, "a talk with a liaison starts again"},
		{factory.WorkQA, "a QA run stops its server and its browser and starts again in a fresh folder"},
	} {
		if slices.ContainsFunc(work, func(w factory.WorkItem) bool { return w.Kind == k.kind }) {
			parts = append(parts, k.words)
		}
	}
	if len(parts) == 0 {
		return "stopping the factory daemon now cuts them short"
	}
	return "stopping the factory daemon now cuts them short: " + strings.Join(parts, ", ")
}

// factoryCannotTell says that what the factory daemon pid runs cannot be
// told (err: factoryInFlight's), and how to go on.
func factoryCannotTell(c *Context, h factoryHold, pid int, err error) {
	const cut = "stopping it now may cut a local review round, a check, a claim of a copy, a talk or a QA run short"
	if errors.Is(err, errNoFactoryRecord) {
		fmt.Fprintf(c.Stderr, "magnum "+h.cmd+": cannot tell what the factory daemon (pid %d) runs: it keeps no record of its work in %s "+
			"(a build before this one keeps none and takes no drain; one that could not write it removed it)\n%s\n"+
			"fix: `magnum factory status` shows what each task waits on (a round of the local review, a precheck, a copy being prepared), "+
			"then pass --now to restart it anyway\n", pid, inspTilde(c.Layout.FactoryWork()), cut)
		return
	}
	path := c.Layout.FactoryWork()
	if errors.Is(err, errFixLoopsUnread) {
		path = c.Layout.FactoryDB()
	}
	fmt.Fprintf(c.Stderr, "magnum "+h.cmd+": cannot tell what the factory daemon (pid %d) runs (reading %s: %v)\n%s\n"+
		"fix: retry in a moment, or pass --now to restart it anyway\n", pid, inspTilde(path), err, cut)
}

// factoryHold is a command that holds the factory daemon's work back before
// it restarts something under it: its name, for its messages, and whether
// it restarts the factory daemon itself (factory install), which ends the
// drain and cuts a repair of a broken copy, or leaves it running (panes
// restart, which restarts the pane server and then lifts the drain).
type factoryHold struct {
	cmd      string
	restarts bool
}

// factoryInstallHold is factory install's.
var factoryInstallHold = factoryHold{cmd: "factory install", restarts: true}

// guardFactoryRestart is what h (factory install) does about the work in
// flight before it reloads the job, which restarts a running factory daemon
// (or before panes restart restarts the pane server): refuse while anything
// runs (default), go on (--now) or drain (--drain). It returns ok false when
// the command stops, and lift, which lifts a drain it started; factory
// install lifts it only when the install fails, since the restarted daemon
// ends the drain it was waited for. Without a running factory daemon there
// is nothing to cut.
func guardFactoryRestart(ctx context.Context, c *Context, run execx.Runner, h factoryHold, f restartFlags) (lift func(), ok bool) {
	noLift := func() {}
	if f.now {
		return noLift, true
	}
	pid, err := factoryDaemonPID(ctx, c, run)
	switch {
	case err != nil:
		fmt.Fprintf(c.Stderr, "magnum "+h.cmd+": cannot tell whether the factory daemon runs (reading %s: %v)\n"+
			"fix: retry in a moment, or pass --now to restart it anyway\n", inspTilde(c.Layout.FactoryPid()), err)
		return noLift, false
	case pid == 0:
		return noLift, true
	case f.drain:
		lift, ok := drainFactory(ctx, c, run, h, pid, f.timeout)
		if ok && h.restarts {
			cutRepairs(c)
			drainWaiters(c)
		}
		return lift, ok
	}
	running, rec, err := factoryInFlight(c, pid)
	switch {
	case err != nil:
		factoryCannotTell(c, h, pid, err)
		return noLift, false
	case running.none():
		if h.restarts {
			cutRepairs(c)
		}
		return noLift, true
	}
	fmt.Fprintf(c.Stderr, "magnum "+h.cmd+": %s in flight: %s\n%s\nfix: `magnum "+h.cmd+" --drain` starts nothing new and "+
		"waits for these, --now interrupts them\n", running.count(factoryRounds), running, factoryCutShort(rec.Work))
	return noLift, false
}

// drainFactory asks the factory daemon pid for a drain (this command's pid
// and start in it) and wakes it: the tick that takes the drain starts
// nothing new (no launch, effect, round, check, claim or talk) and says so
// in the record. It waits until the record says the daemon holds this
// drain and nothing runs,
// printing a progress line every drainProgressEvery, for at most timeout,
// and asks again for a drain a restarted daemon ended meanwhile; a daemon
// that stopped has nothing left to cut. It returns the drain's lift, and
// false when it gave up (timeout, interrupt, a record it cannot read), with
// the drain already lifted.
func drainFactory(ctx context.Context, c *Context, run execx.Runner, h factoryHold, pid int, timeout time.Duration) (func(), bool) {
	noLift := func() {}
	running, _, err := factoryInFlight(c, pid)
	if err != nil {
		factoryCannotTell(c, h, pid, err)
		return noLift, false
	}
	// The start tells this command from a later process that gets its pid.
	start, _ := execx.ProcessStart(ctx, run, os.Getpid())
	value := factory.Drain{Since: time.Now(), PID: os.Getpid(), Start: start}.Value()
	if err := factory.WriteDrain(c.Layout, value); err != nil {
		fmt.Fprintf(c.Stderr, "magnum "+h.cmd+": cannot start the drain (writing %s: %v)\nfix: retry, or pass --now to restart anyway\n",
			inspTilde(c.Layout.FactoryDrain()), err)
		return noLift, false
	}
	// The daemon takes the drain at its next tick; a wake makes that now.
	kick := func() { _, _ = daemonSys.factoryKick(c.Layout) }
	kick()
	lift := func() {
		if err := factory.LiftDrain(c.Layout, value); err != nil {
			fmt.Fprintf(c.Stderr, "magnum "+h.cmd+": warning: could not lift the drain (%v); the factory daemon lifts it once this "+
				"command is gone\n", err)
		}
		kick()
	}
	out := c.Stdout
	if running.none() {
		fmt.Fprintf(out, "draining (pid %d): nothing new starts in the factory; waiting for the factory daemon to hold the drain (at most %s)\n",
			os.Getpid(), timeout)
	} else {
		fmt.Fprintf(out, "draining (pid %d): nothing new starts in the factory; waiting for %s in flight (at most %s): %s\n",
			os.Getpid(), running.count(factoryRounds), timeout, running)
	}
	var waited, sinceProgress time.Duration
	interrupted := func() (func(), bool) {
		lift()
		fmt.Fprintf(c.Stderr, "magnum "+h.cmd+": interrupted after %s; the drain is lifted and the factory daemon was not restarted\n", waited)
		return noLift, false
	}
	for {
		if ctx.Err() != nil {
			return interrupted()
		}
		if waited >= timeout {
			lift()
			still := fmt.Sprintf("the factory daemon (pid %d) did not hold the drain within %s", pid, timeout)
			if !running.none() {
				still = fmt.Sprintf("%s still in flight after %s: %s", running.count(factoryRounds), timeout, running)
			}
			fmt.Fprintf(c.Stderr, "magnum "+h.cmd+": %s\nthe drain is lifted and the factory daemon was not restarted\n"+
				"fix: retry with a longer --timeout, or pass --now to restart anyway (what runs starts over)\n", still)
			return noLift, false
		}
		if daemonSys.Sleep(ctx, drainPollEvery) != nil {
			return interrupted()
		}
		waited += drainPollEvery
		sinceProgress += drainPollEvery
		now, err := factoryDaemonPID(ctx, c, run)
		if err != nil {
			continue // an unreadable pidfile: try again on the next poll
		}
		if now == 0 {
			fmt.Fprintf(out, "the factory daemon stopped during the drain (after %s): nothing in flight\n", waited)
			return lift, true
		}
		pid = now
		// A daemon that started meanwhile ended the drain as the one it was
		// waited for: it is asked again.
		if v, err := factory.ReadDrain(c.Layout); err == nil && v == "" && factory.WriteDrain(c.Layout, value) == nil {
			kick()
		}
		r, rec, err := factoryInFlight(c, pid)
		if err != nil {
			continue // a record being replaced, or not yet written: the next poll
		}
		running = r
		if rec.Drain == value && running.none() {
			fmt.Fprintf(out, "drained after %s: nothing in flight\n", waited)
			return lift, true
		}
		if sinceProgress >= drainProgressEvery {
			sinceProgress = 0
			if running.none() {
				fmt.Fprintf(out, "draining: waiting for the factory daemon to hold the drain after %s\n", waited)
			} else {
				fmt.Fprintf(out, "draining: %s in flight after %s: %s\n", running.count(factoryRounds), waited, running)
			}
		}
	}
}
