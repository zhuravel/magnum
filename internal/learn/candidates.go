// Package learn is the deterministic half of the retro (DECISIONS "Learning
// loop: daily retro"): after a pull request magnum reviewed closes, Build
// turns what other reviewers said about it into candidates for a
// classifier, after dropping what cannot be a miss (the author's and
// magnum's own comments, short approvals, comments on code magnum never
// saw, findings magnum already posted or dropped as a duplicate of the
// comment), and ParseOutput reads the classifier's answer back, refusing
// anything off schema and any lesson that retells the pull request instead
// of teaching (ScrubLesson). The threads magnum started that someone
// answered go to the classifier too (OwnThreads), which says what the
// author did with each finding.
//
// The package is pure: it starts no process and touches no network or
// registry. The engine reads GitHub and the registry and hands the data in;
// the one comparison Build may need is a function of Input.
package learn

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/escapes"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// NearLines is how far, in lines, a comment may be from one of magnum's
// findings on the same path and still be about it: escapes' near rule,
// which the factory's local round is matched by too.
const NearLines = escapes.NearLines

// Reviewed is a commit magnum posted a review of.
type Reviewed struct {
	SHA string
	At  time.Time // when the review was posted
}

// Input is everything Build reads about one pull request.
type Input struct {
	// Author is the pull request's author in Account form
	// (github.Account): its own comments are never candidates.
	Author string
	// Reviewed are the commits magnum reviewed; their order does not matter.
	Reviewed []Reviewed
	// Own are magnum's logins in Account form: every configured identity's,
	// and the ones the pull request's reviews were posted as. A gh
	// identity's is the operator's own, so a comment by one of them is
	// never a candidate, and is magnum's finding only in one of magnum's
	// reviews (ReviewRuns, OwnThreads).
	Own []string
	// Threads and Reviews are the pull request's review threads and
	// reviews as GitHub reports them. The reviews magnum posted are among
	// them: a review in ReviewRuns gives the time its run's findings were
	// posted at (SubmittedAt).
	Threads []github.Thread
	Reviews []github.Review
	// Findings are the judge's findings of the pull request
	// (store.Store.FindingsByPR): a posted one near a comment means magnum
	// caught it; a rejected one, that magnum raised it and let it go, or,
	// for a duplicate of a thread the comment predates the review of, that
	// it caught. The rejected ones also go to the classifier
	// (Result.Rejected).
	Findings []store.Finding
	// ReviewRuns names, by review id (runs.review_id), the run of each
	// review magnum posted whose findings are the review's: a thread is
	// magnum's only when its root is in one of these reviews, and its
	// finding is one of that run's (OwnThreads). A finding's review, and so
	// the time it was judged at, is the one its RunID is bound to here.
	ReviewRuns map[int64]string
	// Targets names, by run id, the commit each of magnum's runs on the
	// pull request reviewed (runs.target_sha): a finding is of its run's
	// head. A posted finding catches a comment measured against that head
	// or a later one (postedNear); a rejected finding links only a comment
	// of its head, or of a later reviewed head the commented file did not
	// change since (rejectedNear). A finding whose run is not in it is near
	// none.
	Targets map[string]string
	// MinChars drops a comment whose text, without quotes and code blocks,
	// is shorter.
	MinChars int
	// IncludeBots counts comments of bot accounts other than magnum's.
	IncludeBots bool
	// Compare compares a reviewed commit with a later one (GitHub's
	// comparison). Build asks it only for an inline comment on a commit
	// magnum did not review and, on a pull request the factory published
	// (Local), for a comment on another reviewed commit than a head the
	// factory approved and for a local finding at another head than a
	// comment's; nil means no comparison, so such a comment is outside or
	// not on the factory's code, and such a finding catches nothing.
	Compare func(from, to string) (Comparison, error)
	// Local is the factory's local review round of a pull request the
	// factory published (nil for every other pull request): the second
	// caught set. A candidate on code the round saw that none of its
	// findings caught is the factory's miss (Candidate.Origin), and so is
	// such a comment magnum's posted round caught (Candidate.PostedCaught).
	Local *LocalRound
}

// LocalRound is the factory's local review round of a pull request it
// published, as factory.db keeps it.
type LocalRound struct {
	// Heads are the heads the factory approved, one per task that
	// published the pull request (factoryread.Task.Head): the code the
	// local round passed.
	Heads []string
	// Findings are the round's findings (escapes.SourceLocal), each of the
	// head its line numbers name (the head of the review cycle that last
	// saw it).
	Findings []escapes.Finding
}

