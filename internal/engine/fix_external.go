package engine

// The other reviewers' open items a fix job hands its fixer (spec 93). At
// the job's start the engine writes externalFile beside the fixer's report,
// in the review's directory: every unresolved review thread of the PR that
// another reviewer started, neither magnum's logins nor the PR author
// (people and bots alike: a colleague, another review tool, a code-review
// bot), each "answered" when its latest comment is the PR author's or the
// fixer's, and the review bodies (an approval's never: it asks for
// nothing) and conversation comments of others since
// the PR author's last comment of their own, each "answered" when a later
// comment of the fixer names it on its target line (replyTarget).
// Only the repository's owners, members and collaborators and GitHub Apps
// count as reviewers here, as for a reply round (trustedReplier): in a
// public repository anyone may comment, and the fixer acts on these items
// as the author, so what an outsider writes is left out. The fixer handles
// the unanswered items after magnum's findings and replies once to each
// that asks for an answer, as the author, signed with the fix marker
// (skills/magnum-fix/SKILL.md); it never resolves or minimizes them. The
// bodies are PR text: they reach the fixer in the file, capped as the
// threads file caps a reply, and never the prompt, an event or a log. After
// the run, a fix the fixer left under Needs you as unanswered in one of
// these threads is looked at on GitHub (dropFixerAnswered): one it did
// reply in during the run asks nothing of the operator. prepareFix reads
// these items before every cycle starts (othersBeforeStart, spec 102), and
// the job writes that read: GitHub refusing it for the rate limit holds the
// job until the budget recovers, as the floor does, rather than start a
// fixer that never sees them (talkable#12054). A read that fails otherwise
// is tried once more at the job's start, and a second failure leaves the
// file out: the fixer then works on magnum's findings alone, and a
// fix.external event says so. A review of magnum's that found nothing and
// left nothing open starts a fix only when one of these items waits for an
// answer (spec 96): the fix is refused when none waits or the read fails
// (othersWaiting).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// externalFile is the file of the other reviewers' open items, beside
	// the fixer's report (FixPromptInput.ExternalFile); fixwork reads its
	// threads by the same name (ReadThreadOwners).
	externalFile = fixwork.ExternalFile
	// externalBodyMax bounds a body in the file, in characters
	// (fixwork.ExternalBodyMax).
	externalBodyMax = fixwork.ExternalBodyMax
	// magnumMarker starts every hidden marker magnum writes on GitHub
	// (fixwork.MagnumMarker).
	magnumMarker = fixwork.MagnumMarker
)

// Remark kinds (externalRemark.Kind), also the place a "## Needs you" entry
// names for one (needsYouEntryRe), and the kinds of the open items they
// are (fixwork.ItemReview, ItemComment).
const (
	remarkReview  = itemReview
	remarkComment = itemComment
)

// externalReader is what writeExternal reads beyond the engine's GitHub
// (*github.Client): the PR's review threads, saying whether GitHub listed
// them all, and its conversation comments.
type externalReader interface {
	AllReviewThreads(ctx context.Context, owner, repo string, number int) ([]github.Thread, bool, error)
	IssueComments(ctx context.Context, owner, repo string, number int, stop func(github.PRComment) bool) ([]github.PRComment, bool, error)
}

var _ externalReader = (*github.Client)(nil)

// fixLogins are the logins whose threads and replies on the job's PR are
// magnum's (Account form): ownLogins, the login that posted the review, and
// the watch's fixer App's (config.Config.FixerLogins), whose fix-marked
// replies answer an item as a gh fixer's do and whose resolution of
// another reviewer's thread does not close it.
func (e *Engine) fixLogins(ctx context.Context, job *fixJob) []string {
	own := e.ownLogins(ctx, job.watch, job.pr)
	for _, l := range append([]string{job.login}, e.cfg.FixerLogins(&job.watch)...) {
		if l != "" && !slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, l) }) {
			own = append(own, l)
		}
	}
	return own
}

