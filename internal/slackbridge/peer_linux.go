package slackbridge

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// systemPeer asks the kernel who listens: SO_PEERCRED gives the user and process id of the process that
// called listen, a pidfd holds that process, and its cgroup names its systemd unit. A pid alone could name
// another process by the time its cgroup is read.
type systemPeer struct {
	uid   int
	in    func(cgroup string) bool
	pidfd func(fd, pid int) (int, error) // nil: the kernel's
}

// NewPeerCheck is the check of the kernel's word for the peer: its user id and its systemd system unit.
func NewPeerCheck(uid int, unit string) (PeerCheck, error) {
	return &systemPeer{uid: uid, in: func(cgroup string) bool { return inUnit(cgroup, unit) }}, nil
}

func peerPidfd(fd, _ int) (int, error) {
	return unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_PEERPIDFD)
}

func (p *systemPeer) Check(c *net.UnixConn) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var inner error
	if err := raw.Control(func(fd uintptr) { inner = p.check(int(fd)) }); err != nil {
		return err
	}
	return inner
}

func (p *systemPeer) check(fd int) error {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return fmt.Errorf("SO_PEERCRED: %w", err)
	}
	if int(cred.Uid) != p.uid {
		return fmt.Errorf("%w: it runs as user id %d", ErrPeer, cred.Uid)
	}
	pid, open := int(cred.Pid), p.pidfd
	if open == nil {
		open = peerPidfd
	}
	pfd, err := open(fd, pid)
	if errors.Is(err, unix.ENOPROTOOPT) { // a kernel before 6.5
		pfd, err = unix.PidfdOpen(pid, 0)
	}
	if err != nil {
		return fmt.Errorf("%w: its process cannot be held: %w", ErrPeer, err)
	}
	defer func() { _ = unix.Close(pfd) }()
	cgroup, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	if err != nil {
		return fmt.Errorf("%w: its cgroup cannot be read: %w", ErrPeer, err)
	}
	// The process the pidfd holds still has this pid, so the cgroup was its own.
	if held, err := pidOf(pfd); err != nil || held != pid {
		return fmt.Errorf("%w: its process ended", ErrPeer)
	}
	if !p.in(string(cgroup)) {
		return fmt.Errorf("%w: it runs outside the configured unit", ErrPeer)
	}
	return nil
}

// pidOf reads the pid a pidfd holds: -1 once the process is gone.
func pidOf(pfd int) (int, error) {
	b, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(pfd))
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "Pid:"); ok {
			return strconv.Atoi(strings.TrimSpace(v))
		}
	}
	return 0, errors.New("no pid in the pidfd's information")
}
