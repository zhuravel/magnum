package nudge

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/needyou"
)

// base is a Thursday at 10:00 on this machine's clock: quiet hours are
// local time.
var base = time.Date(2026, 12, 10, 10, 0, 0, 0, time.Local)

func testSettings(t *testing.T) Settings {
	t.Helper()
	q, err := ParseQuiet("22:00-08:00", nil)
	if err != nil {
		t.Fatal(err)
	}
	return Settings{
		RemindAfter: []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour},
		RemindEvery: time.Hour,
		Openers:     []string{"Heads up."},
		Quiet:       q,
	}
}

// pr is a PR of example/talkable that waits on your call since since.
func pr(n int, topic string, since time.Time) needyou.Item {
	key := fmt.Sprintf("example/talkable#%d", n)
	return needyou.Item{Key: key, Kind: needyou.KindPR, Line: key + " your call", Wait: "your call", Repo: "example/talkable",
		PR: n, Since: since, Topic: topic}
}

// say is the line of one pass, "" for none.
func say(s Settings, st *State, p Pass) string {
	u, ok := Plan(s, st, p)
	if !ok {
		return ""
	}
	return u.Text
}

// A new item is said at once, its repository and number as a person says
// them, what it is about and its short wait; one with no topic has no colon.
func TestANewItemIsSaidAtOnceWithItsTopic(t *testing.T) {
	s, st := testSettings(t), &State{}
	if got := say(s, st, Pass{Now: base}); got != "" {
		t.Fatalf("an empty list said %q", got)
	}
	items := []needyou.Item{pr(12363, "Upgrade Alpine…", base.Add(-time.Minute))}
	if got, want := say(s, st, Pass{Now: base.Add(30 * time.Second), Items: items}), "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call."; got != want {
		t.Errorf("new item: %q, want %q", got, want)
	}
	items = append(items, pr(346, "", base))
	if got, want := say(s, st, Pass{Now: base.Add(time.Minute), Items: items}), "Heads up. talkable three forty-six, your call."; got != want {
		t.Errorf("new item without a topic: %q, want %q", got, want)
	}
	if got := say(s, st, Pass{Now: base.Add(90 * time.Second), Items: items}); got != "" {
		t.Errorf("a known item was said again at once: %q", got)
	}
}

// What a failed command printed is not read aloud: the fixed words are.
func TestASharedSetupFailureIsSaidInFixedWords(t *testing.T) {
	it := needyou.SharedSetup("example/shop", "0a1b2c3d", "2 slots", "/home/alice/lib.so: no such file", base, base)
	got := say(testSettings(t), &State{}, Pass{Now: base, Items: []needyou.Item{it}})
	if strings.Contains(got, "alice") || !strings.Contains(got, "one setup failure stops several slots") {
		t.Errorf("said %q", got)
	}
}

// After an item is first said, it is said again 15, 30 and 60 minutes after
// it was first heard, then every hour, and never in between.
func TestRemindersComeAt15And30And60MinutesThenHourly(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Second)})
	items := []needyou.Item{pr(12104, "Add Tailwind tokens", base)}
	var at []time.Duration
	var lines []string
	for d := time.Duration(0); d <= 4*time.Hour; d += 30 * time.Second {
		if got := say(s, st, Pass{Now: base.Add(d), Items: items}); got != "" {
			at, lines = append(at, d), append(lines, got)
		}
	}
	want := []time.Duration{0, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 3 * time.Hour, 4 * time.Hour}
	if !slices.Equal(at, want) {
		t.Fatalf("said at %v, want %v", at, want)
	}
	if w := "Heads up. talkable twelve one oh four Add Tailwind tokens: your call, for 15 minutes."; lines[1] != w {
		t.Errorf("the first reminder: %q, want %q", lines[1], w)
	}
	if !strings.HasSuffix(lines[4], "for 2 hours.") {
		t.Errorf("the hourly reminder: %q, want it to say for 2 hours", lines[4])
	}
	if e := st.Items[items[0].Key]; e.Times != 7 || !e.First.Equal(base) || !e.Last.Equal(base.Add(4*time.Hour)) {
		t.Errorf("the state: %+v, want first heard at the start, said 7 times, last at 4h", e)
	}
}

// Several items due in one pass are one line: how many wait, and the
// oldest; the pass after says nothing.
func TestSeveralDueBecomeOneSummaryLine(t *testing.T) {
	s := testSettings(t)
	heard := base.Add(-16 * time.Minute)
	st := &State{Items: map[string]Entry{
		"example/talkable#12363": {First: heard, Last: heard, Times: 1},
		"example/talkable#346":   {First: heard, Last: heard, Times: 1},
		"example/talkable#11":    {First: heard, Last: heard, Times: 1},
	}}
	items := []needyou.Item{
		pr(12363, "Upgrade Alpine", base.Add(-2*time.Hour)),
		pr(346, "Fix the footer", base.Add(-time.Hour)),
		pr(11, "Rename a column", heard),
	}
	want := "Three things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine, for 2 hours."
	if got := say(s, st, Pass{Now: base, Items: items}); got != want {
		t.Errorf("several due: %q, want %q", got, want)
	}
	if got := say(s, st, Pass{Now: base.Add(30 * time.Second), Items: items}); got != "" {
		t.Errorf("the pass after a summary said %q", got)
	}
}

// Quiet hours say nothing, neither a new item nor a reminder, and their end
// says one summary line of what still waits, with a notification of each:
// the wait that came in the quiet hours gets its first, with the sound. It
// was never said, so the summary does not stand for it: the next pass says
// it as new (its notification again, with no sound). The reminders go on
// from them.
func TestQuietHoursSayNothingAndEndWithOneSummary(t *testing.T) {
	s, st := testSettings(t), &State{}
	evening := time.Date(2026, 12, 10, 21, 40, 0, 0, time.Local)
	say(s, st, Pass{Now: evening.Add(-time.Minute)})
	items := []needyou.Item{pr(12363, "Upgrade Alpine", evening)}
	if got := say(s, st, Pass{Now: evening, Items: items}); got == "" {
		t.Fatal("a new item before the quiet hours was not said")
	}
	morning := time.Date(2026, 12, 11, 8, 0, 0, 0, time.Local)
	var said []string
	for now := evening.Add(30 * time.Second); now.Before(morning); now = now.Add(30 * time.Second) {
		if now.Equal(morning.Add(-8 * time.Minute)) {
			items = append(items, pr(346, "Fix the footer", now))
		}
		if got := say(s, st, Pass{Now: now, Items: items}); got != "" {
			said = append(said, now.Format("15:04:05")+" "+got)
		}
	}
	// 21:40 + 15m is before 22:00: the first reminder still comes.
	if len(said) != 1 || !strings.HasPrefix(said[0], "21:55:00 ") {
		t.Fatalf("before and in the quiet hours: %q, want the 21:55 reminder alone", said)
	}
	l, ok := Plan(s, st, Pass{Now: morning, Items: items})
	want := "Two things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine, for 10 hours."
	if !ok || l.Text != want || !slices.Equal(l.Keys, []string{items[0].Key}) || len(l.Notes) != 2 ||
		l.Notes[0].Key != items[1].Key || !l.Notes[0].Sound || l.Notes[1].Key != items[0].Key || l.Notes[1].Sound {
		t.Errorf("the end of the quiet hours: %q %v, notes %+v; want %q for the old wait, the new wait's note first with the sound, then the old one's",
			l.Text, l.Keys, l.Notes, want)
	}
	l, ok = Plan(s, st, Pass{Now: morning.Add(30 * time.Second), Items: items})
	want = "Heads up. talkable three forty-six Fix the footer: your call."
	if !ok || l.Text != want || l.Why != WhyNew || len(l.Notes) != 1 || l.Notes[0].Key != items[1].Key || l.Notes[0].Sound {
		t.Errorf("the pass after: %q (%s), notes %+v; want the new wait said as new, its note with no sound: %q", l.Text, l.Why, l.Notes, want)
	}
	// Each goes on with its own schedule: the new wait's from when it was
	// first heard (its 15-minute step counts as done by the line at 08:00:30),
	// the old one's an hour after the summary.
	var after []string
	for now := morning.Add(time.Minute); !now.After(morning.Add(time.Hour)); now = now.Add(30 * time.Second) {
		if l, ok := Plan(s, st, Pass{Now: now, Items: items}); ok {
			after = append(after, fmt.Sprintf("%s %s %q", now.Format("15:04:05"), l.Why, l.Text))
		}
	}
	wantAfter := []string{
		fmt.Sprintf("08:22:00 reminder %q", "Heads up. talkable three forty-six Fix the footer: your call, for 30 minutes."),
		fmt.Sprintf("08:52:00 reminder %q", "Heads up. talkable three forty-six Fix the footer: your call, for 1 hour."),
		fmt.Sprintf("09:00:00 reminder %q", "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call, for 11 hours."),
	}
	if !slices.Equal(after, wantAfter) {
		t.Errorf("after the two lines: %q, want %q", after, wantAfter)
	}
}

