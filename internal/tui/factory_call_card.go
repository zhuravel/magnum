package tui

// The call card's body (QuestionCard.Calls; DECISIONS "The fixer's call
// card draws its call in parts"). A call whose fixer wrote its details
// (CardQuestion.Detail) draws in parts: the question after a colored
// priority chip, the lines that contrast what clashes, the people its
// examples are about, a box per option (what it means for each of them,
// its effect and size; two side by side from callSideBySide columns, else
// one under the other), the fixer's pick marked "★ recommended" in green
// and its reason, why the call is yours, then the pick list of the
// options' titles; f shows each option's reply whole, as y posts it, the
// fixer's pick by its name, and the files it touches. A call without them
// (an older report, a block that did not read, a declined finding) draws
// from the fixer's words alone and invents nothing: the finding's title
// once, what the fixer did on a quiet line under it, the words after the
// options as reasons a line each, and each option whole, wrapped, its
// steps split at their commas, code and paths quiet; with no options it
// offers, its words a sentence a line under a heading. No option is cut:
// each wraps whole (the fixer's words around the options and a call's
// title come cut at the factory's bounds). Every form has the same colors:
// the priority chip, the headings, "!" before a reason that names an
// option, each option's number and name in its color, your own answers
// bold; only the fixer's words are plain. Quiet text is bright black (ANSI
// 8), which reads as quiet on a dark theme where the screens' dim white
// does not.

import (
	"image/color"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/fixwork"
)

const (
	wrapMin        = 8   // the least width wrapSegs wraps at
	callProseEdge  = 104 // the column the card's prose ends by, also on a wide screen
	callSideBySide = 120 // the width from which two option boxes stand side by side
	callTextX      = 8   // the question's column, after the priority chip
	callStepX      = 10  // the column of an option's steps, its bullet's
	callWhyX       = 13  // the column of the reasons behind "why 1" and "why you"
)

// callStyles are the call card's own looks: quiet text, the colors of its
// options (the third and later repeat them), the fixer's pick, the
// headings and the priority chips.
type callStyles struct {
	quiet, pick, heading, warn lipgloss.Style
	options                    []color.Color
	chip                       map[string]lipgloss.Style
}

func newCallStyles(st styles) callStyles {
	pick := lipgloss.LightDark(st.dark)
	chip := func(bg color.Color) lipgloss.Style {
		return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Black).Background(bg)
	}
	red, yellow := pick(lipgloss.Red, lipgloss.BrightRed), pick(lipgloss.Yellow, lipgloss.Yellow)
	return callStyles{
		quiet:   lipgloss.NewStyle().Foreground(lipgloss.BrightBlack),
		pick:    lipgloss.NewStyle().Bold(true).Foreground(pick(lipgloss.Green, lipgloss.BrightGreen)),
		heading: st.Key,
		warn:    st.Warn,
		options: []color.Color{pick(lipgloss.Cyan, lipgloss.BrightCyan), pick(lipgloss.Magenta, lipgloss.BrightMagenta),
			pick(lipgloss.Blue, lipgloss.BrightYellow)},
		chip: map[string]lipgloss.Style{"P0": chip(red), "P1": chip(red), "P2": chip(yellow), "P3": chip(lipgloss.BrightBlack)},
	}
}

// option is the bold style of option i (from 0); border its plain one.
func (cs callStyles) option(i int) lipgloss.Style {
	return lipgloss.NewStyle().Bold(true).Foreground(cs.options[i%len(cs.options)])
}

func (cs callStyles) border(i int) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(cs.options[i%len(cs.options)])
}

// callParts are the parts of call card c's call cur (the questionParts the
// question card fits): the other calls when there are some, the head (the
// chip, the question or the title, the place and what the fixer did), the
// call's body and its choice.
func (p *cardPainter) callParts(c QuestionCard, cur int) questionParts {
	q := c.Questions[cur]
	cs := newCallStyles(p.st)
	parts := questionParts{cur: cur, scroll: c.scroll, marker: func(s string) string { return p.textRows(1, p.st.Dim, []string{s})[0] }}
	if len(c.Questions) > 1 {
		parts.list = p.questionList(c, cur)
	}
	r := readCall(c.Calls.Fixer, q)
	pri, place := callPlace(q.Place)
	if d := q.Detail; d != nil {
		status := r.status
		if r.noDefault {
			status = strings.TrimPrefix(status+", no default taken", ", ")
		}
		parts.text = p.callHead(cs, pri, d.Question, basePlace(place), c.Calls.Fixer, status)
		parts.context = p.detailBody(cs, c, q)
		parts.choice = p.pickList(cs, c, q)
		if q.Item != "" {
			parts.choice = p.itemChoice(cs, c)
		}
		return parts
	}
	parts.text = p.callHead(cs, pri, q.Text, place, c.Calls.Fixer, r.status)
	parts.context = p.wordsBody(cs, r, len(fixerOptions(q)))
	parts.choice = p.callOptions(cs, c, q, r)
	if q.Item != "" {
		parts.choice = p.itemChoice(cs, c)
	}
	return parts
}

// itemChoice is the choice part of an item (CardQuestion.Item) of call card
// c, which has no option: its heading, and that no reply goes out, that it
// is yours to do, and that d marks what the fixer left done, but on a card
// magnum has not raised yet (CardCalls.Unraised), which refuses d.
func (p *cardPainter) itemChoice(cs callStyles, c QuestionCard) []string {
	out := p.headingLine(cs, "YOURS TO DO", "no reply goes out")
	words := "Do it on GitHub or in the code; enter shows the next, and d marks what the fixer left done once you did it all."
	if unraised(c) {
		words = "Do it on GitHub or in the code; enter shows the next."
	}
	return append(out, p.rows(3, wrapSegs([]seg{{words, cs.quiet}}, p.proseW(3)))...)
}

