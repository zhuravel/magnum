package fixwork

// The options an author's call names (DECISIONS "The fixer's calls are
// cards on the factory screen", and "A call the fixer left is a call when
// the look raises it", which widened the rule): the fixer is unchanged, and
// its reason, "The author's call:" naming each option, is the only place
// the options are, so they are read from its words as data. The factory
// screen's call card offers them, and the look records a call it raised
// only when its entry offers them, or its block does when the entry names
// none the parse can read (LookCallOf, CallDetailFor). An option you pick is
// posted as your reply word for word, so a rule that cannot be sure gives
// none, never a wrong one.

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// authorsCallWordsRe finds the fix skill's words of an author's call after
// "not fixed.", in any case and either apostrophe (AuthorsCallPattern, as
// needsYouEntryRe reads them).
var authorsCallWordsRe = regexp.MustCompile(`(?i)` + AuthorsCallPattern)

// AuthorsChoice is words after their "The author's call" and the colon or
// stop after it; "" when they have none. The words after are the fixer's
// own, apostrophes and all.
func AuthorsChoice(words string) string {
	loc := authorsCallWordsRe.FindStringIndex(words)
	if loc == nil {
		return ""
	}
	return strings.TrimLeft(words[loc[1]:], ":.; ")
}

// The bounds of an author's call's options (ChoiceOptions): at least two
// markers, at most seven, and no option past callOptionMax runes. An
// option you pick is posted as your reply, word for word, so one is never
// cut: one past the bound offers none. Options are read from the fixer's
// whole words, never from words magnum cut (a look call keeps the options
// of its whole entry: LookCall.Options), so an option that ends in "…" is
// the fixer's own.
const (
	callOptionsMin = 2
	callOptionsMax = 7
	callOptionMax  = 1000
)

// callMarkerRe finds a marker of an option, a letter or a digit in
// parentheses at the start or after a space: (a), (b)… or (1), (2)…
// (ChoiceOptions takes seven at most, and reads an eighth to refuse it).
var callMarkerRe = regexp.MustCompile(`(?:^|\s)\(([a-z]|[1-9])\)`)

// ChoiceOptions are the options words name (the words of an author's call
// after "The author's call": AuthorsChoice), as data: markers (a), (b),
// (c)… or (1), (2), (3)…, each at the start or after a space, from the
// first (a) or (1). An option's words start at its marker, or at the label
// "Option" right before it when they read "Option (b): …" at the start of
// the words or of a sentence (labelStart). The second marker says how the
// options are written:
//
//   - in one sentence (inline: the second marker sits in the first
//     marker's sentence), they are read from that sentence alone, from the
//     first marker to the first "?" or ". " after it, whichever comes
//     first (a marker after it is not read): each option is its marker and
//     its text up to the next marker, without the words that join it to
//     the next one (trimOption); the last ends where the sentence does,
//     without a stop that ends the words;
//   - as sentences of their own (the second marker starts a sentence,
//     optionStart: it follows ". ", "? " or "! ", or a joining word that
//     starts its sentence, "Or (2) …", or it reads "Option (2): …"), each
//     option runs over its sentences to the sentence of the next marker
//     that starts one, and the last one to the end of the words or to the
//     first later sentence that is the fixer's reason (remarkRe: it names
//     an option, the options together or, in the skill's words, the
//     default), without the stop that ends it; a marker inside a sentence
//     is the option's text, not an option, unless it repeats its option's
//     own marker or follows a joining word (skippedInside): then none.
//
// Either way every marker read must be the next one, two to seven of them,
// and every option whole (wholeOptions): fewer than two, a marker out of
// order or after a gap, more than seven, or an option past callOptionMax
// runes give none, never a wrong one, and your own words answer them.
func ChoiceOptions(words string) []string {
	marks := callMarkerRe.FindAllStringSubmatchIndex(words, -1)
	first := slices.IndexFunc(marks, func(l []int) bool { m := words[l[2]:l[3]]; return m == "a" || m == "1" })
	if first < 0 {
		return nil
	}
	marks = marks[first:]
	if len(marks) > 1 {
		if _, ok := optionStart(words, marks[1]); ok {
			return sentenceOptions(words, marks)
		}
	}
	return inlineOptions(words, marks)
}

// optionAt is where an option stands in its words: cut, where the option
// before it ends (the start of its sentence, when a joining word or its
// label starts the sentence), text, where its own words start (its marker,
// or its label), and mark, its marker's "(".
type optionAt struct{ cut, text, mark int }

// joinRe is a sentence's first words that join its marker to the option
// before it, at the end of the words before the marker: "Or", "Or else",
// "And", "Otherwise", "Alternatively" or "Else", a comma after them or not.
var joinRe = regexp.MustCompile(`(?i)(?:^|\s)((?:or(?:\s+else)?|and|otherwise|alternatively|else),?\s+)$`)