// fixReader is the job's GitHub client as its watch's poll identity, with
// the reads writeExternal needs (ok false when there is none).
func (e *Engine) fixReader(job *fixJob) (GitHub, externalReader, bool) {
	gh := e.gh(job.watch.PollIdentity)
	rd, ok := gh.(externalReader)
	return gh, rd, gh != nil && ok
}

// externalRead is readExternal's result: the file's content, the count of
// items an outsider wrote, what GitHub cut short (cut: "over 1000 review
// threads", "over 500 reviews", "over 1000 comments since the author's
// last"; none when every list is whole) and the PR head it was read at.
// autofix = "open" reads the rest from the same lists, with no call of its
// own (fix_open_items.go): magnum's unresolved threads (mine), the review
// bodies and comments whose whole body holds a quiet marker (quiet, by id)
// and the other reviewers' threads a fixer login resolved (resolved).
type externalRead struct {
	items    externalItems
	outside  int
	cut      []string
	head     string
	mine     []magnumThread
	quiet    map[int64]bool
	resolved []resolvedThread
}

// decided reports whether the read shows the author's decision in the
// thread whose first comment is thread (externalThread.Decision), another
// reviewer's or magnum's own, or in its twin on the same line
// (fixwork.ExternalItems.Twinned).
func (r *externalRead) decided(thread int64) bool {
	return slices.ContainsFunc(r.items.Twinned().Decided(), func(t externalThread) bool { return t.CommentID == thread })
}

// externalReadOf is the read of in at head: the file's content
// (externalOf) and the look's part of it (fix_open_items.go), with no cut
// list (readExternal adds it).
func externalReadOf(in externalInput, head string) externalRead {
	r := fixwork.LookReadOf(in)
	return externalRead{items: r.Items, outside: r.Outside, head: head, mine: r.Mine, quiet: r.Quiet, resolved: r.Resolved}
}

// readExternal reads the job's PR from GitHub and makes the file's content
// (externalOf), with the count of items an outsider wrote and which of the
// three lists GitHub cut short, and the look's part of it
// (externalReadOf): magnum's logins resolving another reviewer's thread
// never close it. The fixer's calls the PR's attention still asks for
// (fixerCalls) make the author's later word in those threads a decision,
// unless a fix run was at work when it came (fixBusy).
func (e *Engine) readExternal(ctx context.Context, job *fixJob) (externalRead, error) {
	ctx = github.WithOp(ctx, opFixExternal) // github_cost.go
	gh, rd, ok := e.fixReader(job)
	if !ok {
		return externalRead{}, fmt.Errorf("no GitHub client that reads review threads for poll identity %q", job.watch.PollIdentity)
	}
	owner, name, number := job.repo.Owner, job.repo.Name, job.pr.Number
	threads, threadsComplete, err := rd.AllReviewThreads(ctx, owner, name, number)
	if err != nil {
		return externalRead{}, err
	}
	reviews, reviewsComplete, err := gh.AllReviews(ctx, owner, name, number)
	if err != nil {
		return externalRead{}, err
	}
	author := github.Account(deref(job.pr.AuthorLogin), deref(job.pr.AuthorType))
	comments, complete, err := rd.IssueComments(ctx, owner, name, number, func(c github.PRComment) bool {
		return github.SameAccount(github.Account(c.AuthorLogin, c.AuthorType), author) && ownWord(c.Body) // back to the author's last own word
	})
	if err != nil {
		return externalRead{}, err
	}
	own := e.fixLogins(ctx, job)
	var busy func(time.Time) bool
	calls := e.fixerCalls(ctx, job.pr)
	if len(calls) > 0 {
		busy = e.fixBusy(ctx, job.pr.ID)
	}
	read := externalReadOf(externalInput{Threads: threads, Reviews: reviews, Comments: comments, CommentsComplete: complete,
		Author: author, Own: own, Markers: e.cfg.Pipeline.QuietMarkers, Resolvers: own, AppFixer: len(e.cfg.FixerLogins(&job.watch)) > 0,
		Calls: calls, Busy: busy}, job.pr.HeadSHA)
	if !threadsComplete {
		read.cut = append(read.cut, fmt.Sprintf("over %d review threads", github.MaxReviewThreads))
	}
	if !reviewsComplete {
		read.cut = append(read.cut, fmt.Sprintf("over %d reviews", github.MaxReviews))
	}
	if !complete {
		read.cut = append(read.cut, fmt.Sprintf("over %d comments since the author's last", github.MaxIssueComments))
	}
	return read, nil
}

