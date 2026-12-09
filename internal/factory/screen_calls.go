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
// author's call names, parsed from those words as data
// (fixwork.ChoiceOptions), then
// your own words and won't fix. An author's call whose report has the
// fixer's details of it (fixwork.CallDetail, its "## Call details" block,
// for the same options, each title tied to its own option's words:
// fixwork.DetailFor) draws in parts (the question, the contrast, the
// people of the examples, a box per option, the fixer's pick and why the
// call is yours), and picking an option replies its title and its words
// whole (detailReply). The fixer's words, the title, the details and the
// options are the PR's data: the screen only draws them, and nothing goes
// to GitHub but the reply you picked or typed, after your y.

import (
	"cmp"
	"context"
	"encoding/json"
	"hash/fnv"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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
// the options an author's call names (Options, fixwork.ChoiceOptions),
// the fixer's details of the call (Detail, fixwork.DetailFor: nil for
// none), and when the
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
	Detail          *fixwork.CallDetail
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
// id is its thread, with that report's details of it (details), else from
// the newest entry of carried (the calls a loop carries from its earlier
// cycles) with that id and its group's details, else none. A call whose
// thread is no number is left out: no reply can name it.
func fixerCalls(msg string, asked []string, details map[string]fixwork.CallDetail, carried []fixwork.FixCarry) []FixerCall {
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
		of := details
		if !ok {
			entry, of, ok = carriedEntry(c.Thread, carried)
		}
		if ok {
			var authors bool
			call.Words, call.Options, authors = callWords(entry)
			call.Detail = callDetail(of, c.Thread, call.Words, call.Options, authors)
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
// (carried, oldest cycle first), with its group's details: the newest
// cycle's, as the loop's end names a call once by its newest entry
// (fixwork.LoopCalls).
func carriedEntry(thread string, carried []fixwork.FixCarry) (string, map[string]fixwork.CallDetail, bool) {
	for _, c := range slices.Backward(carried) {
		if e, ok := entryOf(thread, c.NeedsYou); ok {
			return e, c.Details, true
		}
	}
	return "", nil, false
}

// callDetail is the fixer's details of the call in thread among details,
// words its words, options their options and authors whether it is an
// author's call (fixwork.CallDetailFor): the details of its options, one
// for one, each title tied to its own option's words, so a reply never
// pairs one option's title with another's words; or, for an author's call
// whose words name none, its block alone when it holds its bounds and
// reads as these words' block (its count of options, a title's word in
// them), each option replying its own title and effect. nil for none, and
// the card draws the call from its words.
func callDetail(details map[string]fixwork.CallDetail, thread, words string, options []string, authors bool) *fixwork.CallDetail {
	d, ok := fixwork.CallDetailFor(details, thread, words, options, authors)
	if !ok {
		return nil
	}
	return &d
}

// callWords are the fixer's words of entry after its place, cleaned as
// fixerReport cleans an entry (fixerText, execx.Redact) and cut at
// fixCallMax runes, whether it is an author's call
// (fixwork.NeedsYouEntry.AuthorsCall), and, for an author's call alone,
// the options its words after "The author's call" name
// (fixwork.ChoiceOptions of fixwork.AuthorsChoice): a declined finding's
// reason is the fixer's case for its decline, whose markers are no
// choices.
func callWords(entry string) (words string, options []string, authors bool) {
	entry = strings.TrimSpace(entry)
	n, ok := fixwork.ReadNeedsYouEntry(entry)
	i := strings.Index(entry, n.Place)
	if !ok || n.Place == "" || i < 0 {
		return "", nil, false
	}
	clean := strings.TrimSpace(execx.Redact(fixerText(strings.TrimLeft(entry[i+len(n.Place):], ": "))))
	if n.AuthorsCall {
		options = fixwork.ChoiceOptions(fixwork.AuthorsChoice(clean))
	}
	return textx.Clip(clean, fixCallMax), options, n.AuthorsCall
}

// magnumLookCalls are the calls the look's raise names on pr (magnum's open
// ledger, fix_seen: fixwork.Ledger.RaisedCalls) while that raise is its
// attention, of kind; none when the ledger is not there or does not read.
func magnumLookCalls(ctx context.Context, st *store.Store, pr store.PR, kind string) []fixwork.LookCall {
	raw, ok, err := st.GetKV(ctx, fixRecordKey(pr.ID, "fix_seen"))
	if err != nil || !ok {
		return nil
	}
	var l fixwork.Ledger
	if json.Unmarshal([]byte(raw), &l) != nil {
		return nil
	}
	return l.RaisedCalls(pr, kind)
}

// fillLookCalls fills v, whose attention is the look's raise (it names no
// report and no call of its own), with the calls that raise names (calls:
// fixwork.Ledger.RaisedCalls of the ledger that raised it, magnum's or the
// factory's; DECISIONS "A call the fixer left is a call when the look
// raises it"): a call of magnum's thread each, with its priority and place,
// the fixer's words of its entry (callWords), the options its record keeps
// (fixwork.LookCall.Offers: read from the whole entry) and At the call's
// time (the card asks when the newest was left), titled as any call
// (callTitles); FixNeeds the entries as the row shows them, and FixReport
// the newest call's report, which e opens and whose name is the card's
// fixer, when it lies under magnum's reviews directory. With no such
// report, or no call, v is left as it is: no card. Calls v has already
// (those of a fix loop held for you, which the raise names after its
// items: fillOwnedFixer) stay, before the look's, each thread once, and so
// do their entries and report.
func (m *magnumRegistry) fillLookCalls(ctx context.Context, st *store.Store, v *PRState, calls []fixwork.LookCall) {
	var out []FixerCall
	var needs []string
	var newest fixwork.LookCall
	for _, c := range calls {
		n, ok := fixwork.ReadNeedsYouEntry(c.Entry)
		if !ok {
			continue
		}
		words, _, authors := callWords(c.Entry)
		options := c.Offers() // read from its whole entry, before the record's cut
		call := FixerCall{Thread: c.Thread, URL: c.URL, Priority: n.Priority, Place: n.Place, Magnums: true, Words: words,
			Options: options, At: c.At}
		if c.Detail != nil {
			call.Detail = callDetail(map[string]fixwork.CallDetail{n.ID: *c.Detail}, n.ID, words, options, authors)
		}
		out = append(out, call)
		needs = append(needs, textx.Clip(execx.Redact(fixerText(c.Entry)), fixNeedMax))
		if newest.Report == "" || c.At.After(newest.At) {
			newest = c
		}
	}
	rel, err := filepath.Rel(m.l.Reviews(), newest.Report)
	if len(out) == 0 || err != nil || !filepath.IsLocal(rel) {
		return
	}
	for i, c := range out {
		if !slices.ContainsFunc(v.Calls, func(x FixerCall) bool { return x.Thread == c.Thread }) {
			v.Calls, v.FixNeeds = append(v.Calls, c), append(v.FixNeeds, needs[i])
		}
	}
	v.FixReport = cmp.Or(v.FixReport, newest.Report)
	callTitles(ctx, st, v.ID, v.Calls)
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
// options, then your own words and won't fix with your reason; a call
// with the fixer's details has them, each of its options labelled by its
// title and answered by detailReply, or, drawn from its block alone, by
// its title and its effect, fixwork.CallOption.Reply), asked when the
// fixer left the newest of them (callsLeft; never magnum's row's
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
		q.Detail = cardDetail(call.Detail)
		for i, o := range call.Options {
			opt := tui.CardOption{Label: o}
			if q.Detail != nil {
				opt = tui.CardOption{Label: q.Detail.Options[i].Title, Send: detailReply(q.Detail.Options[i].Title, o)}
			}
			q.Options = append(q.Options, opt)
		}
		if len(call.Options) == 0 && call.Detail != nil { // the block alone: each option replies its title and effect
			for _, o := range call.Detail.Options {
				q.Options = append(q.Options, tui.CardOption{Label: o.Title, Send: o.Reply()})
			}
		}
		q.Options = append(q.Options, tui.CardOption{Label: callOwnAnswer, Own: true},
			tui.CardOption{Label: callWontFix, Own: true, Lead: callWontLead})
		c.Questions = append(c.Questions, q)
	}
	return c
}

// detailReply is the reply of an option of a call drawn in parts: its
// title, then its words whole (the option as the fixer's entry names it),
// so the fixer's next run builds it from your decision as it builds an
// option picked by its words.
func detailReply(title, words string) string { return title + ": " + words }

// cardDetail is d, the fixer's details of a call, as the card draws them;
// nil for none.
func cardDetail(d *fixwork.CallDetail) *tui.CallDetail {
	if d == nil {
		return nil
	}
	out := &tui.CallDetail{Question: d.Question, Pick: d.Pick, PickWhy: d.PickWhy, WhyYou: slices.Clone(d.WhyYou)}
	for _, c := range d.Contrast {
		out.Contrast = append(out.Contrast, tui.CallLine{Label: c.Label, Text: c.Text})
	}
	for _, p := range d.People {
		out.People = append(out.People, tui.CallLine{Label: p.Name, Text: p.Role})
	}
	for _, o := range d.Options {
		out.Options = append(out.Options, tui.CallDetailOption{Title: o.Title, Effect: o.Effect, Size: o.Size,
			Means: slices.Clone(o.Means), Specs: o.Specs, Files: slices.Clone(o.Files)})
	}
	return out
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
// its calls' threads in order of their ids, and each call's options and
// their titles (its details'), with their effects for a call drawn from
// its block alone, so the screen drops a reply to a call that changed (a
// new head, a call gone or new, options parsed anew, a title or an effect
// its reply names written anew) rather than send it.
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
		if c.Detail != nil {
			for _, o := range c.Detail.Options {
				h.Write([]byte{2})
				h.Write([]byte(o.Title))
				if len(c.Options) == 0 { // the block alone: its reply names the effect too
					h.Write([]byte{3})
					h.Write([]byte(o.Effect))
				}
			}
		}
	}
	return int(h.Sum32())
}
