package factory

// The defaults a fixer takes on the author's calls (DECISIONS "The fixer
// takes the safer option of an author's call and goes on, and a
// colleague's change request gets one answer and a new review request";
// the operator's decision of 2026-11-19, "do as recommended"). The
// factory's fix prompt lets the fixer take the clearly smaller and safer
// option of a call by default (agents.FixPromptInput.TakeDefaults; the fix
// skill's section 4, step 7): it builds that option, replies in the
// finding's thread how you pick the other one, and lists the call under
// "## Defaults taken", never under "## Needs you". magnum's own fix job
// (internal/engine) names no default, and its fixers leave every call to
// you as before.
//
//   - The settle takes each default whose thread the turn's files or the
//     settle's one read of the PR's threads place: an author's call in
//     magnum's thread (its comment ends with the author's call) or another
//     reviewer's thread the fixer was handed, never a thread the loop holds
//     (a reversal, fix_reversal.go). It holds nothing: it is no call of the
//     loop's (Calls, Carried, NeedsYou), and the loop goes on and ends as
//     its other work says. An entry the settle cannot place holds as a
//     Needs you entry does, as an optional call's does, but for one on a
//     finding of the factory's local review (F1 P2 app/a.rb:19: the round a
//     held turn handed the fixer), which no thread carries: it holds
//     nothing either (the operator's decision of 2026-12-09), the loop
//     records it apart (fixLoop.LocalDefaults), and the settle's and the
//     end's words name it with the fixer's report, which says the other
//     option, so that you can reverse it.
//   - The loop records it (fixLoop.Defaults, carried by the next loop as
//     the optional calls are), with when the settle took it: your own word
//     in its thread after that is a decision on it (fixerCalls), so `magnum
//     fix --decide` takes its thread once the loop ended and the next fixer
//     builds your choice. While the loop runs, --decide on it is refused
//     with nothing posted, as on a thread the loop holds: a gh fixer at work
//     would take your reply for its own word (fixBusy).
//   - magnum's re-review reads the default's reply as the author's side's
//     answer to the finding: `Won't fix: default taken: …` is a reasoned
//     decline, which its judge honours unless it proves the reason wrong,
//     and `Fixed in <sha7>: … Default taken: …` a fix it checks. A
//     defaulted finding the re-review keeps open is counted out of the
//     review's open findings at its priority, in the one place where the
//     reversals are counted out of its new ones (reviewLeftOf): it is no
//     work for a next cycle, and a change request made only for such
//     findings starts none. The review is the posted round's (its id in the
//     round's end and magnum's summary, neither 0), and it keeps the
//     default open by its thread (defaultTiesOf): magnum's word in the
//     thread, after the default, that it stays open (the judge's rebuttal
//     of a decline it does not honour), or the thread's link in the
//     review's body where the body says it is still open: on a line, or
//     under a heading, that says "still open", "remain open" or "remains
//     open" and no other outcome (threadsSaid). Its skill links an earlier
//     finding "still open despite a new reply or commit" (a default always
//     has the fixer's new reply), and links the fixed and answered ones
//     too, far more often; an unchanged open one is only counted, with a
//     link to the previous review, and stays real work. A default linked as
//     answered, fixed or honoured is not counted out. The review's result
//     records no thread of an earlier finding (previous_findings counts
//     them by priority alone), so the body is the record: magnum's own
//     review on GitHub, matched by that id and posted by one of magnum's
//     logins. When the review keeps findings open at a default's priority
//     that no tie reads (no such review, no body, a read that fails, or a
//     link whose words cannot be told: none, a negation, a mix, two
//     places, another thread linked beside it on a still-open line), the
//     loop guesses neither way: it counts none out, starts no cycle on
//     them, and ends needing you, saying so (unmatchedWords).
//   - The loop's settle says what it took (fix.defaults), and every end of
//     a loop that has defaults lists them as information, with their links
//     and how you pick the other option; `magnum status` and the factory
//     screen list them with their threads.

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// takenDefaults are the defaults a settle took from the fixer's "## Defaults
// taken": in threads (threads), on the local review's findings (local), and
// the words of the entries of local findings that hold as your call (held:
// why the factory could not prove them, as fix.defaults says them).
type takenDefaults struct {
	threads []fixwork.DefaultCall
	local   []fixwork.LocalDefault
	held    []string
}