// othersWaiting reads the other reviewers' items of probe's PR (its repo,
// watch, pr and login) for a fix on a review that found nothing and left
// nothing open, on, its short sha (spec 96), or takes carried, the read the
// same request made at the same head before a whiteboard job yielded to it
// (requestFix). It returns the read when at least one item waits for an
// answer, which the job then writes to its external file (writeExternal),
// else the refusal: nothing to fix when GitHub listed every item, and a
// word to answer them by hand when it cut a list short, which can hide one
// (1,000 resolved threads, then an open one). A read that fails refuses
// with its cause, since the job would have nothing to answer. Before it
// refuses, it asks merges whether the head conflicts with the PR's base
// (prepareFix's look, spec 5.6): a conflict is work enough, and the read,
// whole, cut short or none when it failed, goes to the job, whose start
// reads a failed one again; a look that failed ends the refusal with why
// ("; its merge with master could not be checked: …", a
// mergeUncheckedError when it says nothing to fix). A read GitHub
// refused for the rate limit asks nothing: the floor may hold the job, and
// the held fix looks at the base when it starts.
func (e *Engine) othersWaiting(ctx context.Context, probe *fixJob, on string, carried *externalRead, merges func() (bool, error)) (*externalRead, error) {
	read := carried
	var readErr error
	if read == nil || read.head != probe.pr.HeadSHA {
		r, err := e.readExternal(ctx, probe)
		if err != nil {
			read, readErr = nil, err
		} else {
			read = &r
		}
	}
	switch {
	case read != nil:
		if threads, conversation := read.items.Unanswered(); threads+conversation > 0 {
			return read, nil
		}
	case errors.Is(readErr, github.ErrRateLimited): // held as the floor holds it (othersBeforeStart), the merge looked at when it starts
		return nil, fmt.Errorf("%s: the review on %s found nothing, and the other reviewers' threads and comments could not be read: %w", probe.label(), on, readErr)
	}
	merge, unchecked := merges()
	if merge {
		return read, nil
	}
	why := ""
	if unchecked != nil {
		why = "; " + oneLine(unchecked.Error(), 300)
	}
	switch {
	case readErr != nil:
		return nil, fmt.Errorf("%s: the review on %s found nothing, and the other reviewers' threads and comments could not be read: %w%s", probe.label(), on, readErr, why)
	case len(read.cut) > 0:
		return nil, fmt.Errorf("%s: the review on %s found nothing, and the other reviewers' threads and comments could not all be read (%s); answer them by hand%s",
			probe.label(), on, strings.Join(read.cut, ", "), why)
	}
	refusal := fmt.Errorf("nothing to fix: the review on %s found nothing and no other reviewer's thread or comment waits for an answer%s", on, why)
	if unchecked != nil {
		return nil, &mergeUncheckedError{refusal: refusal, cause: unchecked}
	}
	return nil, refusal
}

// mergeUncheckedError is othersWaiting's "nothing to fix" whose look at
// the PR's base failed (cause: "its merge with master could not be
// checked: …"): nothing else waits, but a conflict may, so the refusal is
// not final. It says what the refusal says; autofix = "open" waits on it
// and asks again (openStart), where a plain "nothing to fix" needs you.
type mergeUncheckedError struct{ refusal, cause error }

func (e *mergeUncheckedError) Error() string { return e.refusal.Error() }

