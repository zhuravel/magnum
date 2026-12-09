package fixwork

// The options an author's call names (DECISIONS "The fixer's calls are
// cards on the factory screen", and "A call the fixer left is a call when
// the look raises it", which widened the rule): the fixer is unchanged, and
// its reason, "The author's call:" naming each option, is the only place
// the options are, so they are read from its words as data. The factory
// screen's call card offers them, and the look records a call it raised
// only when its entry offers them (LookCallOf). An option you pick is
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
// first (a) or (1). The second marker says how the options are written:
//
//   - in one sentence (inline: the second marker sits in the first
//     marker's sentence), they are read from that sentence alone, from the
//     first marker to the first "?" or ". " after it, whichever comes
//     first (a marker after it is not read): each option is its marker and
//     its text up to the next marker, without the words that join it to
//     the next one (trimOption); the last ends where the sentence does,
//     without a stop that ends the words;
//   - as sentences of their own (the second marker starts a sentence: it
//     follows ". ", "? " or "! "), each option runs over its sentences to
//     the next marker that starts a sentence, and the last one to the end
//     of the words, without the stop that ends it; a marker inside a
//     sentence is the option's text, not an option.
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
	if len(marks) > 1 && startsSentence(words, marks[1][2]-1) {
		return sentenceOptions(words, marks)
	}
	return inlineOptions(words, marks)
}

// startsSentence reports whether the marker whose "(" is at at starts a
// sentence: the words before it, without the spaces, end with a stop, a
// question mark or an exclamation mark.
func startsSentence(words string, at int) bool {
	before := strings.TrimRightFunc(words[:at], unicode.IsSpace)
	return before != "" && before != words[:at] && strings.ContainsAny(before[len(before)-1:], ".?!")
}

// markerRun are the "(" of each marker of marks (callMarkerRe's, the first
// one (a) or (1)) that take reads, each the next one; ok false for a marker
// out of order or after a gap, or more than callOptionsMax of them.
func markerRun(words string, marks [][]int, take func(at int) bool) (starts []int, ok bool) {
	next := "" // the marker that comes next; "" before the first, (a) or (1)
	for _, l := range marks {
		at := l[2] - 1
		if !take(at) {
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
	past := false
	starts, ok := markerRun(words, marks, func(at int) bool {
		past = past || at >= len(sentence) // past the sentence: not read
		return !past
	})
	if !ok || len(starts) < callOptionsMin {
		return nil
	}
	out := make([]string, len(starts))
	for k, at := range starts {
		var text string
		if k+1 < len(starts) {
			text = sentence[at:starts[k+1]]
		} else {
			text = lastOption(sentence[at:])
		}
		out[k] = trimOption(text)
	}
	return wholeOptions(out)
}

// sentenceOptions are the options of words written as sentences of their
// own (ChoiceOptions), marks its markers from the first: the first, and
// each later one that starts a sentence.
func sentenceOptions(words string, marks [][]int) []string {
	starts, ok := markerRun(words, marks, func(at int) bool { return at == marks[0][2]-1 || startsSentence(words, at) })
	if !ok || len(starts) < callOptionsMin {
		return nil
	}
	out := make([]string, len(starts))
	for k, at := range starts {
		end := len(words)
		if k+1 < len(starts) {
			end = starts[k+1]
		}
		out[k] = strings.TrimSuffix(trimOption(words[at:end]), ".")
	}
	return wholeOptions(out)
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
