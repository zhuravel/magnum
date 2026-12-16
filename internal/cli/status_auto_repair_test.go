package cli

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/inventory"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// `magnum status` says of a broken pool slot when the daemon repairs it by
// itself (engine slot_auto_repair.go), after the slot's error and beside
// `magnum slots repair`: once a repair is due, while the last one's wait
// lasts, and after one failed. With slot_auto_repair_every 0 or no daemon
// running it says only that the slot is broken, as before.
func TestStatusSaysWhenTheDaemonRepairsABrokenSlotByItself(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		rec     *engine.SlotAutoRepair // recorded as begun an hour ago and ended 58 minutes ago
		off     bool
		stopped bool
		want    func(now time.Time) string
	}{
		{"due", nil, false, false, func(time.Time) string {
			return "broken: schema reset failed; magnum repairs it by itself, one broken slot at a time"
		}},
		{"repaired an hour ago", &engine.SlotAutoRepair{}, false, false, func(now time.Time) string {
			return "broken: schema reset failed; magnum repairs it by itself at " + textx.Clock(now.Add(5*time.Hour), now)
		}},
		{"failed an hour ago", &engine.SlotAutoRepair{Failed: "review2: setup failed"}, false, false, func(now time.Time) string {
			return "broken: schema reset failed; the automatic repair failed at " + textx.Clock(now.Add(-58*time.Minute), now) +
				"; next at " + textx.Clock(now.Add(5*time.Hour), now)
		}},
		{"off", nil, true, false, func(time.Time) string { return "broken: schema reset failed" }},
		{"no daemon", nil, false, true, func(time.Time) string { return "broken: schema reset failed" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, st, d, now := statusFixture(t)
			broken, err := st.CreateSlot(ctx, store.Slot{Name: "review2", Kind: store.SlotKindPool, Path: "/x/talkable.review2",
				MainClone: "/x/talkable", RepoFullName: "talkable/talkable", State: store.SlotBroken, LastError: new("schema reset failed")})
			if err != nil {
				t.Fatal(err)
			}
			d.Inventory = &fakeScanner{inv: inventory.Inventory{Slots: []inventory.SlotView{{Slot: broken, Exists: true}}}}
			if tc.rec != nil {
				rec := *tc.rec
				rec.Started, rec.Ended = now.Add(-time.Hour), now.Add(-58*time.Minute)
				b, err := json.Marshal(rec)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.SetKV(ctx, engine.KVSlotAutoRepair(broken.ID), string(b)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.off {
				d.Config.Daemon.SlotAutoRepairEvery.Duration = 0
			}
			if tc.stopped {
				d.DaemonPID = func() (int, error) { return 0, nil }
			}
			r, err := statusGather(ctx, d, statusOptions{})
			if err != nil {
				t.Fatal(err)
			}
			want := statusAttention{Subject: "slot review2", Message: tc.want(now), Fix: "magnum slots repair review2"}
			var got []statusAttention
			for _, a := range r.Attention {
				if a.Subject == want.Subject {
					got = append(got, a)
				}
			}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("attention rows of review2 = %+v, want %+v", got, want)
			}
		})
	}
}
