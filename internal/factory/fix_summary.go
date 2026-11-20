package factory

// A colleague's change request gets one answer under its summary and a new
// review request once its threads are answered (DECISIONS "The fixer takes
// the safer option of an author's call and goes on, and a colleague's
// change request gets one answer and a new review request"; the operator's
// decision of 2026-11-19).
//
//   - The judgment. Whether a person's review body asks anything beyond its
//     review's inline threads reads the colleague's text, which the
//     factory never reads: the fixer judges it, as `no reply: asks for
//     nothing` under "## Other reviewers" (the fix skill's section 4), and
//     the settle keeps that judgment by the review's id, with the time of
//     the body's text it read (its last edit, else its posting, as the
//     turn's external file gave it), in the loop's record, which the next
//     loops carry (fixLoop.Judged). A later judgment of the same body that
//     says it asks something (a reply of the fixer's own, a call under
//     Needs you) drops it; a body the fixer was given waiting for the
//     author, or answered, it judged nothing of, and the record keeps what
//     it had. The `waits` mark the look's sort gives a handed person's item
//     loses no judgment: the record is by review id.
//   - Who answers, and when. The look (fix_open_read.go), once its whole
//     read of GitHub shows every thread of the review answered: it reads
//     the review's threads, its summary and the conversation together, when
//     no loop runs and magnum is done at the head, so it answers threads
//     a fixer answered in any cycle and ones you answered after the loop,
//     and it is the one that raised such a summary to you before. Chosen
//     over the fixer writing it in the cycle that answers the last thread:
//     the summary is `waits` from the next cycle on, and a thread you
//     answer after the loop has no fixer to answer the summary. The answer
//     pushes nothing and reports the threads' outcomes alone, which amends
//     "Rejected: leaving the fixer to judge the waiting items again" (it
//     could push for a colleague's open request) for this case only: the
//     judgment is a fixer's, made when it was handed the body open.
//   - Which body. A review body of a person (no bot, not the PR's author,
//     not one of magnum's logins) that requests changes or comments, still
//     unanswered, whose fixer's judgment of it is recorded for its text as
//     it is now (an edit after the judgment is a new text the fixer never
//     read: no answer), on your own open PR that the factory fixes, with
//     [factory] fix "on", and not while your stop holds the PR's head
//     (fixwork.StopHold, fix_autofix_holds.go: your word to leave that head
//     alone, which holds the answer and the review request until the head
//     moves, magnum reviews it again or you ask for a fix; a failed start's
//     backoff, no word of yours, holds neither).
//   - Its threads. A thread is the review's when its first comment's
//     pull_request_review_id is the review's id (github.ThreadComment.
//     ReviewID, from the look's own read of the PR's threads: no read of its
//     own). Every one must be closed: resolved by its reviewer, or with the
//     answer as the look reads one (the latest of the reviewers' comments
//     the author's, or a fix-marked or comment-marked reply of one of
//     magnum's logins); a thread whose newest comment is its reviewer's own,
//     after an answer, is not answered, and neither is one a fixer resolved
//     with no answer. A review with no inline thread gets no answer.
//   - The answer. One issue comment, as the fixer's other replies go out
//     (the fixer's identity: its App, or your gh identity), through magnum
//     fix-reply's own posting (postreview.RunFixReply: the fix marker
//     appended, a reply already there not posted again): the quote of the
//     body's first line, the review's link alone on the next line (as
//     fixwork.ReplyTarget reads it, so the look and the fixer's file read the
//     body answered), a blank line, then one line per thread, its link and
//     its outcome in magnum's words: fixed in <sha7>, fixed in the PR
//     description, won't fix by the author's decision, not a bug, answered,
//     answered by the author, resolved by its reviewer, and, for a thread a
//     fixer took a default in (fix_defaults.go), the default's own outcome,
//     never "fixed" or "won't fix". Never the colleague's text beyond that
//     first line. fix.summary_answered names the review's and the answer's
//     links, never the quoted line.
//   - The review request. After the answer, the factory asks the reviewer
//     for a new review once per review and head, as the fixer's App only
//     (an identity of kind gh, your own login, asks none, and an event
//     says why): never the PR's author, a bot or a team, nor a login GitHub
//     already lists as requested, nor a reviewer whose review is newer than
//     the body answered, nor on a PR GitHub shows closed or merged. Its
//     record (summary-requests.json in the PR work's folder) is written
//     before the call, so a crash asks once. The call is the fixer App's,
//     whose client counts it as it counts the look's reads; the look reads
//     only above the floor, within its reads of a tick.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/textx"
)

