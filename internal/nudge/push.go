package nudge

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/needyou"
)

// The phone push of what only you can end (needyou.Item.MustAct: a pause
// that waits for your login, a PR in needs_attention) and of a daemon that
// stopped or stands still (Alarm). It has schedules of its own, since it
// goes on where the voice and the banners stop: on a call, while audio
// plays, on a locked screen. What stops the work (a pause, a daemon) goes at
// the reminders' steps up to PushLimit; the PRs in needs_attention are calm
// (PushEntry.Calm): a message when a new one appears, one reminder, then one
// a day, each for all of them.

const (
	// PushLimit is how many messages about one cause the phone takes in
	// PushDay at most, also when the cause ends and comes back: the first,
	// the reminders (15m, 30m, 1h by default) and then the hourly ones,
	// about five hours in all. The list and the voice go on.
	PushLimit = 8
	// PushDay is the time PushLimit counts over.
	PushDay = 24 * time.Hour
	// PushTries is how many times one step is tried.
	PushTries = 3
	// PushRetryMax is the longest wait between two tries.
	PushRetryMax = 3 * time.Minute
	// PushStable is how long a cause must be over before its return is a
	// new one, sent at once; an earlier return goes on with its schedule.
	PushStable = time.Hour
	// calmRemind is how long after a calm cause's last message its one
	// reminder goes, calmEvery how long after that each later one.
	calmRemind = time.Hour
	calmEvery  = 24 * time.Hour
	// pushNames is how many items one push names; it counts the others.
	pushNames = 3
	// pushSlack is how much earlier than the first look at a cause its
	// message may have gone: the two senders see it at different times.
	pushSlack = time.Minute
)

// pushRetries are the waits after a step's first and second failed try.
var pushRetries = [PushTries - 1]time.Duration{time.Minute, PushRetryMax}

// LastToday ends the last message PushLimit allows.
const LastToday = "; the last message about it today"

// PushEntry is what a sender (the planner here, the review daemon) keeps of
// a cause it tells the phone of: since when it stands, when its last step
// ended (zero for never: taken, or its tries all failed), when the server
// took its messages in the last PushDay and the last one since it stands
// (Told, zero for none), the first of those since it last was news (News:
// it is new, came back, or a fixer gave its PR back), when a message last
// named it, the failed tries of the step under way and when the
// next may go, since when the cause is over (zero while it stands), the
// daemon whose list names it, and whether it is calm: a PR in
// needs_attention, which stops no other work.
type PushEntry struct {
	First  time.Time   `json:"first"`
	Last   time.Time   `json:"last,omitzero"`
	Heard  []time.Time `json:"heard,omitempty"`
	Told   time.Time   `json:"told,omitzero"`
	News   time.Time   `json:"news,omitzero"`
	Named  time.Time   `json:"named,omitzero"`
	Tries  int         `json:"tries,omitempty"`
	Retry  time.Time   `json:"retry,omitzero"`
	Ended  time.Time   `json:"ended,omitzero"`
	Daemon string      `json:"daemon,omitempty"`
	Calm   bool        `json:"calm,omitempty"`
}

// PushAlert is one alert a push covers: what it is about
// (needyou.AlertOf), its key, which try of its step the push is, and whether
// the push names it, not only counts it.
type PushAlert struct {
	Kind  string
	Key   string
	Try   int
	Named bool

	due bool // its step, not only counted in with another's
}

// Push is one message to the phone: its title, its text and the alerts it
// covers. It holds fixed words, repositories' names, PR numbers, agent
// kinds' names, counts and times, never a list's own text.
type Push struct {
	Title   string
	Message string
	Alerts  []PushAlert
}

// Seen is e of a cause that stands at now: one that is new, or was over for
// PushStable, starts a schedule of its own; the messages of the last PushDay
// count on.
func (e PushEntry) Seen(now time.Time) PushEntry {
	if e.First.IsZero() || !e.Ended.IsZero() && now.Sub(e.Ended) >= PushStable {
		e = PushEntry{First: now, Heard: e.Heard, Daemon: e.Daemon, Calm: e.Calm}
	}
	if !e.Ended.IsZero() {
		e = e.Back()
	}
	e.Ended = time.Time{}
	e.First, e.Last, e.Told = notAfter(e.First, now), notAfter(e.Last, now), notAfter(e.Told, now)
	e.Heard = heardLately(e.Heard, now)
	return e
}

