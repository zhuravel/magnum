package fixwork

// The other reviewers' open items a fix job hands its fixer (the external
// file, ExternalFile, beside the fixer's report; the engine's spec 93),
// moved from the engine with the factory's fix start, its first reader
// there (DECISIONS "The factory's fix loop reads the PR's threads"): the
// file's content made from GitHub's lists of the PR's review threads,
// reviews and conversation (ExternalOf), with the waiting mark of the items
// a loop leaves alone (ExternalItems.Waiting) and the author's decisions on
// the fixer's calls (DecisionIn), its writer and its reader, and the words
// of a read that failed (UnreadCause). Only the repository's owners,
// members and collaborators and GitHub Apps count as reviewers
// (TrustedReplier): in a public repository anyone may comment, and the
// fixer acts on these items as the author. The bodies are PR text: they
// reach the fixer in the file, capped (ExternalBodyMax), and never the
// prompt, an event or a log. Both daemons make and read the file with this
// code; each reads GitHub as its watch's poll identity itself.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// ExternalBodyMax bounds a body in the external file, in characters,
	// as the threads file bounds a reply (pipeline's replyExcerptMax).
	ExternalBodyMax = 600
	// MagnumMarker starts every hidden marker magnum writes on GitHub (a
	// review's run marker, the status comment's, the fixer's; postreview's
	// anyMarker).
	MagnumMarker = "<!-- magnum:"
)

// ExternalItems is the file's content: the PR author (Account form), the
// login the fixer posts as (Fixer: a fixer App's login, else the author),
// and magnum's logins (FixerLogins, Account form, a fixer App's
// included), the only ones whose comments answer an item (the skill's look
// right before a reply checks them by name), the threads and the
// conversation.
type ExternalItems struct {
	Author       string           `json:"author"`
	Fixer        string           `json:"fixer,omitempty"`
	FixerLogins  []string         `json:"fixer_logins"`
	Threads      []ExternalThread `json:"threads"`
	Conversation []ExternalRemark `json:"conversation"`
	// Decisions are magnum's own threads that hold the author's decision on
	// a call the fixer left them there (fix_decide.go), as a thread of
	// Threads holds one: Decision set, at DecisionURL.
	Decisions []ExternalThread `json:"decisions,omitempty"`
	// Held are magnum's own threads a fix loop holds for the author's
	// decision (HeldThread: a reversal the loop goes on beside), which the
	// fixer leaves alone: no fix, no reply, no change of their lines either
	// way. A held thread that holds the author's decision is under Decisions
	// instead (Holding).
	Held []HeldThread `json:"held,omitempty"`
	// Called are magnum's own threads, by their first comment's id, in
	// which the fixer's call is still open (not in the file), which `magnum
	// fix --decide` answers.
	Called map[int64]bool `json:"-"`
}

