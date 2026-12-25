package postreview

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/textx"
)

// Reply kinds (Reply.Kind).
const (
	ReplyAck      = "ack"      // a reason the judge accepts: one short acknowledgement
	ReplyRebuttal = "rebuttal" // the judge keeps the finding: one sentence with evidence
	ReplyAnswer   = "answer"   // an answer to a question
)

// StatusReplied: the replies are posted, or were all posted already.
const StatusReplied = "replied"

// maxRebuttals is how many times magnum argues in one thread: after that
// RunReplies refuses any reply there and the operator takes over.
const maxRebuttals = 2

// anyMarker starts every marker magnum writes; a judge's reply never
// carries one of its own (RunReplies appends the reply marker).
const anyMarker = "<!-- magnum:"

// replyMarkerRe reads a reply marker: its run id (no spaces) and kind.
var replyMarkerRe = regexp.MustCompile(`<!-- magnum:reply run=(\S+) kind=(\S+) -->`)

// ReplyMarker is the line every reply of run carries:
// `<!-- magnum:reply run=<run id> kind=<kind> -->`. The daemon finds a
// round's replies on GitHub by it, and counts magnum's rebuttals per thread.
func ReplyMarker(runID, kind string) string {
	return fmt.Sprintf("<!-- magnum:reply run=%s kind=%s -->", runID, kind)
}

// FixReplyMarker ends every reply the fixer posts (skills/magnum-fix/SKILL.md,
// section 6), and every reply `magnum comment` posts for a chat session in
// a thread magnum's review started on your PR (RunComment): there the
// chat's answer is the author's, which every reader takes as the fixer's.
// The fixer posts as
// the PR's author, the operator, whose login a gh identity shares, or as
// the watch's fixer App, so the retro (learn.OwnThreads) tells its answers
// from the author's by this marker alone.
const FixReplyMarker = "<!-- magnum:fix -->"

// IsFixReply reports whether body carries FixReplyMarker.
func IsFixReply(body string) bool { return strings.Contains(body, FixReplyMarker) }

