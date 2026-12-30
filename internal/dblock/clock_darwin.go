package dblock

import "golang.org/x/sys/unix"

// uptimeClock is the clock of clock: macOS's CLOCK_MONOTONIC_RAW goes on
// while the Mac sleeps, this one stands.
const uptimeClock = unix.CLOCK_UPTIME_RAW
