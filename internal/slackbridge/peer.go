package slackbridge

import (
	"errors"
	"net"
)

// ErrPeer says that the process that listens on serve's socket is not serve.
var ErrPeer = errors.New("the program on the socket is not magnum buttons serve")

// PeerCheck says who is at the other end of a connection, before anything is written to it or read from it.
type PeerCheck interface {
	// Check is nil when the other end is serve, and an ErrPeer or the system's error when it is not or
	// nobody can tell.
	Check(c *net.UnixConn) error
}

// isCgroup says whether /proc/<pid>/cgroup, which reads text, names exactly the cgroup want: the one line of the
// unified hierarchy and nothing else, so no child of it, no longer name and no deleted one.
func isCgroup(text, want string) bool { return text == "0::"+want+"\n" }
