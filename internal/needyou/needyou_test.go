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

// Merge lists each PR once, the repository's case aside. The factory's
// items of one PR (a task's wait, its fix lane's call, its staging QA) are
// one item that lists each wait with its lane, the task's when one is
// among them; the review side adds a PR the factory side does not name,
// once; a PR both name keeps the factory's words and the older start.
// Each item is marked with its daemon, and they come oldest first, the
// ones of no known start last (by key).
func TestMergeListsEachPROnceOldestFirst(t *testing.T) {
	factory := []Item{
		{Key: "13", Kind: KindTask, Line: "PR-12345 questions", Wait: "questions", Words: "PR-12345: you: 2 questions",
			Repo: "example/shop", Task: 13, Since: t0.Add(-time.Hour)},
		{Key: "14", Kind: KindTask, Line: "PR-12346 ready to push", Wait: "ready to push", Words: "PR-12346: you: ready",
			Repo: "example/shop", Task: 14, PR: 7, Since: t0.Add(-time.Hour), Topic: "Coupon CSV export"},
		{Key: "example/shop#7", Kind: KindPR, Line: "example/shop#7 your call", Wait: "your call", Words: "example/shop#7 needs you: fix: 1 call",
			Repo: "example/shop", PR: 7, Since: t0.Add(-2 * time.Hour), Report: "claude-fix.md"},
		{Key: "example/shop#7 QA on void", Kind: KindPR, Line: "example/shop#7 QA on void needs you", Wait: "QA on void needs you",
			Repo: "example/shop", PR: 7, Since: t0.Add(-30 * time.Minute)},
		{Key: "14", Kind: KindTask, Line: "PR-12346 ready", Wait: "ready", Repo: "example/shop", Task: 14, PR: 7, Since: t0.Add(-6 * time.Hour)},
		{Key: "factory:disk", Kind: KindFactory, Line: "factory: disk full"},
	}
	review := []Item{
		{Key: "Example/Shop#7", Kind: KindPR, Line: "Example/Shop#7 needs attention", Wait: "needs attention", Repo: "Example/Shop", PR: 7,
			Since: t0.Add(-5 * time.Hour)},
		{Key: "example/widget#3", Kind: KindPR, Line: "example/widget#3 your approval", Wait: "your approval", Repo: "example/widget", PR: 3,
			Since: t0.Add(-3 * time.Hour)},
		{Key: "Example/Widget#3", Kind: KindPR, Line: "Example/Widget#3 stalemate", Wait: "stalemate", Repo: "Example/Widget", PR: 3,
			Since: t0.Add(-4 * time.Hour)},
		{Key: "example/widget#9", Kind: KindPR, Line: "example/widget#9 deploy first", Wait: "deploy first", Repo: "example/widget", PR: 9},
	}
	got := Merge(factory, review)
	want := []string{"factory:14", "review:example/widget#3", "factory:13", "review:example/widget#9", "factory:factory:disk"}
	if !slices.Equal(keys(got), want) {
		t.Fatalf("Merge = %v, want %v", keys(got), want)
	}
	pr := got[0]
	if pr.Kind != KindTask || pr.Task != 14 || pr.PR != 7 || pr.Topic != "Coupon CSV export" || pr.Report != "claude-fix.md" ||
		pr.Wait != "ready to push, your call (fix), QA on void needs you (qa)" || pr.Line != "PR-12346 "+pr.Wait || pr.Lane() != "" ||
		!pr.Since.Equal(t0.Add(-6*time.Hour)) || !slices.Equal(pr.Waits, []string{"ready to push", "your call (fix)", "QA on void needs you (qa)"}) {
		t.Errorf("the PR the factory names three times: %+v, want one item of the task with each wait and the oldest start", pr)
	}
	if name, wait := pr.Parts(); name != "PR-12346" || wait != pr.Wait {
		t.Errorf("its parts %q %q", name, wait)
	}
	if pr.Words != "PR-12346: you: ready; example/shop#7 needs you: fix: 1 call" {
		t.Errorf("its words %q, want each part's", pr.Words)
	}
	if got[1].Line != "example/widget#3 your approval" || !got[1].Since.Equal(t0.Add(-4*time.Hour)) {
		t.Errorf("a PR the review side names twice keeps its first item, since the older start: %+v", got[1])
	}
	if got[2].Wait != "questions" || got[2].Waits != nil {
		t.Errorf("an item alone keeps its wait: %+v", got[2])
	}
	l := List{Items: got}
	if o, ok := l.Oldest(); !ok || o.Key != "14" || l.Len() != 5 {
		t.Errorf("Oldest = %+v %v, Len %d; want 14 of 5", o, ok, l.Len())
	}
	if _, ok := (List{}).Oldest(); ok {
		t.Error("an empty list has an oldest item")
	}
}