// summaryJudged is a fixer's judgment that a person's review body asks for
// nothing beyond its review's inline threads (the file's doc): the review's
// id, the time of the body's text the fixer read (Text: its last edit, else
// its posting) and when the settle took the judgment (At).
type summaryJudged struct {
	Review int64     `json:"review"`
	Text   time.Time `json:"text"`
	At     time.Time `json:"at"`
}

// judgedNow is judged with the judgments of a turn's report (others, its
// "## Other reviewers"; fixwork.JudgedReviews) of the review bodies its
// external file x handed the fixer open (handed: the file read; a body the
// file marks waiting, or does not list, is no judgment of the turn's): a
// body judged to ask for nothing is kept, at the time of its text as the
// file gave it; one judged otherwise drops an earlier judgment of it.
func judgedNow(judged []summaryJudged, others []string, x fixwork.ExternalItems, handed bool, now time.Time) []summaryJudged {
	if !handed || len(others) == 0 {
		return judged
	}
	nothing, other := fixwork.JudgedReviews(others)
	out := make([]summaryJudged, 0, len(judged)+len(nothing))
	drop := map[int64]bool{}
	for _, id := range slices.Concat(nothing, other) {
		if _, ok := handedReview(x, id); ok {
			drop[id] = true
		}
	}
	for _, j := range judged {
		if !drop[j.Review] {
			out = append(out, j)
		}
	}
	for _, id := range nothing {
		if text, ok := handedReview(x, id); ok {
			out = append(out, summaryJudged{Review: id, Text: text, At: now})
		}
	}
	return out
}

// handedReview is the time of the text of review body id as x, a turn's
// external file, handed it to the fixer open (its edited_at, else its
// created_at); ok is false for a body x does not list, lists waiting for
// the author or answered, or gives no time of.
func handedReview(x fixwork.ExternalItems, id int64) (time.Time, bool) {
	for _, r := range x.Conversation {
		if r.Kind != fixwork.ItemReview || r.ID != id || r.Waits || r.Answered {
			continue
		}
		at, err := time.Parse(time.RFC3339, strings.TrimSpace(cmp.Or(r.EditedAt, r.CreatedAt)))
		if err != nil {
			return time.Time{}, false
		}
		return at.UTC(), true
	}
	return time.Time{}, false
}

// SummaryGitHub is GitHub as the fixer's identity answers a review body and
// asks a review again (*github.Client): magnum fix-reply's posting
// (postreview.FixReplyGitHub), the pull request's state and requested
// reviewers, and the review request.
type SummaryGitHub interface {
	postreview.FixReplyGitHub
	Pull(ctx context.Context, owner, repo string, number int) (github.Pull, error)
	RequestReviewers(ctx context.Context, owner, repo string, number int, logins []string) error
}

var _ SummaryGitHub = (*github.Client)(nil)

// PRSummaries is the look's GitHub by identity for the answers of review
// bodies and the review requests (Deps.Summaries): Summarizer, the client
// of the identity called name (ok false: none can be made).
type PRSummaries interface {
	Summarizer(name string) (SummaryGitHub, bool)
}

// Summarizer is the client of the identity called name (PRSummaries): the
// same client its reads use (Reader), made once per identity.
func (c *ThreadClients) Summarizer(name string) (SummaryGitHub, bool) {
	gh, ok := c.Reader(name)
	if !ok {
		return nil, false
	}
	s, ok := gh.(SummaryGitHub)
	return s, ok
}

// opFixSummary is the op of the answers and review requests (github.WithOp).
const opFixSummary = "factory-fix-summary"

// summaryRequestsFile is the record of the review requests in a PR work's
// folder (askReviewAgain).
const summaryRequestsFile = "summary-requests.json"

// summaryRequest is one review request the factory made, or is about to
// make: the review answered, the PR's head then, the reviewer and when.
type summaryRequest struct {
	Review int64     `json:"review"`
	Head   string    `json:"head"`
	Login  string    `json:"login"`
	At     time.Time `json:"at"`
}

