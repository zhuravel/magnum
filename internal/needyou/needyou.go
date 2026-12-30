// Package needyou is the one list of what waits on you, from both daemons:
// the factory daemon's (its needs.json, which its toast's "N need you"
// counts, and the rows its screen's home puts in NEEDS YOU) and the review
// daemon's (the PRs its registry says wait on you: an attention, magnum's
// approval that needs yours, your own PR's verdict or its staging deploy
// before the merge, a thread magnum stopped arguing in, and the pauses only
// you can end). Merge joins the two, one item per PR, what only you can end
// first and then the oldest wait; the waits line at
// the top of the PR board and of the factory screen, the factory screen's
// count, `magnum needs` and `magnum factory status --json`'s needs_you all
// read the same List, so their counts agree.
//
// It imports the standard library only, so the screens, both daemons and
// the CLI can all import it.
package needyou

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The kinds of what waits on you (Item.Kind): a factory task, a PR, the
// factory's own blocker.
const (
	KindTask    = "task"
	KindPR      = "pr"
	KindFactory = "factory"
)

// Kinds are the kinds of an Item, KindPause (mustact.go) among them.
func Kinds() []string { return []string{KindTask, KindPR, KindFactory, KindPause} }

// The daemons an item comes from (Item.Daemon).
const (
	DaemonFactory = "factory"
	DaemonReview  = "review"
)

// Item is one thing that waits on you: its stable key (a task's id, "13";
// a PR's key, "example/shop#7"; a PR's key and a staging env whose QA of
// your own PR waits on you, "example/shop#7 QA on void"; "factory:" and a
// blocker's hold key, scrubbed), its kind (KindTask, KindPR, KindFactory, KindPause),
// its line in a toast ("PR-12345 questions", "example/shop#7 your call"),
// its short wait ("questions", "your call"), its full words ("PR-12345:
// you: 3 questions before coding", "example/shop#7 needs you: fix: …"), the
// report of the fixer whose loop holds a PR for you (Report, none for any
// other), its repository, its task's id and PR number when it has them,
// since when it waits (zero when unknown), the daemon it comes from
// (Daemon: set by Merge; the factory's needs.json leaves it out), what it
// is about (Topic: its PR's title or its task's ticket summary as Topic
// shortens it, "" when neither is known), which every surface shows beside
// its key, since a key alone does not say which of many tasks it is, and,
// for an item Merge made of several waits of one PR, each of them with its
// lane (Waits: "your call (fix)"), which its Wait joins, and its key (Keys,
// its own first: `magnum goto` finds the item by any of them; that of a wait
// that Stays ends in " changes"). From is the
// lane of its wait when its source knows it better than its key and daemon
// tell, which Lane gives first: home's row of your own PR whose wait is the
// factory's ("qa" for its staging QA, "fix" for what its fix lane left
// you), on the review side of the list; "" for any other, and for an item
// of several waits, whose Waits name each one's. Cause says that only you
// can end the wait, and why (mustact.go): a pause's reason (CauseLogin) or
// the kind of its PR's attention ("blocked"); "" for any other item. Stays
// says that no other wait of its PR says this one, so Merge never drops it
// (a changes request on a PR whose fixes are off); its source sets it, and
// no file keeps it.
type Item struct {
	Key    string    `json:"key"`
	Kind   string    `json:"kind"`
	Line   string    `json:"line"`
	Wait   string    `json:"wait"`
	Words  string    `json:"words"`
	Report string    `json:"report,omitempty"`
	Repo   string    `json:"repo,omitempty"`
	Task   int64     `json:"task,omitempty"`
	PR     int       `json:"pr,omitempty"`
	Since  time.Time `json:"since,omitzero"`
	Daemon string    `json:"daemon,omitempty"`
	Topic  string    `json:"topic,omitempty"`
	Waits  []string  `json:"waits,omitempty"`
	Keys   []string  `json:"keys,omitempty"`
	From   string    `json:"lane,omitempty"`
	Cause  string    `json:"cause,omitempty"`
	Stays  bool      `json:"-"`
}

// Parts are the item's name and its short wait as a line shows them apart:
// "PR-12345" and "questions" of "PR-12345 questions", "example/shop#7"
// and "your call" of "example/shop#7 your call"; the whole line and no
// wait when the line does not end in its wait (the key when it has no
// line).
func (it Item) Parts() (name, wait string) {
	line := strings.TrimSpace(it.Line)
	if line == "" {
		return it.Key, it.Wait
	}
	if it.Wait != "" {
		if n, ok := strings.CutSuffix(line, " "+it.Wait); ok && strings.TrimSpace(n) != "" {
			return strings.TrimSpace(n), it.Wait
		}
	}
	return line, ""
}

// TopicRunes is about how long a topic is: Topic cuts a longer title on a
// word boundary at or before it.
const TopicRunes = 40

// leadKeyRe is a tracker key a title may start with that says nothing of
// its topic: bracketed ("[PR-28013]") or followed by a colon ("PR-28013:").
// A bare key before a space is the title's own words unless the caller
// names it (Topic's keys): "UTF-8 export" and "CVE-2024-1234 fix" keep
// theirs.
var leadKeyRe = regexp.MustCompile(`^(?:\[[A-Z][A-Z0-9]*-\d+\]\s*:?|[A-Z][A-Z0-9]*-\d+\s*:)\s*`)

