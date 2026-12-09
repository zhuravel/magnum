package fixwork

// The fixer's details of its author's calls (DECISIONS "The fixer's call
// card draws its call in parts"). A fixer that leaves an author's call
// under "## Needs you" (skills/magnum-fix/SKILL.md, section 4, step 6)
// writes, in its report's "## Call details", one fenced block per call,
// keyed by the call's comment id, in labelled lines:
//
//	```call 4322458360
//	question: Should a renamed record be decided as a whole?
//	contrast: today | A renamed record keeps each field's own choice.
//	contrast: this PR | The merge takes the whole record from one side.
//	person: Alice | a merchant
//	person: Bob | on staff
//	option 1: Decide a renamed record as a whole
//	Alice: Renames her offer; the merge keeps her whole record.
//	Bob: Sees one record per rename in the admin.
//	effect: One rule for every rename.
//	size: M
//	specs: 1
//	file: app/models/merger.rb:287
//	option 2: Keep field choices, show every conflict
//	…
//	pick: 1 | The PR's ADR keeps renames whole.
//	why you: It reverses a decision of the PR's ADR.
//	```
//
// The "## Needs you" entry stays as it was, so every reader of it keeps
// working: the block only adds the parts the factory screen's call card
// draws (the question, the contrast, the people of the examples, each
// option's title, what it means for each of them, its effect, size, files
// and specs, the fixer's pick and why the call is yours). Every word in it
// is the fixer's, about the PR: data, cleaned (control characters as
// spaces, token-shaped text masked) and held to its bounds (CallDetail.Valid),
// never acted on. A block ties to its entry only when each option's title
// reads as its own option's words (DetailFor), since picking an option
// posts its title and its entry's words. An author's call whose words name
// no options the parse can read takes its block alone (CallDetailFor), and
// picking an option posts its title and its effect, both of that option. A
// block that does not read, breaks a bound or ties to no entry that names
// options is no detail, and the card draws the call from its entry alone.

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/execx"
)

// detailsHeading starts the section of the calls' details, which the skill
// puts last and the parse reads anywhere after "## Needs you"
// (FixReport.Details).
const detailsHeading = "## Call details"

// The bounds of a call's details (CallDetail.Valid), in runes but for the
// counts: the skill asks for them, and the parse holds each text to a
// fourth more (readBound). A block past them is no detail: nothing in it
// is cut.
const (
	detailsBlocksMax = 20 // the blocks read of one report
	// detailLinesMax bounds the lines of one block, blank lines aside: the
	// lines the other bounds allow (the question, the contrast, the people,
	// each option's title, line per person, effect, size, specs and files,
	// the pick and the reasons), so a block that keeps them all reads.
	detailLinesMax     = 1 + detailContrastsMax + detailPeopleMax + callOptionsMax*(4+detailPeopleMax+detailFilesMax) + 1 + detailWhyMax
	detailQuestionMax  = 200 // the question, one sentence
	detailContrastsMax = 3   // the contrast's lines
	detailLabelMax     = 20  // a contrast line's label ("docs say", "this PR")
	detailLineMax      = 240 // a contrast's text, a person's line, an effect, a reason
	detailPeopleMax    = 3   // the people of the examples
	detailRoleMax      = 40  // a person's role ("a merchant")
	detailTitleMax     = 60  // an option's title
	detailFilesMax     = 12  // the files of one option
	detailFileMax      = 200 // one file and its line refs
	detailSpecsMax     = 99  // an option's spec count
	detailWhyMax       = 4   // the reasons the call is yours
)

// CallDetail is the fixer's details of one author's call (its report's
// "## Call details" block): the question in one sentence, up to three
// lines that contrast what clashes (Contrast), the people its examples
// are about (People: a first name and a role, never a real person's), its
// options in the order of the entry's markers, the fixer's pick (Pick,
// from 1; 0: none) and why (PickWhy; with no pick, why none, or nothing),
// and why the call is the author's, one reason a line (WhyYou). All of it
// is the fixer's words: drawn, never acted on.
type CallDetail struct {
	Question string         `json:"question"`
	Contrast []CallContrast `json:"contrast,omitempty"`
	People   []CallPerson   `json:"people"`
	Options  []CallOption   `json:"options"`
	Pick     int            `json:"pick,omitempty"`
	PickWhy  string         `json:"pick_why,omitempty"`
	WhyYou   []string       `json:"why_you"`
}

