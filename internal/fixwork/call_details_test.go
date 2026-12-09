package fixwork

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zhuravel/magnum"
)

// detailEntry is an author's call of the tests' own whose details
// detailBlock writes: two options, in one sentence.
const detailEntry = "4322458360 P2 app/models/merger.rb:287: not fixed. The author's call: (a) decide a renamed record as a whole, " +
	"or (b) keep field choices, show every conflicting setting? No default taken: option (a) reverses the PR's ADR."

// detailLines are the lines of a whole block of detailEntry's call, in the
// shape the skill asks for (its id's fence aside).
func detailLines() []string {
	return []string{
		"question: Should a renamed record be decided as a whole, or field by field?",
		"contrast: today | A renamed record keeps each field's own choice.",
		"contrast: this PR | The merge takes the whole record from one side.",
		"person: Alice | a merchant",
		"person: Bob | on staff",
		"option 1: Decide a renamed record as a whole",
		"Alice: Renames her Spring offer; the merge keeps her whole record.",
		"Bob: Sees one record per rename in the admin.",
		"effect: One rule for every rename; field choices go.",
		"size: M",
		"specs: 1",
		"file: app/models/merger.rb:287 :301",
		"file: spec/models/merger_spec.rb:40",
		"option 2: Keep field choices, show every conflict",
		"Alice: Sees both names of her offer and picks each field.",
		"Bob: Works the same way as Alice.",
		"effect: The merge screen grows a column per field.",
		"size: S",
		"specs: 0",
		"file: app/views/merges/show.html.erb:12",
		"pick: 1 | The PR's ADR keeps a renamed record whole.",
		"why you: Option 2 reverses the PR's ADR.",
		"why you: Option 1 changes what a merchant sees.",
	}
}

// detailWant is detailLines read.
func detailWant() CallDetail {
	return CallDetail{
		Question: "Should a renamed record be decided as a whole, or field by field?",
		Contrast: []CallContrast{{"today", "A renamed record keeps each field's own choice."}, {"this PR", "The merge takes the whole record from one side."}},
		People:   []CallPerson{{"Alice", "a merchant"}, {"Bob", "on staff"}},
		Options: []CallOption{
			{Title: "Decide a renamed record as a whole", Means: []string{"Renames her Spring offer; the merge keeps her whole record.",
				"Sees one record per rename in the admin."}, Effect: "One rule for every rename; field choices go.", Size: "M", Specs: 1,
				Files: []string{"app/models/merger.rb:287 :301", "spec/models/merger_spec.rb:40"}},
			{Title: "Keep field choices, show every conflict", Means: []string{"Sees both names of her offer and picks each field.",
				"Works the same way as Alice."}, Effect: "The merge screen grows a column per field.", Size: "S",
				Files: []string{"app/views/merges/show.html.erb:12"}},
		},
		Pick: 1, PickWhy: "The PR's ADR keeps a renamed record whole.",
		WhyYou: []string{"Option 2 reverses the PR's ADR.", "Option 1 changes what a merchant sees."},
	}
}

// detailBlock is lines as a block of the call id.
func detailBlock(id string, lines []string) string {
	return "```call " + id + "\n" + strings.Join(lines, "\n") + "\n```"
}

// detailReport is a whole report whose Needs you is detailEntry, with
// details at the place the test puts them: after, before or between the
// later sections.
func detailReport(details string, where string) string {
	sections := []string{"## Optional calls\nnone", "## Defaults taken\nnone", "## Other reviewers\n- 4100 rev-ann review: no reply: asks for nothing"}
	switch where {
	case "first":
		sections = append([]string{details}, sections...)
	case "between":
		sections = slices.Insert(sections, 2, details)
	default:
		sections = append(sections, details)
	}
	return fixReportText("nothing", "0 threads", "- "+detailEntry) + strings.Join(sections, "\n") + "\n"
}