// HeldThread is one of magnum's own threads that a fix loop holds for the
// author (ExternalItems.Held): the REST id and link of its first comment,
// the finding's place (path and line) and priority. The factory's loop
// holds the thread of a reversal it goes on beside (a finding of magnum's
// re-review on the lines a local round had the fixer change in the cycle:
// the two reviews pull that code two ways, and only the author says which
// way it goes) until the author decides it there.
type HeldThread struct {
	CommentID int64  `json:"comment_id"`
	URL       string `json:"url"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Priority  string `json:"priority,omitempty"`
}

// Holding is x with held, the threads a loop holds (HeldThread), as Held,
// but for those that hold the author's decision (Decisions), which it
// returns apart (decided): the fixer builds those, so the hold on them
// lifts.
func (x ExternalItems) Holding(held []HeldThread) (ExternalItems, []HeldThread) {
	x.Held = nil
	var decided []HeldThread
	for _, h := range held {
		if slices.ContainsFunc(x.Decisions, func(t ExternalThread) bool { return t.CommentID == h.CommentID }) {
			decided = append(decided, h)
			continue
		}
		x.Held = append(x.Held, h)
	}
	return x, decided
}

// ExternalThread is an unresolved review thread another reviewer started:
// the REST id and link of its first comment (a reply goes to that id),
// where it is (its line, else its original line), whether it is outdated
// and answered, and its comments, oldest first: in a long thread the first
// and the newest GitHub lists (github.Thread.AllComments), Omitted
// counting the ones between them that the file leaves out. Decision says
// that the thread holds the author's decision on a call the fixer left them
// there (fix_decide.go), at DecisionURL (its last comment but for any the
// fixer may have written since): not answered, the fixer builds it. Waits
// says that an earlier loop was handed it and it waits for the author
// (FixState.Waits): the fixer leaves it alone. Called (not in the file)
// says that the fixer's call there is still open, which `magnum fix
// --decide` answers.
type ExternalThread struct {
	CommentID   int64  `json:"comment_id"`
	URL         string `json:"url"`
	Path        string `json:"path"`
	Line        int    `json:"line,omitempty"`
	Outdated    bool   `json:"outdated"`
	Answered    bool   `json:"answered"`
	Decision    bool   `json:"decision,omitempty"`
	DecisionURL string `json:"decision_url,omitempty"`
	Waits       bool   `json:"waits,omitempty"`
	// TwinURL is the author's decision in another thread on the same line
	// (Twinned), which counts here too, as far as it answers this one.
	TwinURL  string            `json:"twin_decision_url,omitempty"`
	Comments []ExternalComment `json:"comments"`
	Omitted  int               `json:"omitted,omitempty"`
	Called   bool              `json:"-"`
	// TwinAt (not in the file) is when the author made the decision at
	// TwinURL, which the look reads.
	TwinAt time.Time `json:"-"`
	// Side (not in the file) is the side of the diff the thread is on
	// (github.Thread.DiffSide), "FILE" for one on the whole file: a line of
	// the old file and one of the new file can have the same number, and a
	// whole file's thread reads as one of line 1.
	Side string `json:"-"`
	// Accepted (not in the file): its reviewer approved the PR after its
	// latest word (AcceptedBy), which the look reads.
	Accepted bool `json:"-"`
}

// ExternalComment is one comment of an ExternalThread: its REST id and
// link, its author (Account form, "ghost" for none), its body (an
// excerpt), when it was made, and whether it carries the fixer's marker.
type ExternalComment struct {
	ID        int64  `json:"id"`
	URL       string `json:"url,omitempty"`
	Author    string `json:"author"`
	Body      string `json:"body"`
	Truncated bool   `json:"truncated,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	Fix       bool   `json:"fix,omitempty"`
	// Comment says it carries the comment marker (postreview.IsComment):
	// a comment `magnum comment` posted for a chat session as the fixer's
	// App, magnum's own word.
	Comment bool `json:"comment,omitempty"`
}

// ExternalRemark is a review body (Kind "review", with its State) or a
// conversation comment (Kind "comment") of another reviewer: its REST id,
// link, author, time and body (an excerpt), whether the fixer answered it
// already (a later comment of its links it), and whether it waits for the
// author (Waits, as an ExternalThread's).
type ExternalRemark struct {
	Kind      string `json:"kind"`
	ID        int64  `json:"id"`
	URL       string `json:"url"`
	Author    string `json:"author"`
	State     string `json:"state,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	EditedAt  string `json:"edited_at,omitempty"`
	Body      string `json:"body"`
	Truncated bool   `json:"truncated,omitempty"`
	Answered  bool   `json:"answered"`
	Waits     bool   `json:"waits,omitempty"`
	// Accepted (not in the file): its reviewer approved the PR after its
	// last edit (AcceptedBy), which the look reads. Latest (not in the file
	// either) is when it got its latest word: its last edit, else when it
	// was made.
	Accepted bool      `json:"-"`
	Latest   time.Time `json:"-"`
}

// ChangesAt is, for a review body that requests changes, when it got its
// latest word (openItem.ChangesAt, PushedBack); zero for any other remark,
// and for one read back from a file.
func (r ExternalRemark) ChangesAt() time.Time {
	if r.Kind != ItemReview || r.State != "CHANGES_REQUESTED" {
		return time.Time{}
	}
	return r.Latest
}

// Unanswered counts the items of x that nobody answered: threads and
// conversation.
func (x ExternalItems) Unanswered() (threads, conversation int) {
	for _, t := range x.Threads {
		if !t.Answered {
			threads++
		}
	}
	for _, r := range x.Conversation {
		if !r.Answered {
			conversation++
		}
	}
	return threads, conversation
}

// Waiting is x with its threads and conversation items whose key
// (fix_open_items.go) is one of keys marked Waits (FixState.Waits), on
// copies of its lists: the read a look hands a job is the look's too. A
// pushback key among keys (pushbackKey) marks the change requests of its
// reviewer made after its time, as the look's sort holds them for you
// (pushback): a later cycle reads GitHub again, and one that came while
// the loop ran waits for you too. A call's key among keys
// (fixwork.CallKeys: the fixer's call that waits beside the loop,
// fix_beside.go) marks its thread by its first comment, whatever its latest
// comment is, unless the thread holds your decision, the fixer's to build.
func (x ExternalItems) Waiting(keys []string) ExternalItems {
	if len(keys) == 0 {
		return x
	}
	pushbacks, calls := PushbacksOf(keys), CallRoots(keys) // fix_open_needs.go, fix_beside.go
	x.Threads, x.Conversation = slices.Clone(x.Threads), slices.Clone(x.Conversation)
	for i, t := range x.Threads {
		if len(t.Comments) > 0 && slices.Contains(keys, ThreadKey(t.CommentID, t.Comments[len(t.Comments)-1].ID)) || calls[t.CommentID] && !t.Decision {
			x.Threads[i].Waits = true
		}
	}
	for i, r := range x.Conversation {
		if slices.Contains(keys, RemarkKey(r)) || PushedBack(pushbacks, r.Author, r.ChangesAt()) {
			x.Conversation[i].Waits = true
		}
	}
	return x
}

// Twinned is x with each unanswered thread that holds no decision of the
// author's, while another on the same path and line does (AllDecisions, the
// one decided last), marked with that decision (TwinURL) and no longer
// waiting: two
// reviewers who say the same of a line get one decision. The fixer judges
// how far it answers this thread, and asks only for what is missing. A
// thread whose reviewer approved since (Accepted) asks nothing more and
// stays as it is. The lists of x are copied.
func (x ExternalItems) Twinned() ExternalItems {
	decided := x.AllDecisions()
	x.Threads = slices.Clone(x.Threads)
	for i, t := range x.Threads {
		if t.Decision || t.Answered || t.Accepted || t.Line <= 0 {
			continue
		}
		for _, d := range decided {
			if at := decisionAt(d); d.sameLine(t) && d.DecisionURL != "" && (x.Threads[i].TwinURL == "" || at.After(x.Threads[i].TwinAt)) {
				x.Threads[i].TwinURL, x.Threads[i].TwinAt, x.Threads[i].Waits = d.DecisionURL, at, false
			}
		}
	}
	return x
}

// sameLine reports whether t and o are on one line of one file: on the same
// side of the diff, and both on a line of today's diff or both outdated,
// since an outdated thread keeps the number its line had.
func (t ExternalThread) sameLine(o ExternalThread) bool {
	return t.Path == o.Path && t.Line == o.Line && t.Side == o.Side && t.Outdated == o.Outdated
}

// Decided are the threads of x that hold the author's decision
// (AllDecisions) and those a decision in a twin thread counts for
// (TwinURL).
func (x ExternalItems) Decided() []ExternalThread {
	out := slices.Clone(x.AllDecisions())
	for _, t := range x.Threads {
		if t.TwinURL != "" && !t.Decision {
			out = append(out, t)
		}
	}
	return out
}

// decisionAt is when the comment of thread t that is the author's decision
// (DecisionURL) was made; zero when t does not list it.
func decisionAt(t ExternalThread) time.Time {
	for _, c := range t.Comments {
		if c.URL == t.DecisionURL {
			at, _ := time.Parse(time.RFC3339, c.CreatedAt)
			return at
		}
	}
	return time.Time{}
}

// AllDecisions are the threads of x that hold the author's decision on a call
// the fixer left them: other reviewers' (Threads, Decision set), then
// magnum's own (Decisions).
func (x ExternalItems) AllDecisions() []ExternalThread {
	out := slices.DeleteFunc(slices.Clone(x.Threads), func(t ExternalThread) bool { return !t.Decision })
	return append(out, x.Decisions...)
}

// ExcerptOf is s trimmed and cut to ExternalBodyMax characters, and
// whether it was cut.
func ExcerptOf(s string) (string, bool) {
	s = strings.TrimSpace(s)
	c := textx.Clip(s, ExternalBodyMax)
	return c, c != s
}

// RFC3339 is t in UTC ("" for the zero time).
func RFC3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// ReplyTarget is the item a fixer's issue comment answers: the line under
// its quote (skills/magnum-fix/SKILL.md, section 6), the first line that is
// neither blank nor quoted ("> …"), trimmed; "" when there is none. A link
// to another item in its quote or its reply is not its target.
func ReplyTarget(body string) string {
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ">") {
			continue
		}
		return line
	}
	return ""
}