// settleDefaults is needs, the fixer's "## Needs you", with the entries of
// its "## Defaults taken" (entries) that are no default, and the defaults
// the others are (the file's doc). An entry of a local finding (F1 P2
// app/a.rb:19, no thread) holds nothing when the round the cycle handed the
// fixer proves it (localDefaultOf; the operator's decision of 2026-12-09);
// one the round does not prove, any other entry that is not a thread's at a
// place, one in a thread loop l holds, and one whose thread the turn's files
// and read (the settle's one read of the PR's threads) do not place as an
// author's call of magnum's or another reviewer's item the fixer was handed
// hold as a Needs you entry does.
func (e *Engine) settleDefaults(ctx context.Context, w registry.PRWork, t fixerTurn, entries, needs []string, l fixLoop, prURL string,
	read func() ([]github.Thread, error)) ([]string, takenDefaults) {
	var taken takenDefaults
	if len(entries) == 0 {
		return needs, taken
	}
	dir := filepath.Dir(t.Report)
	owners := fixwork.ReadThreadOwners(dir)
	for _, entry := range entries {
		if f, ok := fixwork.ReadLocalEntry(entry); ok {
			if why := e.localDefaultOf(w, t, f); why != "" {
				needs = append(needs, entry)
				taken.held = append(taken.held, fmt.Sprintf("the default on %s holds as your call: %s", f.Name(), why))
				continue
			}
			taken.local = append(taken.local, fixwork.LocalDefault{ID: f.ID, Priority: f.Priority, Place: f.Place, Report: t.Report,
				At: e.now().UTC()})
			continue
		}
		n, id, ok := fixwork.DefaultEntry(entry)
		held := slices.ContainsFunc(l.Holds, func(h fixwork.HeldThread) bool { return h.CommentID == id })
		if !ok || prURL == "" || held || !e.defaultPlaced(ctx, w, owners, n, id, read) {
			needs = append(needs, entry)
			continue
		}
		taken.threads = append(taken.threads, fixwork.DefaultCall{Thread: id, URL: prURL + "#discussion_r" + n.ID, Priority: n.Priority,
			Place: n.Place, At: e.now().UTC()})
	}
	return needs, taken
}

// localDefaultOf is why f, an entry of a local finding under the "##
// Defaults taken" of PR work w's turn t, is no default the factory can
// prove ("" for one it proves), as defaultPlaced proves a thread's (a
// person's decision never closes on the fixer's word alone): a round of the
// local review that the turn's cycle handed its fixer (t.Local's rounds
// marked Handed, each review-<n>.json in w's folder) has a finding of f's
// id at f's place and priority whose body leaves the choice to the author
// (fixwork.HasAuthorsCall). Only one round per cycle is handed today
// (fixLocalRounds = 2: the second round's findings go to no fixer turn),
// but the walk serves a larger cap. Each round numbers its findings from
// F1, so the handed rounds are read the newest first. The newest whose
// finding of f's id is at f's place decides, so a non-call there is never
// passed over to an older round's call at the same line. A round whose
// file does not read, or whose finding of f's id is elsewhere, says why and
// lets an older round decide; with none of them, no round handed f's id.
func (e *Engine) localDefaultOf(w registry.PRWork, t fixerTurn, f fixwork.LocalEntry) string {
	if t.Local == nil || !slices.ContainsFunc(t.Local.Rounds, func(p localPass) bool { return p.Handed }) {
		return "this cycle's local review handed the fixer no finding"
	}
	why := ""
	for _, p := range slices.Backward(t.Local.Rounds) {
		if !p.Handed {
			continue
		}
		name := reviewFile(p.N)
		rf, ok, err := readReviewFile(e.workDir(w), p.N)
		if err != nil || !ok {
			why = cmp.Or(why, name+" does not read")
			continue
		}
		i := slices.IndexFunc(rf.Findings, func(it ReviewItem) bool { return it.ID == f.ID })
		if i < 0 {
			continue
		}
		it := rf.Findings[i]
		switch place := it.Path + ":" + strconv.Itoa(it.Line); {
		case place != f.Place:
			why = cmp.Or(why, fmt.Sprintf("%s of %s is %s", f.ID, name, strings.TrimSpace(it.Severity+" "+place)))
		case it.Severity != f.Priority:
			return fmt.Sprintf("%s of %s is %s", f.ID, name, strings.TrimSpace(it.Severity+" "+place))
		case !fixwork.HasAuthorsCall(it.Body):
			return fmt.Sprintf("%s of %s is no author's call", f.ID, name)
		default:
			return ""
		}
	}
	return cmp.Or(why, "no local round of this cycle handed "+f.ID)
}