// answerSummaries answers, on the look's whole read of GitHub (read, which
// worked; its own lists kept), each person's review body that the PR's
// fixers judged to ask for nothing and whose review's threads all have
// their answer, then asks its reviewer for a new review (the file's doc).
// Each body it answered, or found answered by the very same reply, is
// marked answered in read, so the look's items leave it out. Your stop's
// hold of the PR's head holds both (the file's doc).
func (e *Engine) answerSummaries(ctx context.Context, s *lookStep, read *externalRead) {
	l := s.c.in.loop
	if len(l.Judged) == 0 || e.d.Summaries == nil || !e.cfg.Factory.Fixes() || stopHoldsHead(s) {
		return
	}
	w, fp := s.c.in.w, s.c.look.fixPR()
	watch := e.cfg.WatchFor(w.Repo)
	if !fp.Open || fp.Author == "" || !e.cfg.SelfMatch()(fp.Author) || watch == nil {
		return // your own open PRs alone
	}
	role, why := e.fixerRoleOf(watch, w.Repo)
	if why != "" {
		return
	}
	author, own := github.Account(fp.Author, fp.AuthorType), e.magnumLogins(w, fp)
	for i, r := range read.items.Conversation {
		if r.Kind != fixwork.ItemReview || r.Answered || !fixwork.RemarkState(r.State) || github.IsBot("", r.Author) ||
			github.SameAccount(r.Author, author) || !judgedAt(l.Judged, r) {
			continue
		}
		lines, ok := reviewOutcomes(read.threads, r, author, own, l.Defaults)
		if !ok {
			continue
		}
		url, ok := e.postSummary(ctx, w, role.Identity, summaryAnswer(r, lines))
		if !ok {
			continue
		}
		read.items.Conversation[i].Answered = true
		if i < len(read.look.Items.Conversation) && read.look.Items.Conversation[i].ID == r.ID {
			read.look.Items.Conversation[i].Answered = true
		}
		e.event(ctx, w.TaskID, "fix.summary_answered", registry.PhaseInfo, fmt.Sprintf("%s: answered %s's review %s under its summary, "+
			"every one of its %s having an answer: %s", workKey(w), r.Author, r.URL, textx.Count(len(lines), "thread", "threads"), url))
		e.askReviewAgain(ctx, w, fp, role.Identity, r, read.reviews)
	}
}

// stopHoldsHead reports whether your stop holds the head of the look's
// step s (its ledger's fixwork.StopHold, read as the verdict reads it: the
// same head, and no review of magnum's posted since the stop).
func stopHoldsHead(s *lookStep) bool {
	reviewed := time.Time{}
	if s.f.Sum != nil {
		reviewed = s.f.Sum.At
	}
	return s.l.Stopped.Holds(s.f.PR.HeadSHA, reviewed)
}

// judgedAt reports whether judged holds a fixer's judgment that review
// body r asks for nothing, made on its text as it is now (r.Latest: its
// last edit, else its posting), to the second the external file gave it.
func judgedAt(judged []summaryJudged, r fixwork.ExternalRemark) bool {
	text := r.Latest.UTC().Truncate(time.Second)
	return slices.ContainsFunc(judged, func(j summaryJudged) bool { return j.Review == r.ID && j.Text.Equal(text) })
}

// reviewOutcomes are the lines of the answer to review body r: one per
// inline thread of its review among threads (its first comment's review id
// is r's), in their order, each its link and its outcome (threadOutcome);
// ok is false when the review has no thread, or one of them has no answer.
func reviewOutcomes(threads []github.Thread, r fixwork.ExternalRemark, author string, own []string, defaults []fixwork.DefaultCall) ([]string,
	bool) {
	var lines []string
	for _, t := range threads {
		all := t.AllComments()
		if len(all) == 0 || all[0].ReviewID != r.ID {
			continue
		}
		outcome, ok := threadOutcome(t, all, r.Author, author, own, defaults)
		if !ok {
			return nil, false
		}
		lines = append(lines, "- "+all[0].URL+": "+outcome)
	}
	return lines, len(lines) > 0
}