// callReadingLen is how many lines of call card c's call cur scroll (its
// head and body): pgdn's bound.
func (p *cardPainter) callReadingLen(c QuestionCard, cur int) int {
	parts := p.callParts(cleanQuestionCard(c), cur)
	return len(parts.text) + len(parts.context)
}

// callPlace splits a call's place ("P2 app/models/offer.rb:42") into its
// priority and the rest.
func callPlace(place string) (priority, rest string) {
	if pri, rest, ok := strings.Cut(place, " "); ok && len(pri) == 2 && pri[0] == 'P' && pri[1] >= '0' && pri[1] <= '3' {
		return pri, rest
	}
	return "", place
}

// basePlace is a path:line place by its file's name ("offer.rb:42"); any
// other place as it is.
func basePlace(place string) string {
	if !strings.Contains(place, "/") {
		return place
	}
	return path.Base(place)
}

// callHead is the call's head: the priority chip, the text (bold, wrapped
// from callTextX), and a quiet line with its place and what fixer did.
func (p *cardPainter) callHead(cs callStyles, pri, text, place, fixer, status string) []string {
	var out []string
	for i, l := range wrapSegs([]seg{{text, p.st.Label}}, p.proseW(callTextX)) {
		ps := []placed{{callTextX, p.width - callTextX, l}}
		if i == 0 && pri != "" {
			ps = append([]placed{at(2, 4, seg{" " + pri + " ", cs.chip[pri]})}, ps...)
		}
		out = append(out, p.line(ps...))
	}
	var facts []seg
	if place != "" {
		facts = append(facts, seg{place, cs.quiet})
	}
	if status != "" {
		if len(facts) > 0 {
			facts = append(facts, p.sepSeg())
		}
		facts = append(facts, seg{fixerName(fixer) + ": " + status, cs.quiet})
	}
	for _, l := range wrapSegs(facts, p.proseW(callTextX)) {
		out = append(out, p.line(placed{callTextX, p.width - callTextX, l}))
	}
	return out
}

// fixerName is the fixer's name, or the words for one with none.
func fixerName(fixer string) string {
	if fixer == "" {
		return "the fixer"
	}
	return fixer
}

// proseW is the width prose gets from column x on: to callProseEdge, or
// the screen's edge on a narrower one.
func (p *cardPainter) proseW(x int) int { return max(min(p.width-2, callProseEdge)-x, 12) }

// callReading is what the card reads of a call's words (the fixer's, after
// its name; CardQuestion.Context): what the fixer did (status: "not
// fixed", "fixed in 1a2b3c4"; "" when the words do not say), whether it
// says it took no default, whether its words are an author's call
// (authorsWords), and, for an author's call whose options the words name
// in order (authors), the words before the first (lead) and the reasons
// after the last, one a line; else the words after the status as one
// block, after "The author's call" for an author's call.
type callReading struct {
	status, lead, block              string
	noDefault, authors, authorsWords bool
	reasons                          []string
}

// callStatusRe reads what the fixer did at the head of its words.
var callStatusRe = regexp.MustCompile(`^(?i)(not fixed|fixed in [0-9a-f]{7,40})[.,;:]?\s*`)

// authorsCallRe reads the fixed words of an author's call at the head of
// the words after what the fixer did, where the fix skill writes them and
// the fixer's entries are read (fixwork.ReadNeedsYouEntry), its apostrophe
// typed or typographic (fixwork.AuthorsCallPattern). The same words inside
// a sentence are the fixer's reason, a declined finding's too, never an
// author's call.
var authorsCallRe = regexp.MustCompile(`(?i)^` + fixwork.AuthorsCallPattern + `[:.;]?\s*`)

// noDefaultRe finds the words that say the fixer took no default.
var noDefaultRe = regexp.MustCompile(`(?i)^no default taken[:.;]?\s*`)

// readCall reads question q's words (the fixer's, its name before them).
func readCall(fixer string, q CardQuestion) callReading {
	words := cleanText(q.Context)
	if fixer != "" {
		words = strings.TrimPrefix(words, fixer+": ")
	}
	var r callReading
	if m := callStatusRe.FindStringSubmatch(words); m != nil {
		r.status, words = strings.ToLower(m[1][:1])+m[1][1:], words[len(m[0]):]
	}
	lower := strings.ToLower(words)
	r.noDefault = strings.Contains(lower, "no default taken") || strings.Contains(lower, "took no default")
	r.block = upperFirst(strings.TrimSpace(words))
	loc := authorsCallRe.FindStringIndex(words)
	opts := fixerOptions(q)
	if loc != nil {
		r.authorsWords, r.block = true, upperFirst(strings.TrimSpace(words[loc[1]:]))
	}
	if loc == nil || len(opts) == 0 {
		return r
	}
	after := words[loc[1]:]
	from, first := 0, -1
	for _, o := range opts {
		i := strings.Index(after[from:], o.Label)
		if i < 0 {
			return r
		}
		if first < 0 {
			first = from + i
		}
		from += i + len(o.Label)
	}
	r.authors, r.block = true, ""
	r.lead = strings.TrimSpace(after[:first])
	r.reasons = callReasons(after[from:])
	return r
}

// fixerOptions are q's options that are the fixer's (not your own words,
// not won't fix).
func fixerOptions(q CardQuestion) []CardOption {
	return slices.DeleteFunc(slices.Clone(q.Options), func(o CardOption) bool { return o.Own })
}

