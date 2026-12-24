package postreview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/textx"
)

// CommentMarker ends every comment `magnum comment` posts outside the
// threads magnum's review started: a chat session's comment, posted as the
// watch's fixer App. By it magnum tells these comments from the author's
// replies and from the fixer's (FixReplyMarker): they are magnum's own
// word, never the author's, and never a reply that starts a review round
// or a fix loop. Its reply in one of magnum's own threads on your PR is
// the author's answer and carries FixReplyMarker instead, never both (on
// a colleague's PR it is refused). As with the fix marker, it means that
// only in a comment of one of magnum's logins.
const CommentMarker = "<!-- magnum:comment -->"

// IsComment reports whether body carries CommentMarker.
func IsComment(body string) bool { return strings.Contains(body, CommentMarker) }

// IsOwnAnswer reports whether body is an answer of magnum's side to
// someone else's comment: a fixer's reply or a magnum comment. A reader
// asks it only of a comment by one of magnum's logins (or, for a fix
// reply, the author's, whom a gh fixer posts as).
func IsOwnAnswer(body string) bool { return IsFixReply(body) || IsComment(body) }

// The kinds of post magnum comment makes (Posted.Kind, CommentPart.Kind).
const (
	PostConversation  = "conversation"   // a comment on the PR's conversation
	PostReply         = "reply"          // a reply in a review thread
	PostTitle         = "title"          // a new title
	PostReviewRequest = "review_request" // a review request
)

// maxTitle is the most characters GitHub takes in a pull request's title.
const maxTitle = 256

// CommentOptions name what `magnum comment` does on a pull request: a
// comment on the conversation, or with ReplyTo a reply in the review
// thread of that comment (any comment of it); a new Title; review requests
// of RequestReviews (users' logins). Login is the App it posts as (Account
// form), the one GitHub must show as the author, and Identity the name of
// its [[identity]]; MagnumLogins are the logins whose threads magnum's
// review started (config.Config.MagnumThreadLogins, or for a PR in the
// registry PRThreadLogins, and the PR's last reviewer), where its reply is
// a fix reply (RunComment) on a pull request one of your own logins opened
// (Self: config.Config.SelfMatch, as the rest of magnum tells your PRs;
// nil: none is yours); on anyone else's the reply there is refused, since
// magnum would take the App's reply as that author's answer. Hold, asked
// of such a reply of text in the thread whose first comment is root before
// it goes out (on a dry run too), names what holds it back (problems: a
// fix run in flight on the pull request, whose fixer's pane answers
// magnum's threads itself; a registry that cannot be read, which leaves
// that unknown) and what the output says of it (notes: the fixer's open
// choice in that thread, which the reply answers). nil holds nothing back
// and says nothing. The CLI reads magnum's registry and the factory's for
// it (cli/comment_hold.go). DryRun reads and checks everything and posts
// nothing.
type CommentOptions struct {
	Owner, Repo    string
	Number         int
	ReplyTo        int64
	RequestReviews []string
	Title          *string
	Login          string
	Identity       string
	MagnumLogins   []string
	Self           func(login string) bool
	Hold           func(ctx context.Context, root int64, text string) (problems, notes []string)
	DryRun         bool
}

// needsBody reports whether o posts a comment whatever it is given: on the
// conversation (no flag) or as a reply. With only a title or review
// requests a comment is optional.
func (o CommentOptions) needsBody() bool {
	return o.ReplyTo != 0 || (o.Title == nil && len(o.RequestReviews) == 0)
}

