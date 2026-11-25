package slots

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// A release whose reload of the databases fails while a service of the
// machine the pool needs is down (the live case: reset_db's Redis refused)
// breaks nothing: the slot stays dirty_schema with its PR, one event names
// the service, and its next release, once the service answers, reloads and
// frees it. A reload that fails while the services answer still breaks it
// (TestReleaseSchemaResetFailsTwiceBreaksSlot).
func TestAReleaseWhoseReloadFailsWhileAServiceIsDownBreaksNothing(t *testing.T) {
	h := newHarness(t)
	h.eager()
	down := "Redis on 127.0.0.1:6379 refuses"
	asked := 0
	h.m = h.newManager(Deps{ServiceDown: func(context.Context, config.Pool) string {
		asked++
		return down
	}})
	sl, pr := h.claimedCheckout(7, h.shaPR7)
	h.failScript[h.pool.ResetDB[0]] = 2
	err := h.m.Release(h.ctx, sl, h.pool, "evicted")
	if err == nil || errors.Is(err, ErrBroken) || !strings.Contains(err.Error(), down) {
		t.Fatalf("err = %v, want a wait that names the service, no break", err)
	}
	if asked == 0 {
		t.Fatal("the release broke the slot without asking whether a service is down")
	}
	got := h.slot(sl.Name)
	if got.State != store.SlotDirtySchema || store.Deref(got.PRID) != pr.ID {
		t.Fatalf("slot = %s pr %v, want dirty_schema with its PR", got.State, got.PRID)
	}
	evs, err := h.st.EventsBySubject(h.ctx, "slot:"+sl.Name+":release", 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Kind == "slot.schema_reset_waits" && strings.Contains(ev.Message, down) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d slot.schema_reset_waits events, want one naming the service", n)
	}
	down = ""
	if err := h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "evicted"); err != nil {
		t.Fatalf("the release once the service answers: %v", err)
	}
	if got := h.slot(sl.Name); got.State != store.SlotFree {
		t.Fatalf("slot = %s, want free", got.State)
	}
}