// A hold shorter than the first reminder's step ends with an ordinary pass:
// a wait that came in it is said at its end as new, alone, as it would have
// been said without the hold, never as one of a summary of all that waits
// (which names the oldest), for a lock of a minute and for one of nine.
func TestANewWaitInAShortHoldIsSaidAsNewAtItsEnd(t *testing.T) {
	s := testSettings(t)
	heard := base.Add(-3 * time.Hour)
	old := []needyou.Item{pr(100, "Old one", heard), pr(200, "Other", heard)}
	fresh := pr(300, "Brand new", base.Add(20*time.Minute+30*time.Second))
	for _, lock := range []time.Duration{time.Minute, 9 * time.Minute} {
		st := &State{Items: map[string]Entry{
			old[0].Key: {First: heard, Last: base, Times: 5},
			old[1].Key: {First: heard, Last: base, Times: 5},
		}}
		start, end := base.Add(20*time.Minute), base.Add(20*time.Minute+lock)
		var said []string
		for now := start; now.Before(base.Add(35 * time.Minute)); now = now.Add(30 * time.Second) {
			items := old
			if !now.Before(fresh.Since) {
				items = append(slices.Clone(old), fresh)
			}
			if l, ok := Plan(s, st, Pass{Now: now, Items: items, Locked: now.Before(end)}); ok {
				said = append(said, fmt.Sprintf("%s %s %q", now.Format("15:04:05"), l.Why, l.Text))
			}
		}
		want := []string{fmt.Sprintf("%s new %q", end.Format("15:04:05"), "Heads up. talkable three hundred Brand new: your call.")}
		if !slices.Equal(said, want) {
			t.Errorf("a lock of %s: said %q, want %q", lock, said, want)
		}
	}
}

// A reminder that falls due in a hold shorter than the first reminder's
// step is said at its end as that reminder, alone, as it would have been
// said without the hold; another wait reminded minutes before is not named
// again.
func TestAReminderDueInAShortHoldIsSaidAloneAtItsEnd(t *testing.T) {
	s := testSettings(t)
	a, b := pr(100, "Old one", base.Add(-3*time.Hour)), pr(200, "Younger", base)
	items := []needyou.Item{a, b}
	st := &State{Items: map[string]Entry{
		a.Key: {First: base.Add(-2 * time.Hour), Last: base.Add(30 * time.Second), Times: 4},
		b.Key: {First: base, Last: base, Times: 1},
	}}
	var said []string
	for now := base.Add(time.Minute); now.Before(base.Add(25 * time.Minute)); now = now.Add(30 * time.Second) {
		locked := !now.Before(base.Add(15*time.Minute)) && now.Before(base.Add(16*time.Minute))
		if l, ok := Plan(s, st, Pass{Now: now, Items: items, Locked: locked}); ok {
			said = append(said, fmt.Sprintf("%s %s %q %v", now.Format("15:04:05"), l.Why, l.Text, l.Keys))
		}
	}
	want := []string{fmt.Sprintf("10:16:00 reminder %q [%s]", "Heads up. talkable two hundred Younger: your call, for 16 minutes.", b.Key)}
	if !slices.Equal(said, want) {
		t.Errorf("said %q, want %q", said, want)
	}
}

// A snooze says nothing while it lasts and its end says one summary of what
// waits, which stands for the wait said before it; the wait that came in
// it is said as new by the pass after. A pass while nothing waits ends the
// hold without a word.
func TestASnoozeSaysNothingAndEndsWithOneSummary(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	until := base.Add(time.Hour)
	a, b := pr(12104, "Add Tailwind tokens", base), pr(12363, "Upgrade Alpine", base.Add(5*time.Minute))
	if got := say(s, st, Pass{Now: base, Items: []needyou.Item{a}}); got == "" {
		t.Fatal("the wait before the snooze was not said")
	}
	items := []needyou.Item{a, b}
	for now := base.Add(30 * time.Second); now.Before(until); now = now.Add(30 * time.Second) {
		in := items[:1]
		if now.After(base.Add(5 * time.Minute)) {
			in = items
		}
		if got := say(s, st, Pass{Now: now, Items: in, Snoozed: until}); got != "" {
			t.Fatalf("%s while snoozed: %q", now.Format("15:04:05"), got)
		}
	}
	want := "Two things wait on you. The oldest, talkable twelve one oh four Add Tailwind tokens, for 1 hour."
	if got := say(s, st, Pass{Now: until, Items: items, Snoozed: until}); got != want {
		t.Errorf("the snooze's end: %q, want %q", got, want)
	}
	want = "Heads up. talkable twelve three sixty-three Upgrade Alpine: your call."
	if got := say(s, st, Pass{Now: until.Add(30 * time.Second), Items: items}); got != want {
		t.Errorf("the pass after: %q, want %q", got, want)
	}
	st2 := &State{}
	say(s, st2, Pass{Now: base, Snoozed: until})
	if got := say(s, st2, Pass{Now: until}); got != "" || st2.Held {
		t.Errorf("a snooze that ends with nothing waiting: %q, held %v", got, st2.Held)
	}
}

// A wait that came in a long hold is not named by the summary at its end,
// but gets its notification there (its first, with the sound), without
// being marked said: when the screen locks again before the next pass,
// for a long lock each time, every unlock's summary posts it again (no
// sound), and the first pass that is free says it as new.
func TestAWaitThatCameInALongHoldGetsItsNotificationAtEachEndUntilItIsSaid(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a, b := pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base.Add(5*time.Minute))
	if got := say(s, st, Pass{Now: base, Items: []needyou.Item{a}}); got == "" {
		t.Fatal("the wait before the lock was not said")
	}
	free := []time.Time{base.Add(20 * time.Minute), base.Add(40 * time.Minute)}
	var said []string
	for now := base.Add(30 * time.Second); !now.After(base.Add(61 * time.Minute)); now = now.Add(30 * time.Second) {
		items := []needyou.Item{a}
		if !now.Before(b.Since) {
			items = append(items, b)
		}
		locked := now.Before(base.Add(time.Hour)) && !slices.Contains(free, now)
		l, ok := Plan(s, st, Pass{Now: now, Items: items, Locked: locked})
		if !ok {
			continue
		}
		var notes []string
		for _, n := range l.Notes {
			notes = append(notes, fmt.Sprintf("%s sound=%v", n.Key, n.Sound))
		}
		said = append(said, fmt.Sprintf("%s %s %v %q", now.Format("15:04:05"), l.Why, l.Keys, notes))
	}
	both := func(sound bool) string {
		return fmt.Sprintf("%q", []string{fmt.Sprintf("%s sound=%v", b.Key, sound), a.Key + " sound=false"})
	}
	want := []string{
		fmt.Sprintf("10:20:00 summary [%s] %s", a.Key, both(true)),
		fmt.Sprintf("10:40:00 summary [%s] %s", a.Key, both(false)),
		fmt.Sprintf("11:00:00 summary [%s] %s", a.Key, both(false)),
		fmt.Sprintf("11:00:30 new [%s] %q", b.Key, []string{b.Key + " sound=false"}),
	}
	if !slices.Equal(said, want) {
		t.Errorf("said\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
	}
}

