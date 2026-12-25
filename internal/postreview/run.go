package postreview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/textx"
)

// GitHub is what Run reads and writes on GitHub (*github.Client, as the
// judge's identity).
type GitHub interface {
	PullSHAs(ctx context.Context, owner, repo string, number int) (base, head string, err error)
	PullFiles(ctx context.Context, owner, repo string, number int) ([]github.FileDelta, bool, error)
	CompareFiles(ctx context.Context, owner, repo, base, head string) ([]github.FileDelta, error)
	// AllReviews (and whether the list is complete) is the post-once
	// guard's: a review carrying the run's marker is the review.
	AllReviews(ctx context.Context, owner, repo string, number int) ([]github.Review, bool, error)
	SubmitReview(ctx context.Context, owner, repo string, number int, r github.ReviewRequest) (github.RESTReview, error)
	ReviewREST(ctx context.Context, owner, repo string, number int, id int64) (github.RESTReview, error)
	ReviewComments(ctx context.Context, owner, repo string, number int, reviewID int64) ([]github.ReviewComment, error)
	// ReviewThreads and ReplyToReviewComment are RunReplies's.
	ReviewThreads(ctx context.Context, owner, repo string, number int) ([]github.Thread, error)
	ReplyToReviewComment(ctx context.Context, owner, repo string, number int, commentID int64, body string) (github.ReviewCommentReply, error)
}

// Git is what Run reads from the checkout (*gitx.Client).
type Git interface {
	RevParse(ctx context.Context, dir, ref string) (string, error)
	MergeBase(ctx context.Context, dir, a, b string) (string, error)
	FileDiff(ctx context.Context, dir, base, head, path string) (string, error)
}

// Deps are Run's GitHub, as the judge's identity, and git in Dir, the
// checkout ("." = the current directory). Sleep waits between GitHub's
// looks (nil: the clock, cut short by ctx).
type Deps struct {
	GitHub GitHub
	Git    Git
	Dir    string
	Sleep  func(ctx context.Context, d time.Duration) error
}

// readBackWaits are the waits before each read of a review again that
// GitHub answered 404 for: it can answer so for a review it created a
// moment ago (a round of 2026-12-10 read its review back 404, and the
// daemon read it 2 s later).
var readBackWaits = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}

// lateLookWaits are the waits before each look again for the run's marker
// after a POST whose outcome is unclear found none at once: GitHub may list
// a review whose answer was lost a few seconds late. With none after them
// the run is an error, and the review is never posted again: GitHub may list
// it later still, and the pipeline's own look for the marker after the
// judge's turn adopts it then.
var lateLookWaits = []time.Duration{3 * time.Second, 10 * time.Second}

// outageWaits are the waits before each new POST of a review that GitHub
// answered with its own outage (outage), while the run is within outageCap.
var outageWaits = []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second}

// outageCap is how long after the run's start, its waits and calls all
// counted, a review may still be posted again after an outage. The judge
// runs the command in one tool call: a Claude judge's moves to the
// background after 120 s, and a judge nudged then may run the line again
// while this run is still at work, so by then this run posts no more. The
// late looks after a last POST fit the 120 s too, and the daemon's post of
// a held review is killed after 3 minutes.
const outageCap = 85 * time.Second

// Options are the run's facts, from the judge's <magnum> block.
type Options struct {
	Owner, Repo string
	Number      int
	HeadSHA     string // the reviewed commit: the review's commit_id
	RunID       string // the round's marker id
	Login       string // reviewer_login, REST form ("talkable[bot]")
	// FormerLogins posted this PR's reviews before its identity migrated: a
	// review of theirs carrying the marker counts as posted too.
	FormerLogins []string
	DryRun       bool // check everything, post nothing
	// Hold (a strict round whose scope is not go): check everything as a
	// post does, then plan the review and post nothing (StatusHeld); the
	// command keeps the plan for the operator (WriteHeld).
	Hold bool
	// LocalBase (a blind replay, with DryRun): check the anchors against
	// `git diff LocalBase HeadSHA` in the checkout and read nothing from
	// GitHub, whose pull request may have moved on since HeadSHA.
	LocalBase string
	// NoFindingsEvent is the round's no-findings event, the judge prompt's
	// no_findings_event (EventApprove or EventComment; "" = not given, any
	// event goes): with EventComment the round cannot approve, so Parse
	// refuses a review whose event is EventApprove, and the judge rewrites
	// its file. REQUEST_CHANGES stays the judge's to post either way.
	NoFindingsEvent string
}