// labelRe is the label "Option" right before a marker, at the end of the
// words before it.
var labelRe = regexp.MustCompile(`(?i)(?:^|\s)(option\s+)$`)

// remarkRe starts a sentence that is the fixer's reason, not an option's
// words: one that names an option by its marker or number ("Option 1
// adds…", "Option (b) changes…"), the options together ("Either way",
// "Neither option", "Both options") or the default in the skill's words
// ("I took no default", "So I took no default", "No default taken"). Any
// other sentence is the option's own ("No default is set…", "Options for
// the split…"): a reason left in an option is posted with it, which the
// fixer reads, but an option's words cut off would change your reply.
var remarkRe = regexp.MustCompile(`(?i)^(?:option\s+(?:\([a-z1-9]\)|[a-g1-7]\b)|either\s+way\b|neither\s+option\b|` +
	`both\s+options\b|(?:so\s+)?i\s+took\s+no\s+default\b|no\s+default\s+taken\b)`)

// sentenceStopRe ends a sentence inside the words: a stop, a question mark
// or an exclamation mark, and the spaces after it.
var sentenceStopRe = regexp.MustCompile(`[.?!]\s+`)

// startsSentence reports whether the words from at on start a sentence:
// the words before them, without the spaces, end with a stop, a question
// mark or an exclamation mark.
func startsSentence(words string, at int) bool {
	before := strings.TrimRightFunc(words[:at], unicode.IsSpace)
	return before != "" && before != words[:at] && strings.ContainsAny(before[len(before)-1:], ".?!")
}

// labelStart is where the label of marker l (callMarkerRe's) starts:
// "Option" right before it, at the start of the words or of a sentence,
// with a colon right after the marker ("Option (b): …"); -1 for none.
func labelStart(words string, l []int) int {
	m := labelRe.FindStringSubmatchIndex(words[:l[2]-1])
	if m == nil || !strings.HasPrefix(words[l[3]:], "):") {
		return -1
	}
	if strings.TrimSpace(words[:m[2]]) != "" && !startsSentence(words, m[2]) {
		return -1
	}
	return m[2]
}

// optionStart reads marker l (callMarkerRe's) as the start of an option
// written as sentences of their own: ok when it starts a sentence, right
// after a stop, after a joining word that starts its sentence (joinRe: "Or
// (2) …"), or with its label ("Option (2): …", labelStart).
func optionStart(words string, l []int) (optionAt, bool) {
	at := l[2] - 1
	m := joinRe.FindStringSubmatchIndex(words[:at])
	switch {
	case startsSentence(words, at):
		return optionAt{at, at, at}, true
	case m != nil && startsSentence(words, m[2]):
		return optionAt{m[2], at, at}, true
	}
	if from := labelStart(words, l); from >= 0 {
		return optionAt{from, from, at}, true
	}
	return optionAt{}, false
}

// firstAt is where the first option stands, marker l: from its label when
// it has one (labelStart), else from its marker.
func firstAt(words string, l []int) optionAt {
	at := l[2] - 1
	if from := labelStart(words, l); from >= 0 {
		return optionAt{from, from, at}
	}
	return optionAt{at, at, at}
}

// markerRun are where the options of marks (callMarkerRe's, the first one
// (a) or (1)) stand: the first (firstAt), and each later marker that take
// reads, each the next one; ok false for a marker out of order or after a
// gap, or more than callOptionsMax of them.
func markerRun(words string, marks [][]int, take func(l []int) (optionAt, bool)) (starts []optionAt, ok bool) {
	next := "" // the marker that comes next; "" before the first, (a) or (1)
	for k, l := range marks {
		at, read := firstAt(words, l), true
		if k > 0 {
			at, read = take(l)
		}
		if !read {
			continue
		}
		mark := words[l[2]:l[3]]
		if next != "" && mark != next { // a gap, or one out of order: no option is sure
			return nil, false
		}
		if starts = append(starts, at); len(starts) > callOptionsMax {
			return nil, false
		}
		r, _ := utf8.DecodeRuneInString(mark)
		next = string(r + 1)
	}
	return starts, true
}

// inlineOptions are the options of words written in one sentence
// (ChoiceOptions), marks its markers from the first.
func inlineOptions(words string, marks [][]int) []string {
	sentence := optionsSentence(words, marks[0][2]-1)
	starts, ok := markerRun(words, marks, func(l []int) (optionAt, bool) {
		at := l[2] - 1
		return optionAt{at, at, at}, at < len(sentence) // past the sentence: not read
	})
	if !ok || len(starts) < callOptionsMin {
		return nil
	}
	out := make([]string, len(starts))
	for k, at := range starts {
		var text string
		if k+1 < len(starts) {
			text = sentence[at.text:starts[k+1].cut]
		} else {
			text = lastOption(sentence[at.text:])
		}
		out[k] = trimOption(text)
	}
	return wholeOptions(out)
}

