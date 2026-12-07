package hcterm_test

import (
	"reflect"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
)

// sizeOf is the size terminal addr started at.
func (f *fakeCore) sizeOf(addr string) terminal.Size {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t := f.find(addr); t != nil {
		return terminal.Size{Cols: t.cols, Rows: t.rows}
	}
	return terminal.Size{}
}

// Every terminal a backend given a size starts has that size ([herdr_core]
// size, 200x50 by default; bridge T1, F2): terminal.run's size, its initial
// size before the shell starts, for Open's and Split's alike. A backend given
// no size sends none, and the core starts the terminal at its configured
// headless size (200x120 by default).
func TestNewTerminalsStartAtTheSizeTheBackendIsGiven(t *testing.T) {
	ctx := t.Context()
	f := newFakeCore(t)
	size := terminal.Size{Cols: 200, Rows: 50}
	b := f.backend("reviews").WithSize(size)
	if b.Size() != size {
		t.Fatalf("Size() = %+v, want %+v", b.Size(), size)
	}
	_, root, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5"})
	if err != nil {
		t.Fatal(err)
	}
	split, err := b.Split(ctx, root.ID, terminal.PaneSpec{Place: terminal.Below})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"cols": float64(200), "rows": float64(50)}
	runs := 0
	for _, r := range f.requests() {
		if r.Method != "terminal.run" {
			continue
		}
		runs++
		if got := r.Params["size"]; !reflect.DeepEqual(got, want) {
			t.Errorf("terminal.run's size = %v, want %v", got, want)
		}
	}
	if runs != 2 {
		t.Fatalf("%d terminal.run requests, want Open's and Split's", runs)
	}
	for _, id := range []string{root.ID, split.ID} {
		if got := f.sizeOf(id); got != size {
			t.Errorf("%s started at %+v, want %+v", id, got, size)
		}
	}

	plain := f.backend("factory")
	if plain.Size() != (terminal.Size{}) {
		t.Fatalf("a backend given no size has %+v", plain.Size())
	}
	f.clearRequests()
	_, p, err := plain.Open(ctx, terminal.GroupSpec{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range f.requests() {
		if _, ok := r.Params["size"]; ok && r.Method == "terminal.run" {
			t.Errorf("terminal.run of a backend given no size sent size %v", r.Params["size"])
		}
	}
	if got := f.sizeOf(p.ID); got != (terminal.Size{Cols: 200, Rows: 120}) {
		t.Errorf("a terminal of a backend given no size started at %+v, want the core's own 200x120", got)
	}
}