// ExternalInput is what ExternalOf makes the file of: the PR's review
// threads, its reviews and its conversation comments as GitHub listed them
// (CommentsComplete false when the comments stop short of the oldest one
// that matters, github.Client.IssueComments), the PR author and magnum's
// logins (Account form; fixLogins).
type ExternalInput struct {
	Threads          []github.Thread
	Reviews          []github.Review
	Comments         []github.PRComment
	CommentsComplete bool
	Author           string
	Own              []string
	// Markers are [pipeline] quiet_markers, and Resolvers the fixer's
	// logins (Account form), whose resolution of another reviewer's thread
	// does not close it: the look's part of the read (externalReadOf),
	// which ExternalOf does not use.
	Markers   []string
	Resolvers []string
	// AppFixer says the watch's fixer acts as a dedicated App, whose
	// resolution GitHub names no one for (a review thread's resolvedBy is
	// a User): a person's thread resolved by no one named is the fixer's.
	AppFixer bool
	// Calls are the threads, by their first comment's id, in which the
	// fixer left the author a call that the loop's record still asks for,
	// with when it made each (fixerCalls).
	Calls map[int64]time.Time
	// Busy says whether a fix run of the PR was at work at a time
	// (fixBusy; nil: none ever was).
	Busy func(time.Time) bool
}