var (
	ownerRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)
	repoRe  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	shaRe   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Check reports what is wrong with o.
func (o Options) Check() error {
	switch {
	case !ownerRe.MatchString(o.Owner) || !repoRe.MatchString(o.Repo) || o.Repo == "." || o.Repo == "..":
		return fmt.Errorf("the repository %q is not owner/name", o.Owner+"/"+o.Repo)
	case o.Number < 1:
		return fmt.Errorf("the pull request number %d is not 1 or more", o.Number)
	case !shaRe.MatchString(o.HeadSHA):
		return fmt.Errorf("the head %q is not a full commit id", o.HeadSHA)
	case strings.TrimSpace(o.RunID) == "" || strings.ContainsAny(o.RunID, " \t\r\n"):
		return fmt.Errorf("the run id %q is empty or has spaces", o.RunID)
	case strings.TrimSpace(o.Login) == "":
		return errors.New("the reviewer login is empty")
	case o.LocalBase != "" && !shaRe.MatchString(o.LocalBase):
		return fmt.Errorf("the local base %q is not a full commit id", o.LocalBase)
	case o.LocalBase != "" && !o.DryRun:
		return errors.New("a local base is for a dry run only")
	case o.Hold && o.DryRun:
		return errors.New("a hold is no dry run: give one of them")
	case o.NoFindingsEvent != "" && o.NoFindingsEvent != EventApprove && o.NoFindingsEvent != EventComment:
		return fmt.Errorf("the no-findings event %q is not APPROVE or COMMENT", o.NoFindingsEvent)
	}
	return nil
}

// Outcome is what Run printed: a status and its details. ExitCode maps it
// to the command's exit status.
type Outcome struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"` // what went wrong (error, rejected), or what was found
	// Problems are the review or replies file's faults (invalid).
	Problems []string `json:"problems,omitempty"`
	// InvalidAnchors are the comments off the diff (invalid_anchors).
	InvalidAnchors []BadAnchor `json:"invalid_anchors,omitempty"`
	// Unchecked are the indexes of comments no diff could check (a binary
	// or too large file without its commits in the checkout): kept, GitHub
	// decides.
	Unchecked []int `json:"unchecked_anchors,omitempty"`
	// MarkerAppended: the body lacked the run marker; it was added as its
	// last line.
	MarkerAppended bool `json:"marker_appended,omitempty"`

	ReviewID  int64  `json:"review_id,omitempty"`
	ReviewURL string `json:"review_url,omitempty"`
	Event     string `json:"event,omitempty"` // the event posted (or, already posted, the review's)
	// EventDowngraded: GitHub refused a self-verdict, so the review went
	// out as COMMENT.
	EventDowngraded bool   `json:"event_downgraded,omitempty"`
	State           string `json:"state,omitempty"` // as read back
	CommitID        string `json:"commit_id,omitempty"`
	Comments        *int   `json:"comments,omitempty"` // inline comments read back (dry run: planned)
	// Mismatches say how the review read back differs (readback_mismatch).
	Mismatches []string `json:"mismatches,omitempty"`
	// PlannedReview is the request a dry run would have sent, or a hold
	// keeps.
	PlannedReview *github.ReviewRequest `json:"planned_review,omitempty"`
	// HeldReview is the file a hold kept the planned review in (WriteHeld).
	HeldReview string `json:"held_review,omitempty"`
	// Replies are the replies RunReplies posted (so far, after a failure),
	// found already posted, or planned in a dry run, in the file's order.
	Replies []PostedReply `json:"replies,omitempty"`
	// Skipped are the replies RunReplies did not post because another
	// reviewer or the author started their thread, in the file's order.
	Skipped []SkippedReply `json:"skipped,omitempty"`
}