// CallContrast is a line of a call's contrast: its label ("docs say",
// "this PR") and its text.
type CallContrast struct {
	Label string `json:"label"`
	Text  string `json:"text"`
}

// CallPerson is a person a call's examples are about: a first name
// ("Alice") and a role as it reads after "is" ("a merchant", "on staff").
type CallPerson struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

// CallOption is an option of a call's details: its short title, what it
// means for each person of the call (Means, in the order of People), its
// effect in a line, its size (S, M or L), the specs it adds and the files
// it touches, each with its line refs.
type CallOption struct {
	Title  string   `json:"title"`
	Means  []string `json:"means"`
	Effect string   `json:"effect"`
	Size   string   `json:"size"`
	Specs  int      `json:"specs"`
	Files  []string `json:"files,omitempty"`
}

// callFenceRe is the line that opens a call's block: "```call <comment id>".
var callFenceRe = regexp.MustCompile("^```call +(\\d{1,20})$")

// personNameRe is a person's name: a first name of plain letters, a
// capital first.
var personNameRe = regexp.MustCompile(`^[A-Z][a-z]{1,11}$`)

// detailKeys are the labels of a block's lines, which no person's name may
// be.
var detailKeys = []string{"question", "contrast", "person", "option", "pick", "why", "effect", "size", "specs", "file"}

// detailsSection collects the lines of a report's "## Call details" as
// fixSectionBodies reads them: from its heading on, its blocks' lines kept
// whatever they hold, to the first line outside a block that is neither
// blank nor a fence, which is the list's being read again (a block written
// under its entry keeps the entries after it), or to a heading of the
// report's own (reportHeading), which also ends a block never closed: that
// block's lines go (from: its fence's place), so no later block reads them.
type detailsSection struct {
	on, fence bool
	from      int
	lines     []string
}

// take reports whether line (trimmed) is the section's: its heading, or a
// line under it, which it keeps. A line that ends the section is not
// taken: the caller reads it as it would without the section.
func (d *detailsSection) take(line string) bool {
	switch {
	case line == detailsHeading:
		d.on, d.fence = true, false
		return true
	case !d.on:
		return false
	case reportHeading(line):
		if d.fence {
			d.lines = d.lines[:d.from]
		}
		d.on, d.fence = false, false
		return false
	case d.fence:
		d.fence = !strings.HasPrefix(line, "```")
	case strings.HasPrefix(line, "```"):
		d.fence, d.from = true, len(d.lines)
	case line != "":
		d.on = false
		return false
	}
	d.lines = append(d.lines, line)
	return true
}

// reportHeading reports whether line is the heading of one of the fixer's
// report's own sections (fixHeadings, tailHeadings): a "## note" inside a
// block is the block's.
func reportHeading(line string) bool {
	return slices.Contains(fixHeadings[:], line) || slices.Contains(tailHeadings[:], line)
}

// ReadCallDetails reads lines, those of a report's "## Call details"
// (trimmed): each block by its comment id, when it reads and holds its
// bounds (CallDetail.Valid), the first detailsBlocksMax blocks at most.
// Lines outside a block are not read, nor a block never closed; an id with
// two blocks has none, since neither is sure. nil for none.
func ReadCallDetails(lines []string) map[string]CallDetail {
	var out map[string]CallDetail
	seen := map[string]bool{}
	id, block, in, blocks := "", []string(nil), false, 0
	for _, line := range lines {
		if !in {
			if m := callFenceRe.FindStringSubmatch(line); m != nil {
				id, block, in = m[1], nil, true
			}
			continue
		}
		if !strings.HasPrefix(line, "```") {
			block = append(block, line)
			continue
		}
		in = false
		if blocks++; blocks > detailsBlocksMax {
			break
		}
		d, ok := readCallDetail(block)
		switch {
		case seen[id]:
			delete(out, id)
		case ok:
			if out == nil {
				out = map[string]CallDetail{}
			}
			out[id] = d
		}
		seen[id] = true
	}
	return out
}