// ParseReplyMarker reads the reply marker in body: its run id and kind; ok
// is false when body has none.
func ParseReplyMarker(body string) (runID, kind string, ok bool) {
	m := replyMarkerRe.FindStringSubmatch(body)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// seenRunPrefix starts the run id of the fix loop's seen notes (SeenNoteRun).
const seenRunPrefix = "seen-"

// SeenNoteRun is the run id of the factory's notes of magnum's review
// reviewID ("seen-<review id>"): the factory posts, through RunReplies with
// that run id and the kind ack, one note in each thread of the review that
// nobody answered and nobody works on (internal/factory/seen_notes.go).
func SeenNoteRun(reviewID int64) string { return seenRunPrefix + strconv.FormatInt(reviewID, 10) }

// IsSeenNote reports whether body is a seen note: its reply marker's run id
// is a SeenNoteRun and its kind ack. A seen note is the factory's answer on
// a finding nobody works on: it closes nothing, it is no activity on the pull
// request (the poll's reader matches the same marker: github's
// seenNoteMarker) and no new round for `magnum comment` (reviewedSince). As
// with every marker, it means that only in a comment of one of magnum's
// logins.
func IsSeenNote(body string) bool {
	run, kind, ok := ParseReplyMarker(body)
	return ok && kind == ReplyAck && strings.HasPrefix(run, seenRunPrefix) && len(run) > len(seenRunPrefix)
}

// RepliesFile is the file the judge writes for --replies.
type RepliesFile struct {
	Replies []Reply `json:"replies"`
}

// Reply is one answer in a review thread.
type Reply struct {
	CommentID int64  `json:"comment_id"` // the thread's first comment (threads_file's comment_id)
	Kind      string `json:"kind"`
	Body      string `json:"body"`
}

// PostedReply is a reply RunReplies posted, found already posted by this
// run, or (dry run) planned.
type PostedReply struct {
	CommentID int64  `json:"comment_id"`
	ID        int64  `json:"id,omitempty"`
	URL       string `json:"url,omitempty"`
	Kind      string `json:"kind"`
	Already   bool   `json:"already,omitempty"` // posted by an earlier run of the tool for this run id: not posted again
}

// SkippedReply is a reply RunReplies did not post because its thread is not
// the reviewer's: another reviewer or the author started it, so it is theirs
// and never answered inline (DECISIONS "An author's own inline threads are
// not replies").
type SkippedReply struct {
	CommentID int64  `json:"comment_id"`
	Kind      string `json:"kind"`
	Reason    string `json:"reason"` // who started the thread (no text)
}

// replyBody is what is posted for r: its text, a blank line and the run's
// reply marker.
func replyBody(runID string, r Reply) string {
	return strings.TrimRight(r.Body, " \t\r\n") + "\n\n" + ReplyMarker(runID, r.Kind)
}

// parseReplies decodes and checks the judge's replies file for the run o
// names, or returns the problems found, each naming its reply.
func parseReplies(data []byte, o Options) (RepliesFile, []string) {
	var f RepliesFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return RepliesFile{}, []string{"the file is not a replies object (replies): " + err.Error()}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return RepliesFile{}, []string{"the file holds more than one JSON value"}
	}
	if f.Replies == nil {
		return RepliesFile{}, []string{"replies is missing: it is an array, empty when there is nothing to answer"}
	}
	var problems []string
	first := map[int64]int{} // comment_id → the reply that named it first
	for i, r := range f.Replies {
		bad := func(format string, args ...any) {
			problems = append(problems, fmt.Sprintf("replies[%d]: ", i)+fmt.Sprintf(format, args...))
		}
		switch j, seen := first[r.CommentID]; {
		case r.CommentID < 1:
			bad("comment_id %d is not a comment id (1 or more)", r.CommentID)
		case seen:
			bad("comment_id %d repeats replies[%d]: one reply per thread", r.CommentID, j)
		default:
			first[r.CommentID] = i
		}
		switch r.Kind {
		case ReplyAck, ReplyRebuttal, ReplyAnswer:
		default:
			bad("kind %q is not %s, %s or %s", r.Kind, ReplyAck, ReplyRebuttal, ReplyAnswer)
		}
		switch {
		case strings.TrimSpace(r.Body) == "":
			bad("body is empty")
		case strings.Contains(r.Body, anyMarker):
			bad("body carries a %s… marker: magnum appends the reply marker, leave it out", anyMarker)
		case localPath(r.Body) != "":
			bad("%s", localPathProblem(r.Body))
		default:
			if n := utf8.RuneCountInString(replyBody(o.RunID, r)); n > MaxBody {
				bad("body is %d characters (the reply marker included); GitHub takes at most %d", n, MaxBody)
			}
		}
	}
	if len(problems) > 0 {
		return RepliesFile{}, problems
	}
	return f, nil
}

// Postable reports whether a reply's text may hold s: no marker and no path
// of this machine (parseReplies refuses both).
func Postable(s string) bool { return !strings.Contains(s, anyMarker) && localPath(s) == "" }

// RunReplies posts the judge's replies file data for the run o names (o's
// head is only checked for form: a reply answers a thread, whatever its
// commit). It checks the file, reads the review threads once, and checks
// that each reply answers the first comment of a thread on the pull request
// and that magnum has not already rebutted twice there; a reply to a thread
// someone other than the reviewer (or a former login) started is skipped
// (Outcome.Skipped), not refused; a thread that already holds a reply
// carrying the run's marker gets nothing more, so the tool is safe to run
// again after a failure. Then it posts the other replies in file order (or,
// in a dry run, plans them) and stops at the first failure: replied even
// when it posted nothing.
func RunReplies(ctx context.Context, d Deps, o Options, data []byte) Outcome {
	if err := o.Check(); err != nil {
		return Outcome{Status: StatusError, Message: err.Error()}
	}
	if o.LocalBase != "" {
		return Outcome{Status: StatusError, Message: "a local base is for a review's dry run only"}
	}
	f, problems := parseReplies(data, o)
	if len(problems) > 0 {
		return Outcome{Status: StatusInvalid, Problems: problems}
	}
	if len(f.Replies) == 0 {
		return Outcome{Status: StatusReplied}
	}
	threads, err := d.GitHub.ReviewThreads(ctx, o.Owner, o.Repo, o.Number)
	if err != nil {
		return Outcome{Status: StatusError, Message: "read the review threads: " + err.Error()}
	}
	r := &run{d: d, o: o}
	plan, skip, problems := r.planReplies(f.Replies, threads)
	if len(problems) > 0 {
		return Outcome{Status: StatusInvalid, Problems: problems}
	}
	out := Outcome{Status: StatusReplied}
	if o.DryRun {
		out.Status = StatusDryRun
	}
	for i, rp := range f.Replies {
		if skip[i] != "" {
			out.Skipped = append(out.Skipped, SkippedReply{CommentID: rp.CommentID, Kind: rp.Kind, Reason: skip[i]})
		}
	}
	for i, rp := range f.Replies {
		if skip[i] != "" {
			continue
		}
		if plan[i] != nil {
			out.Replies = append(out.Replies, *plan[i])
			continue
		}
		if o.DryRun {
			out.Replies = append(out.Replies, PostedReply{CommentID: rp.CommentID, Kind: rp.Kind})
			continue
		}
		posted, err := d.GitHub.ReplyToReviewComment(ctx, o.Owner, o.Repo, o.Number, rp.CommentID, replyBody(o.RunID, rp))
		if err != nil {
			out.Status, out.Message = StatusError, fmt.Sprintf("post the reply to comment %d: %v", rp.CommentID, err)
			return out
		}
		out.Replies = append(out.Replies, PostedReply{CommentID: rp.CommentID, ID: posted.ID, URL: posted.URL, Kind: rp.Kind})
	}
	return out
}

