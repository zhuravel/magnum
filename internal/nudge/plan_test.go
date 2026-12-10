package nudge

import (
	"fmt"
	"maps"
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
	if got := say(s, st, Pass{Now: base, First: true}); got != "" {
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

// After an item is first said, it is said again 15, 30 and 60 minutes after
// it was first heard, then every hour, and never in between.
func TestRemindersComeAt15And30And60MinutesThenHourly(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Second), First: true})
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
// says one summary line of what still waits; the reminders go on from it.
func TestQuietHoursSayNothingAndEndWithOneSummary(t *testing.T) {
	s, st := testSettings(t), &State{}
	evening := time.Date(2026, 12, 10, 21, 40, 0, 0, time.Local)
	say(s, st, Pass{Now: evening.Add(-time.Minute), First: true})
	items := []needyou.Item{pr(12363, "Upgrade Alpine", evening)}
	if got := say(s, st, Pass{Now: evening, Items: items}); got == "" {
		t.Fatal("a new item before the quiet hours was not said")
	}
	morning := time.Date(2026, 12, 11, 8, 0, 0, 0, time.Local)
	var said []string
	for now := evening.Add(30 * time.Second); now.Before(morning); now = now.Add(30 * time.Second) {
		if now.Equal(evening.Add(80 * time.Minute)) {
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
	want := "Two things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine, for 10 hours."
	if got := say(s, st, Pass{Now: morning, Items: items}); got != want {
		t.Errorf("the end of the quiet hours: %q, want %q", got, want)
	}
	for now := morning.Add(30 * time.Second); now.Before(morning.Add(time.Hour)); now = now.Add(30 * time.Second) {
		if got := say(s, st, Pass{Now: now, Items: items}); got != "" {
			t.Fatalf("%s: %q; the summary covers every item until its next reminder", now.Format("15:04:05"), got)
		}
	}
	if got := say(s, st, Pass{Now: morning.Add(time.Hour), Items: items}); !strings.HasPrefix(got, "Two things wait on you.") {
		t.Errorf("an hour after the summary: %q, want both reminded in one line", got)
	}
}

// A snooze says nothing while it lasts and its end says one summary; a
// pass while nothing waits ends the hold without a word.
func TestASnoozeSaysNothingAndEndsWithOneSummary(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute), First: true})
	until := base.Add(time.Hour)
	items := []needyou.Item{pr(12363, "Upgrade Alpine", base.Add(5*time.Minute))}
	for now := base; now.Before(until); now = now.Add(30 * time.Second) {
		var in []needyou.Item
		if now.After(base.Add(5 * time.Minute)) {
			in = items
		}
		if got := say(s, st, Pass{Now: now, Items: in, Snoozed: until}); got != "" {
			t.Fatalf("%s while snoozed: %q", now.Format("15:04:05"), got)
		}
	}
	want := "One thing waits on you: talkable twelve three sixty-three Upgrade Alpine, for 55 minutes."
	if got := say(s, st, Pass{Now: until, Items: items, Snoozed: until}); got != want {
		t.Errorf("the snooze's end: %q, want %q", got, want)
	}
	st2 := &State{}
	say(s, st2, Pass{Now: base, Snoozed: until, First: true})
	if got := say(s, st2, Pass{Now: until}); got != "" || st2.Held {
		t.Errorf("a snooze that ends with nothing waiting: %q, held %v", got, st2.Held)
	}
}

// While the screen is locked nothing is said; the first unlocked pass says
// one summary.
func TestALockedScreenHoldsTheLinesAndTheUnlockSaysOneSummary(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute), First: true})
	items := []needyou.Item{pr(12363, "Upgrade Alpine", base), pr(346, "Fix the footer", base.Add(time.Minute))}
	for now := base; now.Before(base.Add(40 * time.Minute)); now = now.Add(30 * time.Second) {
		if got := say(s, st, Pass{Now: now, Items: items, Locked: true}); got != "" {
			t.Fatalf("said %q while the screen was locked", got)
		}
	}
	want := "Two things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine, for 40 minutes."
	if got := say(s, st, Pass{Now: base.Add(40 * time.Minute), Items: items}); got != want {
		t.Errorf("the unlock: %q, want %q", got, want)
	}
}

