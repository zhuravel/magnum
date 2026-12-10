// Package nudge decides when magnum tells you, aloud and in a notification,
// that something waits on you (needyou's list), and what it says: a new
// item at once, then reminders on a schedule until it leaves the list,
// several at once as one line, nothing in quiet hours, on quiet days, while
// snoozed or while the screen is locked, and one summary line when such a
// hold ends. `magnum nudge run` runs the planner every pass and speaks and
// posts what it returns; the voice and the notifier are the operator's
// commands, never this package's.
//
// It imports the standard library and needyou only: the planner is pure.
package nudge

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/needyou"
)

// MaxNotes is how many notifications one line posts at most: a summary of
// more due items posts those that went longest without one, so they take
// turns.
const MaxNotes = 5

// Settings are [nudge]'s keys the planner reads.
type Settings struct {
	// RemindAfter are the reminders after an item is first heard, in
	// rising order (15m, 30m, 1h); RemindEvery the reminders after the last
	// of them, from the last time the item was said (an hour when unset).
	RemindAfter []time.Duration
	RemindEvery time.Duration
	// Openers are said before a line about one item or new items, in turn.
	Openers []string
	// Names rename a repository aloud and in a notification, by its
	// "owner/name" or its name (repoName).
	Names map[string]string
	// Quiet are the quiet hours and days.
	Quiet Quiet
}

// Entry is what the planner knows of one item it heard: when it first
// heard it, when it last named it in a line (zero while a hold kept it from
// being said), how many lines named it, how many notifications went out
// for it and the turn of its last one (State.Notes), the daemon whose list
// names it (needyou.Item.Daemon) and its PR (needyou.Item.PRKey).
type Entry struct {
	First  time.Time `json:"first"`
	Last   time.Time `json:"last,omitzero"`
	Times  int       `json:"times,omitempty"`
	Alerts int       `json:"alerts,omitempty"`
	Noted  int       `json:"noted,omitempty"`
	Daemon string    `json:"daemon,omitempty"`
	PR     string    `json:"pr,omitempty"`
}

// State is what the planner keeps between passes, which `magnum nudge run`
// saves so that a restart does not say everything again: each listed
// item's Entry by its key, the next opener's index, how many notifications
// went out (each one's turn, Entry.Noted), whether a hold kept a pass
// silent (the next free pass then says one summary), and the daemons whose
// lists the last pass did not read (Pass.Unread).
type State struct {
	Items  map[string]Entry `json:"items"`
	Opener int              `json:"opener,omitempty"`
	Notes  int              `json:"notes,omitempty"`
	Held   bool             `json:"held,omitempty"`
	Unread []string         `json:"unread,omitempty"`
}

// Clone is a copy of st that shares nothing with it.
func (st *State) Clone() *State {
	if st == nil {
		return &State{}
	}
	c := *st
	c.Items = maps.Clone(st.Items)
	c.Unread = slices.Clone(st.Unread)
	return &c
}

// Pass is one look at the list: its time (in local time: quiet hours are
// local), the items that wait (oldest first, needyou.List's order),
// whether it is the first pass since the command started, until when the
// nudges are snoozed (zero: not snoozed), whether the screen is locked,
// and the daemons whose lists were not read (needyou.DaemonFactory while
// the factory daemon does not run): the items st heard from those are kept,
// not forgotten, so a daemon's restart does not make its items new again.
type Pass struct {
	Now     time.Time
	Items   []needyou.Item
	First   bool
	Snoozed time.Time
	Locked  bool
	Unread  []string
}

// The holds that keep a pass silent (Settings.Hold).
const (
	HoldLocked  = "screen locked"
	HoldSnoozed = "snoozed"
	HoldQuiet   = "quiet hours"
)

// Why a line is said (Line.Why).
const (
	WhyNew      = "new"
	WhyReminder = "reminder"
	WhySummary  = "summary"
)

// Note is one notification a line posts, for one item: the item's key
// (its group: a newer note of the same wait replaces the older), its title
// (what the item is and what about), its message (its words and how long it
// has waited) and whether it plays a sound (the item's first note only).
type Note struct {
	Key     string
	Title   string
	Message string
	Sound   bool
}