// planReplies checks each reply against threads. plan[i] is non-nil for a
// reply already posted by this run (Already); skip[i] says why a reply to a
// thread the reviewer did not start is skipped; problems lists the replies
// that cannot be posted at all.
func (r *run) planReplies(replies []Reply, threads []github.Thread) (plan []*PostedReply, skip, problems []string) {
	byFirst := make(map[int64]github.Thread, len(threads))
	for _, t := range threads {
		if len(t.Comments) > 0 {
			byFirst[t.Comments[0].ID] = t
		}
	}
	plan, skip = make([]*PostedReply, len(replies)), make([]string, len(replies))
	for i, rp := range replies {
		bad := func(format string, args ...any) {
			problems = append(problems, fmt.Sprintf("replies[%d]: ", i)+fmt.Sprintf(format, args...))
		}
		t, ok := byFirst[rp.CommentID]
		if !ok {
			bad("comment %d is no thread's first comment on this pull request", rp.CommentID)
			continue
		}
		if first := t.Comments[0]; !r.ownComment(first) {
			skip[i] = fmt.Sprintf("%s started this thread, not %s: theirs, never answered inline",
				cmp.Or(github.Account(first.AuthorLogin, first.AuthorType), "a deleted account"), r.o.Login)
			continue
		}
		rebuttals := 0
		for _, c := range t.Comments[1:] {
			if !r.ownComment(c) {
				continue
			}
			runID, kind, marked := ParseReplyMarker(c.Body)
			if marked && runID == r.o.RunID && plan[i] == nil {
				plan[i] = &PostedReply{CommentID: rp.CommentID, ID: c.ID, URL: c.URL, Kind: kind, Already: true}
			}
			// Magnum's rebuttals before the reply marker existed carry none.
			if !marked || kind == ReplyRebuttal {
				rebuttals++
			}
		}
		if plan[i] == nil && rebuttals >= maxRebuttals {
			bad("you already rebutted twice in this thread; magnum stops arguing there and asks the operator")
		}
	}
	return plan, skip, problems
}

// ownComment reports whether c was written by the reviewer login or a
// former one.
func (r *run) ownComment(c github.ThreadComment) bool {
	return r.ownLogin(github.Account(c.AuthorLogin, c.AuthorType))
}