// The first pass after the command starts names what already waits in one
// summary, not one line per item; a saved state that knows them all says
// nothing on a restart, and goes on with their reminders.
func TestTheFirstPassAfterTheStartSaysOneSummary(t *testing.T) {
	s, st := testSettings(t), &State{}
	items := []needyou.Item{
		pr(12363, "Upgrade Alpine", base.Add(-3*time.Hour)),
		pr(346, "Fix the footer", base.Add(-time.Hour)),
		{Key: "11", Kind: needyou.KindTask, Task: 11, Wait: "questions", Topic: "Add Tailwind tokens", Since: base.Add(-10 * time.Minute)},
	}
	want := "Three things wait on you. The oldest, talkable twelve three sixty-three Upgrade Alpine, for 3 hours."
	if got := say(s, st, Pass{Now: base, Items: items, First: true}); got != want {
		t.Errorf("the first pass: %q, want %q", got, want)
	}
	if got := say(s, st, Pass{Now: base.Add(30 * time.Second), Items: items}); got != "" {
		t.Errorf("the pass after the first: %q", got)
	}
	saved := st.Clone()
	if got := say(s, saved, Pass{Now: base.Add(time.Minute), Items: items, First: true}); got != "" {
		t.Errorf("a restart whose saved state knows every item said %q", got)
	}
	if got := say(s, saved, Pass{Now: base.Add(15 * time.Minute), Items: items}); !strings.HasPrefix(got, "Three things wait on you.") {
		t.Errorf("the reminders after a restart: %q", got)
	}
}

// An item that leaves the list is dropped from the state; when it comes
// back it is new again.
func TestAnItemThatLeavesTheListIsForgotten(t *testing.T) {
	s, st := testSettings(t), &State{}
	say(s, st, Pass{Now: base.Add(-time.Minute), First: true})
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
	say(s, st, Pass{Now: base.Add(-time.Minute), First: true})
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
	say(s, st, Pass{Now: base.Add(-time.Minute), First: true})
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
	say(s, st, Pass{Now: base.Add(-time.Minute), First: true})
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
	l, ok = Plan(s, st, Pass{Now: base, Items: items, First: true})
	var keys []string
	for _, n := range l.Notes {
		if !n.Sound {
			t.Errorf("the first note of %s has no sound", n.Key)
		}
		keys = append(keys, n.Key)
	}
	wantKeys := []string{"example/talkable#100", "example/talkable#101", "example/talkable#102", "example/talkable#103", "example/talkable#104"}
	if !ok || !strings.HasPrefix(l.Text, "Seven things wait on you.") || !slices.Equal(keys, wantKeys) {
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
	say(s, st, Pass{Now: base.Add(-time.Minute), First: true})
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
	first := Pass{Now: base, First: true, Items: reviewOnly, Unread: []string{needyou.DaemonFactory}}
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
	say(s, st, Pass{Now: base.Add(-time.Minute), First: true})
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
	say(s, st, Pass{Now: base.Add(-time.Minute), First: true})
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
		say(s, st, Pass{Now: base.Add(-time.Minute), First: true})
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
	say(s, st, Pass{Now: base.Add(-time.Minute), First: true})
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
	l, ok = Plan(s, st, Pass{Now: base.Add(30 * time.Second), Items: []needyou.Item{a, b}})
	if !ok || l.Why != WhyNew || len(l.Notes) != 1 || l.Notes[0].Key != b.Key || !l.Notes[0].Sound {
		t.Errorf("the next line: %q, notes %+v; want b new again, with a sound", l.Text, l.Notes)
	}
	l, ok = Plan(s, st, Pass{Now: base.Add(time.Minute), Items: []needyou.Item{a, b}})
	if !ok || len(l.Notes) != 1 || l.Notes[0].Key != a.Key || l.Notes[0].Sound {
		t.Errorf("the line after: %q, notes %+v; want a said, its note without a sound", l.Text, l.Notes)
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
		l, ok := Plan(s, st, Pass{Now: base.Add(at), Items: items, First: i == 0})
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
