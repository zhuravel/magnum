package rexterm_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
)

// labels are the labels of the fake's sessions.
func (f *fakeRex) labels() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.sessions {
		out = append(out, s.label)
	}
	return out
}

// Destroy takes the backend's session away with every window and block in
// it (bridge T1, F1a: the volume probe's scratch session), by the id the
// backend learned when its Open made it; another session stays. A session
// that is gone is ErrGone, and so is a bound one's.
func TestDestroyTakesTheSessionAwayWithItsBlocks(t *testing.T) {
	ctx := t.Context()
	f := newFakeRex(false)
	reviews := f.backend("magnum-reviews")
	if _, _, err := reviews.Open(ctx, terminal.GroupSpec{Label: "talkable-5"}); err != nil {
		t.Fatal(err)
	}
	probe := f.backend("magnum-volume-probe-c0ffee17")
	_, root, err := probe.Open(ctx, terminal.GroupSpec{Label: "probe"})
	if err != nil {
		t.Fatal(err)
	}
	f.reset()
	if err := probe.Destroy(ctx); err != nil {
		t.Fatalf("Destroy = %v", err)
	}
	if got := f.labels(); !slices.Equal(got, []string{"magnum-reviews"}) {
		t.Fatalf("sessions after Destroy = %v, want magnum-reviews alone", got)
	}
	if got := batchCalls(t, f.runs[0].stdin); got != "session.destroy {}" {
		t.Errorf("Destroy asked %s, want session.destroy of its session alone", got)
	}
	if f.runs[0].args[3] != "-s" || f.runs[0].args[4] == "magnum-volume-probe-c0ffee17" {
		t.Errorf("Destroy ran rex %v, want its session named by the id Open learned", f.runs[0].args)
	}
	if _, err := probe.Get(ctx, root.ID); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("Get of the destroyed session's block = %v, want ErrGone", err)
	}
	if err := probe.Destroy(ctx); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("Destroy of a session that is gone = %v, want ErrGone", err)
	}
	bound := f.bind(t, "magnum-factory")
	f.destroy(bound.Scope)
	if err := f.on(bound).Destroy(ctx); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("Destroy of a bound session that is gone = %v, want ErrGone", err)
	}
}