// sentenceRe ends a sentence: a stop, a question mark or an exclamation
// mark, and a space.
var sentenceRe = regexp.MustCompile(`[.?!]\s+`)

// joinedRefRe is where a sentence joins a second option's reason to the
// first's (", and option 1 is …"): split there, the second starting at its
// option.
var joinedRefRe = regexp.MustCompile(`(?i),\s+and\s+(option\s+\(?[a-g1-7]\)?|\([a-g1-7]\))`)

// callReasons are the words after a call's options as reasons, one a
// line: "No default taken:" left out (the card says it once), each
// sentence its own, a sentence that joins two options' reasons split at
// the second option, each without its last stop, its first letter put up.
func callReasons(s string) []string {
	s = strings.TrimLeft(s, " .?!;,")
	s = noDefaultRe.ReplaceAllString(s, "")
	var out []string
	for _, sentence := range splitKeep(s, sentenceRe) {
		at := 0
		for _, m := range joinedRefRe.FindAllStringSubmatchIndex(sentence, -1) {
			out = append(out, sentence[at:m[0]])
			at = m[2]
		}
		out = append(out, sentence[at:])
	}
	return slices.DeleteFunc(func() []string {
		for i, r := range out {
			out[i] = upperFirst(strings.TrimRight(strings.TrimSpace(r), "."))
		}
		return out
	}(), func(r string) bool { return r == "" })
}

// splitKeep splits s after each match of re, the match's mark kept with
// the part before it.
func splitKeep(s string, re *regexp.Regexp) []string {
	var out []string
	at := 0
	for _, m := range re.FindAllStringIndex(s, -1) {
		out = append(out, strings.TrimSpace(s[at:m[1]]))
		at = m[1]
	}
	return append(out, strings.TrimSpace(s[at:]))
}

// optionRefRe finds a word that names an option: "option 2", "option
// (b)", "(1)".
var optionRefRe = regexp.MustCompile(`(?i)\boption\s+(?:\(([a-g1-7])\)|([a-g1-7])\b)|\(([a-g1-7])\)`)

// refIndex is the option (from 0) a match of optionRefRe names.
func refIndex(s string, m []int) int {
	for k := 2; k+1 < len(m); k += 2 {
		if m[k] >= 0 {
			c := s[m[k]]
			if c >= '1' && c <= '9' {
				return int(c - '1')
			}
			return int(c|0x20) - 'a'
		}
	}
	return -1
}

// namesOption reports whether s names one of n options.
func namesOption(s string, n int) bool {
	for _, m := range optionRefRe.FindAllStringSubmatchIndex(s, -1) {
		if i := refIndex(s, m); i >= 0 && i < n {
			return true
		}
	}
	return false
}

// pathWordRe is a word that is a path: with a slash and a dot or a line
// ("app/models/offer.rb", "spec/x_spec.rb:40"), or a file's name and line
// ("offer.rb:42"), or a line alone (":188").
var pathWordRe = regexp.MustCompile(`^(?:[\w.@+*-]*/[\w./@+*-]*(?:\.\w+|:\d+)|[\w-]+\.\w{1,5}:\d+|:\d+)$`)

// richSegs are text's runs in style base: a code span's text quiet without
// its backticks, a path quiet, and, with n options, a word that names one
// of them bold in its color.
func richSegs(text string, base lipgloss.Style, cs callStyles, n int) []seg {
	var out []seg
	for i, part := range strings.Split(text, "`") {
		switch {
		case part == "":
		case i%2 == 1 && strings.Count(text, "`") >= i+1: // inside a code span
			out = append(out, seg{part, cs.quiet})
		default:
			out = append(out, refSegs(part, base, cs, n)...)
		}
	}
	return out
}

// refSegs are text's runs (no code span in it): the words that name one of
// n options bold in its color, the paths quiet, the rest in base.
func refSegs(text string, base lipgloss.Style, cs callStyles, n int) []seg {
	var out []seg
	at := 0
	for _, m := range optionRefRe.FindAllStringSubmatchIndex(text, -1) {
		i := refIndex(text, m)
		if i < 0 || i >= n {
			continue
		}
		out = append(out, pathSegs(text[at:m[0]], base, cs)...)
		out = append(out, seg{text[m[0]:m[1]], cs.option(i)})
		at = m[1]
	}
	return append(out, pathSegs(text[at:], base, cs)...)
}

// pathSegs are text's runs with its paths quiet (pathWordRe, the
// punctuation around a word left in base).
func pathSegs(text string, base lipgloss.Style, cs callStyles) []seg {
	var out []seg
	for i, word := range strings.Split(text, " ") {
		if i > 0 {
			out = append(out, seg{" ", base})
		}
		core := strings.Trim(word, "()[],;.'\"")
		if core == "" || !pathWordRe.MatchString(core) {
			out = append(out, seg{word, base})
			continue
		}
		j := strings.Index(word, core)
		out = append(out, seg{word[:j], base}, seg{core, cs.quiet}, seg{word[j+len(core):], base})
	}
	return slices.DeleteFunc(out, func(s seg) bool { return s.text == "" })
}

