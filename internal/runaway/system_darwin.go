//go:build darwin

package runaway

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The states of a process in kinfo_proc (<sys/proc.h>).
const (
	statStopped = 4 // SSTOP
	statZombie  = 5 // SZOMB
)

// The kernel's memory pressure level and the one that is normal; warn is 2
// and critical 4.
const (
	pressureOID    = "kern.memorystatus_vm_pressure_level"
	pressureNormal = 1
)

func thisSystem() system {
	mem, _ := unix.SysctlUint64("hw.memsize") // 0: the memory rule is off, which Run logs
	return system{read: sysctls{}, pressure: pressureUp, physical: int64(min(mem, 1<<62))}
}

// pressureUp reads the pressure level with sysctl(3), no command.
func pressureUp() (bool, error) {
	level, err := unix.SysctlUint32(pressureOID)
	return level > pressureNormal, err
}

// sysctls is the Reader on macOS: kern.proc and kern.procargs2.
type sysctls struct{}

// Table reads this user's processes (kern.proc.uid).
func (sysctls) Table() ([]Proc, error) { return kinfo("kern.proc.uid", os.Getuid()) }

// Group reads the members of pgid (kern.proc.pgrp).
func (sysctls) Group(pgid int) ([]Proc, error) { return kinfo("kern.proc.pgrp", pgid) }

func kinfo(name string, arg int) ([]Proc, error) {
	ks, err := unix.SysctlKinfoProcSlice(name, arg)
	if err != nil {
		return nil, err
	}
	out := make([]Proc, 0, len(ks))
	for i := range ks {
		k := &ks[i]
		if k.Proc.P_pid <= 0 {
			continue
		}
		out = append(out, Proc{PID: int(k.Proc.P_pid), PPID: int(k.Eproc.Ppid), PGID: int(k.Eproc.Pgid), UID: int(k.Eproc.Ucred.Uid),
			Start:  k.Proc.P_starttime.Sec*1e6 + int64(k.Proc.P_starttime.Usec),
			Zombie: k.Proc.P_stat == statZombie, Stopped: k.Proc.P_stat == statStopped, Name: unix.ByteSliceToString(k.Proc.P_comm[:])})
	}
	return out, nil
}

// Env reads pid's marker from its argument area (kern.procargs2), which is
// wiped once read.
func (sysctls) Env(pid int) (Env, error) {
	b, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return Env{}, err
	}
	defer clear(b)
	return parseProcargs(b)
}

// proc_pidinfo(pid, PROC_PIDVNODEPATHINFO) as the raw call (<sys/proc_info.h>;
// the C library's wrapper needs cgo): its number, its operation and flavor,
// and the size of struct proc_vnodepathinfo, whose first half is the working
// directory (a vnode_info of 152 bytes, then the path).
const (
	sysProcInfo       = 336 // SYS_PROC_INFO
	callPidInfo       = 2   // PROC_INFO_CALL_PIDINFO
	pidVnodePathInfo  = 9   // PROC_PIDVNODEPATHINFO
	vnodePathInfoSize = 2352
	cwdPathAt         = 152
	maxPathLen        = 1024 // MAXPATHLEN
)

// Cwd asks the kernel for pid's working directory. The kernel looks at the
// directory for the answer, so the call can hang with its volume (bounded).
func (sysctls) Cwd(pid int) (string, error) {
	var b [vnodePathInfoSize]byte
	n, _, errno := unix.Syscall6(sysProcInfo, callPidInfo, uintptr(pid), pidVnodePathInfo, 0, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	switch {
	case errno != 0:
		return "", errno
	case int(n) != len(b):
		return "", fmt.Errorf("the kernel answered %d bytes, not %d", n, len(b))
	}
	path, _, ok := bytes.Cut(b[cwdPathAt:cwdPathAt+maxPathLen], []byte{0})
	if !ok || len(path) == 0 {
		return "", errors.New("the kernel gave no path")
	}
	return string(path), nil
}
