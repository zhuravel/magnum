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
// that waits for your login, a PR in needs_attention). It has a schedule of
// its own, the reminders' steps, since it goes on where the voice and the
// banners stop: on a call, while audio plays, on a locked screen.

// PushRetryAfter is how long the job waits after a push that did not go
// out before it tries again.
const PushRetryAfter = 5 * time.Minute

// pushNames is how many items one push names; it counts the others.
const pushNames = 3

// PushEntry is what the planner keeps of an item it pushes: when it first
// saw it, when a push last covered it (zero for never), how many did, and
// the daemon whose list names it.
type PushEntry struct {
	First  time.Time `json:"first"`
	Last   time.Time `json:"last,omitzero"`
	Times  int       `json:"times,omitempty"`
	Daemon string    `json:"daemon,omitempty"`
}

// Push is one message to the phone: its title, its text and the keys of the
// items it covers. It holds fixed words, repositories' names, PR numbers,
// agent kinds' names, counts and times, never a list's own text.
type Push struct {
	Title   string
	Message string
	Keys    []string
}

// PlanPush is what pass p sends to the phone, and the state after it; call
// it after Plan on the same pass. An item only you can end is pushed at
// once, then at the reminders' steps (Settings.next: RemindAfter from when
// it was first seen, then RemindEvery) until it leaves the list. One push
// covers every such item, whichever is due, and counts as each one's step.
// The quiet hours hold the repeats, not an item's first push; a snooze
// holds both; a locked screen, a call and audio hold nothing. Steps missed
// (a hold, the job down) are one push. An item is known by its PR (else its
// key), so its schedule stays when the other daemon's item names the PR,
// and it stays while its list is not read (KeepUnread).
func PlanPush(s Settings, st *State, p Pass) (Push, bool) {
	var items []needyou.Item
	listed := map[string]bool{}
	for _, it := range p.Items {
		if k := pushKey(it); it.MustAct() && !listed[k] {
			listed[k] = true
			items = append(items, it)
		}
	}
	maps.DeleteFunc(st.Pushes, func(k string, e PushEntry) bool { return !listed[k] && !st.keeps(e.Daemon, p.Now) })
	if len(items) == 0 {
		return Push{}, false
	}
	if st.Pushes == nil {
		st.Pushes = map[string]PushEntry{}
	}
	fresh, due := false, false
	for _, it := range items {
		k := pushKey(it)
		e, ok := st.Pushes[k]
		if !ok {
			e.First = p.Now
		}
		e.First, e.Last, e.Daemon = notAfter(e.First, p.Now), notAfter(e.Last, p.Now), it.Daemon
		st.Pushes[k] = e
		fresh = fresh || e.Last.IsZero()
		due = due || !s.next(Entry{First: e.First, Last: e.Last}).After(p.Now)
	}
	wait := st.PushRetry.After(p.Now) && st.PushRetry.Sub(p.Now) <= PushRetryAfter // a clock that jumped back waits no longer
	if wait || p.Snoozed.After(p.Now) || !fresh && (!due || s.Quiet.In(p.Now)) {
		return Push{}, false
	}
	out := s.pushOf(st, items, p.Now)
	st.PushRetry = time.Time{}
	for _, it := range items {
		k := pushKey(it)
		e := st.Pushes[k]
		e.Last, e.Times = p.Now, e.Times+1
		st.Pushes[k] = e
	}
	return out, true
}

// Unpush undoes what PlanPush counted for a push that did not go out
// (before is st as it was before Plan), and keeps the next try until retry.
func Unpush(st, before *State, retry time.Time) {
	st.Pushes, st.PushRetry = maps.Clone(before.Pushes), retry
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
	var words, keys []string
	oldest := now
	for i, it := range items {
		keys = append(keys, it.Key)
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
		return Push{Title: "magnum needs you", Message: words[0] + withAge(age), Keys: keys}
	}
	if n := len(items) - pushNames; n > 0 {
		words = append(words, fmt.Sprintf("and %d more", n))
	}
	if age != "" {
		words = append(words, "the oldest "+age)
	}
	return Push{Title: fmt.Sprintf("magnum: %d need you", len(items)), Message: strings.Join(words, "; "), Keys: keys}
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
