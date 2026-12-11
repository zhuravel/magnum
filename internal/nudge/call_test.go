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

// listen is a line as the call tests list it: the pass's time from base,
// why, its words (or "(on a call)" for a line a call held back) and its
// notes, each with its sound.
func listen(now time.Time, l Line) string {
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

// onCallPlan is Plan as `magnum nudge run` calls it: it asks whether a
// call is on only for a pass that would say a line (Plan on a copy of the
// state, with no call), so p.OnCall holds only on such a pass.
func onCallPlan(s Settings, st *State, p Pass) (Line, bool) {
	if p.OnCall {
		free := p
		free.OnCall = false
		if _, says := Plan(s, st.Clone(), free); !says {
			p.OnCall = false
		}
	}
	return Plan(s, st, p)
}

// callPasses is passes with a call asked for as the runner asks
// (onCallPlan), listing each line as listen does.
func callPasses(s Settings, st *State, from, to time.Duration, at func(d time.Duration) Pass) []string {
	var out []string
	for d := from; d < to; d += 30 * time.Second {
		p := at(d)
		p.Now = base.Add(d)
		if l, ok := onCallPlan(s, st, p); ok {
			out = append(out, listen(p.Now, l))
		}
	}
	return out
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
// its first, with no sound (a call silences everything audible); the
// passes after on the call post nothing more until its reminder falls due.
func TestANewItemOnACallPostsItsNotificationAndSaysNothing(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a := pr(12363, "Upgrade Alpine", base)
	items := []needyou.Item{a}
	l, ok := onCallPlan(s, st, Pass{Now: base, Items: items, OnCall: true})
	if !ok || l.Text != "" || l.VoiceHold != HoldOnCall || l.Why != WhyNew || len(l.Notes) != 1 || l.Notes[0].Key != a.Key || l.Notes[0].Sound {
		t.Fatalf("the new item on a call: %+v %v; want no words, held %q, its note with no sound", l, ok, HoldOnCall)
	}
	for now := base.Add(30 * time.Second); now.Before(base.Add(15 * time.Minute)); now = now.Add(30 * time.Second) {
		if l, ok := onCallPlan(s, st, Pass{Now: now, Items: items, OnCall: true}); ok {
			t.Fatalf("%v on the call: %+v, want nothing", now.Sub(base), l)
		}
	}
	if e := st.Items[a.Key]; !e.Last.IsZero() || e.Times != 0 || e.Alerts != 1 {
		t.Errorf("the entry: %+v, want it never said, with one notification", e)
	}
}

// On a call each pass posts exactly the notifications it would post
// without the call: the same items, at the same passes, the same titles
// and messages, for a wait said before and for two new ones that come in
// one pass; but none plays a sound, and it says nothing.
func TestACallPostsTheNotificationsThePassWouldPostWithoutIt(t *testing.T) {
	s := testSettings(t)
	free, call := &State{}, &State{}
	for _, st := range []*State{free, call} {
		say(s, st, Pass{Now: base.Add(-time.Minute)})
	}
	a := pr(12363, "Upgrade Alpine", base)
	b, c := pr(346, "Fix the footer", base.Add(20*time.Minute)), pr(11, "Rename a column", base.Add(20*time.Minute))
	silent := func(notes []Note) []Note {
		out := slices.Clone(notes)
		for i := range out {
			out[i].Sound = false
		}
		return out
	}
	posted, sounds := 0, 0
	for now := base; now.Before(base.Add(3 * time.Hour)); now = now.Add(30 * time.Second) {
		items := []needyou.Item{a}
		if !now.Before(b.Since) {
			items = append(items, b, c)
		}
		want, _ := Plan(s, free, Pass{Now: now, Items: items})
		got, ok := onCallPlan(s, call, Pass{Now: now, Items: items, OnCall: true})
		if ok && (got.Text != "" || got.VoiceHold != HoldOnCall) {
			t.Fatalf("%v: the call's line %+v, want no words and held %q", now.Sub(base), got, HoldOnCall)
		}
		if fmt.Sprint(got.Notes) != fmt.Sprint(silent(want.Notes)) {
			t.Errorf("%v: on the call posted %+v, without it %+v", now.Sub(base), got.Notes, want.Notes)
		}
		posted += len(got.Notes)
		for _, n := range want.Notes {
			if n.Sound {
				sounds++
			}
		}
	}
	if posted < 12 || sounds != 3 { // the steps must post, not silently match two empty runs
		t.Fatalf("the call posted %d notifications, and without it %d had the sound; want 12 or more, and 3", posted, sounds)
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
		if l, ok := onCallPlan(s, st, Pass{Now: now, Items: items, OnCall: onCall}); ok {
			said = append(said, listen(now, l))
		}
	}
	want := []string{
		fmt.Sprintf("0s new %q [%s sound=true]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call.", a.Key),
		fmt.Sprintf("12m0s new (on a call) [%s sound=false]", b.Key),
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
		if l, ok := onCallPlan(s, st, Pass{Now: now, Items: items, OnCall: now.Before(end)}); ok {
			said = append(said, listen(now, l))
		}
	}
	want := []string{
		fmt.Sprintf("1m0s new (on a call) [%s sound=false]", fresh.Key),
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
		if l, ok := onCallPlan(s, st, p); ok {
			said = append(said, listen(now, l))
		}
	}
	want := []string{
		fmt.Sprintf("0s new (on a call) [%s sound=false]", a.Key),
		fmt.Sprintf("4m0s new (on a call) [%s sound=false]", b.Key),
		fmt.Sprintf("6m0s summary %q []", "Heads up. Two new things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine: your call."),
	}
	if !slices.Equal(said, want) {
		t.Errorf("said\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
	}
}

// A call found on the pass that ends a lock (the runner asks there only
// when that pass has a line to say: here a wait that came in the lock)
// holds the voice from the lock's start: a 10-minute lock and a 10-minute
// call end with one summary, as a 20-minute lock would. When the unlock
// has nothing to say, the call is first asked about at the next line, and
// counts from there: its end says the reminder it held back.
func TestACallRightAfterALockCountsFromTheLocksStart(t *testing.T) {
	s := testSettings(t)
	a, b := pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base.Add(6*time.Minute))
	run := func(withB bool) []string {
		st := &State{}
		say(s, st, Pass{Now: base, Items: []needyou.Item{a}})
		var said []string
		for now := base.Add(30 * time.Second); !now.After(base.Add(20*time.Minute + 30*time.Second)); now = now.Add(30 * time.Second) {
			items := []needyou.Item{a}
			if withB && !now.Before(b.Since) {
				items = append(items, b)
			}
			p := Pass{Now: now, Items: items, Locked: now.Before(base.Add(10 * time.Minute)), OnCall: now.Before(base.Add(20 * time.Minute))}
			if l, ok := onCallPlan(s, st, p); ok {
				said = append(said, listen(now, l))
			}
		}
		return said
	}
	want := []string{
		fmt.Sprintf("10m0s new (on a call) [%s sound=false]", b.Key),
		fmt.Sprintf("15m0s reminder (on a call) [%s sound=false]", a.Key),
		fmt.Sprintf("20m0s summary %q []", "Two things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine, for 20 minutes."),
		fmt.Sprintf("20m30s new %q []", "Heads up. talkable three forty-six Fix the footer: your call."),
	}
	if said := run(true); !slices.Equal(said, want) {
		t.Errorf("an unlock with a line to say:\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
	}
	want = []string{
		fmt.Sprintf("15m0s reminder (on a call) [%s sound=false]", a.Key),
		fmt.Sprintf("20m0s reminder %q []", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call, for 20 minutes."),
	}
	if said := run(false); !slices.Equal(said, want) {
		t.Errorf("an unlock with nothing to say:\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
	}
}

// What a call held back is kept in the saved state: a restart during the
// call says it at the call's end, with no notification again; a state
// saved before calls were kept loads with none.
func TestACallsHeldBackLineSurvivesARestart(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a := pr(12363, "Upgrade Alpine", base)
	if _, ok := onCallPlan(s, st, Pass{Now: base, Items: []needyou.Item{a}, OnCall: true}); !ok {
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

// A reminder that falls due on a call while the factory restarts is
// posted once: the review wait that stands for the PR posts it, and the
// task back on the factory's list goes on from that held-back line, so it
// does not post the same step's banner again.
func TestAReminderDueOnACallDuringAFactoryRestartIsPostedOnce(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	task := prItem(true, "PR-12340", "questions")
	review := prItem(false, "example/talkable#12363", "your move")
	onCall := func(at func(time.Duration) Pass) func(time.Duration) Pass {
		return func(d time.Duration) Pass {
			p := at(d)
			p.OnCall = true
			return p
		}
	}
	passes(s, st, 0, 14*time.Minute+30*time.Second, listed([]needyou.Item{task}, review))
	got := callPasses(s, st, 14*time.Minute+30*time.Second, 15*time.Minute+30*time.Second, onCall(factoryUnread(review)))
	got = append(got, callPasses(s, st, 15*time.Minute+30*time.Second, 31*time.Minute, onCall(listed([]needyou.Item{task}, review)))...)
	want := []string{
		fmt.Sprintf("15m0s reminder (on a call) [%s sound=false]", review.Key),
		fmt.Sprintf("30m0s reminder (on a call) [%s sound=false]", task.Key),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the lines around the restart:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A held line that a shutdown cut short keeps the call's mark on the items
// whose notification went out, so the next pass on the call does not post
// that banner again; an item new in it whose notification did not go out
// is forgotten, and its banner goes out at the next pass.
func TestUnsayOfAHeldLineKeepsTheBannersThatWentOut(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a, b := pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base)
	items := []needyou.Item{a, b}
	before := st.Clone()
	l, ok := Plan(s, st, Pass{Now: base, Items: items, OnCall: true})
	if !ok || l.VoiceHold != HoldOnCall || len(l.Notes) != 2 {
		t.Fatalf("the held line: %+v %v", l, ok)
	}
	Unsay(st, before, l, []string{a.Key})
	if e, ok := st.Items[a.Key]; !ok || !e.Muted.Equal(base) || e.Alerts != 1 || !e.Last.IsZero() {
		t.Errorf("the item whose note went out: %+v %v, want it unsaid, its note and the call's mark kept", e, ok)
	}
	if _, ok := st.Items[b.Key]; ok {
		t.Errorf("the new item with no note kept an entry: %+v", st.Items[b.Key])
	}
	l, ok = onCallPlan(s, st, Pass{Now: base.Add(30 * time.Second), Items: items, OnCall: true})
	if !ok || len(l.Notes) != 1 || l.Notes[0].Key != b.Key {
		t.Errorf("the next pass on the call: %+v %v, want b's banner alone, never a's again", l, ok)
	}
}
