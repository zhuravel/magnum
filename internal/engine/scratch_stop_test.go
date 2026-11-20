package engine

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// freed reports whether a scratch.ok event names path's removal.
func (h *harness) freed(subject, path string) bool {
	h.t.Helper()
	evs, err := h.st.EventsBySubject(h.ctx, subject, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Kind == agents.EventScratchOK && strings.Contains(ev.Message, path+": ") {
			return true
		}
	}
	return false
}

// The sweep stops with the daemon in the middle of its walk: a stop that
// comes during a removal lets that removal end, with its end event written
// past the stop, and the sweep begins no removal more, neither in the same
// report folder nor in the next, and reads no report folder more.
func TestAStopDuringTheSweepsRemovalEndsItAndBeginsNoOther(t *testing.T) {
	storetest.Parallel(t)
	t.Run("in one report folder", func(t *testing.T) {
		h := newHarness(t)
		dir := h.layout.ReviewDir("talkable", "talkable", 2, "abc1234def56")
		first, second := filepath.Join(dir, "own-a"), filepath.Join(dir, "own-b")
		sparseFile(t, filepath.Join(first, "pack.bin"), 20<<20)
		sparseFile(t, filepath.Join(second, "pack.bin"), 20<<20)
		old := h.clock.Now().Add(-2 * time.Hour)
		if err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, _ error) error { return os.Chtimes(p, old, old) }); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(h.ctx)
		defer stop()
		h.e.scratchSeen = func(st scratch.Step) {
			if st.Phase == scratch.PhaseBegin {
				stop() // the daemon stops during the first removal
			}
		}
		h.e.sweepReportFolders(ctx, h.clock.Now())
		if there(first) || !h.freed("pr:talkable/talkable#2", first) {
			t.Fatalf("the removal under way: its folder there %v, its end event written %v; want it ended and said",
				there(first), h.freed("pr:talkable/talkable#2", first))
		}
		if !there(second) {
			t.Fatal("a sweep whose daemon stopped began the report folder's next removal")
		}
	})
	t.Run("across report folders", func(t *testing.T) {
		h := newHarness(t)
		var logs syncBuffer
		h.e.log = slog.New(slog.NewTextHandler(&logs, nil))
		first := h.endedRound(2, "abc1234def56")
		unread := filepath.Dir(h.endedRound(3, "0123456789ab"))
		second := h.endedRound(4, "fed4321cba65")
		if err := os.Chmod(unread, 0); err != nil { // a report folder whose read the log would show
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(unread, 0o700) })
		ctx, stop := context.WithCancel(h.ctx)
		defer stop()
		h.e.scratchSeen = func(st scratch.Step) {
			if st.Phase == scratch.PhaseBegin {
				stop()
			}
		}
		h.e.sweepReportFolders(ctx, h.clock.Now())
		if there(first) || !h.freed("pr:talkable/talkable#2", first) {
			t.Fatalf("the removal under way: its folder there %v, its end event written %v; want it ended and said",
				there(first), h.freed("pr:talkable/talkable#2", first))
		}
		if !there(second) {
			t.Fatal("a sweep whose daemon stopped began a removal in the next report folders")
		}
		if os.Geteuid() != 0 && strings.Contains(logs.String(), unread) {
			t.Fatalf("a sweep whose daemon stopped went on to read the next report folder:\n%s", logs.String())
		}
	})
}
