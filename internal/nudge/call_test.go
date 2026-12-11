package nudge

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/needyou"
)

// heard is a line as the call tests list it: the pass's time from base, why,
// its words (or "(held)" for a line a call held back) and its notes, each
// with its sound.
func heard(now time.Time, l Line) string {
	words := fmt.Sprintf("%q", l.Text)
	if l.VoiceHold != "" {
		words = "(" + l.VoiceHold + ")"
	}
	var notes []string
	for _, n := range l.Notes {
		notes = append(notes, fmt.Sprintf("%s sound=%v", n.Key, n.Sound))
	}
	return fmt.Sprintf("%v %s %s %v", now.Sub(base), l.Why, words, notes)
}

// Hold names the full holds alone, which hold the notifications too; a
// call holds only the voice, which VoiceHold names, and a full hold wins
// over it.
func TestAFullHoldWinsOverACallWhichHoldsTheVoiceAlone(t *testing.T) {
	s := testSettings(t)
	p := Pass{Now: base, OnCall: true}
	if got, voice := s.Hold(p), s.VoiceHold(p); got != "" || voice != HoldOnCall {
		t.Errorf("on a call: Hold %q, VoiceHold %q; want no full hold and %q", got, voice, HoldOnCall)
	}
	p.Locked = true
	if got, voice := s.Hold(p), s.VoiceHold(p); got != HoldLocked || voice != "" {
		t.Errorf("locked on a call: Hold %q, VoiceHold %q; want %q and no voice hold of its own", got, voice, HoldLocked)
	}
	if voice := s.VoiceHold(Pass{Now: base}); voice != "" {
		t.Errorf("no call: VoiceHold %q", voice)
	}
}

// A new item on a call is not said, but its notification goes out at once,
// its first, with the sound; the passes after on the call post nothing
// more until its reminder falls due.
func TestANewItemOnACallPostsItsNotificationAndSaysNothing(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a := pr(12363, "Upgrade Alpine", base)
	items := []needyou.Item{a}
	l, ok := Plan(s, st, Pass{Now: base, Items: items, OnCall: true})
	if !ok || l.Text != "" || l.VoiceHold != HoldOnCall || l.Why != WhyNew || len(l.Notes) != 1 || l.Notes[0].Key != a.Key || !l.Notes[0].Sound {
		t.Fatalf("the new item on a call: %+v %v; want no words, held %q, its note with the sound", l, ok, HoldOnCall)
	}
	for now := base.Add(30 * time.Second); now.Before(base.Add(15 * time.Minute)); now = now.Add(30 * time.Second) {
		if l, ok := Plan(s, st, Pass{Now: now, Items: items, OnCall: true}); ok {
			t.Fatalf("%v on the call: %+v, want nothing", now.Sub(base), l)
		}
	}
	if e := st.Items[a.Key]; !e.Last.IsZero() || e.Times != 0 || e.Alerts != 1 {
		t.Errorf("the entry: %+v, want it never said, with one notification", e)
	}
}

// On a call each pass posts exactly the notifications it would post
// without the call: the same items, at the same passes, the same sound,
// titles and messages, for a wait said before and for two new ones that
// come in one pass; and it says nothing.
func TestACallPostsTheNotificationsThePassWouldPostWithoutIt(t *testing.T) {
	s := testSettings(t)
	free, call := &State{}, &State{}
	for _, st := range []*State{free, call} {
		say(s, st, Pass{Now: base.Add(-time.Minute)})
	}
	a := pr(12363, "Upgrade Alpine", base)
	b, c := pr(346, "Fix the footer", base.Add(20*time.Minute)), pr(11, "Rename a column", base.Add(20*time.Minute))
	posted := 0
	for now := base; now.Before(base.Add(3 * time.Hour)); now = now.Add(30 * time.Second) {
		items := []needyou.Item{a}
		if !now.Before(b.Since) {
			items = append(items, b, c)
		}
		want, _ := Plan(s, free, Pass{Now: now, Items: items})
		got, ok := Plan(s, call, Pass{Now: now, Items: items, OnCall: true})
		if ok && (got.Text != "" || got.VoiceHold != HoldOnCall) {
			t.Fatalf("%v: the call's line %+v, want no words and held %q", now.Sub(base), got, HoldOnCall)
		}
		if fmt.Sprint(got.Notes) != fmt.Sprint(want.Notes) {
			t.Errorf("%v: on the call posted %+v, without it %+v", now.Sub(base), got.Notes, want.Notes)
		}
		posted += len(got.Notes)
	}
	if posted < 12 { // the steps must post, not silently match two empty runs
		t.Fatalf("the call posted only %d notifications", posted)
	}
}

