package engine

// What the findings a fixer left to the author ask of them. The fix skill
// starts each "## Needs you" entry's reason with "fixed in <sha>." for a
// finding the fixer fixed and pushed but did not answer, or "not fixed."
// for one it did not fix (skills/magnum-fix/SKILL.md, section 7); the files
// beside its report say whose thread the finding is in: the round's threads
// file lists magnum's threads as the round that posted the review found
// them, the review file that review's own comments, and the external file
// (fix_external.go) the open threads other reviewers started. A fixed
// finding in magnum's thread (its reply failed) asks the author to reply
// and resolve it; one in another reviewer's thread (its reply failed, or
// the thread was answered before, where the fixer does not write) asks for
// the reply alone, since that reviewer resolves it (one GitHub shows the
// fixer's reply in after all is no entry by then: dropFixerAnswered); a
// finding the fixer did not fix asks for the author's decision. A conflict
// of the base merge that the fixer aborted ("conflict: <paths>: …", no id)
// asks the author to merge the base by hand on the PR's page and decide it
// (attention.ConflictCall); one the push holds the merged tip of asks
// nothing, and the settle drops it (dropMergedConflicts). Each is a
// call with the thread's link (attention.FixCall), and the message names the
// calls one by one with the report last (needsYouText). An entry magnum
// cannot read so (no such words, the description finding, another
// reviewer's review body or comment, a thread the files cannot place) keeps
// the older words. The fixer's reasons are never read: they stay in the
// report. Before the settle and the loop's end raise the calls, magnum's own
// threads are read again (freshNeedsYou): a resolved one asks nothing, and
// an open one with the answer its call asks for asks only for the
// resolution (attention.ResolveCall).

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/textx"
)

// entryAnswered reports whether a thread whose answer has class (answerOf)
// answers what n's call asks: "Fixed in" a fix, "Won't fix" or "Not a bug"
// a decline.
func entryAnswered(n needsYouEntry, class string) bool {
	switch class {
	case pipeline.ReplyFixed:
		return n.FixedIn != ""
	case pipeline.ReplyWontFix, pipeline.ReplyNotABug:
		return n.NotFixed
	}
	return false
}

// threadsReader reads the review threads of the job's PR from GitHub once,
// however often it is called, so the settle's looks at them (the author's
// replies without the fix marker, nameUnmarkedReplies; the fixer's answers
// in other reviewers' threads, dropFixerAnswered; magnum's own threads,
// freshNeedsYou) share one read. A job without a reader or a read that
// fails (logged once) gives an error: the first look then names nothing,
// and the other two keep their entries.
func (e *Engine) threadsReader(ctx context.Context, job *fixJob) func() ([]github.Thread, error) {
	return sync.OnceValues(func() ([]github.Thread, error) {
		_, rd, ok := e.fixReader(job)
		if !ok {
			return nil, fmt.Errorf("no GitHub client that reads review threads for poll identity %q", job.watch.PollIdentity)
		}
		threads, _, err := rd.AllReviewThreads(ctx, job.repo.Owner, job.repo.Name, job.pr.Number) // a thread past the list keeps its entry
		if err != nil {
			e.log.Warn("fix: the PR's review threads, for the fixer's replies and what it left to the author", "subject", job.subject(), "err", err)
		}
		return threads, err
	})
}

