package factory

// The fixer's calls as cards (DECISIONS "The fixer's calls are cards on
// the factory screen"). A fix attention names each call the fixer left you
// (attention.Explain's NeedsYou); the decision calls among them
// (attention.DecisionCall: a finding it declined, an author's call) are
// yours to answer with a reply in their threads, which `magnum fix
// --decide` posts as you. The screen draws each one as a question of a
// tui.QuestionCard on the PR's row (callCard): the finding's title, the
// fixer's words about it from its report's "## Needs you" entry of the
// same thread (the last report's, else, on a PR the factory fixes, the
// entry its loop carries from an earlier cycle), and the options an
// author's call names, parsed from those words as data (callOptions), then
// your own words and won't fix. The fixer's words, the title and the
// options are the PR's data: the screen only draws them, and nothing goes
// to GitHub but the reply you picked or typed, after your y.

import (
	"cmp"
	"context"
	"hash/fnv"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
)

// FixerCall is a decision call the fixer of a PR left you, as the factory
// screen's call card draws it: its thread (the id of the thread's first
// comment) and the thread's link, the finding's priority ("P2"; "" for
// none) and place (path:line), whether the thread is magnum's (else
// another reviewer's), the finding's title (Title: magnum's posted
// finding's, else words of the screen's own), the fixer's words about it
// after its place (Words: control characters as spaces, token-shaped text
// masked, cut at fixCallMax runes; "" when no report names its thread),
// the options an author's call names (Options, callOptions), and when the
// fixer left it (At: magnum's record of its calls, pr.<id>.fix_calls, on a
// PR magnum fixes; the factory's raise of them, its loop's
// Attention.At, on one the factory fixes; zero when neither says). All of
// it but the thread is data the screen only draws.
type FixerCall struct {
	Thread          int64
	URL             string
	Priority, Place string
	Magnums         bool
	Title, Words    string
	Options         []string
	At              time.Time
}

// callActionRe reads whose a decision call's thread is, the finding's
// priority ("finding" for none) and its place from the call's sentence
// (attention.DeclinedCall, AuthorsCall).
var callActionRe = regexp.MustCompile(`^decide (magnum's|another reviewer's|a human's) (P[0-3]|finding) on ([A-Za-z0-9._/@+-]+:\d{1,9}): `)

