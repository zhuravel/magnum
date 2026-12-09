package fixwork

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The options are the fixer's words read as data: markers in order with
// no gap, each at the start or after a space, two to seven of them; an
// option of one sentence runs to the next marker without the words that
// join it ("; or" too), the last to its first ". " or "?", each whole:
// an option is posted as your reply, so one is never cut, and one past
// callOptionMax runes offers none. An option the fixer itself ends with
// "…" is an option: only a look call's record cuts an entry (the review
// of 05fdddab, P3-1).
// Anything else offers none, never a wrong one. (A1's rows, moved from the
// factory's screen with the rule.)
func TestACallsOptionsAreReadOnlyFromTwoOrMoreMarkersInOrder(t *testing.T) {
	long := strings.Repeat("x", 300)
	letters := func(n int) string {
		var parts []string
		for i := range n {
			parts = append(parts, "("+string(rune('a'+i))+") option "+strconv.Itoa(i+1))
		}
		return strings.Join(parts, ", ") + "?"
	}
	for _, tc := range []struct {
		name, words string
		want        []string
	}{
		{"one marker", "(a) keep it as it is?", nil},
		{"a gap", "(a) keep it, or (c) drop it?", nil},
		{"out of order", "(b) drop it, or (a) keep it?", nil},
		{"not after a space", "f(a) keep it, or f(b) drop it?", nil},
		{"right after the last marker", "(a)(b) keep it?", nil},
		{"no first marker", "(b) keep it, or (c) drop it?", nil},
		{"lettered", "(a) keep it, or (b) drop it. The fixer leans to (a).", []string{"(a) keep it", "(b) drop it"}},
		{"numbered", "(1) keep the old rate; (2) round half up, and (3) round down. The ticket says nothing",
			[]string{"(1) keep the old rate", "(2) round half up", "(3) round down"}},
		{"seven markers", letters(7), []string{"(a) option 1", "(b) option 2", "(c) option 3", "(d) option 4", "(e) option 5", "(f) option 6",
			"(g) option 7"}},
		{"eight markers", letters(8), nil},
		{"a trailing question", "(a) decide it as a whole, or (b) keep the fields? Either way the import changes", []string{
			"(a) decide it as a whole", "(b) keep the fields"}},
		{"a stop that ends the words", "(a) keep it; (b) drop it.", []string{"(a) keep it", "(b) drop it"}},
		{"a 300-rune option", "(a) " + long + ", or (b) drop it?", []string{"(a) " + long, "(b) drop it"}},
		{"an option past the bound", "(a) " + strings.Repeat("x", 1100) + ", or (b) drop it?", nil},
		{"the fixer's own ellipsis last", "(a) keep it, or (b) drop the old ra…", []string{"(a) keep it", "(b) drop the old ra…"}},
		{"the fixer's own ellipsis first", "which one? (a) keep it as is… (b) move it.", []string{"(a) keep it as is…", "(b) move it"}},
		{"joined by a semicolon and or", "(1) keep x for merchants, then build the page; or (2) keep y. The notes say nothing",
			[]string{"(1) keep x for merchants, then build the page", "(2) keep y"}},
		{"joined by a semicolon and and", "(a) keep x; and (b) keep y?", []string{"(a) keep x", "(b) keep y"}},
		{"joined by or alone", "(a) keep x or (b) keep y?", []string{"(a) keep x", "(b) keep y"}},
	} {
		if got := ChoiceOptions(tc.words); !slices.Equal(got, tc.want) {
			t.Errorf("%s: options %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Options in one sentence come from that sentence alone, from its first
// (a) or (1) to the first "?" or ". " after it, whichever comes first: a
// marker in it that is not the next one (a gap, one out of order) gives
// none, never an option that folds another in, and a marker after it is
// not read, in a later question too. These are the three rows of A1's fix
// round, which keep their results, with the later question and the marker
// after the question.
func TestACallsOptionsInOneSentenceComeFromThatSentence(t *testing.T) {
	for _, tc := range []struct {
		name, words string
		want        []string
	}{
		{"a gap", "(a) keep the rename, or (b) drop it, or (d) ask the owner?", nil},
		{"a marker out of order", "(a) keep the rename, or (c) ask the owner, or (b) drop it?", nil},
		{"a marker in a later sentence", "(a) keep the rename, or (b) drop it. Then (c) the docs change too.",
			[]string{"(a) keep the rename", "(b) drop it"}},
		{"a marker after the question", "(a) keep the rename, or (b) drop it? (c) is no option", []string{"(a) keep the rename", "(b) drop it"}},
		{"a marker in a later question", "(a) keep the rename, or (b) drop it. Then (c) the docs change too?",
			[]string{"(a) keep the rename", "(b) drop it"}},
	} {
		if got := ChoiceOptions(tc.words); !slices.Equal(got, tc.want) {
			t.Errorf("%s: options %q, want %q", tc.name, got, tc.want)
		}
	}
}

// fixerChoice is an author's call in the shape of the switch day's live
// trial (2026-11-18), in words of the test's own: the question first, then
// each option over sentences of its own, the first over three and the
// second over two.
const fixerChoice = "which import to keep? (a) Keep the nightly import as the one source. It runs at two and holds the lock. " +
	"The hourly job then reads its table. (b) Move the import into the hourly job. The nightly one goes."

// Options written as sentences of their own (the second marker starts a
// sentence: after ". ", "? " or "! ") each run over their sentences to the
// next marker that starts a sentence, the last one to the end of the
// words, without the stop that ends it: the live shape gives (a) and (b),
// each whole, where the one-sentence rule found (a) alone and offered
// none. A marker inside a sentence is the option's text; the gap, order,
// minimum and maximum rules hold as for one sentence.
func TestACallsOptionsAsSentencesRunToTheNextMarkerThatStartsASentence(t *testing.T) {
	letters := func(n int) string {
		var parts []string
		for i := range n {
			parts = append(parts, "("+string(rune('a'+i))+") Option "+strconv.Itoa(i+1)+". It says more.")
		}
		return strings.Join(parts, " ")
	}
	for _, tc := range []struct {
		name, words string
		want        []string
	}{
		{"the live shape", fixerChoice, []string{
			"(a) Keep the nightly import as the one source. It runs at two and holds the lock. The hourly job then reads its table",
			"(b) Move the import into the hourly job. The nightly one goes"}},
		{"a marker inside the last option's sentence", "(a) Keep the rename. It is shorter. (b) Drop it. Then (c) the docs change too.",
			[]string{"(a) Keep the rename. It is shorter", "(b) Drop it. Then (c) the docs change too"}},
		{"a list of three", "Which one? (a) Keep it. It is cheap. (b) Drop it. Nobody reads it. (c) Ask the owner. She wrote it.",
			[]string{"(a) Keep it. It is cheap", "(b) Drop it. Nobody reads it", "(c) Ask the owner. She wrote it"}},
		{"numbered", "(1) Keep the old rate. (2) Round half up! (3) Round down.", []string{"(1) Keep the old rate", "(2) Round half up!", "(3) Round down"}},
		{"after a question", "(a) Keep it? (b) Drop it?", []string{"(a) Keep it?", "(b) Drop it?"}},
		{"a gap", "(a) x. (c) y.", nil},
		{"out of order", "(a) x. (c) y. (b) z.", nil},
		{"a marker inside a sentence is text", "(a) Keep it. (b) Drop it, unlike (d). (c) Ask the owner.",
			[]string{"(a) Keep it", "(b) Drop it, unlike (d)", "(c) Ask the owner"}},
		{"the second marker inside a later sentence", "(a) Keep it. It is cheap and (b) is worse.", nil},
		{"seven markers", letters(7), []string{"(a) Option 1. It says more", "(b) Option 2. It says more", "(c) Option 3. It says more",
			"(d) Option 4. It says more", "(e) Option 5. It says more", "(f) Option 6. It says more", "(g) Option 7. It says more"}},
		{"eight markers", letters(8), nil},
		{"a 700-rune option", "(a) " + strings.Repeat("y", 700) + ". (b) Drop it.", []string{"(a) " + strings.Repeat("y", 700), "(b) Drop it"}},
		{"an option past the bound", "(a) " + strings.Repeat("y", 1100) + ". (b) Drop it.", nil},
		{"an option that ends in the fixer's ellipsis", "(a) Keep it. (b) Drop the old ra…", []string{"(a) Keep it", "(b) Drop the old ra…"}},
		{"A1's sentences of their own", "(a) X. (b) Y. Which?", []string{"(a) X", "(b) Y. Which?"}},
	} {
		if got := ChoiceOptions(tc.words); !slices.Equal(got, tc.want) {
			t.Errorf("%s: options %q, want %q", tc.name, got, tc.want)
		}
	}
}

// joinedChoice is an author's call in the shape of a fixer's report of
// 2026-12-09, in words of the test's own: each option over sentences of
// its own, the second joined by "Or" at its sentence's start, then a last
// sentence that names an option and says no default was taken.
const joinedChoice = "(1) add both short forms to the main path rule (rule-12). Then the web host drops the slash on a second hop. " +
	"Or (2) give both forms their own rules on ports 443 and 80. Each rule sends one form to its URL, in one hop. " +
	"Option 1 adds a second redirect against the PR's goal, so I took no default."

// A marker that a sentence's first words join to the option before it
// ("Or (2) …", "Otherwise, (b) …") starts a sentence too, and "Option (b):"
// at a sentence's start starts one with its label: so a call written that
// way is read as sentences of their own, where the one-sentence rule read
// its first sentence alone, found one marker and offered none (the card
// then drew no option at all). The last option ends before a sentence that
// names an option by its marker or number, the options together ("Either
// way", "Neither option", "Both options") or says in the skill's words that
// no default was taken: that sentence is the fixer's reason, not the
// option's words. Any other sentence stays the last option's, one that
// says "No default is set" or starts with "Options" too (the review of
// 977e8965, P3-1). A joining word inside a sentence, a marker it repeats,
// a label without its colon, and a gap still give none, and so does a
// marker the read skips inside an option when it repeats that option's
// own or follows a joining word: a quote that holds a joined marker, or a
// list the option runs on in one sentence (P3-4).
func TestAMarkerThatASentencesFirstWordsJoinStartsASentence(t *testing.T) {
	for _, tc := range []struct {
		name, words string
		want        []string
	}{
		{"the live shape", joinedChoice, []string{
			"(1) add both short forms to the main path rule (rule-12). Then the web host drops the slash on a second hop",
			"(2) give both forms their own rules on ports 443 and 80. Each rule sends one form to its URL, in one hop"}},
		{"or else", "(a) Keep it. Or else (b) drop it.", []string{"(a) Keep it", "(b) drop it"}},
		{"and", "(a) Keep it. And (b) drop the copy.", []string{"(a) Keep it", "(b) drop the copy"}},
		{"otherwise with a comma", "(a) Keep it. Otherwise, (b) drop it.", []string{"(a) Keep it", "(b) drop it"}},
		{"alternatively", "(a) Keep it. Alternatively (b) drop it.", []string{"(a) Keep it", "(b) drop it"}},
		{"else", "(a) Keep it! Else, (b) drop it.", []string{"(a) Keep it!", "(b) drop it"}},
		{"three, mixed", "(a) Keep it. Or (b) drop it. (c) Ask the owner.", []string{"(a) Keep it", "(b) drop it", "(c) Ask the owner"}},
		{"reasons that name the options", "(a) ship the reader first, as its own release. Or (b) log the change on a target the old " +
			"release reads (the user or the account). Option (b) changes two specs. I took no default. Option (a) needs a second release.",
			[]string{"(a) ship the reader first, as its own release", "(b) log the change on a target the old release reads (the user or the account)"}},
		{"labels", "Option (a): keep the link. It needs a spec. Option (b): drop the link. Either way the docs change.",
			[]string{"Option (a): keep the link. It needs a spec", "Option (b): drop the link"}},
		{"labels after the fixer's case", "The link leaks a key. No ADR says so. Option (a): keep it. Option (b): drop it. Option (c): hide it.",
			[]string{"Option (a): keep it", "Option (b): drop it", "Option (c): hide it"}},
		{"a remark in a middle option stays its text", "(a) Keep it. Option 2 costs more. Or (b) drop it.",
			[]string{"(a) Keep it. Option 2 costs more", "(b) drop it"}},
		{"neither option", "(a) Keep it. Or (b) drop it. Neither option is smaller.", []string{"(a) Keep it", "(b) drop it"}},
		{"no default taken", "(a) Keep it. Or (b) drop it. No default taken: both change the export.", []string{"(a) Keep it", "(b) drop it"}},
		{"i took no default", "(a) Keep it. Or (b) drop it. I took no default: both change the export.", []string{"(a) Keep it", "(b) drop it"}},
		{"so i took no default", "(a) Keep it. Or (b) drop it. So I took no default.", []string{"(a) Keep it", "(b) drop it"}},
		{"both options", "(a) Keep it. Or (b) drop it. Both options change the export.", []string{"(a) Keep it", "(b) drop it"}},
		{"a sentence on a default is the option's", "(1) Keep the column nullable. Or (2) add it as NOT NULL. No default is set, so " +
			"the backfill must run first.", []string{"(1) Keep the column nullable",
			"(2) add it as NOT NULL. No default is set, so the backfill must run first"}},
		{"a sentence on options is the option's", "(1) Keep one job. Or (2) split the job. Options for the split are per account " +
			"or per day.", []string{"(1) Keep one job", "(2) split the job. Options for the split are per account or per day"}},
		{"an earlier option's marker inside one is text", "(a) Keep it. Or (b) drop it, unlike (a).",
			[]string{"(a) Keep it", "(b) drop it, unlike (a)"}},
		{"a quote that holds a joined marker", `(1) Keep the text "Try again. Or (2) call us." (2) Drop the text.`, nil},
		{"a list the option runs on", "(1) Keep the limit. Or (2) raise it to 50, or (3) drop it.", nil},
		{"an earlier marker after a joining word", "(a) Keep it. Or (b) drop it, or (a) as a fallback.", nil},
		{"a joining word inside a sentence", "(a) Keep it. It is cheap, or (b) is worse.", nil},
		{"a repeated marker after a joining word", "(a) Keep it. Or (b) drop it. And (a) costs more.", nil},
		{"a label without its colon", "(a) Keep it. Option (b) drop it.", nil},
		{"a label out of order", "Option (a): keep it. Option (c): drop it.", nil},
		{"or in one sentence stays inline", "(a) keep it, or (b) drop it. Or (c) is no option.", []string{"(a) keep it", "(b) drop it"}},
	} {
		if got := ChoiceOptions(tc.words); !slices.Equal(got, tc.want) {
			t.Errorf("%s: options %q, want %q", tc.name, got, tc.want)
		}
	}
	entry := "4856062193 P2 infra/alb.tf:540: not fixed. The author's call: " + joinedChoice
	if got := EntryOptions(entry); len(got) != 2 {
		t.Errorf("the live shape's entry offers %q, want its two options", got)
	}
}

// An entry offers options only as an author's call, from its words after
// "The author's call" (its apostrophe typed or typographic, as a fixer may
// write it): the live shape whole, and none for a declined
// finding with markers, an author's call with no markers, or an entry
// magnum cannot read.
func TestAnEntryOffersOptionsOnlyAsAnAuthorsCall(t *testing.T) {
	for _, tc := range []struct {
		name, entry string
		want        []string
	}{
		{"the live shape", "5000 P2 app/jobs/import.rb:12: not fixed. The author's call: " + fixerChoice, []string{
			"(a) Keep the nightly import as the one source. It runs at two and holds the lock. The hourly job then reads its table",
			"(b) Move the import into the hourly job. The nightly one goes"}},
		{"the live shape, typographic", "5000 P2 app/jobs/import.rb:12: not fixed. The author’s call: " + fixerChoice, []string{
			"(a) Keep the nightly import as the one source. It runs at two and holds the lock. The hourly job then reads its table",
			"(b) Move the import into the hourly job. The nightly one goes"}},
		{"a declined finding", "5000 P2 app/jobs/import.rb:12: not fixed. it needs (a) a migration and (b) a new API", nil},
		{"no markers", "5000 P2 app/jobs/import.rb:12: not fixed. The author's call: keep the import or move it?", nil},
		{"not read", "app/jobs/import.rb: not fixed. The author's call: (a) keep, or (b) move?", nil},
	} {
		if got := EntryOptions(tc.entry); !slices.Equal(got, tc.want) {
			t.Errorf("%s: options %q, want %q", tc.name, got, tc.want)
		}
	}
}
