// Package nudge decides when magnum tells you, aloud and in a notification,
// that something waits on you (needyou's list), and what it says: a new
// item at once, then reminders on a schedule until it leaves the list,
// several at once as one line, nothing in quiet hours, on quiet days, while
// snoozed or while the screen is locked, nothing aloud while a call is on
// (its notifications still go out), and one summary line when such a hold
// ends that lasted a reminder's step; while another app plays sound, each
// line as its notifications alone, never said later. What only you can end
// also goes to the phone, on schedules of its own (PlanPush). `magnum nudge run`
// runs the planner every pass and speaks and posts what it returns; the
// voice and the notifier are the operator's commands, never this package's.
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
// names it (needyou.Item.Daemon), its PR (needyou.Item.PRKey), the keys
// of its item's waits it heard (waitKeys: a PR's waits are one item; nil
// while not known, as in a state saved before it kept them), and when a
// call last held back a line that named it, after it was last said (Muted:
// zero once a line says it): its notifications keep the schedule of the
// lines the call held back (noteDue), so none goes out twice for a step.
type Entry struct {
	First  time.Time `json:"first"`
	Last   time.Time `json:"last,omitzero"`
	Times  int       `json:"times,omitempty"`
	Alerts int       `json:"alerts,omitempty"`
	Noted  int       `json:"noted,omitempty"`
	Daemon string    `json:"daemon,omitempty"`
	PR     string    `json:"pr,omitempty"`
	Keys   []string  `json:"keys,omitempty"`
	Muted  time.Time `json:"muted,omitzero"`
}

// KeepUnread is how long the planner keeps the items of a daemon whose
// list is not read (Pass.Unread): longer than a daemon's restart. A list
// unread longer is forgotten with its items, so that they, and the other
// daemon's new waits on their PRs, are new when they show.
const KeepUnread = 15 * time.Minute

// State is what the planner keeps between passes, which `magnum nudge run`
// saves so that a restart does not say everything again: each listed
// item's Entry by its key, the next opener's index, how many notifications
// went out (each one's turn, Entry.Noted), whether a hold keeps the passes
// silent and since its first pass (zero in a state saved before it was
// kept: the hold counts as a long one; the first free pass then may say
// one summary: Plan), since when each daemon's list is not read (the first
// pass of Pass.Unread that named it), the daemons whose lists it read and
// still keeps (Known: a list unread KeepUnread is forgotten), and the
// entries set aside by key (Aside): an unread list's entry whose key a new
// item of the other daemon took (the fix lane's waits share the review
// daemon's key of a PR), kept for its item back as long as that list is
// kept. While a call holds the voice (Pass.OnCall), Call is set since the
// call's first pass (or the start of the full hold that pass ended): the
// first pass free of both ends the hold of the voice, as a full hold's end
// does (Plan). Pushes are the alerts that go to the phone (PlanPush), by PR
// or key, and Down the daemons seen not at work (Watch).
type State struct {
	Items     map[string]Entry     `json:"items"`
	Opener    int                  `json:"opener,omitempty"`
	Notes     int                  `json:"notes,omitempty"`
	Held      bool                 `json:"held,omitempty"`
	HeldSince time.Time            `json:"held_since,omitzero"`
	Unread    map[string]time.Time `json:"unread_since,omitempty"`
	Known     []string             `json:"known,omitempty"`
	Aside     map[string]Entry     `json:"aside,omitempty"`
	Call      bool                 `json:"call,omitempty"`
	CallSince time.Time            `json:"call_since,omitzero"`
	Pushes    map[string]PushEntry `json:"pushes,omitempty"`
	Down      map[string]Down      `json:"down,omitempty"`

	// What the last Plan did, for Unsay (never saved): the items that went
	// on with the entry of another of their PR's waits, by key (the key of
	// that entry), and those a wait joined, which made them new.
	moved  map[string]string
	joined map[string]bool
}

// Clone is a copy of st that shares nothing with it.
func (st *State) Clone() *State {
	if st == nil {
		return &State{}
	}
	c := *st
	c.Items = maps.Clone(st.Items)
	c.Unread = maps.Clone(st.Unread)
	c.Known = slices.Clone(st.Known)
	c.Aside = maps.Clone(st.Aside)
	c.Pushes = maps.Clone(st.Pushes)
	c.Down = maps.Clone(st.Down)
	return &c
}

