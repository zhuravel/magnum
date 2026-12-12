package nudge

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/needyou"
)

// heldPlan is Plan as `magnum nudge run` calls it with both checks set: it
// asks them only for a pass that would say a line (Plan on a copy of the
// state, with neither), and asks whether other audio plays only when no
// call is on, so p.OnCall and p.Playing hold only on such a pass, and
// never both.
func heldPlan(s Settings, st *State, p Pass) (Line, bool) {
	if p.OnCall || p.Playing {
		free := p
		free.OnCall, free.Playing = false, false
		if _, says := Plan(s, st.Clone(), free); !says {
			p.OnCall, p.Playing = false, false
		}
	}
	if p.OnCall {
		p.Playing = false
	}
	return Plan(s, st, p)
}

// heldPasses is passes with the checks asked for as the runner asks
// (heldPlan), listing each line as listen does.
func heldPasses(s Settings, st *State, from, to time.Duration, at func(d time.Duration) Pass) []string {
	var out []string
	for d := from; d < to; d += 30 * time.Second {
		p := at(d)
		p.Now = base.Add(d)
		if l, ok := heldPlan(s, st, p); ok {
			out = append(out, listen(p.Now, l))
		}
	}
	return out
}

// Other audio holds the voice alone, as a call does, and a call wins over
// it; a full hold wins over both and holds the notifications too.
func TestOtherAudioHoldsTheVoiceAloneAndACallWinsOverIt(t *testing.T) {
	s := testSettings(t)
	p := Pass{Now: base, Playing: true}
	if hold, voice := s.Hold(p), s.VoiceHold(p); hold != "" || voice != HoldPlaying {
		t.Errorf("audio playing: Hold %q, VoiceHold %q; want no full hold and %q", hold, voice, HoldPlaying)
	}
	p.OnCall = true
	if voice := s.VoiceHold(p); voice != HoldOnCall {
		t.Errorf("on a call with audio playing: VoiceHold %q, want %q", voice, HoldOnCall)
	}
	p.OnCall, p.Snoozed = false, base.Add(time.Hour)
	if hold, voice := s.Hold(p), s.VoiceHold(p); hold != HoldSnoozed || voice != "" {
		t.Errorf("snoozed with audio playing: Hold %q, VoiceHold %q; want %q and no voice hold of its own", hold, voice, HoldSnoozed)
	}
}

// While other audio plays each pass plans the line a free pass would say,
// and the state counts it as said, but the line has no words: it posts that
// line's notifications, none with its sound, and is held (HoldPlaying). A
// line that would post no notification posts nothing.
func TestAPassWhileAudioPlaysPostsTheFreeLinesNotificationsSilently(t *testing.T) {
	s := testSettings(t)
	free, playing := &State{}, &State{}
	for _, st := range []*State{free, playing} {
		say(s, st, Pass{Now: base.Add(-time.Minute)})
	}
	a := pr(12363, "Upgrade Alpine", base)
	b, c := pr(346, "Fix the footer", base.Add(20*time.Minute)), pr(11, "Rename a column", base.Add(20*time.Minute))
	lines, sounds := 0, 0
	for now := base; now.Before(base.Add(3 * time.Hour)); now = now.Add(30 * time.Second) {
		items := []needyou.Item{a}
		if !now.Before(b.Since) {
			items = append(items, b, c)
		}
		want, said := Plan(s, free, Pass{Now: now, Items: items})
		got, ok := Plan(s, playing, Pass{Now: now, Items: items, Playing: true})
		if !reflect.DeepEqual(playing.Items, free.Items) || playing.Opener != free.Opener || playing.Notes != free.Notes {
			t.Fatalf("%v: the state while audio plays\n%+v\nwant the free pass's\n%+v", now.Sub(base), playing, free)
		}
		if !said || len(want.Notes) == 0 {
			if ok {
				t.Errorf("%v: a pass whose line posts nothing gave %+v", now.Sub(base), got)
			}
			continue
		}
		silent := slices.Clone(want.Notes)
		for i := range silent {
			if silent[i].Sound {
				sounds++
			}
			silent[i].Sound = false
		}
		if !ok || got.Text != "" || got.VoiceHold != HoldPlaying || got.Kind != want.Kind || got.Why != want.Why ||
			!slices.Equal(got.Keys, want.Keys) || !slices.Equal(got.Notes, silent) {
			t.Errorf("%v: while audio plays %+v %v; want no words, held %q, and the free line's notes with no sound: %+v",
				now.Sub(base), got, ok, HoldPlaying, want)
		}
		lines++
	}
	if lines < 8 || sounds != 3 { // the steps must post, not silently match two empty runs
		t.Fatalf("%d lines while audio played, %d notes of the free run with the sound; want 8 or more, and 3", lines, sounds)
	}
}

