package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// batchSize caps the pN aliases per batched query.
const batchSize = 40

// PRDetails is what the poller stores for a pull request whose radar row
// changed. Logins are GraphQL logins, which never carry the "[bot]" suffix;
// compare them with SameLogin.
type PRDetails struct {
	NodeID      string
	Number      int
	Title       string
	URL         string
	AuthorLogin string // "" for a deleted (ghost) author
	AuthorType  string // GraphQL __typename: User, Bot, Mannequin, ...
	// AuthorAssociation is the author's relationship with the repository
	// (OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, FIRST_TIME_CONTRIBUTOR,
	// FIRST_TIMER, MANNEQUIN, NONE), as of now.
	AuthorAssociation string
	Labels            []string
	// LabelsComplete is true when Labels is every label of the pull request.
	// GitHub returned a single page of at most 100 labels; when the
	// connection reports more, the list is truncated and must not be used to
	// decide that a skip label is absent.
	LabelsComplete    bool
	HeadRefName       string
	BaseRefName       string
	IsCrossRepository bool
	State             string // OPEN | CLOSED | MERGED
	Merged            bool
	MergedAt          time.Time // zero when not merged
	ClosedAt          time.Time // zero when open
	UpdatedAt         time.Time
	IsDraft           bool
	HeadRefOid        string
	BaseRefOid        string   // the base of the PR's last sync, which trails the branch until its next push
	BaseTipOid        string   // the base branch's tip now (baseRef's target); "" when the branch is gone
	Assignees         []string // logins; never nil
	ReviewRequests    []Reviewer
	LatestReviews     []LatestReview // latest review per reviewer; never nil
	// LatestReviewsComplete is true when LatestReviews has every reviewer's
	// latest review (one page of at most 100); when false, the
	// identity's own review may be missing from the list.
	LatestReviewsComplete bool
	// ReviewRequestEvents are the newest review requests of the timeline
	// (at most 10, oldest first); never nil.
	ReviewRequestEvents []ReviewRequestEvent
	// Size of the whole pull request (merge base of BaseRefOid ... HeadRefOid).
	Additions    int
	Deletions    int
	ChangedFiles int
	Commits      int
	// Files are the paths the pull request changes at HeadRefOid, in
	// GitHub's order: one page of at most 100 (a rename lists its new path
	// only); nil when GitHub returned no list. FilesComplete is true when
	// they are every changed file. FilesRenamed is true when one of them is
	// a rename (changeType RENAMED), whose previous path the list leaves
	// out: ListFiles names both.
	Files         []string
	FilesComplete bool
	FilesRenamed  bool
	// CI is the head commit's checks.
	CI CIRollup
	// ActivityAt is the pull request's last activity: the latest of its
	// opening, a description edit, the head commit (its committer date, never
	// past UpdatedAt), a force push, a comment, a review (a reply in a thread
	// is one), a label added or removed, a review requested or removed, ready
	// for review or back to draft, a title rename, a base change, a close, a
	// reopen and a merge (activityTypes; bots count, checks do not). Unlike
	// UpdatedAt it does not move for what a reviewer never sees (a project
	// field, a resolved thread, someone's pending review, a deleted comment),
	// nor for the factory's own notes: the fix loop's seen note
	// (seenNoteMarker), which says only that the loop saw a finding, and the
	// push note (PushNoteMarker), which says only that a commit changed a
	// comment's lines. Zero when GitHub returned no timeline.
	ActivityAt time.Time
	// ReviewGate is what GitHub's merge gate says of the reviews; nil when
	// GitHub returned no reviewDecision or latestOpinionatedReviews.
	ReviewGate *ReviewGate
	// MergeState is GitHub's mergeStateStatus of the pull request: BEHIND,
	// BLOCKED, CLEAN, DIRTY, DRAFT, HAS_HOOKS, UNKNOWN (GitHub is still
	// computing it) or UNSTABLE; "" when GitHub did not say.
	MergeState string
	// Remarks are the submitted reviews and issue comments among the
	// activity timeline's last ten items, as it lists them (oldest first),
	// and those of the last two reviews it does not list, each before the
	// first remark submitted after it; nil when GitHub returned no
	// timeline. A reply in a review thread is a review of its own, with no
	// body, which the timeline never lists. AddReviews adds those of a wider
	// read (LastReviews).
	Remarks []Remark
	// ReviewsFrom is when the oldest of the last reviews read (the last two,
	// or AddReviews' ten) was submitted, when GitHub has reviews before them:
	// a thread reply before it may exist though Remarks holds none. Zero
	// when every review was read.
	ReviewsFrom time.Time
}

// ReviewWindow is what the last reviews of a pull request say: the last two
// Details reads, or the ten of LastReviews.
type ReviewWindow struct {
	Remarks []Remark // the submitted ones, as GitHub lists them, each resolved (Remark.AnswersKnown)
	// From is PRDetails.ReviewsFrom: the oldest one's submission when GitHub
	// has reviews before them, zero when it has none.
	From time.Time
	// ActivityAt is when the latest one that is not a note of the factory's
	// (reviewJSON.note) was submitted (PRDetails.ActivityAt); zero when there is none.
	ActivityAt time.Time
}

// AddReviews adds a wider read of the pull request's last reviews
// (LastReviews) to d: the reviews Remarks lacks, each before the first
// remark submitted after it, what those it holds answer, their activity,
// and ReviewsFrom. Without a timeline Remarks and ActivityAt stay unknown.
func (d *PRDetails) AddReviews(w ReviewWindow) {
	d.ReviewsFrom = w.From
	if d.Remarks != nil {
		d.Remarks = insertReviews(d.Remarks, w.Remarks)
	}
	if !d.ActivityAt.IsZero() {
		d.ActivityAt = latest(d.ActivityAt, w.ActivityAt)
	}
}