// Pass is one look at the list: its time (in local time: quiet hours are
// local), the items that wait (oldest first, needyou.List's order), until
// when the nudges are snoozed (zero: not snoozed), whether the screen is
// locked, whether a call is on (OnCall: [nudge] on_call_command found one,
// which holds the voice alone: VoiceHold), whether another app plays sound
// (Playing: [nudge] audio_playing_command found it, which turns the line
// into its notifications alone, with no catch-up after: VoiceHold),
// and the daemons whose lists were not read (needyou.DaemonFactory while
// the factory daemon does not run): the items st heard from those are kept
// for KeepUnread, not forgotten, so a daemon's restart does not make its
// items new again. Alarms are the daemons that stopped or stand still
// (Watch), which go to the phone alone (PlanPush). Heard is when the phone's
// server took a message about a cause in the last PushDay, by the cause's
// key, whoever sent it.
type Pass struct {
	Now     time.Time
	Items   []needyou.Item
	Snoozed time.Time
	Locked  bool
	OnCall  bool
	Playing bool
	Unread  []string
	Alarms  []Alarm
	Heard   map[string][]time.Time
}

// The holds that keep a pass silent (Settings.Hold), its words and its
// notifications, and those that keep only its words from being said
// (Settings.VoiceHold): a call (HoldOnCall), whose end says what it held
// back, and another app's sound (HoldPlaying), which shows the line as its
// notifications alone and holds nothing back.
const (
	HoldLocked  = "screen locked"
	HoldSnoozed = "snoozed"
	HoldQuiet   = "quiet hours"
	HoldOnCall  = "on a call"
	HoldPlaying = "audio playing"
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
// has waited) and whether it plays a sound (the item's first note only, and
// never on a call or while other audio plays: Line.VoiceHold).
type Note struct {
	Key     string
	Title   string
	Message string
	Sound   bool
}

// Line is what one pass says: its words, the kind of the item it names
// (the sound played before it), why (WhyNew, WhyReminder, WhySummary), the
// keys of the items it speaks of, and its notifications. A line whose
// VoiceHold is set (HoldOnCall, HoldPlaying) has no words: it must not be
// said and no sound plays, and only its notifications go out, none with its
// sound (a call, or another app's sound, silences everything audible); its
// Kind, Why and Keys are those of the line the pass would have said. A
// call's line is held back, to be said when the call ends; one shown while
// other audio plays counts as said for the items whose notification goes
// out (Plan, Unnote).
type Line struct {
	Text      string
	Kind      string
	Why       string
	Keys      []string
	Notes     []Note
	VoiceHold string
}

// Hold is why pass p must say and post nothing: the screen is locked, the
// nudges are snoozed, or it is in the quiet hours or on a quiet day; "" when
// it may. A call is no such hold: it holds the voice alone (VoiceHold).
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

// VoiceHold is why pass p must say nothing aloud while it still posts the
// notifications it would post: a call is on (HoldOnCall), or, with no call,
// another app plays sound (HoldPlaying). It is "" in a full hold (Hold),
// which wins and holds the notifications too, and while the voice is free.
func (s Settings) VoiceHold(p Pass) string {
	switch {
	case s.Hold(p) != "":
		return ""
	case p.OnCall:
		return HoldOnCall
	case p.Playing:
		return HoldPlaying
	}
	return ""
}

// next is when e is due to be said again: at once while it was never said,
// then at each of RemindAfter after it was first heard, then RemindEvery
// after it was last said. A step that falls within half its gap (from the
// step before, or from first heard) after the last time e was said is done:
// a summary said shortly before it (a hold's end) counts as that reminder,
// so the item is not named again minutes later.
func (s Settings) next(e Entry) time.Time {
	if e.Last.IsZero() {
		return e.First
	}
	var prev time.Duration
	for _, d := range s.RemindAfter {
		if step := e.First.Add(d); step.After(e.Last.Add((d - prev) / 2)) {
			return step
		}
		prev = d
	}
	return e.Last.Add(s.every())
}

// every is RemindEvery, an hour when unset.
func (s Settings) every() time.Duration {
	return cmp.Or(s.RemindEvery, time.Hour)
}

// FirstStep is the first reminder's step: RemindAfter's first, else every.
// A hold this long or longer ends with a summary.
func (s Settings) FirstStep() time.Duration {
	if len(s.RemindAfter) > 0 {
		return s.RemindAfter[0]
	}
	return s.every()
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
// Every listed item st does not know is heard now (but one that goes on
// with the wait of its PR the other daemon's item had while the factory's
// list comes or goes, or another of its PR's waits had: carry), and so is
// one a wait of its PR joined (record); every item st knows that left the
// list is forgotten (those of an unread list after KeepUnread). A hold (Hold)
// says nothing and marks st held, since its first pass. The first free pass
// after a hold that lasted the first reminder's step (FirstStep) or longer
// says one summary of everything listed, while it lists an item said before
// (the summary stands for those: summary); after a shorter hold it is any
// pass, which says what the hold held back as it would have been said
// without it. Any pass says the items never said (Entry.Last zero: new now,
// or in a hold) as new, one at once with its opener and several in one line,
// else the items whose reminder is due (next) as a reminder of one or a
// summary of several; the first pass after a start is no other, so it says
// what is new since the last run. Each line notes every item it names and
// that is due, at most MaxNotes, those that went longest without one first.
// A pass on a call (VoiceHold) says nothing, but posts the notifications the
// pass would post without the call, with no sound (onCall); the first pass
// free of the call is the end of a hold of the voice as above, whose
// notifications leave out those the call posted (noteDue). A pass while
// another app plays sound, with no call, is planned as a free pass, which
// counts its line as said, and shows that line as its notifications alone,
// with no sound (playing): nothing is caught up when the audio stops, and
// the reminders keep their steps. When a call ends while it plays, the
// passes during the audio use up what the call held back (its banners went
// out on the call); what they did not reach is said when the audio stops.
// The runner undoes what a notification that did not go out would have
// told (Unnote).
func Plan(s Settings, st *State, p Pass) (Line, bool) {
	items := unique(p.Items)
	st.record(items, p.Now, p.Unread)
	if s.Hold(p) != "" {
		if !st.Held {
			st.Held, st.HeldSince = true, p.Now
		}
		return Line{}, false
	}
	switch s.VoiceHold(p) {
	case HoldOnCall:
		return s.onCall(st, items, p.Now)
	case HoldPlaying:
		return s.playing(st, items, p.Now)
	}
	return s.free(st, items, p.Now)
}

// free is a pass whose line is said: it ends a hold of the voice (a full
// hold, a call, or one right after the other) as Plan says, its length
// counted from the earlier start (voiceHeld).
func (s Settings) free(st *State, items []needyou.Item, now time.Time) (Line, bool) {
	held, since := st.voiceHeld()
	heldFor := now.Sub(since)
	st.Held, st.HeldSince, st.Call, st.CallSince = false, time.Time{}, false, time.Time{}
	if len(items) == 0 {
		return Line{}, false
	}
	var unsaid, due []needyou.Item
	for _, it := range items {
		switch e := st.Items[it.Key]; {
		case e.Last.IsZero():
			unsaid = append(unsaid, it)
		case !s.next(e).After(now):
			due = append(due, it)
		}
	}
	if held && heldFor >= s.FirstStep() && len(unsaid) < len(items) {
		return s.summary(st, items, now, false), true
	}
	switch len(unsaid) {
	case 0:
	case 1:
		return s.one(st, unsaid[0], now, WhyNew), true
	default:
		return s.summary(st, unsaid, now, true), true
	}
	switch len(due) {
	case 0:
		return Line{}, false
	case 1:
		return s.one(st, due[0], now, WhyReminder), true
	}
	return s.summary(st, items, now, false), true
}

// voiceHeld reports whether a hold kept the voice silent before this pass,
// a full hold (Held) or a call (Call), and since when: the earlier start of
// the two, so a call that follows a lock at once counts from the lock's
// start.
func (st *State) voiceHeld() (bool, time.Time) {
	switch {
	case st.Held && st.Call && st.CallSince.Before(st.HeldSince):
		return true, st.CallSince
	case st.Held:
		return true, st.HeldSince
	case st.Call:
		return true, st.CallSince
	}
	return false, time.Time{}
}

// onCall is a pass on a call: it says nothing and posts the notifications
// the pass would post without the call, none with its sound (a first note
// still counts as the item's first). It plans the pass on a copy of st
// with no call, whose entries were last named when the call last held back
// a line that named them (heard): an entry that copy names keeps the time
// as its Muted, and its notifications count in st. The entries' own Last
// and Times, what the voice said, stay as they were, so the call's end says
// what it held back (free). st keeps that a call holds the voice since its
// first pass, or since the start of the full hold that pass ends (`magnum
// nudge run` asks for a call only on a pass that would say a line, so only
// when that pass has one). The line is held (VoiceHold), with no words; ok
// is false when it posts nothing.
func (s Settings) onCall(st *State, items []needyou.Item, now time.Time) (Line, bool) {
	if !st.Call {
		st.Call, st.CallSince = true, now
		if st.Held {
			st.CallSince = st.HeldSince
		}
	}
	v := st.Clone()
	v.Call, v.CallSince = false, time.Time{}
	for k, e := range v.Items {
		e.Last = e.heard()
		v.Items[k] = e
	}
	line, ok := s.free(v, items, now)
	st.Held, st.HeldSince, st.Notes = v.Held, v.HeldSince, v.Notes
	for k, e := range st.Items {
		ve := v.Items[k]
		if ve.Last.After(e.heard()) {
			e.Muted = ve.Last
		}
		e.Alerts, e.Noted = ve.Alerts, ve.Noted
		st.Items[k] = e
	}
	if !ok || len(line.Notes) == 0 {
		return Line{}, false
	}
	return silenced(line, HoldOnCall), true
}

// playing is a pass while another app plays sound: it is the free pass
// (free), which counts its line as said and ends a hold of the voice, but
// the line has no words and its notifications no sound (silenced), so the
// voice never competes with the audio; what the line told is never said
// later, and the reminders go on at their steps (Unnote undoes what a
// notification that did not go out would have told). ok is false when the
// line posts nothing: it uses up only the items whose banner a call posted
// (what the call held back), and the others are as they were before the
// pass, so a hold's summary with nothing due is no item's reminder; the
// hold it ended stays over.
func (s Settings) playing(st *State, items []needyou.Item, now time.Time) (Line, bool) {
	pre := st.Clone()
	line, ok := s.free(st, items, now)
	if !ok {
		return Line{}, false
	}
	if len(line.Notes) == 0 {
		for _, k := range line.Keys {
			if e, ok := pre.Items[k]; ok && !e.Muted.After(e.Last) { // no call posted its banner
				st.Items[k] = e
			}
		}
		return Line{}, false
	}
	return silenced(line, HoldPlaying), true
}

// silenced is line held by hold (Line.VoiceHold): no words, and its
// notifications with no sound.
func silenced(line Line, hold string) Line {
	for i := range line.Notes {
		line.Notes[i].Sound = false
	}
	return Line{Kind: line.Kind, Why: line.Why, Keys: line.Keys, Notes: line.Notes, VoiceHold: hold}
}

// heard is when e was last named in a line: said, or held back by a call
// (Muted), whichever is later.
func (e Entry) heard() time.Time {
	if e.Muted.After(e.Last) {
		return e.Muted
	}
	return e.Last
}

// noteDue reports whether e's notification is due at now: on the schedule
// of the lines that named it, those a call held back included (heard), so a
// line said after a call posts none for a step the call posted already.
func (s Settings) noteDue(e Entry, now time.Time) bool {
	e.Last = e.heard()
	return !s.next(e).After(now)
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
// daemon whose list is unread for less than KeepUnread, and hears the
// listed ones it does not know at now (an entry never said, which Plan says
// as new). A listed item that goes on with an entry (carry) is not heard
// anew, unless a wait joined it (needyou.Merge lists a PR's waits as one
// item: a key of its waits its entry did not hear, waitKeys): then it is,
// its reminders from now. A time of st after now (the clock jumped back)
// counts as now. It keeps since when each list of unread is not read, and
// the lists it knows, for the next pass.
func (st *State) record(items []needyou.Item, now time.Time, unread []string) {
	prev := st.track(unread, now)
	if st.Items == nil {
		st.Items = map[string]Entry{}
	}
	for _, m := range []map[string]Entry{st.Items, st.Aside} {
		for k, e := range m {
			e.First, e.Last, e.Muted = notAfter(e.First, now), notAfter(e.Last, now), notAfter(e.Muted, now)
			m[k] = e
		}
	}
	listed := make(map[string]bool, len(items))
	for _, it := range items {
		listed[it.Key] = true
	}
	gone := map[string][]string{} // the keys of the entries not listed, by PR
	for _, k := range slices.Sorted(maps.Keys(st.Items)) {
		if e := st.Items[k]; !listed[k] && e.PR != "" {
			gone[e.PR] = append(gone[e.PR], k)
		}
	}
	taken := map[string]bool{}
	st.moved, st.joined = map[string]string{}, map[string]bool{}
	for _, it := range items {
		heard := waitKeys(it)
		e, ok := st.carry(it, gone[it.PRKey()], taken, prev, now)
		switch {
		case !ok:
			st.setAside(it.Key, now)
			e = Entry{First: now, Daemon: it.Daemon, Keys: st.keptKeys(gone[it.PRKey()], it.Daemon, now)}
		case e.Daemon == it.Daemon && grew(e.Keys, heard): // a wait joined the PR's item: a new wait
			st.joined[it.Key] = true
			e = Entry{First: now, Daemon: it.Daemon, Keys: e.Keys}
		}
		if e.Daemon == it.Daemon {
			e.Keys = st.keysHeard(e.Keys, heard, it.Daemon)
		}
		e.PR = it.PRKey()
		st.Items[it.Key] = e
	}
	maps.DeleteFunc(st.Items, func(k string, e Entry) bool { return !listed[k] && !st.keeps(e.Daemon, now) })
	maps.DeleteFunc(st.Aside, func(_ string, e Entry) bool { return !st.keeps(e.Daemon, now) })
}

// notAfter is t, or now when t is after it.
func notAfter(t, now time.Time) time.Time {
	if t.After(now) {
		return now
	}
	return t
}

// waitKeys are the keys of it's waits (Entry.Keys): of each wait
// needyou.Merge joined in it (Item.Keys), else its own key. A wait is
// known by its key, so its words or its lane (Item.From: home's item of
// your own PR names the factory's) can change while it stays the same.
func waitKeys(it needyou.Item) []string {
	if len(it.Keys) > 0 {
		return it.Keys
	}
	return []string{it.Key}
}

// grew reports whether heard holds the key of a wait that was not in was.
// An entry whose waits are not known (nil) never grows.
func grew(was, heard []string) bool {
	if was == nil {
		return false
	}
	for _, k := range heard {
		if !slices.Contains(was, k) {
			return true
		}
	}
	return false
}

// keysHeard is what an entry of daemon d keeps of its item's waits after
// a pass that heard heard of them: those, and while d's list is unread
// also those it had (the item's waits on that list are not listed
// meanwhile, and are not new when they are back).
func (st *State) keysHeard(had, heard []string, d string) []string {
	if _, unread := st.Unread[d]; unread {
		return unionKeys(had, heard)
	}
	return slices.Clone(heard)
}

// keptKeys are the waits of daemon d's entries of a PR that are not listed
// (gone) but kept while d's list is unread: a new item of the PR (a task
// home lists in a restart of the factory daemon) is not their item, but
// their waits back on it are not new.
func (st *State) keptKeys(gone []string, d string, now time.Time) []string {
	if !st.keeps(d, now) {
		return nil
	}
	var out []string
	for _, k := range gone {
		if e := st.Items[k]; e.Daemon == d {
			out = unionKeys(out, e.Keys)
		}
	}
	return out
}

// unionKeys is a's keys and those of b's it lacks, in a new slice; nil
// when neither is known.
func unionKeys(a, b []string) []string {
	if a == nil && b == nil {
		return nil
	}
	out := append([]string{}, a...)
	for _, k := range b {
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// setAside keeps the entry under key aside (State.Aside) when a new item
// takes the key from a daemon whose list st keeps unread, so that its item
// back on that list goes on with it.
func (st *State) setAside(key string, now time.Time) {
	e, ok := st.Items[key]
	if !ok || !st.keeps(e.Daemon, now) {
		return
	}
	if st.Aside == nil {
		st.Aside = map[string]Entry{}
	}
	st.Aside[key] = e
}

// lists is what st knew of the daemons' lists before a pass: since when
// each was unread, and the lists it knew.
type lists struct {
	unread map[string]time.Time
	known  []string
}

// track keeps since when each list of unread is not read (since the pass
// that first did not read it; now for one read before) and the lists st
// knows: those read now, and those it knew that are unread for less than
// KeepUnread. It returns what st knew before.
func (st *State) track(unread []string, now time.Time) (prev lists) {
	prev = lists{unread: st.Unread, known: st.Known}
	st.Unread, st.Known = nil, nil
	for _, d := range unread {
		since, ok := prev.unread[d]
		if !ok || since.After(now) {
			since = now
		}
		if st.Unread == nil {
			st.Unread = map[string]time.Time{}
		}
		st.Unread[d] = since
	}
	for _, d := range []string{needyou.DaemonFactory, needyou.DaemonReview} {
		if !slices.Contains(unread, d) || slices.Contains(prev.known, d) && st.keeps(d, now) {
			st.Known = append(st.Known, d)
		}
	}
	return prev
}

// keeps reports whether st keeps daemon d's items that are not listed: d's
// list is unread, for less than KeepUnread.
func (st *State) keeps(d string, now time.Time) bool {
	since, ok := st.Unread[d]
	return d != "" && ok && now.Sub(since) < KeepUnread
}

// carry is the entry listed item it goes on with: its own, or of no
// daemon, or the one set aside under its key for it (State.Aside), or the
// entry of its daemon and PR that is not listed and heard its key among
// its waits (Entry.Keys): needyou.Merge lists a PR's waits as one item
// under the key of one of them, which moves to another when that wait
// ends (State.moved);
// ok is false when it is new. Merge shows a PR once, the factory's item
// of it hiding the review daemon's, so while the factory's list comes or
// goes the PR's wait moves between the daemons (an entry that passes to
// the other daemon's item forgets the waits it heard):
//   - a review item that waited before the factory's list became unread
//     stands for the factory's entries of its PR that st keeps: it goes on
//     with them as one schedule, which stays the factory's while st keeps
//     the list (an entry under the item's own key, which the fix lane's
//     waits share with the review daemon's, the same), so that a list back
//     without the factory's item of the PR makes the review wait new;
//   - a factory item back on that list goes on with its own entry, moved
//     on by the lines its stand-in said meanwhile (caughtUp);
//   - a factory item on a list st did not know (the nudges started before
//     the factory wrote it, or it was forgotten after KeepUnread) goes on
//     with the review daemon's entry of its PR, the first such item only.
//
// Any other change is a wait of its own: the factory's new wait on a PR,
// also on its list back from a restart, the review daemon's wait that
// shows when the factory's is answered or that began while the factory's
// list was unread, and an item that leaves as another of its daemon and
// PR comes that was not one of its waits. taken are the entries an item
// went on with in this pass.
func (st *State) carry(it needyou.Item, gone []string, taken map[string]bool, prev lists, now time.Time) (e Entry, ok bool) {
	e, ok = st.Items[it.Key]
	if ok && (e.Daemon == "" || it.Daemon == "" || e.Daemon == it.Daemon) {
		e.Daemon = it.Daemon
		return st.caughtUp(e, it, gone, prev), true
	}
	if a, set := st.Aside[it.Key]; set && a.Daemon == it.Daemon {
		delete(st.Aside, it.Key)
		return a, true
	}
	for _, k := range gone { // the PR's item under the key of another of its waits, which ended
		if from := st.Items[k]; it.Daemon != "" && from.Daemon == it.Daemon && !taken[k] && slices.Contains(from.Keys, it.Key) {
			taken[k], st.moved[it.Key] = true, k
			return st.caughtUp(from, it, gone, prev), true
		}
	}
	switch it.Daemon {
	case needyou.DaemonReview:
		since, unread := st.Unread[needyou.DaemonFactory]
		if !unread || !it.Since.IsZero() && it.Since.After(since) {
			return Entry{}, false
		}
		kept := st.keeps(needyou.DaemonFactory, now)
		if ok { // the factory's entry under the item's key
			if !kept { // the factory's list is forgotten: the wait is the review daemon's now
				e.Daemon, e.Keys = it.Daemon, nil
			}
			return e, true
		}
		if !kept {
			return Entry{}, false
		}
		found := false
		for _, k := range gone {
			switch from := st.Items[k]; {
			case from.Daemon != needyou.DaemonFactory:
			case found:
				e = joinEntries(e, from)
			default:
				e, found = from, true
			}
		}
		return e, found // the factory's while st keeps its list
	case needyou.DaemonFactory:
		if _, back := prev.unread[needyou.DaemonFactory]; !back || slices.Contains(prev.known, needyou.DaemonFactory) {
			return Entry{}, false
		}
		if ok {
			e.Daemon, e.Keys = it.Daemon, nil
			return e, true
		}
		for _, k := range gone {
			if from := st.Items[k]; from.Daemon == needyou.DaemonReview && !taken[k] {
				taken[k] = true
				from.Daemon, from.Keys = it.Daemon, nil
				return from, true
			}
		}
	}
	return Entry{}, false
}

// caughtUp is e, the own entry of factory item it, on the factory's list
// back after it was unread, moved on by what the review item that stood
// for its PR said meanwhile: the factory's entry of the PR left off the
// list (that stand-in) that was said since the list became unread, or held
// back by a call (heard), joins it, its first heard kept, so a reminder that fell due in the restart is
// not said again.
func (st *State) caughtUp(e Entry, it needyou.Item, gone []string, prev lists) Entry {
	since, back := prev.unread[needyou.DaemonFactory]
	if !back || it.Daemon != needyou.DaemonFactory {
		return e
	}
	for _, k := range gone {
		if g := st.Items[k]; g.Daemon == needyou.DaemonFactory && !g.heard().Before(since) {
			first := e.First
			e = joinEntries(e, g)
			e.First = first
		}
	}
	return e
}

// Unnote undoes what Plan counted in st for line's notifications that did
// not go out (posted are the keys of those that did; before is st as it
// was before Plan): macOS refused them, they failed, or the shutdown cut
// them short. Each one's item has the count and the turn it had, so its
// first notification that shows plays the sound, and it keeps its turn.
// A line shown while other audio plays (HoldPlaying) tells its items
// through its notifications alone, so each item it names whose own did not
// go out (one macOS refused, or one past MaxNotes) is not told either, as
// Unsay does: the next pass tells it, aloud once the audio stops. When none
// went out, the hold the line ended (State.Held, State.Call) is back too,
// so the first pass after the audio says what never reached you.
func Unnote(st, before *State, line Line, posted []string) {
	for _, n := range line.Notes {
		e, ok := st.Items[n.Key]
		if !ok || slices.Contains(posted, n.Key) {
			continue
		}
		b, _ := st.before(before, n.Key)
		e.Alerts, e.Noted = max(e.Alerts-1, 0), b.Noted
		st.Items[n.Key] = e
	}
	if line.VoiceHold != HoldPlaying {
		return
	}
	if len(posted) == 0 {
		st.unhold(before)
	}
	st.unsay(before, line, posted)
}

// unhold puts back the holds of the voice st had before Plan (a full hold,
// a call), which the line that ended them did not end after all.
func (st *State) unhold(before *State) {
	st.Held, st.HeldSince = before.Held, before.HeldSince
	st.Call, st.CallSince = before.Call, before.CallSince
}

// before is the entry of the item of key k in before, the state before
// Plan: its own, or the one of another of its PR's waits it went on with
// (State.moved).
func (st *State) before(before *State, k string) (Entry, bool) {
	b, was := before.Items[k]
	if from, moved := st.moved[k]; moved && !was {
		b, was = before.Items[from]
	}
	return b, was
}

// Unsay undoes what Plan recorded in st for line when line was not said
// (the shutdown cut it short; before is st as it was before Plan): its
// items are not said (nor held back by a call: Entry.Muted, State.Call,
// but for an item of a held line whose notification went out, so its banner
// is not posted again), and their notifications count only when they went
// out (posted, by key: Unnote), so an item's next one has no sound. A line
// shown while other audio plays told what its notifications that went out
// told, and no more: Unnote undoes the rest (unsay). An item that was new
// and got none is forgotten, to be new again, and the
// entry it set aside under its key (State.Aside) is put back. An item a
// wait joined that got none is put back as it was, so the wait is new
// again; one that went on with the entry of another of its PR's waits
// keeps that entry's schedule under its own key.
func Unsay(st, before *State, line Line, posted []string) {
	Unnote(st, before, line, posted)
	if line.VoiceHold == HoldPlaying {
		return
	}
	st.unhold(before)
	st.unsay(before, line, posted)
}

// unsay is Unsay's undoing of the items line names: each is not said, but
// one of a line shown while other audio plays whose notification went out
// (posted), which that notification told.
func (st *State) unsay(before *State, line Line, posted []string) {
	for _, k := range line.Keys {
		e, ok := st.Items[k]
		if !ok {
			continue
		}
		b, was := st.before(before, k)
		sent := slices.Contains(posted, k)
		if st.joined[k] {
			if was && !sent {
				st.Items[k] = b
				continue
			}
			b, was = Entry{}, false
		}
		_, wasAside := before.Aside[k]
		if a, aside := st.Aside[k]; aside && !wasAside { // the new item took the key in this pass
			if !sent {
				st.Items[k] = a
				delete(st.Aside, k)
				continue
			}
			b, was = Entry{}, false
		}
		if !was && !sent {
			delete(st.Items, k)
			continue
		}
		if line.VoiceHold == HoldPlaying && sent {
			continue
		}
		e.Last, e.Times = b.Last, b.Times
		if line.VoiceHold == "" || !sent {
			e.Muted = b.Muted
		}
		st.Items[k] = e
	}
}

// joinEntries is one schedule of two entries of a PR: first heard at the
// earlier, last said, held back by a call and notified at the later, with
// the waits of both.
func joinEntries(a, b Entry) Entry {
	if b.First.Before(a.First) {
		a.First = b.First
	}
	if b.Last.After(a.Last) {
		a.Last = b.Last
	}
	if b.Muted.After(a.Muted) {
		a.Muted = b.Muted
	}
	a.Times, a.Alerts, a.Noted = max(a.Times, b.Times), max(a.Alerts, b.Alerts), max(a.Noted, b.Noted)
	a.Keys = unionKeys(a.Keys, b.Keys)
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

// words is what an item waits on, said aloud: its short wait, or the fixed
// words of a shared setup failure, whose wait names a command's output.
func words(it needyou.Item) string {
	if needyou.SetupPool(it.Key) != "" {
		return cmp.Or(clean(it.Words), "waits on you")
	}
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
// a hold: how many wait and the oldest of them, "Three
// things wait on you. The oldest, <what> <topic>, for 2 hours."; of new
// items (fresh) it takes an opener ("<opener> Two new things wait on you.
// The oldest, <what> <topic>: <words>."). It notes the items that are due
// (all of new ones), at most MaxNotes, those that went longest without a
// notification first (never: first), then the oldest, so that with more
// than MaxNotes due they take turns. It marks said (Keys), which counts as
// their reminder (next), the items it stands for: a line of new things
// stands for all, a line of what waits for the items said before and the
// oldest alone. Another item never said (one that came in a hold) is not
// marked, so the next pass says it as new (Plan), but it is due, so it
// gets its notification here: a hold that comes back before that pass
// does not keep it from you.
func (s Settings) summary(st *State, items []needyou.Item, now time.Time, fresh bool) Line {
	oldest := items[0]
	for _, it := range items[1:] {
		if since(it, st.Items[it.Key]).Before(since(oldest, st.Items[oldest.Key])) {
			oldest = it
		}
	}
	told := items
	if !fresh {
		told = slices.DeleteFunc(slices.Clone(items), func(it needyou.Item) bool {
			return it.Key != oldest.Key && st.Items[it.Key].Last.IsZero()
		})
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
		if s.noteDue(st.Items[it.Key], now) {
			due = append(due, it)
		}
	}
	slices.SortStableFunc(due, func(a, b needyou.Item) int {
		ea, eb := st.Items[a.Key], st.Items[b.Key]
		return cmp.Or(cmp.Compare(ea.Noted, eb.Noted), since(a, ea).Compare(since(b, eb)))
	})
	notes := s.notes(st, due[:min(len(due), MaxNotes)], now)
	st.said(told, now)
	keys := make([]string, 0, len(told))
	for _, it := range told {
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

// notes are the notifications of items whose own is due (noteDue: never one
// a call posted for the same step), each with its sound while it is the
// item's first; it counts them in st, and gives each its turn.
func (s Settings) notes(st *State, items []needyou.Item, now time.Time) []Note {
	out := make([]Note, 0, len(items))
	for _, it := range items {
		e := st.Items[it.Key]
		if !s.noteDue(e, now) {
			continue
		}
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

// said marks items said at now, which ends what a call held back of them.
func (st *State) said(items []needyou.Item, now time.Time) {
	for _, it := range items {
		e := st.Items[it.Key]
		e.Last, e.Muted = now, time.Time{}
		e.Times++
		st.Items[it.Key] = e
	}
}