// OriginFactory is a candidate's Origin on a pull request the factory
// published when the factory's local round did not catch it.
const OriginFactory = store.MissOriginFactory

// Comparison is what Build needs of GitHub's comparison of two commits.
type Comparison struct {
	// Descendant: the later commit descends from the reviewed one (GitHub's
	// status "ahead" or "identical"). The file list is three-dot, so only
	// then is it the difference between the two: for an older commit or a
	// history a force push replaced it lists nothing that matters.
	Descendant bool
	// Paths are the files that differ (renames under both names); Complete
	// is false when GitHub cut the list.
	Paths    []string
	Complete bool
}

// Candidate kinds (store.MissSourceThread, store.MissSourceReview).
const (
	KindThread = store.MissSourceThread
	KindReview = store.MissSourceReview
)

// Candidate is one comment of another reviewer for the classifier: the
// root comment of a review thread ("t<comment id>") or the body of a
// review ("r<review id>").
type Candidate struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"` // KindThread | KindReview
	URL      string `json:"url"`
	Reviewer string `json:"reviewer"` // Account form
	// Path and the line range [StartLine, Line] are where an inline comment
	// sits in the file at ReviewedSHA (both 0 for a file comment, and for a
	// comment on deleted lines, Side "LEFT", whose lines are the old
	// file's); a review body has neither.
	Path      string `json:"path,omitempty"`
	StartLine int    `json:"start_line,omitempty"`
	Line      int    `json:"line,omitempty"`
	Side      string `json:"side,omitempty"` // the diff side: RIGHT, or LEFT for deleted lines
	// ReviewedSHA is the commit magnum reviewed that the comment applies
	// to: the comment's own commit, or a reviewed commit since which the
	// commented file did not change (for an outside comment, the review
	// before it, else its own commit). CommentSHA is the commit the comment
	// was made on.
	ReviewedSHA string    `json:"reviewed_sha"`
	CommentSHA  string    `json:"comment_sha,omitempty"`
	DiffHunk    string    `json:"diff_hunk,omitempty"`
	Body        string    `json:"body"`
	CreatedAt   time.Time `json:"created_at"`
	// Raised is store.MissRaisedRejected when the judge raised a finding
	// near the comment and rejected it (FindingRef "<run id>/<finding id>",
	// ReasonCode its reason; never a duplicate, which catches the comment or
	// links nothing), else store.MissRaisedNone. A rejected finding the
	// classifier names replaces it (Settle).
	Raised     string `json:"raised"`
	FindingRef string `json:"finding_ref,omitempty"`
	ReasonCode string `json:"reason_code,omitempty"`
	// Origin is OriginFactory for a comment on a pull request the factory
	// published, on code its local review round saw, that the round did
	// not catch (Input.Local, tagLocal), "" otherwise. The classifier gives
	// such a candidate a stage.
	Origin string `json:"origin,omitempty"`
	// PostedCaught: magnum's posted round caught the comment (a finding it
	// posted near it, or one it rejected as a duplicate of it) though the
	// factory's local round, which saw its code, did not. Without the
	// factory such a comment is caught and no candidate; here it is one,
	// recorded only as a factory-origin miss that teaches the review skill
	// nothing.
	PostedCaught bool `json:"posted_caught,omitempty"`
	// File is the commented file at ReviewedSHA, relative to the candidates
	// file's directory; FileSkipped says why there is no copy. The engine
	// fills both.
	File        string `json:"file,omitempty"`
	FileSkipped string `json:"file_skipped,omitempty"`

	// Inline are the inline comments of a review summary's own review with
	// what became of each, and Posted the findings magnum had posted at
	// ReviewedSHA or a commit it reviewed before: a body has no line, so
	// nothing is near it, and the classifier says whether it only repeats
	// one of them (ClassSummary, Item.Posted). Both only on KindReview.
	Inline []InlineComment `json:"inline,omitempty"`
	Posted []Posted        `json:"posted,omitempty"`

	// ReviewedAt is when magnum first reviewed ReviewedSHA: a comment made
	// later is about code that review had seen (caughtAsDuplicate).
	ReviewedAt time.Time `json:"-"`

	// OutsideReason says why Build put the comment in Result.Outside, or
	// why it is no miss (Result.CaughtComments, Settle)
	// (store.MissOutside*); "" for a candidate. The classifier never sees
	// an outside comment, so it is not in the candidates file.
	OutsideReason string `json:"-"`
}