// Topic is what a PR's title or a ticket's summary is about, short enough
// to sit beside a key on one line: the title on one line, the tracker keys
// it starts with removed (leadKeyRe: "[PR-28013] Add Tailwind tokens" is
// "Add Tailwind tokens"), and so are keys, the item's own (a task's Jira
// key, the issue key a tracker finds in the title), in any case, bracketed,
// before a colon, a dash or a space; cut on a word boundary to TopicRunes
// runes with an ellipsis; "" for a title that says nothing more.
func Topic(title string, keys ...string) string {
	t := Title(title, keys...)
	r := []rune(t)
	if len(r) <= TopicRunes {
		return t
	}
	cut := r[:TopicRunes]
	if i := lastSpace(cut); i > TopicRunes/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(string(cut), " ,;:.-") + "…"
}

// Title is title on one line without the tracker keys it starts with, as
// Topic takes them off, and never cut.
func Title(title string, keys ...string) string {
	t := strings.Join(strings.Fields(title), " ")
	for {
		rest := stripLead(t, keys)
		if rest == t {
			return t
		}
		t = rest
	}
}

// lastSpace is the rune index of r's last space, -1 for none.
func lastSpace(r []rune) int {
	for i, c := range slices.Backward(r) {
		if c == ' ' {
			return i
		}
	}
	return -1
}

// stripLead is t without the one key it starts with (leadKeyRe's, or one
// of keys in any case: bracketed, or before a colon, a dash, a space or
// the end); t itself when it starts with none.
func stripLead(t string, keys []string) string {
	if loc := leadKeyRe.FindStringIndex(t); loc != nil && loc[1] > 0 {
		return t[loc[1]:]
	}
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		rest := t
		bracket := strings.HasPrefix(rest, "[")
		if bracket {
			rest = rest[1:]
		}
		if len(rest) < len(k) || !strings.EqualFold(rest[:len(k)], k) {
			continue
		}
		rest = rest[len(k):]
		if bracket {
			var ok bool
			if rest, ok = strings.CutPrefix(rest, "]"); !ok {
				continue
			}
		}
		switch {
		case rest == "":
			return ""
		case strings.HasPrefix(rest, " "), strings.HasPrefix(rest, ":"), strings.HasPrefix(rest, "-"), bracket:
			return strings.TrimLeft(rest, " :-–—|·")
		}
	}
	return t
}

// PRKey is the PR the item is of, as "owner/name#N" with the repository
// in lower case, which a PR's key in another daemon's list matches; "" for
// an item of no PR (a task without one, a blocker).
func (it Item) PRKey() string {
	if it.Repo == "" || it.PR <= 0 {
		return ""
	}
	return PRKey(it.Repo, it.PR)
}

// PRKey is PR repo#number as Item.PRKey says it.
func PRKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", strings.ToLower(repo), number)
}

// Lane names where the item's wait comes from, for a line that names it
// beside its own words: the lane its source names (From), else "qa" for
// the factory's staging QA of your own PR (its key names the env:
// "example/shop#7 QA on void"), "fix" for a PR the factory's fix lane
// holds for you, "review" for one the review daemon's registry says waits
// on you; "" for a task, a blocker or a pause, whose line names it already,
// and for an item of several waits (Waits), each of which names its own.
func (it Item) Lane() string {
	switch {
	case len(it.Waits) > 1, it.Kind == KindPause:
		return ""
	case it.From != "":
		return it.From
	case strings.Contains(it.Key, qaKeyWord):
		return "qa"
	case it.Daemon == DaemonReview:
		return "review"
	case it.Kind == KindPR:
		return "fix"
	}
	return ""
}

// qaKeyWord is what the key of an item of the factory's staging QA of your
// own PR has between the PR and the env.
const qaKeyWord = " QA on "

// List is what waits on you at At, what only you can end first, then the
// oldest (Merge). Factory says the
// running factory daemon's list was read: false while no factory daemon
// runs (its waits are then not in Items); Review says the review daemon's
// registry was read. HomeUnread says the rows the factory screen's home
// puts in NEEDS YOU were not read in full (its registry or your own PRs
// could not be read), so Items may miss some of them.
type List struct {
	At         time.Time `json:"at"`
	Factory    bool      `json:"factory"`
	Review     bool      `json:"review"`
	HomeUnread bool      `json:"home_unread"`
	Items      []Item    `json:"items"`
}

// Len is how many things wait on you: the count every surface shows.
func (l List) Len() int { return len(l.Items) }

// Oldest is the list's first item: the oldest wait only you can end, else
// the one that has waited longest; ok is false for an empty list.
func (l List) Oldest() (Item, bool) {
	if len(l.Items) == 0 {
		return Item{}, false
	}
	return l.Items[0], true
}