// wrapSegs wraps runs of styled text to width cells at their spaces: a
// word wider than the width is broken in it, and nothing is cut.
func wrapSegs(segs []seg, width int) []cell {
	width = max(width, wrapMin)
	var words []cell
	var word cell
	for _, s := range segs {
		for i, part := range strings.Split(s.text, " ") {
			if i > 0 && len(word) > 0 {
				words, word = append(words, word), nil
			}
			if part != "" {
				word = append(word, seg{part, s.st})
			}
		}
	}
	if len(word) > 0 {
		words = append(words, word)
	}
	var out []cell
	var line cell
	lw := 0
	for _, w := range words {
		for _, piece := range breakWord(w, width) {
			pw := piece.width()
			switch {
			case lw == 0:
				line, lw = slices.Clone(piece), pw
			case lw+1+pw <= width:
				line, lw = append(append(line, seg{" ", noStyle}), piece...), lw+1+pw
			default:
				out = append(out, line)
				line, lw = slices.Clone(piece), pw
			}
		}
	}
	if lw > 0 {
		out = append(out, line)
	}
	return out
}

// breakWord is word in pieces of at most width cells: itself when it fits.
func breakWord(word cell, width int) []cell {
	if word.width() <= width {
		return []cell{word}
	}
	var out []cell
	var piece cell
	pw := 0
	for _, s := range word {
		run := ""
		for _, r := range s.text {
			rw := ansi.StringWidth(string(r))
			if pw+rw > width {
				if run != "" {
					piece = append(piece, seg{run, s.st})
				}
				out, piece, pw, run = append(out, piece), nil, 0, ""
			}
			run += string(r)
			pw += rw
		}
		if run != "" {
			piece = append(piece, seg{run, s.st})
		}
	}
	return append(out, piece)
}

// rows are cells placed at column x, a line each.
func (p *cardPainter) rows(x int, cells []cell) []string {
	out := make([]string, len(cells))
	for i, c := range cells {
		out[i] = p.line(placed{x, p.width - x, c})
	}
	return out
}

// marked are the lines of a labelled block: label (its style st) at
// column lx on the first line, cells from column x on.
func (p *cardPainter) marked(lx int, label seg, x int, cells []cell) []string {
	out := p.rows(x, cells)
	if len(out) > 0 {
		out[0] = p.line(at(lx, x-lx, label), placed{x, p.width - x, cells[0]})
	}
	return out
}

// headingLine is a section's heading at column 2 and, after it, its quiet
// words, wrapped under it.
func (p *cardPainter) headingLine(cs callStyles, heading, words string) []string {
	segs := []seg{{heading, cs.heading}}
	if words != "" {
		segs = append(segs, p.sepSeg(), seg{words, cs.quiet})
	}
	return p.rows(2, wrapSegs(segs, p.proseW(2)))
}

// the call drawn from its words

// wordsBody is a call's body drawn from its words (r): the reasons it is
// yours, each a line ("!" before one that names one of the n options), or,
// for words that name no options the card offers, those words
// (bareBody).
func (p *cardPainter) wordsBody(cs callStyles, r callReading, n int) []string {
	switch {
	case !r.authors:
		return p.bareBody(cs, r)
	case len(r.reasons) == 0:
		return nil
	}
	words := ""
	if r.noDefault {
		words = "the fixer took no default"
	}
	out := append([]string{""}, p.headingLine(cs, "WHY IT IS YOURS", words)...)
	return append(out, p.callReasonLines(cs, r.reasons, n, false)...)
}

// callReasonLines are reasons, one a line: "!" before one that names one of
// the n options, a quiet bullet before the others, each option a reason
// names bold in its color. With options in them (the fixer's words of a
// call whose options the card does not offer), a sentence that is an
// option's own (optionLeadRe) gets the bullet: it names its option, it is
// no reason about one.
func (p *cardPainter) callReasonLines(cs callStyles, reasons []string, n int, options bool) []string {
	var out []string
	for _, reason := range reasons {
		mark := seg{p.bullet(), cs.quiet}
		if namesOption(reason, n) && (!options || !optionLeadRe.MatchString(reason)) {
			mark = seg{"!", cs.warn}
		}
		out = append(out, p.marked(3, mark, 5, wrapSegs(richSegs(reason, noStyle, cs, n), p.proseW(5)))...)
	}
	return out
}

// optionLeadRe is the start of a sentence that is an option's own, not a
// reason about one: its marker, after a word that joins it to the option
// before ("Or (2) …"), or its label and its colon ("Option (b): …").
var optionLeadRe = regexp.MustCompile(`(?i)^(?:(?:or(?:\s+else)?|and|otherwise|alternatively|else),?\s+)?(?:option\s+\([a-z1-9]\):|\([a-z1-9]\))`)

// bareBody is the body of a call whose words name no options the card
// offers (an author's call the fixer wrote in a shape the parse cannot
// read, a declined finding): its words under a heading, one sentence a
// line (callReasons). For an author's call, after "The author's call", a
// sentence that names an option gets "!" and the option its color; a
// declined finding's markers are the fixer's case, never options, so they
// get neither.
func (p *cardPainter) bareBody(cs callStyles, r callReading) []string {
	if r.block == "" {
		return nil
	}
	heading, words, n := "THE FIXER'S WORDS", "", 0
	if r.authorsWords {
		heading, words, n = "THE AUTHOR'S CALL", "the fixer's words", namedOptions(r.block)
		if r.noDefault {
			words += ", no default taken"
		}
	}
	out := append([]string{""}, p.headingLine(cs, heading, words)...)
	return append(out, p.callReasonLines(cs, callReasons(r.block), n, true)...)
}

// namedOptions is how many options words name: the highest option a word
// of theirs names (optionRefRe), seven at most.
func namedOptions(words string) int {
	n := 0
	for _, m := range optionRefRe.FindAllStringSubmatchIndex(words, -1) {
		n = max(n, refIndex(words, m)+1)
	}
	return min(n, 7)
}