// While the screen is locked nothing is said; the first unlocked pass says
// one line: here both waits came in the lock and were never said, so it
// says them as new things.
func TestALockedScreenHoldsTheLinesAndTheUnlockSaysOneSummary(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	items := []needyou.Item{pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base.Add(time.Minute))}
	for now := base; now.Before(base.Add(40 * time.Minute)); now = now.Add(30 * time.Second) {
		if got := say(s, st, Pass{Now: now, Items: items, Locked: true}); got != "" {
			t.Fatalf("said %q while the screen was locked", got)
		}
	}
	want := "Heads up. Two new things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine: your call."
	if got := say(s, st, Pass{Now: base.Add(40 * time.Minute), Items: items}); got != want {
		t.Errorf("the unlock: %q, want %q", got, want)
	}
	if got := say(s, st, Pass{Now: base.Add(40*time.Minute + 30*time.Second), Items: items}); got != "" {
		t.Errorf("the pass after the unlock: %q", got)
	}
}

// The first pass after the command starts says what is new since the last
// run, as any pass does: with no saved state, everything that waits in one
// line of new things; a saved state that knows every item says nothing on
// a restart, and goes on with their reminders; a wait that came while the
// command was down is said at once, alone, not in a summary of all.
func TestTheFirstPassAfterTheStartSaysWhatIsNew(t *testing.T) {
	s, st := testSettings(t), &State{}
	items := []needyou.Item{
		pr(12363, "Upgrade Alpine", base.Add(-3*time.Hour)),
		pr(346, "Fix the footer", base.Add(-time.Hour)),
		{Key: "11", Kind: needyou.KindTask, Task: 11, Wait: "questions", Topic: "Add Tailwind tokens", Since: base.Add(-10 * time.Minute)},
	}
	want := "Heads up. Three new things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine: your call."
	if got := say(s, st, Pass{Now: base, Items: items}); got != want {
		t.Errorf("the first pass: %q, want %q", got, want)
	}
	if got := say(s, st, Pass{Now: base.Add(30 * time.Second), Items: items}); got != "" {
		t.Errorf("the pass after the first: %q", got)
	}
	saved, down := st.Clone(), st.Clone()
	if got := say(s, saved, Pass{Now: base.Add(time.Minute), Items: items}); got != "" {
		t.Errorf("a restart whose saved state knows every item said %q", got)
	}
	if got := say(s, saved, Pass{Now: base.Add(15 * time.Minute), Items: items}); !strings.HasPrefix(got, "Three things wait on you.") {
		t.Errorf("the reminders after a restart: %q", got)
	}
	came := append(slices.Clone(items), pr(12104, "Add a column", base.Add(4*time.Minute)))
	want = "Heads up. talkable twelve one oh four Add a column: your call."
	if got := say(s, down, Pass{Now: base.Add(5 * time.Minute), Items: came}); got != want {
		t.Errorf("a restart after a wait came: %q, want it alone %q", got, want)
	}
}

// A hold that ends with nothing new and nothing due, shorter than the first
// reminder's step (the screen locked for 30 seconds every 5 minutes), says
// nothing: the items' reminders come as they would have. A hold of that
// step or longer still ends with one summary, and so does a short one over
// a reminder that fell due.
func TestAShortHoldWithNothingDueEndsWithoutASummary(t *testing.T) {
	s := testSettings(t)
	heard := base.Add(-3 * time.Hour)
	st := &State{Items: map[string]Entry{
		"example/talkable#12363": {First: heard, Last: base, Times: 5},
		"example/talkable#346":   {First: heard, Last: base, Times: 5},
	}}
	items := []needyou.Item{pr(12363, "Upgrade Alpine", heard), pr(346, "Fix the footer", heard)}
	var said []string
	for d := 30 * time.Second; d < 30*time.Minute; d += 30 * time.Second {
		if got := say(s, st, Pass{Now: base.Add(d), Items: items, Locked: d%(5*time.Minute) == 0}); got != "" {
			said = append(said, base.Add(d).Format("15:04:05")+" "+got)
		}
	}
	if len(said) != 0 {
		t.Errorf("short holds with nothing due said %q, want nothing till the hourly reminder", said)
	}
	for d := 30 * time.Minute; d < 45*time.Minute; d += 30 * time.Second {
		say(s, st, Pass{Now: base.Add(d), Items: items, Locked: true})
	}
	if got := say(s, st, Pass{Now: base.Add(45 * time.Minute), Items: items}); !strings.HasPrefix(got, "Two things wait on you.") {
		t.Errorf("the end of a 15-minute hold: %q, want one summary", got)
	}
	// The summary at 10:45 moved the hourly reminders to 11:45.
	for d := 104 * time.Minute; d < 106*time.Minute; d += 30 * time.Second {
		say(s, st, Pass{Now: base.Add(d), Items: items, Locked: true})
	}
	if got := say(s, st, Pass{Now: base.Add(106 * time.Minute), Items: items}); !strings.HasPrefix(got, "Two things wait on you.") {
		t.Errorf("the end of a short hold over the reminders: %q, want one summary", got)
	}
}

// A summary said shortly before an item's reminder (the end of a hold of
// the first reminder's step or longer) counts as that reminder: the item is
// not named again at that step, and its next reminder comes at the step
// after, on its schedule. The same holds after a snooze.
func TestASummaryJustBeforeAReminderCountsAsIt(t *testing.T) {
	for _, hold := range []string{HoldLocked, HoldSnoozed} {
		s, st := testSettings(t), &State{}
		a := pr(12363, "Upgrade Alpine", base)
		items := []needyou.Item{a}
		say(s, st, Pass{Now: base, Items: items})
		end := base.Add(24 * time.Minute)
		pass := func(now time.Time) Pass {
			p := Pass{Now: now, Items: items}
			if hold == HoldLocked {
				p.Locked = now.Before(end)
			} else {
				p.Snoozed = end
			}
			return p
		}
		for now := base.Add(30 * time.Second); now.Before(end); now = now.Add(30 * time.Second) {
			if got := say(s, st, pass(now)); got != "" {
				t.Fatalf("%s: said %q in the hold", hold, got)
			}
		}
		want := "One thing waits on you: talkable twelve three sixty-three Upgrade Alpine, for 24 minutes."
		if got := say(s, st, pass(end)); got != want {
			t.Fatalf("%s: the hold's end: %q, want %q", hold, got, want)
		}
		var named []string
		for now := end.Add(30 * time.Second); !now.After(base.Add(time.Hour)); now = now.Add(30 * time.Second) {
			if l, ok := Plan(s, st, pass(now)); ok && slices.Contains(l.Keys, a.Key) {
				named = append(named, now.Format("15:04:05"))
			}
		}
		if !slices.Equal(named, []string{"11:00:00"}) {
			t.Errorf("%s: %s named at %v after the summary at 10:24, which counts as its 30-minute step, want at its 1-hour step alone",
				hold, a.Key, named)
		}
	}
}

// An item that leaves the list is dropped from the state; when it comes
// back it is new again.
func TestAnItemThatLeavesTheListIsForgotten(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	it := pr(12363, "Upgrade Alpine", base)
	say(s, st, Pass{Now: base, Items: []needyou.Item{it}})
	say(s, st, Pass{Now: base.Add(time.Minute)})
	if len(st.Items) != 0 {
		t.Fatalf("the state keeps %v after the item left the list", slices.Collect(maps.Keys(st.Items)))
	}
	if got := say(s, st, Pass{Now: base.Add(2 * time.Minute), Items: []needyou.Item{it}}); !strings.HasSuffix(got, ": your call.") {
		t.Errorf("the item back on the list: %q, want it said as new", got)
	}
}

