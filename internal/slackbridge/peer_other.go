//go:build !linux

package slackbridge

import (
	"fmt"
	"runtime"
)

// NewPeerCheck fails here: the check needs Linux's cgroups and systemd.
func NewPeerCheck(int, string) (PeerCheck, error) {
	return nil, fmt.Errorf("%w: magnum-slack runs on Linux only, not on %s", ErrConfig, runtime.GOOS)
}
