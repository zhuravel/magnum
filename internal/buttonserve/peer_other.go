//go:build !linux

package buttonserve

// NewPeerCheck fails here (ErrNoPeerCheck).
func NewPeerCheck(int) (PeerCheck, error) { return nil, ErrNoPeerCheck }
