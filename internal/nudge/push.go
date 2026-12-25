package nudge

import (
	"fmt"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/needyou"
)

// The phone push of what only you can end (needyou.Item.MustAct: a pause
// that waits for your login, a PR in needs_attention) and of a daemon that
// stopped or stands still (Alarm). It has a schedule of its own, the
// reminders' steps up to PushLimit, since it goes on where the voice and
// the banners stop: on a call, while audio plays, on a locked screen.

const (
	// PushLimit is how many steps of one alert the phone gets at most: the
	// first, the reminders (15m, 30m, 1h by default) and then the hourly
	// ones, about five hours in all. The list and the voice go on.
	PushLimit = 8
	// PushTries is how many times one step is tried.
	PushTries = 3
	// PushRetryMax is the longest wait between two tries.
	PushRetryMax = 3 * time.Minute
	// pushNames is how many items one push names; it counts the others.
	pushNames = 3
)

// pushRetries are the waits after a step's first and second failed try.
var pushRetries = [PushTries - 1]time.Duration{time.Minute, PushRetryMax}

// PushEntry is what the planner keeps of an alert it pushes: when it first
// saw it, when its last step ended (zero for never: sent, or its tries all
// failed), how many steps it had and how many the server took, the failed
// tries of the step under way and when the next may go, and the daemon whose
// list names it.
type PushEntry struct {
	First  time.Time `json:"first"`
	Last   time.Time `json:"last,omitzero"`
	Times  int       `json:"times,omitempty"`
	Got    int       `json:"got,omitempty"`
	Tries  int       `json:"tries,omitempty"`
	Retry  time.Time `json:"retry,omitzero"`
	Daemon string    `json:"daemon,omitempty"`
}

// PushAlert is one alert a push covers: what it is about
// (needyou.AlertOf), its key and which try of its step the push is.
type PushAlert struct {
	Kind string
	Key  string
	Try  int

	entry string // its key in State.Pushes
}

// Push is one message to the phone: its title, its text and the alerts it
// covers. It holds fixed words, repositories' names, PR numbers, agent
// kinds' names, counts and times, never a list's own text.
type Push struct {
	Title   string
	Message string
	Alerts  []PushAlert
}

// PushDue reports whether alert e goes to the phone at now: at once while no
// step of it ended, then at the reminders' steps (Settings.next: RemindAfter
// from when it was first seen, then RemindEvery) until PushLimit; a step
// whose try failed when its wait is over. The quiet hours and a snooze (your
// "I know") hold the repeats of an alert the phone got, never its first.
func (s Settings) PushDue(e PushEntry, now, snoozed time.Time) bool {
	if e.Tries > 0 {
		wait := e.Retry.Sub(now)
		return wait <= 0 || wait > PushRetryMax // a clock that jumped back waits no longer
	}
	switch {
	case e.Last.IsZero():
		return true
	case e.Times >= PushLimit:
		return false
	case e.Got > 0 && (s.Quiet.In(now) || snoozed.After(now)):
		return false
	}
	return !s.next(Entry{First: e.First, Last: e.Last}).After(now)
}

// Sent is e after a try at now: an accepted one ends its step, a failed one
// is tried again after a wait, and the last of PushTries ends the step too
// (gaveUp), so the next one goes at the schedule's next step.
func (e PushEntry) Sent(now time.Time, accepted bool) (after PushEntry, gaveUp bool) {
	if !accepted {
		if e.Tries++; e.Tries < PushTries {
			e.Retry = now.Add(pushRetries[e.Tries-1])
			return e, false
		}
		gaveUp = true
	} else {
		e.Got++
	}
	e.Last, e.Times, e.Tries, e.Retry = now, e.Times+1, 0, time.Time{}
	return e, gaveUp
}

