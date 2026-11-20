package factory

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// freedEvent reports whether a daemon's scratch event says path's removal
// ended.
func (r *reviewRig) freedEvent(path string) bool {
	r.t.Helper()
	for _, ev := range r.events(0, scratchEvent) {
		if strings.Contains(ev.Text, path+": ") && strings.Contains(ev.Text, "freed") {
			return true
		}
	}
	return false
}

// The factory's sweep stops with the daemon in the middle of its walk: a
// stop that comes during a removal lets that removal end, with its end
// event written past the stop, and the sweep begins no removal more,
// neither in the same local round's report folder nor in the next round's,
// and reads no round's report folder more.
func TestAStopDuringTheFactorysSweepsRemovalEndsItAndBeginsNoOther(t *testing.T) {
	storetest.Parallel(t)
	t.Run("in one local round", func(t *testing.T) {
		r := newReviewRig(t, result())
		round := filepath.Join(r.layout.FactoryTaskDir(7), "local-review", "1-local-aaaaaa")
		head := filepath.Join(round, "reviews", "example", "shop", "900001", "abc1234def56")
		first, second := filepath.Join(head, "own-a"), filepath.Join(head, "own-b")
		sparseAt(t, filepath.Join(first, "pack.bin"), 20<<20)
		sparseAt(t, filepath.Join(second, "pack.bin"), 20<<20)
		ageTree(t, round, r.e.now().Add(-2*time.Hour))
		ctx, stop := context.WithCancel(r.ctx)
		defer stop()
		r.e.scratchSeen = func(st scratch.Step) {
			if st.Phase == scratch.PhaseBegin {
				stop() // the daemon stops during the first removal
			}
		}
		r.e.sweepLocalReports(ctx, r.e.now())
		if present(first) || !r.freedEvent(first) {
			t.Fatalf("the removal under way: its folder there %v, its end event written %v; want it ended and said",
				present(first), r.freedEvent(first))
		}
		if !present(second) {
			t.Fatal("a sweep whose daemon stopped began the report folder's next removal")
		}
	})
	t.Run("across local rounds", func(t *testing.T) {
		r := newReviewRig(t, result())
		var logs syncBuffer
		r.e.log = slog.New(slog.NewTextHandler(&logs, nil))
		first := r.endedLocalRound(7, "aaaaaa")
		unread := filepath.Dir(r.endedLocalRound(8, "bbbbbb"))
		second := r.endedLocalRound(9, "cccccc")
		if err := os.Chmod(unread, 0); err != nil { // a report folder whose read the log would show
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(unread, 0o700) })
		ctx, stop := context.WithCancel(r.ctx)
		defer stop()
		r.e.scratchSeen = func(st scratch.Step) {
			if st.Phase == scratch.PhaseBegin {
				stop()
			}
		}
		r.e.sweepLocalReports(ctx, r.e.now())
		if present(first) || !r.freedEvent(first) {
			t.Fatalf("the removal under way: its folder there %v, its end event written %v; want it ended and said",
				present(first), r.freedEvent(first))
		}
		if !present(second) {
			t.Fatal("a sweep whose daemon stopped began a removal in the next local rounds")
		}
		if os.Geteuid() != 0 && strings.Contains(logs.String(), unread) {
			t.Fatalf("a sweep whose daemon stopped went on to read the next local round's report folder:\n%s", logs.String())
		}
	})
}
