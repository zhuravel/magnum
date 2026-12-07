package main

import "golang.org/x/sys/unix"

// parentOf is pid's parent, from the kernel's process table (sysctl
// kern.proc.pid, which the standard library does not reach): no fork, no
// exec, a few microseconds. A pid no process has is an error.
func parentOf(pid int) (int, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}
	return int(kp.Eproc.Ppid), nil
}