// Remark is a submitted review or an issue comment on a pull request
// (PRDetails.Remarks): who wrote it and when, never what it says.
type Remark struct {
	Review bool      // a submitted review (a reply in a thread is one); false: an issue comment
	ID     string    // a review's node id (ReviewAnswers); "" for an issue comment
	At     time.Time // the review's submittedAt, the comment's createdAt
	Author string    // Account form ("app[bot]" for a bot); "" for a ghost
	Bot    bool      // the author is a bot
	// Association is the author's authorAssociation with the repository
	// (OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, FIRST_TIME_CONTRIBUTOR,
	// FIRST_TIMER, MANNEQUIN, NONE), as the reading identity sees it; ""
	// when GitHub did not say.
	Association string
	// Answers are the authors (Account form) of the threads the review's
	// inline comments reply to: GitHub's replyTo, a thread's first comment.
	// Details reads them for the last two reviews only, LastReviews for the
	// last ten (AnswersKnown; ReviewAnswers reads them for others, Resolve), with
	// Comments, how many inline comments the review has (of its first ten):
	// a comment that starts a thread answers none, so a review whose
	// comments all start threads has Comments and no Answers, and one with a
	// body alone has neither.
	Answers      []string
	AnswersKnown bool
	Comments     int
}

// ReviewAnswer is what a review's inline comments answer (Remark.Answers
// and Remark.Comments), as Details and ReviewAnswers read it.
type ReviewAnswer struct {
	Answers  []string // the authors (Account form) of the threads they reply to, each once; nil: none
	Comments int      // how many inline comments the review has (of its first ten)
}

// Resolve records what r's inline comments answer: AnswersKnown, Answers
// and Comments.
func (r *Remark) Resolve(a ReviewAnswer) {
	r.AnswersKnown, r.Answers, r.Comments = true, a.Answers, a.Comments
}

// reviewCommentsFields selects a review's inline comments with the author
// of the thread each replies to (reviewCommentsJSON): Details' replies
// connection and ReviewAnswers.
const reviewCommentsFields = `comments(first: 10) { nodes { replyTo { author { login __typename } } } }`

// repliesCommentsFields selects, for Details' replies connection, what
// reviewCommentsFields does and each comment's text, by which the fix
// loop's seen note and the push note are told (note). GitHub prices connections, not
// fields, so the text costs no point (detailsFragment's doc); it is the
// text of at most ten comments of each of a pull request's last two reviews
// (of its last ten in LastReviews, which reads the same).
const repliesCommentsFields = `comments(first: 10) { nodes { body replyTo { author { login __typename } } } }`

// reviewCommentsJSON is a review's inline comments as reviewCommentsFields
// reads them; Body only as repliesCommentsFields does.
type reviewCommentsJSON struct {
	Nodes []struct {
		Body    string `json:"body"`
		ReplyTo *struct {
			Author *actorJSON `json:"author"`
		} `json:"replyTo"`
	} `json:"nodes"`
}

// seenNoteMarker is the marker that ends the fix loop's seen note (the
// factory's seen_notes.go): the judge's reply marker (postreview.ReplyMarker)
// with a run id "seen-<review id>" and the kind ack (postreview.IsSeenNote,
// which this package cannot import; both packages' tests pin the same line).
var seenNoteMarker = regexp.MustCompile(`<!-- magnum:reply run=seen-\S+ kind=ack -->`)

// note reports whether the comments are those of a review that is a note of
// the factory's and nothing else: at least one comment, each a reply in a
// thread that carries seenNoteMarker or is a push note (IsPushNote). Such a review is no activity (activityAt). A
// comment that starts a thread or carries no such marker (a person's reply,
// the fixer's, the judge's reply of a reply round) makes the review count.
// The marker is all this reader has: it does not know which identity
// reviews the pull request.
func (c reviewCommentsJSON) note() bool {
	for _, n := range c.Nodes {
		if n.ReplyTo == nil || !seenNoteMarker.MatchString(n.Body) && !IsPushNote(n.Body) {
			return false
		}
	}
	return len(c.Nodes) > 0
}

// answer is what the comments answer: the threads' authors in Account form
// (a ghost's left out, each once; nil when none) and their count.
func (c reviewCommentsJSON) answer() ReviewAnswer {
	var to []string
	for _, n := range c.Nodes {
		if n.ReplyTo != nil && n.ReplyTo.Author != nil && n.ReplyTo.Author.Login != "" {
			if a := Account(n.ReplyTo.Author.Login, n.ReplyTo.Author.Typename); !slices.Contains(to, a) {
				to = append(to, a)
			}
		}
	}
	return ReviewAnswer{Answers: to, Comments: len(c.Nodes)}
}

// ReviewGate is what GitHub's branch protection makes of a pull request's
// reviews: its reviewDecision and the reviews that decision counts. A
// GitHub App's review never counts, so a PR an App approved can still wait
// for a person's approval.
type ReviewGate struct {
	// Decision is GitHub's reviewDecision: APPROVED, CHANGES_REQUESTED or
	// REVIEW_REQUIRED; "" (null) when the base branch requires no review.
	Decision string
	// Opinions are latestOpinionatedReviews(writersOnly: true): the latest
	// approval or changes request (DISMISSED once dismissed) of each
	// reviewer with write access, which is what Decision counts, with when
	// it was submitted; never nil. A later COMMENTED review never replaces
	// one here, as it does in latestReviews.
	Opinions []LatestReview
	// Complete is true when Opinions is every one (one page of at most 100).
	Complete bool
}

// CIRollup is the status check rollup of a pull request's head commit.
type CIRollup struct {
	SHA   string // the commit; "" when GitHub listed none
	State string // GitHub's rollup: SUCCESS | FAILURE | PENDING | ERROR | EXPECTED; "" when the commit has no checks
	// Total is len(Checks) plus the checks GitHub did not return (past its
	// page of 100).
	Total int
	// Complete is true when Checks is every check: GitHub returned a single
	// page of at most 100.
	Complete bool
	// Checks is the latest run of each check (a check run's WorkflowFile
	// and Name, a commit status's context apart), in GitHub's order; never
	// nil. A re-run, or a SKIPPED run left from a draft, supersedes or is
	// superseded by the same job's other runs.
	Checks []Check
	// Counts are the rollup's own counts by state, as CIStates reads them
	// (superseded runs included, so not Checks' tally): the poll compares
	// the two to tell that a check finished on a rollup whose state did not
	// move. A zero Total when GitHub gave none.
	Counts CICounts
}