// What became of an inline comment (InlineComment.Found).
const (
	FoundPosted    = "posted"    // caught: near a finding magnum posted
	FoundDuplicate = "duplicate" // caught: magnum dropped its own finding as a duplicate of it
	FoundCandidate = "candidate" // a candidate of its own
	FoundOutside   = "outside"   // stored as outside, on code magnum did not review
	FoundShort     = "short"     // too short to be a candidate: nothing is stored of it
	FoundReply     = "reply"     // a reply in a thread that was there already: never a candidate
)

// InlineComment is an inline comment of a review whose body is a candidate:
// its id as a candidate's ("t<comment id>"), where it is, what it says and
// what became of it (Found*).
type InlineComment struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	Line  int    `json:"line,omitempty"`
	Body  string `json:"body"`
	Found string `json:"found"`
}

// finding is the candidate as escapes places it: its path and line range,
// at a commit its lines name (the reviewed one it applies to, else its
// own).
func (c Candidate) finding() escapes.Finding {
	return escapes.Finding{Source: escapes.SourceComment, Ref: c.ID, Path: c.Path, StartLine: c.StartLine, EndLine: c.Line,
		Head: cmp.Or(c.ReviewedSHA, c.CommentSHA)}
}

// Lines is the candidate's line range as [from, to] (nil without a line).
func (c Candidate) Lines() []int {
	if c.Line <= 0 {
		return nil
	}
	return []int{max(c.StartLine, 1), c.Line}
}

// Result is what Build made of a pull request.
type Result struct {
	// Candidates are the comments to classify, Outside the ones about code
	// magnum did not review, stored as such without a classifier.
	Candidates []Candidate
	Outside    []Candidate
	// Caught counts comments near a finding magnum posted, or near one the
	// judge rejected as a duplicate of a comment made before that review
	// (reasonDuplicate), Dropped the comments too short or only an
	// approval. Neither is stored. On a pull request the factory published
	// a comment on code its local round saw is caught only when that round
	// caught it too (else it is a candidate, PostedCaught).
	Caught, Dropped int
	// CaughtComments are the comments Caught counts, for a row an earlier
	// retro stored of one: it is no miss.
	CaughtComments []Candidate
	// Rejected are the findings the judge rejected, the newest RejectedMax
	// with a title, oldest first: the classifier names the one that
	// reports a candidate's problem (Item.Rejected, Settle).
	Rejected []Rejected
	// Threads are magnum's own findings that someone answered
	// (OwnThreads), for the classifier beside the candidates.
	Threads []OwnThread
}

// Build makes the candidates of a pull request: the root comment of every
// review thread and the body of every review by another reviewer (not the
// author, not one of magnum's logins, not a bot unless IncludeBots).
// Replies are never candidates. A thread magnum started that someone
// answered is not a candidate either: it goes to Result.Threads
// (OwnThreads).
//
// A comment shorter than MinChars without its quotes and code blocks, or
// that only approves, is dropped. A review's body lists the review's own
// inline comments with what became of them and the findings magnum had
// posted (Candidate.Inline, Posted), since nothing is near a body: the
// classifier says when it only repeats them. A comment made on a reviewed
// commit
// applies to it; an inline comment on another commit applies to the newest
// commit magnum reviewed before the comment when that commit descends from
// the reviewed one and the commented file did not change between the two
// (Compare), and is outside otherwise, as is a review body on a commit
// magnum did not review; an outside comment says why (OutsideReason). Only
// a failing Compare is an error; one GitHub answers with a 404
// (github.ErrNotFound: a commit it no longer has) proves nothing, so the
// comment is outside and the build goes on.
//
// A comment within NearLines of a finding magnum posted on the same path,
// at the reviewed commit the comment applies to (for an outside one, the
// review before it) or at one reviewed before that, is caught (postedNear):
// the finding stays open as a thread on the later heads, so the comment
// repeats magnum's own finding, whatever changed in the file. One near a
// rejected finding is raised (a comment on deleted lines has no line, so
// neither), until the classifier names another (Result.Rejected lists
// them); near here counts only the findings of the commit the comment
// applies to and of the earlier reviewed commits the file did not change
// since (rejectedNear), since a line number of another version of the file
// names other code, and an outside comment's lines hold at no reviewed
// commit, so it raises nothing. The exception is a finding rejected as a
// duplicate (reasonDuplicate: an existing thread already covers it) when
// the comment was made before the review that rejected it and before
// magnum's first review of the commit it applies to (caughtAsDuplicate):
// the judge read the comment and agreed, so it is caught. When magnum had
// reviewed that commit already, that review missed the point. Any other
// duplicate near a comment links nothing, since the place alone does not
// say that it has the comment's point: the comment is a candidate not
// raised, which the classifier may link (LinkRejected). A rejection for any
// other reason says the judge disagreed, and a comment made after the
// review was never read by it.
//
// On a pull request the factory published (Input.Local), every candidate
// on code the factory's local round saw that the round did not catch
// (tagLocal) has Origin factory, a comment that cannot be placed (a review
// body, deleted lines) included. A comment magnum caught (posted near it,
// or rejected as its duplicate) that the local round did not becomes such
// a candidate too, PostedCaught, instead of being caught; one both rounds
// caught is caught. A comment on code the local round never saw takes no
// part, and is a candidate, caught or outside as on any other pull
// request: an outside one (on code magnum's review did not see either) and
// one on a file that changed after the factory approved it (localSaw).
func Build(in Input) (Result, error) {
	postedAt := in.postedAt()
	b := builder{in: in, reviewed: map[string]time.Time{}, compared: map[[2]string]compared{}, postedAt: postedAt, firstAt: map[string]time.Time{}, found: map[int64]string{},
		res: Result{Rejected: rejectedRows(in.Findings, postedAt), Threads: OwnThreads(in)}}
	for _, r := range in.Reviewed {
		if at, ok := b.reviewed[r.SHA]; !ok || r.At.Before(at) {
			b.reviewed[r.SHA] = r.At
		}
	}
	for _, r := range in.Reviews { // GitHub's time is the posting's; the registry's comes later
		sha := in.Targets[in.ReviewRuns[r.DatabaseID]]
		if _, ok := b.reviewed[sha]; ok && !r.SubmittedAt.IsZero() && r.SubmittedAt.Before(b.firstReview(sha)) {
			b.firstAt[sha] = r.SubmittedAt
		}
	}
	for _, t := range in.Threads {
		if err := b.thread(t); err != nil {
			return Result{}, err
		}
	}
	for _, r := range in.Reviews { // after the threads: a summary lists what became of its inline comments
		if err := b.review(r); err != nil {
			return Result{}, err
		}
	}
	return b.res, nil
}