// OwnWord reports whether a review body or comment by the author is the
// author's own word: no magnum marker in it (the fixer's replies, a status
// comment or a review posted as the author's own login are magnum's). A
// magnum comment (postreview.CommentMarker) is the fixer App's, never the
// author's login, so it never is.
func OwnWord(body string) bool { return !strings.Contains(body, MagnumMarker) }

// ExternalOf makes the file's content from in, and counts the items it
// left out because an outsider wrote them. Only a reviewer counts: a GitHub
// App, or an owner, member or collaborator of the repository
// (TrustedReplier); the author and magnum's logins always do. A thread is
// another reviewer's when it is unresolved and a reviewer other than the
// author and magnum's logins started it; its comments are the reviewers'
// among all GitHub listed (its first and its newest:
// github.Thread.AllComments), and it is answered when the latest of them is
// the author's, the fixer's included, or carries the fixer's marker or the
// comment marker of a chat session's `magnum comment` (postreview.IsOwnAnswer)
// and comes from one of magnum's logins (the marker in anyone else's
// comment answers nothing), unless it holds the author's
// decision (DecisionIn): their own word after the fixer's call there
// (in.Calls) while that call is open, which no word the fixer may have
// written since hides (in.Busy, under a gh fixer). One of magnum's own
// threads is no item, but one holding such a call: it is called while the
// call is open, and with the author's decision there it is one of the
// file's decisions (Decisions), read the same way. A review body or conversation
// comment is another reviewer's when a reviewer other than the author and
// magnum's logins wrote it, it says something (the body of a review that
// comments or requests changes: RemarkState) and it came after the author's last own
// word (OwnWord) among the reviews and the comments, or, when the comments
// stop short of that word (CommentsComplete false), after the oldest comment
// GitHub listed; it is answered when a later comment of the author or of
// magnum's logins carrying the fixer's marker, or of magnum's logins
// carrying the comment marker, names it as its target (ReplyTarget). A
// magnum comment is never a remark (magnum's logins write none) and never
// the author's word. A remark edited in place counts from its last edit, for
// both (its text is new: an answer to the old text answers nothing), and
// the file gives that time (edited_at). The conversation is oldest first.
// Each thread and remark says, for the look and not in the file, whether
// its reviewer (a thread's first comment's author) approved the PR after
// its latest word (accepted, AcceptedBy).
func ExternalOf(in ExternalInput) (ExternalItems, int) {
	p := externalPeople{in: in, busy: func(time.Time) bool { return false }} // a fixer App never posts as the author
	if !in.AppFixer && in.Busy != nil {
		p.busy = in.Busy
	}
	x := ExternalItems{Author: in.Author, FixerLogins: append([]string{}, in.Own...), Threads: []ExternalThread{}, Conversation: []ExternalRemark{}}
	decisions := ReviewerDecisions(in.Reviews)
	outside := p.threads(&x, decisions)
	outside += p.conversation(&x, decisions)
	return x, outside
}