// Check is the outcome RunComment refuses o with (ok false) before it
// reads anything: what the line got wrong (the pull request, the comment
// id, the title, a login) is StatusInvalid, exit 2, the caller's to fix;
// no App login is the caller's own error.
func (o CommentOptions) Check() (out CommentOutcome, ok bool) {
	out = o.outcome()
	if o.Login == "" {
		out.Status, out.Message = StatusError, "no App login to post as"
		return out, false
	}
	var problems []string
	switch {
	case !ownerRe.MatchString(o.Owner) || !repoRe.MatchString(o.Repo) || o.Repo == "." || o.Repo == "..":
		problems = append(problems, fmt.Sprintf("the repository %q is not owner/name", o.Owner+"/"+o.Repo))
	case o.Number < 1:
		problems = append(problems, fmt.Sprintf("the pull request number %d is not 1 or more", o.Number))
	}
	if o.ReplyTo < 0 {
		problems = append(problems, fmt.Sprintf("--reply-to %d is not a comment id (1 or more)", o.ReplyTo))
	}
	if o.Title != nil {
		problems = append(problems, titleProblems(strings.TrimSpace(*o.Title))...)
	}
	for _, l := range o.RequestReviews {
		if !github.ValidLogin(strings.TrimSpace(l)) {
			problems = append(problems, fmt.Sprintf("--request-review %q is no person's login: GitHub asks people for a review by their login "+
				"(no @, no [bot], no team)", l))
		}
	}
	if len(problems) > 0 {
		out.Status, out.Problems = StatusInvalid, problems
		return out, false
	}
	return out, true
}

// CheckText is Check with text, the comment read from stdin, checked
// too: one is needed for the conversation and for a reply, and it follows
// fix-reply's rules (not empty, no magnum marker, no local path, not too
// long once marked). The caller asks it before it mints a token.
func (o CommentOptions) CheckText(text []byte) (out CommentOutcome, ok bool) {
	if out, ok = o.Check(); !ok {
		return out, false
	}
	var problems []string
	switch hasText := strings.TrimSpace(string(text)) != ""; {
	case o.needsBody() && !hasText:
		problems = []string{"the comment is empty: pass it on standard input (a pipe or a heredoc)"}
	case hasText:
		problems = checkSigned(string(text), CommentMarker, "magnum comment", "the comment", "the comment marker")
	}
	if len(problems) > 0 {
		out.Status, out.Problems = StatusInvalid, problems
		return out, false
	}
	return out, true
}

// titleProblems is what is wrong with title, trimmed, as a pull request's
// new title (nil: none).
func titleProblems(title string) []string {
	switch {
	case title == "":
		return []string{"the title is empty: give --title the new title"}
	case strings.ContainsAny(title, "\r\n"):
		return []string{"the title is more than one line"}
	case utf8.RuneCountInString(title) > maxTitle:
		return []string{fmt.Sprintf("the title is %d characters; GitHub takes at most %d", utf8.RuneCountInString(title), maxTitle)}
	case strings.Contains(title, anyMarker):
		return []string{fmt.Sprintf("the title carries a %s… marker: leave it out", anyMarker)}
	case localPath(title) != "":
		return []string{strings.Replace(localPathProblem(title), "body", "the title", 1)}
	}
	return nil
}

// outcome is the outcome of o with nothing done yet.
func (o CommentOptions) outcome() CommentOutcome {
	return CommentOutcome{PR: fmt.Sprintf("%s/%s#%d", o.Owner, o.Repo, o.Number), Identity: o.Identity, As: o.Login}
}

// CommentGitHub is what RunComment reads and writes on GitHub
// (*github.Client, as the watch's fixer App).
type CommentGitHub interface {
	FixReplyGitHub
	RecentReviews(ctx context.Context, owner, repo string, number int, stop func(github.Review) bool) ([]github.Review, bool, error)
	Pull(ctx context.Context, owner, repo string, number int) (github.Pull, error)
	RequestReviewers(ctx context.Context, owner, repo string, number int, logins []string) error
	UpdatePullTitle(ctx context.Context, owner, repo string, number int, title string) (github.Pull, error)
}