// thread sorts the root comment of t into the result (Build) and notes in
// found what became of it; a comment that is no other reviewer's is left
// out of both.
func (b *builder) thread(t github.Thread) error {
	if len(t.Comments) == 0 {
		return nil
	}
	cm := t.Comments[0]
	who := github.Account(cm.AuthorLogin, cm.AuthorType)
	if !b.in.other(who, cm.AuthorType) || cm.ID <= 0 || cm.URL == "" || t.Path == "" {
		return nil
	}
	if tooShort(cm.Body, b.in.MinChars) {
		b.res.Dropped++
		b.found[cm.ID] = FoundShort
		return nil
	}
	c := Candidate{ID: fmt.Sprintf("t%d", cm.ID), Kind: KindThread, URL: cm.URL, Reviewer: who, Path: t.Path,
		Line: t.OriginalLine, Side: t.DiffSide, CommentSHA: cm.OriginalCommitOid, DiffHunk: cm.DiffHunk, Body: cm.Body,
		CreatedAt: cm.CreatedAt, Raised: store.MissRaisedNone}
	if t.OriginalStartLine > 0 && t.OriginalStartLine < t.OriginalLine {
		c.StartLine = t.OriginalStartLine
	}
	if t.DiffSide == "LEFT" { // deleted lines: numbered in the old file, not the reviewed one
		c.Line, c.StartLine = 0, 0
	}
	base := b.in.reviewedBefore(cm.CreatedAt)
	why, err := b.place(&c, base)
	if err != nil {
		return err
	}
	// A comment outside is measured against the review before it, and
	// takes no part in the local round's (tagLocal): it is on no
	// reviewed commit.
	if b.postedNear(c, cmp.Or(c.ReviewedSHA, base)) {
		if err := b.tagLocal(&c); err != nil {
			return err
		}
		c.ReviewedSHA = cmp.Or(c.ReviewedSHA, base)
		b.found[cm.ID] = FoundPosted
		b.caught(c)
		return nil
	}
	if why != "" {
		c.ReviewedSHA, c.OutsideReason = cmp.Or(base, c.CommentSHA, b.in.newest()), why
		b.found[cm.ID] = FoundOutside
		b.res.Outside = append(b.res.Outside, c)
		return nil
	}
	c.ReviewedAt = b.firstReview(c.ReviewedSHA)
	if err := b.tagLocal(&c); err != nil {
		return err
	}
	f, err := b.rejectedNear(c)
	if err != nil {
		return err
	}
	if f != nil {
		switch reviewAt := b.postedAt[f.RunID]; {
		case caughtAsDuplicate(f.ReasonCode, c, reviewAt):
			b.found[cm.ID] = FoundDuplicate
			b.caught(c)
			return nil
		case f.ReasonCode == reasonDuplicate:
			// Being near does not prove that it has the comment's point; only
			// the classifier, which reads both, links one (LinkRejected).
		default:
			c.Raised, c.FindingRef, c.ReasonCode = store.MissRaisedRejected, findingRef(*f), f.ReasonCode
		}
	}
	b.found[cm.ID] = FoundCandidate
	b.res.Candidates = append(b.res.Candidates, c)
	return nil
}