// externalPeople is ExternalOf's input with who wrote what: magnum's logins
// (isOwn), the author (byAuthor), the reviewers who count (reviewer), how
// the file names an author (name), and busy, the times a word of the
// author's may be a gh fixer's.
type externalPeople struct {
	in   ExternalInput
	busy func(time.Time) bool
}

func (p externalPeople) isOwn(login, typ string) bool {
	a := github.Account(login, typ)
	return slices.ContainsFunc(p.in.Own, func(o string) bool { return github.SameAccount(o, a) })
}

func (p externalPeople) byAuthor(login, typ string) bool {
	return github.SameAccount(github.Account(login, typ), p.in.Author)
}

func (p externalPeople) reviewer(login, typ, association string) bool {
	return github.IsBot(typ, login) || TrustedReplier(association) || p.byAuthor(login, typ) || p.isOwn(login, typ)
}

func externalName(login, typ string) string { return cmp.Or(github.Account(login, typ), "ghost") }

// threads fills x's threads, and its decisions in magnum's own threads,
// from p's review threads (ExternalOf's doc), with the reviewers'
// decisions on the PR (decisions); it returns how many comments outsiders
// wrote that it left out.
func (p externalPeople) threads(x *ExternalItems, decisions map[string]github.Review) int {
	in, outside := p.in, 0
	for _, t := range in.Threads {
		all := t.AllComments()
		if t.Resolved || len(all) == 0 || p.byAuthor(all[0].AuthorLogin, all[0].AuthorType) {
			continue // resolved, or the author's own thread
		}
		cs := slices.DeleteFunc(slices.Clone(all), func(c github.ThreadComment) bool {
			return !p.reviewer(c.AuthorLogin, c.AuthorType, c.AuthorAssociation)
		})
		if p.isOwn(all[0].AuthorLogin, all[0].AuthorType) { // magnum's own: only the fixer's call there makes it the file's
			p.ownThread(x, t, all, cs)
			continue
		}
		outside += len(all) - len(cs)
		if len(cs) == 0 || cs[0].ID != all[0].ID {
			continue // an outsider started it
		}
		last := cs[len(cs)-1]
		et := threadOf(t, all, cs, externalName)
		et.Answered = p.byAuthor(last.AuthorLogin, last.AuthorType) || (postreview.IsOwnAnswer(last.Body) && p.isOwn(last.AuthorLogin, last.AuthorType))
		et.Accepted = AcceptedBy(decisions, github.Account(cs[0].AuthorLogin, cs[0].AuthorType), last.CreatedAt, cs)
		if at, ok := in.Calls[et.CommentID]; ok {
			var d *github.ThreadComment
			if et.Called, d = DecisionIn(cs, at, p.byAuthor, p.isOwn, p.busy); d != nil {
				et.Decision, et.Answered, et.DecisionURL = true, false, d.URL
			}
		}
		x.Threads = append(x.Threads, et)
	}
	return outside
}

// ownThread marks t, one of magnum's own threads (all its comments, cs the
// reviewers' among them), in x when the fixer's call there is still open
// (Called), and lists it under x's decisions when it holds the author's
// decision on that call.
func (p externalPeople) ownThread(x *ExternalItems, t github.Thread, all, cs []github.ThreadComment) {
	at, ok := p.in.Calls[all[0].ID]
	if !ok {
		return
	}
	called, d := DecisionIn(cs, at, p.byAuthor, p.isOwn, p.busy)
	if !called {
		return
	}
	if x.Called == nil {
		x.Called = map[int64]bool{}
	}
	x.Called[all[0].ID] = true
	if d != nil {
		et := threadOf(t, all, cs, externalName)
		et.Decision, et.DecisionURL = true, d.URL
		x.Decisions = append(x.Decisions, et)
	}
}

// since is when the author last gave their own word among p's reviews and
// comments, or, when the comments stop short of it, just before the oldest
// comment GitHub listed.
func (p externalPeople) since() time.Time {
	in := p.in
	var since time.Time
	for _, r := range in.Reviews {
		if p.byAuthor(r.AuthorLogin, r.AuthorType) && strings.TrimSpace(r.Body) != "" && OwnWord(r.Body) && r.SubmittedAt.After(since) {
			since = r.SubmittedAt
		}
	}
	for _, c := range in.Comments {
		if p.byAuthor(c.AuthorLogin, c.AuthorType) && OwnWord(c.Body) && c.CreatedAt.After(since) {
			since = c.CreatedAt
		}
	}
	if !in.CommentsComplete && len(in.Comments) > 0 {
		// Older items are beyond what GitHub listed of the conversation.
		if start := in.Comments[0].CreatedAt.Add(-time.Nanosecond); start.After(since) {
			since = start
		}
	}
	return since
}

