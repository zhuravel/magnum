package hcterm_test

import (
	"os"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
)

// TestLiveHerdrCoreTerminalsStartAtTheirSize checks on a core session of
// the test's own (MAGNUM_LIVE_HERDR_CORE=1, MAGNUM_LIVE_HERDR_CORE_BIN) that
// a backend given a size starts each terminal at it, as the terminal's shell
// sees it (stty size): Open's and Split's. A backend given none starts it at
// the core's headless size, 200x120 unless hc's config says otherwise
// (bridge T1, F2).
func TestLiveHerdrCoreTerminalsStartAtTheirSize(t *testing.T) {
	if os.Getenv("MAGNUM_LIVE_HERDR_CORE") != "1" {
		t.Skip("set MAGNUM_LIVE_HERDR_CORE=1 and MAGNUM_LIVE_HERDR_CORE_BIN to run against a real herdr-core")
	}
	c := startLiveCore(t) // its terminals' folders under /tmp (c.dir)
	ctx := t.Context()
	sized, err := hcterm.New(terminal.Endpoint{Name: "sized", Socket: c.socket})
	if err != nil {
		t.Fatal(err)
	}
	sized.WithSize(terminal.Size{Cols: 200, Rows: 50})
	plain, err := hcterm.New(terminal.Endpoint{Name: "plain", Socket: c.socket})
	if err != nil {
		t.Fatal(err)
	}
	_, root, err := sized.Open(ctx, terminal.GroupSpec{Label: "example-5", Cwd: c.dir(), Env: c.shellEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	split, err := sized.Split(ctx, root.ID, terminal.PaneSpec{Place: terminal.Below, Cwd: c.dir(), Env: c.shellEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	_, own, err := plain.Open(ctx, terminal.GroupSpec{Label: "example-6", Cwd: c.dir(), Env: c.shellEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		what string
		b    *hcterm.Backend
		id   string
		want string
	}{
		{"Open's terminal", sized, root.ID, "size: 50 200"},
		{"Split's", sized, split.ID, "size: 50 200"},
		{"a terminal of a backend given no size", plain, own.ID, "size: 120 200"},
	} {
		waitPrompt(t, p.b, p.id)
		if err := p.b.Run(ctx, p.id, `stty size | sed 's/^/size: /'`); err != nil {
			t.Fatal(err)
		}
		waitText(t, p.b, p.id, terminal.ReadSpec{Lines: 5}, p.want)
		t.Logf("%s: %s", p.what, p.want)
	}
}