// bullet marks a reason, a step: "·", "-" in the ASCII glyphs.
func (p *cardPainter) bullet() string {
	if p.ascii() {
		return "-"
	}
	return "·"
}

// callOptions are the choice of a call drawn from its words: its heading,
// the words before its options (r.lead), each of the fixer's options whole
// (optionLines), a blank after each, then your own words and won't fix.
func (p *cardPainter) callOptions(cs callStyles, c QuestionCard, q CardQuestion, r callReading) []string {
	heading := "YOUR REPLY"
	if r.authors {
		heading = "THE AUTHOR'S CALL"
	}
	out := p.headingLine(cs, heading, "pick one")
	if r.lead != "" {
		out = append(out, p.rows(3, wrapSegs(richSegs(r.lead, noStyle, cs, 0), p.proseW(3)))...)
	}
	numW := len(strconv.Itoa(len(q.Options)))
	for i, o := range q.Options {
		num := seg{strconv.Itoa(i + 1), p.st.Key}
		if o.Own {
			out = append(out, p.line(at(1, 1, p.mark(i == c.Cursor)), at(3, numW, num), at(3+numW+2, p.width-5-numW, seg{o.Label, p.st.Label})))
			continue
		}
		num.st = cs.option(i)
		out = append(out, p.optionLines(cs, i, o.Label, p.mark(i == c.Cursor), num, 3+numW+2)...)
		out = append(out, "")
	}
	return out
}

// markerRe is an option's marker at the head of its words, with its label
// and colon when it has them: "(a) ", "(1) ", "Option (b): ".
var markerRe = regexp.MustCompile(`^(?:(?i:option)\s+)?\(([a-z]|[1-9])\):?\s*`)

// optionLines are option i's words (label) whole from column x on, after
// its mark and its number: its marker quiet, its name (the words to its
// first ": ", or its first sentence) bold in its color, and the rest
// after it, or, after a name that ends in ": ", its steps (the rest split
// at its commas outside parentheses and code, three or more) a line each
// under it.
func (p *cardPainter) optionLines(cs callStyles, i int, label string, mark, num seg, x int) []string {
	var head []seg
	if m := markerRe.FindString(label); m != "" {
		head, label = append(head, seg{strings.TrimSpace(m), cs.quiet}, seg{" ", noStyle}), label[len(m):]
	}
	name, rest, steps := optionName(label)
	head = append(head, seg{name, cs.option(i)})
	if len(steps) == 0 && rest != "" {
		head = append(append(head, seg{" ", noStyle}), richSegs(rest, noStyle, cs, 0)...)
	}
	cells := wrapSegs(head, p.proseW(x))
	lines := p.rows(x, cells)
	lines[0] = p.line(at(1, 1, mark), at(3, x-5, num), placed{x, p.width - x, cells[0]})
	for _, s := range steps {
		lines = append(lines, p.marked(callStepX, seg{p.bullet(), cs.quiet}, callStepX+2, wrapSegs(richSegs(s, noStyle, cs, 0), p.proseW(callStepX+2)))...)
	}
	return lines
}

// optionName splits an option's words (its marker aside) into its name and
// the rest: the words to its first ": " (the colon kept), with the rest
// split into steps when it has three or more; else to its first sentence's
// stop; else the whole is its name.
func optionName(words string) (name, rest string, steps []string) {
	ci, si := strings.Index(words, ": "), strings.Index(words, ". ")
	switch {
	case ci >= 0 && (si < 0 || ci < si):
		name, rest = words[:ci+1], words[ci+2:]
		if s := topLevelSplit(rest); len(s) >= 3 {
			steps = s
		}
		return name, rest, steps
	case si >= 0:
		return words[:si+1], words[si+2:], nil
	}
	return words, "", nil
}

// topLevelSplit splits s at its commas outside parentheses, brackets and
// code spans, each part trimmed and without a leading "and ".
func topLevelSplit(s string) []string {
	var out []string
	depth, code, at := 0, false, 0
	for i, r := range s {
		switch {
		case r == '`':
			code = !code
		case code:
		case r == '(' || r == '[':
			depth++
		case r == ')' || r == ']':
			depth = max(depth-1, 0)
		case r == ',' && depth == 0:
			out, at = append(out, s[at:i]), i+1
		}
	}
	out = append(out, s[at:])
	for i, part := range out {
		out[i] = strings.TrimPrefix(strings.TrimSpace(part), "and ")
	}
	return slices.DeleteFunc(out, func(s string) bool { return s == "" })
}

// the call drawn in parts

// detailBody is a call's body drawn from its details: the contrast, the
// people's legend and a box per option, the fixer's pick and why the call
// is yours.
func (p *cardPainter) detailBody(cs callStyles, c QuestionCard, q CardQuestion) []string {
	d := q.Detail
	out := []string{""}
	if len(d.Contrast) > 0 {
		lw := 0
		for _, l := range d.Contrast {
			lw = max(lw, ansi.StringWidth(l.Label))
		}
		x := 8 + lw + 2
		for _, l := range d.Contrast {
			for k, row := range wrapSegs(richSegs(l.Text, noStyle, cs, len(d.Options)), p.proseW(x)) {
				ps := []placed{at(6, 1, seg{p.bar(), cs.warn})}
				if k == 0 {
					ps = append(ps, at(8, lw, seg{l.Label, p.st.Label}))
				}
				out = append(out, p.line(append(ps, placed{x, p.width - x, row})...))
			}
		}
		out = append(out, "")
	}
	out = append(out, p.headingLine(cs, "WHAT EACH OPTION MEANS", peopleLegend(d.People))...)
	out = append(out, p.optionBoxes(cs, d)...)
	return append(out, p.whyLines(cs, d)...)
}

