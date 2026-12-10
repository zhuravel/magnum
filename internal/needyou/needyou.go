// Package needyou is the one list of what waits on you, from both daemons:
// the factory daemon's (its needs.json, which its toast's "N need you"
// counts) and the review daemon's (the PRs its registry says wait on you:
// an attention, magnum's approval that needs yours, your own PR's verdict or
// its staging deploy before the merge, a thread magnum stopped arguing in).
// Merge joins the two, a PR once, the oldest wait first; the waits line at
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

// The daemons an item comes from (Item.Daemon).
const (
	DaemonFactory = "factory"
	DaemonReview  = "review"
)

// Item is one thing that waits on you: its stable key (a task's id, "13";
// a PR's key, "example/shop#7"; a PR's key and a staging env whose QA of
// your own PR waits on you, "example/shop#7 QA on void"; "factory:" and a
// blocker's hold key, scrubbed), its kind (KindTask, KindPR, KindFactory),
// its line in a toast ("PR-12345 questions", "example/shop#7 your call"),
// its short wait ("questions", "your call"), its full words ("PR-12345:
// you: 3 questions before coding", "example/shop#7 needs you: fix: …"), the
// report of the fixer whose loop holds a PR for you (Report, none for any
// other), its repository, its task's id and PR number when it has them,
// since when it waits (zero when unknown), the daemon it comes from
// (Daemon: set by Merge; the factory's needs.json leaves it out), and what
// it is about (Topic: its PR's title or its task's ticket summary as Topic
// shortens it, "" when neither is known), which every surface shows beside
// its key, since a key alone does not say which of many tasks it is.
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

// leadRe is what a title may start with that says nothing of its topic: a
// bracketed or parenthesized tag ("[PR-28013]", "(wip)"), or a tracker key
// ("PR-28013", "ABC-7") with the separator after it.
var leadRe = regexp.MustCompile(`^\s*(?:\[[^\]]*\]|\([^)]*\)|[A-Z][A-Z0-9]*-\d+\b)\s*[:|·—–-]?\s*`)

// Topic is what a PR's title or a ticket's summary is about, short enough
// to sit beside a key on one line: the title on one line, its leading
// tags and tracker keys removed ("[PR-28013] Add Tailwind tokens" is "Add
// Tailwind tokens"), cut on a word boundary to TopicRunes runes with an
// ellipsis; "" for a title that says nothing more.
func Topic(title string) string {
	t := strings.Join(strings.Fields(title), " ")
	for {
		loc := leadRe.FindStringIndex(t)
		if loc == nil || loc[1] == 0 {
			break
		}
		t = t[loc[1]:]
	}
	r := []rune(t)
	if len(r) <= TopicRunes {
		return t
	}
	cut := string(r[:TopicRunes])
	if i := strings.LastIndexByte(cut, ' '); i > TopicRunes/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:.-") + "…"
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
// beside its own words: "fix" for a PR the factory's fix lane holds for
// you, "review" for one the review daemon's registry says waits on you; ""
// for a task or a blocker, whose line names it already.
func (it Item) Lane() string {
	switch {
	case it.Daemon == DaemonReview:
		return "review"
	case it.Kind == KindPR:
		return "fix"
	}
	return ""
}

// List is what waits on you at At, oldest first (Merge). Factory says the
// running factory daemon's list was read: false while no factory daemon
// runs (its waits are then not in Items); Review says the review daemon's
// registry was read.
type List struct {
	At      time.Time `json:"at"`
	Factory bool      `json:"factory"`
	Review  bool      `json:"review"`
	Items   []Item    `json:"items"`
}

// Len is how many things wait on you: the count every surface shows.
func (l List) Len() int { return len(l.Items) }

// Oldest is the item that has waited longest (the list's first); ok is
// false for an empty list.
func (l List) Oldest() (Item, bool) {
	if len(l.Items) == 0 {
		return Item{}, false
	}
	return l.Items[0], true
}

// Merge is the factory's items and the review daemon's as one list, each
// marked with its daemon: every factory item as its daemon listed it (its
// list is already one item per wait), and each review item of a PR no
// factory item is of (the factory's words of the PR carry the fixer's
// report), the factory's item then waiting since the older of the two; the
// oldest wait first, one of no known start last, ties by key.
func Merge(factory, review []Item) []Item {
	out := make([]Item, 0, len(factory)+len(review))
	byPR := map[string]int{}
	for _, it := range factory {
		it.Daemon = DaemonFactory
		if k := it.PRKey(); k != "" {
			if _, ok := byPR[k]; !ok {
				byPR[k] = len(out)
			}
		}
		out = append(out, it)
	}
	seen := map[string]bool{}
	for _, it := range review {
		it.Daemon = DaemonReview
		k := cmp.Or(it.PRKey(), it.Key)
		if i, ok := byPR[k]; ok {
			if !it.Since.IsZero() && (out[i].Since.IsZero() || it.Since.Before(out[i].Since)) {
				out[i].Since = it.Since
			}
			continue
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, it)
	}
	Sort(out)
	return out
}

// Sort orders items oldest wait first, one of no known start last, ties by
// key, as the factory's needs.json is.
func Sort(items []Item) {
	slices.SortStableFunc(items, func(a, b Item) int {
		switch az, bz := a.Since.IsZero(), b.Since.IsZero(); {
		case az && !bz:
			return 1
		case bz && !az:
			return -1
		}
		return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.Key, b.Key))
	})
}
