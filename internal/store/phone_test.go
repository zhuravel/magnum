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
	if f, ok := failure(); !ok || f.Result != "refused" || !f.Since.Equal(start) || !f.Last.Equal(start) {
		t.Errorf("failure = %+v, %v; want refused since %s", f, ok, start)
	}
	record(1, "timed_out", false) // a try that is made again is no later failure
	if f, _ := failure(); f.Result != "refused" || !f.Last.Equal(start) {
		t.Errorf("one failed try changed the failure to %+v", f)
	}
	record(3, "timed_out", true)
	if f, ok := failure(); !ok || f.Result != "timed_out" || !f.Since.Equal(start) || !f.Last.Equal(start.Add(time.Hour)) {
		t.Errorf("failure = %+v, %v; want since %s, last timed out an hour later", f, ok, start)
	}
	record(1, "accepted", false)
	if f, ok := failure(); ok {
		t.Errorf("an accepted message left %+v", f)
	}
	evs, err := st.EventsOfKindsSince(ctx, start, EventPhoneAlert, EventPhoneFailed)
	if err != nil || len(evs) != 7 {
		t.Fatalf("%d events, %v; want 5 tries and 2 failures", len(evs), err)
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

// A failure that an older build recorded has no last step: it reads as one
// without a later failure, and the next failed step adds it. A row that is no
// JSON says no failure, and does not hide the next one.
func TestALaterFailureIsAddedToAnyRowOfThePhone(t *testing.T) {
	since := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, c := range []struct {
		name, row string
		old       bool
	}{
		{"an older build's", `{"since":"2026-01-02T03:04:05Z","result":"refused"}`, true},
		{"not JSON", "since yesterday", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, clk := newStore(t)
			ctx := context.Background()
			if err := st.SetKV(ctx, KVPhoneFailed, c.row); err != nil {
				t.Fatal(err)
			}
			if f, ok := ParsePhoneFailure(c.row); ok != c.old || !f.Last.IsZero() {
				t.Fatalf("the row reads as %+v, %v", f, ok)
			}
			if err := st.RecordPhoneTries(ctx, []PhoneTry{{Alert: "login", Key: "pause:claude", Try: 3, Result: "timed_out"}}, true); err != nil {
				t.Fatal(err)
			}
			want := clk.Now()
			if c.old {
				want = since
			}
			v, _, err := st.GetKV(ctx, KVPhoneFailed)
			f, ok := ParsePhoneFailure(v)
			if err != nil || !ok || !f.Since.Equal(want) || !f.Last.Equal(clk.Now()) || f.Result != "timed_out" {
				t.Errorf("the row is %q, %v; want since %s, last %s", v, err, want, clk.Now())
			}
		})
	}
}

// Both daemons write the row: one that was held up between its message and
// its write does not put an older failure over a newer one.
func TestAnOlderFailureWrittenLateDoesNotReplaceTheNewerOne(t *testing.T) {
	st, clk := newStore(t)
	ctx := context.Background()
	start := clk.Now()
	for _, f := range []struct {
		after  time.Duration
		result string
	}{{0, "refused"}, {24 * time.Hour, "timed_out"}, {22 * time.Hour, "program_missing"}} {
		if err := WritePhoneTries(ctx, st.db, start.Add(f.after), []PhoneTry{{Alert: "login", Key: "pause:claude", Try: 3, Result: f.result}}, true); err != nil {
			t.Fatal(err)
		}
	}
	v, _, err := st.GetKV(ctx, KVPhoneFailed)
	if f, ok := ParsePhoneFailure(v); err != nil || !ok || !f.Since.Equal(start) || !f.Last.Equal(start.Add(24*time.Hour)) || f.Result != "timed_out" {
		t.Errorf("the row is %q, %v; want the failure a day after %s", v, err, start)
	}
}

// What the server took is read back by key, whoever wrote it; a refused try
// and an old one are not heard.
func TestPhoneHeardIsWhatTheServerTook(t *testing.T) {
	st, clk := newStore(t)
	ctx := context.Background()
	at := clk.Now()
	for _, r := range []string{"accepted", "refused"} {
		if err := st.RecordPhoneTries(ctx, []PhoneTry{{Alert: "login", Key: "pause:claude", Try: 1, Result: r}, {Alert: "attention", Key: "example/shop#7", Try: 1, Result: r}}, false); err != nil {
			t.Fatal(err)
		}
		clk.Add(time.Minute)
	}
	heard, err := st.PhoneHeard(ctx, at.Add(-time.Hour))
	if err != nil || len(heard) != 2 || len(heard["pause:claude"]) != 1 || !heard["pause:claude"][0].Equal(at) {
		t.Errorf("heard %v, %v", heard, err)
	}
	if heard, _ := st.PhoneHeard(ctx, at.Add(time.Second)); len(heard) != 0 {
		t.Errorf("an old message is heard: %v", heard)
	}
}