// Line is what one pass says: its words, the kind of the item it names
// (the sound played before it), why (WhyNew, WhyReminder, WhySummary), the
// keys of the items it speaks of, and its notifications.
type Line struct {
	Text  string
	Kind  string
	Why   string
	Keys  []string
	Notes []Note
}

// Hold is why pass p must say nothing: the screen is locked, the nudges are
// snoozed, or it is in the quiet hours or on a quiet day; "" when it may.
func (s Settings) Hold(p Pass) string {
	switch {
	case p.Locked:
		return HoldLocked
	case p.Snoozed.After(p.Now):
		return HoldSnoozed
	case s.Quiet.In(p.Now):
		return HoldQuiet
	}
	return ""
}

// next is when e is due to be said again: at once while it was never said,
// then at each of RemindAfter after it was first heard, then RemindEvery
// after it was last said.
func (s Settings) next(e Entry) time.Time {
	if e.Last.IsZero() {
		return e.First
	}
	k := 0
	for _, d := range s.RemindAfter {
		if !e.First.Add(d).After(e.Last) {
			k++
		}
	}
	if k < len(s.RemindAfter) {
		return e.First.Add(s.RemindAfter[k])
	}
	return e.Last.Add(cmp.Or(s.RemindEvery, time.Hour))
}

// NextDue is when the next reminder of st's items falls, and the key of its
// item; ok is false when the state holds none.
func (s Settings) NextDue(st *State) (key string, at time.Time, ok bool) {
	for _, k := range slices.Sorted(maps.Keys(st.Items)) {
		if n := s.next(st.Items[k]); !ok || n.Before(at) {
			key, at, ok = k, n, true
		}
	}
	return key, at, ok
}

// Plan is what pass p says, at most one line, and the state after it.
// Every listed item st does not know is heard now (but one that takes over
// the wait of its PR from the other daemon while the factory's list comes
// or goes, which goes on with its schedule: takesOver), and every item st
// knows that left the list is forgotten. A hold (Hold)
// says nothing and marks st held. The first free pass after a hold, or the
// first pass after the start while some item is new to st, says one summary
// of everything listed.
// Otherwise one new item is said at once with its opener, several new ones
// in one line, and the items whose reminder is due (next) as a reminder of
// one or a summary of several. Each line notes every item it names and that
// is due, at most MaxNotes, those that went longest without one first.
func Plan(s Settings, st *State, p Pass) (Line, bool) {
	items := unique(p.Items)
	fresh := st.record(items, p.Now, p.Unread)
	if s.Hold(p) != "" {
		st.Held = true
		return Line{}, false
	}
	held := st.Held
	st.Held = false
	if len(items) == 0 {
		return Line{}, false
	}
	if held || (p.First && len(fresh) > 0) {
		return s.summary(st, items, p.Now, false), true
	}
	switch len(fresh) {
	case 0:
	case 1:
		return s.one(st, fresh[0], p.Now, WhyNew), true
	default:
		return s.summary(st, fresh, p.Now, true), true
	}
	var due []needyou.Item
	for _, it := range items {
		if !s.next(st.Items[it.Key]).After(p.Now) {
			due = append(due, it)
		}
	}
	switch len(due) {
	case 0:
		return Line{}, false
	case 1:
		return s.one(st, due[0], p.Now, WhyReminder), true
	}
	return s.summary(st, items, p.Now, false), true
}

// unique is items without a key listed before (the first one stays).
func unique(items []needyou.Item) []needyou.Item {
	seen := make(map[string]bool, len(items))
	out := make([]needyou.Item, 0, len(items))
	for _, it := range items {
		if !seen[it.Key] {
			seen[it.Key] = true
			out = append(out, it)
		}
	}
	return out
}

