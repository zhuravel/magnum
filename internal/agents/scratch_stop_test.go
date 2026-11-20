package agents

import (
	"context"
	"os"
	"strings"
	"testing"
)

// The sweep runs off the daemons' loops and stops with the daemon in the
// middle of its walk: a stop that comes during its first removal lets that
// removal end, its end event written past the stop, and begins no removal
// more.
func TestAStopDuringTheSweepsFirstRemovalEndsItAndBeginsNoOther(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	orphans := e.orphans(slot, 2)
	ctx, stop := context.WithCancel(e.ctx)
	defer stop()
	e.m.d.Scratch.SetWork(func(string, string) (func(), bool) {
		stop() // the daemon stops as the first removal begins
		return func() {}, true
	})
	if err := e.m.SweepScratch(ctx, []string{slot}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphans[0]); !os.IsNotExist(err) {
		t.Fatalf("the first orphan: %v, want its removal ended", err)
	}
	if _, err := os.Stat(orphans[1]); err != nil {
		t.Fatalf("the second orphan: %v, want it kept for the next sweep", err)
	}
	ok := e.scratchEvents(EventScratchOK)
	if len(ok) != 1 || !strings.Contains(ok[0].Message, orphans[0]) {
		t.Fatalf("end events %v, want the first removal's", ok)
	}
}