// defaultPlaced reports whether n, a default the fixer took in thread id,
// is in a thread it could take one in: another reviewer's that the turn's
// external file handed it (owners.Theirs), or magnum's whose finding at n's
// place and priority ends with the author's call, as the review file
// beside the report shows it, else as GitHub's first comment of the thread
// shows it on read (one of magnum's logins started it).
func (e *Engine) defaultPlaced(ctx context.Context, w registry.PRWork, owners fixwork.ThreadOwners, n fixwork.NeedsYouEntry, id int64,
	read func() ([]github.Thread, error)) bool {
	if owners.Theirs(id) {
		return n.Priority == ""
	}
	at, listed := owners.Place(id)
	i := strings.LastIndexByte(n.Place, ':')
	if i <= 0 || n.Priority == "" || listed && at != n.Place {
		return false
	}
	path, line := n.Place[:i], n.Place[i+1:]
	if slices.ContainsFunc(owners.Comments, func(c fixwork.OwnComment) bool {
		return c.Path == path && strconv.Itoa(c.Line) == line && fixwork.CallBody(c.Body, n.Priority)
	}) {
		return true
	}
	threads, err := read()
	if err != nil {
		return false
	}
	own := e.magnumLogins(w, e.turnPR(ctx, w))
	return slices.ContainsFunc(threads, func(t github.Thread) bool {
		all := t.AllComments()
		if len(all) == 0 || all[0].ID != id {
			return false
		}
		root := github.Account(all[0].AuthorLogin, all[0].AuthorType)
		return slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, root) }) && fixwork.CallBody(all[0].Body, n.Priority)
	})
}

// builtDefaults is calls without those whose thread the turn's external
// file x handed its fixer as your decision (x.AllDecisions): the fixer
// builds your choice there, or gives it back to you (decisionsLeft).
func builtDefaults(calls []fixwork.DefaultCall, x fixwork.ExternalItems) []fixwork.DefaultCall {
	decided := x.AllDecisions()
	if len(calls) == 0 || len(decided) == 0 {
		return calls
	}
	return slices.DeleteFunc(slices.Clone(calls), func(c fixwork.DefaultCall) bool {
		return slices.ContainsFunc(decided, func(t fixwork.ExternalThread) bool { return t.CommentID == c.Thread })
	})
}

// defaultsSaid says, at a settle of PR work w, the defaults its fixer took
// (taken, fix.defaults): in threads their count and links, and how you pick
// the other option once the loop ended; on the local review's findings
// their ids, priorities and places, with the report that names the other
// options; and why each entry of a local finding the factory could not
// prove holds as your call. Never the fixer's words.
func (e *Engine) defaultsSaid(ctx context.Context, w registry.PRWork, taken takenDefaults) {
	for _, why := range taken.held {
		e.event(ctx, w.TaskID, "fix.defaults", registry.PhaseInfo, workKey(w)+": "+why)
	}
	if len(taken.local) > 0 {
		e.event(ctx, w.TaskID, "fix.defaults", registry.PhaseInfo, workKey(w)+": "+fixwork.LocalDefaultsWords(taken.local))
	}
	found := taken.threads
	if len(found) == 0 {
		return
	}
	e.event(ctx, w.TaskID, "fix.defaults", registry.PhaseInfo, fmt.Sprintf("%s: the fixer took the safer option of %s by default, which "+
		"%s nothing: %s; `magnum fix %s --decide <thread>=\"<your choice>\"` picks the other option once the loop ends", workKey(w),
		textx.Count(len(found), "call", "calls"), textx.Plural(len(found), "holds", "hold"), strings.Join(fixwork.DefaultLinks(found), ", "),
		workKey(w)))
}