// PlanPush is what pass p sends to the phone; call it after Plan on the same
// pass, and Pushed with each one's result. One push covers every item of the
// list only you can end, whichever is due, and counts as each one's step;
// each of p.Alarms has a push of its own. A locked screen, a call and audio
// hold nothing. Steps missed (a hold, the job down) are one push. An item is
// known by its PR (else its key), so its schedule stays when the other
// daemon's item names the PR, and it stays while its list is not read
// (KeepUnread). An alert that ends is forgotten. The phone channel's own
// failure is no push.
func PlanPush(s Settings, st *State, p Pass) []Push {
	var items []needyou.Item
	listed := map[string]bool{}
	for _, it := range p.Items {
		if k := pushKey(it); it.MustAct() && it.Cause != needyou.CausePhone && !listed[k] {
			listed[k] = true
			items = append(items, it)
		}
	}
	for _, a := range p.Alarms {
		listed[a.Key()] = true
	}
	maps.DeleteFunc(st.Pushes, func(k string, e PushEntry) bool { return !listed[k] && !st.keeps(e.Daemon, p.Now) })
	if len(listed) > 0 && st.Pushes == nil {
		st.Pushes = map[string]PushEntry{}
	}
	look := func(k, daemon string) (due bool) {
		e, ok := st.Pushes[k]
		if !ok {
			e.First = p.Now
		}
		e.First, e.Last, e.Daemon = notAfter(e.First, p.Now), notAfter(e.Last, p.Now), daemon
		st.Pushes[k] = e
		return s.PushDue(e, p.Now, p.Snoozed)
	}
	alert := func(kind, key, entry string) PushAlert {
		return PushAlert{Kind: kind, Key: key, Try: st.Pushes[entry].Tries + 1, entry: entry}
	}
	var out []Push
	due := false
	for _, it := range items {
		due = look(pushKey(it), it.Daemon) || due
	}
	if due {
		push := s.pushOf(st, items, p.Now)
		for _, it := range items {
			push.Alerts = append(push.Alerts, alert(needyou.AlertOf(it), it.Key, pushKey(it)))
		}
		out = append(out, push)
	}
	for _, a := range p.Alarms {
		if look(a.Key(), "") {
			push := a.push(p.Now)
			push.Alerts = []PushAlert{alert(a.Kind, a.Key(), a.Key())}
			out = append(out, push)
		}
	}
	return out
}

// Pushed counts a try of u at now in st, and says whether it was the last of
// a step's tries and failed. A try the shutdown cut short is not counted:
// the next run sends it.
func Pushed(st *State, u Push, now time.Time, accepted bool) (gaveUp bool) {
	for _, a := range u.Alerts {
		e, over := st.Pushes[a.entry].Sent(now, accepted)
		st.Pushes[a.entry] = e
		gaveUp = gaveUp || over
	}
	return gaveUp
}

// pushKey is what a pushed item is known by.
func pushKey(it needyou.Item) string {
	if k := it.PRKey(); k != "" {
		return k
	}
	return it.Key
}

// pushOf is the message of items, the first of the list first.
func (s Settings) pushOf(st *State, items []needyou.Item, now time.Time) Push {
	var words []string
	oldest := now
	for i, it := range items {
		if t := since(it, Entry{First: st.Pushes[pushKey(it)].First}); t.Before(oldest) {
			oldest = t
		}
		if i < pushNames {
			words = append(words, s.pushWords(it, now))
		}
	}
	age := Age(now.Sub(oldest))
	if len(items) == 1 {
		if items[0].Kind == needyou.KindPause { // its words say since when
			age = ""
		}
		return Push{Title: "magnum needs you", Message: words[0] + withAge(age)}
	}
	if n := len(items) - pushNames; n > 0 {
		words = append(words, fmt.Sprintf("and %d more", n))
	}
	if age != "" {
		words = append(words, "the oldest "+age)
	}
	return Push{Title: fmt.Sprintf("magnum: %d need you", len(items)), Message: strings.Join(words, "; ")}
}

// plainName is a name a push may hold: a repository's, an agent kind's.
var plainName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// pushWords are an item's fixed words by its kind and cause; a name that
// does not look like one is left out.
func (s Settings) pushWords(it needyou.Item, now time.Time) string {
	if it.Kind == needyou.KindPause {
		if it.Cause == needyou.CauseLeak {
			return "a watch is paused: a review went out under the wrong login"
		}
		name := needyou.PauseName(it.Key)
		if !plainName.MatchString(name) {
			name = "an agent kind"
		}
		return needyou.PauseWords(name, it.Cause, it.Since, now)
	}
	name := repoName(it.Repo, s.Names)
	if !plainName.MatchString(name) {
		name = "PR "
	}
	return fmt.Sprintf("%s#%d %s", name, it.PR, needyou.AttentionWait(it.Cause))
}