// The fixer's "## Call details" are read by comment id wherever they come
// after "## Needs you": the skill's place, last, or before or between the
// later sections, which still read as they did.
func TestAReportReadsItsCallDetailsInAnyPlaceAfterNeedsYou(t *testing.T) {
	details := "## Call details\n" + detailBlock("4322458360", detailLines())
	for _, where := range []string{"last", "first", "between"} {
		rep, err := ParseFixReport(detailReport(details, where), fixRun)
		if err != nil {
			t.Fatalf("%s: %v", where, err)
		}
		if got := rep.Details["4322458360"]; !reflect.DeepEqual(got, detailWant()) {
			t.Errorf("%s: the details = %+v\nwant %+v", where, got, detailWant())
		}
		if !slices.Equal(rep.NeedsYou, []string{detailEntry}) || !slices.Equal(rep.Others, []string{"4100 rev-ann review: no reply: asks for nothing"}) {
			t.Errorf("%s: the sections around it = %q and %q, want them as written", where, rep.NeedsYou, rep.Others)
		}
	}
	// An empty Needs you of a finished report is still "none" with the
	// section among the later ones.
	text := fixReportText("nothing", "0 threads", "") + "## Call details\n## Optional calls\nnone\n## Defaults taken\nnone\n## Other reviewers\nnone\n"
	if rep, err := ParseFixReport(text, fixRun); err != nil || len(rep.NeedsYou) != 0 || rep.Details != nil {
		t.Errorf("an empty Needs you with the section = %+v, %v; want none and no details", rep, err)
	}
	// A report without the section has no details, and one whose block
	// holds a heading reads past it.
	if rep, err := ParseFixReport(detailReport("", "last"), fixRun); err != nil || rep.Details != nil {
		t.Errorf("a report without the section = %+v, %v; want no details", rep.Details, err)
	}
	inside := slices.Insert(detailLines(), 1, "## note: no heading inside a block")
	rep, err := ParseFixReport(detailReport("## Call details\n"+detailBlock("4322458360", inside), "first"), fixRun)
	if err != nil || rep.Details["4322458360"].Question == "" || len(rep.Others) != 1 {
		t.Errorf("a heading inside a block = %+v, %v; want the block and the later sections read", rep, err)
	}
}

// A block is the fixer's words: each value cleaned as an entry is (control
// characters as spaces, token-shaped text masked), a label it does not
// know skipped, a person's label in any case.
func TestACallsDetailsAreCleanedAndALaterLabelIsSkipped(t *testing.T) {
	lines := detailLines()
	lines[0] = "question: Should\x1b[31m a renamed\x07 record be decided whole, ghp_abcdefghijklmnopqrstuvwxyz0123456789?"
	lines = slices.Insert(lines, 1, "mood: calm")
	lines[7] = "ALICE: Renames her Spring offer; the merge keeps her whole record."
	got := ReadCallDetails(strings.Split(detailBlock("7", lines), "\n"))["7"]
	if strings.ContainsAny(got.Question, "\x1b\x07") || strings.Contains(got.Question, "ghp_") || !strings.Contains(got.Question, "<redacted>") {
		t.Errorf("the question %q, want it cleaned and the token masked", got.Question)
	}
	if got.Options[0].Means[0] == "" || len(got.WhyYou) != 2 {
		t.Errorf("the details %+v, want the unknown label skipped and ALICE read as Alice", got)
	}
}

