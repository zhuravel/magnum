//go:build linux

package runaway

// thisSystem reads /proc. It gives no memory pressure, so the memory rule is
// off: the PSI reading is the engine's, which this package does not import.
func thisSystem() system { return system{read: procfs{root: "/proc"}} }
