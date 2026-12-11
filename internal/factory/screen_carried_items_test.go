package factory

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// The live case's two items (2026-12-10): a finding of the factory's local
// review the fixer could not fix (no comment id: its whole place names it)
// and the PR's description, which only the author ticks. The loop's first
// cycle left both; its second left none, and the loop carried them.
const (
	carriedLocal = "F1 P2 deploy/app/values-production.yaml:63: not fixed. The value lives in the deploy repository, and this run " +
		"cannot push to another repository."
	carriedDesc = "6271637892 description: not fixed. The missing item is a template checklist line, which only the author ticks."
	// carriedLocalWords and carriedDescWords are their words after their places.
	carriedLocalWords = "not fixed. The value lives in the deploy repository, and this run cannot push to another repository."
	carriedDescWords  = "not fixed. The missing item is a template checklist line, which only the author ticks."
)

// carriedCycle writes the first cycle's report of PR work 1 at a head of its
// own, under magnum's reviews directory of layout l, with the live case's
// two items under "## Needs you"; its path and the loop's carry of them.
func carriedCycle(t *testing.T, l paths.Layout) (string, []fixwork.FixCarry) {
	t.Helper()
	first := filepath.Join(l.ReviewDir("factory-fix", "fix", 1, strings.Repeat("cd", 20)), "fx-fixer.md")
	writeReport(t, first, reportText("r-cycle-1", carriedLocal, carriedDesc))
	return first, []fixwork.FixCarry{{Report: first, NeedsYou: []string{carriedLocal, carriedDesc}}}
}

// carriedQuestions are the card's questions of the two carried items, the
// report that holds them first, on PR #n.
func carriedQuestions(first string, n int) []tui.CardQuestion {
	return []tui.CardQuestion{
		{Text: "the local review's F1 at deploy/app/values-production.yaml:63", Place: "P2 deploy/app/values-production.yaml:63",
			Context: "fx-fixer: " + carriedLocalWords, Recommended: -1, Item: "local finding F1 P2 deploy/app/values-production.yaml:63", Report: first},
		{Text: "the PR's description", URL: "https://github.com/example/shop/pull/" + itoa(int64(n)), Context: "fx-fixer: " + carriedDescWords,
			Recommended: -1, Item: "description", Report: first},
	}
}

// sameItems reports whether got are want, field by field, items and
// reports included.
func sameItems(got, want []tui.CardQuestion) bool {
	return sameQuestions(got, want) && slices.EqualFunc(got, want, func(a, b tui.CardQuestion) bool {
		return a.Item == b.Item && a.Report == b.Report && a.Detail == nil && b.Detail == nil
	})
}

// The live case: a loop's first cycle left a local finding (no comment id)
// and the PR's description, its second cycle left none, and the loop ended
// needing you with both carried. Magnum's attention named them, but the
// factory screen read only the second cycle's report: no card, "needs your
// attention (fix)" on the row and "needs of several kinds" in its footer.
// Each carried item is now a card question with its words and no option,
// the report that holds them (the first cycle's) is what e opens, WAITING
// FOR lists both in the fixer's words, the row names the first, and the
// footer says the fixer left them to you.
func TestALoopWhoseNewestReportSaysNoneShowsTheItemsItCarries(t *testing.T) {
	l, st := magnumLayout(t)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	first, carried := carriedCycle(t, l)
	pr, last := factoryCallsPR(t, l, st, reg, 21, carried)
	now := time.Now()
	writeFactoryVerdict(t, l, PRRef{"example/shop", 21}, fixwork.OpenVerdict{Verdict: fixwork.OpenNeedsYou, Why: "needs your attention (fix)",
		Head: strings.Repeat("ab", 20), At: now.Add(time.Minute), Needs: []fixwork.OpenNeed{
			{Kind: "loop", URL: "https://github.com/example/shop/pull/21"},
			{Kind: "remark", URL: "https://github.com/example/shop/pull/21#issuecomment-4100009001"}}}, now)
	d := callsData(t, l)
	cards := d.Cards[-pr.ID]
	c := cards.Question
	if c == nil {
		t.Fatalf("no card of the carried items: %+v", cards.Task)
	}
	if want := carriedQuestions(first, 21); !sameItems(c.Questions, want) {
		t.Errorf("the card's questions\n%+v\nwant\n%+v", c.Questions, want)
	}
	if cards.Task.FixReport != first || cards.Task.FixReport == last {
		t.Errorf("e opens %q, want the first cycle's report %q, which holds the items", cards.Task.FixReport, first)
	}
	if cards.Task.WaitingFor != "you: fx-fixer left you 2 items: e opens its report" ||
		!slices.Equal(cards.Task.FixNeeds, []string{carriedLocal, "description: " + carriedDescWords}) {
		t.Errorf("WAITING FOR %q, items %q; want both carried items in the fixer's words", cards.Task.WaitingFor, cards.Task.FixNeeds)
	}
	row := rowOf(t, d, "shop#21")
	if row.Group != tui.GroupNeedsYou || row.Move != "enter shows the 2 items it left you" || row.Class != string(waits.ClassFixerItems) {
		t.Errorf("the row: group %v, move %q, class %s; want NEEDS YOU, enter on the items, the fixer's items", row.Group, row.Move, row.Class)
	}
	if what := row.WaitsOn[0].What; strings.Contains(what, "needs your attention") || !strings.Contains(what, "F1 P2 deploy/app") {
		t.Errorf("the row waits on %q, want the first carried item in the fixer's words", what)
	}
	for _, line := range row.Why {
		if strings.Contains(line, "several kinds") {
			t.Errorf("the footer says %q, want the fixer's items named", line)
		}
	}
	if !slices.Contains(row.Why, "not automatic: "+waits.Info(waits.ClassFixerItems).NotAuto) {
		t.Errorf("the footer %q, want it to say the fixer left these items to you", row.Why)
	}
}

