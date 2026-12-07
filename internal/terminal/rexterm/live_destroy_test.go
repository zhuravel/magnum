package rexterm_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// TestLiveRexDestroyTakesTheSessionAway checks on a Rex server of the
// test's own (MAGNUM_LIVE_REX=1, MAGNUM_LIVE_REX_BIN) that Destroy takes
// away the session Open made, its shell included, and leaves another; a
// second Destroy is ErrGone (bridge T1, F1a: the volume probe's scratch
// session). Its panes start in a folder of t.TempDir(): run it with TMPDIR
// under /tmp, never on a volume of its own.
func TestLiveRexDestroyTakesTheSessionAway(t *testing.T) {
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
	keep, err := rexterm.New(bin, terminal.Endpoint{Name: "magnum-live-keep", Socket: srv.socket()})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := keep.Open(ctx, terminal.GroupSpec{Label: "magnum-live-g1", Cwd: dir}); err != nil {
		t.Fatal(err)
	}
	scratch, err := rexterm.New(bin, terminal.Endpoint{Name: "magnum-live-scratch", Socket: srv.socket()})
	if err != nil {
		t.Fatal(err)
	}
	_, root, err := scratch.Open(ctx, terminal.GroupSpec{Label: "magnum-live-g2", Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	l := &live{t: t, b: scratch, srv: srv}
	l.waitFor("the scratch shell's prompt", func() bool { return l.read(root.ID, terminal.ReadSpec{}).Text != "" })
	if err := scratch.Destroy(ctx); err != nil {
		t.Fatalf("Destroy = %v", err)
	}
	var labels []string
	for _, s := range srv.sessions(t) {
		labels = append(labels, s.Label)
	}
	if !slices.Equal(labels, []string{"magnum-live-keep"}) {
		t.Fatalf("sessions after Destroy: %v, want magnum-live-keep alone", labels)
	}
	if err := scratch.Destroy(ctx); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("a second Destroy = %v, want ErrGone", err)
	}
	t.Logf("Destroy took magnum-live-scratch away; sessions left: %v", labels)
}
