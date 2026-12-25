package nudge

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/needyou"
)

// watched runs a pass every 30 s for as long as last and returns the alarm
// each kind first rang at, "kind@offset".
func watched(st *State, last time.Duration, look func(d time.Duration) DaemonLook) (out []string) {
	prev, kind := base, ""
	for d := time.Duration(0); d <= last; d += 30 * time.Second {
		now := base.Add(d)
		for _, a := range Watch(st, now, prev, []DaemonLook{look(d)}) {
			if a.Kind != kind {
				kind = a.Kind
				out = append(out, kind+"@"+d.String())
			}
		}
		prev = now
	}
	return out
}

// Each of the four is an alarm of its own within a few minutes; a restart, a
// stop of yours, a tick after a wake and a daemon that cannot be told are
// none; one that dies at each start is one.
func TestADaemonThatDoesNoWorkBecomesAnAlarm(t *testing.T) {
	const review, fac = needyou.DaemonReview, needyou.DaemonFactory
	for name, c := range map[string]struct {
		look func(d time.Duration) DaemonLook
		want []string
	}{
		"review stopped":  {func(time.Duration) DaemonLook { return DaemonLook{Daemon: review} }, []string{"review_stopped@3m0s"}},
		"factory stopped": {func(time.Duration) DaemonLook { return DaemonLook{Daemon: fac} }, []string{"factory_stopped@3m0s"}},
		"review quiet": {func(time.Duration) DaemonLook {
			return DaemonLook{Daemon: review, Running: true, Stalled: true, Chance: time.Minute}
		},
			[]string{"review_not_ticking@1m0s"}},
		"factory quiet": {func(time.Duration) DaemonLook {
			return DaemonLook{Daemon: fac, Running: true, Stalled: true, Chance: time.Minute}
		},
			[]string{"factory_not_ticking@1m0s"}},
		"excused": {func(time.Duration) DaemonLook { return DaemonLook{Daemon: review, Excused: true} }, nil},
		"unknown": {func(time.Duration) DaemonLook { return DaemonLook{Daemon: review, Unknown: true} }, nil},
		"a restart": {func(d time.Duration) DaemonLook {
			return DaemonLook{Daemon: review, Running: d > 2*time.Minute, Ticking: d > 4*time.Minute}
		}, nil},
		"it dies at each start": {func(d time.Duration) DaemonLook {
			return DaemonLook{Daemon: review, Running: d%time.Minute == 0}
		}, []string{"review_stopped@3m30s"}},
		"it starts and never ticks": {func(time.Duration) DaemonLook { return DaemonLook{Daemon: review, Running: true} },
			[]string{"review_not_ticking@10m0s"}},
	} {
		if got := watched(&State{}, 15*time.Minute, c.look); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	st := &State{}
	quiet := []DaemonLook{{Daemon: review, Running: true, Stalled: true, Chance: time.Minute}}
	Watch(st, base, base, quiet)
	if got := Watch(st, base.Add(8*time.Hour), base, quiet); len(got) != 0 {
		t.Errorf("the first pass after a night's sleep rang %v", got)
	}
}

// After a wake the old tick is past the threshold at once: the alarm waits
// for the daemon's own interval and its poll's timeout. The gap is one of the
// wall clock, since Go's monotonic one stops while the Mac sleeps.
func TestAfterAWakeADaemonGetsItsChance(t *testing.T) {
	st, wake := &State{}, base.Add(8*time.Hour)
	const chance = 5*time.Minute + 30*time.Second
	prev := base
	for d := time.Duration(0); d <= chance; d += 30 * time.Second {
		got := Watch(st, wake.Add(d), prev, []DaemonLook{{Daemon: needyou.DaemonReview, Running: true, Stalled: true, LastTick: base, Chance: chance}})
		if want := d >= chance; (len(got) > 0) != want {
			t.Errorf("%v after the wake: %v, want an alarm %v", d, got, want)
		}
		prev = wake.Add(d)
	}
	st = &State{}
	now := time.Now()
	Watch(st, now, now, []DaemonLook{{Daemon: needyou.DaemonReview}})
	if since := st.Down[needyou.DaemonReview].Since; since != now.Round(0) {
		t.Errorf("since %v keeps the clock that stops in a sleep", since)
	}
}

// Each daemon's alarm is a message of its own, in fixed words, on the
// alerts' schedule; it ends with the daemon's next tick.
func TestAnAlarmIsAMessageOfItsOwnUntilTheDaemonWorks(t *testing.T) {
	s, st := testSettings(t), &State{}
	alarms := []Alarm{{Kind: needyou.AlertReviewStopped, Daemon: needyou.DaemonReview, Since: base.Add(-time.Hour)},
		{Kind: needyou.AlertFactoryQuiet, Daemon: needyou.DaemonFactory, Since: base.Add(-time.Hour)}}
	pass := func(d time.Duration, a []Alarm) string {
		return push(s, st, Pass{Now: base.Add(d), Items: []needyou.Item{attn(7, "failed", base)}, Alarms: a})
	}
	want := []string{"magnum needs you | shop#7 needs you: its review kept failing",
		"magnum: the review daemon stopped | the review daemon does not run; its last sign of work was at 09:00",
		"magnum: the factory daemon stands still | the factory daemon runs but has not worked since 09:00"}
	if got := strings.Split(pass(0, alarms), "\n"); !slices.Equal(got, want) {
		t.Errorf("pushed %q\nwant   %q", got, want)
	}
	if got := pass(time.Minute, alarms); got != "" {
		t.Errorf("a minute later: %q", got)
	}
	if got := pass(15*time.Minute, alarms[:1]); strings.Contains(got, "factory") || !strings.Contains(got, "review daemon") {
		t.Errorf("the factory works again: %q", got)
	}
}