// othersBeforeStart reads the other reviewers' items of probe's PR (its
// repo, watch, pr and login) before a fix cycle starts, or takes carried,
// the read the same request made at the same head before a whiteboard job
// yielded to it (spec 102). alone, a new loop on a review that found
// nothing and left nothing open (on: its short sha), has othersWaiting
// decide, refusing when nothing waits or the read fails, unless merges
// finds a conflict with the base. A read GitHub refuses for the rate limit,
// once the meter says the poll identity's budget is below the floor,
// returns that low budget instead, for prepareFix to hold the job. Any
// other failure of a job with findings returns no read and no error: the
// job starts and writeExternal tries the read once more (with the floor
// off, a rate limit too).
func (e *Engine) othersBeforeStart(ctx context.Context, probe *fixJob, on string, alone bool, carried *externalRead,
	merges func() (bool, error)) (*externalRead, *githubLowBudget, error) {
	var read *externalRead
	var err error
	switch {
	case alone:
		read, err = e.othersWaiting(ctx, probe, on, carried, merges)
	case carried != nil && carried.head == probe.pr.HeadSHA:
		read = carried
	default:
		var r externalRead
		if r, err = e.readExternal(ctx, probe); err == nil {
			read = &r
		}
	}
	if err == nil {
		return read, nil, nil
	}
	if errors.Is(err, github.ErrRateLimited) {
		if low, ok := e.githubLow(probe.watch.PollIdentity); ok { // github_cost.go: the refusal told the meter
			return nil, &low, nil
		}
	}
	if alone {
		return nil, nil, err
	}
	e.log.Info("fix: the other reviewers' items could not be read before the start; the job reads them again", "subject", probe.subject(), "err", err)
	return nil, nil, nil
}

// writeExternal writes the other reviewers' open items of the job's PR to
// externalFile in dir, the fixer's report's directory, and returns its
// path, recording a fix.external event with the counts; "" when they cannot
// be read or written, which the event says (the fixer then answers
// magnum's findings alone, and a job of the others alone fails), and a
// file an earlier run of the review left there is removed, so that nothing
// reads it for this run. A job prepareFix read them for (others) writes
// that read; one whose read failed reads them here, its one retry. A file
// written hands the fixer the calls a decide planned against, whose record
// (kvPRFixDecided, fix_decided.go) goes then. The
// event names the lists GitHub cut short. unread is what the fixer does not
// get of them, for the loop's row (FixState.OthersUnread): "not read (HTTP
// 502)", "not all read (over 1000 review threads)", "" when it gets all.
func (e *Engine) writeExternal(ctx context.Context, job *fixJob, dir string) (path, unread string) {
	var read externalRead
	var err error
	if job.others != nil {
		read = *job.others
	} else {
		read, err = e.readExternal(ctx, job)
	}
	x, outside := read.items, read.outside
	x = x.Waiting(job.state.Waits).Twinned() // your decision in a twin thread counts for both
	x.Fixer = x.Author                       // a gh fixer posts as the author
	if logins := e.cfg.FixerLogins(&job.watch); len(logins) > 0 {
		x.Fixer = logins[0]
	}
	path = filepath.Join(dir, externalFile)
	cause := ""
	if err != nil {
		cause = unreadCause(err)
	} else if err = writeExternalFile(path, x); err != nil {
		cause = "their file could not be written"
	}
	if err != nil {
		if rerr := os.Remove(path); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			e.log.Warn("fix: remove an earlier external file", "subject", job.subject(), "err", rerr)
		}
		if ctx.Err() == nil {
			then := job.role.Name + " answers magnum's findings alone"
			switch {
			case job.alone && job.conflict.SHA != "":
				then = "the review found nothing, so " + job.role.Name + " only merges the base"
			case job.alone:
				then = "the review found nothing, so " + job.role.Name + " has nothing to answer"
			}
			e.event(ctx, "warn", job.subject(), "fix.external", fmt.Sprintf("could not list the other reviewers' open threads and comments; "+
				"%s: %v", then, err), map[string]any{"run": job.run.ID})
		}
		return "", "not read (" + cause + ")"
	}
	e.delKV(ctx, kvPRFixDecided(job.pr.ID)) // fix_decided.go: the fixer is handed the calls a decide planned against
	if len(read.cut) > 0 {
		unread = "not all read (" + strings.Join(read.cut, ", ") + ")"
	}
	threads, conversation := x.Unanswered()
	msg := fmt.Sprintf("%s: %s of other reviewers (%d unanswered), %s since the author's last (%d unanswered)",
		externalFile, textx.Count(len(x.Threads), "open thread", "open threads"), threads,
		textx.Count(len(x.Conversation), "review body or comment", "review bodies and comments"), conversation)
	if outside > 0 {
		msg += fmt.Sprintf("; %s by people outside the repository left out", textx.Count(outside, "comment", "comments"))
	}
	if len(read.cut) > 0 {
		msg += "; not all read: " + strings.Join(read.cut, ", ")
	}
	e.event(ctx, "info", job.subject(), "fix.external", msg,
		map[string]any{"run": job.run.ID, "file": path, "threads": len(x.Threads), "unanswered_threads": threads,
			"conversation": len(x.Conversation), "unanswered_conversation": conversation, "outside": outside, "cut": len(read.cut)})
	return path, unread
}

