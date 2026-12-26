package nudge

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/needyou"
)

// attn is a PR of example/shop in needs_attention for cause since since, as
// the review daemon's part of the list has it.
func attn(n int, cause string, since time.Time) needyou.Item {
	key, wait := fmt.Sprintf("example/shop#%d", n), needyou.AttentionWait(cause)
	return needyou.Item{Key: key, Kind: needyou.KindPR, Line: key + " " + wait, Wait: wait, Repo: "example/shop", PR: n, Since: since,
		Daemon: needyou.DaemonReview, Cause: cause}
}

func login(name string, since, now time.Time) needyou.Item {
	it := needyou.Pause(name, needyou.CauseLogin, since, now)
	it.Daemon = needyou.DaemonReview
	return it
}

// push is one pass of the nudge job as it runs it, whose messages the
// server takes: Plan, then PlanPush, then Pushed; "" for no push.
func push(s Settings, st *State, p Pass) string { return try(s, st, p, true) }

// try is push with whether the server takes the messages.
func try(s Settings, st *State, p Pass, accepted bool) string {
	Plan(s, st, p)
	var out []string
	for _, u := range PlanPush(s, st, p) {
		Pushed(st, u, p.Now, accepted)
		out = append(out, u.Title+" | "+u.Message)
	}
	return strings.Join(out, "\n")
}

// pushes are the offsets from base at which a pass every 30 s pushes
// items, up to last.
func pushes(s Settings, st *State, last time.Duration, pass func(d time.Duration) Pass) (at []time.Duration) {
	for d := time.Duration(0); d <= last; d += 30 * time.Second {
		if push(s, st, pass(d)) != "" {
			at = append(at, d)
		}
	}
	return at
}

// What only you can end reaches the phone at once, on a locked screen, on a
// call and while audio plays too, then on the reminders' schedule for as
// long as it stays (a pause; a stuck PR's is calmer:
// TestStuckPRsGoTogetherAndSeldom); once it ends nothing more goes out, and when it comes
// back after a stable hour it is new. A wait that is not one of these never does.
func TestWhatOnlyYouCanEndIsPushedAtOnceThenOnTheRemindersSchedule(t *testing.T) {
	want := []time.Duration{0, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 3 * time.Hour}
	for name, hold := range map[string]Pass{"free": {}, "locked": {Locked: true}, "on a call": {OnCall: true}, "audio": {Playing: true}} {
		s, st := testSettings(t), &State{}
		at := pushes(s, st, 3*time.Hour, func(d time.Duration) Pass {
			p := hold
			p.Now, p.Items = base.Add(d), []needyou.Item{login("claude", base, base)}
			return p
		})
		if !slices.Equal(at, want) {
			t.Errorf("%s: pushed at %v, want %v", name, at, want)
		}
		gone := base.Add(3*time.Hour + time.Minute)
		if got := push(s, st, Pass{Now: gone}); got != "" {
			t.Errorf("%s: ended: pushed %q, kept %v", name, got, st.Pushes)
		}
		if got := push(s, st, Pass{Now: gone.Add(time.Hour), Items: []needyou.Item{login("claude", gone, gone)}}); got == "" {
			t.Errorf("%s: a new pause was not pushed", name)
		}
	}
	s, st := testSettings(t), &State{}
	if got := push(s, st, Pass{Now: base, Items: []needyou.Item{pr(9, "Topic", base.Add(-9*time.Hour))}}); got != "" {
		t.Errorf("an ordinary wait was pushed: %q", got)
	}
}