// Every bound and every rule of the block's lines: a block that breaks one
// is no detail (the card draws the call from its entry), never a part cut.
func TestACallsDetailsThatBreakABoundAreNone(t *testing.T) {
	long := func(n int) string { return strings.Repeat("x", n) }
	set := func(i int, line string) func([]string) []string {
		return func(l []string) []string { l[i] = line; return l }
	}
	drop := func(i int) func([]string) []string {
		return func(l []string) []string { return slices.Delete(l, i, i+1) }
	}
	add := func(i int, line ...string) func([]string) []string {
		return func(l []string) []string { return slices.Insert(l, i, line...) }
	}
	files := func(n int) []string {
		var out []string
		for i := range n {
			out = append(out, "file: app/f"+strconv.Itoa(i)+".rb")
		}
		return out
	}
	for name, edit := range map[string]func([]string) []string{
		"no question":                 drop(0),
		"a long question":             set(0, "question: "+long(readBound(detailQuestionMax)+1)),
		"the question twice":          add(1, "question: Again?"),
		"four contrasts":              add(3, "contrast: a | b", "contrast: c | d"),
		"a contrast without a text":   set(1, "contrast: today"),
		"a long contrast label":       set(1, "contrast: "+long(readBound(detailLabelMax)+1)+" | text"),
		"no person":                   func(l []string) []string { return slices.Delete(l, 3, 5) },
		"four people":                 add(5, "person: Carol | a guest", "person: Dan | a guest"),
		"a name that is no name":      set(3, "person: alice smith | a merchant"),
		"a name that is a label":      set(4, "person: Effect | on staff"),
		"one name twice":              set(4, "person: Alice | on staff"),
		"no role":                     set(4, "person: Bob"),
		"a long role":                 set(4, "person: Bob | "+long(readBound(detailRoleMax)+1)),
		"a person after an option":    add(6, "person: Carol | a guest"),
		"one option":                  func(l []string) []string { return slices.Concat(l[:13], l[20:]) },
		"an option out of order":      set(13, "option 3: Keep field choices"),
		"an option's line before one": add(5, "effect: early"),
		"a long title":                set(5, "option 1: "+long(readBound(detailTitleMax)+1)),
		"no line for a person":        drop(7),
		"a person's line twice":       add(8, "Bob: again"),
		"a long person's line":        set(6, "Alice: "+long(readBound(detailLineMax)+1)),
		"no effect":                   drop(8),
		"no size":                     drop(9),
		"a size of XL":                set(9, "size: XL"),
		"no spec count":               drop(10),
		"a spec count of words":       set(10, "specs: one"),
		"a hundred specs":             set(10, "specs: 100"),
		"thirteen files":              add(12, files(11)...),
		"a long file":                 set(11, "file: "+long(readBound(detailFileMax)+1)),
		"a pick past the options":     set(20, "pick: 3 | why"),
		"a pick without why":          set(20, "pick: 1"),
		"a pick of words":             set(20, "pick: the first | why"),
		"a long pick reason":          set(20, "pick: 1 | "+long(readBound(detailLineMax)+1)),
		"no reason it is yours":       func(l []string) []string { return l[:21] },
		"five reasons":                add(21, "why you: a", "why you: b", "why you: c"),
		"a long reason":               set(21, "why you: "+long(readBound(detailLineMax)+1)),
		"a line with no label":        add(1, "a wrapped line of the question"),
		"too many lines":              add(1, slices.Repeat([]string{"mood: calm"}, detailLinesMax-len(detailLines())+1)...),
	} {
		lines := edit(detailLines())
		if got := ReadCallDetails(strings.Split(detailBlock("7", lines), "\n")); got != nil {
			t.Errorf("%s: details %+v, want none", name, got["7"])
		}
	}
	// Bounds the edits above reach from below still read.
	ok := detailLines()
	ok[0] = "question: " + long(readBound(detailQuestionMax))
	ok[5] = "option 1: " + long(readBound(detailTitleMax))
	ok[20] = "pick: none"
	ok = slices.Insert(ok, 21, "why you: "+long(readBound(detailLineMax)))
	if got := ReadCallDetails(strings.Split(detailBlock("7", ok), "\n")); got == nil || got["7"].Pick != 0 {
		t.Errorf("details at their bounds = %+v, want them read with no pick", got)
	}
}

// The skill's asks are targets a model counts loosely: the blocks fixers
// wrote before 2026-12-09 each broke one by a character (a role of 41
// runes against 40, a title of 61 against 60), and no card drew in parts.
// The parse holds each text to a fourth more than its ask, so those blocks
// read, whole.
func TestABlockACharacterPastTheSkillsAskStillReads(t *testing.T) {
	lines := detailLines()
	role := "a visitor who follows an old link from mail"                      // 43 runes, past the ask of 40
	title := "Add both short forms of the partner pages to the main path rule" // 63 runes, past the ask of 60
	lines[4] = "person: Bob | " + role
	lines[5] = "option 1: " + title
	got, ok := ReadCallDetails(strings.Split(detailBlock("7", lines), "\n"))["7"]
	if !ok || got.People[1].Role != role || got.Options[0].Title != title {
		t.Errorf("a role of %d runes and a title of %d: details %+v (%v), want them read whole", len(role), len(title), got, ok)
	}
	for n, want := range map[int]bool{50: true, 51: false} { // the role's ask is 40: a fourth more is 50
		lines[4] = "person: Bob | " + strings.Repeat("r", n)
		if _, ok := ReadCallDetails(strings.Split(detailBlock("7", lines), "\n"))["7"]; ok != want {
			t.Errorf("a role of %d runes reads: %v, want %v", n, ok, want)
		}
	}
}

