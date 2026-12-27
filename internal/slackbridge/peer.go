package slackbridge

import (
	"errors"
	"net"
	"strings"
)

// ErrPeer says that the process that listens on serve's socket is not serve.
var ErrPeer = errors.New("the program on the socket is not magnum buttons serve")

// PeerCheck says who is at the other end of a connection, before anything is written to it or read from it.
type PeerCheck interface {
	// Check is nil when the other end is serve, and an ErrPeer or the system's error when it is not or
	// nobody can tell.
	Check(c *net.UnixConn) error
}

// inUnit says whether a process whose /proc/<pid>/cgroup reads cgroup runs in the systemd system unit. Only
// the unified hierarchy's one line counts, and only a path straight under /system.slice: an account can start
// a user unit of the same name, whose cgroup is under /user.slice.
func inUnit(cgroup, unit string) bool {
	line := strings.TrimSuffix(cgroup, "\n")
	path, ok := strings.CutPrefix(line, "0::")
	own := "/system.slice/" + unit
	return ok && !strings.Contains(path, "\n") && !strings.Contains(path, "/..") && (path == own || strings.HasPrefix(path, own+"/"))
}