// While a daemon's list is not read (the factory daemon restarts), the
// items heard from it are kept, so they are not new again when it is back;
// the other daemon's items that leave the list are still forgotten.
func TestAnUnreadDaemonsItemsAreKeptNotForgotten(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	task := needyou.Item{Key: "11", Kind: needyou.KindTask, Task: 11, Wait: "questions", Daemon: needyou.DaemonFactory}
	review := pr(346, "Fix the footer", base)
	review.Daemon = needyou.DaemonReview
	say(s, st, Pass{Now: base, Items: []needyou.Item{task, review}})
	say(s, st, Pass{Now: base.Add(time.Minute), Unread: []string{needyou.DaemonFactory}})
	if _, ok := st.Items["11"]; !ok || len(st.Items) != 1 {
		t.Fatalf("the state while the factory's list is unread: %v, want the task alone", slices.Collect(maps.Keys(st.Items)))
	}
	if got := say(s, st, Pass{Now: base.Add(2 * time.Minute), Items: []needyou.Item{task}}); got != "" {
		t.Errorf("the factory's item back on its list was said again: %q", got)
	}
}

// Several new items in one pass are one line; the openers take turns.
func TestSeveralNewItemsAreOneLineAndOpenersTakeTurns(t *testing.T) {
	s, st := testSettings(t), &State{}
	s.Openers = []string{"Heads up.", "Hey."}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	items := []needyou.Item{pr(12363, "Upgrade Alpine", base.Add(-5*time.Minute)), pr(346, "Fix the footer", base)}
	want := "Heads up. Two new things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine: your call."
	if got := say(s, st, Pass{Now: base, Items: items}); got != want {
		t.Errorf("two new: %q, want %q", got, want)
	}
	items = append(items, needyou.Item{Key: "factory:disk", Kind: needyou.KindFactory, Wait: "disk full", Since: base})
	if got, want := say(s, st, Pass{Now: base.Add(time.Minute), Items: items}), "Hey. the factory, disk full."; got != want {
		t.Errorf("the next opener: %q, want %q", got, want)
	}
}

// Quiet hours run across midnight in local time, a quiet day is quiet all
// day, and equal ends or a bad day are refused.
func TestQuietHoursSpanMidnightAndQuietDaysAreWhole(t *testing.T) {
	q, err := ParseQuiet("22:00-08:00", []string{"sat", "Sunday"})
	if err != nil {
		t.Fatal(err)
	}
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, time.Local) }
	for _, tc := range []struct {
		t    time.Time
		want bool
	}{
		{at(10, 21, 59), false}, {at(10, 22, 0), true}, {at(11, 7, 59), true}, {at(11, 8, 0), false},
		{at(12, 13, 0), true}, {at(13, 13, 0), true}, {at(14, 13, 0), false},
	} {
		if got := q.In(tc.t); got != tc.want {
			t.Errorf("In(%s) = %v, want %v", tc.t.Format("Mon 15:04"), got, tc.want)
		}
	}
	day, err := ParseQuiet("12:30-14:00", nil)
	if err != nil || !day.In(at(10, 13, 0)) || day.In(at(10, 14, 0)) {
		t.Errorf("a quiet span within a day: %v", err)
	}
	if none, err := ParseQuiet("", nil); err != nil || none.In(at(10, 3, 0)) {
		t.Errorf("no quiet hours: %v", err)
	}
	for _, bad := range []string{"22:00-22:00", "25:00-08:00", "22-08", "22:00"} {
		if _, err := ParseQuiet(bad, nil); err == nil {
			t.Errorf("ParseQuiet(%q) took it", bad)
		}
	}
	if _, err := ParseQuiet("", []string{"someday"}); err == nil {
		t.Error("a day that is no day was taken")
	}
}

// Each line posts a notification for every item it names: a new item's
// with a sound, a reminder's without, and a summary one per item that is
// due, the oldest first and at most five, never one for the summary itself.
func TestEveryLinePostsANotificationPerItemItNames(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	it := pr(12363, "Upgrade Alpine…", base.Add(-2*time.Hour))
	it.Words = "example/talkable#12363 needs you: fix: your call"
	l, ok := Plan(s, st, Pass{Now: base, Items: []needyou.Item{it}})
	want := []Note{{Key: it.Key, Title: "talkable #12363 Upgrade Alpine…",
		Message: "example/talkable#12363 needs you: fix: your call · for 2 hours", Sound: true}}
	if !ok || !slices.Equal(l.Notes, want) {
		t.Errorf("a new item's notes: %+v, want %+v", l.Notes, want)
	}
	l, ok = Plan(s, st, Pass{Now: base.Add(15 * time.Minute), Items: []needyou.Item{it}})
	if !ok || len(l.Notes) != 1 || l.Notes[0].Sound || l.Notes[0].Key != it.Key {
		t.Errorf("a reminder's notes: %+v, want one without a sound", l.Notes)
	}

	st = &State{}
	var items []needyou.Item
	for i := range 7 {
		items = append(items, pr(100+i, "", base.Add(-time.Duration(7-i)*time.Hour)))
	}
	l, ok = Plan(s, st, Pass{Now: base, Items: items})
	var keys []string
	for _, n := range l.Notes {
		if !n.Sound {
			t.Errorf("the first note of %s has no sound", n.Key)
		}
		keys = append(keys, n.Key)
	}
	wantKeys := []string{"example/talkable#100", "example/talkable#101", "example/talkable#102", "example/talkable#103", "example/talkable#104"}
	if !ok || !strings.HasPrefix(l.Text, "Heads up. Seven new things wait on you.") || !slices.Equal(keys, wantKeys) {
		t.Errorf("a summary of seven: %q, notes %v; want the five oldest", l.Text, keys)
	}
}

// Merge shows a PR once: the factory's task of a PR hides the review
// daemon's item of the same PR. While the factory daemon restarts its list
// is unread, so the review item shows under its own key; it continues the
// task's schedule instead of being said as new (and with a sound), and the
// task is not new when the factory is back. The same holds the other way:
// the nudges started before the factory wrote its list said the review
// item, and the task that hides it then is not new either.
func TestAPRsWaitMovingBetweenTheDaemonsIsNotSaidAsNew(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	task := needyou.Item{Key: "PR-12340", Kind: needyou.KindTask, Task: 7, Wait: "your call", Repo: "example/talkable", PR: 12363,
		Topic: "Upgrade Alpine"}
	review := pr(12363, "Upgrade Alpine", base)
	both := needyou.Merge([]needyou.Item{task}, []needyou.Item{review})
	if got := say(s, st, Pass{Now: base, Items: both}); !strings.Contains(got, "Upgrade Alpine: your call.") {
		t.Fatalf("the task: %q", got)
	}
	reviewOnly := needyou.Merge(nil, []needyou.Item{review})
	for i, p := range []Pass{
		{Now: base.Add(time.Minute), Items: reviewOnly, Unread: []string{needyou.DaemonFactory}},
		{Now: base.Add(2 * time.Minute), Items: reviewOnly, Unread: []string{needyou.DaemonFactory}},
		{Now: base.Add(3 * time.Minute), Items: both},
	} {
		if l, ok := Plan(s, st, p); ok {
			t.Errorf("pass %d of the factory's restart said %q (notes %+v)", i+1, l.Text, l.Notes)
		}
	}
	l, ok := Plan(s, st, Pass{Now: base.Add(15 * time.Minute), Items: both})
	if !ok || l.Why != WhyReminder || len(l.Notes) != 1 || l.Notes[0].Sound {
		t.Errorf("the reminder at 15 minutes: %+v %v, want the task's, without a sound", l, ok)
	}

	st = &State{}
	first := Pass{Now: base, Items: reviewOnly, Unread: []string{needyou.DaemonFactory}}
	if got := say(s, st, first); got == "" {
		t.Fatal("the first pass before the factory's list said nothing")
	}
	if l, ok := Plan(s, st, Pass{Now: base.Add(30 * time.Second), Items: both}); ok {
		t.Errorf("the factory's first list said %q (notes %+v)", l.Text, l.Notes)
	}
}