// Back is e of a cause that is news again: a calm one gets its reminder
// again (nextCalm).
func (e PushEntry) Back() PushEntry {
	e.News = time.Time{}
	return e
}

// Over is e of a cause that no longer stands at now, and whether to keep it:
// for PushDay, so a return goes on with its schedule and its count.
func (e PushEntry) Over(now time.Time) (after PushEntry, keep bool) {
	if e.Ended.IsZero() || e.Ended.After(now) {
		e.Ended = now
	}
	return e, now.Sub(e.Ended) < PushDay
}

// With is e with heard, when the server took messages about the cause,
// whoever sent them (the registry's record): one since the cause stands ends
// the step under way.
func (e PushEntry) With(heard []time.Time, now time.Time) PushEntry {
	for _, t := range heard {
		if slices.ContainsFunc(e.Heard, func(h time.Time) bool { return h.Sub(t).Abs() < time.Second }) || t.After(now) {
			continue
		}
		e.Heard = append(slices.Clone(e.Heard), t)
		if e.since(t) && t.After(e.Told) {
			e = e.told(t)
		}
		if e.since(t) && t.After(e.Last) {
			e.Last, e.Tries, e.Retry = t, 0, time.Time{}
		}
	}
	slices.SortFunc(e.Heard, time.Time.Compare)
	e.Heard = heardLately(e.Heard, now)
	return e
}

// told is e once the server took a message about it at t.
func (e PushEntry) told(t time.Time) PushEntry {
	e.Told = t
	if e.News.IsZero() {
		e.News = t
	}
	return e
}

// since reports whether t is a time since the cause stands.
func (e PushEntry) since(t time.Time) bool { return !t.Before(e.First.Add(-pushSlack)) }

// Got reports whether the phone got a message since the cause stands.
func (e PushEntry) Got() bool { return !e.Told.IsZero() }

// LastToday reports whether the next message is the last PushLimit allows.
func (e PushEntry) LastToday() bool { return len(e.Heard) == PushLimit-1 }

// heardLately is heard without the messages older than PushDay.
func heardLately(heard []time.Time, now time.Time) []time.Time {
	return slices.DeleteFunc(slices.Clone(heard), func(t time.Time) bool { return now.Sub(t) >= PushDay })
}

// PushDue reports whether the cause of e, as Seen at now, goes to the phone:
// at once while no step of it ended, then at the reminders' steps
// (Settings.next: RemindAfter from when it was first seen, then
// RemindEvery) or a calm cause's (nextCalm), PushLimit messages in PushDay
// at most; a step whose try failed when its wait is over. The quiet hours and a snooze (your "I know")
// hold the repeats of a cause the phone got, never its first message.
func (s Settings) PushDue(e PushEntry, now, snoozed time.Time) bool {
	switch {
	case len(e.Heard) >= PushLimit:
		return false
	case e.Tries > 0:
		wait := e.Retry.Sub(now)
		return wait <= 0 || wait > PushRetryMax // a clock that jumped back waits no longer
	case e.Last.IsZero():
		return true
	case e.Got() && (s.Quiet.In(now) || snoozed.After(now)):
		return false
	case e.Calm:
		return !e.nextCalm().After(now)
	}
	return !s.next(Entry{First: e.First, Last: e.Last}).After(now)
}

// nextCalm is when calm cause e goes again: calmRemind after its last
// message, until the phone got one that long after the first since the cause
// was news (its one reminder), then calmEvery after the last; calmRemind too
// after a step whose tries all failed. A message about another calm cause
// covers it and puts its own off, so there is one reminder after the last
// change and not one for each cause.
func (e PushEntry) nextCalm() time.Time {
	if e.News.IsZero() || e.Last.After(e.Told) || e.Told.Sub(e.News) < calmRemind-pushSlack {
		return e.Last.Add(calmRemind)
	}
	return e.Last.Add(calmEvery)
}