// repliesSummary is the one line of a replies outcome (counts, no text).
func (o Outcome) repliesSummary() string {
	var posted, already int
	byKind := map[string]int{}
	for _, rp := range o.Replies {
		if rp.Already {
			already++
			continue
		}
		posted++
		byKind[rp.Kind]++
	}
	var kinds []string
	for _, k := range []struct{ kind, one, many string }{
		{ReplyAck, "ack", "acks"}, {ReplyRebuttal, "rebuttal", "rebuttals"}, {ReplyAnswer, "answer", "answers"},
	} {
		if n := byKind[k.kind]; n > 0 {
			kinds = append(kinds, textx.Count(n, k.one, k.many))
		}
	}
	detail := ""
	if len(kinds) > 0 {
		detail = " (" + strings.Join(kinds, ", ") + ")"
	}
	tail := ""
	if already > 0 {
		tail = fmt.Sprintf("; %d already posted", already)
	}
	skipped := ""
	if n := len(o.Skipped); n > 0 {
		skipped = "; skipped " + textx.Count(n, "reply to a thread", "replies to threads") + " someone else started"
	}
	replies := textx.Count(posted, "reply", "replies")
	switch {
	case o.Status == StatusDryRun:
		return fmt.Sprintf("dry run: nothing posted; %s planned%s%s%s", replies, detail, tail, skipped)
	case len(o.Replies) == 0 && skipped != "":
		return "nothing posted" + skipped
	case len(o.Replies) == 0:
		return "no replies to post"
	case posted == 0:
		return fmt.Sprintf("%s already posted; nothing posted%s", textx.Count(already, "reply is", "replies are"), skipped)
	}
	return fmt.Sprintf("posted %s%s%s%s", replies, detail, tail, skipped)
}

// FixReplyOptions name what `magnum fix-reply` answers: the pull request
// (the fixer's pane's MAGNUM_PR_URL) and either a review comment, whose
// thread the reply goes into (CommentID: its first comment or any reply in
// it), or the pull request's conversation (Issue).
type FixReplyOptions struct {
	Owner, Repo string
	Number      int
	CommentID   int64
	Issue       bool
}

// Check is the outcome RunFixReply refuses o with (ok false; `magnum
// fix-reply` asks it before it reads the reply too). A pull request the
// fixer's pane names wrongly (its MAGNUM_PR_URL) is StatusError, exit 1:
// nothing the fixer types mends it. What the fixer's line got wrong, a
// comment id below 1, or both or neither of --comment and --issue, is
// StatusInvalid, exit 2, the fixer's to fix: exit 1 would tell it that the
// reply could not be confirmed and to run the same line once more.
func (o FixReplyOptions) Check() (out FixReplyOutcome, ok bool) {
	switch {
	case !ownerRe.MatchString(o.Owner) || !repoRe.MatchString(o.Repo) || o.Repo == "." || o.Repo == "..":
		return FixReplyOutcome{Status: StatusError, Message: fmt.Sprintf("the repository %q is not owner/name", o.Owner+"/"+o.Repo)}, false
	case o.Number < 1:
		return FixReplyOutcome{Status: StatusError, Message: fmt.Sprintf("the pull request number %d is not 1 or more", o.Number)}, false
	case o.CommentID < 0:
		return FixReplyOutcome{Status: StatusInvalid, Problems: []string{fmt.Sprintf("the comment id %d is not 1 or more", o.CommentID)}}, false
	case o.Issue == (o.CommentID != 0):
		return FixReplyOutcome{Status: StatusInvalid, Problems: []string{"give exactly one of --comment <id> and --issue"}}, false
	}
	return FixReplyOutcome{}, true
}

// FixReplyGitHub is what RunFixReply reads and writes on GitHub
// (*github.Client, as the fixer's gh login: the PR's author).
type FixReplyGitHub interface {
	AllReviewThreads(ctx context.Context, owner, repo string, number int) ([]github.Thread, bool, error)
	ReplyToReviewComment(ctx context.Context, owner, repo string, number int, commentID int64, body string) (github.ReviewCommentReply, error)
	IssueComments(ctx context.Context, owner, repo string, number int, stop func(github.PRComment) bool) ([]github.PRComment, bool, error)
	CreateIssueComment(ctx context.Context, owner, repo string, number int, body string) (github.IssueComment, error)
}

// FixReplyOutcome is what RunFixReply printed: a status (StatusReplied,
// StatusAlreadyPosted, StatusInvalid or StatusError) and its details.
type FixReplyOutcome struct {
	Status   string   `json:"status"`
	Message  string   `json:"message,omitempty"`  // what went wrong (error)
	Problems []string `json:"problems,omitempty"` // why the reply was refused (invalid)
	// Thread is the first comment of the thread the reply went into, 0 for
	// a comment on the conversation; ID and URL are the reply's, posted or
	// found already there.
	Thread int64  `json:"thread,omitempty"`
	ID     int64  `json:"id,omitempty"`
	URL    string `json:"url,omitempty"`
}