// othersUnread is what a loop's end says when the fixer of its last cycle
// did not get all the other reviewers' items (FixState.OthersUnread): "the
// other reviewers' threads and comments were not read (HTTP 502): `magnum
// fix talkable/talkable#2` reads them again"; "" when it got them.
func (j *fixJob) othersUnread() string {
	if j.state.OthersUnread == "" {
		return ""
	}
	return "the other reviewers' threads and comments were " + j.state.OthersUnread + ": `magnum fix " + j.label() + "` reads them again"
}

// dropFixerAnswered is entries, the fixer's "## Needs you", without the
// fixes it says it did not answer in a thread of the external file beside
// the job's report that GitHub shows its reply in, made since the job
// started (a comment with the fixer's marker by the PR author or one of
// magnum's logins: the reply took though the fixer saw it fail). The skill
// lists a fix there only for its missing reply, so such an entry asks
// nothing of the operator, and a fix.external event counts them. The
// threads come from read, the settle's one GitHub read (threadsReader).
// Nothing to look at, or a read that fails, keeps every entry.
func (e *Engine) dropFixerAnswered(ctx context.Context, job *fixJob, entries []string, read func() ([]github.Thread, error)) []string {
	x, ok := readExternalFile(filepath.Dir(deref(job.run.ReportPath)))
	if !ok {
		return entries
	}
	look := map[int64]bool{}
	for _, entry := range entries {
		if id, ok := fixedInExternal(entry, x); ok {
			look[id] = true
		}
	}
	if len(look) == 0 {
		return entries
	}
	threads, err := read() // a thread past the list keeps its entry
	if err != nil {
		return entries
	}
	asFixer := e.sinceFixStart(ctx, job)
	byFixer := func(c github.ThreadComment) bool {
		return postreview.IsFixReply(c.Body) && asFixer(c.AuthorLogin, c.AuthorType, c.CreatedAt)
	}
	replied := fixwork.FixerReplied(threads, func(root int64) bool { return look[root] }, byFixer)
	if len(replied) == 0 {
		return entries
	}
	kept := slices.DeleteFunc(slices.Clone(entries), func(entry string) bool {
		id, ok := fixedInExternal(entry, x)
		return ok && replied[id]
	})
	n := len(entries) - len(kept)
	e.event(ctx, "info", job.subject(), "fix.external", fmt.Sprintf("%s left %s to you as fixed but unanswered in another reviewer's thread; "+
		"GitHub shows its reply there, so %s nothing", job.role.Name, textx.Count(n, "finding", "findings"), textx.Plural(n, "it asks", "they ask")),
		map[string]any{"run": job.run.ID, "answered": n})
	return kept
}

// sinceFixStart reports whether a comment (its author's login and
// __typename, and when it was made) is one the fixer could have posted in
// the job's run: made since the run started, by one of magnum's logins
// (fixLogins), or by the PR author, whom a gh fixer posts as. A fixer App
// never posts as the author, so under one the author's own replies during
// the run are theirs.
func (e *Engine) sinceFixStart(ctx context.Context, job *fixJob) func(login, typ string, at time.Time) bool {
	own := e.fixLogins(ctx, job)
	author := github.Account(deref(job.pr.AuthorLogin), deref(job.pr.AuthorType))
	app := len(e.cfg.FixerLogins(&job.watch)) > 0
	return func(login, typ string, at time.Time) bool {
		a := github.Account(login, typ)
		return !at.Before(job.started) &&
			((!app && github.SameAccount(a, author)) || slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, a) }))
	}
}