// Sent is e after a try at now: an accepted one ends its step and counts, a
// failed one is tried again after a wait, and the last of PushTries ends the
// step too (gaveUp), so the next one goes at the schedule's next step. A
// message the server did not take never counts as one the phone got.
func (e PushEntry) Sent(now time.Time, accepted bool) (after PushEntry, gaveUp bool) {
	if !accepted {
		if e.Tries++; e.Tries < PushTries {
			e.Retry = now.Add(pushRetries[e.Tries-1])
			return e, false
		}
		gaveUp = true
	} else {
		e = e.told(now)
		e.Heard = append(slices.Clone(e.Heard), now)
	}
	e.Last, e.Tries, e.Retry = now, 0, time.Time{}
	return e, gaveUp
}

// MayTell reports whether one more message about a cause that keeps no entry
// (a daemon's own stall) may go at now, given when the server took the
// earlier ones: PushLimit in PushDay, and none within the last hour.
func MayTell(heard []time.Time, now time.Time) bool {
	heard = heardLately(heard, now)
	return len(heard) < PushLimit && !slices.ContainsFunc(heard, func(t time.Time) bool { return now.Sub(t) < PushStable })
}

// PlanPush is what pass p sends to the phone; call it after Plan on the same
// pass, and Pushed with each one's result. One push covers the pauses
// when one of them is due, and the PRs in needs_attention when one of those
// is, and counts as the step of each it covers; each of p.Alarms has a push of its own. A locked screen, a call and audio
// hold nothing. Steps missed (a hold, the job down) are one push. An item is
// known by its PR (else its key), so its schedule stays when the other
// daemon's item names the PR, and it stays while its list is not read
// (KeepUnread). One that ends keeps its count for a day (PushEntry.Over).
// p.Heard are the messages the server took, the daemon's too. The phone
// channel's own failure is no push.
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
	for k, e := range st.Pushes {
		if listed[k] || st.keeps(e.Daemon, p.Now) {
			continue
		}
		if e, keep := e.Over(p.Now); keep {
			st.Pushes[k] = e
		} else {
			delete(st.Pushes, k)
		}
	}
	if len(listed) > 0 && st.Pushes == nil {
		st.Pushes = map[string]PushEntry{}
	}
	look := func(k, daemon string, calm bool, since time.Time) (due bool) {
		e, known := st.Pushes[k]
		e = e.Seen(p.Now)
		heard := p.Heard[k]
		if !known && !since.IsZero() && slices.ContainsFunc(heard, func(t time.Time) bool { return !t.Before(since) }) {
			e.First = notAfter(since, p.Now) // the daemon told of it already: its schedule goes on
		}
		e = e.With(heard, p.Now)
		e.Daemon, e.Calm = daemon, calm
		st.Pushes[k] = e
		return s.PushDue(e, p.Now, p.Snoozed)
	}
	var out []Push
	due, covers := map[string]bool{}, map[bool]bool{} // covers: the pauses (false), the calm PRs (true)
	for _, it := range items {
		if look(pushKey(it), it.Daemon, calm(it), it.Since) {
			due[pushKey(it)], covers[calm(it)] = true, true
		}
	}
	if len(due) > 0 {
		items = slices.DeleteFunc(items, func(it needyou.Item) bool { return !covers[calm(it)] })
		out = append(out, s.pushOf(st, items, due, p.Now))
	}
	for _, a := range p.Alarms {
		if k := a.Key(); look(k, "", false, a.Since) {
			push, e := a.push(p.Now), st.Pushes[k]
			if e.LastToday() {
				push.Message += LastToday
			}
			push.Alerts = []PushAlert{{Kind: a.Kind, Key: k, Try: e.Tries + 1, due: true}}
			out = append(out, push)
		}
	}
	return out
}

