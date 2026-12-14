//go:build linux

package app

import (
	"os"
	"strconv"
	"syscall"
	"testing"
	"unsafe"
)

// openPTY opens a pseudo-terminal pair the way posix_openpt, unlockpt and
// ptsname do on Linux (TIOCSPTLCK, TIOCGPTN on /dev/ptmx; tty_darwin_test.go:
// on macOS).
func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal available: %v", err)
	}
	ioctl := func(req uintptr, arg unsafe.Pointer) syscall.Errno {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), req, uintptr(arg))
		return errno
	}
	var unlock int32
	if e := ioctl(syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); e != 0 {
		m.Close()
		t.Skipf("unlockpt: %v", e)
	}
	var n uint32
	if e := ioctl(syscall.TIOCGPTN, unsafe.Pointer(&n)); e != 0 {
		m.Close()
		t.Skipf("ptsname: %v", e)
	}
	name := "/dev/pts/" + strconv.FormatUint(uint64(n), 10)
	s, err := os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		m.Close()
		t.Skipf("open %s: %v", name, err)
	}
	t.Cleanup(func() { s.Close(); m.Close() })
	return m, s
}
