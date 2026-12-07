package rexterm_test

import (
	"os"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// TestLiveRexBlocksStartAtTheirSize checks on a Rex server of the test's
// own (MAGNUM_LIVE_REX=1, MAGNUM_LIVE_REX_BIN) that a backend given a size
// starts each block at it, as the block's shell sees it (stty size): the
// first window of the session Open makes, a new window and a split. A
// backend given none starts its block at Rex's own 80x24 (bridge T1, F2).
// Its panes start in a folder of t.TempDir(): run it with TMPDIR under
// /tmp, never on a volume of its own.
func TestLiveRexBlocksStartAtTheirSize(t *testing.T) {
	if os.Getenv("MAGNUM_LIVE_REX") != "1" {
		t.Skip("set MAGNUM_LIVE_REX=1 and MAGNUM_LIVE_REX_BIN to the rex binary to run against a Rex server of the test's own")
	}
	bin := os.Getenv("MAGNUM_LIVE_REX_BIN")
	if bin == "" {
		t.Fatal("MAGNUM_LIVE_REX_BIN names no rex binary")
	}
	dir := t.TempDir()
	if strings.HasPrefix(dir, "/Volumes/") {
		t.Fatalf("the panes' folder %s is on a volume of its own: run the test with TMPDIR under /tmp", dir)
	}
	srv := startLiveServer(t, bin)
	ctx := t.Context()
	sized, err := rexterm.New(bin, terminal.Endpoint{Name: "magnum-live-sized", Socket: srv.socket()})
	if err != nil {
		t.Fatal(err)
	}
	sized.WithSize(terminal.Size{Cols: 200, Rows: 50})
	plain, err := rexterm.New(bin, terminal.Endpoint{Name: "magnum-live-plain", Socket: srv.socket()})
	if err != nil {
		t.Fatal(err)
	}
	_, first, err := sized.Open(ctx, terminal.GroupSpec{Label: "magnum-live-g1", Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := sized.Open(ctx, terminal.GroupSpec{Label: "magnum-live-g2", Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	split, err := sized.Split(ctx, first.ID, terminal.PaneSpec{Place: terminal.Below, Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	_, own, err := plain.Open(ctx, terminal.GroupSpec{Label: "magnum-live-g3", Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	l := &live{t: t, srv: srv}
	for _, p := range []struct {
		what string
		b    *rexterm.Backend
		id   string
		want string
	}{
		{"the session's first block", sized, first.ID, "size: 50 200"},
		{"a new window's", sized, second.ID, "size: 50 200"},
		{"a split", sized, split.ID, "size: 50 200"},
		{"a block of a backend given no size", plain, own.ID, "size: 24 80"},
	} {
		l.b = p.b
		l.waitFor(p.what+"'s prompt", func() bool { return l.read(p.id, terminal.ReadSpec{}).Text != "" })
		l.must("Run", p.b.Run(ctx, p.id, `stty size | sed 's/^/size: /'`))
		l.shows(p.id, p.want)
		t.Logf("%s: %s", p.what, p.want)
	}
}