// A carried local finding has no comment id and no thread: it is a card
// question all the same, titled by its local id and place, with its words,
// no link and no option; so is a carried description item, at the PR's
// page. A decision call beside them stays a call with its options, first.
func TestCarriedItemsWithNoThreadAreCardsBesideACall(t *testing.T) {
	l, st := magnumLayout(t)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	first, carried := carriedCycle(t, l)
	pr, last := factoryCallsPR(t, l, st, reg, 22, carried, authorsEntry)
	c := callsData(t, l).Cards[-pr.ID].Question
	if c == nil || len(c.Questions) != 3 {
		t.Fatalf("the card %+v, want the call and both carried items", c)
	}
	if q := c.Questions[0]; q.Thread != 4322458360 || q.Item != "" || !slices.Equal(q.Options, sketchOptions) || q.Report != last {
		t.Errorf("the call %+v, want the author's call with its options, from the last report", q)
	}
	if want := carriedQuestions(first, 22); !sameItems(c.Questions[1:], want) {
		t.Errorf("the items\n%+v\nwant\n%+v", c.Questions[1:], want)
	}
	if row := rowOf(t, callsData(t, l), "shop#22"); row.Move != "enter answers its call" || row.Class != string(waits.ClassFixerCalls) {
		t.Errorf("the row: move %q, class %s; want the call's", row.Move, row.Class)
	}
}

// A loop held for you whose raise magnum refused while its row was not
// reviewed (a round claimed the PR: fixwork.RaiseNeedsReviewed) showed
// nothing of what it left you until the factory's raise went through. Its
// own record now gives the card, while the loop's head is the PR's head;
// at another head (a push since) the items are that head's no more, and a
// raise magnum refused for another reason shows nothing either.
func TestAHeldLoopsItemsShowWhileMagnumsRowIsNotReviewed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		head    string
		refused string
		card    bool
	}{
		{"refused until reviewed", strings.Repeat("ab", 20), "example/shop#23 is reviewing: " + fixwork.RaiseNeedsReviewed + " alone", true},
		{"not answered yet", strings.Repeat("ab", 20), "", true},
		{"another head", strings.Repeat("ef", 20), "example/shop#23 is reviewing: " + fixwork.RaiseNeedsReviewed + " alone", false},
		{"refused otherwise", strings.Repeat("ab", 20), "magnum keeps its own attention", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, st := magnumLayout(t)
			reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
			first, carried := carriedCycle(t, l)
			pr := magnumPR(t, st, 23, tc.head, nil)
			setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour)})
			w := factoryWork(t, reg, 23, registry.PRWorkHeld, 2, nil)
			last := filepath.Join(l.ReviewDir("factory-fix", "fix", int(w.ID), strings.Repeat("ab", 20)), "fx-fixer.md")
			writeReport(t, last, reportText("r-cycle-2"))
			a := &loopAttention{Why: callsMsg(last, 23, carried), Cause: causeNeedsYou, At: time.Now().Add(-time.Minute)}
			if tc.refused != "" {
				a.Answered, a.Refused = time.Now(), tc.refused
			}
			writeWorkFile(t, l, 23, fixLoopFile, fixLoop{StartedAt: time.Now().Add(-time.Hour), By: "autofix", Carried: carried,
				Ended: causeNeedsYou, Attention: a})
			if err := st.TransitionPR(t.Context(), pr.ID, nil, store.PRReviewing, nil); err != nil {
				t.Fatal(err)
			}
			d := callsData(t, l)
			c := d.Cards[-pr.ID].Question
			if !tc.card {
				if c != nil {
					t.Fatalf("a card %+v, want none", c)
				}
				return
			}
			if c == nil || !sameItems(c.Questions, carriedQuestions(first, 23)) {
				t.Fatalf("the card %+v, want the carried items from the loop's record", c)
			}
			if !c.Calls.Unraised {
				t.Errorf("the card's calls %+v, want it unraised: magnum refuses d and T until the raise lands", c.Calls)
			}
			row := rowOf(t, d, "shop#23")
			if row.Group != tui.GroupNeedsYou || row.Move != "enter shows the 2 items it left you" {
				t.Errorf("the row: group %v, move %q; want NEEDS YOU with the items", row.Group, row.Move)
			}
		})
	}
}

