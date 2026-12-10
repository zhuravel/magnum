package fixwork

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
)

// The entries the live case's loop left you (in placeholders): a local
// review's finding with no thread, the review body's description item, and
// a call in magnum's thread that the second cycle left again in new words.
const (
	itemLocal = "F1 P2 deploy/app/values-production.yaml:63: not fixed. The value lives in the deploy repository, and this run " +
		"cannot push to another repository."
	itemDesc     = "6271637892 description: not fixed. The missing item is a template checklist line, which only the author ticks."
	itemCallOld  = "4100 P2 app/a.rb:9: not fixed. The author's call: (a) keep it, or (b) drop it?"
	itemCallNew  = "4100 P2 app/a.rb:11: not fixed. The author's call: (a) keep the rename, or (b) drop it?"
	itemConflict = "conflict: db/schema.rb: the base renames the column this PR reads"
)

// A loop's end names each entry it leaves you once, the newest cycle's
// entry winning at its place in the newest cycle, as LoopCalls names a
// call: by comment id, a local review's finding by its whole name (its id,
// priority and place), a conflict by its paths. Each entry keeps the
// report of the cycle that left it and that cycle's details, so a card
// shows the words its fixer wrote and e opens the report that holds them.
func TestLoopEntriesNameEachEntryOnceTheNewestCyclesWinning(t *testing.T) {
	details := map[string]CallDetail{"4100": {Question: "Keep the rename?"}}
	carried := []FixCarry{
		{Report: "/r/cycle-1/fx-fixer.md", NeedsYou: []string{itemLocal, itemCallOld, itemConflict}},
		{Report: "/r/cycle-2/fx-fixer.md", NeedsYou: []string{itemDesc, itemLocal}},
	}
	got := LoopEntries(carried, []string{itemCallNew, itemConflict}, "/r/cycle-3/fx-fixer.md", details)
	want := []LoopEntry{
		{Entry: itemDesc, Report: "/r/cycle-2/fx-fixer.md"},
		{Entry: itemLocal, Report: "/r/cycle-2/fx-fixer.md"},
		{Entry: itemCallNew, Report: "/r/cycle-3/fx-fixer.md", Details: details},
		{Entry: itemConflict, Report: "/r/cycle-3/fx-fixer.md", Details: details},
	}
	if !slices.EqualFunc(got, want, func(a, b LoopEntry) bool {
		return a.Entry == b.Entry && a.Report == b.Report && len(a.Details) == len(b.Details)
	}) {
		t.Errorf("the loop's entries\n%+v\nwant\n%+v", got, want)
	}
	other := "F2 P2 deploy/app/values-production.yaml:63: not fixed. another finding at the same line"
	if got := LoopEntries(nil, []string{itemLocal, other}, "/r/fx-fixer.md", nil); len(got) != 2 {
		t.Errorf("two local findings of one place by their own ids: %+v, want both", got)
	}
	if got := LoopEntries(nil, nil, "/r/fx-fixer.md", nil); len(got) != 0 {
		t.Errorf("a loop that left nothing: %+v", got)
	}
}

// A loop's end names the report of the newest cycle that left one of the
// entries it names, not the last cycle's when that one left none: on
// 2026-12-10 a loop's end named the second cycle's report, which has no F1,
// for the first cycle's local finding, and `magnum status` sent you to it.
// A newer cycle's entry names its own report. Mutant: the last report.
func TestALoopsEndNamesTheReportThatHoldsItsEntries(t *testing.T) {
	const prURL, ref = "https://github.com/example/shop/pull/7", "example/shop#7"
	carried := []FixCarry{{Report: "/r/cycle-1/fx-fixer.md", NeedsYou: []string{itemLocal}}}
	got := LoopNeedsText(carried, nil, nil, "/r/cycle-2/fx-fixer.md", prURL, ref, true)
	if want := "1 finding needs your call (local finding F1 P2 deploy/app/values-production.yaml:63): /r/cycle-1/fx-fixer.md"; got != want {
		t.Errorf("the end of a loop whose last cycle left nothing:\n%s\nwant\n%s", got, want)
	}
	if got := LoopNeedsText(carried, []string{itemDesc}, nil, "/r/cycle-2/fx-fixer.md", prURL, ref, true); !strings.HasSuffix(got,
		": /r/cycle-2/fx-fixer.md") {
		t.Errorf("the end of a loop whose last cycle left an entry: %s, want the last report", got)
	}
}