// peopleLegend is the sentence that says who the examples are about: "In
// the examples Alice is a merchant and Bob is on staff."
func peopleLegend(people []CallLine) string {
	var who []string
	for _, l := range people {
		who = append(who, l.Label+" is "+l.Text)
	}
	return "In the examples " + joinAnd(who) + "."
}

// whyLines are the fixer's pick and its reason ("why 1"), or its reason
// for none, and the reasons the call is yours ("why you"), each from
// callWhyX.
func (p *cardPainter) whyLines(cs callStyles, d *CallDetail) []string {
	var out []string // the boxes end in a blank
	n := len(d.Options)
	switch {
	case d.Pick > 0:
		out = append(out, p.marked(2, seg{p.star() + " why " + strconv.Itoa(d.Pick), cs.pick}, callWhyX,
			wrapSegs(richSegs(d.PickWhy, noStyle, cs, n), p.proseW(callWhyX)))...)
	case d.PickWhy != "":
		out = append(out, p.marked(2, seg{p.bullet() + " no pick", cs.quiet}, callWhyX,
			wrapSegs(richSegs(d.PickWhy, noStyle, cs, n), p.proseW(callWhyX)))...)
	}
	for i, why := range d.WhyYou {
		label := seg{"! why you", cs.warn}
		if i > 0 {
			label = seg{"", noStyle}
		}
		out = append(out, p.marked(2, label, callWhyX, wrapSegs(richSegs(why, noStyle, cs, n), p.proseW(callWhyX)))...)
	}
	return out
}

// star marks the fixer's pick.
func (p *cardPainter) star() string {
	if p.ascii() {
		return "*"
	}
	return "★"
}

// pickTag is the tag of the fixer's pick on the card: "★ recommended".
func (p *cardPainter) pickTag() string { return p.star() + " recommended" }

// fitTag is tag, or the star alone when tag is wider than w cells: a pane
// too narrow for "★ recommended" still marks the pick, and no line grows
// past its box or its pane.
func (p *cardPainter) fitTag(tag string, w int) string {
	if ansi.StringWidth(tag) > w {
		return p.star()
	}
	return tag
}

// fixerPickTag is the tag of the fixer's pick in the files view, which
// names whose pick it is: "★ fx-fixer's pick".
func (p *cardPainter) fixerPickTag(fixer string) string {
	return p.star() + " " + fixerName(fixer) + "'s pick"
}

// optionBoxes are d's options, a box each: two side by side on a wide
// screen where each box's head holds its title, else one under the other,
// a blank line after each row.
func (p *cardPainter) optionBoxes(cs callStyles, d *CallDetail) []string {
	per, w := 1, p.width-4
	if side := (p.width - 5) / 2; p.width >= callSideBySide && !slices.ContainsFunc(d.Options, func(o CallDetailOption) bool {
		return !p.boxHeadFits(o.Title, "", side)
	}) {
		per, w = 2, side
	}
	var out []string
	for first := 0; first < len(d.Options); first += per {
		var boxes [][]string
		for i := first; i < min(first+per, len(d.Options)); i++ {
			boxes = append(boxes, p.optionBox(cs, d, i, w))
		}
		h := 0
		for _, b := range boxes {
			h = max(h, len(b))
		}
		for k := range h {
			line := " "
			for j, b := range boxes {
				if j > 0 {
					line += "  "
				}
				row := b[len(b)-1] // the bottom edge stays last: a shorter box grows blank lines above it
				switch {
				case k < len(b)-1:
					row = b[k]
				case k < h-1:
					row = p.boxRow(cs.border(first+j), cell{}, w)
				}
				line += row
			}
			out = append(out, strings.TrimRight(line, " "))
		}
		out = append(out, "")
	}
	return out
}

// boxHeadFits reports whether a box of width w has room in its head for
// title and tag ("" for none).
func (p *cardPainter) boxHeadFits(title, tag string, w int) bool {
	room := 3 + len("1  ") + ansi.StringWidth(title) + 1 + 3
	if tag != "" {
		room += 1 + ansi.StringWidth(tag)
	}
	return room <= w
}

