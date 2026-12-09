package factory

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/tui"
)

// The calls' details: the fixer's "## Call details" block of the author's
// call of the screen's tests (authorsEntry), its two options.

// authorsDetailLines are the lines of the author's call's block.
var authorsDetailLines = []string{
	"question: Should a renamed record be decided as a whole, or field by field?",
	"contrast: today | A renamed record keeps each field's own choice.",
	"person: Alice | a merchant",
	"person: Bob | on staff",
	"option 1: Decide a renamed record as a whole",
	"Alice: Her renamed offer keeps its whole record.",
	"Bob: Sees one record per rename.",
	"effect: One rule for every rename.",
	"size: M",
	"specs: 1",
	"file: app/models/merger.rb:287",
	"option 2: Keep field choices, show every conflict",
	"Alice: Picks each field of her offer.",
	"Bob: Sees every conflicting setting.",
	"effect: The merge screen grows a column per field.",
	"size: L",
	"specs: 2",
	"file: app/views/merges/show.html.erb:12",
	"pick: 1 | The PR's ADR keeps a renamed record whole.",
	"why you: Option 2 reverses the PR's ADR.",
}

// detailsSection is the "## Call details" section of blocks, by thread.
func detailsSection(blocks map[string][]string) string {
	out := "## Call details\n"
	for _, id := range slices.Sorted(maps.Keys(blocks)) {
		out += "```call " + id + "\n" + strings.Join(blocks[id], "\n") + "\n```\n"
	}
	return out
}

// authorsDetail is the author's call's block as the fixer's report reads
// it.
func authorsDetail(t *testing.T) fixwork.CallDetail {
	t.Helper()
	d := fixwork.ReadCallDetails(strings.Split(detailsSection(map[string][]string{authorsThread: authorsDetailLines}), "\n"))
	got, ok := d[authorsThread]
	if !ok {
		t.Fatal("the block did not read")
	}
	return got
}

// A call whose fixer wrote its details draws in parts: its card's
// question carries them, each option is labelled by its title and replies
// its title and its words whole, and a call without a block (the declined
// finding) is drawn from its words as before.
func TestACallWhoseFixerWroteItsDetailsCarriesThemToItsCard(t *testing.T) {
	l, st := magnumLayout(t)
	report := reportOf(l, 9)
	writeCallReport(t, report, bothMagnums, authorsEntry, declinedEntry)
	writeReport(t, report, reportText("r-calls", authorsEntry, declinedEntry)+detailsSection(map[string][]string{authorsThread: authorsDetailLines}))
	fixAttention(t, st, 9, "fix", callsMsg(report, 9, nil, authorsEntry, declinedEntry))
	pr := magnumPR(t, st, 9, strings.Repeat("ab", 20), nil)

	c := callsData(t, l).Cards[-pr.ID].Question
	if c == nil || len(c.Questions) != 2 {
		t.Fatalf("the card: %+v, want both calls", c)
	}
	q := c.Questions[0]
	if d := q.Detail; d == nil || d.Question != "Should a renamed record be decided as a whole, or field by field?" || d.Pick != 1 ||
		len(d.Options) != 2 || d.Options[1].Size != "L" || !slices.Equal(d.People, []tui.CallLine{{Label: "Alice", Text: "a merchant"}, {Label: "Bob", Text: "on staff"}}) {
		t.Fatalf("the call's parts: %+v", q.Detail)
	}
	want := []tui.CardOption{
		{Label: "Decide a renamed record as a whole", Send: "Decide a renamed record as a whole: (a) decide a renamed record as a whole"},
		{Label: "Keep field choices, show every conflict",
			Send: "Keep field choices, show every conflict: (b) keep field choices, show every conflicting setting"},
	}
	if !slices.Equal(q.Options[:2], want) || !slices.Equal(q.Options[2:], ownOptions) {
		t.Errorf("the options %+v, want each title replying its words whole, then yours", q.Options)
	}
	if q := c.Questions[1]; q.Detail != nil || !slices.Equal(q.Options, ownOptions) {
		t.Errorf("the declined finding: %+v, want no parts", q)
	}
}

// Details that are not the call's own one for one (another count of
// options) draw nothing of theirs: the card offers the fixer's lettered
// options, as a report without them does.
func TestDetailsThatDoNotFitTheirCallAreNotOnItsCard(t *testing.T) {
	l, st := magnumLayout(t)
	report := reportOf(l, 9)
	three := slices.Concat(authorsDetailLines[:19], []string{"option 3: Drop the rename", "Alice: Keeps two offers.", "Bob: Sees two records.",
		"effect: Nothing merges.", "size: S", "specs: 0"}, authorsDetailLines[19:])
	writeCallReport(t, report, bothMagnums, authorsEntry)
	writeReport(t, report, reportText("r-calls", authorsEntry)+detailsSection(map[string][]string{authorsThread: three}))
	fixAttention(t, st, 9, "fix", callsMsg(report, 9, nil, authorsEntry))
	pr := magnumPR(t, st, 9, strings.Repeat("ab", 20), nil)

	c := callsData(t, l).Cards[-pr.ID].Question
	if c == nil || len(c.Questions) != 1 {
		t.Fatalf("the card: %+v", c)
	}
	if q := c.Questions[0]; q.Detail != nil || !slices.Equal(q.Options, sketchOptions) {
		t.Errorf("a block of three options for a call of two: %+v, want the call's own options and no parts", q)
	}
}