// sentenceOptions are the options of words written as sentences of their
// own (ChoiceOptions), marks its markers from the first: the first, and
// each later one that starts a sentence (optionStart).
func sentenceOptions(words string, marks [][]int) []string {
	starts, ok := markerRun(words, marks, func(l []int) (optionAt, bool) { return optionStart(words, l) })
	if !ok || len(starts) < callOptionsMin {
		return nil
	}
	ends := make([]int, len(starts))
	for k := range starts {
		ends[k] = reasonAfter(words, starts[k].text)
		if k+1 < len(starts) {
			ends[k] = starts[k+1].cut
		}
	}
	if skippedInside(words, marks, starts, ends) {
		return nil
	}
	out := make([]string, len(starts))
	for k, at := range starts {
		out[k] = strings.TrimSuffix(trimOption(words[at.text:ends[k]]), ".")
	}
	return wholeOptions(out)
}

// skippedInside reports whether a marker of marks that the read skipped
// lies inside option k (starts[k] to ends[k]) as one more option would:
// its own marker again (a quote that holds a joined marker, `(1) Keep the
// text "Try again. Or (2) call us." (2) Drop the text.`, read up to its
// quote), or any marker after a joining word (a list the option runs on in
// one sentence, "Or (2) raise it to 50, or (3) drop it"). Either way no
// option is sure. A marker the option names as its text ("unlike (a)",
// "Then (c) the docs change too") is no such sign.
func skippedInside(words string, marks [][]int, starts []optionAt, ends []int) bool {
	for _, l := range marks {
		at := l[2] - 1
		if slices.ContainsFunc(starts, func(s optionAt) bool { return s.mark == at }) {
			continue
		}
		for k, s := range starts {
			if at < s.text || at >= ends[k] {
				continue
			}
			mark, own := words[l[2]:l[3]], words[s.mark+1:s.mark+2]
			if mark == own || joinRe.MatchString(words[:at]) {
				return true
			}
		}
	}
	return false
}

// reasonAfter is where the last option, whose words start at from, ends:
// at the first later sentence that is the fixer's reason (remarkRe), else
// at the end of the words.
func reasonAfter(words string, from int) int {
	for _, m := range sentenceStopRe.FindAllStringIndex(words[from:], -1) {
		if at := from + m[1]; remarkRe.MatchString(words[at:]) {
			return at
		}
	}
	return len(words)
}

// wholeOptions are options when each is whole, as your reply posts it:
// none when one is past callOptionMax runes.
func wholeOptions(options []string) []string {
	for _, o := range options {
		if utf8.RuneCountInString(o) > callOptionMax {
			return nil
		}
	}
	return options
}

// optionsSentence is words up to the end of the sentence that names the
// options, which starts at from (the first marker's "("): the first "?" or
// ". " after from, whichever comes first, else the end of the words.
func optionsSentence(words string, from int) string {
	end := len(words)
	for _, stop := range []string{"?", ". "} {
		if i := strings.Index(words[from:], stop); i >= 0 && from+i < end {
			end = from + i
		}
	}
	return words[:end]
}

// lastOption is the last option of an author's call written in one
// sentence: up to its first ". " or "?", or a stop that ends the words.
func lastOption(s string) string {
	end := len(s)
	for _, stop := range []string{". ", "?"} {
		if i := strings.Index(s, stop); i >= 0 && i < end {
			end = i
		}
	}
	return strings.TrimSuffix(strings.TrimSpace(s[:end]), ".")
}

// trimOption is an option's text without the words that join it to the
// next one: a trailing ", or", ", and", "; or", "; and", " or", " and",
// ";" or ",". An option never ends in "or" or "and" as a word of its own:
// the next marker follows them.
func trimOption(s string) string {
	s = strings.TrimSpace(s)
	for _, end := range []string{", or", ", and", "; or", "; and", " or", " and", ";", ","} {
		s = strings.TrimSpace(strings.TrimSuffix(s, end))
	}
	return s
}

// EntryOptions are the options entry, a "## Needs you" entry of a fixer's
// report, offers you: for an author's call alone (NeedsYouEntry's
// AuthorsCall: "not fixed. The author's call: …"), the options its words
// after its place name (ChoiceOptions of AuthorsChoice); none for any other
// entry, since a declined finding's reason with markers is the fixer's case
// for its decline, never your choices.
func EntryOptions(entry string) []string {
	entry = strings.TrimSpace(entry)
	n, ok := ReadNeedsYouEntry(entry)
	i := strings.Index(entry, n.Place)
	if !ok || !n.AuthorsCall || n.Place == "" || i < 0 {
		return nil
	}
	return ChoiceOptions(AuthorsChoice(entry[i+len(n.Place):]))
}