// threadOutcome is the outcome of t, a thread of reviewer's review, all its
// comments: resolved by its reviewer, or the answer the look reads (the
// latest of the reviewers' comments the author's, or a fix-marked or
// comment-marked one of magnum's logins, own) in magnum's words
// (answerOutcome; a thread a fixer took a default in has the default's).
// ok is false for any other: no answer, the reviewer's own word after one,
// or a resolution of the fixer's with no answer.
func threadOutcome(t github.Thread, all []github.ThreadComment, reviewer, author string, own []string, defaults []fixwork.DefaultCall) (string,
	bool) {
	if t.Resolved && t.ResolvedBy != "" && github.SameAccount(t.ResolvedBy, reviewer) {
		return "resolved by its reviewer", true
	}
	isOwn := func(c github.ThreadComment) bool {
		a := github.Account(c.AuthorLogin, c.AuthorType)
		return slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, a) })
	}
	byAuthor := func(c github.ThreadComment) bool {
		return github.SameAccount(github.Account(c.AuthorLogin, c.AuthorType), author)
	}
	cs := slices.DeleteFunc(slices.Clone(all), func(c github.ThreadComment) bool {
		return !github.IsBot(c.AuthorType, c.AuthorLogin) && !fixwork.TrustedReplier(c.AuthorAssociation) && !byAuthor(c) && !isOwn(c)
	})
	if len(cs) < 2 {
		return "", false
	}
	last := cs[len(cs)-1]
	switch {
	case slices.ContainsFunc(defaults, func(d fixwork.DefaultCall) bool { return d.Thread == all[0].ID }) &&
		(byAuthor(last) || isOwn(last)) && postreview.IsFixReply(last.Body):
		return "default taken: the fixer took the smaller, safer option; the author can pick the other one", true
	case byAuthor(last) && fixwork.OwnWord(last.Body):
		return "answered by the author", true
	case byAuthor(last) && postreview.IsFixReply(last.Body), isOwn(last) && postreview.IsOwnAnswer(last.Body):
		return answerOutcome(last.Body), true
	}
	return "", false
}

// The forms a fixer's reply starts with (skills/magnum-fix/SKILL.md,
// section 6), as answerOutcome reads them.
var (
	fixedInRe  = regexp.MustCompile(`(?i)^(?:already\s+)?fixed in ([0-9a-f]{7,40})\b`)
	describeRe = regexp.MustCompile(`(?i)^fixed: the description`)
	wontFixRe  = regexp.MustCompile(`(?i)^won['’]t fix\b`)
	notABugRe  = regexp.MustCompile(`(?i)^not a bug\b`)
)

// answerOutcome is the outcome a fixer's answer body says, in magnum's
// words: "fixed in <sha7>", "fixed in the PR description", "won't fix by
// the author's decision", "not a bug", else "answered". It reads the form
// alone, never the reply's words.
func answerOutcome(body string) string {
	first := strings.TrimSpace(body)
	switch m := fixedInRe.FindStringSubmatch(first); {
	case m != nil:
		return "fixed in " + textx.ShortSHA(strings.ToLower(m[1]))
	case describeRe.MatchString(first):
		return "fixed in the PR description"
	case wontFixRe.MatchString(first):
		return "won't fix by the author's decision"
	case notABugRe.MatchString(first):
		return "not a bug"
	}
	return "answered"
}

// summaryQuoteMax bounds the quoted first line of a review body.
const summaryQuoteMax = 200

// summaryAnswer is the answer to review body r (the file's doc): the quote
// of its first line, its link alone on the next line, a blank line, then
// lines, one per thread.
func summaryAnswer(r fixwork.ExternalRemark, lines []string) string {
	first := ""
	for line := range strings.SplitSeq(r.Body, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			first = textx.Clip(line, summaryQuoteMax)
			break
		}
	}
	return "> " + first + "\n" + r.URL + "\n\n" + strings.Join(lines, "\n")
}

// postSummary posts body, the answer to a review body, on PR work w's
// conversation as the identity called name, the fixer's, through magnum
// fix-reply's posting (postreview.RunFixReply: the fix marker appended; the
// same reply already there, with nobody else's word after it, is not posted
// again), under the read's bound; it returns the answer's link. A post
// that fails, or that the posting refuses, is logged and gives nothing: the
// next read tries again.
func (e *Engine) postSummary(ctx context.Context, w registry.PRWork, name, body string) (string, bool) {
	gh, ok := e.d.Summaries.Summarizer(name)
	if !ok {
		return "", false
	}
	owner, repo, _ := strings.Cut(w.Repo, "/")
	pctx, cancel := context.WithTimeout(github.WithOp(ctx, opFixSummary), e.fixReadFor())
	defer cancel()
	out := postreview.RunFixReply(pctx, gh, postreview.FixReplyOptions{Owner: owner, Repo: repo, Number: w.Number, Issue: true}, []byte(body))
	switch out.Status {
	case postreview.StatusReplied, postreview.StatusAlreadyPosted:
		return out.URL, true
	}
	e.log.Warn("fix lane: the look: answer a review body", "work", w.ID, "status", out.Status, "err", textx.Clip(oneLine(out.Message), 300),
		"problems", len(out.Problems))
	return "", false
}