// defaultsAtEnd lists, at the end of PR work w's loop l, the defaults its
// fixers took in it as information (fix.defaults), after the end's own
// words: they are no call of the end's, and --decide takes their threads
// now; those on the local review's findings follow, with their reports. A
// default an earlier loop took was listed at that loop's end.
func (e *Engine) defaultsAtEnd(ctx context.Context, w registry.PRWork, l fixLoop) {
	taken := slices.DeleteFunc(slices.Clone(l.Defaults), func(c fixwork.DefaultCall) bool { return c.At.Before(l.StartedAt) })
	if len(taken) > 0 {
		e.event(ctx, w.TaskID, "fix.defaults", registry.PhaseInfo, workKey(w)+": the loop's end lists, as information, "+
			fixwork.DefaultsWords(taken, workKey(w)))
	}
	local := slices.DeleteFunc(slices.Clone(l.LocalDefaults), func(d fixwork.LocalDefault) bool { return d.At.Before(l.StartedAt) })
	if len(local) > 0 {
		e.event(ctx, w.TaskID, "fix.defaults", registry.PhaseInfo, workKey(w)+": the loop's end lists, as information, "+
			fixwork.LocalDefaultsWords(local))
	}
}

// reviewLeft is the work magnum's posted re-review leaves a loop
// (reviewLeftOf): its new findings (found) and the earlier ones it keeps
// open (open) beyond the reversals of the cycle's local fix and the
// defaults the loop's fixers took that it keeps open, whether it requests
// changes for that work (requests), whether the reversals' review is the
// posted round's (matched: foundBeside), the defaults it counted out
// (defaulted), and, when the review cannot be tied to the defaults, those
// at whose priority it keeps findings open (unmatched), how many it keeps
// open there (atDefaults) and why it cannot be tied (unread).
type reviewLeft struct {
	found, open int
	requests    bool
	matched     bool
	defaulted   int
	unmatched   []fixwork.DefaultCall
	atDefaults  int
	unread      string
}

// reviewIDRe reads a review's id at the end of its link
// (#pullrequestreview-<id>).
var reviewIDRe = regexp.MustCompile(`#pullrequestreview-(\d{1,20})$`)

// reviewIDOf is the id of the review whose link is url; 0 for none.
func reviewIDOf(url string) int64 {
	m := reviewIDRe.FindStringSubmatch(strings.TrimSpace(url))
	if m == nil {
		return 0
	}
	id, _ := strconv.ParseInt(m[1], 10, 64)
	return id
}

// postedRoundReview is the id of sum, magnum's last review, when it is the
// review the re-review's round posted (end's link names it; neither id 0),
// else why it is not.
func postedRoundReview(sum store.ReviewSummary, end FixRoundEnd) (int64, string) {
	switch id := reviewIDOf(end.ReviewURL); {
	case id == 0:
		return 0, "the re-review's round names no review it posted"
	case id != sum.ReviewID:
		return 0, "magnum's last review on the PR is not the one the re-review's round posted"
	default:
		return id, ""
	}
}

// reviewLeftOf is the work sum, magnum's last review (the re-review's,
// posted as end says), leaves a loop whose cycle's local rounds found the
// reversals of check and whose fixers took defaults, in one place, each
// finding counted out once: its new findings without the P3s in the loop's
// own fixes (sum.WorkCounts: polish, no cycle's), the reversals out of them at their
// priorities (foundBeside, when sum is check's review), and each of
// defaults the review keeps open (ties, by thread: defaultTiesOf) out of
// the earlier findings it keeps open, at the default's priority (or of
// their number, when sum gives no priorities), when sum is the posted
// round's review (postedRoundReview). A default the review cannot be tied to
// while it keeps findings open at its priority is unmatched: none of those
// is counted out, and the loop ends on them (FR1). A change request whose
// every finding was counted out requests nothing more.
func reviewLeftOf(sum store.ReviewSummary, end FixRoundEnd, check fixEscapeCheck, defaults []fixwork.DefaultCall, ties defaultTies) reviewLeft {
	left := reviewLeft{found: sum.WorkFindings(), open: sum.OpenProblems()}
	out := 0
	if len(check.Reversals) > 0 {
		var found int
		if found, left.matched = foundBeside(sum, check); left.matched {
			out += left.found - found
			left.found = found
		}
	}
	if len(defaults) > 0 {
		if _, why := postedRoundReview(sum, end); why != "" {
			ties = defaultTies{unread: why} // no tie to a review that is not the posted round's
		}
		left.open, left.defaulted, left.unmatched, left.atDefaults = openBesideDefaults(sum, defaults, ties)
		left.unread = ties.unread
		out += left.defaulted
	}
	left.requests = sum.Event == "REQUEST_CHANGES" && (out == 0 || left.found > 0 || left.open > 0)
	return left
}