// ExitCode is 0 for posted, already posted, replied, a dry run and a hold,
// 2 when the judge must fix its file, 1 otherwise.
func (o Outcome) ExitCode() int {
	switch o.Status {
	case StatusPosted, StatusAlreadyPosted, StatusReplied, StatusDryRun, StatusHeld:
		return 0
	case StatusInvalid, StatusInvalidAnchors:
		return 2
	}
	return 1
}

// Summary is the outcome in one human line (ids and counts, no PR text).
func (o Outcome) Summary() string {
	if o.Status == StatusReplied || o.Status == StatusDryRun && o.PlannedReview == nil {
		return o.repliesSummary()
	}
	n := 0
	if o.Comments != nil {
		n = *o.Comments
	}
	comments := textx.Count(n, "inline comment", "inline comments")
	switch o.Status {
	case StatusPosted:
		s := fmt.Sprintf("posted review %d (%s, %s): %s", o.ReviewID, o.Event, comments, o.ReviewURL)
		if o.EventDowngraded {
			s += " (GitHub refused a verdict on this PR, so it went out as COMMENT)"
		}
		return s
	case StatusAlreadyPosted:
		return fmt.Sprintf("review %d already carries this run's marker; nothing posted: %s", o.ReviewID, o.ReviewURL)
	case StatusDryRun:
		return fmt.Sprintf("dry run: nothing posted; the planned %s review has %s", o.Event, comments)
	case StatusHeld:
		s := fmt.Sprintf("held: nothing posted; the planned %s review has %s and waits for the operator", o.Event, comments)
		if o.HeldReview != "" {
			s += ": " + o.HeldReview
		}
		return s
	case StatusInvalid:
		return fmt.Sprintf("the file has %s; nothing posted", textx.Count(len(o.Problems), "problem", "problems"))
	case StatusInvalidAnchors:
		return fmt.Sprintf("%s not on lines of the pull request's diff; nothing posted",
			textx.Count(len(o.InvalidAnchors), "inline comment is", "inline comments are"))
	case StatusReadbackMismatch:
		return fmt.Sprintf("review %d was posted but reads back wrong: %s", o.ReviewID, strings.Join(o.Mismatches, "; "))
	case StatusRejected:
		return "GitHub refused the review; nothing posted: " + o.Message
	}
	return o.Message
}

// Run posts the judge's review file data for the run o names: check the
// file, check its inline anchors against the pull request's diff, look for
// a review already carrying the run's marker, then post (or, in a dry run,
// plan) the review once and read it back. A POST that GitHub's own outage
// refused goes out again (outageWaits, within outageCap), after a look for
// the marker.
func Run(ctx context.Context, d Deps, o Options, data []byte) Outcome {
	start := time.Now()
	if err := o.Check(); err != nil {
		return Outcome{Status: StatusError, Message: err.Error()}
	}
	rv, appended, problems := Parse(data, o)
	if len(problems) > 0 {
		return Outcome{Status: StatusInvalid, Problems: problems}
	}
	r := &run{d: d, o: o, start: start}
	if r.d.Dir == "" {
		r.d.Dir = "."
	}
	bad, unchecked, err := r.checkAnchors(ctx, rv.Comments)
	if err != nil {
		return Outcome{Status: StatusError, Message: "read the pull request's diff: " + err.Error()}
	}
	if len(bad) > 0 {
		return Outcome{Status: StatusInvalidAnchors, InvalidAnchors: bad, Unchecked: unchecked, MarkerAppended: appended}
	}
	req := github.ReviewRequest{CommitID: o.HeadSHA, Event: rv.Event, Body: rv.Body, Comments: rv.Comments}
	out := r.post(ctx, req)
	out.Unchecked, out.MarkerAppended = unchecked, appended
	return out
}

// run is one Run's state.
type run struct {
	d     Deps
	o     Options
	start time.Time // when Run began: outageCap counts from it

	baseSHA string // the PR's base.sha, once read
	// mergeBase is the PR's merge base in the checkout for the git
	// fallback; mbDone once looked for ("" = not available).
	mergeBase string
	mbDone    bool
}