// ExitCode is 0 for a reply posted or already there, 2 when the fixer must
// fix its reply or its line (the comment it names, its flags), 1
// otherwise.
func (o FixReplyOutcome) ExitCode() int {
	switch o.Status {
	case StatusReplied, StatusAlreadyPosted:
		return 0
	case StatusInvalid:
		return 2
	}
	return 1
}

// Summary is the outcome in one line (ids and links, no reply text).
func (o FixReplyOutcome) Summary() string {
	where := "as a comment on the pull request"
	if o.Thread != 0 {
		where = fmt.Sprintf("in the thread of comment %d", o.Thread)
	}
	switch o.Status {
	case StatusReplied:
		return fmt.Sprintf("posted the reply %s: %s", where, o.URL)
	case StatusAlreadyPosted:
		if o.Thread == 0 {
			where = "a comment on the pull request"
		}
		return fmt.Sprintf("the reply is already %s; nothing posted: %s", where, o.URL)
	case StatusInvalid:
		return fmt.Sprintf("refused (%s); nothing posted: %s", textx.Count(len(o.Problems), "problem", "problems"), strings.Join(o.Problems, "; "))
	}
	return o.Message
}

// signedBody is what a signed post's text becomes on GitHub: the text, a
// blank line and marker (FixReplyMarker for the fixer's replies and magnum
// comment's in magnum's threads, CommentMarker for magnum comment's
// others). A post carries one marker only: checkSigned refuses text with
// any magnum marker of its own.
func signedBody(text, marker string) string {
	return strings.TrimRight(text, " \t\r\n") + "\n\n" + marker
}

// sameFixReply reports whether a comment's body on GitHub is body, the
// marked reply about to be posted, but for its line ends and the blanks
// around it.
func sameFixReply(onGitHub, body string) bool {
	norm := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	return norm(onGitHub) == norm(body)
}

// postedLast is the index among n comments, oldest first (at(i) gives the
// body and author, Account form, of comment i), of body posted already by a
// retry's earlier run: the newest comment that is body, when nobody else
// wrote after it (only its own author's comments follow, the fixer's other
// replies); -1 when there is none. The same answer after someone else's
// comment is a new reply, to new pushback, and goes out.
func postedLast(n int, at func(int) (body, author string), body string) int {
	var after []string // the authors of the comments after i
	for i := n - 1; i >= 0; i-- {
		b, a := at(i)
		if sameFixReply(b, body) {
			if slices.ContainsFunc(after, func(x string) bool { return !github.SameAccount(x, a) }) {
				return -1
			}
			return i
		}
		after = append(after, a)
	}
	return -1
}

// checkSigned is what is wrong with text, a post that tool signs with
// marker (nil: it can go out once marked); what names the post ("the
// reply", "the comment") and markerName the marker in the words
// ("the fix marker").
func checkSigned(text, marker, tool, what, markerName string) []string {
	switch {
	case strings.TrimSpace(text) == "":
		return []string{what + " is empty: pass it on standard input"}
	case strings.Contains(text, anyMarker):
		return []string{fmt.Sprintf("%s carries a %s… marker: %s appends %s, leave it out", what, anyMarker, tool, markerName)}
	case localPath(text) != "":
		return []string{strings.Replace(localPathProblem(text), "body", what, 1)}
	}
	if n := utf8.RuneCountInString(signedBody(text, marker)); n > MaxBody {
		return []string{fmt.Sprintf("%s is %d characters (%s included); GitHub takes at most %d", what, n, markerName, MaxBody)}
	}
	return nil
}

// signedFound is a signed post found on GitHub: the same body already
// there (a retry's earlier run), or the one just posted.
type signedFound struct {
	ID        int64
	URL       string
	Author    string    // Account form; "" when GitHub did not say
	CreatedAt time.Time // when it was written (a comment found there); zero when GitHub did not say
}

// signedTarget is where a signed post goes, as findSigned read it: the
// first comment of its thread (0: the conversation) and the same post
// already there, nil when there is none. Other is the newest copy of the
// same post when an author the caller does not accept wrote it (nil:
// none, or it is the caller's).
type signedTarget struct {
	Thread  int64
	Already *signedFound
	Other   *signedFound
}