// conversation fills x's conversation from p's reviews and comments
// (ExternalOf's doc), oldest first, with the reviewers' decisions on the PR
// (decisions); it returns how many remarks outsiders wrote that it left
// out.
func (p externalPeople) conversation(x *ExternalItems, decisions map[string]github.Review) int {
	in, outside, since := p.in, 0, p.since()
	type dated struct {
		at, text time.Time // when it was made, and its text (its last edit)
		r        ExternalRemark
	}
	var items []dated
	// other reports whether a remark is another reviewer's, after the
	// author's last own word; an outsider's is counted and left out.
	other := func(login, typ, association string, at time.Time) bool {
		if p.byAuthor(login, typ) || p.isOwn(login, typ) || !at.After(since) {
			return false
		}
		if !p.reviewer(login, typ, association) {
			outside++
			return false
		}
		return true
	}
	for _, r := range in.Reviews {
		if strings.TrimSpace(r.Body) == "" || !RemarkState(r.State) || !other(r.AuthorLogin, r.AuthorType, r.AuthorAssociation, later(r.SubmittedAt, r.EditedAt)) {
			continue
		}
		er := ExternalRemark{Kind: ItemReview, ID: r.DatabaseID, URL: r.URL, Author: externalName(r.AuthorLogin, r.AuthorType), State: r.State,
			CreatedAt: RFC3339(r.SubmittedAt), EditedAt: editedAt(r.SubmittedAt, r.EditedAt)}
		er.Body, er.Truncated = ExcerptOf(r.Body)
		items = append(items, dated{r.SubmittedAt, later(r.SubmittedAt, r.EditedAt), er})
	}
	for _, c := range in.Comments {
		if strings.TrimSpace(c.Body) == "" || !other(c.AuthorLogin, c.AuthorType, c.AuthorAssociation, later(c.CreatedAt, c.EditedAt)) {
			continue
		}
		er := ExternalRemark{Kind: ItemComment, ID: c.ID, URL: c.URL, Author: externalName(c.AuthorLogin, c.AuthorType), CreatedAt: RFC3339(c.CreatedAt),
			EditedAt: editedAt(c.CreatedAt, c.EditedAt)}
		er.Body, er.Truncated = ExcerptOf(c.Body)
		items = append(items, dated{c.CreatedAt, later(c.CreatedAt, c.EditedAt), er})
	}
	slices.SortStableFunc(items, func(a, b dated) int { return a.at.Compare(b.at) })
	for _, it := range items {
		it.r.Accepted, it.r.Latest = AcceptedBy(decisions, it.r.Author, it.text, nil), it.text
		it.r.Answered = it.r.URL != "" && slices.ContainsFunc(in.Comments, func(c github.PRComment) bool {
			own := p.isOwn(c.AuthorLogin, c.AuthorType)
			return c.CreatedAt.After(it.text) && ((postreview.IsFixReply(c.Body) && (p.byAuthor(c.AuthorLogin, c.AuthorType) || own)) ||
				(postreview.IsComment(c.Body) && own)) && ReplyTarget(c.Body) == it.r.URL
		})
		x.Conversation = append(x.Conversation, it.r)
	}
	return outside
}

// ReviewerDecisions are each reviewer's decision on the PR, by account
// (Account form, lower case), from reviews, every review GitHub listed
// (never the latest-reviews list, where a later reply in a thread shows an
// approval as a comment): their latest review that approves or requests
// changes. A review that only comments, a dismissed one and a pending one
// leave it as it was, as GitHub's review decision does.
func ReviewerDecisions(reviews []github.Review) map[string]github.Review {
	out := map[string]github.Review{}
	for _, r := range reviews {
		a := strings.ToLower(github.Account(r.AuthorLogin, r.AuthorType))
		if a == "" || r.State != "APPROVED" && r.State != "CHANGES_REQUESTED" {
			continue
		}
		if cur, ok := out[a]; !ok || !r.SubmittedAt.Before(cur.SubmittedAt) {
			out[a] = r
		}
	}
	return out
}

