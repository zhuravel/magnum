package dblock

import "golang.org/x/sys/unix"

// uptimeClock is the clock of clock, which stands while the machine sleeps.
const uptimeClock = unix.CLOCK_MONOTONIC_RAW