// prItem is an item of the factory (factory true) or the review daemon on
// example/talkable#12363, with its key and wait.
func prItem(factory bool, key, wait string) needyou.Item {
	it := needyou.Item{Key: key, Kind: needyou.KindPR, Wait: wait, Repo: "example/talkable", PR: 12363, Topic: "Upgrade Alpine",
		Daemon: needyou.DaemonReview}
	if factory {
		it.Daemon = needyou.DaemonFactory
	}
	return it
}

// A new wait of the factory on a PR the review daemon's wait is reminded
// of (Merge hides that one behind it) is a new wait while the factory's
// list is read: it is said at once, with its sound.
func TestANewFactoryWaitOnAPRThatWaitsForReviewIsSaid(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	review := prItem(false, "example/talkable#12363", "your call")
	say(s, st, Pass{Now: base, Items: []needyou.Item{review}})
	qa := prItem(true, "example/talkable#12363 QA on void", "QA on void, your call")
	for d := time.Duration(30) * time.Second; d < 20*time.Minute; d += 30 * time.Second {
		Plan(s, st, Pass{Now: base.Add(d), Items: needyou.Merge(nil, []needyou.Item{review})})
	}
	l, ok := Plan(s, st, Pass{Now: base.Add(20 * time.Minute), Items: needyou.Merge([]needyou.Item{qa}, []needyou.Item{review})})
	if !ok || l.Why != WhyNew || len(l.Notes) != 1 || !l.Notes[0].Sound || !strings.Contains(l.Text, "QA on void") {
		t.Errorf("the factory's new wait: %+v %v, want it said as new, with a sound", l, ok)
	}
}

// When a task is answered, the review daemon's wait on its PR that it hid
// shows again: a wait of its own, said at once.
func TestAReviewWaitThatATaskHidIsSaidWhenTheTaskIsAnswered(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	task := prItem(true, "PR-12340", "questions")
	review := prItem(false, "example/talkable#12363", "your call")
	say(s, st, Pass{Now: base, Items: needyou.Merge([]needyou.Item{task}, []needyou.Item{review})})
	l, ok := Plan(s, st, Pass{Now: base.Add(5 * time.Minute), Items: needyou.Merge(nil, []needyou.Item{review})})
	if !ok || l.Why != WhyNew || len(l.Keys) != 1 || l.Keys[0] != review.Key {
		t.Errorf("the review wait after the task's answer: %+v %v, want it said as new", l, ok)
	}
}

// Two items of one daemon on one PR never take over from each other: one
// that leaves as the other comes, in one pass, leaves a new wait.
func TestTwoItemsOfOneDaemonNeverTakeOverFromEachOther(t *testing.T) {
	for _, factory := range []bool{true, false} {
		s, st := testSettings(t), &State{}
		say(s, st, Pass{Now: base.Add(-time.Minute)})
		say(s, st, Pass{Now: base, Items: []needyou.Item{prItem(factory, "one", "your call")}})
		l, ok := Plan(s, st, Pass{Now: base.Add(5 * time.Minute), Items: []needyou.Item{prItem(factory, "two", "CI red")}})
		if !ok || l.Why != WhyNew {
			t.Errorf("factory %v: %+v %v, want the new item said as new", factory, l, ok)
		}
	}
}

// A line the shutdown cut short is not said: Unsay puts its items back as
// they were, but keeps the notifications that went out, so the item's
// next one has no sound; an item that was new and got none is new again.
func TestUnsayKeepsTheNotificationsThatWentOut(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a, b := pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base)
	before := st.Clone()
	l, ok := Plan(s, st, Pass{Now: base, Items: []needyou.Item{a, b}})
	if !ok || len(l.Notes) != 2 {
		t.Fatalf("the line: %+v %v", l, ok)
	}
	Unsay(st, before, l, []string{a.Key})
	if e, ok := st.Items[a.Key]; !ok || e.Times != 0 || !e.Last.IsZero() || e.Alerts != 1 {
		t.Errorf("the item whose note went out: %+v %v, want it unsaid with its note", e, ok)
	}
	if _, ok := st.Items[b.Key]; ok {
		t.Errorf("the new item with no note kept an entry: %+v", st.Items[b.Key])
	}
	// Neither was said: the next line says both as new, b's note with a
	// sound and a's, whose first went out, without one.
	l, ok = Plan(s, st, Pass{Now: base.Add(30 * time.Second), Items: []needyou.Item{a, b}})
	sound := map[string]bool{}
	for _, n := range l.Notes {
		sound[n.Key] = n.Sound
	}
	if !ok || !strings.Contains(l.Text, "Two new things wait on you.") || len(sound) != 2 || !sound[b.Key] || sound[a.Key] {
		t.Errorf("the next line: %q, notes %+v; want both new, b's note with a sound and a's without", l.Text, l.Notes)
	}
	if l, ok := Plan(s, st, Pass{Now: base.Add(time.Minute), Items: []needyou.Item{a, b}}); ok {
		t.Errorf("the line after: %q, want none", l.Text)
	}
}

// Unicode's format characters (a right-to-left override, a zero-width
// joiner) in a title or a wait are neither said nor posted.
func TestFormatCharactersAreNeitherSpokenNorPosted(t *testing.T) {
	s, st := testSettings(t), &State{}
	it := pr(12363, "Upgrade \u202eenipla\u202c Alpine\u200d", base)
	it.Wait, it.Words = "your\u2066 call", "example/talkable#12363 needs you:\u200b your call"
	l, ok := Plan(s, st, Pass{Now: base, Items: []needyou.Item{it}})
	if !ok || len(l.Notes) != 1 {
		t.Fatalf("the line: %+v %v", l, ok)
	}
	for _, text := range []string{l.Text, l.Notes[0].Title, l.Notes[0].Message} {
		if strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) {
			t.Errorf("%q holds a format character", text)
		}
	}
}

// A clock that jumped back leaves times in the future in the state: they
// count as now, so an item's reminders are not held off by the jump.
func TestTimesInTheFutureCountAsNow(t *testing.T) {
	s := testSettings(t)
	it := pr(12363, "Upgrade Alpine", base)
	ahead := base.Add(3 * time.Hour)
	st := &State{Items: map[string]Entry{it.Key: {First: ahead, Last: ahead, Times: 1, Alerts: 1}}}
	if got := say(s, st, Pass{Now: base, Items: []needyou.Item{it}}); got != "" {
		t.Errorf("said %q at once", got)
	}
	if e := st.Items[it.Key]; !e.First.Equal(base) || !e.Last.Equal(base) {
		t.Errorf("the entry after the jump: %+v, want its times at now", e)
	}
	if got := say(s, st, Pass{Now: base.Add(15 * time.Minute), Items: []needyou.Item{it}}); got == "" {
		t.Error("no reminder 15 minutes after the jump")
	}
}

// With more than five due, the notifications take turns: each summary
// posts the five that went longest without one (never notified first),
// so every item gets one in turn.
func TestMoreThanFiveDueTakeTurnsForTheNotifications(t *testing.T) {
	s, st := testSettings(t), &State{}
	var items []needyou.Item
	for i := range 7 {
		items = append(items, pr(100+i, "", base.Add(-time.Duration(7-i)*time.Hour)))
	}
	keys := func(l Line) []string {
		var out []string
		for _, n := range l.Notes {
			out = append(out, strings.TrimPrefix(n.Key, "example/talkable#"))
		}
		return out
	}
	want := [][]string{{"100", "101", "102", "103", "104"}, {"105", "106", "100", "101", "102"}, {"103", "104", "105", "106", "100"},
		{"101", "102", "103", "104", "105"}}
	for i, at := range []time.Duration{0, time.Hour, 2 * time.Hour, 3 * time.Hour} {
		l, ok := Plan(s, st, Pass{Now: base.Add(at), Items: items})
		if !ok || l.Why != WhySummary || !slices.Equal(keys(l), want[i]) {
			t.Errorf("summary %d: %v %v, notes %v, want %v", i+1, l.Why, ok, keys(l), want[i])
		}
	}
}