// A call the factory's loop carried from an earlier cycle keeps the
// details that cycle's fixer wrote: the loop's record holds them.
func TestACarriedCallKeepsItsDetailsOnItsCard(t *testing.T) {
	l, st := magnumLayout(t)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	earlier := filepath.Join(t.TempDir(), "cycle-1", "fx-fixer.md") // its threads file places the call as magnum's
	writeCallReport(t, earlier, bothMagnums, "4322458999 P3 app/b.rb:1: not fixed. no entry of the call")
	carried := []fixwork.FixCarry{{Report: earlier, NeedsYou: []string{authorsEntry},
		Details: map[string]fixwork.CallDetail{authorsThread: authorsDetail(t)}}}
	pr, _ := factoryCallsPR(t, l, st, reg, 12, carried, declinedEntry)
	c := callsData(t, l).Cards[-pr.ID].Question
	if c == nil || len(c.Questions) != 2 {
		t.Fatalf("the card: %+v, want the carried call and the last cycle's", c)
	}
	if q := c.Questions[0]; q.Detail == nil || q.Options[0].Label != "Decide a renamed record as a whole" {
		t.Errorf("the carried call: %+v, want its parts", q)
	}
}

// The card's revision follows the titles a call's details give its
// options: a reply picked by a title the fixer renamed is dropped.
func TestACallCardsRevisionFollowsItsOptionsTitles(t *testing.T) {
	d := authorsDetail(t)
	calls := []FixerCall{{Thread: 4322458360, Options: []string{"(a) keep", "(b) drop"}, Detail: &d}}
	base := callRevision(prHead, calls)
	renamed := d
	renamed.Options = slices.Clone(d.Options)
	renamed.Options[0].Title = "Decide each renamed record whole"
	if callRevision(prHead, []FixerCall{{Thread: 4322458360, Options: calls[0].Options, Detail: &renamed}}) == base {
		t.Error("a renamed title keeps the revision")
	}
	if callRevision(prHead, []FixerCall{{Thread: 4322458360, Options: calls[0].Options}}) == base {
		t.Error("the call without its details keeps the revision")
	}
}

// A block written in another order than its entry's options ties to none
// of them (fixwork.DetailFor): the card draws the call from its words and
// offers the fixer's lettered options, so no reply pairs one option's
// title with another option's words (the review of 05fdddab, P3-2).
func TestABlockInAnotherOrderDrawsItsCallFromItsWords(t *testing.T) {
	l, st := magnumLayout(t)
	report := reportOf(l, 9)
	swapped := slices.Concat(authorsDetailLines[:4], []string{"option 1: Keep field choices, show every conflict"}, authorsDetailLines[12:18],
		[]string{"option 2: Decide a renamed record as a whole"}, authorsDetailLines[5:11],
		[]string{"pick: 2 | The PR's ADR keeps a renamed record whole."}, authorsDetailLines[19:])
	if d, ok := fixwork.ReadCallDetails(strings.Split(detailsSection(map[string][]string{authorsThread: swapped}), "\n"))[authorsThread]; !ok ||
		d.Options[0].Title != "Keep field choices, show every conflict" {
		t.Fatalf("the swapped block reads as %+v, %v; want it whole", d, ok)
	}
	writeCallReport(t, report, bothMagnums, authorsEntry)
	writeReport(t, report, reportText("r-calls", authorsEntry)+detailsSection(map[string][]string{authorsThread: swapped}))
	fixAttention(t, st, 9, "fix", callsMsg(report, 9, nil, authorsEntry))
	pr := magnumPR(t, st, 9, strings.Repeat("ab", 20), nil)

	c := callsData(t, l).Cards[-pr.ID].Question
	if c == nil || len(c.Questions) != 1 {
		t.Fatalf("the card: %+v", c)
	}
	if q := c.Questions[0]; q.Detail != nil || !slices.Equal(q.Options, sketchOptions) {
		t.Errorf("a block in another order: %+v, want the call's own options and no parts", q)
	}
}