// The blocks of a section: read by their ids, lines outside a block not
// read, a block never closed no detail, an id with two blocks none, and
// the blocks after detailsBlocksMax not read.
func TestTheBlocksOfASectionAreReadByTheirIDs(t *testing.T) {
	block := detailBlock("1", detailLines())
	text := strings.Join([]string{"some words of the fixer's", block, detailBlock("2", detailLines()), detailBlock("2", detailLines()),
		"```call 3", "question: open?"}, "\n")
	got := ReadCallDetails(strings.Split(text, "\n"))
	if _, ok := got["1"]; !ok || len(got) != 1 {
		t.Errorf("the details %v, want block 1 alone (2 twice, 3 never closed)", slices.Sorted(func(yield func(string) bool) {
			for k := range got {
				yield(k)
			}
		}))
	}
	var many []string
	for i := range detailsBlocksMax + 1 {
		many = append(many, detailBlock(strconv.Itoa(i+1), detailLines()))
	}
	if got := ReadCallDetails(strings.Split(strings.Join(many, "\n"), "\n")); len(got) != detailsBlocksMax {
		t.Errorf("%d blocks read, want the first %d", len(got), detailsBlocksMax)
	}
}

// DetailFor gives a call's details only when their options are the
// entry's, one for one; DetailsOf keeps the details of a group's own
// entries.
func TestACallsDetailsAreItsOnlyWhenTheirOptionsAreTheEntrys(t *testing.T) {
	details := map[string]CallDetail{"4322458360": detailWant(), "9": detailWant()}
	options := EntryOptions(detailEntry)
	if _, ok := DetailFor(details, "4322458360", options); !ok {
		t.Errorf("the entry's two options: want its details")
	}
	for name, opts := range map[string][]string{"three options": append(slices.Clone(options), "(c) drop the rename"), "no options": nil} {
		if _, ok := DetailFor(details, "4322458360", opts); ok {
			t.Errorf("%s: want no details", name)
		}
	}
	broken := detailWant()
	broken.Options[0].Size = "XL"
	if _, ok := DetailFor(map[string]CallDetail{"1": broken}, "1", options); ok {
		t.Errorf("a record that breaks a bound: want no details")
	}
	if got := DetailsOf(details, []string{detailEntry, "5 P2 a.rb:1: not fixed. x"}); len(got) != 1 || got["4322458360"].Question == "" {
		t.Errorf("DetailsOf = %v, want the entry's alone", got)
	}
	if got := DetailsOf(details, []string{"5 P2 a.rb:1: not fixed. x"}); got != nil {
		t.Errorf("DetailsOf of no detailed entry = %v, want nil", got)
	}
}

// A block that holds its bounds stands on its own for an author's call
// whose entry names no options the parse can read: CallDetailFor gives the
// block, and each option replies its own title and its own effect, both
// from that option of that block, so no reply pairs one option's title
// with another option's words. An entry with options still needs its
// block tied to them (DetailFor), and an entry that is no author's call,
// a block that breaks a bound and a missing block give none.
func TestAValidBlockStandsOnItsOwnForACallWithoutOptions(t *testing.T) {
	details := map[string]CallDetail{"4322458360": detailWant()}
	d, ok := CallDetailFor(details, "4322458360", aloneWords, nil, true)
	if !ok || !reflect.DeepEqual(d, detailWant()) {
		t.Fatalf("an author's call without options: %+v, %v; want its block", d, ok)
	}
	want := []string{"Decide a renamed record as a whole: One rule for every rename; field choices go.",
		"Keep field choices, show every conflict: The merge screen grows a column per field."}
	for i, o := range d.Options {
		if got := o.Reply(); got != want[i] {
			t.Errorf("option %d replies %q, want %q", i+1, got, want[i])
		}
	}
	if _, ok := CallDetailFor(details, "4322458360", detailEntry, EntryOptions(detailEntry), true); !ok {
		t.Error("an entry with options its block ties to: want its block")
	}
	if _, ok := CallDetailFor(details, "4322458360", detailEntry, []string{"(a) drop it", "(b) move it"}, true); ok {
		t.Error("an entry with options its block does not tie to: want none")
	}
	one := detailWant()
	one.Options = one.Options[:1]
	for name, tc := range map[string]struct {
		details map[string]CallDetail
		authors bool
	}{
		"no author's call":      {details, false},
		"a block of one option": {map[string]CallDetail{"4322458360": one}, true},
		"no block":              {map[string]CallDetail{"9": detailWant()}, true},
	} {
		if d, ok := CallDetailFor(tc.details, "4322458360", aloneWords, nil, tc.authors); ok {
			t.Errorf("%s: %+v, want none", name, d)
		}
	}
}

