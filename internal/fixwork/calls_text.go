package fixwork

// What the findings a fixer left the author ask of them, in the words a
// loop's end names them (DECISIONS "The fix loop moves into the factory";
// moved from the engine's fix_calls.go, fix_carry.go and fix_loop.go with
// the factory's settle, their first reader there). The fix skill starts
// each "## Needs you" entry's reason with "fixed in <sha>." for a finding
// the fixer fixed and pushed but did not answer, or "not fixed." for one it
// did not fix (skills/magnum-fix/SKILL.md, section 7); the files beside its
// report say whose thread the finding is in (ReadThreadOwners): the round's
// threads file lists magnum's threads as the round that posted the review
// found them, the review file that review's own comments, and the external
// file the open threads other reviewers started. A fixed finding in
// magnum's thread asks the author to reply and resolve it; one in another
// reviewer's thread asks for the reply alone, since that reviewer resolves
// it; a finding the fixer did not fix asks for the author's decision. A
// conflict of the base merge the fixer aborted asks the author to merge the
// base by hand and decide it. Each is a call with the thread's link
// (attention.FixCall), and the message names the calls one by one with the
// report last (NeedsYouText). An entry magnum cannot read so keeps the
// older words. The fixer's reasons are never read: they stay in the report.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/textx"
)

// ExternalFile is the file of the other reviewers' open items beside a
// fixer's report (the engine's fix_external.go writes it), whose threads
// ReadThreadOwners counts as another reviewer's.
const ExternalFile = "external-threads.json"

// ThreadOwners says whose the threads of the review a fix report answers
// are, from the files beside the report: magnum's threads by their first
// comments (the threads file) with where each one is (path:line), whether
// that file was read (then a thread neither in it nor of the review's own
// comments is another reviewer's), the review's own comments (Comments, the
// review file), whose threads the threads file predates, and the first
// comments of the open threads other reviewers started (the external
// file).
type ThreadOwners struct {
	magnums  map[int64]bool
	places   map[int64]string
	listed   bool
	Comments []OwnComment
	others   map[int64]bool
}

// OwnComment is a comment of the review file: a finding of magnum's review.
type OwnComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Body string `json:"body"`
}