// The end of a call of the first reminder's step or longer says one
// summary, as the end of a screen lock does: it stands for the wait said
// before the call, and a wait that came during it is said as new by the
// pass after. Neither line posts a notification the call posted already
// for the same item and step: the operator never gets the same banner
// twice.
func TestTheEndOfALongCallSaysOneSummaryAndPostsNoBannerTwice(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a, b := pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base.Add(12*time.Minute))
	end := base.Add(40 * time.Minute)
	var said []string
	for now := base; !now.After(end.Add(30 * time.Second)); now = now.Add(30 * time.Second) {
		items := []needyou.Item{a}
		if !now.Before(b.Since) {
			items = append(items, b)
		}
		onCall := now.After(base) && now.Before(end)
		if l, ok := Plan(s, st, Pass{Now: now, Items: items, OnCall: onCall}); ok {
			said = append(said, heard(now, l))
		}
	}
	want := []string{
		fmt.Sprintf("0s new %q [%s sound=true]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call.", a.Key),
		fmt.Sprintf("12m0s new (on a call) [%s sound=true]", b.Key),
		fmt.Sprintf("15m0s reminder (on a call) [%s sound=false]", a.Key),
		fmt.Sprintf("27m0s reminder (on a call) [%s sound=false]", b.Key),
		fmt.Sprintf("30m0s reminder (on a call) [%s sound=false]", a.Key),
		fmt.Sprintf("40m0s summary %q []", "Two things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine, for 40 minutes."),
		fmt.Sprintf("40m30s new %q []", "Heads up. talkable three forty-six Fix the footer: your call."),
	}
	if !slices.Equal(said, want) {
		t.Errorf("said\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
	}
	if st.Call || !st.CallSince.IsZero() {
		t.Errorf("the state still holds the call: %v since %v", st.Call, st.CallSince)
	}
}

