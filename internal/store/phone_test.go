package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Each try is an event of a fixed shape, and the channel counts as failed
// from the last of a step's tries, since the first such one, until a message
// is taken.
func TestPhoneTriesAreRecordedAndTheChannelsFailureWithThem(t *testing.T) {
	st, clk := newStore(t)
	ctx := context.Background()
	record := func(try int, result string, gaveUp bool) {
		t.Helper()
		if err := st.RecordPhoneTries(ctx, []PhoneTry{{Alert: "login", Key: "pause:claude", Try: try, Result: result}}, gaveUp); err != nil {
			t.Fatal(err)
		}
	}
	failure := func() (PhoneFailure, bool) {
		t.Helper()
		v, _, err := st.GetKV(ctx, KVPhoneFailed)
		if err != nil {
			t.Fatal(err)
		}
		return ParsePhoneFailure(v)
	}
	start := clk.Now()
	record(1, "timed_out", false)
	if _, ok := failure(); ok {
		t.Error("one failed try is no failure of the channel")
	}
	record(3, "refused", true)
	clk.Add(time.Hour)
	record(3, "timed_out", true)
	if f, ok := failure(); !ok || f.Result != "refused" || !f.Since.Equal(start) {
		t.Errorf("failure = %+v, %v; want refused since %s", f, ok, start)
	}
	record(1, "accepted", false)
	if f, ok := failure(); ok {
		t.Errorf("an accepted message left %+v", f)
	}
	evs, err := st.EventsOfKindsSince(ctx, start, EventPhoneAlert, EventPhoneFailed)
	if err != nil || len(evs) != 6 {
		t.Fatalf("%d events, %v; want 4 tries and 2 failures", len(evs), err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Kind == EventPhoneAlert && string(ev.Data) == `{"alert":"login","key":"pause:claude","try":1,"result":"accepted"}` &&
			ev.Level == "info" && !strings.Contains(ev.Message, "log in") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("no accepted try among %+v", evs)
	}
}