// readCallDetail reads the lines of one block: ok is false when one does
// not read (no label, a label that takes one value given twice, an
// option's line before its option, an option out of order, a size, a spec
// count or a pick that is none) or the details break a bound. A label it
// does not know is skipped.
func readCallDetail(lines []string) (CallDetail, bool) {
	var d CallDetail
	r := detailReader{d: &d, once: map[string]bool{}}
	n := 0
	for _, line := range lines {
		if line == "" {
			continue
		}
		if n++; n > detailLinesMax {
			return CallDetail{}, false
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok || !r.read(strings.ToLower(strings.Join(strings.Fields(key), " ")), strings.TrimSpace(key), detailText(value)) {
			return CallDetail{}, false
		}
	}
	return d, d.Valid()
}

// detailReader reads a block's lines into d: once are the labels read
// that take one value.
type detailReader struct {
	d    *CallDetail
	once map[string]bool
}

// read reads one line, label key (lower case, spaces collapsed; name as
// written) and its value (detailText); false when it does not read.
func (r detailReader) read(key, name, value string) bool {
	d := r.d
	if n, ok := strings.CutPrefix(key, "option "); ok {
		if i, err := strconv.Atoi(n); err != nil || i != len(d.Options)+1 {
			return false
		}
		d.Options = append(d.Options, CallOption{Title: value, Means: make([]string, len(d.People)), Specs: -1}) // -1 until its specs line
		return true
	}
	switch key {
	case "question", "pick":
		if r.once[key] {
			return false
		}
		r.once[key] = true
		if key == "pick" {
			return d.readPick(value)
		}
		d.Question = value
	case "contrast":
		label, text, _ := strings.Cut(value, "|")
		d.Contrast = append(d.Contrast, CallContrast{Label: strings.TrimSpace(label), Text: strings.TrimSpace(text)})
	case "person":
		if len(d.Options) > 0 { // the people come before the options their lines are under
			return false
		}
		who, role, _ := strings.Cut(value, "|")
		d.People = append(d.People, CallPerson{Name: strings.TrimSpace(who), Role: strings.TrimSpace(role)})
	case "why you":
		d.WhyYou = append(d.WhyYou, value)
	default:
		return r.readOption(key, name, value)
	}
	return true
}

// readOption reads a line of the option last named: its effect, size,
// specs, a file, or what it means for a person (the label the person's
// name); a label of none of them is skipped.
func (r detailReader) readOption(key, name, value string) bool {
	d := r.d
	person := slices.IndexFunc(d.People, func(p CallPerson) bool { return strings.EqualFold(p.Name, name) })
	if !slices.Contains([]string{"effect", "size", "specs", "file"}, key) && person < 0 {
		return true // a label it does not know: a later fixer's
	}
	if len(d.Options) == 0 {
		return false
	}
	o := &d.Options[len(d.Options)-1]
	once := strconv.Itoa(len(d.Options)) + " " + key
	if key != "file" && r.once[once] {
		return false
	}
	r.once[once] = true
	switch key {
	case "effect":
		o.Effect = value
	case "size":
		o.Size = strings.ToUpper(value)
		return o.Size == "S" || o.Size == "M" || o.Size == "L"
	case "specs":
		n, err := strconv.Atoi(value)
		o.Specs = n
		return err == nil && n >= 0 && n <= detailSpecsMax
	case "file":
		o.Files = append(o.Files, value)
	default:
		o.Means[person] = value
	}
	return true
}

// readPick reads a pick's value: "<option number> | <why>", or "none"
// with or without "| <why none>".
func (d *CallDetail) readPick(value string) bool {
	pick, why, _ := strings.Cut(value, "|")
	pick, d.PickWhy = strings.TrimSpace(pick), strings.TrimSpace(why)
	if strings.EqualFold(pick, "none") {
		return true
	}
	n, err := strconv.Atoi(pick)
	d.Pick = n
	return err == nil && n >= 1
}

// detailText is a value of the fixer's: control characters as spaces,
// token-shaped text masked (execx.Redact), trimmed.
func detailText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.TrimSpace(execx.Redact(s))
}

// readBound is the bound the parse holds a text to whose skill's ask is n
// runes: a fourth more. A model counts characters loosely: each block the
// fixer wrote before this slack broke one ask by a character (a role of
// 41, a title of 61), so none was drawn in parts. The text is drawn, and
// wrapped, never cut.
func readBound(n int) int { return n + n/4 }

// within reports whether s has at least 1 rune and at most the read bound
// of an ask of n (readBound).
func within(s string, n int) bool {
	k := utf8.RuneCountInString(s)
	return k >= 1 && k <= readBound(n)
}