// The report a loop's end names holds what it asks in each of the end's three
// forms: a call magnum reads (a conflict's), the entries it names, and the
// counted words; a loop whose cycles left nothing names the last report. Mutants:
// the last report in the calls' text, in the counted words, or no report when
// no cycle left anything.
func TestALoopsEndNamesTheReportThatHoldsItsEntriesInEveryForm(t *testing.T) {
	const prURL, ref = "https://github.com/example/shop/pull/7", "example/shop#7"
	const first, last = "/r/cycle-1/fx-fixer.md", "/r/cycle-2/fx-fixer.md"
	if got := LoopNeedsText([]FixCarry{{Report: first, NeedsYou: []string{itemConflict}}}, nil, nil, last, prURL, ref, true); !strings.HasSuffix(got,
		"; details: "+first) {
		t.Errorf("the end of a loop whose first cycle left a conflict: %s, want the first report", got)
	}
	if got := LoopNeedsText([]FixCarry{{Report: first, NeedsYou: []string{itemLocal}}}, nil, nil, last, prURL, ref, false); !strings.HasSuffix(got,
		": "+first) {
		t.Errorf("the end of a loop whose first cycle left a finding, counted: %s, want the first report", got)
	}
	if got := LoopNeedsText([]FixCarry{{Report: first}}, nil, nil, last, prURL, ref, false); !strings.HasSuffix(got, ": "+last) {
		t.Errorf("the end of a loop whose cycles left nothing: %s, want the last report", got)
	}
}

// The PR's description is one item whichever review's id its entry names:
// each cycle's entry names the review that cycle fixed, so two cycles that
// left the description leave it once, the newest cycle's entry winning.
func TestLoopEntriesNameThePRsDescriptionOnce(t *testing.T) {
	older := "6271637892 description: not fixed. The checklist line is the author's to tick."
	newer := "6271637999 description: not fixed. The checklist line is still the author's to tick."
	got := LoopEntries([]FixCarry{{Report: "/r/cycle-1/fx-fixer.md", NeedsYou: []string{older}}}, []string{newer}, "/r/cycle-2/fx-fixer.md", nil)
	if len(got) != 1 || got[0].Entry != newer || got[0].Report != "/r/cycle-2/fx-fixer.md" {
		t.Errorf("two cycles' description entries: %+v, want the newest alone", got)
	}
}

// The fixer's "## Other reviewers" line `no reply: asks for nothing` of a
// review body or a conversation comment is its judgment that the item asks
// nothing of the author (a bot's status comment, a summary of the review's
// threads): read for both, by id; a thread, another verdict, a waiting or
// answered item, and a line of no id are none.
func TestRemarksNothingReadsTheItemsTheFixerJudgedToAskForNothing(t *testing.T) {
	lines := []string{
		"4300 example-bot comment: no reply: asks for nothing",
		"4301 rev-ann review: no reply: Asks for nothing",
		"4302 rev-ann comment: replied: Answer",
		"4303 rev-ann app/a.rb:9: no reply: asks for nothing",
		"4304 rev-ann comment: no reply: waits for the author",
		"none",
	}
	want := []JudgedRemark{{ID: 4300, Author: "example-bot", Kind: ItemComment}, {ID: 4301, Author: "rev-ann", Kind: ItemReview}}
	if got := RemarksNothing(lines); !slices.Equal(got, want) {
		t.Errorf("the remarks judged to ask for nothing: %+v, want the comment and the review body", got)
	}
}