// answerOf is the class a thread's answer carries (pipeline.ReplyFixed,
// ReplyNotABug, ReplyWontFix or ReplyOther; "" for none), from its replies
// oldest first: the latest reply that is not magnum's own, unless magnum
// replied after it with anything but an acknowledgement (a rebuttal or an
// answer argues the thread again).
func answerOf(replies []agents.ThreadReply) string {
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

// freshNeedsYou is entries, the "## Needs you" of the fixer's report (the
// settle's, or the loop's copy at its end), as magnum's own threads show
// them now, and the threads among them (by comment id) whose call asks only
// for the resolution. An entry with a call in one of magnum's threads (the
// files beside the job's report place it, threadOwners) whose thread is
// resolved asks nothing and is left out; one whose thread is open with the
// answer its call asks for (entryAnswered of the class answerOf reads) asks only
// to resolve it (attention.ResolveCall). Every other entry keeps its call,
// those in other reviewers' threads among them: magnum asks for a reply
// there and never for a resolution, and dropFixerAnswered has looked at
// them. The threads come from the threads file in dir when a re-review wrote
// it after the fixer's report, else from read, GitHub's once (threadsNow);
// nothing to look at, a read that fails, or a thread the read does not list
// keeps the entries as they are, and known, the threads found answered
// before (the loop's row at its end; nil at the settle), stays what is
// known when no read was made or it failed. A fix.calls_settled event
// counts what changed.
func (e *Engine) freshNeedsYou(ctx context.Context, job *fixJob, entries []string, known map[string]bool, dir string,
	read func() ([]github.Thread, error)) ([]string, map[string]bool) {
	report := job.state.Report
	owners := readThreadOwners(filepath.Dir(report))
	magnums := func(entry string) (needsYouEntry, int64, bool) {
		n, ok := readNeedsYouEntry(entry)
		if !ok || !n.Asks() {
			return n, 0, false
		}
		id, err := strconv.ParseInt(n.ID, 10, 64)
		mine, _ := owners.Owner(n)
		return n, id, err == nil && mine
	}
	if !slices.ContainsFunc(entries, func(entry string) bool { _, _, ok := magnums(entry); return ok }) {
		return entries, known
	}
	threads, from, ok := e.threadsNow(ctx, job, dir, read)
	if !ok {
		return entries, known
	}
	kept, answered, resolved := fixwork.FreshEntries(entries, magnums, threads, entryAnswered)
	if resolved == 0 && len(answered) == 0 {
		return entries, nil
	}
	var said []string
	if resolved > 0 {
		said = append(said, fmt.Sprintf("%s left to you %s resolved in magnum's %s and %s nothing", textx.Count(resolved, "finding", "findings"),
			textx.Plural(resolved, "is", "are"), textx.Plural(resolved, "thread", "threads"), textx.Plural(resolved, "asks", "ask")))
	}
	if n := len(answered); n > 0 {
		said = append(said, fmt.Sprintf("%s left to you %s answered in magnum's %s and %s only for the resolution", textx.Count(n, "finding", "findings"),
			textx.Plural(n, "is", "are"), textx.Plural(n, "thread", "threads"), textx.Plural(n, "asks", "ask")))
	}
	data := job.loopData()
	data["resolved"], data["answered"], data["read"] = resolved, len(answered), from
	e.event(ctx, "info", job.subject(), "fix.calls_settled", strings.Join(said, "; "), data)
	return kept, answered
}

// threadsNow reads magnum's threads on the job's PR as they are now, by the
// id of each one's first comment, and says where from ("threads file",
// "github"): the threads file in dir, a re-review's, when it was written
// after the fixer's report (threadsFileNow), else read's threads. Their
// replies are magnum's own by the rule a round's threads file marks them
// with (pipeline.OwnHistory): the login of the PR's identity, an App's when
// that identity is one, and the PR's former logins. The login that posted
// the review the fixer fixed (fixJob.login, unset at the loop's end) is not
// added: it is the PR's identity's then, or a former one since. ok is false
// when neither can be read.
func (e *Engine) threadsNow(ctx context.Context, job *fixJob, dir string, read func() ([]github.Thread, error)) (map[int64]threadNow, string, bool) {
	if threads, ok := threadsFileNow(dir, job.state.Report); ok {
		return threads, "threads file", true
	}
	threads, err := read()
	if err != nil {
		return nil, "", false
	}
	name := cmp.Or(job.pr.Identity, job.watch.Identity)
	reviewer, former := e.reviewerLogin(name), e.formerLogins(ctx, job.pr)
	bot := strings.HasSuffix(strings.ToLower(reviewer), "[bot]")
	if id := e.cfg.IdentityByName(name); id != nil && id.Kind == "app" {
		bot = true // as the round's expectBot
	}
	out := make(map[int64]threadNow, len(threads))
	for _, t := range threads {
		all := t.AllComments()
		if len(all) == 0 {
			continue
		}
		replies := make([]agents.ThreadReply, 0, len(all)-1)
		for _, c := range all[1:] {
			r := agents.ThreadReply{Own: pipeline.OwnHistory(c.AuthorLogin, c.AuthorType, reviewer, bot, former)}
			if r.Own {
				_, r.Kind, _ = postreview.ParseReplyMarker(c.Body)
			} else {
				r.Class = pipeline.ClassifyReply(c.Body)
			}
			replies = append(replies, r)
		}
		out[all[0].ID] = threadNow{Resolved: t.Resolved, Answer: answerOf(replies)}
	}
	return out, "github", true
}

// threadsFileNow reads magnum's threads from the threads file in dir, a
// re-review's, when it was written after report (the fixer's, so after its
// call). The replies that round's judge wrote to its replies file came
// after the file's read, so each is magnum's last word in its thread. ok is
// false for no dir, no file, one written before the report, or one that
// cannot be read.
func threadsFileNow(dir, report string) (map[int64]threadNow, bool) {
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
	out := make(map[int64]threadNow, len(threads))
	for _, t := range threads {
		replies := slices.Clone(t.Replies)
		for _, r := range judge.Replies {
			if r.CommentID == t.CommentID {
				replies = append(replies, agents.ThreadReply{Own: true, Kind: r.Kind})
			}
		}
		out[t.CommentID] = threadNow{Resolved: t.Resolved, Answer: answerOf(replies)}
	}
	return out, true
}

// attentionToast is the body of an attention toast for r: its summary, then,
// for a fix job's calls, each call and the findings in the older words on a
// line of its own (Steps without the report, which the card names).
func attentionToast(r attention.Reason) string {
	if len(r.NeedsYou) == 0 {
		return r.Summary
	}
	lines := []string{r.Summary}
	for _, s := range r.Steps {
		if !strings.HasPrefix(s, "details: ") {
			lines = append(lines, s)
		}
	}
	return strings.Join(lines, "\n")
}