// Posted is one post RunComment made, or (Already) a comment it found
// already there from an earlier run: what the caller records.
type Posted struct {
	Kind      string   // PostConversation, PostReply, PostTitle or PostReviewRequest
	CommentID int64    // the comment's (PostConversation, PostReply)
	Thread    int64    // the first comment of the reply's thread (PostReply)
	URL       string   // the comment's link; the pull request's for a title or a review request
	Reviewers []string // the logins asked (PostReviewRequest)
	Already   bool     // the comment was there already: nothing posted now
	Fix       bool     // a fix reply in a thread magnum's review started (FixReplyMarker)
	// Author is who GitHub shows wrote the comment when that is not the
	// App (Account form; "an account it does not name" when it named
	// none): a wrong login in the config, or a post under a person's
	// login. "" when it is the App.
	Author string
}

// CommentPart is the comment of an outcome: on the conversation or a
// reply in the thread of Thread (its first comment), its id and link,
// posted, found already there, or (dry run) planned. Fix says the reply
// is a fix reply, signed with FixReplyMarker: the thread is one magnum's
// review started, and magnum takes the reply as the author's answer.
type CommentPart struct {
	Kind    string `json:"kind"`
	Thread  int64  `json:"thread,omitempty"`
	ID      int64  `json:"id,omitempty"`
	URL     string `json:"url,omitempty"`
	Already bool   `json:"already"`
	Planned bool   `json:"planned,omitempty"`
	Fix     bool   `json:"fix,omitempty"`
	// Author is who GitHub shows wrote the comment posted when that is not
	// the App (Posted.Author), or who wrote the fix reply found already
	// there when fix-reply posted it as the PR's author (a gh fixer); ""
	// when it is the App.
	Author string `json:"author,omitempty"`
}

// TitlePart is the title of an outcome: changed, already so, or planned.
type TitlePart struct {
	Changed bool `json:"changed"`
	Already bool `json:"already"`
	Planned bool `json:"planned,omitempty"`
}

// ReviewRequestPart is the review requests of an outcome: the logins
// asked (or, planned, to ask) and the ones asked already, whom it skipped.
type ReviewRequestPart struct {
	Requested []string `json:"requested"`
	Already   []string `json:"already"`
	Planned   bool     `json:"planned,omitempty"`
}

// CommentOutcome is what RunComment printed: a status (StatusPosted,
// StatusAlreadyPosted, StatusDryRun, StatusInvalid or StatusError), the
// pull request, the identity and the login it posts as, and each part
// done, found done or planned. Notes are what the line says of the
// comment beside it (CommentOptions.Hold's: the fixer's open choice a fix
// reply answers). Event is the CLI's note of a registry record it could
// not write.
type CommentOutcome struct {
	Status         string             `json:"status"`
	Message        string             `json:"message,omitempty"`
	Problems       []string           `json:"problems,omitempty"`
	PR             string             `json:"pr"`
	Identity       string             `json:"identity,omitempty"`
	As             string             `json:"as,omitempty"`
	Comment        *CommentPart       `json:"comment,omitempty"`
	Notes          []string           `json:"notes,omitempty"`
	Title          *TitlePart         `json:"title,omitempty"`
	ReviewRequests *ReviewRequestPart `json:"review_requests,omitempty"`
	Event          string             `json:"event,omitempty"`
}

// ExitCode is 0 when everything is on GitHub (posted, already there) or a
// dry run checked it, 2 when the comment or the line must change, and 1
// otherwise: something could not be confirmed, so run the same line with
// the same text again.
func (o CommentOutcome) ExitCode() int {
	switch o.Status {
	case StatusPosted, StatusAlreadyPosted, StatusDryRun:
		return 0
	case StatusInvalid:
		return 2
	}
	return 1
}