// Check is one check run or commit status of a CIRollup.
type Check struct {
	Name  string // the check run's name or the status's context
	State string // CheckPassed | CheckFailed | CheckPending | CheckSkipped
	// Workflow is the name the GitHub Actions workflow whose run the check
	// belongs to declares; "" for a commit status or another app's check
	// run. Any workflow file may declare any name, a file the PR adds
	// included.
	Workflow string
	// WorkflowFile is that workflow's file as GitHub's path to the workflow
	// ends ("ci.yml" for .github/workflows/ci.yml, from the workflow's
	// resourcePath "/<owner>/<repo>/actions/workflows/ci.yml"); "" where
	// Workflow is. Runs are told apart by it, not by Workflow.
	WorkflowFile string
	// Status is true for a commit status (the statuses API, which anyone
	// who can write to the repository posts), false for a check run: the
	// two are never taken for runs of one check.
	Status bool
	// At is when the check finished, else started (a check run), or was
	// posted (a commit status); zero for a check run not started yet.
	At time.Time
	// URL is the page of the run: a check run's detailsUrl (a GitHub
	// Actions job's page), else its check run page on GitHub, a commit
	// status's targetUrl; "" for a status that posted none. Whoever posts
	// the check sets it: a link to show, never one to follow.
	URL string
}

// Check.State values.
const (
	CheckPassed  = "passed"  // a check run's SUCCESS or NEUTRAL, a status's SUCCESS
	CheckFailed  = "failed"  // FAILURE, TIMED_OUT, CANCELLED, ACTION_REQUIRED, STARTUP_FAILURE, STALE; a status's FAILURE or ERROR
	CheckPending = "pending" // a check run not COMPLETED, a status PENDING or EXPECTED
	CheckSkipped = "skipped" // SKIPPED
)

// Reviewer is a requested reviewer. For Type "Team", Login is the team slug.
type Reviewer struct {
	Type  string // User | Bot | Mannequin | Team
	Login string
}

// LatestReview is one entry of a pull request's latestReviews.
type LatestReview struct {
	State       string // APPROVED | CHANGES_REQUESTED | COMMENTED | DISMISSED | PENDING
	SubmittedAt time.Time
	AuthorLogin string // "" for a ghost
	AuthorType  string
	CommitOid   string // "" when the commit is gone
}

// PRState is the closed/merged confirmation of one pull request.
type PRState struct {
	State      string // OPEN | CLOSED | MERGED
	Merged     bool
	MergedAt   time.Time // zero when not merged
	ClosedAt   time.Time // zero when open
	HeadRefOid string
	// MergeCommitOid is the commit the merge put on the base branch: the
	// merge commit, the squash commit or the last rebased commit ("" until
	// merged). Its first parent is the base branch before the merge.
	MergeCommitOid string
}

// detailsFragment reads labels, latestReviews, the changed files and the
// head commit's checks in one page of 100 (GitHub's maximum); pageInfo and
// totalCount tell whether that page was everything (PRDetails.LabelsComplete,
// PRDetails.LatestReviewsComplete, PRDetails.FilesComplete,
// CIRollup.Complete). The checks add two connections per pull request (3
// points instead of 2 for a batch of 40); with each check's workflow (three
// objects) a batch stays under 30k of GitHub's 500k nodes. The files add one
// connection and 100 nodes per pull request: GitHub's dry run
// (rateLimit(dryRun: true), 2026-10-06) priced batches of 1, 10, 20 and 40
// at 1, 1, 1 and 3 points without them and 1, 1, 2 and 3 with them. A second
// page would be a query of its own (a point each) for every head of a PR
// with more than 100 files, so there is none here: FilesComplete says the
// list was cut, and the poller reads such a list whole through REST once
// per head and base branch (ListFilesAt, no GraphQL point; 2026-11-26). The activity timeline (PRDetails.ActivityAt) adds one connection
// of ten small nodes per pull request: the dry run priced batches of 1, 10,
// 20, 30 and 40 at 1, 1, 2, 3 and 4 points with it and 1, 1, 2, 2 and 3
// without (2026-10-06), at most one point more per batch. The review gate
// (PRDetails.ReviewGate: reviewDecision and latestOpinionatedReviews) adds
// one connection of small nodes per pull request and cost nothing: the dry
// run priced batches of 1, 10, 20, 30 and 40 at 1, 1, 2, 3 and 4 points with
// and without it (2026-10-06). The remarks (PRDetails.Remarks) add the
// authors of the timeline's reviews and issue comments and their
// authorAssociation, which cost nothing (GitHub prices connections, not
// fields), and one connection of the last two reviews with the authors of the
// threads their inline comments answer (replyTo, a nested connection): the
// dry run priced batches of 1, 5, 10, 15, 20, 30 and 40 at 1, 1, 1, 2, 3, 4
// and 5 points with them and 1, 1, 1, 2, 2, 3 and 4 without (2026-10-06), at
// most one point more per batch, none for the few PRs a poll usually reads.
// The nested connection on every timeline review instead doubled the price
// (8 points for 40), and three reviews instead of two cost 6. That
// connection was the timeline's last two reviews until 2026-11-09; it is
// now the reviews' (reviews(last: 2)), since the timeline never lists a
// reply in a thread (a review with no body whose comments all reply), and
// reads each one's submission time, author and authorAssociation: the same
// shape, two nodes with the same nested comments, and fields, which GitHub
// does not price (not priced again by a dry run). Replies in threads now
// often fill both nodes, so the timeline's newest reviews with a body are
// resolved through ReviewAnswers instead (1 point per repository batch,
// only for a review newer than magnum's latest one), where the timeline's
// last two resolved them for free before. The poll asks
// ReviewAnswers about the reviews it needs beyond those two: 1 point a call
// of up to 100 reviews, where the last ten reviews here would price batches
// of 10, 20 and 40 at 2, 4 and 8 points instead of 1, 3 and 5 (dry run,
// 2026-10-16). GitHub's merge state (PRDetails.MergeState) and the checks'
// pages (Check.URL) are fields, which GitHub does not price, and so is the
// base branch's tip (baseRef's target, PRDetails.BaseTipOid): an object
// and its field, no connection.
// The connection's pageInfo (PRDetails.ReviewsFrom) is a field too. By
// GitHub's rule (one request per connection, a hundred requests a point,
// which gives the dry runs above) a pull request is 13 requests of up to 583
// nodes here, 0.13 points; the reviews behind magnum's own are read apart,
// for the pull requests that need it (LastReviews).
const detailsFragment = `fragment PRDetails on PullRequest {
  id number title url
  author { login __typename } authorAssociation
  labels(first: 100) { totalCount pageInfo { hasNextPage } nodes { name } }
  headRefName baseRefName baseRef { target { oid } } isCrossRepository
  state merged mergedAt closedAt createdAt updatedAt lastEditedAt isDraft headRefOid baseRefOid mergeStateStatus
  additions deletions changedFiles commits { totalCount }
  files(first: 100) { totalCount pageInfo { hasNextPage } nodes { path changeType } }
  assignees(first: 10) { nodes { login } }
  reviewRequests(first: 30) { nodes { requestedReviewer { __typename ... on User { login } ... on Bot { login } ... on Mannequin { login } ... on Team { slug } } } }
  latestReviews(first: 100) { totalCount pageInfo { hasNextPage } nodes { state submittedAt author { login __typename } commit { oid } } }
  reviewDecision
  latestOpinionatedReviews(first: 100, writersOnly: true) { totalCount pageInfo { hasNextPage } nodes { state submittedAt author { login __typename } commit { oid } } }
  timelineItems(itemTypes: [REVIEW_REQUESTED_EVENT], last: 10) { nodes { ... on ReviewRequestedEvent { createdAt actor { login } requestedReviewer { __typename ... on User { login } ... on Bot { login } ... on Mannequin { login } ... on Team { slug } } } } }
  activity: timelineItems(last: 10, itemTypes: [` + activityTypes + `]) { nodes { __typename ... on PullRequestReview { id submittedAt author { login __typename } authorAssociation } ... on IssueComment { createdAt author { login __typename } authorAssociation } ` + activityEvents + ` } }
  replies: reviews(last: 2) { ` + reviewWindowFields + ` }
  headCommit: commits(last: 1) { nodes { commit { oid statusCheckRollup { state contexts(first: 100) { totalCount pageInfo { hasNextPage } ` + stateCountFields + ` ` + contextNodes + ` } } committedDate } } }
}`