// record forgets the items of st that are not listed, but those of a
// daemon in unread, and hears the listed ones it does not know at now;
// fresh are those, in the list's order. A listed item that takes over the
// wait of its PR from an entry that is not listed (takesOver) is not
// fresh: it goes on with that entry's schedule. A time of st after now (the
// clock jumped back) counts as now. It keeps unread for the next pass.
func (st *State) record(items []needyou.Item, now time.Time, unread []string) (fresh []needyou.Item) {
	before := st.Unread
	st.Unread = slices.Clone(unread)
	if st.Items == nil {
		st.Items = map[string]Entry{}
	}
	for k, e := range st.Items {
		if e.First.After(now) {
			e.First = now
		}
		if e.Last.After(now) {
			e.Last = now
		}
		st.Items[k] = e
	}
	listed := make(map[string]bool, len(items))
	for _, it := range items {
		listed[it.Key] = true
	}
	gone := map[string][]Entry{}
	for k, e := range st.Items {
		if !listed[k] && e.PR != "" {
			gone[e.PR] = append(gone[e.PR], e)
		}
	}
	for _, it := range items {
		e, ok := st.Items[it.Key]
		var g Entry
		took := false
		for _, from := range gone[it.PRKey()] {
			switch {
			case !takesOver(from.Daemon, it.Daemon, unread, before):
			case took:
				g = joinEntries(g, from)
			default:
				g, took = from, true
			}
		}
		switch {
		case ok && took:
			e = joinEntries(e, g)
		case took:
			e = g
		case !ok:
			e = Entry{First: now}
			fresh = append(fresh, it)
		}
		e.Daemon, e.PR = it.Daemon, it.PRKey()
		st.Items[it.Key] = e
	}
	maps.DeleteFunc(st.Items, func(k string, e Entry) bool {
		return !listed[k] && (e.Daemon == "" || !slices.Contains(unread, e.Daemon))
	})
	return fresh
}

// takesOver reports whether an item of daemon to takes over the wait of
// its PR from an entry of daemon from that left the list, given the
// daemons unread now and on the pass before. needyou.Merge shows a PR
// once, the factory's item of it hiding the review daemon's, so the PR's
// wait moves to the review daemon's key while the factory's list is unread
// (its daemon restarts) and back to the factory's when that list is read
// again (also when the nudges started before it was written). Any other
// change is a wait of its own: the factory's new wait on a PR (QA on a
// staging) while the review daemon's is reminded of, the review daemon's
// wait that shows when the factory's task is answered, and two items of
// one daemon.
func takesOver(from, to string, unread, before []string) bool {
	switch {
	case from == needyou.DaemonFactory && to == needyou.DaemonReview:
		return slices.Contains(unread, needyou.DaemonFactory)
	case from == needyou.DaemonReview && to == needyou.DaemonFactory:
		return slices.Contains(before, needyou.DaemonFactory)
	}
	return false
}

// Unsay undoes what Plan recorded in st for line when line was not said
// (the shutdown cut it short; before is st as it was before Plan): its
// items are not said, and their notifications count only when they went
// out (posted, by key), so an item's next one has no sound. An item that
// was new and got none is forgotten, to be new again.
func Unsay(st, before *State, line Line, posted []string) {
	st.Held = before.Held
	for _, k := range line.Keys {
		e, ok := st.Items[k]
		if !ok {
			continue
		}
		b, was := before.Items[k]
		sent := slices.Contains(posted, k)
		if !was && !sent {
			delete(st.Items, k)
			continue
		}
		e.Last, e.Times = b.Last, b.Times
		if !sent {
			e.Alerts, e.Noted = b.Alerts, b.Noted
		}
		st.Items[k] = e
	}
}

// joinEntries is one schedule of two entries of a PR: first heard at the
// earlier, last said and notified at the later.
func joinEntries(a, b Entry) Entry {
	if b.First.Before(a.First) {
		a.First = b.First
	}
	if b.Last.After(a.Last) {
		a.Last = b.Last
	}
	a.Times, a.Alerts, a.Noted = max(a.Times, b.Times), max(a.Alerts, b.Alerts), max(a.Noted, b.Noted)
	return a
}

// opener is the next opener, in turn; "" without any.
func (s Settings) opener(st *State) string {
	if len(s.Openers) == 0 {
		return ""
	}
	o := strings.TrimSpace(s.Openers[st.Opener%len(s.Openers)])
	st.Opener = (st.Opener + 1) % len(s.Openers)
	return o
}

// since is when it began to wait: its own start, else when it was first
// heard.
func since(it needyou.Item, e Entry) time.Time {
	if !it.Since.IsZero() {
		return it.Since
	}
	return e.First
}

// words is what an item waits on, said aloud: its short wait.
func words(it needyou.Item) string {
	return cmp.Or(clean(it.Wait), "waits on you")
}

// named is "<what> <topic>" of it, aloud, with the separator before what
// follows: ": " after a topic, ", " without one.
func (s Settings) named(it needyou.Item) (name, sep string) {
	name = What(it, s.Names)
	if t := spokenTopic(it.Topic); t != "" {
		return name + " " + t, ": "
	}
	return name, ", "
}