// Valid reports whether d holds its bounds, as the parse reads it and as a
// record carries it: a question; up to three contrast lines, each a label
// and a text; one to three people, each a plain first name, once, that is
// no label of the block, and a role; two to seven options (as an entry's
// markers), each with a title, a line for each person, an effect, a size
// of S, M or L, a spec count and up to twelve files; a pick of one of
// them, with why, or none; one to four reasons the call is yours. Every
// text within the read bound of its ask (within).
func (d CallDetail) Valid() bool {
	if !within(d.Question, detailQuestionMax) || len(d.Contrast) > detailContrastsMax ||
		len(d.People) == 0 || len(d.People) > detailPeopleMax ||
		len(d.Options) < callOptionsMin || len(d.Options) > callOptionsMax ||
		len(d.WhyYou) == 0 || len(d.WhyYou) > detailWhyMax ||
		d.Pick < 0 || d.Pick > len(d.Options) || (d.Pick > 0 && d.PickWhy == "") || len([]rune(d.PickWhy)) > readBound(detailLineMax) {
		return false
	}
	for _, c := range d.Contrast {
		if !within(c.Label, detailLabelMax) || !within(c.Text, detailLineMax) {
			return false
		}
	}
	for i, p := range d.People {
		taken := slices.ContainsFunc(d.People[:i], func(q CallPerson) bool { return strings.EqualFold(q.Name, p.Name) })
		if taken || !personNameRe.MatchString(p.Name) || slices.Contains(detailKeys, strings.ToLower(p.Name)) || !within(p.Role, detailRoleMax) {
			return false
		}
	}
	for _, o := range d.Options {
		if !o.valid(len(d.People)) {
			return false
		}
	}
	return !slices.ContainsFunc(d.WhyYou, func(s string) bool { return !within(s, detailLineMax) })
}

// valid reports whether o holds its bounds, for a call of people people.
func (o CallOption) valid(people int) bool {
	if !within(o.Title, detailTitleMax) || len(o.Means) != people || !within(o.Effect, detailLineMax) ||
		(o.Size != "S" && o.Size != "M" && o.Size != "L") || o.Specs < 0 || o.Specs > detailSpecsMax || len(o.Files) > detailFilesMax {
		return false
	}
	return !slices.ContainsFunc(o.Means, func(s string) bool { return !within(s, detailLineMax) }) &&
		!slices.ContainsFunc(o.Files, func(s string) bool { return !within(s, detailFileMax) })
}

// Clone is a copy of d that shares no slice with it.
func (d CallDetail) Clone() CallDetail {
	d.Contrast, d.People, d.WhyYou = slices.Clone(d.Contrast), slices.Clone(d.People), slices.Clone(d.WhyYou)
	d.Options = slices.Clone(d.Options)
	for i, o := range d.Options {
		d.Options[i].Means, d.Options[i].Files = slices.Clone(o.Means), slices.Clone(o.Files)
	}
	return d
}

// DetailFor is the detail of details whose comment id is id, when its
// options are options (the entry's, ChoiceOptions), one for one
// (tiedTo): another count, or a block written in another order, is no
// detail, so no reply pairs one option's title with another option's
// words. ok is false for none.
func DetailFor(details map[string]CallDetail, id string, options []string) (CallDetail, bool) {
	d, ok := details[id]
	if !ok || len(options) == 0 || !d.Valid() || !d.tiedTo(options) {
		return CallDetail{}, false
	}
	return d, true
}

// CallDetailFor is the detail of the call whose comment id is id among
// details, for its entry's words (words: the entry, or its words after its
// place), their options (options, ChoiceOptions) and whether the entry is
// an author's call (authors): with options, the block tied to them
// (DetailFor); without them, for an author's call alone, its block
// standing on its own when it holds its bounds (Valid: two to seven
// options) and reads as these words' block (aloneFits), each option then
// replying its own title and effect (Reply). ok is false for none: a
// declined finding's block offers nothing.
func CallDetailFor(details map[string]CallDetail, id, words string, options []string, authors bool) (CallDetail, bool) {
	if len(options) > 0 {
		return DetailFor(details, id, options)
	}
	d, ok := details[id]
	if !authors || !ok || !d.Valid() || !aloneFits(d, words) {
		return CallDetail{}, false
	}
	return d, true
}

