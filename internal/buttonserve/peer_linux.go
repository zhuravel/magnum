package buttonserve

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// NewPeerCheck takes connections of user id uid alone, by the kernel's word (SO_PEERCRED: the process that connected).
func NewPeerCheck(uid int) (PeerCheck, error) {
	return func(c *net.UnixConn) error {
		raw, err := c.SyscallConn()
		if err != nil {
			return err
		}
		var cred *unix.Ucred
		var inner error
		if err := raw.Control(func(fd uintptr) { cred, inner = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil {
			return err
		}
		if inner != nil {
			return fmt.Errorf("SO_PEERCRED: %w", inner)
		}
		if int(cred.Uid) != uid {
			return fmt.Errorf("%w: it runs as user id %d", ErrPeer, cred.Uid)
		}
		return nil
	}, nil
}