// ReadThreadOwners reads the threads file, the review file and the
// external file in dir; a file that is missing or cannot be read says
// nothing.
func ReadThreadOwners(dir string) ThreadOwners {
	o := ThreadOwners{magnums: map[int64]bool{}, places: map[int64]string{}, others: map[int64]bool{}}
	if b, err := os.ReadFile(filepath.Join(dir, ExternalFile)); err == nil {
		var x struct {
			Threads []struct {
				CommentID int64 `json:"comment_id"`
			} `json:"threads"`
		}
		if json.Unmarshal(b, &x) == nil {
			for _, t := range x.Threads {
				o.others[t.CommentID] = true
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, pipeline.ThreadsFile)); err == nil {
		var threads []agents.ReviewThread
		if json.Unmarshal(b, &threads) == nil {
			o.listed = true
			for _, t := range threads {
				o.magnums[t.CommentID], o.places[t.CommentID] = true, t.Location
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, agents.PostReviewFile)); err == nil {
		var review struct {
			Comments []OwnComment `json:"comments"`
		}
		if json.Unmarshal(b, &review) == nil {
			o.Comments = review.Comments
		}
	}
	return o
}

// Place is where the threads file places magnum's thread whose first
// comment is id (path:line); listed is false when it does not list it.
func (o ThreadOwners) Place(id int64) (place string, listed bool) {
	place, listed = o.places[id]
	return place, listed
}

// Theirs reports whether the external file lists the thread whose first
// comment is id: another reviewer's.
func (o ThreadOwners) Theirs(id int64) bool { return o.others[id] }

// Owner says whether n's finding is in magnum's thread (magnums) and
// whether the files can tell (known): a thread the external file lists is
// another reviewer's; a thread the threads file lists, or a comment of the
// review at n's place whose priority is n's, is magnum's; any other is
// another reviewer's once the threads file was read, and unknown without
// it.
func (o ThreadOwners) Owner(n NeedsYouEntry) (magnums, known bool) {
	id, err := strconv.ParseInt(n.ID, 10, 64)
	if err == nil && o.others[id] {
		return false, true
	}
	if err == nil && o.magnums[id] {
		return true, true
	}
	if i := strings.LastIndexByte(n.Place, ':'); i > 0 {
		path, line := n.Place[:i], n.Place[i+1:]
		if slices.ContainsFunc(o.Comments, func(c OwnComment) bool {
			return c.Path == path && strconv.Itoa(c.Line) == line && (n.Priority == "" || strings.HasPrefix(c.Body, "**["+n.Priority+"]"))
		}) {
			return true, true
		}
	}
	return false, o.listed
}

// entryCall is n's call (ok false when magnum cannot read one: the entry
// does not say what the fixer did, names the description or another
// reviewer's review body or comment, which have no thread, or its thread
// cannot be placed): the thread's link on the PR's page prURL, and `magnum
// fix ref` to send a declined finding back to the fixer, or, for an
// author's call (in magnum's thread, or a product choice in another
// reviewer's), `magnum fix ref --decide` with your choice
// (attention.AuthorsCall). answered (one of magnum's threads that shows
// its answer) asks only to resolve it. A conflict of the base merge asks
// the author to merge the base on the PR's page and decide the conflict
// (attention.ConflictCall).
func entryCall(n NeedsYouEntry, o ThreadOwners, prURL, ref string, answered bool) (attention.FixCall, bool) {
	if n.Place == ConflictPlace && prURL != "" {
		return attention.ConflictCall(n.Paths, prURL), true
	}
	if !n.Asks() || prURL == "" {
		return attention.FixCall{}, false
	}
	magnums, known := o.Owner(n)
	if !known {
		return attention.FixCall{}, false
	}
	url := prURL + "#discussion_r" + n.ID
	switch {
	case magnums && answered:
		return attention.ResolveCall(n.ID, url), true
	case n.FixedIn != "":
		return attention.FixedCall(n.ID, url, n.FixedIn, magnums), true
	case n.AuthorsCall:
		return attention.AuthorsCall(n.ID, url, n.Priority, n.Place, ref, magnums), true
	}
	return attention.DeclinedCall(n.ID, url, n.Priority, n.Place, ref, magnums), true
}

// NeedsYouCalls are the calls of the entries magnum can read so, with the
// files beside report and the threads answered names by comment id (nil
// for none), and the older words for the rest ("2 more findings need your
// call (2101 P1 app/models/offer.rb:42, 1 entry magnum could not read)";
// "" when none is left).
func NeedsYouCalls(entries []string, answered map[string]bool, report, prURL, ref string) ([]attention.FixCall, string) {
	calls, left := NeedsYouCallsOf(entries, answered, report, prURL, ref)
	return calls, moreWords(left)
}

// NeedsYouCallsOf is NeedsYouCalls with the entries magnum cannot read as
// calls themselves (left), not yet in words.
func NeedsYouCallsOf(entries []string, answered map[string]bool, report, prURL, ref string) (calls []attention.FixCall, left []string) {
	owners := ReadThreadOwners(filepath.Dir(report))
	for _, entry := range entries {
		n, ok := ReadNeedsYouEntry(entry)
		if ok {
			if c, ok := entryCall(n, owners, prURL, ref, answered[n.ID]); ok {
				calls = append(calls, c)
				continue
			}
		}
		left = append(left, entry)
	}
	return calls, left
}

// moreWords are the older words of the entries left beside the calls ("2
// more findings need your call (…)"; "" for none).
func moreWords(left []string) string {
	if len(left) == 0 {
		return ""
	}
	return fmt.Sprintf("%d more %s %s your call (%s)", len(left), textx.Plural(len(left), "finding", "findings"),
		textx.Plural(len(left), "needs", "need"), strings.Join(NeedsYouNames(left), ", "))
}

// NeedsYouText says, after "fix: ", what the findings a fixer left the
// author (entries, its report's "## Needs you", with the threads it found
// answered) ask of them: a call per finding magnum can read so, the rest in
// the older words, and the report last ("details: <report>"), joined by
// "; " (attention.FixCallsText); prURL is the PR's page and ref how `magnum
// fix` names it. When magnum can read no call, the older words alone: each
// finding named (NeedsYourCall) when named, else counted ("2 findings need
// your call: <report>", the settle's; a conflict counts as one).
func NeedsYouText(entries []string, answered map[string]bool, report, prURL, ref string, named bool) string {
	calls, more := NeedsYouCalls(entries, answered, report, prURL, ref)
	switch {
	case len(calls) > 0:
		return attention.FixCallsText(calls, more, report)
	case named:
		return NeedsYourCall(entries, report)
	}
	return NeedYourCall(entries) + ": " + report
}

// NeedsYourCall says which findings the fixer left to the author and where
// its report is: "2 findings need your call (2101 P1 app/a.rb:42, 2102 P2
// app/b.rb:7): <report>". Each entry is named by its comment id, priority
// and place alone, a conflict of the base merge by its paths ("1 finding
// and 1 conflict need your call (conflict in app/a.rb, 2101 P1
// app/b.rb:3)"), a local review's finding by its local id ("local finding
// F1 P2 app/c.rb:19"); an entry magnum cannot read so is only counted ("1
// entry magnum could not read").
func NeedsYourCall(entries []string, report string) string {
	s := NeedYourCall(entries)
	if names := NeedsYouNames(entries); len(names) > 0 {
		s += " (" + strings.Join(names, ", ") + ")"
	}
	return s + ": " + report
}

// NeedYourCall counts entries as findings and conflicts of the base merge,
// with the verb: "2 findings need your call", "1 conflict needs your call",
// "1 finding and 1 conflict need your call". An entry magnum cannot read
// counts as a finding.
func NeedYourCall(entries []string) string {
	conflicts := 0
	for _, entry := range entries {
		if n, ok := ReadNeedsYouEntry(entry); ok && n.Place == ConflictPlace {
			conflicts++
		}
	}
	findings := len(entries) - conflicts
	var s string
	switch {
	case conflicts == 0:
		s = textx.Count(findings, "finding", "findings")
	case findings == 0:
		s = textx.Count(conflicts, "conflict", "conflicts")
	default:
		s = textx.Count(findings, "finding", "findings") + " and " + textx.Count(conflicts, "conflict", "conflicts")
	}
	return s + " " + textx.Plural(len(entries), "needs", "need") + " your call"
}

// NeedsYouNames names the entries by what magnum can read of them (their
// id, priority and place; a local review's finding by its local id:
// "local finding F1 P2 app/a.rb:19"), and counts the others ("1 entry
// magnum could not read").
func NeedsYouNames(entries []string) []string {
	var names []string
	other := 0
	for _, entry := range entries {
		n, ok := ReadNeedsYouEntry(entry)
		switch l, local := ReadLocalEntry(entry); {
		case ok:
			names = append(names, n.Name())
		case local:
			names = append(names, l.Name())
		default:
			other++
		}
	}
	if other > 0 {
		names = append(names, textx.Count(other, "entry", "entries")+" magnum could not read")
	}
	return names
}

// CarryOn is carried with the calls of the cycle at report (needs, the
// threads among them answered asks only to resolve, and the fixer's
// details of its author's calls, details, by comment id) after it, as the
// next cycle takes them on; carried itself when that cycle left none.
func CarryOn(carried []FixCarry, report string, needs []string, answered map[string]bool, details map[string]CallDetail) []FixCarry {
	if len(needs) == 0 {
		return carried
	}
	return append(slices.Clone(carried), FixCarry{Report: report, Details: details}.Kept(slices.Clone(needs), answered))
}

// LoopCalls are the calls of a loop's end: those carried from its earlier
// cycles (carried, oldest first), then the last cycle's entries at report
// with the threads answered names, each by NeedsYouCallsOf, with the
// entries magnum cannot read as calls (left). A call is named once, by its
// comment id: a later cycle's entry for it wins.
func LoopCalls(carried []FixCarry, entries []string, answered map[string]bool, report, prURL, ref string) ([]attention.FixCall, []string) {
	calls, left, _ := loopCalls(carried, entries, answered, report, prURL, ref)
	return calls, left
}

// loopCalls is LoopCalls with the report of the newest cycle that left one
// of the calls or entries it names (holder): an earlier cycle's when the
// last one left none of them, else report.
func loopCalls(carried []FixCarry, entries []string, answered map[string]bool, report, prURL, ref string) ([]attention.FixCall, []string,
	string) {
	if len(carried) == 0 {
		calls, left := NeedsYouCallsOf(entries, answered, report, prURL, ref)
		return calls, left, report
	}
	holder := ""
	groups := append(slices.Clone(carried), FixCarry{Report: report, NeedsYou: entries})
	seen := map[string]bool{}
	type part struct {
		calls []attention.FixCall
		left  []string
	}
	parts := make([]part, len(groups))
	for i := len(groups) - 1; i >= 0; i-- { // the newest first, so that its entry of a call wins
		g := groups[i]
		ans := g.AnsweredSet()
		if i == len(groups)-1 {
			ans = answered
		}
		calls, left := NeedsYouCallsOf(g.NeedsYou, ans, g.Report, prURL, ref)
		calls = slices.DeleteFunc(calls, func(c attention.FixCall) bool { return c.Thread != "" && seen[c.Thread] })
		left = slices.DeleteFunc(left, func(entry string) bool {
			n, ok := ReadNeedsYouEntry(entry)
			return ok && n.ID != "" && seen[n.ID]
		})
		for _, c := range calls {
			seen[c.Thread] = c.Thread != "" || seen[c.Thread]
		}
		for _, entry := range left {
			if n, ok := ReadNeedsYouEntry(entry); ok && n.ID != "" {
				seen[n.ID] = true
			}
		}
		if holder == "" && len(calls)+len(left) > 0 {
			holder = g.Report
		}
		parts[i] = part{calls: calls, left: left}
	}
	var calls []attention.FixCall
	var left []string
	for _, p := range parts {
		calls, left = append(calls, p.calls...), append(left, p.left...)
	}
	return calls, left, cmp.Or(holder, report)
}

// LoopEntry is one entry of "## Needs you" a loop's end leaves the author
// (LoopEntries): the entry, in the fixer's own words (never put in an
// event or a log), the report of the cycle whose fixer left it, beside
// which its files place its thread, and that cycle's details of its
// author's calls by comment id (nil for none).
type LoopEntry struct {
	Entry   string
	Report  string
	Details map[string]CallDetail
}

// LoopEntries are the entries of a loop's end, as LoopCalls names its
// calls: those carried from its earlier cycles (carried, oldest first),
// then the last cycle's (entries, its report at report with its details),
// each once and at the place of the newest cycle that left it, whose entry
// wins (entryKey: by comment id, a local review's finding by its whole
// name, a conflict by its paths, any other entry by its words).
func LoopEntries(carried []FixCarry, entries []string, report string, details map[string]CallDetail) []LoopEntry {
	groups := append(slices.Clone(carried), FixCarry{Report: report, NeedsYou: entries, Details: details})
	parts := make([][]LoopEntry, len(groups))
	seen := map[string]bool{}
	for i, g := range slices.Backward(groups) { // the newest first, so that its entry wins
		for _, entry := range g.NeedsYou {
			if k := entryKey(entry); !seen[k] {
				seen[k] = true
				parts[i] = append(parts[i], LoopEntry{Entry: entry, Report: g.Report, Details: g.Details})
			}
		}
	}
	return slices.Concat(parts...)
}

// entryKey is what names entry once among a loop's entries (LoopEntries):
// its comment id, a local review's finding's whole name (its local id,
// priority and place: LocalEntry.Name, as a message names it), a
// conflict's paths, else its words.
func entryKey(entry string) string {
	n, ok := ReadNeedsYouEntry(entry)
	l, local := ReadLocalEntry(entry)
	switch {
	case ok && n.Place == ConflictPlace:
		return "conflict " + strings.Join(n.Paths, ", ")
	case ok && n.Place == DescriptionPlace: // each cycle's names its own review: one description all the same
		return DescriptionPlace
	case ok && n.ID != "":
		return "id " + n.ID
	case local:
		return "local " + l.Name()
	}
	return "entry " + strings.TrimSpace(entry)
}

// LoopNeedsText is NeedsYouText over a loop's calls (LoopCalls): the
// carried ones and the last cycle's, each once, with the report of the
// newest cycle that left one of them as the details (an earlier cycle's
// when the last one left none, as the factory screen's e opens it), so the
// attention never names a report that holds none of what it asks.
func LoopNeedsText(carried []FixCarry, entries []string, answered map[string]bool, report, prURL, ref string, named bool) string {
	if len(carried) == 0 {
		return NeedsYouText(entries, answered, report, prURL, ref, named)
	}
	calls, left, holder := loopCalls(carried, entries, answered, report, prURL, ref)
	switch {
	case len(calls) > 0:
		return attention.FixCallsText(calls, moreWords(left), holder)
	case named:
		return NeedsYourCall(left, holder)
	}
	return NeedYourCall(left) + ": " + holder
}

// FixCalls are the calls of the findings the fixer of the loop st left to
// the author when it pushed (FixState.NeedsYou, kept while the loop waits
// for the re-review of its push), with those its earlier cycles left and
// the loop carries (FixState.Carried, each call once: LoopCalls), as the
// loop's end names them: the files beside each report place their threads,
// prURL is the PR's page and ref how `magnum fix` names it, and a thread
// the settle found answered (FixState.Answered) asks only for the
// resolution, as the settle's toast said: no thread is read again here.
// None for entries magnum cannot read so.
func FixCalls(st FixState, prURL, ref string) []attention.FixCall {
	calls, _ := LoopCalls(st.Carried, st.NeedsYou, st.AnsweredSet(), st.Report, prURL, ref)
	return calls
}

// WhileHeld is calls, a fix loop's calls while it runs (FixCalls), with each
// call in a thread the loop holds for you (holds: HeldThread, a reversal it
// goes on beside) saying the step it takes then, as `magnum fix --decide`'s
// refusal says it: wait for the loop's end, which asks you for it (the
// call's link); --decide takes the thread only once the loop ended, where
// the end's call names it again.
func WhileHeld(calls []attention.FixCall, holds []HeldThread) []attention.FixCall {
	out := slices.Clone(calls)
	for i, c := range out {
		j := slices.IndexFunc(holds, func(h HeldThread) bool { return strconv.FormatInt(h.CommentID, 10) == c.Thread })
		if j < 0 {
			continue
		}
		h := holds[j]
		out[i].Action = fmt.Sprintf("decide magnum's %s on %s:%d at the fix loop's end: the loop holds its thread for you beside its work; "+
			"wait for the loop's end, which asks you for it at %s", cmp.Or(h.Priority, "finding"), h.Path, h.Line, c.URL)
	}
	return out
}

// descriptionLineRe finds a review body's `Description: ✗` line: a claim of
// the PR description the review found untrue with no impact
// (skills/magnum-review/SKILL.md, section 2; eval's scorer reads the same).
var descriptionLineRe = regexp.MustCompile(`(?m)^[ \t]*(?:[-*][ \t]+)?Description:[ \t]*[✗✘❌]`)

// ReviewDescribes reports whether the review file in dir (the judge's
// agents.PostReviewFile, the file the fixer is handed) has a
// `Description: ✗` line in its body, which is the next cycle's work; false
// when it is missing or cannot be read.
func ReviewDescribes(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, agents.PostReviewFile))
	if err != nil {
		return false
	}
	var review struct {
		Body string `json:"body"`
	}
	return json.Unmarshal(b, &review) == nil && descriptionLineRe.MatchString(review.Body)
}