// parts says each part of o in a few words (ids and links, no text), the
// comment's notes after it.
func (o CommentOutcome) parts() []string {
	var out []string
	if c := o.Comment; c != nil {
		where, there := "a comment on the conversation", "the comment is already on the conversation"
		if c.Kind == PostReply {
			reply := "reply"
			if c.Fix {
				reply = "fix reply"
			}
			where, there = fmt.Sprintf("a %s in the thread of comment %d", reply, c.Thread), fmt.Sprintf("the %s is already in the thread of comment %d", reply, c.Thread)
		}
		switch {
		case c.Already && c.Author != "":
			out = append(out, there+", by "+c.Author+": "+c.URL)
		case c.Already:
			out = append(out, there+": "+c.URL)
		case c.Planned && c.Fix:
			out = append(out, "would post "+where+", signed with the fix marker: magnum's next poll takes it as the author's answer and starts a reply round")
		case c.Planned:
			out = append(out, "would post "+where)
		case c.ID != 0 && c.Author != "":
			out = append(out, "posted "+where+", which GitHub shows by "+c.Author+": "+c.URL)
		case c.ID != 0:
			out = append(out, "posted "+where+": "+c.URL)
		}
		out = append(out, o.Notes...)
	}
	if t := o.Title; t != nil {
		switch {
		case t.Already:
			out = append(out, "the title is already so")
		case t.Planned:
			out = append(out, "would change the title")
		case t.Changed:
			out = append(out, "changed the title")
		}
	}
	if r := o.ReviewRequests; r != nil {
		if len(r.Requested) > 0 {
			verb := "requested"
			if r.Planned {
				verb = "would request"
			}
			out = append(out, verb+" a review from "+strings.Join(r.Requested, ", "))
		}
		if len(r.Already) > 0 {
			out = append(out, "a review is already requested from "+strings.Join(r.Already, ", "))
		}
	}
	return out
}

// Summary is the outcome in one line (ids and links, no comment or title
// text).
func (o CommentOutcome) Summary() string {
	parts := strings.Join(o.parts(), "; ")
	done := ""
	if parts != "" {
		done = "; done before it, as " + o.As + ": " + parts
	}
	switch o.Status {
	case StatusPosted, StatusAlreadyPosted:
		return "as " + o.As + ": " + parts
	case StatusDryRun:
		return fmt.Sprintf("dry run as %s (identity %s): nothing posted; %s", o.As, o.Identity, parts)
	case StatusInvalid:
		n := textx.Count(len(o.Problems), "problem", "problems")
		if done == "" {
			return fmt.Sprintf("refused (%s); nothing posted: %s", n, strings.Join(o.Problems, "; "))
		}
		return fmt.Sprintf("refused (%s): %s%s", n, strings.Join(o.Problems, "; "), done)
	}
	return o.Message + done
}

