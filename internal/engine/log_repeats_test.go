package engine

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/store"
)

// A warning that repeats in the daemon's log becomes one event a day at the
// next tick, and the daily line mentions it with its count.
func TestARepeatedLogWarningIsAnEventAndInTheDailyLine(t *testing.T) {
	reports := []app.LogRepeat{{Line: "heavy job failed", Count: 33}}
	h := newHarness(t, func(h *harness) {
		h.d.LogRepeats = func() []app.LogRepeat {
			out := reports
			reports = nil
			return out
		}
	})
	h.tick()
	reports = []app.LogRepeat{{Line: "heavy job failed", Count: 40}} // the counter of a restarted daemon, the same day
	h.tick()
	evs, err := h.st.EventsOfKindsSince(h.ctx, time.Time{}, eventLogRepeated)
	if err != nil || len(evs) != 1 || evs[0].Level != "warn" {
		t.Fatalf("%s events %+v, %v; want one warning", eventLogRepeated, evs, err)
	}
	e := evs[0]
	d := incidents.Days([]incidents.Event{{At: e.At, Level: e.Level, Subject: store.Deref(e.Subject), Kind: e.Kind, Message: e.Message, Data: e.Data}}, e.At, e.At)[0]
	if got, want := d.Line("incidents today"), `incidents today: none; the log warning "heavy job failed" came 33 times in an hour`; got != want {
		t.Fatalf("line %q\nwant %q", got, want)
	}
}