// Merge is the factory's items and the review daemon's as one list, one
// item per PR (the repository's case aside; an item of no PR is its own),
// each marked with its daemon. The factory's side (its daemon's list and
// the factory screen's task rows) keeps one item per key, its first, and
// joins the items of one PR under different keys (a task's wait, its fix
// lane's call, its staging QA of an env) into one: the task's when one is
// among them (its key, name and topic), each wait in Waits with its lane,
// the words of each, the fixer's report. The review side (its registry's
// waits, the factory screen's rows of your own PRs) adds a PR the factory
// side does not name, its first item; a PR both name keeps the factory's
// words, and says too that it is in needs_attention (withAttention); a wait
// that Stays is joined to them as another of the factory's is. A PR
// named more than once waits since the oldest of its starts. What only you
// can end comes first, then the oldest wait (Sort).
func Merge(factory, review []Item) []Item {
	var groups [][]Item
	at := map[string]int{} // a subject's group
	subject := func(it Item) string { return cmp.Or(it.PRKey(), it.Key) }
	for _, it := range factory {
		it.Daemon = DaemonFactory
		k := subject(it)
		i, ok := at[k]
		if !ok {
			at[k] = len(groups)
			groups = append(groups, []Item{it})
			continue
		}
		if j := slices.IndexFunc(groups[i], func(o Item) bool { return o.Key == it.Key }); j >= 0 {
			groups[i][j].Since = older(groups[i][j].Since, it.Since)
			continue
		}
		groups[i] = append(groups[i], it)
	}
	hidden := map[int]Item{} // a group's review item in needs_attention that is not its first
	for _, it := range review {
		it.Daemon = DaemonReview
		k := subject(it)
		if i, ok := at[k]; ok { // the factory's words, or the review side's first
			if it.Stays && groups[i][0].Daemon == DaemonFactory {
				groups[i] = append(groups[i], it)
				continue
			}
			groups[i][0].Since = older(groups[i][0].Since, it.Since)
			if _, has := hidden[i]; !has && it.MustAct() && !groups[i][0].MustAct() {
				hidden[i] = it
			}
			continue
		}
		at[k] = len(groups)
		groups = append(groups, []Item{it})
	}
	out := make([]Item, 0, len(groups))
	for i, g := range groups {
		it := joined(g)
		if h, ok := hidden[i]; ok {
			it = withAttention(it, h)
		}
		out = append(out, it)
	}
	Sort(out)
	return out
}

// joined is the one item of a PR's waits g (Merge): g's own item when it
// is one; else the task's among them (the first otherwise) with each
// wait and its lane in Waits, joined as its Wait and its line's, the key
// of each in Keys (in step with Waits), the words of each, the first
// report, task and topic, since the oldest; no lane of its own (From).
func joined(g []Item) Item {
	if len(g) == 1 {
		return g[0]
	}
	lead := max(slices.IndexFunc(g, func(it Item) bool { return it.Kind == KindTask }), 0)
	parts := append([]Item{g[lead]}, slices.Delete(slices.Clone(g), lead, lead+1)...)
	out := parts[0]
	name, _ := out.Parts()
	out.Waits, out.Words, out.From = nil, "", "" // each wait names its own lane
	var words []string
	for _, p := range parts {
		_, wait := p.Parts()
		wait = cmp.Or(wait, p.Wait, p.Line, p.Key)
		if lane := p.Lane(); lane != "" {
			wait += " (" + lane + ")"
		}
		key := p.Key
		if p.Stays { // apart from the PR's other wait of that key, which the nudges may have said already
			key += changesKey
		}
		out.Waits, out.Keys = append(out.Waits, wait), append(out.Keys, key)
		if p.Words != "" {
			words = append(words, p.Words)
		}
		out.Report, out.Task, out.Topic = cmp.Or(out.Report, p.Report), cmp.Or(out.Task, p.Task), cmp.Or(out.Topic, p.Topic)
		out.Since = older(out.Since, p.Since)
	}
	out.Wait, out.Words = strings.Join(out.Waits, ", "), strings.Join(words, "; ")
	out.Line = name + " " + out.Wait
	return out
}

// Named reports whether key is the item's or that of a wait it joins, the
// case aside. The key a wait that Stays had beside the PR's other waits
// still names it once those ended.
func (it Item) Named(key string) bool {
	return strings.EqualFold(it.Key, key) || it.Stays && strings.EqualFold(it.Key+changesKey, key) ||
		slices.ContainsFunc(it.Keys, func(k string) bool { return strings.EqualFold(k, key) })
}

// changesKey ends the key of a wait that Stays beside the PR's others.
const changesKey = " changes"

// older is the older of two starts, a known one over none.
func older(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

// Sort orders items: the pauses only you can end first, then the PRs in
// needs_attention, then the rest (rank), each oldest wait first, one of no
// known start last, ties by key, as the factory's needs.json is.
func Sort(items []Item) {
	slices.SortStableFunc(items, func(a, b Item) int {
		if c := cmp.Compare(a.rank(), b.rank()); c != 0 {
			return c
		}
		switch az, bz := a.Since.IsZero(), b.Since.IsZero(); {
		case az && !bz:
			return 1
		case bz && !az:
			return -1
		}
		return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.Key, b.Key))
	})
}