// openBuckets are the earlier findings sum keeps open that its verdict
// counts as problems, by bucket, and the bucket of a priority (-1 for
// none): the P0, P1 and P2 of OpenCounts (an open P3 is no problem), or all
// of Open as one bucket of every P0 to P2 when sum gives no priorities.
func openBuckets(sum store.ReviewSummary) ([]int, func(priority string) int) {
	if sum.OpenCounts == nil {
		return []int{sum.Open}, func(p string) int {
			if blockingSeverity(p) {
				return 0
			}
			return -1
		}
	}
	return []int{sum.OpenCounts[0], sum.OpenCounts[1], sum.OpenCounts[2]}, func(p string) int {
		return slices.Index([]string{"P0", "P1", "P2"}, p)
	}
}

// openBesideDefaults is how many earlier findings sum keeps open that its
// verdict counts as problems (OpenProblems), less one at the priority of
// each of defaults the review keeps open (ties.kept), while it keeps one
// open there, and how many it counted out. A default no tie keeps open, at
// whose priority findings stay open, is unmatched when ties did not read
// the review's body or its body's words around the default's link cannot
// be told (ties.untold): it returns those defaults and how many findings
// stay open at their priorities (atDefaults), none of them counted out.
func openBesideDefaults(sum store.ReviewSummary, defaults []fixwork.DefaultCall, ties defaultTies) (open, out int,
	unmatched []fixwork.DefaultCall, atDefaults int) {
	counts, bucket := openBuckets(sum)
	for _, d := range defaults {
		if i := bucket(d.Priority); i >= 0 && ties.kept[d.Thread] && counts[i] > 0 {
			counts[i]--
			out++
		}
	}
	seen := map[int]bool{}
	for _, d := range defaults {
		if i := bucket(d.Priority); i >= 0 && !ties.kept[d.Thread] && (!ties.read || ties.untold[d.Thread]) && counts[i] > 0 {
			unmatched = append(unmatched, d)
			if !seen[i] {
				seen[i] = true
				atDefaults += counts[i]
			}
		}
	}
	for _, n := range counts {
		open += n
	}
	return open, out, unmatched, atDefaults
}

// defaultTies is what the loop's end reads of the defaults magnum's posted
// re-review keeps open (defaultTiesOf): kept, by thread, those it keeps
// open; read, whether the review's body was read; untold, by thread, the
// defaults the body links where its words cannot be told (threadsSaid);
// and, when a tie was needed and was not read, why (unread: the body
// unread, or its words untold).
type defaultTies struct {
	kept   map[int64]bool
	read   bool
	untold map[int64]bool
	unread string
}

