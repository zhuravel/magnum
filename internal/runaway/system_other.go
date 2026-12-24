//go:build !darwin && !linux

package runaway

func thisSystem() system { return system{} }