// post looks for a review carrying the marker, then posts req (or plans it).
func (r *run) post(ctx context.Context, req github.ReviewRequest) Outcome {
	if r.o.LocalBase == "" {
		found, err := r.findPosted(ctx)
		if err != nil {
			return Outcome{Status: StatusError, Message: "list the reviews to look for the run marker: " + err.Error()}
		}
		if found != nil {
			return r.readBack(ctx, found.DatabaseID, found.URL, nil, false)
		}
	}
	if r.o.DryRun || r.o.Hold {
		n, status := len(req.Comments), StatusDryRun
		if r.o.Hold {
			status = StatusHeld
		}
		return Outcome{Status: status, Event: req.Event, CommitID: req.CommitID, Comments: &n, PlannedReview: &req}
	}
	downgraded, outages := false, 0
	for {
		posted, err := r.d.GitHub.SubmitReview(ctx, r.o.Owner, r.o.Repo, r.o.Number, req)
		if err == nil {
			return r.readBack(ctx, posted.ID, posted.HTMLURL, &req, downgraded)
		}
		if !downgraded && req.Event != EventComment && selfVerdict(err) {
			req.Event, downgraded = EventComment, true
			continue
		}
		if !outage(err) || outages == len(outageWaits) || time.Since(r.start)+outageWaits[outages] > outageCap {
			return r.settle(ctx, err, req, downgraded)
		}
		// GitHub's own outage, no word about the review: the same review
		// again, once a look after the wait shows that none carries the
		// marker. A look that failed shows nothing, so it ends the run, and
		// so does one that took the run past the cap.
		found, lerr := r.lookAfter(ctx, outageWaits[outages])
		if lerr != nil || found != nil || time.Since(r.start) > outageCap {
			return r.settled(ctx, err, found, lerr, req, downgraded)
		}
		outages++
	}
}

// settle ends a run whose POST of req failed with err, refused or unclear:
// a review carrying the marker counts as posted. It is never posted again:
// GitHub can list a review it made seconds late, and a submitted review
// cannot be deleted.
func (r *run) settle(ctx context.Context, err error, req github.ReviewRequest, downgraded bool) Outcome {
	found, lerr := r.findPosted(ctx)
	if lerr == nil && found == nil && !refused(err) {
		found, lerr = r.lookLate(ctx)
	}
	return r.settled(ctx, err, found, lerr, req, downgraded)
}

// settled is the outcome of a POST of req that failed with err, after a look
// for the run's marker found found (nil: none) or failed with lerr.
func (r *run) settled(ctx context.Context, err error, found *github.Review, lerr error, req github.ReviewRequest, downgraded bool) Outcome {
	switch {
	case lerr == nil && found != nil:
		return r.readBack(ctx, found.DatabaseID, found.URL, &req, downgraded)
	case lerr == nil && refused(err):
		return Outcome{Status: StatusRejected, Message: err.Error(), Event: req.Event, EventDowngraded: downgraded}
	}
	msg := "post the review: " + err.Error()
	if lerr != nil {
		msg += "; then listing the reviews to look for the run marker failed: " + lerr.Error()
	} else {
		msg += "; no review carries the run marker"
	}
	return Outcome{Status: StatusError, Message: msg, Event: req.Event, EventDowngraded: downgraded}
}

// lookLate looks for a review carrying the run's marker again after each
// of lateLookWaits, and returns the first it finds (nil: none).
func (r *run) lookLate(ctx context.Context) (*github.Review, error) {
	for _, d := range lateLookWaits {
		if found, err := r.lookAfter(ctx, d); err != nil || found != nil {
			return found, err
		}
	}
	return nil, nil
}

// lookAfter waits d, then looks for a review carrying the run's marker
// (findPosted).
func (r *run) lookAfter(ctx context.Context, d time.Duration) (*github.Review, error) {
	if err := r.sleep(ctx, d); err != nil {
		return nil, err
	}
	return r.findPosted(ctx)
}

