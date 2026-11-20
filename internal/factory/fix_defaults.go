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
//     Needs you entry does, as an optional call's does.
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
//     defaulted finding the re-review keeps open (magnum's word in its
//     thread, after the default, that it stays open: the judge's rebuttal;
//     the review the posted round's) is counted out of the review's open
//     findings at its priority, in the one place where the reversals are
//     counted out of its new ones (reviewLeftOf): it is no work for a next
//     cycle, and a change request made only for such findings starts none.
//   - The loop's settle says what it took (fix.defaults), and every end of
//     a loop that has defaults lists them as information, with their links
//     and how you pick the other option; `magnum status` and the factory
//     screen list them with their threads.

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// settleDefaults is needs, the fixer's "## Needs you", with the entries of
// its "## Defaults taken" (entries) that are no default, and the defaults
// the others are (the file's doc): an entry that is not a thread's at a
// place, one in a thread loop l holds, and one whose thread the turn's
// files and read (the settle's one read of the PR's threads) do not place
// as an author's call of magnum's or another reviewer's item the fixer was
// handed hold as a Needs you entry does.
func (e *Engine) settleDefaults(ctx context.Context, w registry.PRWork, t fixerTurn, entries, needs []string, l fixLoop, prURL string,
	read func() ([]github.Thread, error)) ([]string, []fixwork.DefaultCall) {
	if len(entries) == 0 {
		return needs, nil
	}
	dir := filepath.Dir(t.Report)
	owners := fixwork.ReadThreadOwners(dir)
	var found []fixwork.DefaultCall
	for _, entry := range entries {
		n, id, ok := fixwork.DefaultEntry(entry)
		held := slices.ContainsFunc(l.Holds, func(h fixwork.HeldThread) bool { return h.CommentID == id })
		if !ok || prURL == "" || held || !e.defaultPlaced(ctx, w, owners, n, id, read) {
			needs = append(needs, entry)
			continue
		}
		found = append(found, fixwork.DefaultCall{Thread: id, URL: prURL + "#discussion_r" + n.ID, Priority: n.Priority, Place: n.Place,
			At: e.now().UTC()})
	}
	return needs, found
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
// (fix.defaults): their count and links, and how you pick the other option
// once the loop ended. Never the fixer's words.
func (e *Engine) defaultsSaid(ctx context.Context, w registry.PRWork, found []fixwork.DefaultCall) {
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
// now. A default an earlier loop took was listed at that loop's end.
func (e *Engine) defaultsAtEnd(ctx context.Context, w registry.PRWork, l fixLoop) {
	taken := slices.DeleteFunc(slices.Clone(l.Defaults), func(c fixwork.DefaultCall) bool { return c.At.Before(l.StartedAt) })
	if len(taken) == 0 {
		return
	}
	e.event(ctx, w.TaskID, "fix.defaults", registry.PhaseInfo, workKey(w)+": the loop's end lists, as information, "+
		fixwork.DefaultsWords(taken, workKey(w)))
}

// reviewLeft is the work magnum's posted re-review leaves a loop
// (reviewLeftOf): its new findings (found) and the earlier ones it keeps
// open (open) beyond the reversals of the cycle's local fix and the
// defaults the loop's fixers took that it keeps open, whether it requests
// changes for that work (requests), whether the reversals' review is the
// posted round's (matched: foundBeside), and the defaults it counted out
// (defaulted).
type reviewLeft struct {
	found, open int
	requests    bool
	matched     bool
	defaulted   int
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

// reviewLeftOf is the work sum, magnum's last review (the re-review's,
// posted as end says), leaves a loop whose cycle's local rounds found the
// reversals of check and whose fixers took defaults, in one place, each
// finding counted out once: the reversals out of its new findings at their
// priorities (foundBeside, when sum is check's review), and each of
// defaults the review keeps open (kept, by thread: defaultsKept) out of the
// earlier findings it keeps open, at the default's priority (or of their
// number, when sum gives no priorities), when sum is the posted round's
// review (its id, from end's link, and sum's, neither 0). A change request
// whose every finding was counted out requests nothing more.
func reviewLeftOf(sum store.ReviewSummary, end FixRoundEnd, check fixEscapeCheck, defaults []fixwork.DefaultCall, kept map[int64]bool) reviewLeft {
	left := reviewLeft{found: sum.Findings(), open: sum.OpenProblems()}
	out := 0
	if len(check.Reversals) > 0 {
		var found int
		if found, left.matched = foundBeside(sum, check); left.matched {
			out += left.found - found
			left.found = found
		}
	}
	if id := reviewIDOf(end.ReviewURL); id != 0 && id == sum.ReviewID && len(kept) > 0 {
		left.open, left.defaulted = openBesideDefaults(sum, defaults, kept)
		out += left.defaulted
	}
	left.requests = sum.Event == "REQUEST_CHANGES" && (out == 0 || left.found > 0 || left.open > 0)
	return left
}

// openBesideDefaults is how many earlier findings sum keeps open that its
// verdict counts as problems (OpenProblems), less one at the priority of
// each of defaults the review keeps open (kept; a P0 to P2: an open P3 is
// no problem), and how many it counted out.
func openBesideDefaults(sum store.ReviewSummary, defaults []fixwork.DefaultCall, kept map[int64]bool) (int, int) {
	if sum.OpenCounts == nil {
		n := 0
		for _, d := range defaults {
			if blockingSeverity(d.Priority) && kept[d.Thread] && sum.Open-n > 0 {
				n++
			}
		}
		return sum.Open - n, n
	}
	counts, n := *sum.OpenCounts, 0
	for _, d := range defaults {
		i := slices.Index([]string{"P0", "P1", "P2"}, d.Priority)
		if i < 0 || !kept[d.Thread] || counts[i] == 0 {
			continue
		}
		counts[i]--
		n++
	}
	return counts[0] + counts[1] + counts[2], n
}

// defaultsKept are the threads of defaults that magnum's re-review keeps
// open, as the loop end's one read of the PR's threads shows them: magnum's
// own thread, unresolved, whose latest comment is magnum's word that the
// finding stays open (its judge's rebuttal, which its skill posts in the
// thread of a decline it does not honour: fixwork.MagnumThread.Rebuttal),
// made after the default was taken. A default the review honoured, its
// thread's latest word the fixer's reply, is not kept open: the review
// does not count it among its open findings, and counting it out would
// count out another. A read that fails shows none (the loop goes on as
// before).
func (e *Engine) defaultsKept(w registry.PRWork, fp FixPR, defaults []fixwork.DefaultCall, read func() ([]github.Thread, error)) map[int64]bool {
	if len(defaults) == 0 {
		return nil
	}
	threads, err := read()
	if err != nil {
		return nil
	}
	mine := fixwork.MagnumThreadsOf(threads, e.magnumLogins(w, fp), github.Account(fp.Author, fp.AuthorType))
	kept := map[int64]bool{}
	for _, d := range defaults {
		if i := slices.IndexFunc(mine, func(mt fixwork.MagnumThread) bool { return mt.RootID == d.Thread }); i >= 0 && mine[i].Rebuttal &&
			mine[i].LatestAt.After(d.At) {
			kept[d.Thread] = true
		}
	}
	return kept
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