// reviewWindowFields selects what reviewWindowJSON reads of a pull
// request's last reviews.
const reviewWindowFields = `pageInfo { hasPreviousPage } nodes { id submittedAt author { login __typename } authorAssociation ` + repliesCommentsFields + ` }`

// contextNodes selects what Details and CommitChecks read of each context of
// a check rollup (contextJSON): a check run's name, status, conclusion,
// times, pages (detailsUrl and url, Check.URL) and workflow (its name and
// the resourcePath that names its file, a field of an object read already,
// which GitHub does not price), a commit status's context, state, time and
// target.
const contextNodes = `nodes { __typename ... on CheckRun { name status conclusion startedAt completedAt detailsUrl url checkSuite { workflowRun { workflow { name resourcePath } } } } ... on StatusContext { context state createdAt targetUrl } }`

// activityTypes are the timeline items that are activity on a pull request
// (PRDetails.ActivityAt): what a reviewer sees happen to it. A review counts
// when submitted (submittedAt; a pending one is null), every other item when
// it happened (createdAt, activityEvents).
const activityTypes = "ISSUE_COMMENT, PULL_REQUEST_REVIEW, LABELED_EVENT, UNLABELED_EVENT, " +
	"REVIEW_REQUESTED_EVENT, REVIEW_REQUEST_REMOVED_EVENT, READY_FOR_REVIEW_EVENT, CONVERT_TO_DRAFT_EVENT, RENAMED_TITLE_EVENT, " +
	"BASE_REF_CHANGED_EVENT, AUTOMATIC_BASE_CHANGE_SUCCEEDED_EVENT, CLOSED_EVENT, REOPENED_EVENT, MERGED_EVENT, HEAD_REF_FORCE_PUSHED_EVENT"

// activityEvents selects when each activityTypes item but the review and
// the issue comment (which the fragment reads with their authors) happened.
const activityEvents = "... on LabeledEvent { createdAt } ... on UnlabeledEvent { createdAt } " +
	"... on ReviewRequestedEvent { createdAt } ... on ReviewRequestRemovedEvent { createdAt } ... on ReadyForReviewEvent { createdAt } " +
	"... on ConvertToDraftEvent { createdAt } ... on RenamedTitleEvent { createdAt } ... on BaseRefChangedEvent { createdAt } " +
	"... on AutomaticBaseChangeSucceededEvent { createdAt } ... on ClosedEvent { createdAt } ... on ReopenedEvent { createdAt } " +
	"... on MergedEvent { createdAt } ... on HeadRefForcePushedEvent { createdAt }"

const stateFragment = `fragment PRState on PullRequest { number state merged mergedAt closedAt headRefOid mergeCommit { oid } }`

type actorJSON struct {
	Login    string `json:"login"`
	Typename string `json:"__typename"`
}

// connInfo is what a GraphQL connection reports about its size.
type connInfo struct {
	TotalCount int `json:"totalCount"`
	PageInfo   struct {
		HasNextPage bool `json:"hasNextPage"`
	} `json:"pageInfo"`
}

// complete reports whether fetched nodes are the whole connection: no further
// page, and no more items than were fetched.
func (c connInfo) complete(fetched int) bool {
	return !c.PageInfo.HasNextPage && c.TotalCount <= fetched
}

// refJSON is a branch with the commit it points at (detailsJSON's baseRef);
// Target is null when GitHub does not say.
type refJSON struct {
	Target *struct {
		Oid string `json:"oid"`
	} `json:"target"`
}