// EntryAnswered reports whether a thread whose answer has class (AnswerOf)
// answers what n's call asks: "Fixed in" a fix, "Won't fix" or "Not a bug"
// a decline.
func EntryAnswered(n NeedsYouEntry, class string) bool {
	switch class {
	case pipeline.ReplyFixed:
		return n.FixedIn != ""
	case pipeline.ReplyWontFix, pipeline.ReplyNotABug:
		return n.NotFixed
	}
	return false
}

// AnswerOf is the class a thread's answer carries (pipeline.ReplyFixed,
// ReplyNotABug, ReplyWontFix or ReplyOther; "" for none), from its replies
// oldest first: the latest reply that is not magnum's own, unless magnum
// replied after it with anything but an acknowledgement (a rebuttal or an
// answer argues the thread again).
func AnswerOf(replies []agents.ThreadReply) string {
	for _, r := range slices.Backward(replies) {
		switch {
		case !r.Own:
			return r.Class
		case r.Kind != postreview.ReplyAck:
			return ""
		}
	}
	return ""
}

// ThreadsFileNow reads magnum's threads from the threads file in dir, a
// re-review's, when it was written after report (the fixer's, so after its
// call). The replies that round's judge wrote to its replies file came
// after the file's read, so each is magnum's last word in its thread. ok is
// false for no dir, no file, one written before the report, or one that
// cannot be read.
func ThreadsFileNow(dir, report string) (map[int64]ThreadNow, bool) {
	if dir == "" {
		return nil, false
	}
	path := filepath.Join(dir, pipeline.ThreadsFile)
	file, err := os.Stat(path)
	if err != nil {
		return nil, false
	}
	if rep, err := os.Stat(report); err != nil || !file.ModTime().After(rep.ModTime()) {
		return nil, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var threads []agents.ReviewThread
	if json.Unmarshal(b, &threads) != nil {
		return nil, false
	}
	var judge postreview.RepliesFile
	if b, err := os.ReadFile(filepath.Join(dir, agents.PostRepliesFile)); err == nil && json.Unmarshal(b, &judge) != nil {
		judge = postreview.RepliesFile{}
	}
	out := make(map[int64]ThreadNow, len(threads))
	for _, t := range threads {
		replies := slices.Clone(t.Replies)
		for _, r := range judge.Replies {
			if r.CommentID == t.CommentID {
				replies = append(replies, agents.ThreadReply{Own: true, Kind: r.Kind})
			}
		}
		out[t.CommentID] = ThreadNow{Resolved: t.Resolved, Answer: AnswerOf(replies)}
	}
	return out, true
}

// FreshFromFile is entries, a fix report's "## Needs you" at report, as
// magnum's own threads show them in the threads file of dir, a re-review's
// written after the report (ThreadsFileNow), with the files beside report
// placing each entry's thread (ReadThreadOwners): FreshEntries' rule, and
// known, the threads found answered before, kept when the file says
// nothing. resolved counts what went (FreshNow, with no read of GitHub).
func FreshFromFile(entries []string, known map[string]bool, report, dir string) (kept []string, answered map[string]bool, resolved int) {
	kept, answered, resolved, _ = FreshNow(entries, known, report, dir, nil)
	return kept, answered, resolved
}