// one is the line of one item, a new one or a reminder: "<opener> <what>
// <topic>: <words>." with ", for <age>" for a reminder; it notes it.
func (s Settings) one(st *State, it needyou.Item, now time.Time, why string) Line {
	name, sep := s.named(it)
	text := name + sep + words(it)
	if why == WhyReminder {
		if age := Age(now.Sub(since(it, st.Items[it.Key]))); age != "" {
			text += ", " + age
		}
	}
	text = joinOpener(s.opener(st), text+".")
	notes := s.notes(st, []needyou.Item{it}, now)
	st.said([]needyou.Item{it}, now)
	return Line{Text: speakable(text), Kind: it.Kind, Why: why, Keys: []string{it.Key}, Notes: notes}
}

// summary is one line of several items, or of everything that waits after
// a hold or at the start: how many wait and the oldest of them, "Three
// things wait on you. The oldest, <what> <topic>, for 2 hours."; of new
// items (fresh) it takes an opener ("<opener> Two new things wait on you.
// The oldest, <what> <topic>: <words>."). It notes the items that are due
// (all of new ones), at most MaxNotes, those that went longest without a
// notification first (never: first), then the oldest, so that with more
// than MaxNotes due they take turns; it marks every one of items said.
func (s Settings) summary(st *State, items []needyou.Item, now time.Time, fresh bool) Line {
	oldest := items[0]
	for _, it := range items[1:] {
		if since(it, st.Items[it.Key]).Before(since(oldest, st.Items[oldest.Key])) {
			oldest = it
		}
	}
	name, sep := s.named(oldest)
	age := Age(now.Sub(since(oldest, st.Items[oldest.Key])))
	var text string
	switch {
	case fresh:
		text = joinOpener(s.opener(st), countWord(len(items))+" new things wait on you. The oldest, "+name+sep+words(oldest)+".")
	case len(items) == 1:
		text = "One thing waits on you: " + name + withAge(age) + "."
	default:
		text = countWord(len(items)) + " things wait on you. The oldest, " + name + withAge(age) + "."
	}
	var due []needyou.Item
	for _, it := range items {
		if !s.next(st.Items[it.Key]).After(now) {
			due = append(due, it)
		}
	}
	slices.SortStableFunc(due, func(a, b needyou.Item) int {
		ea, eb := st.Items[a.Key], st.Items[b.Key]
		return cmp.Or(cmp.Compare(ea.Noted, eb.Noted), since(a, ea).Compare(since(b, eb)))
	})
	notes := s.notes(st, due[:min(len(due), MaxNotes)], now)
	st.said(items, now)
	keys := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, it.Key)
	}
	return Line{Text: speakable(text), Kind: oldest.Kind, Why: WhySummary, Keys: keys, Notes: notes}
}

// withAge is ", <age>", or "" for none.
func withAge(age string) string {
	if age == "" {
		return ""
	}
	return ", " + age
}

// joinOpener is text after opener.
func joinOpener(opener, text string) string {
	if opener == "" {
		return text
	}
	return opener + " " + text
}

// notes are the notifications of items, each with its sound while it is
// the item's first; it counts them in st, and gives each its turn.
func (s Settings) notes(st *State, items []needyou.Item, now time.Time) []Note {
	out := make([]Note, 0, len(items))
	for _, it := range items {
		e := st.Items[it.Key]
		title := clean(Written(it, s.Names))
		if t := clean(it.Topic); t != "" {
			title += " " + t
		}
		msg := cmp.Or(clean(it.Words), clean(it.Wait), "waits on you")
		if age := Age(now.Sub(since(it, e))); age != "" {
			msg += " · " + age
		}
		out = append(out, Note{Key: it.Key, Title: title, Message: msg, Sound: e.Alerts == 0})
		st.Notes++
		e.Alerts, e.Noted = e.Alerts+1, st.Notes
		st.Items[it.Key] = e
	}
	return out
}

// said marks items said at now.
func (st *State) said(items []needyou.Item, now time.Time) {
	for _, it := range items {
		e := st.Items[it.Key]
		e.Last = now
		e.Times++
		st.Items[it.Key] = e
	}
}
