package runaway

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// freezeTries and freezePoll bound the wait for the members to freeze (a
	// process in a disk wait freezes only when it ends): 1 s.
	freezeTries = 10
	freezePoll  = 100 * time.Millisecond
	// proofRounds bounds the reads of the frozen group until one shows no
	// member that was not proven.
	proofRounds = 5
	// proofTimeout bounds one proof, also of a frozen group. It is long: a
	// read of a process that was swapped out waits for the disk, and a
	// runaway of thousands on a thrashing machine is what the guard is for.
	proofTimeout = 60 * time.Second
	// killTries and killPoll bound the KILLs: 3 s.
	killTries = 10
	killPoll  = 300 * time.Millisecond
)

// stop freezes m's group, proves it again while it is frozen, and only then
// kills it; rec gets what was sent, killed and left. A frozen process runs
// none of its own code, so it does not end or start another by itself; a
// kill from outside or the kernel can still end it, which is why every KILL
// after the first looks at the members again (finish). A group's id is not
// used again while a member lives, and verify wants a frozen member of the
// match that holds it. Whatever ends stop before its first KILL, a panic and
// the end of ctx included, thaws the group. All of it is bounded.
//
// The group is read once more before the STOP: the proof may have taken a
// minute, in which it can end, its id go to another, or its peak pass
// (match.still).
func (g *Guard) stop(ctx context.Context, m match, own Env, rec *Record) (err error) {
	if gr, err := g.members(m.pgid); err != nil {
		return err
	} else if err := g.still(m, gr); err != nil {
		return err
	}
	if err := g.signal(m.pgid, syscall.SIGSTOP, rec); err != nil {
		return err
	}
	defer func() {
		if slices.Contains(rec.Signals, killName) {
			return
		}
		if cerr := g.signal(m.pgid, syscall.SIGCONT, rec); cerr != nil && !errors.Is(cerr, errGone) {
			err = errors.Join(err, fmt.Errorf("the group may still be frozen: %w", cerr))
		}
	}()
	if err := g.freeze(ctx, m.pgid); err != nil {
		return err
	}
	v, err := bounded(ctx, g, func(ctx context.Context, found func(error)) (verified, error) {
		return g.verify(ctx, m, own.Folder, found)
	})
	if err != nil {
		return err
	}
	rec.Accepted = v.accepted
	if err := g.signal(m.pgid, syscall.SIGKILL, rec); err != nil {
		return err
	}
	rec.Left = len(v.members) // what a panic from here on would record
	left, strangers := g.finish(m.pgid, v.members)
	rec.Left, rec.Killed = left, max(len(v.members)-left, 0)
	if strangers > 0 {
		rec.Why = fmt.Sprintf("the group then held %s that no proof covers; no further KILL was sent", plural(strangers))
	}
	return nil
}

// still is nil when gr, m's group read again, is still the group that
// matched and over the limit that it matched. errUnder: it is no more, and
// the next samples judge it anew. The memory rule asks for the pressure
// again and adds up, by the reading that matched, what the members that are
// still there held: a new reading would take a command. That sum leaves out
// what they grew or gave back since and any new member, so it can miss a
// stop, which the next readings make up for.
func (g *Guard) still(m match, gr *group) error {
	matched := identsOf(m.live)
	var same int
	var memory int64
	for _, p := range gr.live {
		if matched[p.ident()] {
			same++
			memory += m.rss[p.PID]
		}
	}
	if same == 0 {
		return errGone
	}
	if m.rule == RuleCount {
		if len(gr.live) < g.procs {
			return errUnder
		}
		return nil
	}
	if up, err := g.pressure(); err != nil || !up || memory < g.memoryLimit() {
		return errUnder
	}
	return nil
}

func plural(n int) string {
	if n == 1 {
		return "1 process"
	}
	return fmt.Sprintf("%d processes", n)
}

var (
	// errSlow is a proof that a read held up, errEnding one the daemon's stop
	// cut short.
	errSlow   = errors.New("the proof did not finish in time")
	errEnding = errors.New("the daemon stopped before the proof ended")
	// errUnder is a group that is no longer over the limit it matched.
	errUnder = errors.New("no longer over the limit")
)

// bounded runs a proof, f, on a goroutine of its own and waits for it at most
// proofTimeout, or until ctx ends. A read of a process's working directory
// makes the kernel look at that directory, so on a volume that hangs it does
// not return: the guard goes on without its answer, and a frozen group is
// thawed. f ends at its next member once its context ended; while it is
// still stuck the guard starts no other proof (stuck). A refusal that f
// found before its time ran out is in the error beside errSlow. A panic in f
// is the caller's.
func bounded[T any](ctx context.Context, g *Guard, f func(ctx context.Context, found func(error)) (T, error)) (T, error) {
	type answer struct {
		v        T
		err      error
		panicked any // with f's stack
	}
	within, cancel := context.WithTimeout(ctx, proofTimeout)
	defer cancel()
	done, ended := make(chan answer, 1), make(chan struct{})
	var refusal atomic.Pointer[error] // f may still run when this returns
	go func() {
		defer close(ended)
		var a answer
		defer func() {
			if r := recover(); r != nil {
				a.panicked = fmt.Sprintf("%v\n%s", r, debug.Stack())
			}
			done <- a
		}()
		a.v, a.err = f(within, func(err error) { refusal.CompareAndSwap(nil, &err) })
	}()
	var a answer
	select {
	case a = <-done:
	case <-within.Done():
		g.helper = ended
		a.err = within.Err()
	}
	switch {
	case a.panicked != nil:
		panic(a.panicked)
	case a.err != nil && ctx.Err() != nil:
		a.err = errEnding
	case errors.Is(a.err, context.DeadlineExceeded):
		a.err = errSlow
		if r := refusal.Load(); r != nil {
			a.err = fmt.Errorf("%w; and %w", *r, errSlow)
		}
	}
	return a.v, a.err
}