// A PR's title or wait is not the operator's: what would read as one of
// say's embedded commands ([[slnc 59000]] is a minute of silence) is said
// as words.
func TestSaysEmbeddedCommandsInATitleAreNotSpoken(t *testing.T) {
	s, st := testSettings(t), &State{}
	it := pr(12363, "[[slnc 59000]] Upgrade [[rate 1]]Alpine", base)
	it.Wait = "your [[volm 0]] call"
	l, ok := Plan(s, st, Pass{Now: base, Items: []needyou.Item{it}})
	if !ok || strings.Contains(l.Text, "[[") || strings.Contains(l.Text, "]]") || !strings.Contains(l.Text, "slnc 59000") {
		t.Errorf("said %q, want the commands as words", l.Text)
	}
}

// passes plans a pass every 30 seconds from base+from to base+to (to
// excluded), each pass's list and unread daemons given by at; they are the
// lines said, "<time after base> <why> <keys>".
func passes(s Settings, st *State, from, to time.Duration, at func(d time.Duration) Pass) []string {
	var out []string
	for d := from; d < to; d += 30 * time.Second {
		p := at(d)
		p.Now = base.Add(d)
		if l, ok := Plan(s, st, p); ok {
			out = append(out, fmt.Sprintf("%v %s %s", d, l.Why, strings.Join(l.Keys, ",")))
		}
	}
	return out
}

// listed is a pass of the factory's items and the review daemon's, as
// needyou.Merge shows them, with both lists read.
func listed(factory []needyou.Item, review ...needyou.Item) func(time.Duration) Pass {
	return func(time.Duration) Pass { return Pass{Items: needyou.Merge(factory, review)} }
}

// factoryUnread is a pass of the review daemon's items while the
// factory's list is not read.
func factoryUnread(review ...needyou.Item) func(time.Duration) Pass {
	return func(time.Duration) Pass {
		return Pass{Items: needyou.Merge(nil, review), Unread: []string{needyou.DaemonFactory}}
	}
}

// The fix lane's wait on a PR (the factory's "your call") has the review
// daemon's key of the PR, owner/name#N. A new one on a PR whose review
// wait is reminded of is a new wait all the same, said at once with its
// sound; and once it is answered, the review wait it hid is new again.
func TestAFixLaneWaitUnderTheReviewKeyIsSaidAsNewAndSoIsTheReviewWaitAfterIt(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	review := prItem(false, "example/talkable#12363", "your approval")
	call := prItem(true, "example/talkable#12363", "your call")
	passes(s, st, 0, 70*time.Minute, listed(nil, review))
	l, ok := Plan(s, st, Pass{Now: base.Add(70 * time.Minute), Items: needyou.Merge([]needyou.Item{call}, []needyou.Item{review})})
	if !ok || l.Why != WhyNew || len(l.Notes) != 1 || !l.Notes[0].Sound || !strings.Contains(l.Text, "your call") {
		t.Fatalf("the fixer's new call: %+v %v, want it said as new, with a sound", l, ok)
	}
	if got := passes(s, st, 70*time.Minute+30*time.Second, 80*time.Minute, listed([]needyou.Item{call}, review)); len(got) != 0 {
		t.Errorf("the call before its first reminder: %q", got)
	}
	l, ok = Plan(s, st, Pass{Now: base.Add(80 * time.Minute), Items: needyou.Merge(nil, []needyou.Item{review})})
	if !ok || l.Why != WhyNew || len(l.Notes) != 1 || !l.Notes[0].Sound || !strings.Contains(l.Text, "your approval") {
		t.Errorf("the review wait after the call's answer: %+v %v, want it said as new, with a sound", l, ok)
	}
}

// A factory restart still moves a fix-lane wait to the review wait it hid
// under the same key, and back, unsaid: the call goes on with its own
// schedule.
func TestAFactoryRestartKeepsAFixLaneWaitUnderTheReviewKey(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	review := prItem(false, "example/talkable#12363", "your approval")
	call := prItem(true, "example/talkable#12363", "your call")
	both := listed([]needyou.Item{call}, review)
	if got := passes(s, st, 0, time.Minute, both); len(got) != 1 {
		t.Fatalf("the call: %q", got)
	}
	got := passes(s, st, time.Minute, 3*time.Minute, factoryUnread(review))
	if got = append(got, passes(s, st, 3*time.Minute, 15*time.Minute, both)...); len(got) != 0 {
		t.Errorf("the factory's restart said %q", got)
	}
	l, ok := Plan(s, st, Pass{Now: base.Add(15 * time.Minute), Items: both(0).Items})
	if !ok || l.Why != WhyReminder || len(l.Notes) != 1 || l.Notes[0].Sound || !strings.Contains(l.Text, "your call") {
		t.Errorf("the reminder at 15 minutes: %+v %v, want the call's, without a sound", l, ok)
	}
}

// Two factory waits on one PR (a task's and the QA of its PR on a staging)
// are one item (needyou.Merge): the QA that joins the task's item is said
// as new, and the item keeps its schedule through a factory restart,
// although the review wait it hides stands for the PR while the factory's
// list is unread.
func TestAFactoryRestartKeepsAPRsJoinedWaitsOnOneSchedule(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	task := prItem(true, "PR-12340", "questions")
	qa := prItem(true, "example/talkable#12363 QA on void", "QA on void")
	review := prItem(false, "example/talkable#12363", "your move")
	passes(s, st, 0, 160*time.Minute, listed([]needyou.Item{task}, review))
	got := passes(s, st, 160*time.Minute, 200*time.Minute, func(d time.Duration) Pass {
		if d == 165*time.Minute {
			return factoryUnread(review)(d)
		}
		return listed([]needyou.Item{task, qa}, review)(d)
	})
	want := []string{"2h40m0s new PR-12340", "2h55m0s reminder PR-12340", "3h10m0s reminder PR-12340"}
	if !slices.Equal(got, want) {
		t.Errorf("the lines around the restart:\n%q\nwant\n%q", got, want)
	}
}

// A PR's waits are one item (needyou.Merge). A wait that joins the item is
// a new wait: the item is said at once as new, with its sound, and its
// reminders start again from it.
func TestAWaitThatJoinsAPRsItemIsSaidAsNew(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	call := prItem(true, "example/talkable#12363", "your call")
	qa := prItem(true, "example/talkable#12363 QA on void", "QA on void")
	passes(s, st, 0, 20*time.Minute, listed([]needyou.Item{call}))
	l, ok := Plan(s, st, Pass{Now: base.Add(20 * time.Minute), Items: needyou.Merge([]needyou.Item{call, qa}, nil)})
	if !ok || l.Why != WhyNew || len(l.Notes) != 1 || !l.Notes[0].Sound || !strings.Contains(l.Text, "QA on void") {
		t.Fatalf("the QA that joined the call: %+v %v, want the item said as new, with a sound", l, ok)
	}
	got := passes(s, st, 20*time.Minute+30*time.Second, 51*time.Minute, listed([]needyou.Item{call, qa}))
	if want := []string{"35m0s reminder " + call.Key, "50m0s reminder " + call.Key}; !slices.Equal(got, want) {
		t.Errorf("the reminders after the QA joined:\n%q\nwant\n%q", got, want)
	}
}

// A PR's item goes on under the key of another of its waits once the wait
// whose key it had ends (needyou.Merge names the item by its first wait),
// and a wait whose words change is the same wait: the item keeps its
// schedule, and nothing new is said.
func TestAPRsItemUnderTheKeyOfAnotherOfItsWaitsKeepsItsSchedule(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	call := prItem(true, "example/talkable#12363", "your call")
	qa := prItem(true, "example/talkable#12363 QA on void", "QA on void needs you")
	bugs := qa
	bugs.Wait = "QA bugs on void not handed"
	got := passes(s, st, 0, 10*time.Minute, listed([]needyou.Item{call, qa}))
	got = append(got, passes(s, st, 10*time.Minute, 20*time.Minute, listed([]needyou.Item{qa}))...)
	got = append(got, passes(s, st, 20*time.Minute, 31*time.Minute, listed([]needyou.Item{bugs}))...)
	if want := []string{"0s new " + call.Key, "15m0s reminder " + qa.Key, "30m0s reminder " + qa.Key}; !slices.Equal(got, want) {
		t.Errorf("the lines:\n%q\nwant\n%q", got, want)
	}
}