// What other audio held back is never caught up: the passes after it ends
// say nothing new, however long it played (a call's end would say a
// summary), and the next reminder comes at its own step, aloud.
func TestTheEndOfOtherAudioSaysNothingAndTheRemindersKeepTheirSteps(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a := pr(12363, "Upgrade Alpine", base)
	got := heldPasses(s, st, 0, 61*time.Minute, func(d time.Duration) Pass {
		return Pass{Items: []needyou.Item{a}, Playing: d < 40*time.Minute}
	})
	want := []string{
		fmt.Sprintf("0s new (audio playing) [%s sound=false]", a.Key),
		fmt.Sprintf("15m0s reminder (audio playing) [%s sound=false]", a.Key),
		fmt.Sprintf("30m0s reminder (audio playing) [%s sound=false]", a.Key),
		fmt.Sprintf("1h0m0s reminder %q [%s sound=false]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call, for 1 hour.", a.Key),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A wait new while other audio plays is posted once, silently, and is not
// said as new once the audio stops: its reminder comes 15 minutes after it
// was first heard. A long lock's end while audio plays shows its summary
// as notifications alone, and the audio's end says no summary again: the
// next line is the reminder the summary did not stand for.
func TestAWaitNewWhileAudioPlaysIsPostedOnceAndNotSaidAsNewAfter(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a, b := pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base.Add(25*time.Minute))
	got := heldPasses(s, st, 0, 41*time.Minute, func(d time.Duration) Pass {
		items := []needyou.Item{a}
		if d >= 25*time.Minute {
			items = append(items, b)
		}
		return Pass{Items: items, Locked: d > 0 && d < 20*time.Minute, Playing: d >= 20*time.Minute && d < 26*time.Minute}
	})
	want := []string{
		fmt.Sprintf("0s %s %q [%s sound=true]", WhyNew, "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call.", a.Key),
		fmt.Sprintf("20m0s summary (audio playing) [%s sound=false]", a.Key),
		fmt.Sprintf("25m0s new (audio playing) [%s sound=false]", b.Key),
		fmt.Sprintf("30m0s reminder %q [%s sound=false]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call, for 30 minutes.", a.Key),
		fmt.Sprintf("40m0s reminder %q [%s sound=false]", "Heads up. talkable three forty-six Fix the footer: your call, for 15 minutes.", b.Key),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if e := st.Items[b.Key]; e.Times != 2 || e.Alerts != 2 {
		t.Errorf("the wait new while audio played: %+v, want it said twice (shown, then its reminder) with two notes", e)
	}
}

// A call with other audio playing is a call: the same lines and the same
// state as the call alone, its end saying what it held back.
func TestACallWithAudioPlayingIsACall(t *testing.T) {
	s := testSettings(t)
	call, both := &State{}, &State{}
	for _, st := range []*State{call, both} {
		say(s, st, Pass{Now: base.Add(-time.Minute)})
	}
	a, b := pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base.Add(12*time.Minute))
	end := base.Add(40 * time.Minute)
	lines := 0
	for now := base; !now.After(end.Add(time.Minute)); now = now.Add(30 * time.Second) {
		items := []needyou.Item{a}
		if !now.Before(b.Since) {
			items = append(items, b)
		}
		onCall := now.After(base) && now.Before(end)
		want, wok := onCallPlan(s, call, Pass{Now: now, Items: items, OnCall: onCall})
		asked := onCall && callSays(s, both, now, items)
		got, ok := Plan(s, both, Pass{Now: now, Items: items, OnCall: asked, Playing: asked})
		if ok != wok || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(both.Items, call.Items) || both.Call != call.Call {
			t.Fatalf("%v: a call with audio playing %+v %v, state %+v\nwant the call's %+v %v, state %+v", now.Sub(base), got, ok, both, want, wok, call)
		}
		if ok {
			lines++
		}
	}
	if lines < 6 {
		t.Fatalf("%d lines; want the call's 6 or more", lines)
	}
}

// callSays reports whether a pass at now would say a line without a call,
// as the runner asks before it runs the call check (onCallPlan).
func callSays(s Settings, st *State, now time.Time, items []needyou.Item) bool {
	_, says := Plan(s, st.Clone(), Pass{Now: now, Items: items})
	return says
}

// A full hold with other audio playing says and posts nothing: the screen
// lock, the snooze and the quiet hours hold the notifications too.
func TestAFullHoldWithAudioPlayingSaysAndPostsNothing(t *testing.T) {
	s := testSettings(t)
	items := []needyou.Item{pr(12363, "Upgrade Alpine", base)}
	for _, p := range []Pass{
		{Now: base, Items: items, Playing: true, Locked: true},
		{Now: base, Items: items, Playing: true, Snoozed: base.Add(time.Hour)},
		{Now: time.Date(2026, 12, 10, 23, 0, 0, 0, time.Local), Items: items, Playing: true},
	} {
		st := &State{}
		if l, ok := Plan(s, st, p); ok || !st.Held || s.Hold(p) == "" {
			t.Errorf("%+v: %+v %v, held %v; want nothing and the state held", p, l, ok, st.Held)
		}
	}
}

// A line shown while other audio plays that a shutdown cut short keeps as
// told the items whose notification went out (the notification was all it
// had to give), so the next run neither posts nor says them again; an item
// new in it whose notification did not go out is forgotten, and is said
// as new by the next pass.
func TestUnsayOfALineShownWhileAudioPlaysKeepsWhatWentOut(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a, b := pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base)
	items := []needyou.Item{a, b}
	before := st.Clone()
	l, ok := Plan(s, st, Pass{Now: base, Items: items, Playing: true})
	if !ok || l.VoiceHold != HoldPlaying || len(l.Notes) != 2 {
		t.Fatalf("the line while audio plays: %+v %v", l, ok)
	}
	Unsay(st, before, l, []string{a.Key})
	if e, ok := st.Items[a.Key]; !ok || !e.Last.Equal(base) || e.Times != 1 || e.Alerts != 1 {
		t.Errorf("the item whose note went out: %+v %v, want it told at the pass, with its note", e, ok)
	}
	if _, ok := st.Items[b.Key]; ok {
		t.Errorf("the new item with no note kept an entry: %+v", st.Items[b.Key])
	}
	l, ok = Plan(s, st, Pass{Now: base.Add(30 * time.Second), Items: items})
	if want := "Heads up. talkable three forty-six Fix the footer: your call."; !ok || l.Text != want || len(l.Notes) != 1 || l.Notes[0].Key != b.Key {
		t.Errorf("the next pass: %+v %v, want %q with b's note alone", l, ok, want)
	}
}