// stuck reports whether the reads of a proof that ran out of time have still
// not returned.
func (g *Guard) stuck() bool {
	if g.helper == nil {
		return false
	}
	select {
	case <-g.helper:
		g.helper = nil
		return false
	default:
		return true
	}
}

// signal sends sig to pgid through the signaler and notes it in rec; a group
// that is not there is errGone, and so is one of zombies alone, for which
// macOS says EPERM.
func (g *Guard) signal(pgid int, sig syscall.Signal, rec *Record) error {
	err := g.sig.group(pgid, sig)
	if err == nil {
		rec.Signals = append(rec.Signals, signalName(sig))
		return nil
	}
	if !errors.Is(err, ErrRefused) {
		if errors.Is(err, syscall.ESRCH) {
			return errGone
		}
		if _, merr := g.members(pgid); errors.Is(err, syscall.EPERM) && errors.Is(merr, errGone) {
			return errGone
		}
	}
	return fmt.Errorf("%s was not sent: %w", signalName(sig), err)
}

// freeze waits until every live member is stopped, sending SIGSTOP again to
// a group with one that is not (a child forked while the first went out).
// Members that are still not stopped at the end are left to verify.
func (g *Guard) freeze(ctx context.Context, pgid int) error {
	for range freezeTries {
		if ctx.Err() != nil {
			return errEnding
		}
		gr, err := g.members(pgid)
		if err != nil {
			return err
		}
		running := false
		for _, p := range gr.live {
			running = running || !p.Stopped
		}
		if !running {
			return nil
		}
		if err := g.sig.group(pgid, syscall.SIGSTOP); err != nil {
			return fmt.Errorf("STOP was not sent again: %w", err)
		}
		time.Sleep(freezePoll)
	}
	return nil
}

// members is pgid's group as it is now, errGone without a live member.
func (g *Guard) members(pgid int) (*group, error) {
	ms, err := g.read.Group(pgid)
	if err != nil {
		return nil, fmt.Errorf("the group cannot be read: %w", err)
	}
	gr := groupsOf(ms)[pgid]
	if gr == nil {
		return nil, errGone
	}
	return gr, nil
}

// verified is what verify proved: the proof and the members it covers.
type verified struct {
	proof
	members map[ident]bool
}

// verify proves the frozen group again: a member of the match is still there
// and frozen (it holds the group's id), so are at least half as many, and
// the whole proof (prove) holds with the same folder. It reads the group
// until a read shows no member that was not read before, so the KILL that
// follows hits members of that proof only.
func (g *Guard) verify(ctx context.Context, m match, folder string, found func(error)) (verified, error) {
	matched := identsOf(m.live)
	known := map[ident]facts{}
	for range proofRounds {
		gr, err := g.members(m.pgid)
		if err != nil {
			return verified{}, err
		}
		same := slices.DeleteFunc(slices.Clone(gr.live), func(p Proc) bool { return !matched[p.ident()] })
		switch {
		case len(same) == 0:
			return verified{}, errors.New("no process of the frozen group is one that was seen before")
		case !slices.ContainsFunc(same, func(p Proc) bool { return p.Stopped }):
			return verified{}, errors.New("the group did not freeze")
		case len(gr.live)*2 < len(m.live):
			return verified{}, fmt.Errorf("the group shrank from %d to %d processes by itself", len(m.live), len(gr.live))
		}
		fresh := slices.ContainsFunc(gr.live, func(p Proc) bool { _, ok := known[p.ident()]; return !ok })
		pr, err := g.prove(ctx, gr.live, folder, known, found)
		switch {
		case errors.Is(err, errGone): // they ended: look again
		case ctx.Err() != nil:
			return verified{}, ctx.Err()
		case err != nil:
			return verified{}, fmt.Errorf("the frozen group: %w", err)
		case !fresh:
			return verified{pr, identsOf(gr.live)}, nil
		}
	}
	return verified{}, errors.New("the frozen group kept getting new processes")
}

func identsOf(ps []Proc) map[ident]bool {
	out := make(map[ident]bool, len(ps))
	for _, p := range ps {
		out[p.ident()] = true
	}
	return out
}

// finish sends the KILL again while members of proven remain, and returns
// how many do. Once the group holds a process that proven does not name it
// sends nothing more and returns how many (strangers): the first KILL may
// have ended the group and freed its id.
func (g *Guard) finish(pgid int, proven map[ident]bool) (left, strangers int) {
	left = len(proven) // what is said when no read of the group works
	for try := range killTries {
		time.Sleep(killPoll)
		gr, err := g.members(pgid)
		switch {
		case errors.Is(err, errGone):
			return 0, 0
		case err != nil:
			continue
		}
		left = 0
		for _, p := range gr.live {
			if proven[p.ident()] {
				left++
			}
		}
		if strangers = len(gr.live) - left; strangers > 0 {
			return left, strangers
		}
		if try < killTries-1 {
			_ = g.sig.group(pgid, syscall.SIGKILL) // the next read says whether it worked
		}
	}
	return left, 0
}

// killName and stopName are the signals as a Record lists them.
const (
	killName = "KILL"
	stopName = "STOP"
)

// signalName names the signals the guard sends.
func signalName(sig syscall.Signal) string {
	switch sig {
	case syscall.SIGSTOP:
		return stopName
	case syscall.SIGCONT:
		return "CONT"
	case syscall.SIGKILL:
		return killName
	}
	return sig.String()
}