type detailsJSON struct {
	ID     string     `json:"id"`
	Number int        `json:"number"`
	Title  string     `json:"title"`
	URL    string     `json:"url"`
	Author *actorJSON `json:"author"`
	Labels struct {
		connInfo
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	HeadRefName       string    `json:"headRefName"`
	BaseRefName       string    `json:"baseRefName"`
	IsCrossRepository bool      `json:"isCrossRepository"`
	State             string    `json:"state"`
	Merged            bool      `json:"merged"`
	MergedAt          time.Time `json:"mergedAt"`
	ClosedAt          time.Time `json:"closedAt"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
	LastEditedAt      time.Time `json:"lastEditedAt"` // zero (null) when never edited
	AuthorAssociation string    `json:"authorAssociation"`
	IsDraft           bool      `json:"isDraft"`
	HeadRefOid        string    `json:"headRefOid"`
	BaseRefOid        string    `json:"baseRefOid"`
	BaseRef           *refJSON  `json:"baseRef"` // null: the base branch is gone
	MergeStateStatus  string    `json:"mergeStateStatus"`
	Additions         int       `json:"additions"`
	Deletions         int       `json:"deletions"`
	ChangedFiles      int       `json:"changedFiles"`
	Commits           struct {
		TotalCount int `json:"totalCount"`
	} `json:"commits"`
	Files *struct {
		connInfo
		Nodes []struct {
			Path       string `json:"path"`
			ChangeType string `json:"changeType"` // ADDED, CHANGED, COPIED, DELETED, MODIFIED, RENAMED
		} `json:"nodes"`
	} `json:"files"` // null: GitHub listed no files
	Assignees struct {
		Nodes []struct {
			Login string `json:"login"`
		} `json:"nodes"`
	} `json:"assignees"`
	ReviewRequests struct {
		Nodes []struct {
			RequestedReviewer *struct {
				Typename string `json:"__typename"`
				Login    string `json:"login"`
				Slug     string `json:"slug"`
			} `json:"requestedReviewer"`
		} `json:"nodes"`
	} `json:"reviewRequests"`
	LatestReviews struct {
		connInfo
		Nodes []struct {
			State       string     `json:"state"`
			SubmittedAt time.Time  `json:"submittedAt"`
			Author      *actorJSON `json:"author"`
			Commit      *struct {
				Oid string `json:"oid"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"latestReviews"`
	ReviewDecision           *string `json:"reviewDecision"` // null: no review required
	LatestOpinionatedReviews *struct {
		connInfo
		Nodes []struct {
			State       string     `json:"state"`
			SubmittedAt time.Time  `json:"submittedAt"`
			Author      *actorJSON `json:"author"`
			Commit      *struct {
				Oid string `json:"oid"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"latestOpinionatedReviews"` // null: an answer without the gate
	ReviewRequested reviewRequestsJSON `json:"timelineItems"`
	Activity        *struct {
		Nodes []struct {
			Typename    string     `json:"__typename"`
			ID          string     `json:"id"`                // a review
			CreatedAt   time.Time  `json:"createdAt"`         // every item but a review
			SubmittedAt time.Time  `json:"submittedAt"`       // a review; null while pending
			Author      *actorJSON `json:"author"`            // a review or an issue comment; null: a ghost
			Association string     `json:"authorAssociation"` // a review or an issue comment
		} `json:"nodes"`
	} `json:"activity"` // null: GitHub returned no timeline
	// Replies are the last two reviews with the authors of the comments
	// their inline comments reply to (Remark.Answers): GitHub's reviews,
	// whose list holds a reply in a thread (a review with no body whose
	// comments all reply), which the timeline never lists.
	Replies    *reviewWindowJSON `json:"replies"`
	HeadCommit struct {
		Nodes []struct {
			Commit struct {
				Oid               string    `json:"oid"`
				CommittedDate     time.Time `json:"committedDate"`
				StatusCheckRollup *struct {
					State    string             `json:"state"`
					Contexts rollupContextsJSON `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"headCommit"`
}

// rollupContextsJSON is a check rollup's contexts connection as Details and
// CommitChecks read it: its size, its counts by state (stateCountFields,
// Details only) and its nodes (contextNodes).
type rollupContextsJSON struct {
	connInfo
	stateCountsJSON
	Nodes []contextJSON `json:"nodes"`
}

// contextJSON is one context of a check rollup: a check run or a commit
// status.
type contextJSON struct {
	Typename    string    `json:"__typename"`
	Name        string    `json:"name"`        // CheckRun
	Status      string    `json:"status"`      // CheckRun
	Conclusion  string    `json:"conclusion"`  // CheckRun
	StartedAt   time.Time `json:"startedAt"`   // CheckRun
	CompletedAt time.Time `json:"completedAt"` // CheckRun
	DetailsURL  string    `json:"detailsUrl"`  // CheckRun: the integrator's page of the run; null for some apps
	Page        string    `json:"url"`         // CheckRun: the check run's page on GitHub
	CheckSuite  *struct {
		WorkflowRun *struct {
			Workflow struct {
				Name         string `json:"name"`
				ResourcePath string `json:"resourcePath"`
			} `json:"workflow"`
		} `json:"workflowRun"`
	} `json:"checkSuite"` // CheckRun
	Context   string    `json:"context"`   // StatusContext
	State     string    `json:"state"`     // StatusContext
	CreatedAt time.Time `json:"createdAt"` // StatusContext
	TargetURL string    `json:"targetUrl"` // StatusContext; null when the status posted none
}

// checks is the latest run of each check of the connection's nodes
// (olderRun), normalized (checkRunState, statusState), in GitHub's order;
// never nil. A check is a check run's workflow file (else, for a run read
// without one, its workflow's name) and name, or a commit status's context:
// a workflow file a PR adds never replaces the runs of another file that
// declares the same name, nor a status a check run.
func (r rollupContextsJSON) checks() []Check {
	out := []Check{}
	type key struct {
		status         bool
		workflow, name string
	}
	at := map[key]int{} // index in out
	for _, n := range r.Nodes {
		var c Check
		switch n.Typename {
		case "CheckRun":
			c = Check{Name: n.Name, State: checkRunState(n.Status, n.Conclusion), At: n.CompletedAt, URL: cmp.Or(n.DetailsURL, n.Page)}
			if c.At.IsZero() {
				c.At = n.StartedAt
			}
			if n.CheckSuite != nil && n.CheckSuite.WorkflowRun != nil {
				w := n.CheckSuite.WorkflowRun.Workflow
				c.Workflow, c.WorkflowFile = w.Name, workflowFile(w.ResourcePath)
			}
		case "StatusContext":
			c = Check{Name: n.Context, State: statusState(n.State), Status: true, At: n.CreatedAt, URL: n.TargetURL}
		default:
			continue
		}
		k := key{c.Status, cmp.Or(c.WorkflowFile, c.Workflow), c.Name}
		if i, ok := at[k]; !ok {
			at[k] = len(out)
			out = append(out, c)
		} else if !olderRun(c, out[i]) {
			out[i] = c
		}
	}
	return out
}

// workflowsPath is where GitHub's path to a workflow names its file
// ("/<owner>/<repo>/actions/workflows/ci.yml").
const workflowsPath = "/actions/workflows/"

// workflowFile is Check.WorkflowFile of a workflow whose resourcePath is p:
// the rest of p after workflowsPath ("ci.yml"), p itself when it has none.
func workflowFile(p string) string {
	if _, file, ok := strings.Cut(p, workflowsPath); ok {
		return file
	}
	return p
}

func (d detailsJSON) details() PRDetails {
	out := PRDetails{
		NodeID:            d.ID,
		Number:            d.Number,
		Title:             d.Title,
		URL:               d.URL,
		Labels:            []string{},
		HeadRefName:       d.HeadRefName,
		BaseRefName:       d.BaseRefName,
		IsCrossRepository: d.IsCrossRepository,
		State:             d.State,
		Merged:            d.Merged,
		MergedAt:          d.MergedAt,
		ClosedAt:          d.ClosedAt,
		UpdatedAt:         d.UpdatedAt,
		IsDraft:           d.IsDraft,
		HeadRefOid:        d.HeadRefOid,
		BaseRefOid:        d.BaseRefOid,
		MergeState:        d.MergeStateStatus,
		Assignees:         []string{},
		ReviewRequests:    []Reviewer{},
		LatestReviews:     []LatestReview{},
		Additions:         d.Additions,
		Deletions:         d.Deletions,
		ChangedFiles:      d.ChangedFiles,
		Commits:           d.Commits.TotalCount,
	}
	if d.Author != nil {
		out.AuthorLogin, out.AuthorType = d.Author.Login, d.Author.Typename
	}
	if d.BaseRef != nil && d.BaseRef.Target != nil {
		out.BaseTipOid = d.BaseRef.Target.Oid
	}
	out.AuthorAssociation = d.AuthorAssociation
	out.LabelsComplete = d.Labels.complete(len(d.Labels.Nodes))
	for _, l := range d.Labels.Nodes {
		out.Labels = append(out.Labels, l.Name)
	}
	for _, a := range d.Assignees.Nodes {
		if a.Login != "" {
			out.Assignees = append(out.Assignees, a.Login)
		}
	}
	for _, n := range d.ReviewRequests.Nodes {
		r := n.RequestedReviewer
		if r == nil {
			continue
		}
		login := r.Login
		if r.Typename == "Team" {
			login = r.Slug
		}
		out.ReviewRequests = append(out.ReviewRequests, Reviewer{Type: r.Typename, Login: login})
	}
	out.LatestReviewsComplete = d.LatestReviews.complete(len(d.LatestReviews.Nodes))
	for _, n := range d.LatestReviews.Nodes {
		lr := LatestReview{State: n.State, SubmittedAt: n.SubmittedAt}
		if n.Author != nil {
			lr.AuthorLogin, lr.AuthorType = n.Author.Login, n.Author.Typename
		}
		if n.Commit != nil {
			lr.CommitOid = n.Commit.Oid
		}
		out.LatestReviews = append(out.LatestReviews, lr)
	}
	if d.Files != nil {
		out.Files = make([]string, 0, len(d.Files.Nodes))
		for _, f := range d.Files.Nodes {
			out.Files = append(out.Files, f.Path)
			out.FilesRenamed = out.FilesRenamed || f.ChangeType == "RENAMED"
		}
		out.FilesComplete = d.Files.complete(len(d.Files.Nodes))
	}
	out.ReviewRequestEvents = d.ReviewRequested.events()
	out.CI = d.ci()
	out.ActivityAt = d.activityAt()
	out.ReviewGate = d.reviewGate()
	replies := d.Replies.window(d.Author)
	out.Remarks, out.ReviewsFrom = d.remarks(replies.Remarks), replies.From
	return out
}

// reviewWindowJSON is a pull request's last reviews as reviewWindowFields
// reads them.
type reviewWindowJSON struct {
	PageInfo struct {
		HasPreviousPage bool `json:"hasPreviousPage"`
	} `json:"pageInfo"`
	Nodes []reviewJSON `json:"nodes"`
}

// reviewJSON is one review of a reviewWindowJSON.
type reviewJSON struct {
	ID          string             `json:"id"`
	SubmittedAt time.Time          `json:"submittedAt"` // null while pending
	Author      *actorJSON         `json:"author"`      // null: a ghost
	Association string             `json:"authorAssociation"`
	Comments    reviewCommentsJSON `json:"comments"`
}

// account is a in Account form; "" for a ghost.
func (a *actorJSON) account() string {
	if a == nil {
		return ""
	}
	return Account(a.Login, a.Typename)
}

// note reports whether r is a note of the factory's, which is no
// activity: its comments are (reviewCommentsJSON.note) and it is not by
// the pull request's author, under whose account no note goes out.
func (r reviewJSON) note(prAuthor *actorJSON) bool {
	return r.Comments.note() && r.Author.account() != prAuthor.account()
}

// window is what the reviews say of a pull request by prAuthor; zero when
// GitHub returned none.
func (w *reviewWindowJSON) window(prAuthor *actorJSON) ReviewWindow {
	var out ReviewWindow
	if w == nil {
		return out
	}
	for _, n := range w.Nodes {
		if n.SubmittedAt.IsZero() {
			continue // pending
		}
		if w.PageInfo.HasPreviousPage && (out.From.IsZero() || n.SubmittedAt.Before(out.From)) {
			out.From = n.SubmittedAt
		}
		if !n.note(prAuthor) {
			out.ActivityAt = latest(out.ActivityAt, n.SubmittedAt)
		}
		if n.ID == "" {
			continue
		}
		r := Remark{Review: true, ID: n.ID, At: n.SubmittedAt, Association: n.Association}
		r.Resolve(n.Comments.answer())
		if n.Author != nil {
			r.Author, r.Bot = n.Author.account(), IsBot(n.Author.Typename, n.Author.Login)
		}
		out.Remarks = append(out.Remarks, r)
	}
	return out
}

// insertReviews adds reviews to remarks: one remarks holds already (by its
// ID) takes what the review answers, any other goes before the first remark
// submitted after it. The order of remarks stays.
func insertReviews(remarks, reviews []Remark) []Remark {
	for _, r := range reviews {
		if i := slices.IndexFunc(remarks, func(o Remark) bool { return o.Review && o.ID == r.ID }); i >= 0 {
			remarks[i].AnswersKnown, remarks[i].Answers, remarks[i].Comments = r.AnswersKnown, r.Answers, r.Comments
			continue
		}
		i := slices.IndexFunc(remarks, func(o Remark) bool { return o.At.After(r.At) })
		if i < 0 {
			i = len(remarks)
		}
		remarks = slices.Insert(remarks, i, r)
	}
	return remarks
}

// remarks is PRDetails.Remarks: the activity timeline's submitted reviews
// and issue comments, with the last reviews (reviews): what those the
// timeline lists answer, and those it does not list (a reply in a thread,
// which the timeline never lists); nil without a timeline.
func (d detailsJSON) remarks(reviews []Remark) []Remark {
	if d.Activity == nil {
		return nil
	}
	out := []Remark{}
	for _, n := range d.Activity.Nodes {
		var r Remark
		switch n.Typename {
		case "PullRequestReview":
			if n.SubmittedAt.IsZero() {
				continue // pending
			}
			r = Remark{Review: true, ID: n.ID, At: n.SubmittedAt}
		case "IssueComment":
			r = Remark{At: n.CreatedAt}
		default:
			continue
		}
		if n.Author != nil {
			r.Author, r.Bot = n.Author.account(), IsBot(n.Author.Typename, n.Author.Login)
		}
		r.Association = n.Association
		out = append(out, r)
	}
	return insertReviews(out, reviews)
}

// reviewGate is PRDetails.ReviewGate; nil when the answer has no
// latestOpinionatedReviews (reviewDecision alone cannot tell a branch that
// requires no review from an answer without the field).
func (d detailsJSON) reviewGate() *ReviewGate {
	o := d.LatestOpinionatedReviews
	if o == nil {
		return nil
	}
	g := &ReviewGate{Opinions: []LatestReview{}, Complete: o.complete(len(o.Nodes))}
	if d.ReviewDecision != nil {
		g.Decision = *d.ReviewDecision
	}
	for _, n := range o.Nodes {
		r := LatestReview{State: n.State, SubmittedAt: n.SubmittedAt}
		if n.Author != nil {
			r.AuthorLogin, r.AuthorType = n.Author.Login, n.Author.Typename
		}
		if n.Commit != nil {
			r.CommitOid = n.Commit.Oid
		}
		g.Opinions = append(g.Opinions, r)
	}
	return g
}

// activityAt is PRDetails.ActivityAt: the latest of the activity timeline's
// items, the latest reviews (the timeline may list a review where it was
// begun, so it can fall out of the last ten), the last two reviews (a reply
// in a thread, which the timeline never lists and latestReviews leaves out
// when the PR author wrote it), the description edit, the
// merge, the close, the opening and the head commit, whose committer date
// is no push time but never after one: capped at updatedAt, which every push
// moves, in case the committer's clock ran ahead. Zero when the timeline is
// missing. One of the last two reviews that is a note of the factory's
// (reviewJSON.note) is left out, in the latest reviews too, where it is its
// author's review of the same time: autofix's settle counts from the last
// activity, and a note is the loop's own word on a PR nobody else touched.
// An older note needs no telling: the two reviews after it are later. What
// two notes hide is AddReviews' to add.
func (d detailsJSON) activityAt() time.Time {
	if d.Activity == nil {
		return time.Time{}
	}
	type submitted struct {
		by string
		at time.Time
	}
	noteIDs, notes := map[string]bool{}, map[submitted]bool{}
	at := latest(d.CreatedAt, d.LastEditedAt, d.MergedAt, d.ClosedAt)
	if d.Replies != nil {
		for _, r := range d.Replies.Nodes {
			if r.note(d.Author) {
				noteIDs[r.ID], notes[submitted{r.Author.account(), r.SubmittedAt}] = r.ID != "", true
				continue
			}
			at = latest(at, r.SubmittedAt)
		}
	}
	for _, n := range d.Activity.Nodes {
		if n.ID != "" && noteIDs[n.ID] {
			continue
		}
		at = latest(at, n.CreatedAt, n.SubmittedAt)
	}
	for _, r := range d.LatestReviews.Nodes {
		if notes[submitted{r.Author.account(), r.SubmittedAt}] {
			continue
		}
		at = latest(at, r.SubmittedAt)
	}
	if nodes := d.HeadCommit.Nodes; len(nodes) > 0 {
		c := nodes[len(nodes)-1].Commit.CommittedDate
		if !d.UpdatedAt.IsZero() && c.After(d.UpdatedAt) {
			c = d.UpdatedAt
		}
		at = latest(at, c)
	}
	return at
}

// latest is the latest of ts (zero when all are zero).
func latest(ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.After(out) {
			out = t
		}
	}
	return out
}

// ci is the rollup of the head commit (the last of commits(last: 1)).
func (d detailsJSON) ci() CIRollup {
	out := CIRollup{Complete: true, Checks: []Check{}}
	nodes := d.HeadCommit.Nodes
	if len(nodes) == 0 {
		return out
	}
	c := nodes[len(nodes)-1].Commit
	out.SHA = c.Oid
	r := c.StatusCheckRollup
	if r == nil {
		return out
	}
	out.State = r.State
	out.Counts = r.Contexts.counts()
	out.Complete = r.Contexts.complete(len(r.Contexts.Nodes))
	out.Checks = r.Contexts.checks()
	out.Total = len(out.Checks) + max(0, r.Contexts.TotalCount-len(r.Contexts.Nodes))
	return out
}

// olderRun reports whether check a ran before b, two runs of the same job: a
// run not started yet (zero At) is the newest, and of two equal times the
// later listed wins.
func olderRun(a, b Check) bool {
	switch {
	case a.At.IsZero():
		return false
	case b.At.IsZero():
		return true
	}
	return a.At.Before(b.At)
}

// checkRunState normalizes a check run: not COMPLETED is pending; a
// conclusion that is neither a pass nor SKIPPED (including one GitHub adds
// later) is a failure.
func checkRunState(status, conclusion string) string {
	if status != "COMPLETED" {
		return CheckPending
	}
	switch conclusion {
	case "SUCCESS", "NEUTRAL":
		return CheckPassed
	case "SKIPPED":
		return CheckSkipped
	}
	return CheckFailed
}

// statusState normalizes a commit status (StatusContext.state).
func statusState(state string) string {
	switch state {
	case "SUCCESS":
		return CheckPassed
	case "PENDING", "EXPECTED":
		return CheckPending
	}
	return CheckFailed
}

// Details fetches the full view of the given pull requests of owner/repo,
// batched as aliases p<N> (at most 40 per query). Numbers GitHub cannot
// resolve (NOT_FOUND, including a missing repository) are returned in missing
// instead of failing the call; any other error fails it.
func (c *Client) Details(ctx context.Context, owner, repo string, numbers []int) (map[int]PRDetails, []int, error) {
	out := map[int]PRDetails{}
	missing, err := c.batch(ctx, "details", owner, repo, numbers, "PRDetails", detailsFragment, func(n int, raw json.RawMessage) error {
		var d detailsJSON
		if err := json.Unmarshal(raw, &d); err != nil {
			return err
		}
		out[n] = d.details()
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return out, missing, nil
}

// ConfirmStates reads state/merged/mergedAt/closedAt/headRefOid for pull
// requests that disappeared from the radar's OPEN list. Numbers GitHub cannot
// resolve are returned in notFound (callers treat them as UNKNOWN and never
// clean them up); any other error fails the call.
func (c *Client) ConfirmStates(ctx context.Context, owner, repo string, numbers []int) (map[int]PRState, []int, error) {
	out := map[int]PRState{}
	notFound, err := c.batch(ctx, "confirm", owner, repo, numbers, "PRState", stateFragment, func(n int, raw json.RawMessage) error {
		var s struct {
			State       string    `json:"state"`
			Merged      bool      `json:"merged"`
			MergedAt    time.Time `json:"mergedAt"`
			ClosedAt    time.Time `json:"closedAt"`
			HeadRefOid  string    `json:"headRefOid"`
			MergeCommit *struct {
				Oid string `json:"oid"`
			} `json:"mergeCommit"`
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		st := PRState{State: s.State, Merged: s.Merged, MergedAt: s.MergedAt, ClosedAt: s.ClosedAt, HeadRefOid: s.HeadRefOid}
		if s.MergeCommit != nil {
			st.MergeCommitOid = s.MergeCommit.Oid
		}
		out[n] = st
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return out, notFound, nil
}

// batch runs one aliased query per batchSize numbers and calls each for
// every resolved alias. It returns the numbers whose alias came back null.
// A query GitHub could not answer in time (it ends one at about ten seconds
// with a 502) or whose answer came back cut is asked again at half the size,
// and again down to minPage numbers, and the queries after it keep that
// size: a poll that needs many pull requests of a large repository at once
// would otherwise read none of them, again at every poll.
func (c *Client) batch(ctx context.Context, kind, owner, repo string, numbers []int, fragName, fragment string, each func(int, json.RawMessage) error) ([]int, error) {
	if err := checkRepo(owner, repo); err != nil {
		return nil, err
	}
	nums := slices.Clone(numbers)
	slices.Sort(nums)
	nums = slices.Compact(nums)
	if len(nums) > 0 && nums[0] <= 0 {
		return nil, fmt.Errorf("github %s %s/%s: invalid pull request number %d", kind, owner, repo, nums[0])
	}
	var missing []int
	for size := batchSize; len(nums) > 0; {
		chunk := nums[:min(size, len(nums))]
		var q strings.Builder
		q.WriteString("query($owner: String!, $name: String!) {\n  " + rateLimitFields + "\n  repository(owner: $owner, name: $name) {\n")
		for _, n := range chunk {
			fmt.Fprintf(&q, "    p%d: pullRequest(number: %d) { ...%s }\n", n, n, fragName)
		}
		q.WriteString("  }\n}\n" + fragment)

		var data struct {
			Repository map[string]json.RawMessage `json:"repository"`
		}
		op := fmt.Sprintf("%s %s/%s (%d)", kind, owner, repo, len(chunk))
		if _, _, err := c.graphql(ctx, op, q.String(), map[string]any{"owner": owner, "name": repo}, &data); err != nil {
			if len(chunk) > minPage && ctx.Err() == nil && (overloaded(err) || errors.Is(err, ErrAnswerTooLarge)) {
				size = max(len(chunk)/2, minPage)
				continue
			}
			return nil, err
		}
		nums = nums[len(chunk):]
		for _, n := range chunk {
			raw, ok := data.Repository[fmt.Sprintf("p%d", n)]
			if !ok || isNull(raw) {
				missing = append(missing, n)
				continue
			}
			if err := each(n, raw); err != nil {
				return nil, fmt.Errorf("github %s: decode #%d: %w", op, n, err)
			}
		}
	}
	return missing, nil
}
