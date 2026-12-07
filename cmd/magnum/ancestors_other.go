//go:build !darwin && !linux

package main

import "errors"

// parentOf reads no parent on this system: an event names the hook's own
// parent alone, which is the hook script's shell, never the agent, so it
// proves no agent.
func parentOf(int) (int, error) {
	return 0, errors.New("magnum reads a process's parent on macOS and Linux alone")
}
