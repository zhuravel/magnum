//go:build darwin

package stall

import "syscall"

// The flags of getfsstat(2) and statfs(2) on macOS (<sys/mount.h>), which
// the syscall package does not name.
const (
	mntNoWait = 2          // MNT_NOWAIT: the kernel's cached list, no file system asked
	mntRootFS = 0x00004000 // MNT_ROOTFS: the root file system
)

// systemMounts lists the mounted file systems with getfsstat(2) and
// MNT_NOWAIT: the kernel's own list, read without asking any file system
// (no open, and no wait for a volume that does not answer).
func systemMounts() ([]Mount, error) {
	n, err := syscall.Getfsstat(nil, mntNoWait)
	if err != nil {
		return nil, err
	}
	buf := make([]syscall.Statfs_t, n+8) // room for a volume mounted between the two calls
	n, err = syscall.Getfsstat(buf, mntNoWait)
	if err != nil {
		return nil, err
	}
	out := make([]Mount, 0, n)
	for _, s := range buf[:n] {
		dir := cString(s.Mntonname[:])
		out = append(out, Mount{Dir: dir, Boot: s.Flags&mntRootFS != 0 || bootDir(dir)})
	}
	return out, nil
}

// cString is a NUL-terminated C string.
func cString(b []int8) string {
	s := make([]byte, 0, len(b))
	for _, c := range b {
		if c == 0 {
			break
		}
		s = append(s, byte(c)) //nolint:gosec // G115: a C char's bits as they are: a path's UTF-8 bytes
	}
	return string(s)
}