// optionBox is option i of d in a box w cells wide, its lines each w
// cells: its number and title in the head with the pick's tag; the tag on
// the box's first line when the head holds the title alone, and the title
// wrapped on its first lines, the tag under it, when the head holds
// neither (the star alone when the box is too narrow for the tag, fitTag);
// then what it means for each person, a blank, its effect and its change
// (size, files, specs), each after its label, or under it when the box
// leaves the text beside it less than wrapSegs' least width.
func (p *cardPainter) optionBox(cs callStyles, d *CallDetail, i, w int) []string {
	o := d.Options[i]
	bd, opt := cs.border(i), cs.option(i)
	tl, tr, hz, bl, br := "╭─ ", "╮", "─", "╰", "╯"
	if p.ascii() {
		tl, tr, hz, bl, br = "+- ", "+", "-", "+", "+"
	}
	tag := ""
	if d.Pick == i+1 {
		tag = p.pickTag()
	}
	num := strconv.Itoa(i + 1)
	var lines []string
	var inside []cell
	head := cell{{tl, bd}, {num, opt}}
	switch {
	case p.boxHeadFits(o.Title, tag, w):
		head = append(head, seg{"  " + o.Title, opt})
	case p.boxHeadFits(o.Title, "", w):
		head = append(head, seg{"  " + o.Title, opt})
		inside, tag = append(inside, cell{{p.fitTag(tag, w-4), cs.pick}}), ""
	default:
		inside = append(inside, wrapSegs([]seg{{o.Title, opt}}, w-4)...)
		if tag != "" {
			inside = append(inside, cell{{p.fitTag(tag, w-4), cs.pick}})
		}
		tag = ""
	}
	tail := cell{{hz + tr, bd}}
	if tag != "" {
		tail = cell{{" ", bd}, {tag, cs.pick}, {" " + hz + tr, bd}}
	}
	fill := w - head.width() - 1 - tail.width()
	head = append(head, seg{" " + strings.Repeat(hz, max(fill, 0)), bd})
	lines = append(lines, append(head, tail...).render(nil))
	lw := len("effect")
	for _, who := range d.People {
		lw = max(lw, ansi.StringWidth(who.Label))
	}
	lw += 2
	labelled := func(label seg, text []seg) {
		if w-4-lw < wrapMin { // too narrow beside its label: the label on a line of its own, the text under it
			inside = append(inside, cell{label})
			inside = append(inside, wrapSegs(text, w-4)...)
			return
		}
		for k, c := range wrapSegs(text, w-4-lw) {
			lead := seg{spaces(lw), noStyle}
			if k == 0 {
				lead = seg{label.text + spaces(lw-ansi.StringWidth(label.text)), label.st}
			}
			inside = append(inside, append(cell{lead}, c...))
		}
	}
	for k, who := range d.People {
		labelled(seg{who.Label, p.st.Label}, richSegs(o.Means[min(k, len(o.Means)-1)], noStyle, cs, len(d.Options)))
	}
	inside = append(inside, cell{})
	labelled(seg{"effect", cs.quiet}, richSegs(o.Effect, noStyle, cs, len(d.Options)))
	labelled(seg{"change", cs.quiet}, []seg{{o.Size, opt}, {p.g.sep + changeWords(o, p.g.sep), cs.quiet}})
	for _, c := range inside {
		lines = append(lines, p.boxRow(bd, c, w))
	}
	return append(lines, bd.Render(bl+strings.Repeat(hz, max(w-2, 0))+br))
}

// boxRow is a line of a box w cells wide: its sides in st, c padded
// between them.
func (p *cardPainter) boxRow(st lipgloss.Style, c cell, w int) string {
	side := "│"
	if p.ascii() {
		side = "|"
	}
	return st.Render(side) + " " + c.render(nil) + spaces(w-4-c.width()) + " " + st.Render(side)
}

// changeWords are an option's files and specs, sep between them: "5 files
// · 1 spec", "no file · no new spec".
func changeWords(o CallDetailOption, sep string) string {
	files := "no file"
	if n := len(o.Files); n > 0 {
		files = plural(n, "file")
	}
	specs := "no new spec"
	if o.Specs > 0 {
		specs = plural(o.Specs, "spec")
	}
	return files + sep + specs
}

// pickList is the choice of a call drawn in parts: each option's number
// and title bold in its color, the fixer's pick tagged "★ recommended",
// then your own words and won't fix, bold, their numbers in the keys'
// color; a title wraps, and the tag goes under it when it does not fit
// beside the title's one line.
func (p *cardPainter) pickList(cs callStyles, c QuestionCard, q CardQuestion) []string {
	d := q.Detail
	numW := len(strconv.Itoa(len(q.Options)))
	x := 3 + numW + 2
	var out []string
	for i, o := range q.Options {
		num, title := seg{strconv.Itoa(i + 1), p.st.Key}, seg{o.Label, p.st.Label}
		if !o.Own {
			num.st, title.st = cs.option(i), cs.option(i)
		}
		tag := ""
		if !o.Own && d.Pick == i+1 {
			tag = p.pickTag()
		}
		room := max(p.width-x-1, 12)
		beside := p.width - cardTagMargin - ansi.StringWidth(tag) - 2 - x
		if tag != "" && ansi.StringWidth(o.Label) <= beside {
			room = beside
		}
		cells := wrapSegs([]seg{title}, room)
		lines := p.rows(x, cells)
		ps := []placed{at(1, 1, p.mark(i == c.Cursor)), at(3, numW, num), {x, room, cells[0]}}
		if tag != "" && room == beside {
			ps = append(ps, rightAt(p.width-cardTagMargin, cell{{tag, cs.pick}}))
			tag = ""
		}
		lines[0] = p.line(ps...)
		out = append(out, lines...)
		if tag != "" {
			out = append(out, p.line(at(x, p.width-x, seg{p.fitTag(tag, p.width-x-1), cs.pick})))
		}
	}
	return out
}

// filesView is call cur's files view on card c (f) under head at height:
// its body (callFiles) from its scroll (c.scroll), the keys that read on
// when it does not fit, and a y/N asked meanwhile (d's) as its footer,
// never answered unseen. The window says where its body stands.
func (p *cardPainter) filesView(c QuestionCard, cur int, head []string, height int) (string, cardWindow) {
	head = slices.Clone(head)
	head[0] = p.titleLine(p.chip(hint{"esc", "back"}), seg{c.TaskKey, p.st.Accent}, seg{callWhere(c, cur), noStyle},
		seg{"replies and files", noStyle})
	body := p.callFiles(c.Questions[cur], c.Calls.Fixer)
	hints := callFilesHints()
	foot := []string{p.hintsLine(hints)}
	if c.Ask != "" {
		foot = p.askLines(c.Ask)
	}
	w := bodyWindow(len(head), len(body), len(foot), c.scroll, height)
	if c.Ask == "" && (w.start > 0 || w.below > 0) {
		foot = []string{p.hintsLine(append(hints, hint{scrollKeys, "read on"}))}
	}
	frame, _ := p.assemble(head, body, w.start, c.rule, foot, height)
	return frame, w
}