// caught counts c, which magnum caught, or on a pull request the factory
// published keeps it as the candidate its local round missed
// (PostedCaught).
func (b *builder) caught(c Candidate) {
	if c.Origin != "" {
		c.PostedCaught = true
		b.res.Candidates = append(b.res.Candidates, c)
		return
	}
	c.OutsideReason = store.MissOutsideCaught
	b.res.Caught++
	b.res.CaughtComments = append(b.res.CaughtComments, c)
}

// review sorts the body of r into the result (Build).
func (b *builder) review(r github.Review) error {
	who := github.Account(r.AuthorLogin, r.AuthorType)
	switch {
	case r.State != "COMMENTED" && r.State != "CHANGES_REQUESTED" && r.State != "APPROVED":
		return nil
	case strings.TrimSpace(r.Body) == "" || !b.in.other(who, r.AuthorType) || r.DatabaseID <= 0 || r.URL == "":
		return nil
	case tooShort(r.Body, b.in.MinChars):
		b.res.Dropped++
		return nil
	}
	c := Candidate{ID: fmt.Sprintf("r%d", r.DatabaseID), Kind: KindReview, URL: r.URL, Reviewer: who,
		CommentSHA: r.CommitOid, Body: r.Body, CreatedAt: r.SubmittedAt, Raised: store.MissRaisedNone}
	if _, ok := b.reviewed[r.CommitOid]; ok && r.CommitOid != "" {
		c.ReviewedSHA, c.ReviewedAt = r.CommitOid, b.firstReview(r.CommitOid)
		c.Inline, c.Posted = b.inline(r.DatabaseID), b.postedBy(c.ReviewedSHA)
		if err := b.tagLocal(&c); err != nil { // a body has no line: the local round's miss
			return err
		}
		b.res.Candidates = append(b.res.Candidates, c)
		return nil
	}
	// A body has no file to compare: one after a review is on a commit
	// magnum did not review.
	base := b.in.reviewedBefore(r.SubmittedAt)
	c.ReviewedSHA, c.OutsideReason = cmp.Or(base, r.CommitOid, b.in.newest()), store.MissOutsideBodyUnreviewed
	if base == "" {
		c.OutsideReason = store.MissOutsideBeforeReview
	}
	b.res.Outside = append(b.res.Outside, c)
	return nil
}

// inline are the inline comments of review id, in the threads' order, each
// with what became of it (found); a reply is no candidate and says so.
func (b *builder) inline(id int64) []InlineComment {
	var out []InlineComment
	for _, t := range b.in.Threads {
		for i, cm := range t.AllComments() {
			if cm.ReviewID != id {
				continue
			}
			found := FoundReply
			if i == 0 {
				found = b.found[cm.ID]
			}
			if found == "" {
				continue
			}
			ic := InlineComment{ID: fmt.Sprintf("t%d", cm.ID), Path: t.Path, Line: t.OriginalLine, Body: cm.Body, Found: found}
			if t.DiffSide == "LEFT" {
				ic.Line = 0
			}
			out = append(out, ic)
		}
	}
	return out
}

// postedBy are the findings magnum had posted when it reviewed ref, at that
// commit or at one it reviewed before (seenAt, as postedNear counts them):
// the PostedMax newest with a title, oldest first.
func (b *builder) postedBy(ref string) []Posted {
	var out []Posted
	for _, f := range titled(b.in.Findings, store.FindingPosted) {
		if b.seenAt(f, b.reviewed[ref]) {
			out = append(out, Posted{ID: findingRef(f), Title: f.Title, Path: f.Path, Priority: f.Severity})
		}
	}
	return out[max(len(out)-PostedMax, 0):]
}

// seenAt reports whether f's run reviewed its commit (Targets) at or before
// at, the time of another review.
func (b *builder) seenAt(f store.Finding, at time.Time) bool {
	head := b.in.Targets[f.RunID]
	headAt, ok := b.reviewed[head]
	return ok && head != "" && !headAt.After(at)
}