// RunComment does what o names on its pull request as the App o.Login
// (gh is its client): text, when it says something, as a reply in the
// thread of o.ReplyTo (to its first comment) or on the conversation; then
// the title; then the review requests. The text is signed with
// CommentMarker, magnum's own word, except a reply in a thread magnum's
// review started (replyTarget): that is the author's answer to magnum's
// finding, signed with FixReplyMarker as the fixer's replies are, so the
// daemon's poll takes it as the author's reply and starts a reply round,
// and every other reader as the fixer's answer. Everything is checked
// before the first write: the line and text (fix-reply's rules: empty, a
// magnum marker, a local path, too long once marked with the longer
// comment marker), the pull request (its author is never asked for a
// review), the comment id (one of this pull request's), and for a fix
// reply what o.Hold says holds it back (its notes go into the outcome's
// Notes, said with the comment). A comment the same as one of the
// App's already there with nobody else's after it (postedLast; on the
// conversation nobody else's review either, reviewedSince; in magnum's
// thread fix-reply's with the same words as the PR's author too) is not
// posted again, a title already so is not sent, and a login asked already
// is skipped, so after an unclear failure the same line runs again safely.
// GitHub must show the App as each comment's author: another account
// there is StatusInvalid (otherAuthor) and nothing more goes out, and the
// newest copy of the same comment found by another account is
// StatusInvalid before the first write (alreadyByOther). onPosted
// (nil: none) hears of each post, with the author GitHub showed when it is
// not the App, and of a comment of the App's found already there.
func RunComment(ctx context.Context, gh CommentGitHub, o CommentOptions, text []byte, onPosted func(Posted)) CommentOutcome {
	out, ok := o.CheckText(text)
	if !ok {
		return out
	}
	if onPosted == nil {
		onPosted = func(Posted) {}
	}
	hasText := strings.TrimSpace(string(text)) != ""
	var problems []string
	var title string
	if o.Title != nil {
		title = strings.TrimSpace(*o.Title)
	}
	logins := uniqueLogins(o.RequestReviews)

	var pr github.Pull
	read := false
	pull := func() (github.Pull, error) { // read once, when a part needs it
		if read {
			return pr, nil
		}
		p, err := gh.Pull(ctx, o.Owner, o.Repo, o.Number)
		if err != nil {
			return github.Pull{}, fmt.Errorf("read the pull request: %w", err)
		}
		pr, read = p, true
		return pr, nil
	}
	if o.Title != nil || len(logins) > 0 {
		if _, err := pull(); err != nil {
			out.Status, out.Message = StatusError, err.Error()
			return out
		}
		for _, l := range logins {
			if github.SameAccount(l, pr.Author) {
				problems = append(problems, fmt.Sprintf("%s opened %s: GitHub asks no pull request's author for a review", pr.Author, out.PR))
			}
		}
	}
	body := signedBody(string(text), CommentMarker)
	var target signedTarget
	var plan replyPlan // a reply's
	if hasText {
		var found []string
		var err error
		if o.ReplyTo != 0 {
			plan, err = o.replyTarget(ctx, gh, string(text), pull)
			target, body, found = plan.target, plan.body, plan.problems
		} else {
			target, found, err = findSigned(ctx, gh, o.Owner, o.Repo, o.Number, 0, true, body, o.mine)
		}
		if err == nil && o.ReplyTo == 0 && target.Already != nil {
			var later bool
			if later, err = o.reviewedSince(ctx, gh, target.Already.CreatedAt); later {
				target.Already = nil // a new round: the same words go out again
			}
		}
		if err != nil {
			out.Status, out.Message = StatusError, err.Error()
			return out
		}
		problems = append(problems, found...)
		if f := target.Other; f != nil {
			problems = append(problems, o.alreadyByOther(*f))
		}
	}
	if len(problems) > 0 {
		out.Status, out.Problems = StatusInvalid, problems
		return out
	}

	// The plan: every part, what of it is so already.
	if hasText {
		kind := PostConversation
		if o.ReplyTo != 0 {
			kind = PostReply
		}
		out.Comment = &CommentPart{Kind: kind, Thread: target.Thread, Planned: o.DryRun, Fix: plan.fix}
		out.Notes = plan.notes
		if a := target.Already; a != nil {
			out.Comment.ID, out.Comment.URL, out.Comment.Already = a.ID, a.URL, true
			if !o.mine(a.Author) {
				out.Comment.Author = a.Author // fix-reply's, as the PR's author
			}
		}
	}
	prURL := cmp.Or(pr.URL, fmt.Sprintf("https://github.com/%s/%s/pull/%d", o.Owner, o.Repo, o.Number))
	titleSo := o.Title != nil && pr.Title == title
	var ask, asked []string
	for _, l := range logins {
		if slices.ContainsFunc(pr.RequestedReviewers, func(r string) bool { return github.SameAccount(r, l) }) {
			asked = append(asked, l)
		} else {
			ask = append(ask, l)
		}
	}
	if o.DryRun {
		if o.Title != nil {
			out.Title = &TitlePart{Already: titleSo, Planned: true}
		}
		if len(logins) > 0 {
			out.ReviewRequests = &ReviewRequestPart{Requested: nonNil(ask), Already: nonNil(asked), Planned: true}
		}
		out.Status = StatusDryRun
		return out
	}

	// The writes, in order; each failure says what went out before it.
	fail := func(what string, err error) CommentOutcome {
		if apiErr, ok := errors.AsType[*github.APIError](err); ok && apiErr.Status == 422 {
			out.Status, out.Problems = StatusInvalid, []string{fmt.Sprintf("GitHub refused %s: %v", what, err)}
			return out
		}
		out.Status, out.Message = StatusError, err.Error()
		return out
	}
	if !o.postComment(ctx, gh, &out, target, body, onPosted) {
		return out
	}
	if o.Title != nil {
		if !titleSo {
			if _, err := gh.UpdatePullTitle(ctx, o.Owner, o.Repo, o.Number, title); err != nil {
				return fail("the title", fmt.Errorf("change the title: %w", err))
			}
			onPosted(Posted{Kind: PostTitle, URL: prURL})
		}
		out.Title = &TitlePart{Changed: !titleSo, Already: titleSo}
	}
	if len(logins) > 0 {
		if len(ask) > 0 {
			if err := gh.RequestReviewers(ctx, o.Owner, o.Repo, o.Number, ask); err != nil {
				return fail("to request a review from "+strings.Join(ask, ", "), fmt.Errorf("request the reviews: %w", err))
			}
			onPosted(Posted{Kind: PostReviewRequest, URL: prURL, Reviewers: ask})
		}
		out.ReviewRequests = &ReviewRequestPart{Requested: nonNil(ask), Already: nonNil(asked)}
	}
	out.Status = StatusAlreadyPosted
	if (out.Comment != nil && !out.Comment.Already) || (out.Title != nil && out.Title.Changed) || len(ask) > 0 {
		out.Status = StatusPosted
	}
	return out
}