// AcceptedBy reports whether the decision of by (ReviewerDecisions)
// accepts an item of theirs whose latest word came at at, with the thread
// comments cs (none for a review body or comment): an approval submitted
// after it that holds none of cs (an approval's own inline comments are
// new asks). A change request after the approval takes it back.
func AcceptedBy(decisions map[string]github.Review, by string, at time.Time, cs []github.ThreadComment) bool {
	d, ok := decisions[strings.ToLower(by)]
	return ok && d.State == "APPROVED" && d.SubmittedAt.After(at) &&
		!slices.ContainsFunc(cs, func(c github.ThreadComment) bool { return c.ReviewID != 0 && c.ReviewID == d.DatabaseID })
}

// threadOf is the file's thread t, all its comments GitHub listed and cs
// the reviewers' among them (the first is its root), each comment's author
// named by name; not answered, and with no decision.
func threadOf(t github.Thread, all, cs []github.ThreadComment, name func(login, typ string) string) ExternalThread {
	root := cs[0]
	et := ExternalThread{CommentID: root.ID, URL: root.URL, Path: t.Path, Line: cmp.Or(t.Line, t.OriginalLine), Outdated: t.Outdated, Side: sideOf(t),
		Comments: []ExternalComment{}, Omitted: max(t.CommentCount-len(all), 0)}
	for _, c := range cs {
		ec := ExternalComment{ID: c.ID, URL: c.URL, Author: name(c.AuthorLogin, c.AuthorType), CreatedAt: RFC3339(c.CreatedAt), Fix: postreview.IsFixReply(c.Body),
			Comment: postreview.IsComment(c.Body)}
		ec.Body, ec.Truncated = ExcerptOf(c.Body)
		et.Comments = append(et.Comments, ec)
	}
	return et
}

// sideOf is t's ExternalThread.Side.
func sideOf(t github.Thread) string {
	if t.SubjectType == "FILE" {
		return t.SubjectType
	}
	return t.DiffSide
}

// editedAt is the file's edited_at of a remark made at made and last
// edited at edited: "" for one never edited after it was made.
func editedAt(made, edited time.Time) string {
	if !edited.After(made) {
		return ""
	}
	return RFC3339(edited)
}

// RemarkKey is the look's key of a remark of the file (fix_open_items.go):
// its id, and the time of its last edit when it was edited, so an edit
// makes a new key, as a new reply makes a thread's.
func RemarkKey(r ExternalRemark) string {
	key := fmt.Sprintf("remark:%d", r.ID)
	if r.EditedAt == "" {
		return key
	}
	if at, err := time.Parse(time.RFC3339, r.EditedAt); err == nil {
		return fmt.Sprintf("%s@%d", key, at.Unix())
	}
	return key + "@" + r.EditedAt
}

// RemarkState reports whether a review in state asks something of the
// author: one that comments or requests changes. A pending review is not
// posted, a dismissed one was taken back, and an approval asks for
// nothing: the fix skill gives it no verdict and no reply, so listed it
// was an item no loop could answer (a loop on a clean review that pushed
// nothing, then a leftover that needed the operator).
func RemarkState(state string) bool { return state == "COMMENTED" || state == "CHANGES_REQUESTED" }

// graphQLTypeRe is a GraphQL error type as GitHub names it (RATE_LIMIT,
// NOT_FOUND), the only part of a GraphQL error UnreadCause repeats.
var graphQLTypeRe = regexp.MustCompile(`^[A-Z_]{1,40}$`)

// UnreadCause is why the other reviewers' items could not be read, in a few
// words for the loop's row and its end, never an error's text: GitHub's
// rate limit, a time-out, an HTTP status, a GraphQL error type, else "a
// failed read".
func UnreadCause(err error) string {
	var api *github.APIError
	isAPI := errors.As(err, &api)
	switch {
	case errors.Is(err, github.ErrRateLimited):
		return "GitHub's rate limit"
	case errors.Is(err, context.DeadlineExceeded):
		return "a time-out"
	case isAPI && api.Status != 0:
		return fmt.Sprintf("HTTP %d", api.Status)
	case isAPI && len(api.Errors) > 0 && graphQLTypeRe.MatchString(api.Errors[0].Type):
		return api.Errors[0].Type
	}
	return "a failed read"
}

