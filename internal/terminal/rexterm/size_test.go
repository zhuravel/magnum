package rexterm_test

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
)

// sizeOf is the size block id started at, and whether the fake has it.
func (f *fakeRex) sizeOf(id string) (terminal.Size, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.sessions {
		if w, i := find(s, id); i >= 0 {
			return terminal.Size{Cols: w.blocks[i].cols, Rows: w.blocks[i].rows}, true
		}
	}
	return terminal.Size{}, false
}

// Every block a backend given a size makes starts at that size ([rex] size,
// 200x50 by default; bridge T1, F2), as the shell flavor's starting size:
// the first window of a session Open makes, a new window and a split. Rex
// starts a block with no size at 80x24, and no client resizes a block that
// no one views: in the S13 trial on Rex, Claude Code's dialogs scrolled in
// 24 rows. A backend given no size sends none.
func TestNewBlocksStartAtTheSizeTheBackendIsGiven(t *testing.T) {
	ctx := t.Context()
	f := newFakeRex(false)
	size := terminal.Size{Cols: 200, Rows: 50}
	b := f.backend("magnum-reviews").WithSize(size)
	if b.Size() != size {
		t.Fatalf("Size() = %+v, want %+v", b.Size(), size)
	}
	_, first, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5"}) // the session is made with it
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-6", Cwd: "/tmp/talkable"})
	if err != nil {
		t.Fatal(err)
	}
	f.reset()
	split, err := b.Split(ctx, first.ID, terminal.PaneSpec{Place: terminal.Below})
	if err != nil {
		t.Fatal(err)
	}
	if got := batchCalls(t, f.runs[0].stdin); !strings.Contains(got, `"layout":{"block":{"flavor":"com.superlogical.terminal.shell","options":{"size":{"columns":200,"rows":50}}}}`) {
		t.Errorf("Split asked\n%s\nwant the shell's size in its options and nothing else", got)
	}
	for _, p := range []struct{ what, id string }{{"the session's first block", first.ID}, {"a new window's", second.ID}, {"a split", split.ID}} {
		if got, ok := f.sizeOf(p.id); !ok || got != size {
			t.Errorf("%s started at %+v (found %v), want %+v", p.what, got, ok, size)
		}
	}

	plain := f.backend("magnum-factory")
	if plain.Size() != (terminal.Size{}) {
		t.Fatalf("a backend given no size has %+v", plain.Size())
	}
	f.reset()
	_, p, err := plain.Open(ctx, terminal.GroupSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if got := batchCalls(t, f.runs[0].stdin); strings.Contains(got, `"size"`) || strings.Contains(got, `"options"`) {
		t.Errorf("Open of a backend given no size asked\n%s\nwant no options", got)
	}
	if got, _ := f.sizeOf(p.ID); got != (terminal.Size{Cols: 80, Rows: 24}) {
		t.Errorf("a block of a backend given no size started at %+v, want Rex's own 80x24", got)
	}
}
