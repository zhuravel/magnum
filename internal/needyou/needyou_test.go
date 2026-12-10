package needyou

import (
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

func keys(items []Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Daemon+":"+it.Key)
	}
	return out
}

// Merge keeps every item of the factory's list, adds each review item of a
// PR the factory's list does not name (the repository's case aside), one
// per PR, marks each with its daemon, and orders them oldest first with the
// ones of no known start last (by key); a PR both daemons name keeps the factory's
// words and the older start.
func TestMergeListsEachPROnceOldestFirst(t *testing.T) {
	factory := []Item{
		{Key: "13", Kind: KindTask, Line: "PR-12345 questions", Repo: "example/shop", Task: 13, Since: t0.Add(-time.Hour)},
		{Key: "example/shop#7", Kind: KindPR, Line: "example/shop#7 your call", Repo: "example/shop", PR: 7, Since: t0.Add(-2 * time.Hour)},
		{Key: "example/shop#7 QA on void", Kind: KindPR, Line: "example/shop#7 QA on void", Repo: "example/shop", PR: 7, Since: t0.Add(-30 * time.Minute)},
		{Key: "factory:disk", Kind: KindFactory, Line: "factory: disk full"},
	}
	review := []Item{
		{Key: "Example/Shop#7", Kind: KindPR, Line: "Example/Shop#7 needs attention", Repo: "Example/Shop", PR: 7, Since: t0.Add(-5 * time.Hour)},
		{Key: "example/widget#3", Kind: KindPR, Line: "example/widget#3 your approval", Repo: "example/widget", PR: 3, Since: t0.Add(-3 * time.Hour)},
		{Key: "example/widget#3", Kind: KindPR, Line: "example/widget#3 stalemate", Repo: "example/widget", PR: 3, Since: t0.Add(-4 * time.Hour)},
		{Key: "example/widget#9", Kind: KindPR, Line: "example/widget#9 deploy first", Repo: "example/widget", PR: 9},
	}
	got := Merge(factory, review)
	want := []string{"factory:example/shop#7", "review:example/widget#3", "factory:13", "factory:example/shop#7 QA on void",
		"review:example/widget#9", "factory:factory:disk"}
	if !slices.Equal(keys(got), want) {
		t.Fatalf("Merge = %v, want %v", keys(got), want)
	}
	if got[0].Line != "example/shop#7 your call" || !got[0].Since.Equal(t0.Add(-5*time.Hour)) {
		t.Errorf("the PR both name: %+v, want the factory's words since the review's older start", got[0])
	}
	if got[1].Line != "example/widget#3 your approval" {
		t.Errorf("a PR the review side names twice keeps its first item: %+v", got[1])
	}
	l := List{Items: got}
	if o, ok := l.Oldest(); !ok || o.Key != "example/shop#7" || l.Len() != 6 {
		t.Errorf("Oldest = %+v %v, Len %d; want example/shop#7 of 6", o, ok, l.Len())
	}
	if _, ok := (List{}).Oldest(); ok {
		t.Error("an empty list has an oldest item")
	}
}

// An item's lane names the daemon's side of a PR's wait: the factory's fix
// lane, the review daemon's registry; a task or a blocker names none.
func TestLaneNamesWhereAPRWaitComesFrom(t *testing.T) {
	for _, c := range []struct {
		it   Item
		want string
	}{
		{Item{Kind: KindPR, Daemon: DaemonFactory}, "fix"},
		{Item{Kind: KindPR, Daemon: DaemonReview}, "review"},
		{Item{Kind: KindTask, Daemon: DaemonFactory}, ""},
		{Item{Kind: KindFactory, Daemon: DaemonFactory}, ""},
	} {
		if got := c.it.Lane(); got != c.want {
			t.Errorf("%+v: lane %q, want %q", c.it, got, c.want)
		}
	}
	if k := (Item{Repo: "Example/Shop", PR: 7}).PRKey(); k != "example/shop#7" {
		t.Errorf("PRKey = %q", k)
	}
	if k := (Item{Repo: "example/shop"}).PRKey(); k != "" {
		t.Errorf("an item of no PR has PR key %q", k)
	}
}

// A topic is the title without its leading tags and tracker keys, on one
// line, cut on a word boundary to about TopicRunes runes with an ellipsis;
// a title that says nothing more has none, so the key stands alone.
func TestTopicIsTheTitleWithoutItsKeysCutOnAWord(t *testing.T) {
	for _, c := range []struct{ title, want string }{
		{"[PR-28013] Add Tailwind tokens to the theme", "Add Tailwind tokens to the theme"},
		{"PR-28013: Add Tailwind tokens", "Add Tailwind tokens"},
		{"PR-28013 Add Tailwind tokens", "Add Tailwind tokens"},
		{"[WIP] (PR-1) ABC-7 - Fix the  coupon\n export", "Fix the coupon export"},
		{"Upgrade Alpine 3.25 and nginx 1.29 in every image we build", "Upgrade Alpine 3.25 and nginx 1.29 in…"},
		{"Supercalifragilisticexpialidocious-and-more-of-the-same-word", "Supercalifragilisticexpialidocious-and-m…"},
		{"", ""},
		{"[PR-28013]", ""},
		{"PR-28013", ""},
	} {
		got := Topic(c.title)
		if got != c.want {
			t.Errorf("Topic(%q) = %q, want %q", c.title, got, c.want)
		}
		if n := len([]rune(got)); n > TopicRunes+1 {
			t.Errorf("Topic(%q) is %d runes", c.title, n)
		}
	}
}

// An item's parts are its name and its short wait apart, as its line has
// them; a line that does not end in its wait is the name alone.
func TestPartsSplitTheLineIntoNameAndWait(t *testing.T) {
	for _, c := range []struct {
		it         Item
		name, wait string
	}{
		{Item{Key: "13", Line: "PR-12345 questions", Wait: "questions"}, "PR-12345", "questions"},
		{Item{Key: "example/shop#7", Line: "example/shop#7 your call", Wait: "your call"}, "example/shop#7", "your call"},
		{Item{Key: "factory:disk", Line: "factory disk is full", Wait: "something else"}, "factory disk is full", ""},
		{Item{Key: "13", Line: "questions", Wait: "questions"}, "questions", ""},
		{Item{Key: "13", Wait: "questions"}, "13", "questions"},
	} {
		if name, wait := c.it.Parts(); name != c.name || wait != c.wait {
			t.Errorf("%+v: parts %q %q, want %q %q", c.it, name, wait, c.name, c.wait)
		}
	}
}