// WriteExternalFile writes x to path as indented JSON, the directory made
// when missing.
func WriteExternalFile(path string, x ExternalItems) error {
	b, err := json.MarshalIndent(x, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, append(b, '\n'), 0o600)
}

// ReadExternalFile reads the external file in dir (ok false when there is
// none, or it cannot be read).
func ReadExternalFile(dir string) (ExternalItems, bool) {
	b, err := os.ReadFile(filepath.Join(dir, ExternalFile))
	if err != nil {
		return ExternalItems{}, false
	}
	var x ExternalItems
	if json.Unmarshal(b, &x) != nil {
		return ExternalItems{}, false
	}
	return x, true
}

// FixedInExternal is the thread of entry when it is a fix the fixer says it
// did not answer ("fixed in <sha>.") in a thread x lists.
func FixedInExternal(entry string, x ExternalItems) (int64, bool) {
	n, ok := ReadNeedsYouEntry(entry)
	if !ok || n.FixedIn == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(n.ID, 10, 64)
	if err != nil || !slices.ContainsFunc(x.Threads, func(t ExternalThread) bool { return t.CommentID == id }) {
		return 0, false
	}
	return id, true
}

// DecisionIn reads a thread in which the fixer made a call at at, from cs,
// the reviewers' comments of it oldest first (ExternalOf's): whether the
// call is still open (CallOpen), and the author's decision there, nil for
// none: while the call is open, the last word in the thread that the fixer
// cannot have written, when it is the author's own (OwnWord: no magnum
// marker) and came after the call. The fixer may have written a word of
// one of magnum's logins that is not the author's, and, as busy says, one
// of the author's made while a fix run of the PR was at work (a gh fixer
// posts as the author, and a reply it posts without the fix marker cannot
// be told from theirs; fixBusy): those are skipped, so a decision made
// before them stands, and none of them is one.
func DecisionIn(cs []github.ThreadComment, at time.Time, byAuthor, isOwn func(login, typ string) bool, busy func(time.Time) bool) (bool, *github.ThreadComment) {
	if !CallOpen(cs, at, byAuthor, isOwn) {
		return false, nil
	}
	for i := len(cs) - 1; i > 0; i-- { // the first comment is the reviewer's
		c := cs[i]
		author := byAuthor(c.AuthorLogin, c.AuthorType)
		switch {
		case !author && isOwn(c.AuthorLogin, c.AuthorType), author && busy(c.CreatedAt):
			continue // the fixer's word, or maybe its
		case author && OwnWord(c.Body) && c.CreatedAt.After(at):
			return true, &c
		}
		break
	}
	return true, nil
}

// CallOpen reports whether the fixer's call made at at in a thread, cs its
// comments oldest first, is still open: no fix-marked reply of the fixer's
// (by the author, whom a gh fixer posts as, or by one of magnum's logins)
// came after it.
func CallOpen(cs []github.ThreadComment, at time.Time, byAuthor, isOwn func(login, typ string) bool) bool {
	return !slices.ContainsFunc(cs, func(c github.ThreadComment) bool {
		return c.CreatedAt.After(at) && postreview.IsFixReply(c.Body) && (byAuthor(c.AuthorLogin, c.AuthorType) || isOwn(c.AuthorLogin, c.AuthorType))
	})
}

// TrustedReplier reports whether an authorAssociation is one whose reply in
// magnum's threads starts a reply round: an owner, member or collaborator
// of the repository.
func TrustedReplier(association string) bool {
	switch association {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	return false
}

// HeldOpen reports whether x, an external file, gave its fixer the item of
// another reviewer that n names open: the thread of its comment id, or the
// review body or comment of its id and kind, unanswered or holding the
// author's decision, and not waiting for the author.
func (x ExternalItems) HeldOpen(n NeedsYouEntry) bool {
	id, err := strconv.ParseInt(n.ID, 10, 64)
	if err != nil {
		return false
	}
	if n.Place == ItemReview || n.Place == ItemComment {
		return slices.ContainsFunc(x.Conversation, func(r ExternalRemark) bool {
			return r.ID == id && r.Kind == n.Place && !r.Answered && !r.Waits
		})
	}
	return slices.ContainsFunc(x.Threads, func(t ExternalThread) bool {
		return t.CommentID == id && (!t.Answered || t.Decision) && !t.Waits
	})
}