// An item's lane names the daemon's side of a PR's wait: the factory's fix
// lane, the review daemon's registry, or the lane its source names (From:
// home's row of your own PR whose wait is the factory's QA); a task or a
// blocker names none, nor does an item of several waits.
func TestLaneNamesWhereAPRWaitComesFrom(t *testing.T) {
	for _, c := range []struct {
		it   Item
		want string
	}{
		{Item{Kind: KindPR, Daemon: DaemonFactory}, "fix"},
		{Item{Key: "example/shop#7 QA on void", Kind: KindPR, Daemon: DaemonFactory}, "qa"},
		{Item{Kind: KindPR, Daemon: DaemonReview}, "review"},
		{Item{Kind: KindPR, Daemon: DaemonReview, From: "qa"}, "qa"},
		{Item{Kind: KindPR, Daemon: DaemonFactory, From: "fix", Waits: []string{"a (qa)", "b (fix)"}}, ""},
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

// A topic is the title without a leading tracker key, bracketed ("[ABC-123]")
// or with a colon ("ABC-123:"), or without the item's own keys in any of
// those forms or before a space, on one line, cut on a word boundary to
// about TopicRunes runes (runes, not bytes) with an ellipsis; a title that
// says nothing more has none, so the key stands alone. Words that look
// like a key but are the title's own stay.
func TestTopicIsTheTitleWithoutItsKeysCutOnAWord(t *testing.T) {
	for _, c := range []struct {
		title string
		keys  []string
		want  string
	}{
		{"[PR-28013] Add Tailwind tokens to the theme", nil, "Add Tailwind tokens to the theme"},
		{"PR-28013: Add Tailwind tokens", nil, "Add Tailwind tokens"},
		{"PR-28013 Add Tailwind tokens", []string{"PR-28013"}, "Add Tailwind tokens"},
		{"pr-28013 - Add Tailwind tokens", []string{"PR-28013"}, "Add Tailwind tokens"},
		{"[PR-28013] [PR-28014]: Two at once", nil, "Two at once"},
		{"UTF-8 export of the coupons", nil, "UTF-8 export of the coupons"},
		{"CVE-2024-1234 fix in the session cookie", nil, "CVE-2024-1234 fix in the session cookie"},
		{"(Re)write the importer", nil, "(Re)write the importer"},
		{"[WIP] Fix the  coupon\n export", nil, "[WIP] Fix the coupon export"},
		{"Upgrade Alpine 3.25 and nginx 1.29 in every image we build", nil, "Upgrade Alpine 3.25 and nginx 1.29 in…"},
		{"Supercalifragilisticexpialidocious-and-more-of-the-same-word", nil, "Supercalifragilisticexpialidocious-and-m…"},
		{"Перевірка експорту купонів для кожного магазину мережі", nil, "Перевірка експорту купонів для кожного…"},
		{"Найважливіший суперкаліфраджилістикекспіалідозний-і-ще-трохи-слів", nil, "Найважливіший суперкаліфраджилістикекспі…"},
		{"", nil, ""},
		{"[PR-28013]", nil, ""},
		{"PR-28013", []string{"PR-28013"}, ""},
	} {
		got := Topic(c.title, c.keys...)
		if got != c.want {
			t.Errorf("Topic(%q, %q) = %q, want %q", c.title, c.keys, got, c.want)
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

// The one item of a PR's waits keeps the key of each wait it joins, its
// own first, so a key the factory gave one of them still names the item
// (`magnum goto`), and a key no wait has any more names none. An item of
// one wait keeps its key alone.
func TestMergeKeepsTheKeyOfEachWaitItJoins(t *testing.T) {
	got := Merge([]Item{
		{Key: "example/shop#7 your call", Kind: KindPR, Line: "example/shop#7 your call", Wait: "your call", Repo: "example/shop", PR: 7,
			Since: t0.Add(-2 * time.Hour)},
		{Key: "example/shop#7 QA on void", Kind: KindPR, Line: "example/shop#7 QA on void", Wait: "QA", Repo: "example/shop", PR: 7,
			Since: t0.Add(-time.Hour)},
		{Key: "13", Kind: KindTask, Line: "PR-12345 questions", Wait: "questions", Task: 13},
	}, nil)
	if len(got) != 2 || !slices.Equal(got[0].Keys, []string{"example/shop#7 your call", "example/shop#7 QA on void"}) {
		t.Fatalf("Merge = %+v, want the PR's item with the key of each of its waits", got)
	}
	if got[1].Keys != nil {
		t.Errorf("an item of one wait has keys %v", got[1].Keys)
	}
}

// The one item of a PR's waits names the lane of each wait beside the key
// of that wait, in step (Waits[i] and Keys[i] are one wait's), a lane its
// source named (From) too, and keeps no lane of its own, since each wait
// names its own: its JSON gives no lane that one of its waits alone had.
func TestAJoinedItemNamesEachWaitsLaneBesideItsKey(t *testing.T) {
	got := Merge([]Item{
		{Key: "example/shop#7", Kind: KindPR, Line: "example/shop#7 QA bugs on void", Wait: "QA bugs on void", Repo: "example/shop", PR: 7,
			Since: t0.Add(-2 * time.Hour), From: "qa"},
		{Key: "example/shop#7 your call", Kind: KindPR, Line: "example/shop#7 your call", Wait: "your call", Repo: "example/shop", PR: 7,
			Since: t0.Add(-time.Hour)},
	}, nil)
	if len(got) != 1 {
		t.Fatalf("Merge = %+v, want one item of the PR", got)
	}
	it := got[0]
	if !slices.Equal(it.Waits, []string{"QA bugs on void (qa)", "your call (fix)"}) ||
		!slices.Equal(it.Keys, []string{"example/shop#7", "example/shop#7 your call"}) {
		t.Errorf("waits %q, keys %q: want each wait's lane beside its key, in step", it.Waits, it.Keys)
	}
	if it.From != "" || it.Lane() != "" {
		t.Errorf("the joined item's own lane %q (from %q), want none", it.Lane(), it.From)
	}
}