// defaultTiesOf are the ties of defaults to magnum's last review of PR work
// w (fp: magnum's PR; fp.Review the re-review posted as end says): a
// default the review keeps open (the file's doc) is kept by magnum's word
// in its thread, as the loop end's one read of the PR's threads (read)
// shows it (its own thread, unresolved, whose latest comment is magnum's
// rebuttal, fixwork.MagnumThread.Rebuttal, made after the default was
// taken), else by its thread's link in the review's body where the body
// says it is still open (threadsSaid), which it reads from GitHub only when
// a default no rebuttal keeps open is at a priority the review keeps
// findings open at. A default the review honoured is neither: it is not
// among the review's open findings (its body links it as answered, fixed
// or honoured, or not at all), and counting it out would count out
// another. A default the body links where its words cannot be told is
// untold: the loop counts it out of nothing and ends on it (FR1). A thread
// read that fails shows no rebuttal: the body ties those defaults too.
func (e *Engine) defaultTiesOf(ctx context.Context, w registry.PRWork, fp FixPR, end FixRoundEnd, defaults []fixwork.DefaultCall,
	read func() ([]github.Thread, error)) defaultTies {
	if len(defaults) == 0 {
		return defaultTies{}
	}
	id, why := postedRoundReview(fp.Review, end)
	if why != "" {
		return defaultTies{unread: why}
	}
	ties := defaultTies{kept: map[int64]bool{}}
	if threads, err := read(); err == nil {
		mine := fixwork.MagnumThreadsOf(threads, e.magnumLogins(w, fp), github.Account(fp.Author, fp.AuthorType))
		for _, d := range defaults {
			if i := slices.IndexFunc(mine, func(mt fixwork.MagnumThread) bool { return mt.RootID == d.Thread }); i >= 0 && mine[i].Rebuttal &&
				mine[i].LatestAt.After(d.At) {
				ties.kept[d.Thread] = true
			}
		}
	}
	if _, _, unmatched, _ := openBesideDefaults(fp.Review, defaults, ties); len(unmatched) == 0 {
		return ties // the rebuttals leave no open finding at a default's priority untied
	}
	body, why := e.reviewBodyOf(ctx, w, fp, id)
	if why != "" {
		ties.unread = why
		return ties
	}
	says := threadsSaid(body)
	ties.untold = map[int64]bool{}
	for _, d := range defaults {
		switch s, linked := says[d.Thread]; {
		case ties.kept[d.Thread] || !linked || s == saidOther: // its rebuttal keeps it; not linked, or linked as answered or fixed: not kept
		case s == saidOpen:
			ties.kept[d.Thread] = true
		default:
			ties.untold[d.Thread] = true
		}
	}
	ties.read = true
	if len(ties.untold) > 0 {
		n := len(ties.untold)
		ties.unread = fmt.Sprintf("review %d's body links %s where it does not say only that %s still open", id,
			textx.Plural(n, "it", "them"), textx.Plural(n, "it is", "they are"))
	}
	return ties
}

// threadLinkRe reads the link of a review thread in a review's body
// (…#discussion_r<id>, the id of the thread's first comment).
var threadLinkRe = regexp.MustCompile(`#discussion_r(\d{1,20})\b`)

// said is what magnum's re-review body says of a thread it links
// (threadsSaid), and what a line or a sentence of it says (saidIn).
type said int

const (
	saidNone  said = iota // no word that tells (a link whose whole context says nothing is saidMixed)
	saidOpen              // "still open", "remain open" or "remains open", with no other outcome and no negation
	saidOther             // "answered", "fixed" or "honoured", with no still-open words and no negation
	saidMixed             // both, a negation of either, no word at all, or a thread linked on two lines: cannot be told
)

// and is what two parts of a link's context say together: one part that
// says nothing leaves the other's word, and two that differ cannot be told.
func (a said) and(b said) said {
	switch {
	case a == saidNone:
		return b
	case b == saidNone || a == b:
		return a
	default:
		return saidMixed
	}
}

// The fixed words of a re-review body's context, matched whole and
// case-insensitively (saidIn). The still-open words (stillOpenRe: "still
// open", "remain open", "remains open") are the review skill's
// (skills/magnum-review/SKILL.md, the re-review body: "still open despite a
// new reply or commit, each with a link to its thread") and those real
// bodies' headings use ("Earlier problems remain open:"); the words of
// another outcome are the skill's "now fixed" and "now answered" and its
// judge's honoured decline; a negation word in the same sentence as "open"
// or as another outcome's word says the finding is not that ("no longer
// open", "not still open", "no earlier problems remain open"). Nothing
// else counts: a default linked under any other word is untold, never
// counted out.
var (
	stillOpenRe  = regexp.MustCompile(`\b(still|remains?)\s+open\b`)
	otherWords   = []string{"answered", "fixed", "honoured"}
	negatedWords = []string{"no", "not", "never", "none", "nothing", "neither", "nor", "cannot"}
	sentenceEnd  = regexp.MustCompile(`[.!?]+(\s|$)`)
	linkURL      = regexp.MustCompile(`https?://[^\s()<>\[\]]+`)
	listItemRe   = regexp.MustCompile(`^([-*+]|\d{1,3}[.)])\s`)
)