// A task's wait the factory screen's home lists stays on the PR's item
// while the factory daemon restarts, without the fix lane's call it joins:
// the call back after the restart is not a new wait.
func TestAFactoryRestartKeepsTheWaitsOfAPRsItemItDoesNotList(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	task := needyou.Item{Key: "13", Kind: needyou.KindTask, Line: "13 questions", Wait: "questions", Repo: "example/talkable",
		PR: 12363, Task: 13, Topic: "Upgrade Alpine"}
	call := prItem(true, "example/talkable#12363", "your call")
	review := prItem(false, "example/talkable#12363", "your move")
	got := passes(s, st, 0, 40*time.Minute, func(d time.Duration) Pass {
		if d >= 5*time.Minute && d < 8*time.Minute {
			return Pass{Items: needyou.Merge([]needyou.Item{task}, []needyou.Item{review}), Unread: []string{needyou.DaemonFactory}}
		}
		return listed([]needyou.Item{task, call}, review)(d)
	})
	if want := []string{"0s new 13", "15m0s reminder 13", "30m0s reminder 13"}; !slices.Equal(got, want) {
		t.Errorf("the lines around the restart:\n%q\nwant\n%q", got, want)
	}
}

// A task that joins a PR's item while the factory daemon restarts (the
// factory screen's home lists it) is a new wait, said at once; the waits
// of the item that are back after the restart are not.
func TestAWaitThatJoinsInARestartLeavesTheOthersOld(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	task := needyou.Item{Key: "13", Kind: needyou.KindTask, Line: "13 questions", Wait: "questions", Repo: "example/talkable",
		PR: 12363, Task: 13}
	call := prItem(true, "example/talkable#12363", "your call")
	qa := prItem(true, "example/talkable#12363 QA on void", "QA on void needs you")
	got := passes(s, st, 0, 40*time.Minute, func(d time.Duration) Pass {
		switch {
		case d < 5*time.Minute:
			return listed([]needyou.Item{call, qa})(d)
		case d < 8*time.Minute:
			return Pass{Items: needyou.Merge([]needyou.Item{task}, nil), Unread: []string{needyou.DaemonFactory}}
		}
		return listed([]needyou.Item{task, call, qa})(d)
	})
	if want := []string{"0s new " + call.Key, "5m0s new 13", "20m0s reminder 13", "35m0s reminder 13"}; !slices.Equal(got, want) {
		t.Errorf("the lines around the restart:\n%q\nwant\n%q", got, want)
	}
}

// The lane of a wait can change while it waits: home's item of your own PR
// names the factory's lane (needyou.Item.From, "qa" or "fix") where the
// review daemon's lane stood before. The same wait under the same key is
// not new: it is not said again, and it keeps its schedule.
func TestALaneChangeOfTheSameWaitIsNotANewWait(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	own := prItem(false, "example/talkable#12363", "QA on void needs you")
	qa := own
	qa.From = "qa"
	got := passes(s, st, 0, 5*time.Minute, listed(nil, own))
	got = append(got, passes(s, st, 5*time.Minute, 31*time.Minute, listed(nil, qa))...)
	if want := []string{"0s new " + own.Key, "15m0s reminder " + own.Key, "30m0s reminder " + own.Key}; !slices.Equal(got, want) {
		t.Errorf("the lines:\n%q\nwant\n%q", got, want)
	}
}

// A state saved by the build that counted an item's waits by lane (its
// "waits") loads; its entries hear their waits anew without saying them,
// so a wait heard under the review lane is not new under the factory's.
func TestAStateSavedWithLaneCountsSaysNoWaitAgain(t *testing.T) {
	s, st := testSettings(t), &State{}
	saved := `{"items":{"example/talkable#12363":{"first":"` + base.Format(time.RFC3339) + `","last":"` +
		base.Format(time.RFC3339) + `","times":1,"alerts":1,"noted":1,"daemon":"review","pr":"example/talkable#12363",` +
		`"waits":{"review":1}}},"notes":1}`
	if err := json.Unmarshal([]byte(saved), st); err != nil {
		t.Fatal(err)
	}
	own := prItem(false, "example/talkable#12363", "your move")
	own.From = "fix"
	got := passes(s, st, time.Minute, 16*time.Minute, listed(nil, own))
	if want := []string{"15m0s reminder " + own.Key}; !slices.Equal(got, want) {
		t.Errorf("the lines after the load:\n%q\nwant\n%q", got, want)
	}
}

// A line about a wait that joined a PR's item, or about the item under the
// key of another of its waits, that the shutdown cut short (Unsay): the
// joined wait is new again, and the item keeps the schedule it had.
func TestUnsayOfAJoinedOrMovedItemKeepsItsWaitsAndSchedule(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	call := prItem(true, "example/talkable#12363", "your call")
	qa := prItem(true, "example/talkable#12363 QA on void", "QA on void needs you")
	passes(s, st, 0, 20*time.Minute, listed([]needyou.Item{call}))
	joined := Pass{Now: base.Add(20 * time.Minute), Items: needyou.Merge([]needyou.Item{call, qa}, nil)}
	before := st.Clone()
	l, ok := Plan(s, st, joined)
	if !ok || l.Why != WhyNew {
		t.Fatalf("the QA that joined: %+v %v", l, ok)
	}
	Unsay(st, before, l, nil)
	joined.Now = joined.Now.Add(30 * time.Second)
	if l, ok := Plan(s, st, joined); !ok || l.Why != WhyNew || !l.Notes[0].Sound {
		t.Fatalf("the joined wait after the cut line: %+v %v, want it said as new again, with a sound", l, ok)
	}

	moved := Pass{Now: base.Add(36 * time.Minute), Items: needyou.Merge([]needyou.Item{qa}, nil)}
	before = st.Clone()
	l, ok = Plan(s, st, moved)
	if !ok || l.Why != WhyReminder || l.Keys[0] != qa.Key {
		t.Fatalf("the item under the QA's key at its reminder: %+v %v", l, ok)
	}
	Unsay(st, before, l, nil)
	moved.Now = moved.Now.Add(30 * time.Second)
	if l, ok := Plan(s, st, moved); !ok || l.Why != WhyReminder || l.Notes[0].Sound {
		t.Errorf("the cut reminder: %+v %v, want it said again as a reminder, without a sound", l, ok)
	}
}

// A factory back from its restart with a new wait on a PR whose review
// wait was said (no factory item hid it before) says the new wait as new:
// it takes over nothing, since the factory's list was read before.
func TestANewFactoryWaitRightAfterARestartIsSaidAsNew(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	review := prItem(false, "example/talkable#12363", "your move")
	qa := prItem(true, "example/talkable#12363 QA on void", "QA on void")
	passes(s, st, 0, 20*time.Minute, listed(nil, review))
	if got := passes(s, st, 20*time.Minute, 21*time.Minute, factoryUnread(review)); len(got) != 0 {
		t.Errorf("the restart said %q", got)
	}
	l, ok := Plan(s, st, Pass{Now: base.Add(21 * time.Minute), Items: needyou.Merge([]needyou.Item{qa}, []needyou.Item{review})})
	if !ok || l.Why != WhyNew || len(l.Notes) != 1 || !l.Notes[0].Sound || !strings.Contains(l.Text, "QA on void") {
		t.Errorf("the QA wait after the restart: %+v %v, want it said as new, with a sound", l, ok)
	}
}

// A review wait that began while the factory's list is unread is a wait of
// its own, even on a PR whose task the factory's list held: it is said as
// new, not as the task's reminder.
func TestAReviewWaitThatBeginsWhileTheFactorysListIsUnreadIsNew(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	task := prItem(true, "PR-12340", "questions")
	passes(s, st, 0, 20*time.Minute, listed([]needyou.Item{task}))
	passes(s, st, 20*time.Minute, 20*time.Minute+30*time.Second, factoryUnread())
	review := prItem(false, "example/talkable#12363", "your move")
	review.Since = base.Add(20*time.Minute + 15*time.Second)
	l, ok := Plan(s, st, Pass{Now: base.Add(20*time.Minute + 30*time.Second), Items: factoryUnread(review)(0).Items,
		Unread: []string{needyou.DaemonFactory}})
	if !ok || l.Why != WhyNew || len(l.Notes) != 1 || !l.Notes[0].Sound {
		t.Errorf("the review wait that began in the restart: %+v %v, want it said as new, with a sound", l, ok)
	}
}