// shownPass is a pass as `magnum nudge run` runs it (heldPlan) with a
// notifier that posts every note of the line (posts) or none (macOS
// refuses it), and undoes what did not go out (Unnote); it lists the line
// as listen does, "" for none.
func shownPass(s Settings, st *State, p Pass, posts bool) string {
	before := st.Clone()
	l, ok := heldPlan(s, st, p)
	if !ok {
		return ""
	}
	var posted []string
	for _, n := range l.Notes {
		if posts {
			posted = append(posted, n.Key)
		}
	}
	Unnote(st, before, l, posted)
	return listen(p.Now, l)
}

// shownPasses is shownPass every 30 s from from to to, the notifier
// posting while posts says so, listing the lines.
func shownPasses(s Settings, st *State, from, to time.Duration, at func(d time.Duration) (Pass, bool)) []string {
	var out []string
	for d := from; d < to; d += 30 * time.Second {
		p, posts := at(d)
		p.Now = base.Add(d)
		if l := shownPass(s, st, p, posts); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// A line shown while other audio plays tells only through its
// notifications: when macOS refuses them (or they fail), it told nothing.
// A new wait is said as new by the first pass after the audio stops, and a
// reminder that falls due is said then, as if the audio had not held it;
// a notifier that works again while the audio still plays posts it at the
// next pass, which tells it, and nothing is caught up after.
func TestALineShownWhileAudioPlaysWhoseNotificationDidNotGoOutToldNothing(t *testing.T) {
	s := testSettings(t)
	a := pr(12363, "Upgrade Alpine", base)
	items := []needyou.Item{a}
	for _, tc := range []struct {
		name string
		to   time.Duration // before the next reminder of the first two
		at   func(d time.Duration) (Pass, bool)
		want []string
	}{
		{"new, refused, then the audio stops", 15 * time.Minute, func(d time.Duration) (Pass, bool) {
			return Pass{Items: items, Playing: d < time.Minute}, d >= time.Minute
		}, []string{
			fmt.Sprintf("0s new (audio playing) [%s sound=false]", a.Key),
			fmt.Sprintf("30s new (audio playing) [%s sound=false]", a.Key),
			fmt.Sprintf("1m0s new %q [%s sound=true]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call.", a.Key),
		}},
		{"new, refused, then posted while the audio plays", 15 * time.Minute, func(d time.Duration) (Pass, bool) {
			return Pass{Items: items, Playing: d < 2*time.Minute}, d >= 30*time.Second
		}, []string{
			fmt.Sprintf("0s new (audio playing) [%s sound=false]", a.Key),
			fmt.Sprintf("30s new (audio playing) [%s sound=false]", a.Key),
		}},
		{"a reminder refused, then the audio stops", 20 * time.Minute, func(d time.Duration) (Pass, bool) {
			return Pass{Items: items, Playing: d > 0 && d < 16*time.Minute}, d == 0 || d >= 16*time.Minute
		}, []string{
			fmt.Sprintf("0s new %q [%s sound=true]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call.", a.Key),
			fmt.Sprintf("15m0s reminder (audio playing) [%s sound=false]", a.Key),
			fmt.Sprintf("15m30s reminder (audio playing) [%s sound=false]", a.Key),
			fmt.Sprintf("16m0s reminder %q [%s sound=false]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call, for 16 minutes.", a.Key),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &State{}
			say(s, st, Pass{Now: base.Add(-time.Minute)})
			if got := shownPasses(s, st, 0, tc.to, tc.at); !slices.Equal(got, tc.want) {
				t.Errorf("the lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

// A long hold whose summary macOS refuses while other audio plays is not
// over: the first pass after the audio stops says its summary.
func TestALongHoldsSummaryRefusedWhileAudioPlaysIsSaidWhenItStops(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a := pr(12363, "Upgrade Alpine", base)
	got := shownPasses(s, st, 0, 22*time.Minute, func(d time.Duration) (Pass, bool) {
		return Pass{Items: []needyou.Item{a}, Locked: d > 0 && d < 20*time.Minute, Playing: d >= 20*time.Minute && d < 21*time.Minute},
			d < 20*time.Minute
	})
	want := []string{
		fmt.Sprintf("0s new %q [%s sound=true]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call.", a.Key),
		fmt.Sprintf("20m0s summary (audio playing) [%s sound=false]", a.Key),
		fmt.Sprintf("20m30s summary (audio playing) [%s sound=false]", a.Key),
		fmt.Sprintf("21m0s summary %q [%s sound=false]", "One thing waits on you: talkable twelve three sixty-three Upgrade Alpine, for 21 minutes.", a.Key),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Seven waits new while other audio plays are one line that posts five
// notifications; the two it could not post are not told, so the next pass
// posts them, and none is said after the audio stops.
func TestMoreThanFiveWaitsNewWhileAudioPlaysAreAllPosted(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	var items []needyou.Item
	for i := range 7 {
		items = append(items, pr(100+i, "", base.Add(time.Duration(i)*time.Second)))
	}
	posted := map[string]int{}
	var lines []string
	for d := time.Duration(0); d < 14*time.Minute; d += 30 * time.Second {
		before := st.Clone()
		l, ok := heldPlan(s, st, Pass{Now: base.Add(d), Items: items, Playing: d < time.Minute})
		if !ok {
			continue
		}
		lines = append(lines, listen(base.Add(d), l))
		var keys []string
		for _, n := range l.Notes {
			keys = append(keys, n.Key)
			posted[n.Key]++
		}
		Unnote(st, before, l, keys)
	}
	if len(lines) != 2 || len(posted) != 7 {
		t.Errorf("the lines\n%s\nposted %v; want two lines while the audio plays, and each wait's note once", strings.Join(lines, "\n"), posted)
	}
	for k, n := range posted {
		if n != 1 {
			t.Errorf("%s posted %d times", k, n)
		}
	}
}

// A long hold that ends while other audio plays with nothing due posts
// nothing, so it tells nothing: its summary is not the reminder of a wait
// no call posted, whose next reminder comes at its own step (at 1h here,
// not an hour after the summary), and the hold stays over, so the end of
// the audio says no summary.
func TestASummaryWithNothingDueWhileAudioPlaysKeepsTheReminders(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a := pr(12363, "Upgrade Alpine", base)
	got := shownPasses(s, st, 0, 61*time.Minute, func(d time.Duration) (Pass, bool) {
		return Pass{Items: []needyou.Item{a}, Locked: d >= 31*time.Minute && d < 50*time.Minute,
			Playing: d >= 50*time.Minute && d < 55*time.Minute}, true
	})
	want := []string{
		fmt.Sprintf("0s new %q [%s sound=true]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call.", a.Key),
		fmt.Sprintf("15m0s reminder %q [%s sound=false]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call, for 15 minutes.", a.Key),
		fmt.Sprintf("30m0s reminder %q [%s sound=false]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call, for 30 minutes.", a.Key),
		fmt.Sprintf("1h0m0s reminder %q [%s sound=false]", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call, for 1 hour.", a.Key),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if st.Held || st.Call {
		t.Errorf("the hold is back: held %v, call %v", st.Held, st.Call)
	}
}

// A call that ends while other audio plays, as a new wait comes: the line
// names the wait the call held back, whose banner the call posted, and
// posts the new wait's alone. The wait the call held back is not told by
// it, but it keeps the call's mark (Entry.Muted), so the next pass, still
// in the audio, uses it up without posting its banner again, and nothing
// is said of it when the audio stops.
func TestACallsWaitInALineShownWhileAudioPlaysIsNotPostedAgain(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a, b := pr(12363, "Upgrade Alpine", base.Add(time.Minute)), pr(346, "Fix the footer", base.Add(5*time.Minute))
	got := shownPasses(s, st, 0, 15*time.Minute, func(d time.Duration) (Pass, bool) {
		var items []needyou.Item
		if d >= time.Minute {
			items = append(items, a)
		}
		if d >= 5*time.Minute {
			items = append(items, b)
		}
		return Pass{Items: items, OnCall: d < 5*time.Minute, Playing: d >= 5*time.Minute && d < 10*time.Minute}, true
	})
	want := []string{
		fmt.Sprintf("1m0s new (on a call) [%s sound=false]", a.Key),
		fmt.Sprintf("5m0s summary (audio playing) [%s sound=false]", b.Key),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if e := st.Items[a.Key]; e.Alerts != 1 || e.Last.IsZero() {
		t.Errorf("the call's wait: %+v, want one notification and used up", e)
	}
}

// A long hold's summary shown while other audio plays, one of whose two
// notifications macOS refuses, ends the hold: the pass after the audio
// stops says the refused wait's reminder alone, never a second summary.
func TestALongHoldsSummaryPartlyPostedWhileAudioPlaysEndsTheHold(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a, b := pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base)
	items := []needyou.Item{a, b}
	var got []string
	for d := time.Duration(0); d < 25*time.Minute; d += 30 * time.Second {
		p := Pass{Now: base.Add(d), Items: items, Locked: d > 0 && d < 20*time.Minute, Playing: d == 20*time.Minute}
		before := st.Clone()
		l, ok := heldPlan(s, st, p)
		if !ok {
			continue
		}
		got = append(got, listen(p.Now, l))
		var posted []string
		for _, n := range l.Notes {
			if d != 20*time.Minute || n.Key == a.Key {
				posted = append(posted, n.Key)
			}
		}
		Unnote(st, before, l, posted)
	}
	want := []string{
		fmt.Sprintf("0s summary %q [%s sound=true %s sound=true]",
			"Heads up. Two new things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine: your call.", a.Key, b.Key),
		fmt.Sprintf("20m0s summary (audio playing) [%s sound=false %s sound=false]", a.Key, b.Key),
		fmt.Sprintf("20m30s reminder %q [%s sound=false]", "Heads up. talkable three forty-six Fix the footer: your call, for 20 minutes.", b.Key),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
