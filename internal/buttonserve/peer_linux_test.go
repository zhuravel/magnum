package buttonserve

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestThePeerCheckGoesByTheKernelsWord(t *testing.T) {
	t.Parallel()
	ln, err := Listen(t.Context(), filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	c, err := new(net.Dialer).DialContext(t.Context(), "unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	got, err := ln.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = got.Close() }()
	for uid, want := range map[int]error{os.Getuid(): nil, os.Getuid() + 1: ErrPeer} {
		check, err := NewPeerCheck(uid)
		if err != nil {
			t.Fatal(err)
		}
		if err := check(got); !errors.Is(err, want) {
			t.Errorf("user id %d: %v, want %v", uid, err, want)
		}
	}
}