// aloneWords are the words of an author's call that name its two options
// in words the parse does not read as options, in the words of
// detailWant's titles.
const aloneWords = "not fixed. The author's call: option one decides a renamed record as a whole. Option two keeps field " +
	"choices and shows every conflict."

// A block alone stands for the words of its own call only (the review of
// 977e8965, P3-3): a block the fixer wrote under another call's id, whose
// titles share no word with these words, and a block with another count
// of options than the words name (by their distinct markers, or the
// highest option they name by its number) are none, so the card draws the
// words. A block whose count the words do not contradict and whose titles
// share a word with them stands.
func TestABlockAloneStandsOnlyForItsOwnWords(t *testing.T) {
	details := map[string]CallDetail{"7": detailWant()}
	for name, tc := range map[string]struct {
		words string
		want  bool
	}{
		"its own words": {aloneWords, true},
		"another call's words, the blocks swapped": {"not fixed. The author's call: option one adds a cache in front of the " +
			"queue. Option two moves the job to the night run.", false},
		"three markers, a gap the parse refuses": {"not fixed. The author's call: (1) decide a renamed record as a whole, or " +
			"(2) keep field choices, or (4) ask the owner?", false},
		"two markers, a gap the parse refuses": {"not fixed. The author's call: (1) decide a renamed record as a whole, or " +
			"(3) keep field choices?", true},
		"a third option named by its number": {aloneWords + " Option three asks the owner about the record.", false},
	} {
		if _, ok := CallDetailFor(details, "7", tc.words, nil, true); ok != tc.want {
			t.Errorf("%s: the block stands: %v, want %v", name, ok, tc.want)
		}
	}
}

// A carried call keeps its details while it is carried: CarryOn takes the
// cycle's details of the calls it carries (no other's), and a later cycle
// that asks a call again drops it with its details (CarriedLeft).
func TestACarriedCallKeepsItsDetailsUntilItIsAskedAgain(t *testing.T) {
	other := "5 P2 a.rb:1: not fixed. it needs a migration"
	details := map[string]CallDetail{"4322458360": detailWant(), "77": detailWant()}
	carried := CarryOn(nil, "/r/cycle-1/fx-fixer.md", []string{detailEntry, other}, nil, details)
	if len(carried) != 1 || len(carried[0].Details) != 1 || carried[0].Details["4322458360"].Question == "" {
		t.Fatalf("carried = %+v, want the call's details alone", carried)
	}
	b, err := json.Marshal(carried)
	if err != nil {
		t.Fatal(err)
	}
	var back []FixCarry
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, carried) {
		t.Fatalf("the record read back = %+v (%v), want %+v", back, err, carried)
	}
	mine := func(string) func(NeedsYouEntry) (bool, bool) {
		return func(NeedsYouEntry) (bool, bool) { return true, true }
	}
	left := CarriedLeft(back, []string{"5 P2 a.rb:1: not fixed. again"}, LaterWork{}, nil, mine)
	if len(left) != 1 || left[0].Details["4322458360"].Question == "" {
		t.Errorf("a later cycle asking another call: carried = %+v, want the call with its details", left)
	}
	if left := CarriedLeft(back, []string{detailEntry}, LaterWork{}, nil, mine); len(left) != 1 ||
		!slices.Equal(left[0].NeedsYou, []string{other}) || left[0].Details != nil {
		t.Errorf("a later cycle asking the call again: carried = %+v, want the other entry alone, no details", left)
	}
	if got := CarryOn(nil, "/r/x.md", []string{other}, nil, details); got[0].Details != nil {
		t.Errorf("a cycle with no detailed call carries details %v, want none", got[0].Details)
	}
}