// postComment does the comment part of out (none: nothing to do): one
// found already there is told to onPosted when it is the App's own (a fix
// reply fix-reply posted as the PR's author is never this command's post,
// so nothing records it), else body goes to target and onPosted hears of
// it. It reports false when RunComment stops there, with out saying why: a
// post that failed (StatusError), or GitHub showing it by another account
// than the App (StatusInvalid, otherAuthor).
func (o CommentOptions) postComment(ctx context.Context, gh CommentGitHub, out *CommentOutcome, target signedTarget, body string,
	onPosted func(Posted)) bool {
	c := out.Comment
	switch {
	case c == nil:
	case c.Already && c.Author == "":
		onPosted(Posted{Kind: c.Kind, CommentID: c.ID, Thread: c.Thread, URL: c.URL, Already: true, Fix: c.Fix})
	case c.Already: // fix-reply's answer as the PR's author: nothing to record
	default:
		posted, err := postSigned(ctx, gh, o.Owner, o.Repo, o.Number, target, body)
		if err != nil {
			out.Comment = nil
			out.Status, out.Message = StatusError, err.Error()
			return false
		}
		if !o.mine(posted.Author) {
			c.ID, c.URL, c.Author = posted.ID, posted.URL, cmp.Or(posted.Author, "an account it does not name")
			onPosted(Posted{Kind: c.Kind, CommentID: c.ID, Thread: c.Thread, URL: c.URL, Author: c.Author, Fix: c.Fix})
			out.Status, out.Problems = StatusInvalid, []string{o.otherAuthor(posted, c.Author)}
			return false
		}
		c.ID, c.URL = posted.ID, posted.URL
		onPosted(Posted{Kind: c.Kind, CommentID: c.ID, Thread: c.Thread, URL: c.URL, Fix: c.Fix})
	}
	return true
}

// otherAuthor is the problem of a comment GitHub shows by by, not by the
// App o.Login. The token is the App's, so another App there means login of
// the identity is wrong in the config: once it names that App, the same
// line finds the comment and posts nothing twice. A person, or no account
// named, means it went out under someone's login: delete it. Neither asks
// to run the line again as it is, which would post it again.
func (o CommentOptions) otherAuthor(posted signedFound, by string) string {
	head := fmt.Sprintf("GitHub shows comment %d (%s) by %s, not %s: ", posted.ID, posted.URL, by, o.Login)
	if strings.HasSuffix(strings.ToLower(posted.Author), "[bot]") {
		return head + fmt.Sprintf("the App's token posted it, so login of [[identity]] %s is wrong; set it to %s and run the same line again "+
			"(it finds the comment and posts nothing twice)", o.Identity, posted.Author)
	}
	return head + "it went out under a person's login, not the App's; delete it on GitHub and do not run it again until magnum identities check passes"
}