// aloneFits reports whether block d, which no option of the words ties to,
// reads as the block of the words' call (their words after "The author's
// call", AuthorsChoice, or all of them when they have none): it has as
// many options as the words' distinct markers when they have any, no
// fewer than the highest option they name by its number ("Option 3"),
// and a title of it shares a word with them (contentWords). So a block the
// fixer wrote under another call's id, or one that leaves out an option
// its words name, is none, and the card draws the words.
func aloneFits(d CallDetail, words string) bool {
	if choice := AuthorsChoice(words); choice != "" {
		words = choice
	}
	marks := map[string]bool{}
	for _, m := range callMarkerRe.FindAllStringSubmatch(words, -1) {
		marks[m[1]] = true
	}
	if len(marks) > 0 && len(marks) != len(d.Options) || highestOption(words) > len(d.Options) {
		return false
	}
	own := contentWords(words)
	return slices.ContainsFunc(d.Options, func(o CallOption) bool { return sharedWords(contentWords(o.Title), own) > 0 })
}

// optionNumberRe is an option words name by its number: "option 3",
// "Option (c)", "option three".
var optionNumberRe = regexp.MustCompile(`(?i)\boption\s+(?:\(([a-g1-7])\)|([1-7])\b|(one|two|three|four|five|six|seven)\b)`)

// highestOption is the highest option words name by its number
// (optionNumberRe); 0 for none.
func highestOption(words string) int {
	n := 0
	for _, m := range optionNumberRe.FindAllStringSubmatch(words, -1) {
		switch k := strings.ToLower(m[1] + m[2] + m[3]); {
		case len(k) == 1 && k >= "a" && k <= "g":
			n = max(n, int(k[0]-'a')+1)
		case len(k) == 1:
			n = max(n, int(k[0]-'0'))
		default:
			n = max(n, slices.Index([]string{"one", "two", "three", "four", "five", "six", "seven"}, k)+1)
		}
	}
	return n
}

// contentWords are the words of s that say something of a call
// (optionWords): four letters or more, and none of the few such words
// that any call's words hold.
func contentWords(s string) map[string]bool {
	out := optionWords(s)
	for w := range out {
		if utf8.RuneCountInString(w) < 4 || slices.Contains(commonWords, w) {
			delete(out, w)
		}
	}
	return out
}

// commonWords are words of four letters or more that any call's words or
// titles hold, after optionWords trims a plural's "s".
var commonWords = []string{"option", "that", "this", "with", "from", "into", "then", "than", "when", "what", "which", "both",
	"each", "only", "also", "will", "have", "doe", "they", "them", "their", "there", "these", "those", "some", "more", "other",
	"keep", "make", "take", "same", "your", "about"}

// Reply is what picking option o of a call drawn from its block alone
// posts (CallDetailFor without options): its title and its effect,
// "<title>: <effect>", whole. Both are that option's own words in the
// block, so the reply never pairs one option's title with another
// option's words.
func (o CallOption) Reply() string { return o.Title + ": " + o.Effect }

// tiedTo reports whether d's options are options, one for one, by their
// words: each title shares more of its words with its own option than with
// any other (optionWords), so a title that reads as another option's, or
// as none, ties nothing (the review of 05fdddab, P3-2).
func (d CallDetail) tiedTo(options []string) bool {
	if len(d.Options) != len(options) {
		return false
	}
	words := make([]map[string]bool, len(options))
	for i, o := range options {
		words[i] = optionWords(o)
	}
	for i, o := range d.Options {
		title := optionWords(o.Title)
		own := sharedWords(title, words[i])
		for j := range words {
			if j != i && sharedWords(title, words[j]) >= own {
				return false
			}
		}
	}
	return true
}

// optionWords are the words of s in lower case, each a run of two or more
// letters and digits, a plural's final "s" dropped past three letters
// ("lines" is "line"): the marker's letter is no word.
func optionWords(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if utf8.RuneCountInString(w) > 3 {
			w = strings.TrimSuffix(w, "s")
		}
		if utf8.RuneCountInString(w) >= 2 {
			out[w] = true
		}
	}
	return out
}

// sharedWords counts the words of a that b holds.
func sharedWords(a, b map[string]bool) int {
	n := 0
	for w := range a {
		if b[w] {
			n++
		}
	}
	return n
}

// DetailsOf are the details of details whose comment ids entries name
// (nil for none): a group carries the details of its own entries alone.
func DetailsOf(details map[string]CallDetail, entries []string) map[string]CallDetail {
	var out map[string]CallDetail
	for _, entry := range entries {
		n, ok := ReadNeedsYouEntry(entry)
		d, has := details[n.ID]
		if !ok || n.ID == "" || !has {
			continue
		}
		if out == nil {
			out = map[string]CallDetail{}
		}
		out[n.ID] = d
	}
	return out
}