// One step pushes one message for the pauses and the stuck PRs that are due,
// with the others of their sort, and names at most three.
func TestSeveralAreOnePush(t *testing.T) {
	s, st := testSettings(t), &State{}
	items := []needyou.Item{login("claude", base.Add(-time.Hour), base), attn(7, "failed", base.Add(-40*time.Minute))}
	if got, want := push(s, st, Pass{Now: base, Items: items}), "magnum: 2 need you | log in to claude: its login expired at 09:00; "+
		"shop#7 needs you: its review kept failing; the oldest for 1 hour"; got != want {
		t.Errorf("two: %q\nwant %q", got, want)
	}
	items = append(items, attn(8, "blocked", base), attn(9, "agent_busy", base), attn(10, "a kind of another build", base))
	got := push(s, st, Pass{Now: base.Add(time.Minute), Items: items})
	if want := "magnum: 4 need you | shop#8 needs you: its judge is blocked; shop#9 needs you: an agent of its last round is stuck; " +
		"shop#10 needs you: its review stopped; and 1 more; the oldest for 41 minutes"; got != want {
		t.Errorf("five: %q\nwant %q", got, want)
	}
	n := 0
	for d := time.Minute + 30*time.Second; d <= 3*time.Hour; d += 30 * time.Second {
		if push(s, st, Pass{Now: base.Add(d), Items: items}) != "" {
			n++
		}
	}
	if n > 7 { // their schedules lie a minute apart, and one push is every item's
		t.Errorf("%d pushes in 3 hours for five items", n)
	}
	one := push(s, &State{}, Pass{Now: base, Items: items[1:2]})
	if want := "magnum needs you | shop#7 needs you: its review kept failing, for 40 minutes"; one != want {
		t.Errorf("one: %q\nwant %q", one, want)
	}
	if got := push(s, &State{}, Pass{Now: base, Items: items[:1]}); got != "magnum needs you | log in to claude: its login expired at 09:00" {
		t.Errorf("a pause: %q", got)
	}
}

// Quiet hours and a snooze, your "I know", hold the repeats of an alert the
// phone got, never its first message; their end pushes once.
func TestQuietHoursHoldTheRepeatsNotTheFirstPush(t *testing.T) {
	s, st := testSettings(t), &State{}
	night := time.Date(2026, 12, 10, 23, 0, 0, 0, time.Local)
	items := []needyou.Item{login("claude", night, night)}
	var at []string
	for d := time.Duration(0); d <= 10*time.Hour; d += 30 * time.Second {
		if push(s, st, Pass{Now: night.Add(d), Items: items}) != "" {
			at = append(at, night.Add(d).Format("15:04"))
		}
	}
	if want := []string{"23:00", "08:00", "09:00"}; !slices.Equal(at, want) {
		t.Errorf("pushed at %v, want %v", at, want)
	}
	st, items, at = &State{}, []needyou.Item{attn(7, "failed", night)}, nil
	for d := time.Duration(0); d <= 34*time.Hour; d += 30 * time.Second {
		if push(s, st, Pass{Now: night.Add(d), Items: items}) != "" {
			at = append(at, night.Add(d).Format("15:04"))
		}
	}
	if want := []string{"23:00", "08:00", "08:00"}; !slices.Equal(at, want) {
		t.Errorf("a stuck PR: pushed at %v, want %v", at, want)
	}
	st, items = &State{}, []needyou.Item{login("claude", base, base)}
	snoozed := base.Add(time.Hour)
	if got := push(s, st, Pass{Now: base, Snoozed: snoozed, Items: items}); got == "" {
		t.Error("a snooze held a new alert")
	}
	if got := push(s, st, Pass{Now: base.Add(20 * time.Minute), Snoozed: snoozed, Items: items}); got != "" {
		t.Errorf("snoozed: %q", got)
	}
	if got := push(s, st, Pass{Now: snoozed, Snoozed: snoozed, Items: items}); got == "" {
		t.Error("the snooze's end pushed nothing")
	}
}