// alreadyByOther is the problem of the same comment found on the pull
// request by found.Author, not by the App o.Login: an earlier run posted
// it under another account (a person's login, or the App of a login the
// config named before). Only the App's own comments count as already
// there, so posting would add another copy on every run.
func (o CommentOptions) alreadyByOther(found signedFound) string {
	by := cmp.Or(found.Author, "an account GitHub does not name")
	return fmt.Sprintf("the same comment is already on the pull request: GitHub shows comment %d (%s) by %s, not %s, so an earlier run posted it "+
		"under another account; nothing posted: delete it on GitHub, and once magnum identities check passes the same line posts it as the App",
		found.ID, found.URL, by, o.Login)
}

// reviewedSince reports whether someone other than the App o.Login
// submitted a review of the pull request after at: GitHub makes every
// review comment, a reply in a thread too, part of a review, and none of
// them is a comment on the conversation, so without this a colleague's
// review between two rounds would leave the App's same words of the next
// round taken for a retry's. It reads the reviews from the newest back to
// the first one submitted before at, so a pull request's many reviews never
// hide one; a list cut short before it reached one may: true. A review not
// submitted yet has no time and counts for nothing, and neither does the fix
// loop's seen note (seenNotes): the factory posts it while no fixer works,
// and it is no round of anyone's.
func (o CommentOptions) reviewedSince(ctx context.Context, gh CommentGitHub, at time.Time) (bool, error) {
	before := func(r github.Review) bool { return !r.SubmittedAt.IsZero() && r.SubmittedAt.Before(at) }
	reviews, complete, err := gh.RecentReviews(ctx, o.Owner, o.Repo, o.Number, before)
	if err != nil {
		return false, fmt.Errorf("read the pull request's reviews: %w", err)
	}
	var since []github.Review // submitted after at by someone other than the App
	for _, r := range reviews {
		if r.SubmittedAt.After(at) && !github.SameAccount(github.Account(r.AuthorLogin, r.AuthorType), o.Login) {
			since = append(since, r)
		}
	}
	if len(since) == 0 {
		return !complete, nil
	}
	switch notes, err := o.seenNotes(ctx, gh, since); {
	case err != nil:
		return false, err
	case !notes:
		return true, nil
	}
	return !complete, nil
}

// seenNotes reports whether every one of reviews is the fix loop's seen
// note: a review with no body by one of magnum's logins (o.MagnumLogins)
// whose comments, as the pull request's review threads show them, are at
// least one and all seen notes (IsSeenNote) by that login. Only reviews that
// can be one cost the read of the threads; any other review answers false
// without it. A review whose comments the threads do not show (a list cut
// short) is none. Threads that cannot be read leave it unknown: an error.
func (o CommentOptions) seenNotes(ctx context.Context, gh CommentGitHub, reviews []github.Review) (bool, error) {
	magnums := func(account string) bool {
		return slices.ContainsFunc(o.MagnumLogins, func(l string) bool { return github.SameAccount(l, account) })
	}
	for _, r := range reviews {
		if r.DatabaseID == 0 || r.State != "COMMENTED" || strings.TrimSpace(r.Body) != "" || !magnums(github.Account(r.AuthorLogin, r.AuthorType)) {
			return false, nil
		}
	}
	threads, _, err := gh.AllReviewThreads(ctx, o.Owner, o.Repo, o.Number)
	if err != nil {
		return false, fmt.Errorf("read the pull request's review threads: %w", err)
	}
	noted := map[int64]bool{} // the reviews whose comments are all seen notes, so far
	for _, t := range threads {
		for _, c := range t.AllComments() {
			if c.ReviewID == 0 {
				continue
			}
			note := IsSeenNote(c.Body) && magnums(github.Account(c.AuthorLogin, c.AuthorType))
			if was, seen := noted[c.ReviewID]; seen {
				note = note && was
			}
			noted[c.ReviewID] = note
		}
	}
	return !slices.ContainsFunc(reviews, func(r github.Review) bool { return !noted[r.DatabaseID] }), nil
}