// askReviewAgain asks reviewer r.Author for a new review of PR work w's PR
// fp, whose review body r the factory answered (the file's doc), as the
// fixer's App (the identity called name): once per review and head, its
// record written before the call; never the PR's author, a bot, a login
// that is no user's, a reviewer whose review is newer than r (reviews, the
// look's read), a login GitHub lists as requested already, nor a PR GitHub
// shows closed. A fixer of kind gh (your own login) asks none, and says so.
func (e *Engine) askReviewAgain(ctx context.Context, w registry.PRWork, fp FixPR, name string, r fixwork.ExternalRemark, reviews []github.Review) {
	key, login := workKey(w), r.Author
	switch {
	case !e.cfg.DedicatedFixApp(name):
		e.event(ctx, w.TaskID, "fix.review_request", registry.PhaseInfo, fmt.Sprintf("%s: asked %s for no new review of %s: the fixer posts "+
			"as you (a gh identity), and the factory asks for a review as its App alone", key, login, r.URL))
		return
	case github.IsBot("", login) || !github.ValidLogin(login) || github.SameAccount(login, github.Account(fp.Author, fp.AuthorType)):
		return
	case slices.ContainsFunc(reviews, func(v github.Review) bool {
		return v.DatabaseID != r.ID && github.SameAccount(github.Account(v.AuthorLogin, v.AuthorType), login) && v.SubmittedAt.After(r.Latest)
	}):
		return // a newer review of theirs: they looked again already
	}
	asked, err := e.readSummaryRequests(w)
	if err != nil {
		e.log.Warn("fix lane: the look: read the review requests", "work", w.ID, "err", err)
		return
	}
	if slices.ContainsFunc(asked, func(a summaryRequest) bool { return a.Review == r.ID && a.Head == fp.Head }) {
		return
	}
	gh, ok := e.d.Summaries.Summarizer(name)
	if !ok {
		return
	}
	owner, repo, _ := strings.Cut(w.Repo, "/")
	pctx, cancel := context.WithTimeout(github.WithOp(ctx, opFixSummary), e.fixReadFor())
	defer cancel()
	pull, err := gh.Pull(pctx, owner, repo, w.Number)
	switch {
	case err != nil:
		e.log.Warn("fix lane: the look: read the PR before a review request", "work", w.ID, "err", err)
		return
	case pull.State != "open":
		return
	case slices.ContainsFunc(pull.RequestedReviewers, func(x string) bool { return github.SameAccount(x, login) }):
		return // GitHub lists the request already
	}
	asked = append(asked, summaryRequest{Review: r.ID, Head: fp.Head, Login: login, At: e.now().UTC()})
	if err := e.writeSummaryRequests(w, asked); err != nil {
		e.log.Warn("fix lane: the look: record a review request before it", "work", w.ID, "err", err)
		return
	}
	if err := gh.RequestReviewers(pctx, owner, repo, w.Number, []string{login}); err != nil {
		e.event(ctx, w.TaskID, "fix.review_request", registry.PhaseFail, fmt.Sprintf("%s: could not ask %s for a new review after every "+
			"thread of their review had an answer (%s): ask them yourself", key, login, textx.Clip(oneLine(err.Error()), 200)))
		return
	}
	e.event(ctx, w.TaskID, "fix.review_request", registry.PhaseInfo, fmt.Sprintf("%s: asked %s for a new review after every thread of their "+
		"review had an answer: %s (at %s)", key, login, r.URL, textx.ShortSHA(fp.Head)))
}

// readSummaryRequests reads PR work w's record of review requests (none
// when there is no record).
func (e *Engine) readSummaryRequests(w registry.PRWork) ([]summaryRequest, error) {
	b, err := os.ReadFile(filepath.Join(e.workDir(w), summaryRequestsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []summaryRequest
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// writeSummaryRequests writes PR work w's record of review requests.
func (e *Engine) writeSummaryRequests(w registry.PRWork, asked []summaryRequest) error {
	b, err := json.MarshalIndent(asked, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(e.workDir(w), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(e.workDir(w), summaryRequestsFile), b, 0o600)
}