// builder is Build's state: the reviewed commits with when magnum reviewed
// each (the earliest when one was reviewed twice), and GitHub's
// comparisons, each asked once, when each run's review was posted, the
// result so far and what became of each inline comment (Found*, by comment
// id).
type builder struct {
	in       Input
	reviewed map[string]time.Time
	compared map[[2]string]compared
	postedAt map[string]time.Time
	firstAt  map[string]time.Time // firstReview's times from GitHub
	res      Result
	found    map[int64]string
}

// compared is one comparison's answer; gone when GitHub could not make it
// (a 404).
type compared struct {
	Comparison
	gone bool
}

// changed says what GitHub's comparison of from with a later commit to
// shows of path: "" when to descends from from and path did not change
// between them, else why the code at to is not the code magnum saw at from
// (store.MissOutsideFileChanged, MissOutsideNotDescendant, or
// MissOutsideNoCompare when no comparison could tell: no Compare, a 404, a
// file list GitHub cut).
func (b *builder) changed(from, to, path string) (string, error) {
	if b.in.Compare == nil {
		return store.MissOutsideNoCompare, nil
	}
	key := [2]string{from, to}
	cmpd, ok := b.compared[key]
	if !ok {
		c, err := b.in.Compare(from, to)
		// GitHub cannot compare a commit it no longer has (a force push, a
		// deleted branch): a comparison that proves nothing.
		if err != nil && !errors.Is(err, github.ErrNotFound) {
			return "", fmt.Errorf("compare %s...%s: %w", short(from), short(to), err)
		}
		cmpd = compared{Comparison: c, gone: err != nil}
		b.compared[key] = cmpd
	}
	switch {
	case cmpd.gone:
		return store.MissOutsideNoCompare, nil
	case !cmpd.Descendant:
		return store.MissOutsideNotDescendant, nil
	case !cmpd.Complete:
		return store.MissOutsideNoCompare, nil
	case slices.Contains(cmpd.Paths, path):
		return store.MissOutsideFileChanged, nil
	}
	return "", nil
}

// place sets the reviewed commit inline comment c applies to: its own
// commit when magnum reviewed it, else base, the newest commit magnum
// reviewed before the comment, when the file there is as at the comment's
// commit (changed). It returns why c is outside instead ("" once placed):
// made before magnum's first review, on no commit, or what the comparison
// with base showed.
func (b *builder) place(c *Candidate, base string) (string, error) {
	if _, ok := b.reviewed[c.CommentSHA]; ok && c.CommentSHA != "" {
		c.ReviewedSHA = c.CommentSHA
		return "", nil
	}
	switch {
	case base == "":
		return store.MissOutsideBeforeReview, nil
	case c.CommentSHA == "":
		return store.MissOutsideNoCompare, nil
	}
	why, err := b.changed(base, c.CommentSHA, c.Path)
	if why == "" && err == nil {
		c.ReviewedSHA = base // the file is as magnum saw it, so the comment's lines hold there too
	}
	return why, err
}

// postedNear reports whether magnum posted a finding within NearLines of
// c's line range on c's path at ref, the reviewed commit the comment is
// measured against, or at a commit it reviewed before ref (its run's head
// in Targets), whatever changed in the file since: a posted finding stays
// open as a thread on the later heads, so a comment that repeats it there
// repeats magnum's own finding. A finding of a later review, or of a run
// Targets does not name, catches nothing, and nothing does when ref is no
// reviewed commit (a comment made before magnum's first review).
func (b *builder) postedNear(c Candidate, ref string) bool {
	at, ok := b.reviewed[ref]
	if !ok || ref == "" {
		return false
	}
	for _, f := range nearby(b.in.Findings, store.FindingPosted, c) {
		if b.seenAt(*f, at) {
			return true
		}
	}
	return false
}

// rejectedNear is the finding the judge rejected nearest to c's line range
// on c's path, within NearLines, at the commit c applies to (c.ReviewedSHA,
// its run's head in Targets) or at an earlier reviewed commit the file did
// not change since (changed), where its line numbers name the same code;
// nil when none. A finding of a later review, or of a run Targets does not
// name, is near nothing. It compares only for the findings near by line,
// the nearest first, until one holds.
func (b *builder) rejectedNear(c Candidate) (*store.Finding, error) {
	at, ok := b.reviewed[c.ReviewedSHA]
	if !ok {
		return nil, nil
	}
	for _, f := range nearby(b.in.Findings, store.FindingRejected, c) {
		head := b.in.Targets[f.RunID]
		if head != "" && head == c.ReviewedSHA {
			return f, nil
		}
		if headAt, ok := b.reviewed[head]; !ok || head == "" || !headAt.Before(at) {
			continue
		}
		why, err := b.changed(head, c.ReviewedSHA, c.Path)
		if err != nil {
			return nil, err
		}
		if why == "" {
			return f, nil
		}
	}
	return nil, nil
}