// threadsSaid is, by thread, what body, magnum's re-review's, says of each
// thread it links (#discussion_r<id>): the words of the link's line and of
// the heading over it, when the line is a list item in its reach (a line
// that is not a list item stands over the list items right under it, up to
// the next blank line or the next line that is not one). The line's words
// and the heading's together decide (said.and); a link whose context says
// nothing, a thread linked on two lines, or a thread a still-open line
// links beside another, cannot be told (saidMixed): such a line may say
// one finding open and only cite the other ("see also"), unless a list
// gives each its own item (the review of f9bb87f3, P3-1).
func threadsSaid(body string) map[int64]said {
	out := map[int64]said{}
	heading := ""
	for raw := range strings.SplitSeq(body, "\n") {
		line := strings.TrimSpace(raw)
		item := listItemRe.MatchString(line)
		ctx := saidIn(line)
		if item {
			ctx = ctx.and(saidIn(heading))
		}
		if ctx == saidNone {
			ctx = saidMixed
		}
		ids := linkedOn(line)
		if ctx == saidOpen && len(ids) > 1 { // which of them it says is open cannot be told
			ctx = saidMixed
		}
		for _, id := range ids {
			if _, twice := out[id]; twice {
				out[id] = saidMixed
				continue
			}
			out[id] = ctx
		}
		if !item {
			heading = line // "" at a blank line: the reach ends
		}
	}
	return out
}

// linkedOn are the threads line links, each once.
func linkedOn(line string) []int64 {
	var ids []int64
	for _, m := range threadLinkRe.FindAllStringSubmatch(line, -1) {
		if id, err := strconv.ParseInt(m[1], 10, 64); err == nil && id > 0 && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// saidIn is what text, a line of a re-review body, says by its words (the
// fixed words above, links left out): each sentence's word, together.
func saidIn(text string) said {
	out := saidNone
	for _, s := range sentenceEnd.Split(linkURL.ReplaceAllString(strings.ToLower(text), " "), -1) {
		out = out.and(saidInSentence(s))
	}
	return out
}

// saidInSentence is what one sentence says: a negation beside "open" or
// another outcome's word, or the still-open words beside another
// outcome's, cannot be told.
func saidInSentence(s string) said {
	still := stillOpenRe.MatchString(s)
	var open, other, negated bool
	for _, w := range strings.FieldsFunc(strings.ReplaceAll(s, "’", "'"), func(r rune) bool { return !unicode.IsLetter(r) && r != '\'' }) {
		switch w = strings.Trim(w, "'"); {
		case w == "open":
			open = true
		case slices.Contains(otherWords, w):
			other = true
		case slices.Contains(negatedWords, w) || strings.HasSuffix(w, "n't"):
			negated = true
		}
	}
	switch {
	case negated && (open || other), still && other:
		return saidMixed
	case still:
		return saidOpen
	case other:
		return saidOther
	}
	return saidNone
}

// reviewBodyOf is the body of review id on PR work w's PR (fp: magnum's
// PR), as GitHub lists the PR's reviews to its poll identity, under the
// read's bound: magnum's own review, posted by one of magnum's logins
// (magnumLogins). why, when not "", says what kept the body unread: the
// read failed, GitHub lists no such review, another login posted it, or it
// has no body.
func (e *Engine) reviewBodyOf(ctx context.Context, w registry.PRWork, fp FixPR, id int64) (body, why string) {
	rd, _, err := e.threadReader(w)
	if err != nil {
		return "", "the PR's reviews could not be read on GitHub (" + fixwork.UnreadCause(err) + ")"
	}
	rctx, cancel := context.WithTimeout(github.WithOp(ctx, opFixThreads), e.fixReadFor())
	defer cancel()
	owner, name, _ := strings.Cut(w.Repo, "/")
	reviews, _, err := rd.AllReviews(rctx, owner, name, w.Number)
	if err != nil {
		e.log.Warn("fix lane: the PR's reviews, for the defaults magnum's re-review keeps open", "work", w.ID, "err", err)
		return "", "the PR's reviews could not be read on GitHub (" + fixwork.UnreadCause(err) + ")"
	}
	i := slices.IndexFunc(reviews, func(r github.Review) bool { return r.DatabaseID == id })
	if i < 0 {
		return "", fmt.Sprintf("GitHub lists no review %d on the PR", id)
	}
	r, own := reviews[i], e.magnumLogins(w, fp)
	switch author := github.Account(r.AuthorLogin, r.AuthorType); {
	case !slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, author) }):
		return "", fmt.Sprintf("review %d was not posted by one of magnum's logins", id)
	case strings.TrimSpace(r.Body) == "":
		return "", fmt.Sprintf("review %d has no body", id)
	}
	return r.Body, ""
}