// fixerItem names each kind of entry that is no decision call in the
// screen's own words, with the link GitHub gives it: a review body and a
// comment at their anchors, a thread by the step msg's call says, a CI
// check with none, a conflict by its paths at the PR's page, and an entry
// magnum cannot read as such, its words whole.
func TestEachItemKindHasItsTitleAndLink(t *testing.T) {
	page := "https://github.com/example/shop/pull/9"
	for _, tc := range []struct {
		entry, title, url, place string
	}{
		{"4100000701 review: not fixed. asks why the flag exists", "a reviewer's review body", page + "#pullrequestreview-4100000701", ""},
		{"4100000702 comment: not fixed. asks for a screenshot", "a reviewer's comment", page + "#issuecomment-4100000702", ""},
		{"4100000703 app/a.rb:3: fixed in c0c0c0c. reply failed", "the thread at app/a.rb:3", page + "#discussion_r4100000703", "app/a.rb:3"},
		{"129341926468 ci: not fixed. flaky: the runner died", "a failed check of the PR's CI", "", ""},
		{"conflict: db/schema.rb: not fixed. both sides change the column", "the conflict with the base in db/schema.rb", page, ""},
		{"the fixer's own words without an id", "an item magnum cannot read", "", ""},
	} {
		got := fixerItem(fixwork.LoopEntry{Entry: tc.entry, Report: "/r.md"}, page, nil)
		if got.Title != tc.title || got.URL != tc.url || got.Place != tc.place || got.Item == "" || got.Report != "/r.md" || got.Words == "" {
			t.Errorf("%q: %+v, want %q at %q, place %q", tc.entry, got, tc.title, tc.url, tc.place)
		}
	}
}

// A thread that the loop left you as an item (its fixer's entry names it,
// with no decision to make) and that the look's raise names as a call too
// shows once: the item, which the card holds first, keeps its place, and the
// look's call of the same thread adds no second question (mutant: compare
// by Thread alone, which an item does not set).
func TestAThreadLeftAsAnItemAndRaisedAsACallShowsOnce(t *testing.T) {
	l, _ := magnumLayout(t)
	report := filepath.Join(l.ReviewDir("factory-fix", "fix", 1, strings.Repeat("cd", 20)), "fx-fixer.md")
	writeReport(t, report, reportText("r-cycle-1"))
	entry := "4100 P2 app/models/offer.rb:12: not fixed. The rename needs the author."
	item := fixerItem(fixwork.LoopEntry{Entry: entry, Report: report}, "https://github.com/example/shop/pull/7", nil)
	v := &PRState{ID: 1, Calls: []FixerCall{item}, FixNeeds: []string{entry}, FixReport: report}
	m := &magnumRegistry{l: l, now: time.Now, dueSince: map[int64]time.Time{}}
	m.fillLookCalls(t.Context(), nil, v, []fixwork.LookCall{{Thread: 4100, URL: "https://github.com/example/shop/pull/7#discussion_r4100",
		Report: report, At: time.Now(), Entry: "4100 P2 app/models/offer.rb:12: not fixed. The author's call: (a) rename (b) keep."}})
	if len(v.Calls) != 1 || v.Calls[0].Item != "id 4100" || len(v.FixNeeds) != 1 {
		t.Errorf("calls %+v, needs %q; want the item alone", v.Calls, v.FixNeeds)
	}
}
