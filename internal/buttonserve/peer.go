package buttonserve

import (
	"errors"
	"net"
)

// ErrPeer says that the process at the other end is not magnum-slack's user.
var ErrPeer = errors.New("the program on the socket is not magnum-slack")

// ErrNoPeerCheck says that this system does not tell who is at the other end of a socket.
var ErrNoPeerCheck = errors.New("this system does not say who connects to a socket (SO_PEERCRED), so the buttons cannot be served here: it needs Linux")

// PeerCheck is nil when the other end of a connection may use the socket. It runs before anything is read or written.
type PeerCheck func(c *net.UnixConn) error
