package runaway

import (
	"errors"
	"fmt"
	"syscall"
)

// ErrRefused is a signal the guard never sends, whatever was decided above.
var ErrRefused = errors.New("refused")

// signaler is the one place of the package that signals. It takes process
// groups alone and checks each call for itself: nothing it is told by the
// proof is trusted here.
type signaler struct {
	kill    func(pid int, sig syscall.Signal) error // syscall.Kill
	pgidOf  func(pid int) (int, error)              // syscall.Getpgid
	members func(pgid int) ([]Proc, error)          // Reader.Group
	self    int
	parent  func() int // os.Getppid: it changes when the parent ends
	uid     int
}

// group sends sig to process group pgid. It refuses group 1 and below (kill
// of -1 signals every process of the user, of 0 the caller's own group), a
// group that is or holds this process, its parent or pid 1, and, but for a
// SIGCONT, which only ever undoes a freeze, a group with a live member of
// another user or whose members cannot be read.
func (s signaler) group(pgid int, sig syscall.Signal) error {
	if pgid <= 1 {
		return fmt.Errorf("%w: process group %d", ErrRefused, pgid)
	}
	for _, p := range []struct {
		pid int
		who string
	}{{s.self, "the daemon"}, {s.parent(), "the daemon's parent"}, {1, "pid 1"}} {
		if p.pid == pgid {
			return fmt.Errorf("%w: process group %d is %s's", ErrRefused, pgid, p.who)
		}
		switch g, err := s.pgidOf(p.pid); {
		case errors.Is(err, syscall.ESRCH) && p.pid != s.self: // the parent ended meanwhile: it is in no group
		case err != nil:
			return fmt.Errorf("%w: the group of %s cannot be read: %w", ErrRefused, p.who, err)
		case g == pgid:
			return fmt.Errorf("%w: process group %d is %s's", ErrRefused, pgid, p.who)
		}
	}
	if sig != syscall.SIGCONT {
		ms, err := s.members(pgid)
		if err != nil {
			return fmt.Errorf("%w: the members of process group %d cannot be read: %w", ErrRefused, pgid, err)
		}
		for _, m := range ms {
			switch {
			case m.PID <= 1 || m.PID == s.self || m.PID == s.parent():
				return fmt.Errorf("%w: process group %d holds pid %d", ErrRefused, pgid, m.PID)
			case !m.Zombie && m.UID != s.uid:
				return fmt.Errorf("%w: process group %d holds another user's process", ErrRefused, pgid)
			}
		}
	}
	return s.kill(-pgid, sig)
}