// Pushed counts a try of u at now in st, and says whether it was the last of
// a step's tries and failed. A try that failed counts for the alerts that
// were due alone: the others lose no step to it. A try the shutdown cut
// short is not counted: the next run sends it.
func Pushed(st *State, u Push, now time.Time, accepted bool) (gaveUp bool) {
	for _, a := range u.Alerts {
		if !accepted && !a.due {
			continue
		}
		e, over := st.Pushes[a.Key].Sent(now, accepted)
		if accepted && a.Named {
			e.Named = now
		}
		st.Pushes[a.Key] = e
		gaveUp = gaveUp || over
	}
	return gaveUp
}

// calm reports whether item it is a PR in needs_attention (PushEntry.Calm).
func calm(it needyou.Item) bool { return it.Kind != needyou.KindPause }

// PushOf is one message about items, whose entries by PR or key are entries:
// PlanPush's words, for the daemon that sends in the nudge job's place.
func (s Settings) PushOf(items []needyou.Item, entries map[string]PushEntry, now time.Time) Push {
	due := map[string]bool{}
	for _, it := range items {
		k := pushKey(it)
		due[k] = s.PushDue(entries[k], now, time.Time{})
	}
	return s.pushOf(&State{Pushes: entries}, items, due, now)
}

// pushKey is what a pushed item is known by.
func pushKey(it needyou.Item) string {
	if k := it.PRKey(); k != "" {
		return k
	}
	return it.Key
}

// pushOf is the message of items, of which due are due. The ones the phone
// has not heard of come first, then those whose last message of the day it
// is, then the others, those not named for the longest time first; it names
// pushNames of them, and says the kinds of the new ones beyond those.
func (s Settings) pushOf(st *State, items []needyou.Item, due map[string]bool, now time.Time) Push {
	rank := func(it needyou.Item) int {
		switch e := st.Pushes[pushKey(it)]; {
		case due[pushKey(it)] && !e.Got():
			return 0
		case due[pushKey(it)] && e.LastToday():
			return 1
		}
		return 2
	}
	items = slices.Clone(items)
	slices.SortStableFunc(items, func(a, b needyou.Item) int {
		return cmp.Or(rank(a)-rank(b), st.Pushes[pushKey(a)].Named.Compare(st.Pushes[pushKey(b)].Named))
	})
	var words, kinds []string
	var push Push
	more, count := 0, map[string]int{}
	oldest := now
	for i, it := range items {
		k := pushKey(it)
		e := st.Pushes[k]
		if t := since(it, Entry{First: e.First}); t.Before(oldest) {
			oldest = t
		}
		switch {
		case i < pushNames:
			w := s.pushWords(it, now)
			if len(items) == 1 && it.Kind != needyou.KindPause { // a pause's words say since when
				w += withAge(Age(now.Sub(oldest)))
			}
			if e.LastToday() {
				w += LastToday
			}
			words = append(words, w)
		case rank(it) == 0:
			kind := needyou.AttentionWait(it.Cause)
			if it.Kind == needyou.KindPause {
				kind = s.pushWords(it, now)
			}
			if count[kind]++; count[kind] == 1 {
				kinds = append(kinds, kind)
			}
		default:
			more++
			if e.LastToday() {
				continue // its last message names it
			}
		}
		if len(e.Heard) < PushLimit {
			push.Alerts = append(push.Alerts, PushAlert{Kind: needyou.AlertOf(it), Key: k, Try: e.Tries + 1, Named: i < pushNames, due: due[k]})
		}
	}
	for _, kind := range kinds {
		if n := count[kind]; n == 1 {
			words = append(words, "1 more "+kind)
		} else {
			words = append(words, fmt.Sprintf("%d more %s", n, strings.Replace(kind, "needs you", "need you", 1)))
		}
	}
	if more > 0 {
		words = append(words, fmt.Sprintf("and %d more", more))
	}
	push.Title = "Magnum needs you"
	if len(items) > 1 {
		push.Title = fmt.Sprintf("Magnum: %d need you", len(items))
		if age := Age(now.Sub(oldest)); age != "" {
			words = append(words, "the oldest "+age)
		}
	}
	push.Message = strings.Join(words, "; ")
	return push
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
		if it.Cause == needyou.CauseSetup {
			name := repoName(needyou.SetupPool(it.Key), s.Names)
			if !plainName.MatchString(name) {
				name = "a repository"
			}
			return needyou.SetupWords(name)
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