// The live call of 2026-12-09, in words of the test's own: its second
// option joined by "Or" at its sentence's start, and a block whose role
// runs a character past the skill's ask. Before, its words gave no option
// and its block did not read, so the card drew the fixer's words as a
// paragraph and your own two answers alone. Now the call draws in parts:
// its options tied to the block's titles, the fixer's pick marked.
func TestAJoinedCallWithALooseBlockDrawsInParts(t *testing.T) {
	l, st := magnumLayout(t)
	report := reportOf(l, 9)
	entry := authorsThread + " P2 app/models/merger.rb:287: not fixed. The author's call: (1) decide a renamed record as a whole. " +
		"Then the merge keeps one side. Or (2) keep field choices and show every conflicting setting. Each field shows its two values. " +
		"Option 1 drops the field choices, so I took no default."
	lines := slices.Clone(authorsDetailLines)
	lines[2] = "person: Alice | a merchant who renames her offers every week" // past the skill's ask of 40 runes
	writeCallReport(t, report, bothMagnums, entry)
	writeReport(t, report, reportText("r-calls", entry)+detailsSection(map[string][]string{authorsThread: lines}))
	fixAttention(t, st, 9, "fix", callsMsg(report, 9, nil, entry))
	pr := magnumPR(t, st, 9, strings.Repeat("ab", 20), nil)

	c := callsData(t, l).Cards[-pr.ID].Question
	if c == nil || len(c.Questions) != 1 {
		t.Fatalf("the card: %+v", c)
	}
	q := c.Questions[0]
	if q.Detail == nil || q.Detail.Pick != 1 || q.Detail.People[0].Text != "a merchant who renames her offers every week" {
		t.Fatalf("the call's parts: %+v, want the block with its pick", q.Detail)
	}
	want := []tui.CardOption{
		{Label: "Decide a renamed record as a whole",
			Send: "Decide a renamed record as a whole: (1) decide a renamed record as a whole. Then the merge keeps one side"},
		{Label: "Keep field choices, show every conflict",
			Send: "Keep field choices, show every conflict: (2) keep field choices and show every conflicting setting. " +
				"Each field shows its two values"},
	}
	if !slices.Equal(q.Options[:2], want) || !slices.Equal(q.Options[2:], ownOptions) {
		t.Errorf("the options %+v, want each title replying its option's words whole, then yours", q.Options)
	}
}

// A call whose words name no options the parse can read ("option one …
// Option two …") draws in parts from its block alone when the block holds
// its bounds: each option labelled by its title and replying its title and
// its effect, both of that option, and the card's revision follows the
// effects its replies name. A declined finding's block draws nothing.
func TestACallWithoutOptionsDrawsFromItsBlockAlone(t *testing.T) {
	l, st := magnumLayout(t)
	report := reportOf(l, 9)
	entry := authorsThread + " P2 app/models/merger.rb:287: not fixed. The author's call: option one decides a renamed record as a whole. " +
		"Option two keeps the field choices."
	writeCallReport(t, report, bothMagnums, entry, declinedEntry)
	writeReport(t, report, reportText("r-calls", entry, declinedEntry)+
		detailsSection(map[string][]string{authorsThread: authorsDetailLines, declinedThread: authorsDetailLines}))
	fixAttention(t, st, 9, "fix", callsMsg(report, 9, nil, entry, declinedEntry))
	pr := magnumPR(t, st, 9, strings.Repeat("ab", 20), nil)

	c := callsData(t, l).Cards[-pr.ID].Question
	if c == nil || len(c.Questions) != 2 {
		t.Fatalf("the card: %+v, want both calls", c)
	}
	q := c.Questions[0]
	if q.Detail == nil || q.Detail.Pick != 1 || len(q.Detail.Options) != 2 {
		t.Fatalf("the call's parts: %+v, want its block", q.Detail)
	}
	want := []tui.CardOption{
		{Label: "Decide a renamed record as a whole", Send: "Decide a renamed record as a whole: One rule for every rename."},
		{Label: "Keep field choices, show every conflict", Send: "Keep field choices, show every conflict: The merge screen grows a column per field."},
	}
	if !slices.Equal(q.Options[:2], want) || !slices.Equal(q.Options[2:], ownOptions) {
		t.Errorf("the options %+v, want each title replying its title and its effect, then yours", q.Options)
	}
	if q := c.Questions[1]; q.Detail != nil || !slices.Equal(q.Options, ownOptions) {
		t.Errorf("the declined finding with a block: %+v, want no parts and your own answers alone", q)
	}

	d := authorsDetail(t)
	base := callRevision(prHead, []FixerCall{{Thread: 4322458360, Detail: &d}})
	changed := d.Clone()
	changed.Options[1].Effect = "The merge screen grows a row per field."
	if callRevision(prHead, []FixerCall{{Thread: 4322458360, Detail: &changed}}) == base {
		t.Error("an effect its reply names written anew keeps the revision")
	}
}