// tagLocal sets c's Origin to OriginFactory when the pull request is the
// factory's (Input.Local), c is on code its local round saw (localSaw) and
// no finding of that round caught c (escapes.Match): the same path, within
// NearLines, at the head the finding names or at one c's file did not
// change since (changed, GitHub's comparison of the two). A comment with no
// path or line can be caught by none. Only a comparison that failed is an
// error.
func (b *builder) tagLocal(c *Candidate) error {
	if b.in.Local == nil {
		return nil
	}
	if saw, err := b.localSaw(*c); err != nil || !saw {
		return err
	}
	var cmpErr error
	same := escapes.SameCode(func(path, localHead, otherHead string) bool {
		why, err := b.changed(localHead, otherHead, path)
		if err != nil && cmpErr == nil {
			cmpErr = err
		}
		return err == nil && why == ""
	})
	missed := len(escapes.Match(b.in.Local.Findings, []escapes.Finding{c.finding()}, same)) > 0
	if cmpErr != nil {
		return cmpErr
	}
	if missed {
		c.Origin = OriginFactory
	}
	return nil
}

// localSaw reports whether c is on code the factory's local round saw: the
// reviewed commit c applies to is a head the factory approved
// (LocalRound.Heads), or a later one c's file did not change since
// (changed). A comment on no reviewed commit (an outside one), a review
// body on another commit (it names no file to compare), and a comment on a
// file that changed after the approved head (a fixer's push, the author's,
// a merge of the base branch) or that no comparison tells of are on code
// the local round never saw. Only a comparison that failed is an error.
func (b *builder) localSaw(c Candidate) (bool, error) {
	switch {
	case c.ReviewedSHA == "":
		return false, nil
	case slices.Contains(b.in.Local.Heads, c.ReviewedSHA):
		return true, nil
	case c.Path == "":
		return false, nil
	}
	for _, head := range b.in.Local.Heads {
		if head == "" {
			continue
		}
		why, err := b.changed(head, c.ReviewedSHA, c.Path)
		if err != nil {
			return false, err
		}
		if why == "" {
			return true, nil
		}
	}
	return false, nil
}

// other reports whether login (Account form) is another reviewer: not the
// author, not magnum's, not a ghost, and not a bot unless IncludeBots.
func (in Input) other(login, typename string) bool {
	if login == "" || github.SameAccount(login, in.Author) {
		return false
	}
	if in.own(login) {
		return false
	}
	return in.IncludeBots || !github.IsBot(typename, login)
}

// reasonDuplicate is the reason code of a finding the judge dropped because
// an earlier review, an existing thread or another reviewer's comment
// already covers it (the review skill's reason codes, as pipeline records
// them). It is the one rejection that agrees with a comment.
const reasonDuplicate = "duplicate"

// postedAt is when each review of magnum's was posted, by the id of the run
// whose findings are the review's (ReviewRuns, Reviews): the time a
// finding's judge had read the pull request's threads by. A run whose
// review GitHub does not list, or lists without a time (pending), is not
// in it.
func (in Input) postedAt() map[string]time.Time {
	at := map[string]time.Time{}
	for _, r := range in.Reviews {
		if run := in.ReviewRuns[r.DatabaseID]; run != "" && !r.SubmittedAt.IsZero() {
			at[run] = r.SubmittedAt
		}
	}
	return at
}

// rejectedAsDuplicate reports whether a finding rejected for reason, near a
// comment made at commentAt or named for it by the classifier, says the
// comment already covered the problem: the judge dropped it as a duplicate
// (reasonDuplicate) in a review posted after the comment (reviewAt, zero
// when unknown), so it read the comment and agreed. Any other reason means the judge disagreed or dismissed the
// problem, a comment made at or after the review was never read by that
// judge, and a review of unknown time proves nothing, so none of them is
// caught.
func rejectedAsDuplicate(reason string, commentAt, reviewAt time.Time) bool {
	return reason == reasonDuplicate && !reviewAt.IsZero() && commentAt.Before(reviewAt)
}

