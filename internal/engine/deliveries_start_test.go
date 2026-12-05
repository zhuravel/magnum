package engine

import (
	"fmt"
	"testing"

	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The start settles the delivery records an earlier daemon left open
// (agents.Manager.ReconcileDeliveries), once, before any round; a dry run
// changes nothing.
func TestTheStartSettlesTheDeliveryRecordsAnEarlierDaemonLeftOpen(t *testing.T) {
	storetest.Parallel(t)
	for _, dry := range []bool{false, true} {
		t.Run(fmt.Sprintf("dry run %t", dry), func(t *testing.T) {
			h := newHarness(t, func(h *harness) { h.d.DryRun = dry })
			h.e.startup(h.ctx)
			want := 1
			if dry {
				want = 0
			}
			if n := h.ag.count("reconcile deliveries"); n != want {
				t.Fatalf("the start settled the delivery records %d times, want %d", n, want)
			}
		})
	}
}