// callFiles are the body of a call's files view (f): the finding's title
// and place, then each option's number, title, size and counts, the
// fixer's pick named as fixer's (fixerPickTag), its reply whole as y posts
// it (the review of 05fdddab, P3-6: the card draws the titles, and this
// view the words a pick posts), and the files it touches, a line each (the
// path, then its line refs quiet).
func (p *cardPainter) callFiles(q CardQuestion, fixer string) []string {
	cs := newCallStyles(p.st)
	_, place := callPlace(q.Place)
	out := p.headingLine(cs, "THE FINDING", "")
	out = append(out, p.rows(5, wrapSegs([]seg{{q.Text, p.st.Label}}, p.proseW(5)))...)
	if place != "" {
		out = append(out, p.rows(5, wrapSegs([]seg{{place, cs.quiet}}, p.proseW(5)))...)
	}
	for i, o := range q.Detail.Options {
		out = append(out, "")
		head := []seg{{o.Title, cs.option(i)}, p.sepSeg(), {o.Size + p.g.sep + changeWords(o, p.g.sep), cs.quiet}}
		if q.Detail.Pick == i+1 {
			head = append(head, p.sepSeg(), seg{p.fixerPickTag(fixer), cs.pick})
		}
		out = append(out, p.marked(2, seg{strconv.Itoa(i + 1), cs.option(i)}, 5, wrapSegs(head, p.proseW(5)))...)
		if i < len(q.Options) {
			out = append(out, p.marked(5, seg{"reply", cs.quiet}, 12, wrapSegs([]seg{{optionSends(q.Options[i]), noStyle}}, p.proseW(12)))...)
		}
		if len(o.Files) == 0 {
			out = append(out, p.line(at(5, p.width-5, seg{"no files", cs.quiet})))
		}
		for _, f := range o.Files {
			segs := []seg{{f, noStyle}}
			if file, refs := fileRefs(f); refs != "" {
				segs = []seg{{file, noStyle}, {" " + refs, cs.quiet}}
			}
			out = append(out, p.rows(5, wrapSegs(segs, p.width-6))...)
		}
	}
	return out
}

// lineRefRe is a path's line ref at its end: ":142".
var lineRefRe = regexp.MustCompile(`:\d+$`)

// fileRefs splits a files line ("app/models/offer.rb:42 :58") into its path
// and its line refs (":42 :58").
func fileRefs(f string) (file, refs string) {
	file, refs, _ = strings.Cut(f, " ")
	if m := lineRefRe.FindStringIndex(file); m != nil && m[0] > 0 {
		file, refs = file[:m[0]], strings.TrimSpace(file[m[0]:]+" "+refs)
	}
	return file, refs
}

// cleanCallDetail is a copy of d with its text cleaned, for a question of
// options options: nil for nil, and for details whose options are not
// the question's own one for one (the fixer's first, then your own words
// and won't fix), or whose lines per person or pick do not fit them, so
// the card draws the call from its words instead.
func cleanCallDetail(d *CallDetail, options int) *CallDetail {
	if d == nil || len(d.Options) == 0 || len(d.Options) != options || d.Pick < 0 || d.Pick > len(d.Options) {
		return nil
	}
	out := &CallDetail{Question: cleanText(d.Question), Pick: d.Pick, PickWhy: cleanText(d.PickWhy), WhyYou: cleanAll(d.WhyYou)}
	for _, l := range d.Contrast {
		out.Contrast = append(out.Contrast, CallLine{cleanText(l.Label), cleanText(l.Text)})
	}
	for _, l := range d.People {
		out.People = append(out.People, CallLine{cleanText(l.Label), cleanText(l.Text)})
	}
	for _, o := range d.Options {
		if len(o.Means) != len(d.People) {
			return nil
		}
		out.Options = append(out.Options, CallDetailOption{Title: cleanText(o.Title), Effect: cleanText(o.Effect), Size: cleanText(o.Size),
			Means: cleanAll(o.Means), Specs: max(o.Specs, 0), Files: cleanAll(o.Files)})
	}
	return out
}

// drawnDetail is the details call question q draws, cleaned
// (cleanCallDetail): nil when it draws from its words, so no key, hint or
// mark offers parts the card does not draw. An item (CardQuestion.Item)
// has no option of its own to tie them to: its details draw whole.
func drawnDetail(q CardQuestion) *CallDetail {
	if q.Item != "" && q.Detail != nil {
		return cleanCallDetail(q.Detail, len(q.Detail.Options))
	}
	return cleanCallDetail(q.Detail, len(fixerOptions(q)))
}

// filesKey opens a call's files view and closes it (f): free on the call
// card, where f fixes nothing (home's and the task card's f).
const filesKey = "f"

// callFilesHints are the keys of a call's files view.
func callFilesHints() []hint { return []hint{{filesKey, "back to the call"}, {"esc", "back"}} }

// filesWindow is where the open call's files view stands on the screen
// now (filesView): the files keys scroll it within its lines.
func (m factoryModel) filesWindow() cardWindow {
	c, ok := m.questionCard()
	if !ok || len(c.Questions) == 0 {
		return cardWindow{}
	}
	_, w := newCardPainter(m.viewWidth(), m.st, m.g, m.now()).questionCardAt(cleanQuestionCard(c), m.viewHeight())
	return w
}