// unmatchedWords says why a loop ends at magnum's re-review of head (FR1):
// the review keeps atDefaults findings open at the priorities of
// unmatched, defaults the loop's fixers took, and could not be matched to
// them (why): none is counted out, and no cycle starts on them.
func unmatchedWords(head string, atDefaults int, unmatched []fixwork.DefaultCall, why string) string {
	return fmt.Sprintf("magnum's re-review of %s keeps %s open at the priority of %s (%s), and magnum's review could not be matched to %s "+
		"(%s): the loop counts none of them out and starts no cycle on them", textx.ShortSHA(head),
		textx.Count(atDefaults, "earlier finding", "earlier findings"), textx.Count(len(unmatched), "default taken", "defaults taken"),
		strings.Join(fixwork.DefaultLinks(unmatched), ", "), textx.Plural(len(unmatched), "the default taken", "the defaults taken"), why)
}

// defaultDecideRefusal is a decide's refusal of a thread in which the PR's
// fix loop took a default while it runs (at work, in magnum's re-review of
// its push, or its next cycle in line; runningDefaults): the loop's end
// lists it, and --decide takes it then. nil for any other decide.
func (e *Engine) defaultDecideRefusal(ctx context.Context, p FixDecidePayload) error {
	w, defaults := e.runningDefaults(ctx, p.PRRef)
	for _, d := range p.Decide {
		if slices.ContainsFunc(defaults, func(c fixwork.DefaultCall) bool { return c.Thread == d.Thread }) {
			return fmt.Errorf("the fix loop on %s runs (cycle %d of %d, %s), and its fixer took the safer option of thread %d by default: wait "+
				"for the loop's end, which lists it, then run `magnum fix --decide` on it (a fixer at work would take your reply for its own "+
				"word); nothing was posted", prLabel(p.PRRef), w.Cycle, w.Cap, w.Phase, d.Thread)
		}
	}
	return nil
}

// decidesDefaults reports whether every one of ds, a decide's replies on
// PR work w, is in the thread of a default its loop's record holds: your
// choice there is work for the fix it queues, though magnum's review of the
// head found nothing (askNothing counts the thread as a decision then).
func (e *Engine) decidesDefaults(w registry.PRWork, ds []FixDecision) bool {
	l, ok, err := e.readLoop(w)
	if err != nil || !ok || len(ds) == 0 {
		return false
	}
	for _, d := range ds {
		if !slices.ContainsFunc(l.Defaults, func(c fixwork.DefaultCall) bool { return c.Thread == d.Thread }) {
			return false
		}
	}
	return true
}

// runningDefaults are the defaults PR pr's fix loop took while it runs,
// with its work, as runningHolds reads the threads it holds; none when the
// loop does not run or its records do not read.
func (e *Engine) runningDefaults(ctx context.Context, pr PRRef) (registry.PRWork, []fixwork.DefaultCall) {
	w, err := e.reg.PRWorkOf(ctx, pr.Repo, pr.Number)
	switch {
	case err != nil:
		return registry.PRWork{}, nil
	case !registry.PRWorkBusy(w.Phase) && w.Phase != registry.PRWorkReviewing && (w.Phase != registry.PRWorkQueued || w.Cycle <= 1):
		return w, nil
	}
	if l, ok, err := e.readLoop(w); err == nil && ok {
		return w, l.Defaults
	}
	return w, nil
}