// A daemon's list unread for KeepUnread (the factory daemon is down, not
// restarting) has its items forgotten: a review wait that shows then on a
// PR the factory's task held is new, and the task back on the factory's
// list later goes on with the review wait's schedule, as at the nudges'
// first start.
func TestAnUnreadDaemonsItemsAreKeptForKeepUnreadOnly(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	task := prItem(true, "PR-12340", "questions")
	passes(s, st, 0, 5*time.Minute, listed([]needyou.Item{task}))
	passes(s, st, 5*time.Minute, 5*time.Minute+KeepUnread, factoryUnread())
	if _, ok := st.Items[task.Key]; !ok || !st.Unread[needyou.DaemonFactory].Equal(base.Add(5*time.Minute)) {
		t.Fatalf("just before KeepUnread: the task kept %v, the factory unread since %v; want it kept, since 10:05", ok,
			st.Unread[needyou.DaemonFactory])
	}
	passes(s, st, 5*time.Minute+KeepUnread, 30*time.Minute, factoryUnread())
	if _, ok := st.Items[task.Key]; ok || slices.Contains(st.Known, needyou.DaemonFactory) {
		t.Fatalf("after KeepUnread: the task kept, or the factory's list known: %+v %v", st.Items, st.Known)
	}
	review := prItem(false, "example/talkable#12363", "your move")
	l, ok := Plan(s, st, Pass{Now: base.Add(30 * time.Minute), Items: factoryUnread(review)(0).Items, Unread: []string{needyou.DaemonFactory}})
	if !ok || l.Why != WhyNew || len(l.Notes) != 1 || !l.Notes[0].Sound {
		t.Errorf("the review wait after KeepUnread: %+v %v, want it said as new, with a sound", l, ok)
	}
	if l, ok := Plan(s, st, Pass{Now: base.Add(31 * time.Minute), Items: needyou.Merge([]needyou.Item{task}, []needyou.Item{review})}); ok {
		t.Errorf("the task back said %q (notes %+v)", l.Text, l.Notes)
	}
}

// A reminder that falls due while the factory restarts is said once: the
// review wait that stands for the PR says it, and the task back on the
// factory's list goes on from that line, not from its own last one.
func TestAReminderDueDuringAFactoryRestartIsSaidOnce(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	task := prItem(true, "PR-12340", "questions")
	review := prItem(false, "example/talkable#12363", "your move")
	passes(s, st, 0, 14*time.Minute+30*time.Second, listed([]needyou.Item{task}, review))
	got := passes(s, st, 14*time.Minute+30*time.Second, 15*time.Minute+30*time.Second, factoryUnread(review))
	got = append(got, passes(s, st, 15*time.Minute+30*time.Second, 31*time.Minute, listed([]needyou.Item{task}, review))...)
	if want := []string{"15m0s reminder " + review.Key, "30m0s reminder PR-12340"}; !slices.Equal(got, want) {
		t.Errorf("the lines around the restart:\n%q\nwant\n%q", got, want)
	}
}

// A task answered while the factory's list is unread leaves the review
// wait it hid on the list: once the list is read again without the task,
// that wait is said at once, with its sound.
func TestAReviewWaitATaskHidIsSaidWhenTheTaskIsAnsweredInARestart(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	task := prItem(true, "PR-12340", "questions")
	review := prItem(false, "example/talkable#12363", "your move")
	passes(s, st, 0, 20*time.Minute, listed([]needyou.Item{task}, review))
	if got := passes(s, st, 20*time.Minute, 21*time.Minute, factoryUnread(review)); len(got) != 0 {
		t.Errorf("the restart said %q", got)
	}
	l, ok := Plan(s, st, Pass{Now: base.Add(21 * time.Minute), Items: needyou.Merge(nil, []needyou.Item{review})})
	if !ok || l.Why != WhyNew || len(l.Notes) != 1 || !l.Notes[0].Sound || l.Keys[0] != review.Key {
		t.Errorf("the review wait after the task's answer: %+v %v, want it said as new, with a sound", l, ok)
	}
}

// A review wait that begins while the factory restarts, on a PR whose
// fix-lane call has the same key, is new; the call back on the factory's
// list then goes on with its own schedule and is not said as new again.
func TestANewReviewWaitInARestartLeavesTheFixLaneCallItsSchedule(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	call := prItem(true, "example/talkable#12363", "your call")
	review := prItem(false, "example/talkable#12363", "your approval")
	review.Since = base.Add(20*time.Minute + 10*time.Second)
	passes(s, st, 0, 20*time.Minute, listed([]needyou.Item{call}))
	got := passes(s, st, 20*time.Minute, 20*time.Minute+30*time.Second, factoryUnread())
	got = append(got, passes(s, st, 20*time.Minute+30*time.Second, 21*time.Minute, factoryUnread(review))...)
	got = append(got, passes(s, st, 21*time.Minute, 31*time.Minute, listed([]needyou.Item{call}, review))...)
	if want := []string{"20m30s new " + review.Key, "30m0s reminder " + call.Key}; !slices.Equal(got, want) {
		t.Errorf("the lines around the restart:\n%q\nwant\n%q", got, want)
	}
}

// A line the shutdown cut short, about a new review wait that took the
// key of the fix-lane call set aside in the restart, puts the call's entry
// back under its key: the next run hears the review wait anew.
func TestUnsayPutsBackAnEntryANewItemSetAside(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	call := prItem(true, "example/talkable#12363", "your call")
	review := prItem(false, "example/talkable#12363", "your approval")
	review.Since = base.Add(20*time.Minute + 10*time.Second)
	passes(s, st, 0, 20*time.Minute, listed([]needyou.Item{call}))
	passes(s, st, 20*time.Minute, 20*time.Minute+30*time.Second, factoryUnread())
	before := st.Clone()
	l, ok := Plan(s, st, Pass{Now: base.Add(20*time.Minute + 30*time.Second), Items: factoryUnread(review)(0).Items,
		Unread: []string{needyou.DaemonFactory}})
	if !ok || l.Why != WhyNew || len(st.Aside) != 1 {
		t.Fatalf("the new review wait: %+v %v, aside %v", l, ok, st.Aside)
	}
	Unsay(st, before, l, nil)
	if e := st.Items[call.Key]; len(st.Aside) != 0 || !reflect.DeepEqual(e, before.Items[call.Key]) {
		t.Errorf("after Unsay: %+v, aside %v; want the call's entry back under its key", e, st.Aside)
	}
}

// A notification that did not go out (macOS refused it, or it failed)
// does not count: Unnote puts its item's count and turn back, so the first
// one that shows plays the sound; the line still counts as said.
func TestUnnoteForgetsTheNotificationsThatDidNotGoOut(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute)})
	a := pr(12363, "Upgrade Alpine", base)
	before := st.Clone()
	l, ok := Plan(s, st, Pass{Now: base, Items: []needyou.Item{a}})
	if !ok || len(l.Notes) != 1 {
		t.Fatalf("the line: %+v %v", l, ok)
	}
	Unnote(st, before, l, nil)
	if e := st.Items[a.Key]; e.Alerts != 0 || e.Noted != 0 || e.Times != 1 {
		t.Errorf("the entry after its note failed: %+v, want it said, with no note", e)
	}
	l, ok = Plan(s, st, Pass{Now: base.Add(15 * time.Minute), Items: []needyou.Item{a}})
	if !ok || l.Why != WhyReminder || len(l.Notes) != 1 || !l.Notes[0].Sound {
		t.Errorf("the reminder: %+v %v, want its note with the sound", l, ok)
	}
}