// newestSame is the index among n comments, oldest first (at(i) gives
// the body and author of comment i), of the newest that is body, whoever
// wrote it; -1 when none is.
func newestSame(n int, at func(int) (body, author string), body string) int {
	for i := n - 1; i >= 0; i-- {
		if b, _ := at(i); sameFixReply(b, body) {
			return i
		}
	}
	return -1
}

// findSigned reads where body, a signed post, goes on the pull request
// owner/repo#number: with issue the conversation, read newest first until
// a page holds body; else the review thread that holds comment commentID
// (any comment of it), read once (reviewThreadOf, signedIn). A comment in
// none of the threads (one of another pull request, or of none) is a
// problem. Already is the same body posted with nobody else's comment
// after it (postedLast) among the comments by an author mine accepts (nil:
// anyone): a retry's post, which gets nothing more. With mine, the newest
// copy of body by an author it does not accept is Other, and Already stays
// nil: an earlier run's post under another account, which the caller
// refuses to post again. A failed read is err.
func findSigned(ctx context.Context, gh FixReplyGitHub, owner, repo string, number int, commentID int64, issue bool, body string,
	mine func(author string) bool) (signedTarget, []string, error) {
	if !issue {
		all, problems, err := reviewThreadOf(ctx, gh, owner, repo, number, commentID)
		if err != nil || len(problems) > 0 {
			return signedTarget{}, problems, err
		}
		return signedIn(all, body, mine), nil, nil
	}
	same := func(c github.PRComment) bool { return sameFixReply(c.Body, body) }
	comments, _, err := gh.IssueComments(ctx, owner, repo, number, same)
	if err != nil {
		return signedTarget{}, nil, fmt.Errorf("read the pull request's comments: %w", err)
	}
	at := func(i int) (string, string) {
		return comments[i].Body, github.Account(comments[i].AuthorLogin, comments[i].AuthorType)
	}
	found := func(i int) signedFound {
		c := comments[i]
		return signedFound{ID: c.ID, URL: c.URL, Author: github.Account(c.AuthorLogin, c.AuthorType), CreatedAt: c.CreatedAt}
	}
	if i := newestSame(len(comments), at, body); i >= 0 && mine != nil && !mine(found(i).Author) {
		f := found(i)
		return signedTarget{Other: &f}, nil, nil
	}
	accept := acceptedBy(mine)
	if i := postedLast(len(comments), func(i int) (string, string) { return accept(at(i)) }, body); i >= 0 {
		f := found(i)
		return signedTarget{Already: &f}, nil, nil
	}
	return signedTarget{}, nil, nil
}

// acceptedBy is what postedLast reads of a comment (its body and author)
// when only the authors mine accepts (nil: anyone) count: another author's
// body is none, so their comment is someone else's after the post.
func acceptedBy(mine func(author string) bool) func(b, author string) (string, string) {
	return func(b, author string) (string, string) {
		if mine != nil && !mine(author) {
			return "", author // never the same post: someone else's comment after it
		}
		return b, author
	}
}

// reviewThreadOf reads the review threads of owner/repo#number once and
// gives the comments, oldest first, of the one that holds comment
// commentID (any comment of it, a push note too, which is none of the
// comments: github.Thread.PushNotes). A comment in none of them (one of another
// pull request, or of none) is a problem, worded for a list GitHub cut
// short too; a failed read is err.
func reviewThreadOf(ctx context.Context, gh FixReplyGitHub, owner, repo string, number int, commentID int64) ([]github.ThreadComment, []string, error) {
	threads, complete, err := gh.AllReviewThreads(ctx, owner, repo, number)
	if err != nil {
		return nil, nil, fmt.Errorf("read the review threads: %w", err)
	}
	i := slices.IndexFunc(threads, func(t github.Thread) bool {
		return slices.ContainsFunc(slices.Concat(t.PushNotes, t.AllComments()), func(c github.ThreadComment) bool { return c.ID == commentID })
	})
	if i < 0 {
		problem := fmt.Sprintf("comment %d is no review comment of %s/%s#%d: answer a thread of this pull request", commentID, owner, repo, number)
		if !complete {
			problem = fmt.Sprintf("comment %d is in none of the first %d review threads of %s/%s#%d", commentID, github.MaxReviewThreads, owner, repo, number)
		}
		return nil, []string{problem}, nil
	}
	return threads[i].AllComments(), nil, nil
}