// mine reports whether author (Account form) is the App o.Login.
func (o CommentOptions) mine(author string) bool { return github.SameAccount(author, o.Login) }

// magnumThread reports whether thread (its comments, oldest first) is one
// magnum's review started: its first comment is by one of o.MagnumLogins.
// The App's reply there answers magnum's finding for the author, and the
// daemon's poll, which reads no comment text, takes it as the author's
// reply (engine's repliesOf), so it goes out as a fix reply.
func (o CommentOptions) magnumThread(thread []github.ThreadComment) bool {
	root := thread[0]
	by := github.Account(root.AuthorLogin, root.AuthorType)
	return slices.ContainsFunc(o.MagnumLogins, func(l string) bool { return github.SameAccount(l, by) })
}

// replyPlan is a reply as replyTarget reads it: where it goes (target), its
// signed body, whether it is a fix reply, the problems that hold it back
// and the notes the line says of it.
type replyPlan struct {
	target   signedTarget
	body     string
	fix      bool
	problems []string
	notes    []string
}

// replyTarget reads where o's reply of text goes: the review thread that
// holds comment o.ReplyTo, read once (reviewThreadOf). In a thread magnum's
// review started (magnumThread) the pull request is read (pull, once): on
// one whose author is none of your logins (o.Self) the reply is refused,
// since magnum would take the App's reply there as that author's answer;
// on yours it is a fix reply (fix true): body is text signed with
// FixReplyMarker, the same words already there count as the retry's when
// the App wrote them or, for fix-reply under a gh fixer, the PR's author,
// and o.Hold names what holds it back and what to say of it when it would
// go out (not when it is there already). Anywhere else it is a comment of
// magnum's own, signed with CommentMarker, and only the App's copies
// count. A comment that is no review comment of the pull request is a
// problem; a failed read is err.
func (o CommentOptions) replyTarget(ctx context.Context, gh CommentGitHub, text string, pull func() (github.Pull, error)) (replyPlan, error) {
	all, problems, err := reviewThreadOf(ctx, gh, o.Owner, o.Repo, o.Number, o.ReplyTo)
	if err != nil || len(problems) > 0 {
		return replyPlan{problems: problems}, err
	}
	if !o.magnumThread(all) {
		body := signedBody(text, CommentMarker)
		return replyPlan{target: signedIn(all, body, o.mine), body: body}, nil
	}
	pr, err := pull()
	if err != nil {
		return replyPlan{}, err
	}
	if o.Self == nil || !o.Self(pr.Author) {
		by := cmp.Or(pr.Author, "ghost")
		return replyPlan{problems: []string{fmt.Sprintf("comment %d is in a thread magnum's review started on %s/%s#%d, a PR of %s's: magnum would "+
			"take the App's reply there as %s's answer; nothing posted: answer it on GitHub yourself", o.ReplyTo, o.Owner, o.Repo, o.Number, by, by)}}, nil
	}
	p := replyPlan{body: signedBody(text, FixReplyMarker), fix: true}
	p.target = signedIn(all, p.body, o.mine)
	if p.target.Other != nil && github.SameAccount(p.target.Other.Author, pr.Author) {
		p.target = signedIn(all, p.body, func(a string) bool { return o.mine(a) || github.SameAccount(a, pr.Author) })
	}
	if p.target.Already == nil && o.Hold != nil {
		p.problems, p.notes = o.Hold(ctx, p.target.Thread, text)
	}
	return p, nil
}

// uniqueLogins is logins trimmed, each once (any case), in order.
func uniqueLogins(logins []string) []string {
	var out []string
	for _, l := range logins {
		l = strings.TrimSpace(l)
		if !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, l) }) {
			out = append(out, l)
		}
	}
	return out
}

// nonNil is s, or an empty list for nil (JSON [] rather than null).
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
