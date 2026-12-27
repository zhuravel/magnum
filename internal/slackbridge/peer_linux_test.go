package slackbridge

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// connected gives a connection whose other end this very process listens on.
func connected(t *testing.T) *net.UnixConn {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(t.Context(), "unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	c, err := new(net.Dialer).DialContext(t.Context(), "unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c.(*net.UnixConn)
}

func TestTheSystemPeerCheckReadsTheKernelsWordForThePeer(t *testing.T) {
	t.Parallel()
	c, uid := connected(t), os.Getuid()
	own := &systemPeer{uid: uid, in: func(string) bool { return true }}
	if err := own.Check(c); err != nil {
		t.Errorf("this process as itself: %v", err)
	}
	if err := (&systemPeer{uid: uid + 1, in: own.in}).Check(c); !errors.Is(err, ErrPeer) {
		t.Errorf("another uid: %v", err)
	}
	p, err := NewPeerCheck(uid, "/system.slice/magnum-buttons.service")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Check(c); !errors.Is(err, ErrPeer) {
		t.Errorf("a process outside the cgroup: %v", err)
	}
	fallback := &systemPeer{uid: uid, in: own.in, pidfd: func(int, int) (int, error) { return 0, unix.ENOPROTOOPT }}
	if err := fallback.Check(c); err != nil {
		t.Errorf("a kernel without SO_PEERPIDFD: %v", err)
	}
	wrong := &systemPeer{uid: uid, in: own.in, pidfd: func(int, int) (int, error) { return unix.PidfdOpen(1, 0) }}
	if err := wrong.Check(c); !errors.Is(err, ErrPeer) {
		t.Errorf("a pid that is not the pidfd's: %v", err)
	}
}