// sleep waits d (Deps.Sleep), or until ctx ends.
func (r *run) sleep(ctx context.Context, d time.Duration) error {
	if r.d.Sleep != nil {
		return r.d.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// again runs read, and again after each of readBackWaits while it fails
// with no answer GitHub gave (unanswered) or, with lag, GitHub answers it
// 404 (github.ErrNotFound): a review created a moment ago.
func (r *run) again(ctx context.Context, lag bool, read func() error) error {
	err := read()
	for _, d := range readBackWaits {
		if err == nil || !(unanswered(ctx, err) || lag && errors.Is(err, github.ErrNotFound)) {
			return err
		}
		if serr := r.sleep(ctx, d); serr != nil {
			return err
		}
		err = read()
	}
	return err
}

// unanswered reports whether a read failed with err without an answer from
// GitHub it could act on, so that reading again may work: a 5xx, or no
// HTTP status at all (a dropped connection, a TLS handshake timeout, an
// empty body), never a 4xx, nor a read the caller's ctx ended.
func unanswered(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var apiErr *github.APIError
	return !errors.As(err, &apiErr) || apiErr.Status >= 500
}

// selfVerdict reports whether err is GitHub refusing an APPROVE or
// REQUEST_CHANGES on the identity's own pull request (422 "Can not approve
// your own pull request", "Can not request changes on your own pull
// request").
func selfVerdict(err error) bool {
	var apiErr *github.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 422 {
		return false
	}
	text := strings.ToLower(strings.Join(append([]string{apiErr.Message}, apiErr.Details...), " "))
	return strings.Contains(text, "your own pull request")
}

// outageRe matches an error detail that says only that GitHub's Git service
// is unavailable: GitHub joins the same words once per inline comment into
// one detail ("X", "X and X", "X, X, and X").
var outageRe = regexp.MustCompile(`(?i)^git service unavailable(?:(?:, and |, | and )git service unavailable)*$`)

// outage reports whether err is GitHub refusing a review because its own Git
// service is down: a 422 whose every detail says so and nothing else
// (outageRe). Any word about the review itself makes it a refusal.
func outage(err error) bool {
	var apiErr *github.APIError
	return errors.As(err, &apiErr) && apiErr.Status == 422 && len(apiErr.Details) > 0 &&
		!slices.ContainsFunc(apiErr.Details, func(d string) bool { return !outageRe.MatchString(d) })
}

// refused reports whether GitHub answered err with a 4xx: the request was
// refused, so it created nothing.
func refused(err error) bool {
	var apiErr *github.APIError
	return errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500
}

// findPosted returns the first submitted review by the reviewer login (or a
// former login) carrying the run's marker, or nil. A list of the PR's
// reviews cut at the client's page limit without one is an error: the
// review may be among the ones left out, and posting would post it twice.
func (r *run) findPosted(ctx context.Context) (*github.Review, error) {
	var reviews []github.Review
	var complete bool
	err := r.again(ctx, false, func() (err error) {
		reviews, complete, err = r.d.GitHub.AllReviews(ctx, r.o.Owner, r.o.Repo, r.o.Number)
		return err
	})
	if err != nil {
		return nil, err
	}
	re := markerRe(r.o.RunID)
	for _, rv := range reviews {
		if strings.EqualFold(rv.State, "PENDING") || !re.MatchString(rv.Body) || !r.ownLogin(github.Account(rv.AuthorLogin, rv.AuthorType)) {
			continue
		}
		return &rv, nil
	}
	if !complete {
		return nil, fmt.Errorf("the PR has more reviews than the list holds (%d read) and none read carries the run marker: "+
			"the review may be among the ones left out, so nothing is posted", len(reviews))
	}
	return nil, nil
}

// ownLogin reports whether login (Account form) is the reviewer login or a
// former one.
func (r *run) ownLogin(login string) bool {
	return github.SameAccount(login, r.o.Login) ||
		slices.ContainsFunc(r.o.FormerLogins, func(f string) bool { return github.SameAccount(login, f) })
}

// reviewState is the state a submitted review of event reads back with.
func reviewState(event string) string {
	switch event {
	case EventApprove:
		return "APPROVED"
	case EventRequestChanges:
		return "CHANGES_REQUESTED"
	}
	return "COMMENTED"
}

// eventOf is the event a review state was posted with ("" when unknown).
func eventOf(state string) string {
	switch strings.ToUpper(state) {
	case "APPROVED":
		return EventApprove
	case "CHANGES_REQUESTED":
		return EventRequestChanges
	case "COMMENTED":
		return EventComment
	}
	return ""
}

// readBack reads review id and its comments back and compares them with
// what was sent (sent nil: the review was already posted, by an earlier
// run of the tool or by hand, so its state and comments are reported, not
// compared).
func (r *run) readBack(ctx context.Context, id int64, url string, sent *github.ReviewRequest, downgraded bool) Outcome {
	out := Outcome{Status: StatusPosted, ReviewID: id, ReviewURL: url, EventDowngraded: downgraded}
	if sent == nil {
		out.Status = StatusAlreadyPosted
	} else {
		out.Event = sent.Event
	}
	var rest github.RESTReview
	err := r.again(ctx, true, func() (err error) {
		rest, err = r.d.GitHub.ReviewREST(ctx, r.o.Owner, r.o.Repo, r.o.Number, id)
		return err
	})
	if err != nil {
		out.Status, out.Message = StatusError, fmt.Sprintf("read review %d back: %v", id, err)
		return out
	}
	var comments []github.ReviewComment
	err = r.again(ctx, true, func() (err error) {
		comments, err = r.d.GitHub.ReviewComments(ctx, r.o.Owner, r.o.Repo, r.o.Number, id)
		return err
	})
	if err != nil {
		out.Status, out.Message = StatusError, fmt.Sprintf("read the comments of review %d back: %v", id, err)
		return out
	}
	n := len(comments)
	out.ReviewURL, out.State, out.CommitID, out.Comments = cmp.Or(rest.HTMLURL, url), rest.State, rest.CommitID, &n
	if sent == nil {
		out.Event = eventOf(rest.State)
	}
	var bad []string
	if !r.ownLogin(rest.UserLogin) {
		bad = append(bad, fmt.Sprintf("its author is %q, not %q", rest.UserLogin, r.o.Login))
	}
	if !strings.EqualFold(rest.CommitID, r.o.HeadSHA) {
		bad = append(bad, fmt.Sprintf("its commit is %q, not the head %s", rest.CommitID, r.o.HeadSHA))
	}
	if !markerRe(r.o.RunID).MatchString(rest.Body) {
		bad = append(bad, "its body lacks the run marker")
	}
	if sent != nil {
		if want := reviewState(sent.Event); !strings.EqualFold(rest.State, want) {
			bad = append(bad, fmt.Sprintf("its state is %s, not %s for %s", rest.State, want, sent.Event))
		}
		if n != len(sent.Comments) {
			bad = append(bad, fmt.Sprintf("it has %d inline comments, %d were sent", n, len(sent.Comments)))
		}
	}
	if len(bad) > 0 {
		out.Status, out.Mismatches = StatusReadbackMismatch, bad
	}
	return out
}

// checkAnchors checks every comment's lines against the pull request's
// diff (or, with LocalBase, the checkout's). It returns the comments off
// the diff and the indexes of those nothing could check; err when the
// diff could not be read at all.
func (r *run) checkAnchors(ctx context.Context, comments []github.DraftComment) (bad []BadAnchor, unchecked []int, err error) {
	if len(comments) == 0 {
		return nil, nil, nil
	}
	diffs, err := r.diffs(ctx, comments)
	if err != nil {
		return nil, nil, err
	}
	for i, c := range comments {
		fd := diffs[c.Path]
		if fd == nil {
			unchecked = append(unchecked, i)
			continue
		}
		if why := fd.check(c); why != "" {
			bad = append(bad, BadAnchor{Index: i, Path: c.Path, Line: c.Line, StartLine: c.StartLine, Side: c.Side, Why: why, Valid: fd.valid(c.Side)})
		}
	}
	return bad, unchecked, nil
}

// diffs reads the diff of every path the comments name; a nil entry is a
// file no source could check.
func (r *run) diffs(ctx context.Context, comments []github.DraftComment) (map[string]*fileDiff, error) {
	out := map[string]*fileDiff{}
	if r.o.LocalBase != "" {
		for _, c := range comments {
			if _, done := out[c.Path]; !done {
				out[c.Path] = r.gitDiff(ctx, r.o.LocalBase, c.Path, true)
			}
		}
		return out, nil
	}
	files, complete, err := r.prFiles(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range comments {
		if _, done := out[c.Path]; done {
			continue
		}
		f, ok := files[c.Path]
		switch {
		case !ok && complete:
			out[c.Path] = &fileDiff{}
		case !ok:
			out[c.Path] = nil // past the listing's cap: GitHub decides
		case !f.Truncated:
			fd, _ := parsePatch(f.Patch) // no hunk: no line to comment on
			out[c.Path] = &fd
		default:
			out[c.Path] = r.gitDiff(ctx, r.prMergeBase(ctx), c.Path, false)
		}
	}
	return out, nil
}

// prFiles reads the pull request's files as GitHub diffs them for
// HeadSHA: pulls/{n}/files while the PR's head is HeadSHA, else (the PR
// moved on while the judge worked) the comparison of its base with
// HeadSHA. complete is false when the list may lack files.
func (r *run) prFiles(ctx context.Context) (map[string]github.FileDelta, bool, error) {
	var base, head string
	err := r.again(ctx, false, func() (err error) {
		base, head, err = r.d.GitHub.PullSHAs(ctx, r.o.Owner, r.o.Repo, r.o.Number)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	r.baseSHA = base
	var files []github.FileDelta
	complete := true
	if strings.EqualFold(head, r.o.HeadSHA) || base == "" {
		err = r.again(ctx, false, func() (err error) {
			files, complete, err = r.d.GitHub.PullFiles(ctx, r.o.Owner, r.o.Repo, r.o.Number)
			return err
		})
	} else {
		err = r.again(ctx, false, func() (err error) {
			files, err = r.d.GitHub.CompareFiles(ctx, r.o.Owner, r.o.Repo, base, r.o.HeadSHA)
			return err
		})
		complete = len(files) < github.CompareFileLimit
	}
	if err != nil {
		return nil, false, err
	}
	m := make(map[string]github.FileDelta, len(files))
	for _, f := range files {
		m[f.Path] = f
	}
	return m, complete, nil
}

// prMergeBase is the merge base of the PR's base.sha and HeadSHA in the
// checkout, "" when either commit is missing there.
func (r *run) prMergeBase(ctx context.Context) string {
	if r.mbDone {
		return r.mergeBase
	}
	r.mbDone = true
	if r.baseSHA == "" {
		return ""
	}
	for _, sha := range []string{r.baseSHA, r.o.HeadSHA} {
		if _, err := r.d.Git.RevParse(ctx, r.d.Dir, sha); err != nil {
			return ""
		}
	}
	mb, err := r.d.Git.MergeBase(ctx, r.d.Dir, r.baseSHA, r.o.HeadSHA)
	if err != nil {
		return ""
	}
	r.mergeBase = mb
	return mb
}

// gitDiff reads path's diff from base to HeadSHA in the checkout; nil when
// it cannot tell (no base, git failed, a binary file). An empty diff is a
// file the range does not change when unchanged counts (a local replay's
// whole diff), else nil: GitHub listed the file, so git's answer is the
// odd one and GitHub decides.
func (r *run) gitDiff(ctx context.Context, base, path string, unchanged bool) *fileDiff {
	if base == "" {
		return nil
	}
	patch, err := r.d.Git.FileDiff(ctx, r.d.Dir, base, r.o.HeadSHA, path)
	if err != nil {
		return nil
	}
	if strings.TrimSpace(patch) == "" {
		if unchanged {
			return &fileDiff{}
		}
		return nil
	}
	fd, ok := parsePatch(patch)
	if !ok {
		return nil
	}
	return &fd
}
