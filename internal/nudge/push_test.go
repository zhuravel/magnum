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
// long as it stays; once it ends nothing more goes out, and when it comes
// back it is new. A wait that is not one of these never does.
func TestWhatOnlyYouCanEndIsPushedAtOnceThenOnTheRemindersSchedule(t *testing.T) {
	want := []time.Duration{0, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 3 * time.Hour}
	for name, hold := range map[string]Pass{"free": {}, "locked": {Locked: true}, "on a call": {OnCall: true}, "audio": {Playing: true}} {
		s, st := testSettings(t), &State{}
		at := pushes(s, st, 3*time.Hour, func(d time.Duration) Pass {
			p := hold
			p.Now, p.Items = base.Add(d), []needyou.Item{attn(7, "failed", base)}
			return p
		})
		if !slices.Equal(at, want) {
			t.Errorf("%s: pushed at %v, want %v", name, at, want)
		}
		gone := base.Add(3*time.Hour + time.Minute)
		if got := push(s, st, Pass{Now: gone}); got != "" || len(st.Pushes) != 0 {
			t.Errorf("%s: ended: pushed %q, kept %v", name, got, st.Pushes)
		}
		if got := push(s, st, Pass{Now: gone.Add(time.Minute), Items: []needyou.Item{attn(7, "failed", gone)}}); got == "" {
			t.Errorf("%s: a new attention of the PR was not pushed", name)
		}
	}
	s, st := testSettings(t), &State{}
	if got := push(s, st, Pass{Now: base, Items: []needyou.Item{pr(9, "Topic", base.Add(-9*time.Hour))}}); got != "" {
		t.Errorf("an ordinary wait was pushed: %q", got)
	}
}

// One step pushes one message for everything that is true, whichever of
// them is due, and names at most three.
func TestSeveralAreOnePush(t *testing.T) {
	s, st := testSettings(t), &State{}
	items := []needyou.Item{login("claude", base.Add(-time.Hour), base), attn(7, "failed", base.Add(-40*time.Minute))}
	if got, want := push(s, st, Pass{Now: base, Items: items}), "magnum: 2 need you | log in to claude: its login expired at 09:00; "+
		"shop#7 needs you: its review kept failing; the oldest for 1 hour"; got != want {
		t.Errorf("two: %q\nwant %q", got, want)
	}
	items = append(items, attn(8, "blocked", base), attn(9, "agent_busy", base), attn(10, "a kind of another build", base))
	got := push(s, st, Pass{Now: base.Add(time.Minute), Items: items})
	if want := "magnum: 5 need you | log in to claude: its login expired at 09:00; shop#7 needs you: its review kept failing; " +
		"shop#8 needs you: its judge is blocked; and 2 more; the oldest for 1 hour"; got != want {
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
	items := []needyou.Item{attn(7, "failed", night)}
	var at []string
	for d := time.Duration(0); d <= 10*time.Hour; d += 30 * time.Second {
		if push(s, st, Pass{Now: night.Add(d), Items: items}) != "" {
			at = append(at, night.Add(d).Format("15:04"))
		}
	}
	if want := []string{"23:00", "08:00", "09:00"}; !slices.Equal(at, want) {
		t.Errorf("pushed at %v, want %v", at, want)
	}
	st, items = &State{}, []needyou.Item{attn(7, "failed", base)}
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
	items := []needyou.Item{attn(7, "failed", base)}
	var at []time.Duration
	var gave []bool
	for d := time.Duration(0); d <= 16*time.Minute; d += 30 * time.Second {
		p := Pass{Now: base.Add(d), Items: items}
		for i, u := range PlanPush(s, st, p) {
			if want := len(at)%3 + 1; i > 0 || u.Alerts[0].Try != want || u.Alerts[0].Kind != needyou.AlertAttention || u.Alerts[0].Key != "example/shop#7" {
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

// An alert that stays for days sends PushLimit messages and no more; a new
// one is sent beside it.
func TestAnAlertThatStaysStopsAtTheLimit(t *testing.T) {
	s, st := testSettings(t), &State{}
	s.Quiet = Quiet{}
	items := []needyou.Item{login("claude", base, base)}
	at := pushes(s, st, 48*time.Hour, func(d time.Duration) Pass { return Pass{Now: base.Add(d), Items: items} })
	if len(at) != PushLimit {
		t.Errorf("%d messages in two days, want %d: %v", len(at), PushLimit, at)
	}
	items = append(items, attn(7, "failed", base))
	if got := push(s, st, Pass{Now: base.Add(49 * time.Hour), Items: items}); !strings.Contains(got, "2 need you") {
		t.Errorf("a new alert beside it: %q", got)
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
	for _, items := range [][]needyou.Item{{bad}, {odd}, {pause}, {strange}, {watch}, {bad, odd, pause}} {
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