// fixerCalls are the decision calls of msg, a fix job's message
// (attention.Explain's NeedsYou for which attention.DecisionCall holds, in
// its order), each with the fixer's words from the entry of asked (the
// last report's "## Needs you" entries msg still asks for) whose comment
// id is its thread, else from the newest entry of carried (the calls a
// loop carries from its earlier cycles) with that id, else none. A call
// whose thread is no number is left out: no reply can name it.
func fixerCalls(msg string, asked []string, carried []fixwork.FixCarry) []FixerCall {
	var out []FixerCall
	for _, c := range attention.Explain(attention.KindFix, msg, "").NeedsYou {
		if !attention.DecisionCall(c) {
			continue
		}
		id, err := strconv.ParseInt(c.Thread, 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		call := FixerCall{Thread: id, URL: c.URL}
		if m := callActionRe.FindStringSubmatch(c.Action); m != nil {
			call.Magnums, call.Place = m[1] == "magnum's", m[3]
			if m[2] != "finding" {
				call.Priority = m[2]
			}
		}
		entry, ok := entryOf(c.Thread, asked)
		if !ok {
			entry, ok = carriedEntry(c.Thread, carried)
		}
		if ok {
			call.Words, call.Options = callWords(entry)
		}
		out = append(out, call)
	}
	return out
}

// entryOf is the entry of entries whose comment id is thread.
func entryOf(thread string, entries []string) (string, bool) {
	i := slices.IndexFunc(entries, func(e string) bool {
		n, ok := fixwork.ReadNeedsYouEntry(e)
		return ok && n.ID == thread
	})
	if i < 0 {
		return "", false
	}
	return entries[i], true
}

// carriedEntry is the entry of thread among the calls a loop carries
// (carried, oldest cycle first): the newest cycle's, as the loop's end
// names a call once by its newest entry (fixwork.LoopCalls).
func carriedEntry(thread string, carried []fixwork.FixCarry) (string, bool) {
	for _, c := range slices.Backward(carried) {
		if e, ok := entryOf(thread, c.NeedsYou); ok {
			return e, true
		}
	}
	return "", false
}

// callWords are the fixer's words of entry after its place, cleaned as
// fixerReport cleans an entry (fixerText, execx.Redact) and cut at
// fixCallMax runes, and, for an author's call alone
// (fixwork.NeedsYouEntry.AuthorsCall), the options its words after "The
// author's call" name (callOptions): a declined finding's reason is the
// fixer's case for its decline, whose markers are no choices.
func callWords(entry string) (words string, options []string) {
	entry = strings.TrimSpace(entry)
	n, ok := fixwork.ReadNeedsYouEntry(entry)
	i := strings.Index(entry, n.Place)
	if !ok || n.Place == "" || i < 0 {
		return "", nil
	}
	clean := strings.TrimSpace(execx.Redact(fixerText(strings.TrimLeft(entry[i+len(n.Place):], ": "))))
	if n.AuthorsCall {
		options = callOptions(authorsChoice(clean))
	}
	return textx.Clip(clean, fixCallMax), options
}

// authorsCallWords start the fix skill's words of an author's call after
// "not fixed." (fixwork's needsYouEntryRe reads them in any case).
const authorsCallWords = "the author's call"

// authorsChoice is words after their "The author's call" and the colon or
// stop after it; "" when they have none.
func authorsChoice(words string) string {
	i := strings.Index(strings.ToLower(words), authorsCallWords)
	if i < 0 {
		return ""
	}
	return strings.TrimLeft(words[i+len(authorsCallWords):], ":.; ")
}

// The bounds of an author's call's options (callOptions): at least two
// markers, at most seven, each option cut at callOptionMax runes.
const (
	callOptionsMin = 2
	callOptionsMax = 7
	callOptionMax  = 200
)

// callMarkerRe finds a marker of an option, a letter or a digit in
// parentheses at the start or after a space: (a), (b)… or (1), (2)…
// (callOptions takes seven at most, and reads an eighth to refuse it).
var callMarkerRe = regexp.MustCompile(`(?:^|\s)\(([a-z]|[1-9])\)`)

// callOptions are the options words name, as data (the fixer is unchanged:
// its reason, "The author's call:" naming each option, is the only place
// they are), read from the one sentence that names them (optionsSentence:
// from the first (a) or (1) to the first "?" or ". " after it, whichever
// comes first; a marker after it is not read): markers (a), (b), (c)… or
// (1), (2), (3)…, each at the start or after a space, every one in the
// sentence the next one, two to seven of them; each option is its marker
// and its text up to the next marker, without a trailing ", or", ", and",
// ";" or ","; the last ends where the sentence does (without a stop that
// ends the words), and each is cut at callOptionMax runes. Fewer than two
// markers, a marker out of order or after a gap, or more than seven give
// none, never a wrong one: options in sentences of their own ("(a) X.
// (b) Y. Which?") give none too, and your own words answer them.
func callOptions(words string) []string {
	marks := callMarkerRe.FindAllStringSubmatchIndex(words, -1)
	first := slices.IndexFunc(marks, func(l []int) bool { m := words[l[2]:l[3]]; return m == "a" || m == "1" })
	if first < 0 {
		return nil
	}
	sentence := optionsSentence(words, marks[first][2]-1)
	var starts []int // where each marker's "(" is
	next := ""       // the marker that comes next; "" before the first, (a) or (1)
	for _, l := range marks[first:] {
		if l[2]-1 >= len(sentence) { // past the sentence: not read
			break
		}
		mark := words[l[2]:l[3]]
		if next != "" && mark != next { // a gap, or one out of order: no option is sure
			return nil
		}
		if starts = append(starts, l[2]-1); len(starts) > callOptionsMax {
			return nil
		}
		r, _ := utf8.DecodeRuneInString(mark)
		next = string(r + 1)
	}
	if len(starts) < callOptionsMin {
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
		out[k] = textx.Clip(trimOption(text), callOptionMax)
	}
	return out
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

// lastOption is the last option of an author's call: up to its first ". "
// or "?", or a stop that ends the words.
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
// next one: a trailing ", or", ", and", ";" or ",".
func trimOption(s string) string {
	s = strings.TrimSpace(s)
	for _, end := range []string{", or", ", and", ";", ","} {
		s = strings.TrimSpace(strings.TrimSuffix(s, end))
	}
	return s
}

// callTitles fills the title of each of calls, the question its card asks:
// for one in magnum's thread, the title of a finding magnum posted on the
// PR (prID in st) at the call's path, line and priority, the newest round's
// first (store.FindingsByPR lists them oldest first); else "magnum's P2 at
// <path:line>", and "another reviewer's thread at <path:line>" for another
// reviewer's thread. A read that fails gives the screen's own words: the
// screen is a reader, and the card stays.
func callTitles(ctx context.Context, st *store.Store, prID int64, calls []FixerCall) {
	var findings []store.Finding
	if st != nil && slices.ContainsFunc(calls, func(c FixerCall) bool { return c.Magnums }) {
		findings, _ = st.FindingsByPR(ctx, prID)
	}
	for i := range calls {
		c := &calls[i]
		if !c.Magnums {
			c.Title = "another reviewer's thread at " + c.Place
			continue
		}
		c.Title = "magnum's " + strings.TrimSpace(c.Priority+" at "+c.Place)
		if c.Priority == "" {
			c.Title = "magnum's finding at " + c.Place
		}
		for _, f := range slices.Backward(findings) {
			if f.Verdict == store.FindingPosted && f.Title != "" && f.Path+":"+strconv.Itoa(f.Line) == c.Place &&
				strings.EqualFold(f.Severity, c.Priority) {
				c.Title = textx.Clip(execx.Redact(fixerText(f.Title)), fixNeedMax)
				break
			}
		}
	}
}

// The words of a call card (QuestionCard.Calls): your own reply, and won't
// fix with your reason, after the fixer's options.
const (
	callOwnAnswer = "Type your own answer"
	callWontFix   = "Won't fix (say why)"
	callWontLead  = "Won't fix: "
)

// callCard is the call card of PR st's calls (PRState.Calls), whose fixer
// is fixer (its report's name): a question per call, in the attention's
// order (the finding's title, the fixer's words after its name, its
// options, then your own words and won't fix with your reason), asked when
// the fixer left the newest of them (callsLeft; never magnum's row's
// updated_at, which any change to the row moves), its revision bound to
// the PR's head, the calls' threads and their options (callRevision). The
// caller names the card (TaskKey); nil without calls.
func callCard(st PRState, fixer string) *tui.QuestionCard {
	if len(st.Calls) == 0 {
		return nil
	}
	c := &tui.QuestionCard{Title: st.Title, Asked: callsLeft(st.Calls), Revision: callRevision(st.Head, st.Calls),
		Calls: &tui.CardCalls{Ref: st.Ref.Repo + "#" + strconv.Itoa(st.Ref.Number), Fixer: fixer}}
	for _, call := range st.Calls {
		q := tui.CardQuestion{Text: call.Title, Thread: call.Thread, URL: call.URL, Recommended: -1,
			Place: strings.TrimSpace(call.Priority + " " + call.Place)}
		if call.Words != "" {
			q.Context = fixer + ": " + call.Words
		}
		for _, o := range call.Options {
			q.Options = append(q.Options, tui.CardOption{Label: o})
		}
		q.Options = append(q.Options, tui.CardOption{Label: callOwnAnswer, Own: true},
			tui.CardOption{Label: callWontFix, Own: true, Lead: callWontLead})
		c.Questions = append(c.Questions, q)
	}
	return c
}

// dateCalls dates each of calls by its thread in times (magnum's record of
// when the fixer made the calls it asks you to decide, magnumCallTimes); a
// call times does not name stays undated.
func dateCalls(calls []FixerCall, times map[string]time.Time) {
	for i := range calls {
		calls[i].At = times[strconv.FormatInt(calls[i].Thread, 10)]
	}
}

// callsLeft is when the fixer left the newest of calls (FixerCall.At);
// zero when none of them says, and the card's facts then name no time.
func callsLeft(calls []FixerCall) time.Time {
	var at time.Time
	for _, c := range calls {
		if c.At.After(at) {
			at = c.At
		}
	}
	return at
}

// callRevision is the revision of a call card: an fnv-32a of the PR's head,
// its calls' threads in order of their ids, and each call's options, so
// the screen drops a reply to a call that changed (a new head, a call gone
// or new, options parsed anew) rather than send it.
func callRevision(head string, calls []FixerCall) int {
	sorted := slices.Clone(calls)
	slices.SortFunc(sorted, func(a, b FixerCall) int { return cmp.Compare(a.Thread, b.Thread) })
	h := fnv.New32a()
	h.Write([]byte(head))
	for _, c := range sorted {
		h.Write([]byte{0})
		h.Write([]byte(strconv.FormatInt(c.Thread, 10)))
		for _, o := range c.Options {
			h.Write([]byte{1})
			h.Write([]byte(o))
		}
	}
	return int(h.Sum32())
}