// The end of a call shorter than the first reminder's step is an ordinary
// pass, as the end of a short lock is: it says what the call held back as
// it would have been said without it, a new wait as new and then a
// reminder that fell due as that reminder, and posts none of the
// notifications the call posted.
func TestTheEndOfAShortCallSaysWhatItHeldBackWithoutPostingAgain(t *testing.T) {
	s := testSettings(t)
	old := pr(346, "Fix the footer", base.Add(-12*time.Minute))
	st := &State{Items: map[string]Entry{old.Key: {First: old.Since, Last: old.Since, Times: 1, Alerts: 1, Noted: 1}}, Notes: 1}
	fresh := pr(12363, "Upgrade Alpine", base.Add(time.Minute))
	end := base.Add(5 * time.Minute)
	var said []string
	for now := base; now.Before(base.Add(20 * time.Minute)); now = now.Add(30 * time.Second) {
		items := []needyou.Item{old}
		if !now.Before(fresh.Since) {
			items = append(items, fresh)
		}
		if l, ok := Plan(s, st, Pass{Now: now, Items: items, OnCall: now.Before(end)}); ok {
			said = append(said, heard(now, l))
		}
	}
	want := []string{
		fmt.Sprintf("1m0s new (on a call) [%s sound=true]", fresh.Key),
		fmt.Sprintf("3m0s reminder (on a call) [%s sound=false]", old.Key),
		fmt.Sprintf("5m0s new %q []", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call."),
		fmt.Sprintf("5m30s reminder %q []", "Heads up. talkable three forty-six Fix the footer: your call, for 17 minutes."),
		fmt.Sprintf("16m0s reminder %q [%s sound=false]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call, for 15 minutes.", fresh.Key),
		fmt.Sprintf("18m0s reminder %q [%s sound=false]", "Heads up. talkable three forty-six Fix the footer: your call, for 30 minutes.", old.Key),
	}
	if !slices.Equal(said, want) {
		t.Errorf("said\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
	}
}

// A lock during a call holds everything, the notifications too: a wait
// that comes in the lock gets its notification when the screen unlocks
// with the call still on, and the call's end says both waits it held back
// as new, with no notification again.
func TestALockDuringACallHoldsTheNotificationsToo(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a, b := pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base.Add(2*time.Minute))
	lock, unlock, end := base.Add(time.Minute), base.Add(4*time.Minute), base.Add(6*time.Minute)
	var said []string
	for now := base; !now.After(end.Add(30 * time.Second)); now = now.Add(30 * time.Second) {
		items := []needyou.Item{a}
		if !now.Before(b.Since) {
			items = append(items, b)
		}
		p := Pass{Now: now, Items: items, OnCall: now.Before(end), Locked: !now.Before(lock) && now.Before(unlock)}
		if l, ok := Plan(s, st, p); ok {
			said = append(said, heard(now, l))
		}
	}
	want := []string{
		fmt.Sprintf("0s new (on a call) [%s sound=true]", a.Key),
		fmt.Sprintf("4m0s new (on a call) [%s sound=true]", b.Key),
		fmt.Sprintf("6m0s summary %q []", "Heads up. Two new things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine: your call."),
	}
	if !slices.Equal(said, want) {
		t.Errorf("said\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
	}
}

// A call that follows a full hold at once holds the voice from that hold's
// start: a lock of 10 minutes and a call of 10 after it end with one
// summary, as a 20-minute lock would, where the end of a 10-minute call
// alone would say the reminder it held back.
func TestACallRightAfterALockCountsFromTheLocksStart(t *testing.T) {
	s, st := testSettings(t), &State{}
	a := pr(12363, "Upgrade Alpine", base)
	items := []needyou.Item{a}
	say(s, st, Pass{Now: base, Items: items})
	var said []string
	for now := base.Add(30 * time.Second); !now.After(base.Add(20 * time.Minute)); now = now.Add(30 * time.Second) {
		p := Pass{Now: now, Items: items, Locked: now.Before(base.Add(10 * time.Minute)), OnCall: now.Before(base.Add(20 * time.Minute))}
		if l, ok := Plan(s, st, p); ok {
			said = append(said, heard(now, l))
		}
	}
	want := []string{
		fmt.Sprintf("15m0s reminder (on a call) [%s sound=false]", a.Key),
		fmt.Sprintf("20m0s summary %q []", "One thing waits on you: talkable twelve three sixty-three Upgrade Alpine, for 20 minutes."),
	}
	if !slices.Equal(said, want) {
		t.Errorf("said\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
	}
}

// What a call held back is kept in the saved state: a restart during the
// call says it at the call's end, with no notification again; a state
// saved before calls were kept loads with none.
func TestACallsHeldBackLineSurvivesARestart(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a := pr(12363, "Upgrade Alpine", base)
	if _, ok := Plan(s, st, Pass{Now: base, Items: []needyou.Item{a}, OnCall: true}); !ok {
		t.Fatal("the call posted nothing")
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"call":true`) || !strings.Contains(string(b), `"muted":`) {
		t.Fatalf("the saved state keeps no call: %s", b)
	}
	restarted := &State{}
	if err := json.Unmarshal(b, restarted); err != nil {
		t.Fatal(err)
	}
	l, ok := Plan(s, restarted, Pass{Now: base.Add(2 * time.Minute), Items: []needyou.Item{a}})
	if want := "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call."; !ok || l.Text != want || len(l.Notes) != 0 {
		t.Errorf("the call's end after a restart: %+v %v, want %q with no note", l, ok, want)
	}
	old := &State{}
	if err := json.Unmarshal([]byte(`{"items":{"example/talkable#1":{"first":"2026-12-10T09:00:00Z","last":"2026-12-10T09:00:00Z","times":1}},"held":true}`), old); err != nil {
		t.Fatalf("a state saved before calls were kept: %v", err)
	}
	if old.Call || !old.Items["example/talkable#1"].Muted.IsZero() {
		t.Errorf("an old state loads with a call: %+v", old)
	}
}