// signedIn is where body, a signed post, goes in the review thread all
// (its comments, oldest first): a reply to its first comment, with the
// same post already there (Already) or by an author mine does not accept
// (Other), as findSigned reads them.
func signedIn(all []github.ThreadComment, body string, mine func(author string) bool) signedTarget {
	accept := acceptedBy(mine)
	first, replies := all[0].ID, all[1:]
	at := func(j int) (string, string) {
		return replies[j].Body, github.Account(replies[j].AuthorLogin, replies[j].AuthorType)
	}
	found := func(j int) signedFound {
		c := replies[j]
		return signedFound{ID: c.ID, URL: c.URL, Author: github.Account(c.AuthorLogin, c.AuthorType), CreatedAt: c.CreatedAt}
	}
	if j := newestSame(len(replies), at, body); j >= 0 && mine != nil && !mine(found(j).Author) {
		f := found(j)
		return signedTarget{Thread: first, Other: &f}
	}
	if j := postedLast(len(replies), func(j int) (string, string) { return accept(at(j)) }, body); j >= 0 {
		f := found(j)
		return signedTarget{Thread: first, Already: &f}
	}
	return signedTarget{Thread: first}
}

// postSigned posts body to t: a reply to its thread's first comment (the
// only one GitHub takes a reply to), or a comment on the conversation.
func postSigned(ctx context.Context, gh FixReplyGitHub, owner, repo string, number int, t signedTarget, body string) (signedFound, error) {
	if t.Thread == 0 {
		posted, err := gh.CreateIssueComment(ctx, owner, repo, number, body)
		if err != nil {
			return signedFound{}, fmt.Errorf("post the comment: %w", err)
		}
		return signedFound{ID: posted.ID, URL: posted.URL, Author: posted.Author()}, nil
	}
	posted, err := gh.ReplyToReviewComment(ctx, owner, repo, number, t.Thread, body)
	if err != nil {
		return signedFound{}, fmt.Errorf("post the reply to comment %d: %w", t.Thread, err)
	}
	return signedFound{ID: posted.ID, URL: posted.URL, Author: posted.Author()}, nil
}

// RunFixReply posts text, one reply of the fixer, on the pull request o
// names, as gh's login, which is the PR's author: the text, a blank line
// and FixReplyMarker, by which magnum tells the fixer's replies from the
// author's own (learn.OwnThreads, the fix job's external file). It refuses
// a reply that is empty, carries a magnum marker of its own, names a local
// path or is too long before it reads GitHub. With a comment id it reads
// the review threads once, refuses a comment that is in none of them (one
// of another pull request, or of none) and answers its thread's first
// comment, the only one GitHub takes a reply to; with Issue it writes a
// comment on the conversation. A thread, or the conversation, that already
// holds the same marked reply with nobody else's comment after it gets
// nothing more (StatusAlreadyPosted, postedLast), so a retry after an
// unclear failure posts the reply once, while the same answer to new
// pushback goes out.
func RunFixReply(ctx context.Context, gh FixReplyGitHub, o FixReplyOptions, text []byte) FixReplyOutcome {
	if out, ok := o.Check(); !ok {
		return out
	}
	if problems := checkSigned(string(text), FixReplyMarker, "fix-reply", "the reply", "the fix marker"); len(problems) > 0 {
		return FixReplyOutcome{Status: StatusInvalid, Problems: problems}
	}
	body := signedBody(string(text), FixReplyMarker)
	t, problems, err := findSigned(ctx, gh, o.Owner, o.Repo, o.Number, o.CommentID, o.Issue, body, nil)
	switch {
	case err != nil:
		return FixReplyOutcome{Status: StatusError, Message: err.Error()}
	case len(problems) > 0:
		return FixReplyOutcome{Status: StatusInvalid, Problems: problems}
	case t.Already != nil:
		return FixReplyOutcome{Status: StatusAlreadyPosted, Thread: t.Thread, ID: t.Already.ID, URL: t.Already.URL}
	}
	posted, err := postSigned(ctx, gh, o.Owner, o.Repo, o.Number, t, body)
	if err != nil {
		return FixReplyOutcome{Status: StatusError, Thread: t.Thread, Message: err.Error()}
	}
	return FixReplyOutcome{Status: StatusReplied, Thread: t.Thread, ID: posted.ID, URL: posted.URL}
}