// A restart reads the state back: the schedule goes on, nothing is pushed
// again, and steps missed while it was down are one push. While the review
// daemon's list is not read (its restart) its items keep their schedule.
func TestARestartKeepsThePushSchedule(t *testing.T) {
	s, st := testSettings(t), &State{}
	items := []needyou.Item{attn(7, "failed", base), attn(8, "blocked", base)}
	push(s, st, Pass{Now: base, Items: items})
	again := func(st *State) *State {
		b, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		out := &State{}
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	st = again(st)
	if got := push(s, st, Pass{Now: base.Add(time.Minute), Items: items}); got != "" {
		t.Errorf("a restart pushed again: %q", got)
	}
	st = again(st)
	if at := pushes(s, st, 10*time.Minute, func(d time.Duration) Pass { return Pass{Now: base.Add(3*time.Hour + d), Items: items} }); len(at) != 1 {
		t.Errorf("after three hours down it pushed at %v, want once", at)
	}
	now := base.Add(3*time.Hour + 11*time.Minute)
	if got := push(s, st, Pass{Now: now, Unread: []string{needyou.DaemonReview}}); got != "" {
		t.Errorf("an unread list pushed %q", got)
	}
	if got := push(s, st, Pass{Now: now.Add(time.Minute), Items: items}); got != "" {
		t.Errorf("a list read again pushed %q", got)
	}
}

// A step whose message the server does not take is tried three times, one
// and three minutes apart, and then waits for the schedule's next step; an
// accepted one ends the failure.
func TestAFailedPushHasThreeTriesAStep(t *testing.T) {
	s, st := testSettings(t), &State{}
	items := []needyou.Item{login("claude", base, base)}
	var at []time.Duration
	var gave []bool
	for d := time.Duration(0); d <= 16*time.Minute; d += 30 * time.Second {
		p := Pass{Now: base.Add(d), Items: items}
		for i, u := range PlanPush(s, st, p) {
			if want := len(at)%3 + 1; i > 0 || u.Alerts[0].Try != want || u.Alerts[0].Kind != needyou.AlertLogin || u.Alerts[0].Key != "pause:claude" {
				t.Errorf("at %v: %+v, want try %d", d, u.Alerts, want)
			}
			at, gave = append(at, d), append(gave, Pushed(st, u, p.Now, false))
		}
	}
	if want := []time.Duration{0, time.Minute, 4 * time.Minute, 15 * time.Minute, 16 * time.Minute}; !slices.Equal(at, want) {
		t.Errorf("tried at %v, want %v", at, want)
	}
	if want := []bool{false, false, true, false, false}; !slices.Equal(gave, want) {
		t.Errorf("gave up %v, want %v", gave, want)
	}
}

// inADay is the most messages any 24 hours of at hold.
func inADay(at []time.Duration) (most int) {
	for i := range at {
		n := 0
		for _, d := range at[i:] {
			if d-at[i] < PushDay {
				n++
			}
		}
		most = max(most, n)
	}
	return most
}

// The limit belongs to the cause for a day, whether it stays or comes and
// goes: a login pause that is lifted and set again, a daemon that ticks now
// and then. The last message says so.
func TestACausesLimitHoldsForADayAlsoWhenItComesAndGoes(t *testing.T) {
	for name, stands := range map[string]func(d time.Duration) bool{
		"stays":                    func(time.Duration) bool { return true },
		"4 minutes on, 1 off":      func(d time.Duration) bool { return d%(5*time.Minute) < 4*time.Minute },
		"back after a stable hour": func(d time.Duration) bool { return d%(2*time.Hour) < 30*time.Minute },
	} {
		for _, what := range []string{"login", "alarm"} {
			s, st := testSettings(t), &State{}
			s.Quiet = Quiet{}
			var at []time.Duration
			var last string
			for d := time.Duration(0); d <= 48*time.Hour; d += 30 * time.Second {
				p := Pass{Now: base.Add(d)}
				if stands(d) && what == "login" {
					p.Items = []needyou.Item{login("claude", base, base)}
				} else if stands(d) {
					p.Alarms = []Alarm{{Kind: needyou.AlertReviewQuiet, Daemon: needyou.DaemonReview, Since: base}}
				}
				if got := push(s, st, p); got != "" {
					at = append(at, d)
					if len(at) == PushLimit {
						last = got
					} else if len(at) < PushLimit && strings.Contains(got, "last message") {
						t.Errorf("%s, %s: message %d says it is the last: %q", name, what, len(at), got)
					}
				}
			}
			if n := inADay(at); n != PushLimit {
				t.Errorf("%s, %s: %d messages in 24 hours, want %d: %v", name, what, n, PushLimit, at)
			}
			if !strings.HasSuffix(last, "; the last message about it today") {
				t.Errorf("%s, %s: the last message: %q", name, what, last)
			}
		}
	}
}

// A return within the stable hour goes on with the schedule, a later one is
// new and goes at once.
func TestAReturnIsNewOnlyAfterAStableHour(t *testing.T) {
	for off, want := range map[time.Duration]bool{5 * time.Minute: false, time.Hour: true} {
		s, st := testSettings(t), &State{}
		items := []needyou.Item{login("claude", base, base)}
		push(s, st, Pass{Now: base, Items: items})
		push(s, st, Pass{Now: base.Add(time.Minute)})
		back := base.Add(time.Minute + off)
		if got := push(s, st, Pass{Now: back, Items: items}); (got != "") != want {
			t.Errorf("back after %v: %q, want a message %v", off, got, want)
		}
	}
}

// New items are named first, each by its kind, whatever old ones the list
// holds; those that do not fit are said by their kind.
func TestANewItemIsAlwaysNamed(t *testing.T) {
	s, st := testSettings(t), &State{}
	items := []needyou.Item{attn(1, "failed", base), attn(2, "failed", base), attn(3, "failed", base)}
	push(s, st, Pass{Now: base, Items: items})
	items = append(items, attn(4, "blocked", base))
	got := push(s, st, Pass{Now: base.Add(time.Minute), Items: items})
	if !strings.HasPrefix(got, "magnum: 4 need you | shop#4 needs you: its judge is blocked; ") || !strings.Contains(got, "and 1 more") {
		t.Errorf("a new one beside three: %q", got)
	}
	items = append(items, attn(5, "blocked", base), attn(6, "failed", base), attn(7, "agent_busy", base), attn(8, "blocked", base), attn(9, "blocked", base))
	got = push(s, st, Pass{Now: base.Add(2 * time.Minute), Items: items})
	for _, want := range []string{"shop#5 needs you: its judge is blocked; shop#6 ", "shop#7 ", "2 more need you: its judge is blocked", "and 4 more"} {
		if !strings.Contains(got, want) {
			t.Errorf("five new ones: %q, want %q", got, want)
		}
	}
}

// What the daemon sent counts: the job that comes back goes on with its
// schedule, and a try of its own that failed ends with it. A failed message
// takes no step from an alert that was not due.
func TestTheDaemonsMessagesCount(t *testing.T) {
	s, st := testSettings(t), &State{}
	items := []needyou.Item{login("claude", base, base)}
	heard := map[string][]time.Time{"pause:claude": {base.Add(time.Minute)}}
	if got := push(s, st, Pass{Now: base.Add(5 * time.Minute), Items: items, Heard: heard}); got != "" {
		t.Errorf("told again: %q", got)
	}
	if got := push(s, st, Pass{Now: base.Add(15 * time.Minute), Items: items, Heard: heard}); got == "" {
		t.Error("the first reminder did not go")
	}
	before := st.Pushes["pause:claude"]
	items = append(items, login("codex", base, base))
	if got := try(s, st, Pass{Now: base.Add(16 * time.Minute), Items: items, Heard: heard}, false); !strings.Contains(got, "2 need you") {
		t.Errorf("the new one: %q", got)
	}
	if after := st.Pushes["pause:claude"]; after.Tries != 0 || !after.Last.Equal(before.Last) {
		t.Errorf("a failed message moved the other's schedule: %+v, was %+v", after, before)
	}
	heard["pause:codex"] = []time.Time{base.Add(16*time.Minute + 30*time.Second)}
	if got := push(s, st, Pass{Now: base.Add(17 * time.Minute), Items: items, Heard: heard}); got != "" {
		t.Errorf("the daemon's message did not end the step: %q", got)
	}
}

// The failure of the phone channel itself is no message to the phone.
func TestThePhonesOwnFailureIsNotPushed(t *testing.T) {
	if got := push(testSettings(t), &State{}, Pass{Now: base, Items: []needyou.Item{needyou.PhonePause("refused", base, base)}}); got != "" {
		t.Errorf("pushed %q", got)
	}
}

// The phone gets fixed words, a repository's name and a PR's number, a
// kind's name and times alone: whatever a list says in its other fields (a
// title, a screen's line, the review's error), and a name that is not one,
// stays off it.
func TestAPushHoldsNoTextOfAPROrAScreen(t *testing.T) {
	const title, screen = "Rotate the signing keys", "Please run /login · ~/secrets"
	bad := attn(7, "blocked", base)
	bad.Topic, bad.Words, bad.Wait, bad.Line, bad.Report = title, screen, "needs you: "+screen, "example/shop#7 "+screen, "/home/alice/r.md"
	odd := attn(8, screen, base)
	odd.Repo = "example/" + title
	pause := login("claude", base, base)
	pause.Line, pause.Wait, pause.Words = screen, screen, screen
	strange := login(screen, base, base)
	watch := needyou.PauseWatch("alice", base, base)
	setup := needyou.SharedSetup("example/shop", "0a1b2c3d", "2 slots", screen, base, base)
	if got, want := push(testSettings(t), &State{}, Pass{Now: base, Items: []needyou.Item{setup}}), "one setup failure stops several slots of shop"; !strings.Contains(got, want) {
		t.Errorf("a shared setup failure says %q, want %q", got, want)
	}
	for _, items := range [][]needyou.Item{{bad}, {odd}, {pause}, {strange}, {watch}, {setup}, {bad, odd, pause, setup}} {
		got := push(testSettings(t), &State{}, Pass{Now: base, Items: items})
		if got == "" {
			t.Fatalf("no push for %+v", items)
		}
		for _, no := range []string{title, "Rotate", screen, "/login", "secrets", "alice", ".md", "example/"} {
			if strings.Contains(got, no) {
				t.Errorf("the push holds %q: %q", no, got)
			}
		}
	}
}

// Stuck PRs stop no other work, so they must not teach you to ignore the
// phone: a message when a new one appears, one reminder an hour after the
// last change, then one a day, each for all of them. A pause's repeats name
// none of them.
func TestStuckPRsGoTogetherAndSeldom(t *testing.T) {
	s, st := testSettings(t), &State{}
	s.Quiet = Quiet{}
	at := map[time.Duration]string{}
	for d := time.Duration(0); d <= 73*time.Hour; d += 30 * time.Second {
		now := base.Add(d)
		items := []needyou.Item{attn(1, "failed", base), attn(2, "blocked", base)}
		if d >= 40*time.Minute {
			items = append(items, attn(3, "agent_busy", base.Add(40*time.Minute)))
		}
		if got := push(s, st, Pass{Now: now, Items: items}); got != "" {
			at[d] = got
		}
	}
	h := time.Hour
	want := []time.Duration{0, 40 * time.Minute, h + 40*time.Minute, 25*h + 40*time.Minute, 49*h + 40*time.Minute}
	if got := slices.Sorted(maps.Keys(at)); !slices.Equal(got, want) {
		t.Fatalf("pushed at %v, want %v", got, want)
	}
	if !strings.HasPrefix(at[40*time.Minute], "magnum: 3 need you | shop#3 needs you: an agent of its last round is stuck; shop#1 ") {
		t.Errorf("the new one: %q", at[40*time.Minute])
	}
	for d, got := range at {
		if d >= h && (!strings.Contains(got, "shop#1 ") || !strings.Contains(got, "shop#2 ") || !strings.Contains(got, "shop#3 ")) {
			t.Errorf("at %v: %q, want all three", d, got)
		}
	}

	st = &State{}
	items := []needyou.Item{login("claude", base, base), attn(1, "failed", base)}
	push(s, st, Pass{Now: base, Items: items})
	if got := push(s, st, Pass{Now: base.Add(15 * time.Minute), Items: items}); !strings.HasPrefix(got, "magnum needs you | log in to claude") || strings.Contains(got, "shop#1") {
		t.Errorf("the pause's reminder: %q", got)
	}
}

// A stuck PR the phone never got is tried again each hour, not each day.
func TestAStuckPRThePhoneNeverGotIsTriedEachHour(t *testing.T) {
	s, st := testSettings(t), &State{}
	s.Quiet = Quiet{}
	tried := map[int]bool{}
	for d := time.Duration(0); d < 6*time.Hour; d += 30 * time.Second {
		if try(s, st, Pass{Now: base.Add(d), Items: []needyou.Item{attn(7, "failed", base)}}, false) != "" {
			tried[int(d/time.Hour)] = true
		}
	}
	if len(tried) != 6 {
		t.Errorf("tried in the hours %v, want all six", slices.Sorted(maps.Keys(tried)))
	}
}

// The day's wait comes only after a reminder the phone got since the last
// news of the PR: one that comes back is news, and a refused reminder is
// none.
func TestAStuckPRWaitsADayOnlyAfterItsReminder(t *testing.T) {
	const m, h = time.Minute, time.Hour
	always := func(time.Duration) bool { return true }
	for name, c := range map[string]struct {
		stands, taken func(d time.Duration) bool
		want          []time.Duration // the accepted messages
	}{
		"back within the stable hour": {func(d time.Duration) bool { return d < 65*m || d >= 90*m }, always, []time.Duration{0, h, 2 * h, 3 * h, 27 * h}},
		"back after it":               {func(d time.Duration) bool { return d < 65*m || d >= 126*m }, always, []time.Duration{0, h, 126 * m, 186 * m, 24*h + 186*m}},
		"its reminder refused":        {always, func(d time.Duration) bool { return d < 50*m || d > 70*m }, []time.Duration{0, 124 * m, 24*h + 124*m}},
		"a day's message refused":     {always, func(d time.Duration) bool { return d < 24*h || d > 25*h+10*m }, []time.Duration{0, h, 26*h + 4*m}},
	} {
		s, st := testSettings(t), &State{}
		s.Quiet = Quiet{}
		var at []time.Duration
		for d := time.Duration(0); d <= 28*h; d += 30 * time.Second {
			p := Pass{Now: base.Add(d)}
			if c.stands(d) {
				p.Items = []needyou.Item{attn(1, "failed", base)}
			}
			if try(s, st, p, c.taken(d)) != "" && c.taken(d) {
				at = append(at, d)
			}
		}
		if !slices.Equal(at, c.want) {
			t.Errorf("%s: messages at %v, want %v", name, at, c.want)
		}
	}
}

// A message names three, so the next one names those it left out.
func TestEveryStuckPRIsNamedInTurn(t *testing.T) {
	s, st := testSettings(t), &State{}
	s.Quiet = Quiet{}
	var items []needyou.Item
	for n := 1; n <= 7; n++ {
		items = append(items, attn(n, "failed", base))
	}
	named := map[int]int{}
	for i, d := range []time.Duration{0, time.Hour, 25 * time.Hour} {
		got := push(s, st, Pass{Now: base.Add(d), Items: items})
		for n := 1; n <= 7; n++ {
			if strings.Contains(got, fmt.Sprintf("shop#%d ", n)) {
				named[n]++
			}
		}
		if i == 1 && !strings.Contains(got, "shop#4 needs you: its review kept failing; shop#5 needs you: its review kept failing; shop#6 ") {
			t.Errorf("the second: %q", got)
		}
	}
	if len(named) != 7 {
		t.Errorf("named %v of seven in three messages", named)
	}
}