// caughtAsDuplicate reports whether a finding rejected for reason in the
// review posted at reviewAt shows that magnum caught c: it is a duplicate of
// the comment (rejectedAsDuplicate), and magnum had not reviewed the commit c
// applies to before the comment was made. Otherwise that earlier review
// missed the point, whatever a later round (of a new head, or of the same
// one) found once the comment was there to read.
func caughtAsDuplicate(reason string, c Candidate, reviewAt time.Time) bool {
	return rejectedAsDuplicate(reason, c.CreatedAt, reviewAt) && c.CreatedAt.Before(c.ReviewedAt)
}

// firstReview is when magnum first reviewed sha, by GitHub's time of the
// review when it is known.
func (b *builder) firstReview(sha string) time.Time {
	if at, ok := b.firstAt[sha]; ok {
		return at
	}
	return b.reviewed[sha]
}

// reviewedBefore is the newest commit magnum reviewed before t ("" when
// none).
func (in Input) reviewedBefore(t time.Time) string {
	var best Reviewed
	for _, r := range in.Reviewed {
		if r.At.Before(t) && (best.SHA == "" || r.At.After(best.At)) {
			best = r
		}
	}
	return best.SHA
}

// newest is the newest commit magnum reviewed ("" when none): an outside
// comment with no commit of its own is recorded against it.
func (in Input) newest() string {
	var best Reviewed
	for _, r := range in.Reviewed {
		if best.SHA == "" || r.At.After(best.At) {
			best = r
		}
	}
	return best.SHA
}

// near is the finding of verdict on c's path whose line is nearest to c's
// range, within NearLines, by line alone (nil when none): for findings of
// one run (OwnThreads). Review bodies and file comments have no line, so
// nothing is near them.
func near(fs []store.Finding, verdict string, c Candidate) *store.Finding {
	if all := nearby(fs, verdict, c); len(all) > 0 {
		return all[0]
	}
	return nil
}

// nearby are the findings of verdict on c's path within NearLines of c's
// range, by line alone, the nearest first (in fs's order for the same
// distance).
func nearby(fs []store.Finding, verdict string, c Candidate) []*store.Finding {
	if c.Path == "" || c.Line <= 0 {
		return nil
	}
	at := c.finding()
	type hit struct {
		f *store.Finding
		d int
	}
	var hits []hit
	for i := range fs {
		f := &fs[i]
		if f.Verdict != verdict || f.Path != c.Path || f.Line <= 0 {
			continue
		}
		if d, ok := escapes.Distance(escapes.Finding{StartLine: f.Line, EndLine: f.Line}, at); ok && d <= NearLines {
			hits = append(hits, hit{f, d})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return a.d - b.d })
	out := make([]*store.Finding, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.f)
	}
	return out
}

// tooShort reports whether a comment says too little to be a miss: its
// text without quoted lines and code blocks is shorter than minChars runes,
// or it only approves.
func tooShort(body string, minChars int) bool {
	text := strings.TrimSpace(prose(body))
	return utf8.RuneCountInString(text) < minChars || onlyApproval(text)
}

// prose is body without quoted lines ("> ...") and fenced code blocks
// (``` or ~~~, suggestion blocks included).
func prose(body string) string {
	var b strings.Builder
	fence := ""
	for line := range strings.Lines(body) {
		t := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(t, fence) {
				fence = ""
			}
			continue
		}
		switch {
		case strings.HasPrefix(t, "```"):
			fence = "```"
			continue
		case strings.HasPrefix(t, "~~~"):
			fence = "~~~"
			continue
		case strings.HasPrefix(t, ">"):
			continue
		}
		b.WriteString(line)
	}
	return b.String()
}

// approvalWords are the words of an approval ("LGTM", "looks good to me,
// thanks!", "nice work 👍"): a comment made of them alone teaches nothing.
var approvalWords = map[string]bool{
	"lgtm": true, "lg": true, "looks": true, "look": true, "good": true, "great": true, "fine": true, "nice": true,
	"ok": true, "okay": true, "to": true, "me": true, "thanks": true, "thank": true, "you": true, "thx": true,
	"ty": true, "a": true, "lot": true, "so": true, "much": true, "very": true, "really": true, "all": true,
	"overall": true, "now": true, "this": true, "it": true, "ship": true, "approved": true, "approve": true,
	"approving": true, "awesome": true, "work": true, "job": true, "well": true, "done": true, "cool": true,
	"perfect": true, "+1": true, "and": true, "again": true, "for": true, "the": true, "fix": true, "fixes": true,
}

// onlyApproval reports whether text holds nothing but approval words,
// punctuation and emoji.
func onlyApproval(text string) bool {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '+'
	})
	for _, w := range words {
		if !approvalWords[w] {
			return false
		}
	}
	return true
}

func short(sha string) string { return sha[:min(len(sha), 12)] }