// A judged line names a remark only with its id, its place and its author
// (github.SameLogin: case and "[bot]" do not matter): a line with the right
// id but another author or place names nothing, so it drops no item.
func TestAJudgedLineNamesOnlyTheRemarkOfItsAuthorAndPlace(t *testing.T) {
	r := ExternalRemark{Kind: ItemComment, ID: 4300, Author: "example-bot"}
	for _, c := range []struct {
		j    JudgedRemark
		want bool
	}{
		{JudgedRemark{ID: 4300, Author: "example-bot", Kind: ItemComment}, true},
		{JudgedRemark{ID: 4300, Author: "Example-Bot[bot]", Kind: ItemComment}, true},
		{JudgedRemark{ID: 4300, Author: "rev-ann", Kind: ItemComment}, false},
		{JudgedRemark{ID: 4300, Author: "example-bot", Kind: ItemReview}, false},
		{JudgedRemark{ID: 4301, Author: "example-bot", Kind: ItemComment}, false},
	} {
		if got := c.j.Names(r); got != c.want {
			t.Errorf("%+v names the comment: %v, want %v", c.j, got, c.want)
		}
	}
}

// A handed remark (another reviewer's comment or review body) the loop's
// fixer judged to ask for nothing no longer holds the PR as a need: it is
// seen, as a handed bot's receipt is. Another handed remark still needs
// you, and a thread the fixer judged so stays a thread that needs you.
func TestARemarkItsFixerJudgedToAskForNothingHoldsNothing(t *testing.T) {
	status := Item{Key: "remark:4300", Class: ClassPerson, Kind: ItemComment, URL: prPage + "#issuecomment-4300", By: "example-bot"}
	asks := Item{Key: "remark:4302", Class: ClassPerson, Kind: ItemComment, URL: prPage + "#issuecomment-4302", By: "rev-ann"}
	thread := personThread(4100)
	f := idleFacts()
	f.Items = []Item{status, asks, thread}
	f.Ledger.Handed = map[string]time.Time{status.Key: openNow, asks.Key: openNow, thread.Key: openNow}
	f.Ledger.Nothing = map[string]time.Time{status.Key: openNow, thread.Key: openNow}
	_, needs := SortOpen(f.Items, f.Ledger)
	if got := itemKeys(needs); !slices.Equal(got, []string{asks.Key, thread.Key}) {
		t.Errorf("needs %v, want the remark that asks and the thread, not the one judged to ask for nothing", got)
	}
	f.Items = []Item{status}
	if v, _, _ := DecideOpen(f); v.Verdict != OpenIdle {
		t.Errorf("the judged remark alone: verdict %s (%s), want idle", v.Verdict, v.Why)
	}
}

// A login listed under [github] bots is a bot wherever magnum asks
// (github.IsBot): its conversation comment is a bot's item, never a
// person's remark, so once handed it holds nothing.
func TestAConfiguredBotsCommentIsNoPersonsRemark(t *testing.T) {
	t.Cleanup(func() { github.SetBots(nil) })
	read := LookRead{Items: ExternalItems{Conversation: []ExternalRemark{{Kind: ItemComment, ID: 4300, Author: "example-bot",
		URL: prPage + "#issuecomment-4300", Body: "Deployed to staging"}}}}
	if got := OthersItemsOf(read, QuietRules{}); len(got) != 1 || got[0].Class != ClassPerson {
		t.Fatalf("before the list: %+v, want a person's comment", got)
	}
	github.SetBots([]string{"Example-Bot"})
	items := OthersItemsOf(read, QuietRules{})
	if len(items) != 1 || items[0].Class != ClassBot {
		t.Fatalf("with the list: %+v, want a bot's comment", items)
	}
	l := Ledger{Handed: map[string]time.Time{items[0].Key: openNow}}
	if _, needs := SortOpen(items, l); len(needs) != 0 {
		t.Errorf("the configured bot's handed comment needs you: %+v", needs)
	}
}