// The fix skill asks for the block the card reads: its example, its id put
// in, reads as a call's details of two options with the fixer's pick, and
// the skill names where the block goes, who its people are, and that a
// default or an optional call gets none.
func TestTheFixSkillsCallDetailsReadAsTheCardReadsThem(t *testing.T) {
	skill := string(magnum.FixSkill)
	_, example, ok := strings.Cut(skill, "````\n## Call details\n")
	example, _, closed := strings.Cut(example, "\n````")
	if !ok || !closed {
		t.Fatal("the fix skill has no example of its call details")
	}
	d, read := ReadCallDetails(strings.Split(strings.ReplaceAll(example, "<comment id>", "4322458360"), "\n"))["4322458360"]
	if !read || len(d.Options) != 2 || d.Pick != 1 || len(d.People) != 2 || d.People[0].Name != "Alice" || d.People[1].Name != "Bob" {
		t.Fatalf("the skill's example reads as %+v (%v), want two options, Alice and Bob, the pick 1", d, read)
	}
	for _, want := range []string{
		"ask which of its options to take, naming each. Then write its details in the report's last section, `## Call details` " +
			"(section 7), never under its entry.",
		"Write the options as `(1) … (2) …`, with no joining word such as `Or` before a marker.",
		"never under `## Needs you`. Such a call gets no block under `## Call details`.",
		"add a seventh section after `## Other reviewers`: `## Call details`, with one block per such call.",
		"The call's entry under `## Needs you` stays one line, as above, and names its options in the same order as the block.",
		"Never a real person: no login, and no name from the PR, its code or its threads.",
		"A block that breaks one of these bounds, or names another count of options than its entry, is not drawn",
		"Each title takes its words from its own option's words in the entry",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("the fix skill lacks %q", want)
		}
	}
}

// The skill's bounds are the parser's (the review of 05fdddab, P3-3): it
// names each of them, and a block at every one of them, with a blank line
// before each option, reads; one line more than the lines they allow is
// none.
func TestTheFixSkillsBoundsAreTheParsers(t *testing.T) {
	skill := string(magnum.FixSkill)
	for _, want := range []string{
		"`question`: the call in one sentence, up to " + strconv.Itoa(detailQuestionMax) + " characters.",
		"`contrast`: up to three lines, each a short label (up to " + strconv.Itoa(detailLabelMax) + " characters)",
		"the person's role in up to " + strconv.Itoa(detailRoleMax) + " characters",
		"each with a title of up to " + strconv.Itoa(detailTitleMax) + " characters",
		"(how many specs it adds or changes, 0 to " + strconv.Itoa(detailSpecsMax) + ")",
		"up to " + strconv.Itoa(detailFilesMax) + " `file` lines",
		"A `file` line is up to " + strconv.Itoa(detailFileMax) + " characters, every other line up to " + strconv.Itoa(detailLineMax) + ".",
		"Then come six sections, in this order, all six always present, and a seventh, `## Call details`, last when an entry needs it",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("the fix skill lacks %q", want)
		}
	}
	if strings.Contains(skill, "Every other line is up to 240 characters.") {
		t.Error("the fix skill still holds a file line to 240 characters")
	}
	words := func(n int) string { return strings.TrimSpace(strings.Repeat("word ", n))[:n-1] + "s" }
	people := []string{"Alice", "Bob", "Carol"}
	lines := []string{"question: " + words(detailQuestionMax)}
	for range detailContrastsMax {
		lines = append(lines, "contrast: "+words(detailLabelMax)+" | "+words(detailLineMax))
	}
	for _, p := range people[:detailPeopleMax] {
		lines = append(lines, "person: "+p+" | "+words(detailRoleMax))
	}
	for i := range callOptionsMax {
		lines = append(lines, "", "option "+strconv.Itoa(i+1)+": "+words(detailTitleMax))
		for _, p := range people {
			lines = append(lines, p+": "+words(detailLineMax))
		}
		lines = append(lines, "effect: "+words(detailLineMax), "size: L", "specs: "+strconv.Itoa(detailSpecsMax))
		for range detailFilesMax {
			lines = append(lines, "file: app/"+words(detailFileMax-4))
		}
	}
	lines = append(lines, "pick: 7 | "+words(detailLineMax))
	for range detailWhyMax {
		lines = append(lines, "why you: "+words(detailLineMax))
	}
	d, ok := ReadCallDetails(strings.Split(detailBlock("1", lines), "\n"))["1"]
	if !ok || len(d.Options) != callOptionsMax || len(d.Options[6].Files) != detailFilesMax || d.Pick != 7 || len(d.WhyYou) != detailWhyMax {
		t.Fatalf("a block at every bound (%d lines) reads as %+v, %v; want it whole", len(lines), d, ok)
	}
	if got := ReadCallDetails(strings.Split(detailBlock("1", slices.Insert(lines, 1, "mood: calm")), "\n")); got != nil {
		t.Errorf("a block one line past the lines its bounds allow reads as %v, want none", got)
	}
}