// nameUnmarkedReplies names, in a fix.unmarked warning, each reply that the
// PR's author (or one of magnum's logins) made since the job's run started
// and that carries no magnum marker (ownWord): in a review thread, and on
// the conversation. The fixer posts every reply through `magnum
// fix-reply`, which signs it with the fix marker, but nothing forces a
// reply typed another way through it (on talkable#12112 two went out with
// `gh api`), and magnum reads such a reply as the author's own word: the
// retro learns from it (learn.OwnThreads), it answers a thread of the
// external file, and on the conversation it moves the author's last own
// word, so the next cycle's external file drops the other reviewers'
// earlier items (externalOf). The event gives each reply's link and id,
// never its text, and magnum edits no posted comment. The threads come from
// read, the settle's one GitHub read of them (threadsReader); the
// conversation from one read, newest first, back to the run's start
// (usually one page). A read that fails names nothing of its part. The
// author's decisions the job's external file hands the fixer are their own
// word, not the fixer's: `magnum fix --decide` posts one right before the
// run starts, which a clock a moment behind GitHub's would put after it.
// threads and conversation say where it looks, and it reports where it
// read (true where it was not to look): a later settle of the same run
// looks only where a read failed (fix_confirm.go), so no reply is named
// twice.
func (e *Engine) nameUnmarkedReplies(ctx context.Context, job *fixJob, read func() ([]github.Thread, error), threads, conversation bool) (threadsRead, conversationRead bool) {
	if job.started.IsZero() {
		return true, true
	}
	decisions := map[string]bool{}
	if x, ok := readExternalFile(filepath.Dir(deref(job.run.ReportPath))); ok {
		for _, t := range x.AllDecisions() {
			decisions[t.DecisionURL] = true
		}
	}
	asFixer := e.sinceFixStart(ctx, job)
	var urls []string
	var inThreads, onConversation []int64
	threadsRead, conversationRead = true, true
	if threads {
		list, err := read()
		threadsRead = err == nil
		for _, t := range list {
			all := t.AllComments()
			for _, c := range all[min(1, len(all)):] { // replies only: the fixer starts no thread
				if asFixer(c.AuthorLogin, c.AuthorType, c.CreatedAt) && ownWord(c.Body) && (c.URL == "" || !decisions[c.URL]) {
					urls, inThreads = append(urls, cmp.Or(c.URL, fmt.Sprintf("review comment %d", c.ID))), append(inThreads, c.ID)
				}
			}
		}
	}
	if _, rd, ok := e.fixReader(job); ok && conversation {
		before := func(c github.PRComment) bool { return c.CreatedAt.Before(job.started) }
		comments, _, err := rd.IssueComments(ctx, job.repo.Owner, job.repo.Name, job.pr.Number, before)
		if err != nil {
			conversationRead = false
			e.log.Warn("fix: the PR's conversation, for the author's replies without the fix marker", "subject", job.subject(), "err", err)
		}
		for _, c := range comments {
			if asFixer(c.AuthorLogin, c.AuthorType, c.CreatedAt) && ownWord(c.Body) {
				urls, onConversation = append(urls, cmp.Or(c.URL, fmt.Sprintf("comment %d", c.ID))), append(onConversation, c.ID)
			}
		}
	}
	n := len(urls)
	if n == 0 {
		return threadsRead, conversationRead
	}
	data := map[string]any{"run": job.run.ID, "unmarked": n}
	if len(inThreads) > 0 {
		data["comments"] = inThreads
	}
	if len(onConversation) > 0 {
		data["issue_comments"] = onConversation
	}
	e.event(ctx, "warn", job.subject(), "fix.unmarked", fmt.Sprintf("%s: %s by the PR's author since the fixer started %s no fix marker, so magnum reads %s as the author's own: %s",
		job.role.Name, textx.Count(n, "reply", "replies"), textx.Plural(n, "carries", "carry"), textx.Plural(n, "it", "them"), strings.Join(urls, ", ")), data)
	return threadsRead, conversationRead
}