// "## Call details" ends where its blocks do (the review of 05fdddab,
// P2-3): outside a block, the first line that is neither blank nor a fence
// is the list's being read again, so a block written under its entry keeps
// the entries after it; and a block never closed ends at a heading of the
// report's own, so the later sections read, and the open block is none. A
// "## note" inside a closed block is still the block's
// (TestAReportReadsItsCallDetailsInAnyPlaceAfterNeedsYou).
func TestCallDetailsEndWhereTheirBlocksDo(t *testing.T) {
	second := "4322458400 P2 app/models/merger.rb:301: not fixed. The author's call: (a) keep, or (b) drop?"
	text := fixReportText("nothing", "0 threads", "- "+detailEntry) +
		"## Call details\n" + detailBlock("4322458360", detailLines()) + "\n\n- " + second + "\n" +
		"## Optional calls\nnone\n## Defaults taken\nnone\n## Other reviewers\nnone\n"
	rep, err := ParseFixReport(text, fixRun)
	if err != nil || !slices.Equal(rep.NeedsYou, []string{detailEntry, second}) || rep.Details["4322458360"].Question == "" {
		t.Errorf("a block under its entry: Needs you %q, %d details, %v; want both entries and the block", rep.NeedsYou, len(rep.Details), err)
	}
	others := []string{"4100 rev-ann review: no reply: asks for nothing"}
	for _, where := range []string{"first", "between", "last"} {
		open := "## Call details\n```call 4322458360\n" + strings.Join(detailLines(), "\n")
		rep, err := ParseFixReport(detailReport(open, where), fixRun)
		if err != nil || rep.Details != nil || !slices.Equal(rep.NeedsYou, []string{detailEntry}) || !slices.Equal(rep.Others, others) {
			t.Errorf("a block never closed, %s: Needs you %q, others %q, details %v, %v; want the sections read and no details",
				where, rep.NeedsYou, rep.Others, rep.Details, err)
		}
	}
	reopened := fixReportText("nothing", "0 threads", "- "+detailEntry) +
		"## Call details\n```call 4322458400\n" + strings.Join(detailLines(), "\n") + "\n" +
		"## Optional calls\nnone\n## Defaults taken\nnone\n## Other reviewers\nnone\n" +
		"## Call details\n" + detailBlock("4322458360", detailLines()) + "\n"
	rep, err = ParseFixReport(reopened, fixRun)
	if _, ok := rep.Details["4322458360"]; err != nil || len(rep.Details) != 1 || !ok {
		t.Errorf("a block never closed, then a whole one under the heading again: %d details (%v), %v; want the whole one alone",
			len(rep.Details), slices.Collect(maps.Keys(rep.Details)), err)
	}
}

// A block ties to its entry only when each option's title reads as its own
// option's words, more than as any other's: a block written in another
// order, or with titles that name no option's words, is no detail, so no
// reply pairs one option's title with another option's words (the review
// of 05fdddab, P3-2).
func TestABlockInAnotherOrderThanItsEntryIsNoDetail(t *testing.T) {
	options := EntryOptions(detailEntry)
	swapped := detailWant()
	swapped.Options[0], swapped.Options[1] = swapped.Options[1], swapped.Options[0]
	swapped.Pick = 2
	vague := detailWant()
	vague.Options[0].Title, vague.Options[1].Title = "The first way", "The second way"
	for name, d := range map[string]CallDetail{"in another order": swapped, "titles of no option's words": vague} {
		if !d.Valid() {
			t.Fatalf("%s: the details break a bound", name)
		}
		if _, ok := DetailFor(map[string]CallDetail{"4322458360": d}, "4322458360", options); ok {
			t.Errorf("%s: want no details", name)
		}
	}
	plural := detailWant() // a title's plurals are its option's singulars: the only words they share
	plural.Options[1].Title = "Pick fields and settings"
	if _, ok := DetailFor(map[string]CallDetail{"4322458360": plural}, "4322458360", options); !ok {
		t.Errorf("titles of their own options' words, a plural aside: want the details")
	}
}
