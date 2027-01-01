package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/cleanup"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/inventory"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/textx"
)

// ---- GitHub ----

type prSpec struct {
	n       int
	head    string
	draft   bool
	author  string
	labels  []string
	updated time.Time
	request bool // zhuravel is a requested reviewer
	// requests are the PR's ReviewRequestedEvents (Details'
	// ReviewRequestEvents), oldest first.
	requests  []github.ReviewRequestEvent
	assignees []string
	reviews   []github.LatestReview
	// assoc is the author's authorAssociation ("" = MEMBER).
	assoc string
	// authorType is the author's GraphQL __typename ("" = User; "Bot" for
	// an App, whose GraphQL login has no "[bot]").
	authorType string
	// labelsTruncated and reviewsTruncated make Details report a cut-off
	// label or latestReviews page (LabelsComplete, LatestReviewsComplete).
	labelsTruncated, reviewsTruncated bool
	// ci is the head's check rollup ("" = no checks) CIStates and Details
	// report, checks the Details' checks, whose tally both report as the
	// rollup's counts (fakeCounts) unless counts names them (a rollup that
	// leaves a check suite out); ciUnknown makes CIStates unable to read
	// the rollup (a fork's PR).
	ci        string
	checks    []github.Check
	counts    *github.CICounts
	ciUnknown bool
	// base is the branch the PR merges into ("" = master); another
	// feature branch for a stacked PR. noBaseOid makes Details report no
	// tip of it (else fakeBaseOid). noBase makes Radar and Details name no
	// base branch at all.
	base      string
	noBaseOid bool
	noBase    bool
	// headRef is the PR's head branch ("" = feature): another PR's base
	// for a stack.
	headRef string
	// files are the paths Details lists for the head (nil = no list);
	// filesTruncated makes it report a cut-off list (FilesComplete false),
	// renamed one with a rename (FilesRenamed).
	files          []string
	filesTruncated bool
	renamed        bool
	// changedFiles is the Details' count of the PR's changed files (0 =
	// the PR's number); additions their added lines (0 = ten times it).
	changedFiles int
	additions    int
	// activity is the Details' activity time (zero = GitHub returned no
	// timeline).
	activity time.Time
	// gate is the Details' review gate (nil = GitHub returned none).
	gate *github.ReviewGate
	// remarks are the Details' reviews and issue comments (nil = GitHub
	// returned no timeline).
	remarks []github.Remark
	// fork makes the PR's head live in another repository (Radar's and
	// Details' IsCrossRepository).
	fork bool
	// merge is the Details' merge state (github.PRDetails.MergeState: "" =
	// GitHub did not say).
	merge string
}

type fakeGH struct {
	mu         sync.Mutex
	repos      map[string][]prSpec // full name -> open PRs
	private    map[string]bool     // the repositories of repos that are private
	closed     map[int]string      // number -> CLOSED|MERGED for ConfirmStates
	notFound   []int
	radarErr   error
	radarErrs  map[string]error               // org -> Radar of that org fails (radarErr wins)
	ciErr      error                          // CIStates fails
	compare    map[string]github.CompareStats // "base...head" -> stats; absent = ErrNotFound
	compareErr error
	detailsErr error                   // Details fails
	confirmErr error                   // ConfirmStates fails
	allReviews map[int][]github.Review // number -> AllReviews, oldest first (ReviewsWithMarker: the last 30, as GitHub)
	reviewsCut map[int]bool            // number -> AllReviews reports the list incomplete
	reviewsErr error                   // AllReviews fails
	dismissErr error                   // DismissReview fails
	createErr  error                   // CreateReview fails
	created    []string                // CreateReview calls: "<event>@<sha>:<body>"
	// detailsErrs fail the next Details calls, one each, before
	// detailsErr: a nil entry lets its call answer.
	detailsErrs []error
	// files answers CompareFiles by "base...head" (absent = ErrNotFound);
	// filesErr fails it (and ComparePush) instead.
	files    map[string][]github.FileDelta
	filesErr error
	// shas are the commits ComparePush lists for "base...head".
	shas map[string][]string
	// required answers RequiredChecks by full name (absent = GitHub does not
	// say); requiredErr fails it.
	required    map[string][]string
	requiredErr error
	// commitChecks answers CommitChecks by sha (absent = a commit without
	// checks); commitChecksErr fails it.
	commitChecks    map[string][]github.Check
	commitChecksErr error
	// threads answers ReviewThreads by number; contents answers FileAt by
	// "<path>@<ref>" (absent = ErrNotFound); statuses gives
	// CompareFilesStatus its status by "base...head" (absent = "ahead").
	threads  map[int][]github.Thread
	contents map[string][]byte
	statuses map[string]string
	// threadsErr fails ReviewThreads; threadsCut marks by number the lists
	// AllReviewThreads reports incomplete (more threads than GitHub lists);
	// onThreads runs during ReviewThreads (outside the lock), before it
	// answers: what the meter learns from a refused call.
	threadsErr error
	threadsCut map[int]bool
	onThreads  func()
	// prComments answers IssueComments by number (the conversation
	// comments people and bots wrote, oldest first; the comments
	// CreateIssueComment posts are not among them), read as GitHub pages
	// them: prCommentsPage at a time from the newest (0: all at once) until
	// a page holds the caller's stop, at most prCommentsPages pages (0: no
	// limit); prCommentsErr fails it.
	prComments      map[int][]github.PRComment
	prCommentsPage  int
	prCommentsPages int
	prCommentsErr   error
	// mergeCommits answers ConfirmStates' MergeCommitOid of a merged PR by
	// number.
	mergeCommits map[int]string
	// merges marks the "base...head" ranges ComparePush finds a merge
	// commit in; mergeBases names their merge_base_commit.
	merges     map[string]bool
	mergeBases map[string]string
	// postAs, when set, makes CreateReview list the posted review under
	// that login in allReviews (as GitHub would) and DismissReview mark it
	// DISMISSED there; dismissals answers ReviewDismissals by number.
	postAs     string
	dismissals map[int][]github.ReviewDismissal
	// createTakes makes a failing CreateReview still post (the answer is
	// lost), dismissTakes a failing DismissReview still dismiss (GitHub
	// refuses a dismissal of what someone dismissed meanwhile); clock
	// stamps the reviews postAs lists.
	createTakes, dismissTakes bool
	clock                     func() time.Time
	// defaultFiles is the Details' file list of a PR whose spec lists none
	// (nil: no list).
	defaultFiles []string
	// baseOid is the base of the last sync Details reports for every PR
	// (BaseRefOid; "" = fakeBaseOid). baseTip is the base branch's tip it
	// reports (BaseTipOid) when the branch moved past that ("" = the same
	// commit), and baseGone makes it report none (the branch is deleted).
	baseOid  string
	baseTip  string
	baseGone bool
	calls    []string
	// onRadar and onCIStates run during those calls (outside the lock):
	// what a person does while the daemon waits for GitHub.
	onRadar, onCIStates func()
	// comments are the issue comments CreateIssueComment posted, by id
	// (EditIssueComment edits them; one deleteComment removed answers 404);
	// commentErr fails both calls.
	comments   map[int64]*fakeComment
	commentSeq int64
	commentErr error
	// answers answers ReviewAnswers by review node id (absent: a review
	// GitHub does not know); answersErr fails it.
	answers    map[string]github.ReviewAnswer
	answersErr error
	// rate is the rate limit Radar answers when set (zero: 4900 of 5000
	// points with no reset time, which the meter ignores).
	rate github.RateLimit
	// dispatchErr fails DispatchWorkflow, whose calls record
	// "dispatch:<owner>/<repo>:<workflow>@<ref>".
	dispatchErr error
	// runs answers DispatchedRuns by sha (newest first; absent: none);
	// runsErr fails it. Its calls record "runs:<owner>/<repo>:<workflow>@<sha>".
	runs    map[string][]github.WorkflowRun
	runsErr error
	// recent answers RecentRuns (newest first); recentErr fails it. Its
	// calls record "recent_runs:<owner>/<repo>:<workflow>".
	recent    []github.WorkflowRun
	recentErr error
	// replyErr fails ReplyToReviewComment; onReply runs as each of its
	// calls returns (outside the lock): what the daemon meets right after
	// a reply went out.
	replyErr error
	onReply  func()
	// headRuns answers HeadRuns by sha (newest first; absent: none);
	// headRunsErr fails it. Its calls record "head_runs:<owner>/<repo>@<sha>".
	// jobs answers RunJobs by run id (absent: no job), and jobsErr fails
	// it ("run_jobs:<owner>/<repo>#<id>"). RerunRun records
	// "rerun:<owner>/<repo>#<id>", fails with rerunErr, and else makes the
	// run's next attempt queued in headRuns with no job, as GitHub does.
	headRuns    map[string][]github.WorkflowRun
	headRunsErr error
	jobs        map[int64][]github.WorkflowJob
	jobsErr     error
	rerunErr    error
	// logs answers JobLogTail by job id (absent: HTTP 404, a log GitHub no
	// longer keeps), its tail of keep bytes; logsErr fails it
	// ("job_log:<owner>/<repo>#<id>"). firstParents answers
	// FirstParentChecks by sha (absent: the commit alone, without checks),
	// firstParentsErr fails it ("first_parents:<owner>/<repo>@<sha>").
	logs            map[int64]string
	logsErr         error
	firstParents    map[string][]github.CommitWithChecks
	firstParentsErr error
	// firstParentsAll answers FirstParentChecks of a sha firstParents does
	// not name, the first commit's SHA the one asked for.
	firstParentsAll []github.CommitWithChecks
	// headChecks answers HeadCheckRuns by sha (absent: no runs, no check
	// runs), its Checks of the names asked for alone; headChecksErr fails
	// it. A call records "head_check_runs:<owner>/<repo>@<sha>" (the runs'
	// read) and "check_runs:<owner>/<repo>@<sha>:<name>" for each name, as
	// the client's REST calls. requiredApps answers RequiredChecksOf's apps
	// by full name and context (absent: any app).
	headChecks    map[string]github.HeadCheckRuns
	headChecksErr error
	requiredApps  map[string]map[string]int64
}

func (g *fakeGH) HeadCheckRuns(ctx context.Context, owner, repo, sha string, names []string) (github.HeadCheckRuns, error) {
	github.BetweenCalls(ctx)
	g.record(fmt.Sprintf("head_check_runs:%s/%s@%s", owner, repo, sha))
	for _, n := range names {
		g.record(fmt.Sprintf("check_runs:%s/%s@%s:%s", owner, repo, sha, n))
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.headChecksErr != nil {
		return github.HeadCheckRuns{}, g.headChecksErr
	}
	hc := g.headChecks[sha]
	out := github.HeadCheckRuns{Runs: slices.Clone(hc.Runs), Checks: map[string][]github.CheckRun{}}
	for _, n := range names {
		out.Checks[n] = slices.Clone(hc.Checks[n])
	}
	return out, nil
}

func (g *fakeGH) RequiredChecksOf(ctx context.Context, owner, repo, branch string) ([]github.RequiredCheck, bool, error) {
	checks, known, err := g.RequiredChecks(ctx, owner, repo, branch)
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []github.RequiredCheck
	if checks != nil {
		out = []github.RequiredCheck{}
	}
	for _, c := range checks {
		out = append(out, github.RequiredCheck{Context: c, AppID: g.requiredApps[owner+"/"+repo][c]})
	}
	return out, known, err
}

func (g *fakeGH) JobLogTail(ctx context.Context, owner, repo string, jobID int64, keep int) (string, bool, error) {
	github.BetweenCalls(ctx)
	g.record(fmt.Sprintf("job_log:%s/%s#%d", owner, repo, jobID))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.logsErr != nil {
		return "", false, g.logsErr
	}
	log, ok := g.logs[jobID]
	if !ok {
		return "", false, &github.APIError{Op: "job log", Status: 404, Message: "Not Found"}
	}
	if len(log) > keep {
		return log[len(log)-keep:], true, nil
	}
	return log, false, nil
}

func (g *fakeGH) FirstParentChecks(ctx context.Context, owner, repo, sha string) ([]github.CommitWithChecks, error) {
	github.BetweenCalls(ctx)
	g.record(fmt.Sprintf("first_parents:%s/%s@%s", owner, repo, sha))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.firstParentsErr != nil {
		return nil, g.firstParentsErr
	}
	if cs, ok := g.firstParents[sha]; ok {
		return slices.Clone(cs), nil
	}
	if g.firstParentsAll != nil { // whatever tip the look asks for
		cs := slices.Clone(g.firstParentsAll)
		cs[0].SHA = sha
		return cs, nil
	}
	return []github.CommitWithChecks{{SHA: sha, Checks: []github.Check{}}}, nil
}

func (g *fakeGH) HeadRuns(ctx context.Context, owner, repo, sha string) ([]github.WorkflowRun, error) {
	github.BetweenCalls(ctx)
	g.record(fmt.Sprintf("head_runs:%s/%s@%s", owner, repo, sha))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.headRunsErr != nil {
		return nil, g.headRunsErr
	}
	return slices.Clone(g.headRuns[sha]), nil
}

func (g *fakeGH) RunJobs(ctx context.Context, owner, repo string, runID int64) ([]github.WorkflowJob, error) {
	github.BetweenCalls(ctx)
	g.record(fmt.Sprintf("run_jobs:%s/%s#%d", owner, repo, runID))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.jobsErr != nil {
		return nil, g.jobsErr
	}
	return slices.Clone(g.jobs[runID]), nil
}

func (g *fakeGH) RerunRun(_ context.Context, owner, repo string, runID int64) error {
	g.record(fmt.Sprintf("rerun:%s/%s#%d", owner, repo, runID))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.rerunErr != nil {
		return g.rerunErr
	}
	for _, runs := range g.headRuns {
		for i, r := range runs {
			if r.ID == runID {
				runs[i].Attempt, runs[i].Status, runs[i].Conclusion = r.Attempt+1, "queued", ""
			}
		}
	}
	delete(g.jobs, runID)
	return nil
}

func (g *fakeGH) DispatchWorkflow(_ context.Context, owner, repo, workflow, ref string) error {
	g.record(fmt.Sprintf("dispatch:%s/%s:%s@%s", owner, repo, workflow, ref))
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.dispatchErr
}

func (g *fakeGH) DispatchedRuns(ctx context.Context, owner, repo, workflow, sha string) ([]github.WorkflowRun, error) {
	github.BetweenCalls(ctx)
	g.record(fmt.Sprintf("runs:%s/%s:%s@%s", owner, repo, workflow, sha))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.runsErr != nil {
		return nil, g.runsErr
	}
	return slices.Clone(g.runs[sha]), nil
}

func (g *fakeGH) RecentRuns(ctx context.Context, owner, repo, workflow string) ([]github.WorkflowRun, error) {
	github.BetweenCalls(ctx)
	g.record(fmt.Sprintf("recent_runs:%s/%s:%s", owner, repo, workflow))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.recentErr != nil {
		return nil, g.recentErr
	}
	return slices.Clone(g.recent), nil
}

func (g *fakeGH) ReviewAnswers(ctx context.Context, ids []string) (map[string]github.ReviewAnswer, error) {
	github.BetweenCalls(ctx)
	g.record(fmt.Sprintf("answers:%v", ids))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.answersErr != nil {
		return nil, g.answersErr
	}
	out := map[string]github.ReviewAnswer{}
	for _, id := range ids {
		if a, ok := g.answers[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

// fakeComment is an issue comment on PR number of repo.
type fakeComment struct {
	id     int64
	repo   string
	number int
	body   string
	edits  int
}

func (g *fakeGH) CreateIssueComment(_ context.Context, owner, repo string, number int, body string) (github.IssueComment, error) {
	g.record(fmt.Sprintf("issue_comment:%s/%s#%d", owner, repo, number))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.commentErr != nil {
		return github.IssueComment{}, g.commentErr
	}
	if g.comments == nil {
		g.comments = map[int64]*fakeComment{}
	}
	g.commentSeq++
	id := 5000 + g.commentSeq
	g.comments[id] = &fakeComment{id: id, repo: owner + "/" + repo, number: number, body: body}
	return github.IssueComment{ID: id, URL: fmt.Sprintf("https://github.com/%s/%s/pull/%d#issuecomment-%d", owner, repo, number, id)}, nil
}

// ReplyToReviewComment records "reply:<owner>/<repo>#<n>/<comment id>:<body>"
// and, as GitHub would, adds the reply to the thread whose first comment is
// commentID, as the operator's login (the only identity whose client the
// fake serves), at the fake's clock; replyErr fails it.
func (g *fakeGH) ReplyToReviewComment(_ context.Context, owner, repo string, number int, commentID int64, body string) (github.ReviewCommentReply, error) {
	g.record(fmt.Sprintf("reply:%s/%s#%d/%d:%s", owner, repo, number, commentID, body))
	if fn := g.hook(&g.onReply); fn != nil {
		defer fn()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.replyErr != nil {
		return github.ReviewCommentReply{}, g.replyErr
	}
	g.commentSeq++
	id := 7000 + g.commentSeq
	url := fmt.Sprintf("https://github.com/%s/%s/pull/%d#discussion_r%d", owner, repo, number, id)
	for i, t := range g.threads[number] {
		if len(t.Comments) > 0 && t.Comments[0].ID == commentID {
			t.Comments = append(slices.Clone(t.Comments), github.ThreadComment{ID: id, AuthorLogin: "zhuravel", AuthorType: "User",
				AuthorAssociation: "OWNER", Body: body, URL: url, CreatedAt: g.now()})
			g.threads[number] = slices.Clone(g.threads[number])
			g.threads[number][i] = t
		}
	}
	return github.ReviewCommentReply{ID: id, URL: url, CreatedAt: g.now()}, nil
}

func (g *fakeGH) EditIssueComment(_ context.Context, owner, repo string, commentID int64, body string) (github.IssueComment, error) {
	g.record(fmt.Sprintf("edit_issue_comment:%s/%s:%d", owner, repo, commentID))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.commentErr != nil {
		return github.IssueComment{}, g.commentErr
	}
	c, ok := g.comments[commentID]
	if !ok || c.repo != owner+"/"+repo {
		return github.IssueComment{}, &github.APIError{Op: "edit issue comment", Status: 404, Message: "Not Found"}
	}
	c.body = body
	c.edits++
	return github.IssueComment{ID: c.id, URL: fmt.Sprintf("https://github.com/%s/%s/pull/%d#issuecomment-%d", owner, repo, c.number, c.id)}, nil
}

// commentsOn lists the issue comments standing on PR #number, oldest first.
func (g *fakeGH) commentsOn(number int) []fakeComment {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []fakeComment
	for _, c := range g.comments {
		if c.number == number {
			out = append(out, *c)
		}
	}
	slices.SortFunc(out, func(a, b fakeComment) int { return cmp.Compare(a.id, b.id) })
	return out
}

// deleteComment is a person deleting comment id on GitHub.
func (g *fakeGH) deleteComment(id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.comments, id)
}

// ComparePush answers like CompareFilesStatus (one "compare_files:" call),
// with the commit count and the stats (what Compare reads) of compare and
// the merge flag of merges.
func (g *fakeGH) ComparePush(ctx context.Context, owner, repo, base, head string) (github.PushComparison, error) {
	status, fs, err := g.CompareFilesStatus(ctx, owner, repo, base, head)
	if err != nil {
		return github.PushComparison{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	key := base + "..." + head
	return github.PushComparison{Status: status, Commits: g.compare[key].Commits, Merge: g.merges[key], MergeBase: g.mergeBases[key],
		SHAs: slices.Clone(g.shas[key]), Files: fs, Stats: g.compare[key]}, nil
}

func (g *fakeGH) CompareFilesStatus(ctx context.Context, owner, repo, base, head string) (string, []github.FileDelta, error) {
	fs, err := g.CompareFiles(ctx, owner, repo, base, head)
	if err != nil {
		return "", nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return cmp.Or(g.statuses[base+"..."+head], "ahead"), fs, nil
}

func (g *fakeGH) ReviewThreads(_ context.Context, owner, repo string, number int) ([]github.Thread, error) {
	g.record(fmt.Sprintf("threads:%s/%s#%d", owner, repo, number))
	if fn := g.hook(&g.onThreads); fn != nil {
		fn()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.threadsErr != nil {
		return nil, g.threadsErr
	}
	return slices.Clone(g.threads[number]), nil
}

func (g *fakeGH) AllReviewThreads(ctx context.Context, owner, repo string, number int) ([]github.Thread, bool, error) {
	ts, err := g.ReviewThreads(ctx, owner, repo, number)
	g.mu.Lock()
	defer g.mu.Unlock()
	return ts, !g.threadsCut[number], err
}

func (g *fakeGH) IssueComments(_ context.Context, owner, repo string, number int, stop func(github.PRComment) bool) ([]github.PRComment, bool, error) {
	g.record(fmt.Sprintf("issue_comments:%s/%s#%d", owner, repo, number))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.prCommentsErr != nil {
		return nil, false, g.prCommentsErr
	}
	all := g.prComments[number]
	size := cmp.Or(g.prCommentsPage, max(len(all), 1))
	from := len(all)
	for pages := 0; from > 0; pages++ {
		if g.prCommentsPages > 0 && pages == g.prCommentsPages {
			return slices.Clone(all[from:]), false, nil
		}
		page := all[max(from-size, 0):from]
		from -= len(page)
		if stop != nil && slices.ContainsFunc(page, stop) {
			break
		}
	}
	return slices.Clone(all[from:]), true, nil
}

func (g *fakeGH) Reviews(_ context.Context, owner, repo string, number int) ([]github.Review, error) {
	g.record(fmt.Sprintf("all_reviews:%s/%s#%d", owner, repo, number))
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.allReviews[number]), nil
}

func (g *fakeGH) FileAt(_ context.Context, owner, repo, path, ref string) ([]byte, error) {
	g.record(fmt.Sprintf("file:%s/%s:%s@%s", owner, repo, path, ref))
	g.mu.Lock()
	defer g.mu.Unlock()
	b, ok := g.contents[path+"@"+ref]
	switch {
	case slices.Contains(strings.Split(path, "/"), ".."): // as the real client refuses it
		return nil, fmt.Errorf("github: invalid file path %q", path)
	case !ok:
		return nil, &github.APIError{Op: "file", Status: 404, Message: "Not Found"}
	case len(b) > github.FileAtLimit:
		return nil, fmt.Errorf("file %s: %w", path, github.ErrFileTooLarge)
	}
	return b, nil
}

func (g *fakeGH) RequiredChecks(_ context.Context, owner, repo, branch string) ([]string, bool, error) {
	g.record(fmt.Sprintf("required:%s/%s@%s", owner, repo, branch))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.requiredErr != nil {
		return nil, false, g.requiredErr
	}
	checks, ok := g.required[owner+"/"+repo]
	return slices.Clone(checks), ok, nil
}

func (g *fakeGH) CommitChecks(_ context.Context, owner, repo, sha string) ([]github.Check, error) {
	g.record(fmt.Sprintf("commit_checks:%s/%s@%s", owner, repo, sha))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.commitChecksErr != nil {
		return nil, g.commitChecksErr
	}
	return append([]github.Check{}, g.commitChecks[sha]...), nil
}

func (g *fakeGH) CompareFiles(_ context.Context, owner, repo, base, head string) ([]github.FileDelta, error) {
	g.record(fmt.Sprintf("compare_files:%s/%s:%s...%s", owner, repo, base, head))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.filesErr != nil {
		return nil, g.filesErr
	}
	fs, ok := g.files[base+"..."+head]
	if !ok {
		return nil, &github.APIError{Op: "compare files", Status: 404, Message: "Not Found"}
	}
	return fs, nil
}

func (g *fakeGH) DismissReview(_ context.Context, owner, repo string, number int, reviewID int64, message string) error {
	g.record(fmt.Sprintf("dismiss:%s/%s#%d:%d:%s", owner, repo, number, reviewID, message))
	g.mu.Lock()
	defer g.mu.Unlock()
	if (g.dismissErr == nil || g.dismissTakes) && g.postAs != "" {
		for i, r := range g.allReviews[number] {
			if r.DatabaseID == reviewID {
				g.allReviews[number][i].State = "DISMISSED"
			}
		}
	}
	return g.dismissErr
}

func (g *fakeGH) CreateReview(_ context.Context, owner, repo string, number int, commitID, event, body string) (github.RESTReview, error) {
	g.record(fmt.Sprintf("review:%s/%s#%d:%s", owner, repo, number, event))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.createErr != nil && !g.createTakes {
		return github.RESTReview{}, g.createErr
	}
	g.created = append(g.created, event+"@"+commitID+":"+body)
	id := int64(9000 + len(g.created))
	url := fmt.Sprintf("https://github.com/%s/%s/pull/%d#pullrequestreview-%d", owner, repo, number, id)
	if g.postAs == "" {
		return github.RESTReview{ID: id, UserLogin: "talkable[bot]", State: event, CommitID: commitID, HTMLURL: url}, nil
	}
	if g.allReviews == nil {
		g.allReviews = map[int][]github.Review{}
	}
	state := map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}[event]
	g.allReviews[number] = append(g.allReviews[number], github.Review{DatabaseID: id, State: state, Body: body, URL: url,
		CommitOid: commitID, AuthorLogin: g.postAs, AuthorType: "User", SubmittedAt: g.now()})
	if g.createErr != nil { // GitHub took it, the answer was lost
		return github.RESTReview{}, g.createErr
	}
	return github.RESTReview{ID: id, UserLogin: g.postAs, UserType: "User", State: state, CommitID: commitID, Body: body, HTMLURL: url}, nil
}

// addReview lists r among PR number's reviews (Reviews, ReviewsWithMarker).
func (g *fakeGH) addReview(number int, r github.Review) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.allReviews == nil {
		g.allReviews = map[int][]github.Review{}
	}
	g.allReviews[number] = append(g.allReviews[number], r)
}

// setReviewState sets the state of review id of PR number.
func (g *fakeGH) setReviewState(number int, id int64, state string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, r := range g.allReviews[number] {
		if r.DatabaseID == id {
			g.allReviews[number][i].State = state
		}
	}
}

// now is the clock reviews are submitted at (zero without one).
func (g *fakeGH) now() time.Time {
	if g.clock == nil {
		return time.Time{}
	}
	return g.clock()
}

func (g *fakeGH) ReviewDismissals(_ context.Context, owner, repo string, number int) ([]github.ReviewDismissal, error) {
	g.record(fmt.Sprintf("dismissals:%s/%s#%d", owner, repo, number))
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.dismissals[number]), nil
}

// fail sets the Details and ConfirmStates errors (nil clears them).
func (g *fakeGH) fail(details, confirm error) {
	g.mu.Lock()
	g.detailsErr, g.confirmErr = details, confirm
	g.mu.Unlock()
}

func newFakeGH() *fakeGH {
	return &fakeGH{repos: map[string][]prSpec{}, closed: map[int]string{}, compare: map[string]github.CompareStats{}}
}

// fakeBaseOid is the base branch tip every fake PR reports.
const fakeBaseOid = "base-tip"

func (g *fakeGH) set(full string, prs ...prSpec) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repos[full] = prs
}

// setHead moves PR #n of full to head on GitHub, keeping the rest of its
// spec, as a push does.
func (g *fakeGH) setHead(full string, n int, head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	prs := slices.Clone(g.repos[full])
	for i := range prs {
		if prs[i].n == n {
			prs[i].head = head
		}
	}
	g.repos[full] = prs
}

// headOf is the head of talkable/talkable's PR #n on the fake GitHub (ok
// false: no such open PR).
func (g *fakeGH) headOf(n int) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.repos["talkable/talkable"] {
		if p.n == n {
			return p.head, true
		}
	}
	return "", false
}

// specBase is the base branch GitHub names for p: its base, master for
// none, nothing for noBase.
func specBase(p prSpec) string {
	if p.noBase {
		return ""
	}
	return cmp.Or(p.base, "master")
}

func (g *fakeGH) record(s string) {
	g.mu.Lock()
	g.calls = append(g.calls, s)
	g.mu.Unlock()
}

func (g *fakeGH) count(prefix string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// Radar, CIStates and Details run github.BetweenCalls first, as the client
// does before each gh command.
func (g *fakeGH) Radar(ctx context.Context, org string) ([]github.RepoRadar, github.RateLimit, error) {
	github.BetweenCalls(ctx)
	g.record("radar:" + org)
	if fn := g.hook(&g.onRadar); fn != nil {
		fn()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.radarErr != nil {
		return nil, github.RateLimit{}, g.radarErr
	}
	if err := g.radarErrs[org]; err != nil {
		return nil, github.RateLimit{}, err
	}
	rate := g.rate
	var out []github.RepoRadar
	names := make([]string, 0, len(g.repos))
	for full := range g.repos {
		names = append(names, full)
	}
	slices.Sort(names)
	for _, full := range names {
		if !strings.HasPrefix(full, org+"/") {
			continue
		}
		rr := github.RepoRadar{NodeID: "R_" + full, NameWithOwner: full, DefaultBranch: "main", Private: g.private[full]}
		for _, p := range g.repos[full] {
			rr.PRs = append(rr.PRs, github.PRRadar{NodeID: fmt.Sprintf("PR_%s_%d", full, p.n), Number: p.n,
				IsDraft: p.draft, UpdatedAt: p.updated, HeadRefOid: p.head, BaseRefName: specBase(p), IsCrossRepository: p.fork})
		}
		out = append(out, rr)
	}
	if rate != (github.RateLimit{}) {
		return out, rate, nil
	}
	return out, github.RateLimit{Limit: 5000, Remaining: 4900, Cost: 1}, nil
}

// CIStates answers the rollup of each asked PR whose head is still the
// one asked about, from its spec (none for ciUnknown).
// hook reads one of the on* hooks under the lock.
func (g *fakeGH) hook(fn *func()) func() {
	g.mu.Lock()
	defer g.mu.Unlock()
	return *fn
}

// fakeCounts is the rollup's counts by state of checks: their tally (a
// zero Total for none, as GitHub gives for a head without checks).
func fakeCounts(checks []github.Check) github.CICounts {
	var c github.CICounts
	for _, ch := range checks {
		switch ch.State {
		case github.CheckFailed:
			c.Failed++
		case github.CheckPending:
			c.Pending++
		case github.CheckPassed:
			c.Passed++
		case github.CheckSkipped:
			c.Skipped++
		}
		c.Total++
	}
	return c
}

// specCounts are the rollup's counts by state GitHub reports for s's
// head: s.counts, else the tally of its checks (fakeCounts).
func specCounts(s prSpec) github.CICounts {
	if s.counts != nil {
		return *s.counts
	}
	return fakeCounts(s.checks)
}

func (g *fakeGH) CIStates(ctx context.Context, prs []github.PRRadar) (map[string]github.CIState, github.RateLimit, error) {
	github.BetweenCalls(ctx)
	if fn := g.hook(&g.onCIStates); fn != nil {
		fn()
	}
	ids := make([]string, len(prs))
	for i, p := range prs {
		ids[i] = p.NodeID
	}
	g.record("ci:" + strings.Join(ids, ","))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ciErr != nil {
		return nil, github.RateLimit{}, g.ciErr
	}
	out := map[string]github.CIState{}
	for full, specs := range g.repos {
		for _, s := range specs {
			id := fmt.Sprintf("PR_%s_%d", full, s.n)
			if !s.ciUnknown && slices.ContainsFunc(prs, func(p github.PRRadar) bool { return p.NodeID == id && p.HeadRefOid == s.head }) {
				out[id] = github.CIState{State: s.ci, Counts: specCounts(s)}
			}
		}
	}
	return out, github.RateLimit{Limit: 5000, Remaining: 4899, Cost: 1}, nil
}

func (g *fakeGH) Details(ctx context.Context, owner, repo string, numbers []int) (map[int]github.PRDetails, []int, error) {
	github.BetweenCalls(ctx)
	g.record(fmt.Sprintf("details:%s/%s:%v", owner, repo, numbers))
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.detailsErrs) > 0 {
		err := g.detailsErrs[0]
		g.detailsErrs = g.detailsErrs[1:]
		if err != nil {
			return nil, nil, err
		}
	} else if g.detailsErr != nil {
		return nil, nil, g.detailsErr
	}
	full := owner + "/" + repo
	out := map[int]github.PRDetails{}
	var missing []int
	for _, n := range numbers {
		found := false
		for _, p := range g.repos[full] {
			if p.n != n {
				continue
			}
			found = true
			author := p.author
			if author == "" {
				author = "alice"
			}
			assoc := p.assoc
			if assoc == "" {
				assoc = "MEMBER"
			}
			d := github.PRDetails{NodeID: fmt.Sprintf("PR_%s_%d", full, n), Number: n, Title: fmt.Sprintf("PR %d", n), AuthorAssociation: assoc,
				URL: fmt.Sprintf("https://github.com/%s/pull/%d", full, n), AuthorLogin: author, AuthorType: cmp.Or(p.authorType, "User"),
				Labels: p.labels, LabelsComplete: !p.labelsTruncated, LatestReviewsComplete: !p.reviewsTruncated,
				HeadRefName: cmp.Or(p.headRef, "feature"), BaseRefName: specBase(p), State: "OPEN", IsDraft: p.draft, IsCrossRepository: p.fork,
				HeadRefOid: p.head, BaseRefOid: cmp.Or(g.baseOid, fakeBaseOid), Assignees: append([]string{}, p.assignees...),
				ReviewRequests: []github.Reviewer{}, LatestReviews: append([]github.LatestReview{}, p.reviews...),
				Additions: cmp.Or(p.additions, 10*n), Deletions: n, ChangedFiles: cmp.Or(p.changedFiles, n), Commits: 1,
				CI: github.CIRollup{SHA: p.head, State: p.ci, Total: len(p.checks), Complete: true, Checks: append([]github.Check{}, p.checks...),
					Counts: specCounts(p)}}
			if p.noBaseOid {
				d.BaseRefOid = ""
			}
			if d.BaseTipOid = cmp.Or(g.baseTip, d.BaseRefOid); g.baseGone {
				d.BaseTipOid = ""
			}
			if p.request {
				d.ReviewRequests = []github.Reviewer{{Type: "User", Login: "zhuravel"}, {Type: "Team", Login: "engineers"}}
			}
			d.ReviewRequestEvents = append([]github.ReviewRequestEvent{}, p.requests...)
			files := p.files
			if files == nil {
				files = g.defaultFiles
			}
			if files != nil {
				d.Files, d.FilesComplete, d.FilesRenamed = slices.Clone(files), !p.filesTruncated, p.renamed
			}
			d.ActivityAt = p.activity
			d.ReviewGate, d.MergeState = p.gate, p.merge
			d.Remarks = slices.Clone(p.remarks)
			out[n] = d
		}
		if !found {
			missing = append(missing, n)
		}
	}
	return out, missing, nil
}

func (g *fakeGH) Compare(_ context.Context, owner, repo, base, head string) (github.CompareStats, error) {
	g.record(fmt.Sprintf("compare:%s/%s:%s...%s", owner, repo, base, head))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.compareErr != nil {
		return github.CompareStats{}, g.compareErr
	}
	cs, ok := g.compare[base+"..."+head]
	if !ok {
		return github.CompareStats{}, &github.APIError{Op: "compare", Status: 404, Message: "Not Found"}
	}
	return cs, nil
}

func (g *fakeGH) AllReviews(_ context.Context, owner, repo string, number int) ([]github.Review, bool, error) {
	g.record(fmt.Sprintf("all_reviews:%s/%s#%d", owner, repo, number))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reviewsErr != nil {
		return nil, false, g.reviewsErr
	}
	return slices.Clone(g.allReviews[number]), !g.reviewsCut[number], nil
}

// ReviewsWithMarker reads the last 30 reviews, as github.Client's does.
func (g *fakeGH) ReviewsWithMarker(_ context.Context, owner, repo string, number int, marker string) ([]github.Review, error) {
	g.record(fmt.Sprintf("reviews:%s/%s#%d", owner, repo, number))
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []github.Review
	all := g.allReviews[number]
	for _, r := range all[max(len(all)-30, 0):] {
		if strings.Contains(r.Body, marker) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (g *fakeGH) ConfirmStates(_ context.Context, owner, repo string, numbers []int) (map[int]github.PRState, []int, error) {
	g.record(fmt.Sprintf("confirm:%s/%s:%v", owner, repo, numbers))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.confirmErr != nil {
		return nil, nil, g.confirmErr
	}
	out := map[int]github.PRState{}
	var nf []int
	for _, n := range numbers {
		if slices.Contains(g.notFound, n) {
			nf = append(nf, n)
			continue
		}
		st := g.closed[n]
		if st == "" {
			st = "OPEN"
		}
		ps := github.PRState{State: st, Merged: st == "MERGED", MergeCommitOid: g.mergeCommits[n]}
		if st == "MERGED" {
			ps.MergedAt = time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
		}
		out[n] = ps
	}
	return out, nf, nil
}

// ---- herdr ----

type fakeHerdr struct {
	mu         sync.Mutex
	err        error
	agents     []herdr.AgentInfo
	workspaces []herdr.Workspace
	panes      []herdr.Pane
	closed     []string // WorkspaceClose calls
	paneClosed []string // PaneClose calls
	calls      int
	// lingering lists agents for that many more snapshots (-1: always),
	// as herdr still lists an agent a moment after it quit.
	lingering map[string]int
	// unlisted is the snapshots' Unlisted: a router's destinations that
	// did not answer.
	unlisted []string
	// onSnapshot, when set, runs after each snapshot is taken, the fake
	// unlocked: what happens while its taker goes on.
	onSnapshot func()
}

// linger lists an agent named name in the next n snapshots (-1: in every
// one).
func (h *fakeHerdr) linger(name string, n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lingering == nil {
		h.lingering = map[string]int{}
	}
	h.lingering[name] = n
}

func (h *fakeHerdr) Snapshot(context.Context) (herdr.Snapshot, error) {
	snap, err := h.snapshot()
	h.mu.Lock()
	hook := h.onSnapshot
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return snap, err
}

func (h *fakeHerdr) snapshot() (herdr.Snapshot, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	if h.err != nil {
		return herdr.Snapshot{}, h.err
	}
	snap := herdr.Snapshot{Agents: slices.Clone(h.agents), Workspaces: slices.Clone(h.workspaces), Panes: slices.Clone(h.panes),
		Unlisted: slices.Clone(h.unlisted)}
	for _, name := range slices.Sorted(maps.Keys(h.lingering)) {
		switch n := h.lingering[name]; {
		case n == 0:
			delete(h.lingering, name)
			continue
		case n > 0:
			h.lingering[name] = n - 1
		}
		snap.Agents = append(snap.Agents, herdr.AgentInfo{Name: name, Agent: "codex", AgentStatus: herdr.StatusIdle})
	}
	return snap, nil
}

// WorkspaceClose closes a workspace with its panes and agents.
func (h *fakeHerdr) WorkspaceClose(_ context.Context, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = append(h.closed, id)
	h.agents = slices.DeleteFunc(h.agents, func(a herdr.AgentInfo) bool { return a.WorkspaceID == id })
	h.panes = slices.DeleteFunc(h.panes, func(p herdr.Pane) bool { return p.WorkspaceID == id })
	h.workspaces = slices.DeleteFunc(h.workspaces, func(w herdr.Workspace) bool { return w.ID == id })
	return nil
}

// PaneClose closes one pane with its agent; its workspace and the other
// panes stay.
func (h *fakeHerdr) PaneClose(_ context.Context, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.paneClosed = append(h.paneClosed, id)
	h.agents = slices.DeleteFunc(h.agents, func(a herdr.AgentInfo) bool { return a.PaneID == id })
	h.panes = slices.DeleteFunc(h.panes, func(p herdr.Pane) bool { return p.ID == id })
	return nil
}

type fakeNotifyHerdr struct {
	mu     sync.Mutex
	toasts []string
	meta   []string
	// decline, when set, is herdr's reason for not showing a toast
	// (rate_limited, busy, ...); nothing is recorded then.
	decline string
}

func (f *fakeNotifyHerdr) NotificationShow(_ context.Context, title, body string) (herdr.NotificationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.decline != "" {
		return herdr.NotificationResult{Reason: f.decline}, nil
	}
	f.toasts = append(f.toasts, title+" | "+body)
	return herdr.NotificationResult{Shown: true}, nil
}

// titles lists the toasts shown so far whose title contains sub.
func (f *fakeNotifyHerdr) titles(sub string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, t := range f.toasts {
		title, _, _ := strings.Cut(t, " | ")
		if strings.Contains(title, sub) {
			out = append(out, title)
		}
	}
	return out
}

func (f *fakeNotifyHerdr) WorkspaceReportMetadata(_ context.Context, ws, _ string, tokens map[string]string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.meta = append(f.meta, fmt.Sprintf("%s:%v", ws, tokens))
	return nil
}

// tokens lists the sidebar tokens reported so far, "<workspace>:<tokens>".
func (f *fakeNotifyHerdr) tokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.meta)
}

func (f *fakeNotifyHerdr) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append(append([]string(nil), f.toasts...), f.meta...)
}

// ---- agents ----

type fakeAgents struct {
	st *store.Store

	mu        sync.Mutex
	calls     []string
	obs       []agents.Observation
	loggedOut map[string]bool
	// onLogin names the roles whose live sessions LoggedOut reports on
	// their login error.
	onLogin map[string]bool
	// loginEnds are what LoginStuck proves, by role (a role left out:
	// loginHolds, else no_proof); replaceErr is ReplaceLoggedOut's error,
	// replaceHook runs before it.
	loginEnds   map[string]time.Time
	loginHolds  map[string]agents.LoginHold
	loginErr    error // LoginStuck's
	replaceErr  error
	replaceHook func()
	loginStamp  map[string]string // LoginStamp per kind ("" = no login file)
	resumeIDs   map[agents.Role]string
	// resumeParked: ResumeID answers, for a role resumeIDs leaves out, the
	// session id of the role's newest parked or lost session, as
	// agents.Manager.ResumeID does.
	resumeParked bool
	resumeIDErr  error // ResumeID's error when set
	failResume   bool
	parkErr      error
	parkGate     chan struct{} // when set, Park signals parkStarted and waits for a value (or ctx)
	parkStarted  chan struct{}
	ensureErr    error
	// ensureGate, when set, holds EnsureWorkspace until it is closed (or ctx
	// ends): a round's setup stays in flight, its PR claiming, for as long
	// as a test keeps it.
	ensureGate   chan struct{}
	paneErr      error // EnsurePane's error when set
	wsMovedFrom  string
	startedRoles []agents.Role
	efforts      []string // StartAgent calls as "<role>:<effort>:<resume>"
	// reloads names the roles whose sessions ReloadsProject reports (an
	// agent that reloads the checkout's project config it loaded).
	reloads map[string]bool
	// noPrompt names the roles whose live sessions with no id and a prompt
	// sent TookNoPrompt reports (a Codex session that never took one).
	noPrompt map[string]bool
	// refusals is what SessionRefusal reads in a Codex session, by its row
	// id (absent: none), as agents.Manager.SessionRefusal reads a refusal
	// in the session's rollouts or a helper's; refusalReads counts its
	// reads of Codex sessions.
	refusals     map[int64]agents.TurnError
	refusalReads int
	// unread is the error SessionRefusal answers for a Codex session whose
	// refusals cannot be read, by its row id (absent: read).
	unread map[int64]error
	// parkHardErr, when set, is what ParkHard returns (else it parks as
	// Park does without an error).
	parkHardErr error
	// parkSessionsErr, when set, is what ParkSessions returns (the
	// sessions stay live, but for the roles parkSessionsOK names, which
	// park beside the failure).
	parkSessionsErr error
	parkSessionsOK  []string
	// onQuit, when set, runs as Quit starts, with the session it quits.
	onQuit func(store.Session)
	// quitErr, when set, is what Quit returns after onQuit (the session stays live).
	quitErr error
	// quitHardErr, when set, is what QuitOrForce's hard quit returns (the
	// session stays live).
	quitHardErr error
	// forceTerms are the terms each hard quit QuitOrForce went on to came
	// with.
	forceTerms []agents.ForceTerms
	// hardOutcome, when set, is what QuitOrForce answers once decide let it
	// go on (in place of its hard quit): a session retired since, a row it
	// could not read again.
	hardOutcome func(s store.Session) (agents.ForceOutcome, error)
	// clearLaunch, when set, is what ClearDeadLaunch does with the session
	// whose quit agent herdr kept listing, and whether it cleared it.
	clearLaunch func(store.Session) bool
	// clearShell is what ClearShellPanes answers (nil: the slot's shell
	// panes run nothing); onClearShells runs as it is asked.
	clearShell    error
	onClearShells func()
	// onStart, when set, runs as StartAgent starts, with the role and the
	// conversation it resumes.
	onStart func(role config.Role, resume string)
	// startErr, when set, is what StartAgent fails with after onStart (nil:
	// it starts the agent).
	startErr func(pr store.PR, role config.Role, paneID string) error
	// workRefusal, when set, is what WorkRefusal answers for a PR row (nil:
	// the gate finds no refusal in the PR's work); workReads records each
	// WorkRefusal with the registry as it stood then (workRead), so a test
	// sees whether a read came after a write of the PR's flag.
	workRefusal func(prID int64) error
	workReads   []workRead

	// layout and cfg give NewRun the report path agents.NewRun gives a run.
	layout paths.Layout
	cfg    *config.Config
	runSeq int // NewRun's runs so far, for their ids
	// identityEnv is the identities' env by name (agents.Deps.IdentityEnv):
	// the pane of a role with an identity gets it in place of the posting
	// identity's gh selection, as agents.Manager.paneEnv lays it; paneEnvs
	// records each role's pane env as EnsureWorkspace and EnsurePane gave it.
	identityEnv func(name string) (map[string]string, bool)
	// fixerEnv is the git env of a fix role's identity (agents.Deps.FixerEnv).
	fixerEnv func(identity string) map[string]string
	paneEnvs map[string]map[string]string
	// onSubmit, when set, runs once Submit sent a run's prompt (the run is
	// working then), with that run: a test's fake fixer writes its report
	// and ends the run there. submitErr, when set, is what Submit refuses
	// with before sending (the run stays pending).
	onSubmit  func(run store.Run, text string)
	submitErr error
	// onTell, when set, runs as Tell is called, with its run and text;
	// tellErr, when set, is what Tell then fails with (herdr's
	// agent_not_ready, say: nothing typed).
	onTell  func(run store.Run, text string)
	tellErr error
	// bgTasks is what BackgroundTasks counts for a run of each role (absent:
	// none), and bgUnread makes it answer that the transcript cannot be read.
	bgTasks  map[string]int
	bgUnread bool
	// endLeftovers are the EndLeftovers calls (the run of each; not a call
	// of calls, which the tests of the other calls compare whole), leftovers
	// is how many processes a role's call ends (absent: none) and
	// leftoversErr is what it fails with.
	endLeftovers []store.Run
	leftovers    map[string]int
	leftoversErr error
	// onRetell, when set, runs as Retell is called, once the run is back
	// at work, with its run and text; retellErr fails Retell first, as a
	// session that is gone does.
	onRetell  func(run store.Run, text string)
	retellErr error
	// fixPromptErr, when set, is what FixPrompt fails with.
	fixPromptErr error
	// fixInputs are the inputs FixPrompt was called with, in order.
	fixInputs []agents.FixPromptInput
	// contextUsed, when set, answers ContextUsed with the figure session
	// s's pane shows (ok false: none); unset, every pane shows 0%.
	// onCompact, when set, runs as Compact is called, with the session it
	// compacts; compactErr is what Compact fails with after it.
	contextUsed func(s store.Session) (int, bool)
	onCompact   func(s store.Session)
	compactErr  error
	// typed names the roles whose runs TypedDuringRun reports someone
	// typed into (a run with a session only, as the transcript needs).
	typed map[string]bool
	// woken are the hook events Wake was given, in order. wakeGate, when
	// set, holds each Wake until it gets a value, after a send on
	// wakeStarted (when set).
	woken       []agenthooks.Event
	wakeGate    chan struct{}
	wakeStarted chan struct{}
	// tidied are the PRs whose scratch TidyScratch tidied, in order, and
	// swept the checkouts of each SweepScratch (scratch.go); neither is a
	// call of calls, which the tests of the other calls compare whole.
	tidied []int64
	swept  [][]string
	// scratchOf holds the files of each session's scratch folder, by name,
	// which KeepScratch copies.
	scratchOf map[int64]map[string]string
	keptSince time.Time // the since of the last KeepScratch
	// sweepGate, when set, holds each SweepScratch until it is closed, after
	// a send on sweepStarted (when set).
	sweepGate    chan struct{}
	sweepStarted chan struct{}
}

// TidyScratch notes the PR whose panes' scratch a round or a fix cycle
// tidied at its end.
func (f *fakeAgents) TidyScratch(_ context.Context, pr store.PR) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tidied = append(f.tidied, pr.ID)
	return nil
}

// KeepScratch copies the files scratchOf holds for session id.
func (f *fakeAgents) KeepScratch(_ context.Context, id int64, since time.Time, reports, name string) (scratch.Kept, error) {
	f.mu.Lock()
	files := f.scratchOf[id]
	f.keptSince = since
	f.mu.Unlock()
	if len(files) == 0 {
		return scratch.Kept{}, nil
	}
	if err := os.Mkdir(filepath.Join(reports, name), 0o700); err != nil {
		return scratch.Kept{}, err
	}
	var kept scratch.Kept
	for _, n := range slices.Sorted(maps.Keys(files)) {
		if err := os.WriteFile(filepath.Join(reports, name, n), []byte(files[n]), 0o600); err != nil {
			return kept, err
		}
		kept.Files, kept.Bytes = append(kept.Files, n), kept.Bytes+int64(len(files[n]))
	}
	return kept, nil
}

// SweepScratch notes the checkouts of a sweep and, with sweepGate, waits
// for it.
func (f *fakeAgents) SweepScratch(_ context.Context, checkouts []string) error {
	f.mu.Lock()
	f.swept = append(f.swept, slices.Clone(checkouts))
	gate, started := f.sweepGate, f.sweepStarted
	f.mu.Unlock()
	if started != nil {
		started <- struct{}{}
	}
	if gate != nil {
		<-gate
	}
	return nil
}

// scratchCalls are the tidies and the sweeps so far.
func (f *fakeAgents) scratchCalls() (tidied []int64, swept [][]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.tidied), slices.Clone(f.swept)
}

// Wake records the hook event ("wake <event> <pane>") and, with wakeGate
// set, waits for it.
func (f *fakeAgents) Wake(_ context.Context, ev agenthooks.Event) {
	f.mu.Lock()
	f.woken = append(f.woken, ev)
	gate, started := f.wakeGate, f.wakeStarted
	f.mu.Unlock()
	f.record("wake " + ev.Name + " " + ev.Pane)
	if started != nil {
		started <- struct{}{}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-time.After(leakWait):
		}
	}
	f.record("woke " + ev.Name + " " + ev.Pane)
}

// WaitWakes records the call.
func (f *fakeAgents) WaitWakes() { f.record("wait wakes") }

// ReconcileDeliveries records the call (the start's settling of the
// delivery records).
func (f *fakeAgents) ReconcileDeliveries(context.Context) error {
	f.record("reconcile deliveries")
	return nil
}

// wakes are the hook events Wake was given so far.
func (f *fakeAgents) wakes() []agenthooks.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.woken)
}

func (f *fakeAgents) record(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeAgents) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeAgents) count(prefix string) int {
	n := 0
	for _, c := range f.all() {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeAgents) ObserveSnapshotAt(context.Context, herdr.Snapshot, time.Time) ([]agents.Observation, error) {
	f.record("observe")
	return f.takeObs(), nil
}

// ObserveRunsAt is the observe clock's pass: it hands out the queued
// observations as ObserveSnapshotAt does.
func (f *fakeAgents) ObserveRunsAt(context.Context, herdr.Snapshot, time.Time) ([]agents.Observation, error) {
	f.record("observe runs")
	return f.takeObs(), nil
}

func (f *fakeAgents) takeObs() []agents.Observation {
	f.mu.Lock()
	defer f.mu.Unlock()
	obs := f.obs
	f.obs = nil
	return obs
}

// queueObs has the next observe pass return obs.
func (f *fakeAgents) queueObs(obs ...agents.Observation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.obs = obs
}

// paneOf is the fake pane id of a role: p-judge, p-claude, p-codex and
// p-simplify for the built-in roles, else p-<role>.
func paneOf(role string) string {
	switch role {
	case store.RoleJudge:
		return "p-judge"
	case store.RoleClaude:
		return "p-claude"
	case store.RoleCodexReview:
		return "p-codex"
	case store.RoleSimplify:
		return "p-simplify"
	}
	return "p-" + role
}

func (f *fakeAgents) EnsureWorkspace(ctx context.Context, pr store.PR, slotPath string, env map[string]string, label string, roles []config.Role) (agents.Workspace, error) {
	names := make([]string, len(roles))
	for i, r := range roles {
		names[i] = r.Name
	}
	f.record(fmt.Sprintf("ensure_workspace:%d:%s:%s:%s:%s", pr.ID, slotPath, label, env["WT_BRANCH"], strings.Join(names, ",")))
	if gate := f.ensureGate; gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return agents.Workspace{}, ctx.Err()
		}
	}
	if f.ensureErr != nil {
		return agents.Workspace{}, f.ensureErr
	}
	ws := agents.Workspace{WorkspaceID: "w1", TabID: "t1", Created: true, MovedFrom: f.wsMovedFrom, Panes: map[agents.Role]string{}}
	for _, r := range roles {
		ws.Panes[agents.Role(r.Name)] = paneOf(r.Name)
		ws.Roles = append(ws.Roles, agents.Role(r.Name))
		f.notePaneEnv(env, r)
	}
	return ws, nil
}

// notePaneEnv records the env role's pane gets from env, as
// agents.Manager.paneEnv lays it: a role whose identity identityEnv
// resolves acts as that identity, without the posting identity's gh
// selection.
func (f *fakeAgents) notePaneEnv(env map[string]string, role config.Role) {
	out := f.layPaneEnv(env, role)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.paneEnvs == nil {
		f.paneEnvs = map[string]map[string]string{}
	}
	f.paneEnvs[role.Name] = out
}

// layPaneEnv is the env role's pane gets from env, as
// agents.Manager.paneEnv lays it: a role whose identity identityEnv
// resolves acts as that identity, without the posting identity's gh
// selection, and a fix role's gets its identity's fixerEnv too.
func (f *fakeAgents) layPaneEnv(env map[string]string, role config.Role) map[string]string {
	out := maps.Clone(env)
	if out == nil {
		out = map[string]string{}
	}
	if role.Identity != "" && f.identityEnv != nil {
		if idEnv, ok := f.identityEnv(role.Identity); ok {
			for _, k := range []string{"GH_CONFIG_DIR", "GH_TOKEN", "GITHUB_TOKEN"} {
				delete(out, k)
			}
			maps.Copy(out, idEnv)
			if role.Fix && f.fixerEnv != nil {
				maps.Copy(out, f.fixerEnv(role.Identity))
			}
		}
	}
	return out
}

// PaneEnv implements Agents: the env layPaneEnv lays.
func (f *fakeAgents) PaneEnv(env map[string]string, role config.Role) (map[string]string, error) {
	return f.layPaneEnv(env, role), nil
}

// paneEnv is the env role's pane got last (nil when it got none).
func (f *fakeAgents) paneEnv(role string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.paneEnvs[role])
}

func (f *fakeAgents) EnsurePane(_ context.Context, pr store.PR, ws agents.Workspace, _ string, env map[string]string, role config.Role) (agents.Workspace, error) {
	f.record(fmt.Sprintf("pane:%d:%s", pr.ID, role.Name))
	if f.paneErr != nil {
		return agents.Workspace{}, f.paneErr
	}
	f.notePaneEnv(env, role)
	out := ws
	out.Panes = maps.Clone(ws.Panes)
	if out.Panes == nil {
		out.Panes = map[agents.Role]string{}
	}
	out.Panes[agents.Role(role.Name)] = paneOf(role.Name)
	out.Roles = append(slices.Clone(ws.Roles), agents.Role(role.Name))
	return out, nil
}

func (f *fakeAgents) StartAgent(ctx context.Context, pr store.PR, role config.Role, paneID, resume string) error {
	f.record(fmt.Sprintf("start:%d:%s:%s", pr.ID, role.Name, resume))
	f.mu.Lock()
	onStart := f.onStart
	f.mu.Unlock()
	if onStart != nil {
		onStart(role, resume)
	}
	f.mu.Lock()
	startErr := f.startErr
	f.mu.Unlock()
	if startErr != nil {
		if err := startErr(pr, role, paneID); err != nil {
			return err
		}
	}
	if resume != "" && f.failResume {
		return errors.New("resume failed")
	}
	name := fmt.Sprintf("mg-t-%d-%s", pr.Number, role.Name)
	ws := "w1"
	if b, _, err := terminal.Route(paneID); err == nil && b != "" {
		ws = terminal.Routed(b, ws) // a routed destination's pane, its workspace with it (watch_move_test.go)
	}
	_, err := f.st.CreateSession(ctx, store.Session{PRID: pr.ID, Role: role.Name, AgentName: &name,
		AgentKind: new(role.AgentKind()), HerdrPaneID: &paneID, HerdrWorkspaceID: &ws, State: store.SessionLive,
		Env: f.paneEnv(role.Name)}) // the env its pane got, as agents stores it
	if err != nil && !errors.Is(err, store.ErrConflict) {
		return err
	}
	f.mu.Lock()
	f.startedRoles = append(f.startedRoles, agents.Role(role.Name))
	f.efforts = append(f.efforts, role.Name+":"+role.Effort+":"+resume)
	f.mu.Unlock()
	return nil
}

func (f *fakeAgents) ResumeID(ctx context.Context, prID int64, role agents.Role) (string, error) {
	f.mu.Lock()
	id, fromStore, err := f.resumeIDs[role], f.resumeParked, f.resumeIDErr
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	if id != "" || !fromStore {
		return id, nil
	}
	// As agents.Manager.ResumeID: the newest parked or lost session of the
	// role that recorded a session id.
	ss, err := f.st.SessionsByPR(ctx, prID)
	if err != nil {
		return "", err
	}
	for _, s := range slices.Backward(ss) {
		if s.Role == string(role) && (s.State == store.SessionParked || s.State == store.SessionLost) && deref(s.SessionID) != "" {
			return *s.SessionID, nil
		}
	}
	return "", nil
}

func (f *fakeAgents) LoginStamp(kind string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loginStamp[kind]
}

// deaf is the refusal of a park or a quit of s when it sits blocked on its
// login error: no key moves that agent, only the signal ReplaceLoggedOut
// stands for (nil: s is not such a one).
func (f *fakeAgents) deaf(s store.Session) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.onLogin[s.Role] || !isLive(s) || deref(s.AgentStatus) != string(herdr.StatusBlocked) {
		return nil
	}
	return fmt.Errorf("%s is blocked: %w", s.Role, agents.ErrBusy)
}

// LoginStuck answers as loginEnds and loginHolds say, the prompt a minute
// before the failure.
func (f *fakeAgents) LoginStuck(_ context.Context, s store.Session) (agents.LoginEnd, agents.LoginHold, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loginErr != nil {
		return agents.LoginEnd{}, "", f.loginErr
	}
	if hold := f.loginHolds[s.Role]; hold != "" || !f.onLogin[s.Role] {
		return agents.LoginEnd{}, cmp.Or(hold, agents.LoginHoldNotLoggedOut), nil
	}
	at := f.loginEnds[s.Role]
	if at.IsZero() {
		return agents.LoginEnd{}, agents.LoginHoldNoProof, nil
	}
	return agents.LoginEnd{Session: s.ID, Pane: deref(s.HerdrPaneID), Conversation: deref(s.SessionID), Prompted: at.Add(-time.Minute), At: at}, "", nil
}

// ReplaceLoggedOut parks the session, as agents.Manager does once its signal
// ended the agent, unless the caller's recheck speaks against it.
func (f *fakeAgents) ReplaceLoggedOut(ctx context.Context, s store.Session, _ agents.LoginEnd, recheck func(context.Context) error) error {
	f.record("replace_logged_out:" + s.Role)
	f.mu.Lock()
	err, hook := f.replaceErr, f.replaceHook
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return err
	}
	if err := recheck(ctx); err != nil {
		return fmt.Errorf("%w: %w", err, agents.ErrLoginChanged)
	}
	f.mu.Lock()
	delete(f.onLogin, s.Role)
	f.mu.Unlock()
	return f.st.TransitionSession(ctx, s.ID, []string{store.SessionLive}, store.SessionParked, nil)
}

// LoggedOut answers for the roles onLogin names.
func (f *fakeAgents) LoggedOut(_ context.Context, s store.Session) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.onLogin[s.Role], nil
}

func (f *fakeAgents) Preflight(_ context.Context, kind string) error {
	f.record("preflight:" + kind)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loggedOut[kind] {
		return fmt.Errorf("%s: %w", kind, agents.ErrLoginRequired)
	}
	return nil
}

func (f *fakeAgents) Park(ctx context.Context, pr store.PR) error {
	f.record(fmt.Sprintf("park:%d", pr.ID))
	f.mu.Lock()
	gate, started := f.parkGate, f.parkStarted
	f.mu.Unlock()
	if gate != nil {
		if started != nil {
			started <- struct{}{}
		}
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	err := f.parkErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.parkSessions(ctx, pr)
}

// parkSessions parks the PR's live and starting sessions.
func (f *fakeAgents) parkSessions(ctx context.Context, pr store.PR) error {
	ss, err := f.st.SessionsByPR(ctx, pr.ID)
	if err != nil {
		return err
	}
	for _, s := range ss {
		if err := f.deaf(s); err != nil {
			return err
		}
	}
	for _, s := range ss {
		if s.State == store.SessionLive || s.State == store.SessionStarting {
			_ = f.st.TransitionSession(ctx, s.ID, []string{s.State}, store.SessionParked, nil)
		}
	}
	return nil
}

// ParkHard parks as Park does, and fails with parkHardErr when set.
func (f *fakeAgents) ParkHard(ctx context.Context, pr store.PR) error {
	f.record(fmt.Sprintf("park_hard:%d", pr.ID))
	f.mu.Lock()
	err := f.parkHardErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.parkSessions(ctx, pr)
}

// ParkSessions records the early park as park_sessions:<pr>:<its roles,
// sorted> and parks the PR's live sessions ids names, as
// agents.Manager.ParkSessions does once herdr dropped their agents; with
// parkSessionsErr set it fails with it, and parks only the roles in
// parkSessionsOK (none when that is empty).
func (f *fakeAgents) ParkSessions(ctx context.Context, pr store.PR, ids []int64) ([]store.Session, error) {
	ss, err := f.st.SessionsByPR(ctx, pr.ID)
	if err != nil {
		return nil, err
	}
	ss = slices.DeleteFunc(ss, func(s store.Session) bool {
		return !slices.Contains(ids, s.ID) || (s.State != store.SessionLive && s.State != store.SessionStarting)
	})
	roles := make([]string, 0, len(ss))
	for _, s := range ss {
		roles = append(roles, s.Role)
	}
	slices.Sort(roles)
	f.record(fmt.Sprintf("park_sessions:%d:%s", pr.ID, strings.Join(roles, ",")))
	f.mu.Lock()
	err, ok := f.parkSessionsErr, f.parkSessionsOK
	f.mu.Unlock()
	for _, s := range ss {
		if derr := f.deaf(s); derr != nil {
			return nil, derr
		}
	}
	var parked []store.Session
	for _, s := range ss {
		if err == nil || slices.Contains(ok, s.Role) {
			_ = f.st.TransitionSession(ctx, s.ID, []string{s.State}, store.SessionParked, nil)
			parked = append(parked, s)
		}
	}
	return parked, err
}

// Quit parks one session, as agents.Manager.Quit does with a resumable
// conversation.
func (f *fakeAgents) ReloadsProject(_ context.Context, s store.Session) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reloads[s.Role]
}

// SessionRefusal answers refusals for a Codex session's row (none for a
// session of another kind), counting the read.
func (f *fakeAgents) SessionRefusal(s store.Session) (agents.TurnError, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if deref(s.AgentKind) != agents.KindCodex {
		return agents.TurnError{}, false, nil
	}
	f.refusalReads++
	te, ok := f.refusals[s.ID]
	if !ok {
		return te, false, f.unread[s.ID]
	}
	return te, ok, nil
}

// workRead is one WorkRefusal of PR row prID, with the registry as it
// stood then: whether the PR's Codex flag was set, and the time of its last
// clear by hand (zero: none, or a read that failed), by which the agents
// manager's reader (app's reviewReader) passes over the PR's own sessions
// started before it.
type workRead struct {
	prID    int64
	flagged bool
	cleared time.Time
}

// WorkRefusal is the agents manager's gate read of PR prID's work, as
// workRefusal answers it (none when unset), recorded in workReads.
func (f *fakeAgents) WorkRefusal(ctx context.Context, prID int64) error {
	_, flagged, _ := f.st.GetKV(ctx, store.KVPRCodexFlag(prID))
	cleared, _ := f.st.CodexFlagClearedAt(ctx, prID)
	f.mu.Lock()
	f.workReads = append(f.workReads, workRead{prID: prID, flagged: flagged, cleared: cleared})
	read := f.workRefusal
	f.mu.Unlock()
	if read == nil {
		return nil
	}
	return read(prID)
}

// TookNoPrompt answers for the roles noPrompt names whose session has no
// id, as agents.Manager.TookNoPrompt does for one with no rollout long
// after its last prompt.
func (f *fakeAgents) TookNoPrompt(_ context.Context, s store.Session) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.noPrompt[s.Role] && deref(s.SessionID) == "" && s.LastPromptAt != nil
}

func (f *fakeAgents) Quit(ctx context.Context, s store.Session) error {
	f.record(fmt.Sprintf("quit:%d:%s", s.PRID, s.Role))
	f.mu.Lock()
	onQuit, quitErr := f.onQuit, f.quitErr
	f.mu.Unlock()
	if onQuit != nil {
		onQuit(s)
	}
	if err := cmp.Or(quitErr, f.deaf(s)); err != nil {
		return err
	}
	return f.st.TransitionSession(ctx, s.ID, []string{store.SessionStarting, store.SessionLive, store.SessionLost}, store.SessionParked, nil)
}

// QuitHard records quithard:<pr>:<role> and closes the session, as
// agents.Manager.QuitHard does to an agent that will not quit; quitHardErr
// fails it, the session left live.
func (f *fakeAgents) QuitHard(ctx context.Context, s store.Session) error {
	f.record(fmt.Sprintf("quithard:%d:%s", s.PRID, s.Role))
	f.mu.Lock()
	hardErr := f.quitHardErr
	f.mu.Unlock()
	if hardErr != nil {
		return hardErr
	}
	return f.st.TransitionSession(ctx, s.ID, []string{store.SessionStarting, store.SessionLive, store.SessionLost}, store.SessionClosed, nil)
}

// fakeDraftAt is the time in the name of a draft the fake's hard quit
// saves.
const fakeDraftAt = "20261209T120000Z"

// QuitOrForce quits as Quit does and, when that fails, asks decide; when
// decide goes on it records the terms and answers hardOutcome when set;
// else it records quit_hard:<pr>:<role> and answers quitHardErr (the
// session stays live), or parks the session as Quit does, the hard quit
// Forced. A hard quit allowed to clear a composer's text names the draft it
// saved, <DraftDir>/<role>-<fakeDraftAt>.txt (no file is written). A
// quitHardErr that is a *agents.QuitLookError is the look right before the
// hard quit's first key: nothing forced, nothing saved.
func (f *fakeAgents) QuitOrForce(ctx context.Context, s store.Session, decide func(error) (agents.ForceTerms, bool)) (agents.ForceOutcome, error) {
	err := f.Quit(ctx, s)
	if err == nil {
		return agents.ForceOutcome{}, nil
	}
	terms, ok := decide(err)
	if !ok {
		return agents.ForceOutcome{}, err
	}
	f.mu.Lock()
	f.forceTerms = append(f.forceTerms, terms)
	outcome, hardErr := f.hardOutcome, f.quitHardErr
	f.mu.Unlock()
	if outcome != nil {
		return outcome(s)
	}
	f.record(fmt.Sprintf("quit_hard:%d:%s", s.PRID, s.Role))
	if _, look := errors.AsType[*agents.QuitLookError](hardErr); look {
		return agents.ForceOutcome{}, hardErr
	}
	out := agents.ForceOutcome{Forced: true}
	if terms.Composer != "" {
		out.Draft = filepath.Join(terms.DraftDir, s.Role+"-"+fakeDraftAt+".txt")
	}
	if hardErr != nil {
		return out, hardErr
	}
	return out, f.st.TransitionSession(ctx, s.ID, []string{store.SessionStarting, store.SessionLive, store.SessionLost}, store.SessionParked, nil)
}

// terms is the terms of the hard quits QuitOrForce went on to.
func (f *fakeAgents) terms() []agents.ForceTerms {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.forceTerms)
}

// CloseRetiredPanes records the close; the fake's sessions have no panes.
func (f *fakeAgents) CloseRetiredPanes(_ context.Context, pr store.PR) error {
	f.record(fmt.Sprintf("close_panes:%d", pr.ID))
	return nil
}

// CloseRetiredPanesIn records the reconcile's close (under its own name, so
// the closes after a park count alone).
func (f *fakeAgents) CloseRetiredPanesIn(_ context.Context, pr store.PR, _ herdr.Snapshot) error {
	f.record(fmt.Sprintf("close_panes_in:%d", pr.ID))
	return nil
}

// ClearShellPanes records the look at the slot's shell panes before a
// checkout and answers clearShell's error (nil: nothing runs there).
func (f *fakeAgents) ClearShellPanes(_ context.Context, pr store.PR, checkout string) error {
	f.record(fmt.Sprintf("clear_shells:%d:%s", pr.ID, checkout))
	f.mu.Lock()
	hook, err := f.onClearShells, f.clearShell
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

// ClearDeadLaunch records the clear and answers with clearLaunch (false
// when unset: herdr lists no launch that never came up).
func (f *fakeAgents) ClearDeadLaunch(_ context.Context, s store.Session) (bool, error) {
	f.record(fmt.Sprintf("clear_launch:%d:%s", s.PRID, s.Role))
	f.mu.Lock()
	hook := f.clearLaunch
	f.mu.Unlock()
	return hook != nil && hook(s), nil
}

func (f *fakeAgents) Recover(_ context.Context, pr store.PR) ([]agents.Recovered, error) {
	f.record(fmt.Sprintf("recover:%d", pr.ID))
	return nil, nil
}

// NewRun inserts a pending run of role on pr as agents.NewRun does: its
// target the PR's head, its report the role's output in the head's review
// directory, its session the role's live one.
func (f *fakeAgents) NewRun(ctx context.Context, pr store.PR, role agents.Role, kind string, round int) (store.Run, error) {
	f.record(fmt.Sprintf("new_run:%d:%s:%s:%d", pr.ID, role, kind, round))
	spec, ok := f.cfg.RoleByNameOrAlias(nil, string(role))
	if !ok {
		return store.Run{}, fmt.Errorf("fake new run: unknown role %q", role)
	}
	repo, err := f.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return store.Run{}, err
	}
	f.mu.Lock()
	f.runSeq++
	id := fmt.Sprintf("r-fake-%d-%d", pr.ID, f.runSeq)
	f.mu.Unlock()
	r := store.Run{ID: id, PRID: pr.ID, Round: max(round, 1), Role: spec.Name, Kind: kind, TargetSHA: pr.HeadSHA,
		PrevReviewedSHA: pr.ReviewedSHA, Identity: pr.Identity, ReviewerLogin: "x", State: store.RunPending,
		ReportPath: new(filepath.Join(f.layout.ReviewDir(repo.Owner, repo.Name, pr.Number, pr.HeadSHA), spec.ReportFile()))}
	if s, err := f.st.LiveSessionByPRRole(ctx, pr.ID, spec.Name); err == nil {
		r.SessionID = &s.ID
	}
	return f.st.CreateRun(ctx, r)
}

// Submit "sends" run's prompt to the live session of its role, as
// agents.Manager.Submit does once herdr acks it working, then runs
// onSubmit; submitErr refuses before sending.
func (f *fakeAgents) Submit(ctx context.Context, run store.Run, text string) error {
	f.record(fmt.Sprintf("submit:%s:%s:%s", run.Role, run.Kind, run.ID))
	f.mu.Lock()
	serr, hook := f.submitErr, f.onSubmit
	f.mu.Unlock()
	if serr != nil {
		return serr
	}
	s, err := f.st.LiveSessionByPRRole(ctx, run.PRID, run.Role)
	if err != nil {
		return fmt.Errorf("fake submit %s: %w", run.ID, agents.ErrNoSession)
	}
	now := f.st.Clock()
	if err := f.st.TransitionRun(ctx, run.ID, []string{store.RunPending}, store.RunWorking, func(u *store.RunUpdate) {
		u.Set("session_id", s.ID)
		u.Set("prompt_text", text)
		u.Set("submitted_at", now)
		u.Set("working_seen_at", now)
	}); err != nil {
		return err
	}
	if hook != nil {
		if cur, err := f.st.RunByID(ctx, run.ID); err == nil {
			run = cur
		}
		hook(run, text)
	}
	return nil
}

// ContextUsed records the read ("context:<pr>:<role>") and answers with
// contextUsed (0%, unset).
func (f *fakeAgents) ContextUsed(_ context.Context, s store.Session) (int, bool) {
	f.record(fmt.Sprintf("context:%d:%s", s.PRID, s.Role))
	f.mu.Lock()
	hook := f.contextUsed
	f.mu.Unlock()
	if hook == nil {
		return 0, true
	}
	return hook(s)
}

// TypedDuringRun records the look ("typed:<role>:<run>") and answers typed
// for the run's role, when the run names its session.
func (f *fakeAgents) TypedDuringRun(_ context.Context, run store.Run) bool {
	f.record("typed:" + run.Role + ":" + run.ID)
	f.mu.Lock()
	defer f.mu.Unlock()
	return run.SessionID != nil && f.typed[run.Role]
}

// Compact records the compaction ("compact:<pr>:<role>"), runs onCompact
// and fails with compactErr.
func (f *fakeAgents) Compact(_ context.Context, s store.Session) error {
	f.record(fmt.Sprintf("compact:%d:%s", s.PRID, s.Role))
	f.mu.Lock()
	hook, err := f.onCompact, f.compactErr
	f.mu.Unlock()
	if hook != nil {
		hook(s)
	}
	return err
}

// Tell records the text typed into run's agent, runs onTell and fails with
// tellErr when set.
func (f *fakeAgents) Tell(_ context.Context, run store.Run, text string) error {
	f.record("tell:" + run.Role + ":" + text)
	f.mu.Lock()
	hook, err := f.onTell, f.tellErr
	f.mu.Unlock()
	if hook != nil {
		hook(run, text)
	}
	return err
}

// BackgroundTasks counts what bgTasks gives run's role; ok is false with
// bgUnread.
func (f *fakeAgents) BackgroundTasks(_ context.Context, run store.Run) (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bgUnread {
		return 0, false
	}
	return f.bgTasks[run.Role], true
}

// EndLeftovers notes run and answers leftovers for its role, or
// leftoversErr.
func (f *fakeAgents) EndLeftovers(_ context.Context, run store.Run) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endLeftovers = append(f.endLeftovers, run)
	return f.leftovers[run.Role], f.leftoversErr
}

// endedLeftovers are the runs EndLeftovers was called for, in order.
func (f *fakeAgents) endedLeftovers() []store.Run {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.endLeftovers)
}

// Retell records the text typed into run's agent ("retell:<role>"), puts
// the ended run back at work, as the manager does, and runs onRetell;
// retellErr fails it before either.
func (f *fakeAgents) Retell(ctx context.Context, run store.Run, text string) error {
	f.record("retell:" + run.Role)
	f.mu.Lock()
	hook, err := f.onRetell, f.retellErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if err := f.st.TransitionRun(ctx, run.ID, []string{store.RunEnded}, store.RunWorking, func(u *store.RunUpdate) { u.Set("ended_at", nil) }); err != nil {
		return err
	}
	if hook != nil {
		hook(run, text)
	}
	return nil
}

// FixPrompt records what the fix job gave it ("fix_prompt:<role>:<run>|<head
// ref>|<review url>|<review file>|<login>|<db-lock line>|<external file>",
// then "|no findings" for a review that found nothing) and renders a prompt
// that names the run's report and marker; an empty input but the external
// file is an error, as the real prompt would render a broken push or review
// line (the review's inputs may be empty for the merge of the parent alone,
// MergeOnly, whose prompt names no review).
func (f *fakeAgents) FixPrompt(pr store.PR, role agents.Role, run store.Run, in agents.FixPromptInput) (string, error) {
	f.record(fmt.Sprintf("fix_prompt:%s:%s|%s|%s|%s|%s|%s|%s", role, run.ID, in.HeadRef, in.ReviewURL, in.ReviewFile, in.ReviewerLogin, in.DBLockCommand,
		in.ExternalFile) + map[bool]string{true: "|no findings"}[in.NoFindings])
	f.mu.Lock()
	ferr := f.fixPromptErr
	f.fixInputs = append(f.fixInputs, in)
	f.mu.Unlock()
	if ferr != nil {
		return "", ferr
	}
	review := in.MergeOnly || (in.ReviewURL != "" && in.ReviewFile != "" && in.ReviewerLogin != "")
	if in.HeadRef == "" || !review || in.DBLockCommand == "" || in.FixReplyCommand == "" {
		return "", fmt.Errorf("fake fix prompt of %s: an empty input %+v", run.ID, in)
	}
	return fmt.Sprintf("fix the findings of %s on %s; report to %s, first line %s", in.ReviewURL, pr.URL, deref(run.ReportPath), agents.ReportMarker(run.ID)), nil
}

// WhiteboardPrompt records what the whiteboard job gave it
// ("whiteboard_prompt:<role>:<run>|<owner>/<repo>|<checkout>|<base
// ref>|<review url>|<review file>|<session>") and renders a prompt that
// names the run's report; an empty input but the session is an error, as
// the real prompt would render a broken target or review line.
func (f *fakeAgents) WhiteboardPrompt(pr store.PR, role agents.Role, run store.Run, in agents.WhiteboardPromptInput) (string, error) {
	f.record(fmt.Sprintf("whiteboard_prompt:%s:%s|%s/%s|%s|%s|%s|%s|%s", role, run.ID, in.Owner, in.Repo, in.Checkout, in.BaseRef,
		in.ReviewURL, in.ReviewFile, in.Session))
	if in.Owner == "" || in.Repo == "" || in.Checkout == "" || in.BaseRef == "" || in.ReviewURL == "" || in.ReviewFile == "" {
		return "", fmt.Errorf("fake whiteboard prompt of %s: an empty input %+v", run.ID, in)
	}
	return fmt.Sprintf("write the whiteboard of %s at %s; report to %s", pr.URL, run.TargetSHA, deref(run.ReportPath)), nil
}

func (f *fakeAgents) LatestRound(ctx context.Context, prID int64) (int, error) {
	runs, err := f.st.RunsByPR(ctx, prID)
	n := 0
	for _, r := range runs {
		n = max(n, r.Round)
	}
	return n, err
}

// ---- rounds ----

type fakeRounds struct {
	st     *store.Store
	mu     sync.Mutex
	inputs []pipeline.RoundInput
	script func(in pipeline.RoundInput) (pipeline.RoundResult, error)
	gate   chan struct{} // when set, RunRound waits for a value (or ctx)
	// appends records AppendToReview calls ("<review id>:<text>");
	// appendErr is their error.
	appends   []string
	appendErr error
	// judgeLogin, when set, makes posted record the judge's verified run
	// with its review, as login, as the pipeline leaves it (the full pass's
	// count reads them).
	judgeLogin string
}

func (f *fakeRounds) AppendToReview(_ context.Context, owner, repo string, number int, reviewID int64, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.appends = append(f.appends, fmt.Sprintf("%d:%s", reviewID, text))
	return f.appendErr
}

func (f *fakeRounds) appended() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.appends...)
}

func (f *fakeRounds) RunRound(ctx context.Context, in pipeline.RoundInput) (pipeline.RoundResult, error) {
	f.mu.Lock()
	f.inputs = append(f.inputs, in)
	n := len(f.inputs)
	script, gate := f.script, f.gate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return pipeline.RoundResult{Outcome: pipeline.OutcomeStopped}, ctx.Err()
		}
	}
	if script != nil {
		return runScript(script, in)
	}
	return f.posted(ctx, in, n)
}

// errScriptExited is the error of a round whose script ended its goroutine
// instead of returning.
var errScriptExited = errors.New("the round script called t.Fatal or t.FailNow: a script reports with t.Errorf and returns an error result (failRound)")

// runScript runs a round script on a goroutine of its own and returns what
// it returned. A script runs off the test's goroutine, where t.Fatal ends
// only the goroutine: on the round's own goroutine it would stop the round
// half-way and fail the test later on unrelated state, so the round ends as
// an error instead. A panic goes on on the round's goroutine, which the
// engine recovers as a panicked round.
func runScript(script func(pipeline.RoundInput) (pipeline.RoundResult, error), in pipeline.RoundInput) (pipeline.RoundResult, error) {
	type outcome struct {
		res      pipeline.RoundResult
		err      error
		returned bool
		panicked any
	}
	done := make(chan outcome, 1)
	go func() {
		var o outcome
		defer func() {
			if !o.returned {
				o.panicked = recover() // nil after runtime.Goexit
			}
			done <- o
		}()
		o.res, o.err = script(in)
		o.returned = true
	}()
	o := <-done
	switch {
	case o.returned:
		return o.res, o.err
	case o.panicked != nil:
		panic(o.panicked)
	}
	return pipeline.RoundResult{Outcome: pipeline.OutcomeError, Error: errScriptExited.Error()}, errScriptExited
}

// failRound reports err and ends the round as an error: what a round script
// or a fake's hook does where a test would call t.Fatal, since it runs on a
// goroutine of the engine's.
func failRound(t *testing.T, err error) (pipeline.RoundResult, error) {
	t.Helper()
	t.Error(err)
	return pipeline.RoundResult{Outcome: pipeline.OutcomeError, Error: err.Error()}, err
}

// posted is the default round: every non-judge role pipeline.RolesToRun
// picks reports ok and the review posts. A runs = "first" role gets a
// verified run row, so store.RoleRanBefore skips it next time as it would
// after a real round.
func (f *fakeRounds) posted(ctx context.Context, in pipeline.RoundInput, n int) (pipeline.RoundResult, error) {
	round := in.Round
	if round == 0 && f.st != nil {
		round = 1
		if runs, err := f.st.RunsByPR(ctx, in.PR.ID); err == nil {
			for _, r := range runs {
				round = max(round, r.Round+1)
			}
		}
	}
	round = max(round, 1)
	reports := map[agents.Role]pipeline.RoleReport{}
	toRun, err := pipeline.RolesToRun(ctx, f.st, nil, in.PR, in.Roles, in.Requested, in.Kind)
	if err != nil {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeError, Error: err.Error()}, err
	}
	for _, r := range toRun {
		if r.Judge {
			continue
		}
		reports[agents.Role(r.Name)] = pipeline.RoleReport{Role: r.Name, Kind: r.AgentKind(), Capture: r.Capture, Status: pipeline.ReportOK}
		if r.Runs != config.RunsFirst || f.st == nil {
			continue
		}
		run, err := f.st.CreateRun(ctx, store.Run{PRID: in.PR.ID, Round: round, Role: r.Name, Kind: in.Kind, TargetSHA: in.TargetSHA,
			Identity: in.PR.Identity, ReviewerLogin: "x", State: store.RunPending, PromptText: r.Name})
		if err == nil {
			err = f.st.TransitionRun(ctx, run.ID, nil, store.RunVerified, func(u *store.RunUpdate) { u.Set("outcome", pipeline.ReportOK) })
		}
		if err != nil {
			return pipeline.RoundResult{Outcome: pipeline.OutcomeError, Error: err.Error()}, err
		}
	}
	res := pipeline.RoundResult{Outcome: pipeline.OutcomePosted, Round: round, ReviewID: int64(100 + n),
		Event: "COMMENTED", ReviewCommit: in.TargetSHA, Findings: map[string]int{"P2": 1}, Reports: reports}
	f.mu.Lock()
	login := f.judgeLogin
	f.mu.Unlock()
	if login != "" && f.st != nil {
		run, err := f.st.CreateRun(ctx, store.Run{PRID: in.PR.ID, Round: round, Role: store.RoleJudge, Kind: in.Kind, TargetSHA: in.TargetSHA,
			PrevReviewedSHA: in.PR.ReviewedSHA, Identity: in.PR.Identity, ReviewerLogin: login, State: store.RunVerified,
			ReviewID: new(res.ReviewID), ReviewEvent: new(res.Event), PromptText: "judge"})
		if err != nil {
			return pipeline.RoundResult{Outcome: pipeline.OutcomeError, Error: err.Error()}, err
		}
		res.JudgeRunID = run.ID
	}
	return res, nil
}

func (f *fakeRounds) all() []pipeline.RoundInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pipeline.RoundInput(nil), f.inputs...)
}

// ---- slots ----

type fakeSlots struct {
	st *store.Store

	mu       sync.Mutex
	calls    []string
	moveHead string // Checkout and Fetch "fetch" this head instead of the target
	fetchErr error  // Fetch fails with it
	holdErr  error
	// guardErr is what Guard returns for a slot without a persisted hold
	// (a person's agent in it, say); a hold_reason is returned as
	// slots.Guard does.
	guardErr error
	// checkoutGate, when set, makes Checkout signal checkoutStarted and wait
	// for a value (or ctx): a round held in its checkout / deps step.
	checkoutGate    chan struct{}
	checkoutStarted chan struct{}
	// schemaChange makes Checkout find that the PR changes the pool's
	// schema_paths: the slot becomes dirty_schema, as slots.Checkout's
	// schema step marks it.
	schemaChange bool
	// ensureNote is what EnsureSchema answers (magnum open); ensureErr makes
	// it fail instead. onEnsure, when set, runs within it with its ctx
	// first, and an error it returns is EnsureSchema's (a reload that a
	// cancel cuts).
	ensureNote string
	ensureErr  error
	onEnsure   func(ctx context.Context) error
	// reserveErr makes Reserve fail with it, after recording the call: a
	// free slot another round took first.
	reserveErr error
	// reserveGate, when set, makes Reserve wait for it (or ctx) after
	// recording the call: a claim still on its way while the tick goes on.
	reserveGate chan struct{}
	// resyncErr is what Resync fails with, after recording the call.
	resyncErr error
	// heads is the HEAD of each slot's folder by slot name: Unpin takes it as
	// the checked-out commit of a slot held for head_drift or
	// unpushed_commits, as slots.Manager.Unpin does.
	heads map[string]string
	// resetFailures counts each slot's rounds in a row whose schema reset
	// failed (ResetFailed; RecordSchema clears it), by slot id.
	resetFailures map[int64]int
	// releaseErr is what Release fails with, after recording the call;
	// releaseTouches makes the failure leave its error on the slot's row, as
	// a failed step does (slots.Manager.setLastError, which moves the row's
	// updated_at), where a refusal by the guard leaves the row alone.
	releaseErr     error
	releaseTouches bool
	// onRelease runs inside Release, after it recorded the call (the moment a
	// release is under way).
	onRelease func(slot store.Slot)
	// emptyErr is what EmptyDatabases fails with, after recording the call.
	emptyErr error
	gemsErr  error  // what InstallGems answers
	onGems   func() // runs in InstallGems
	// repairErr makes Repair fail with it as a failed setup step does: the
	// slot is left provisioning with the error as its last error
	// (slots.Manager.Repair revives the slot, then provisions it).
	// onRepair runs inside Repair, after it recorded the call (a repair
	// under way).
	repairErr error
	onRepair  func(slot store.Slot)
	// candidate is what ToolCandidate finds (nil: none); tryCause and
	// tryErr are what TryTool answers, after recording the call and running
	// onTry. pointless makes WorthTrying refuse the candidate.
	candidate *slots.ToolCandidate
	pointless bool
	tryCause  string
	tryErr    error
	onTry     func(slot store.Slot)
	// setup, when set, decides how a step of a slot's setup ends (checkout,
	// release, repair, and prove, a repair after ProveSchema): with its error, and
	// the script list that ran, "deps" or "reset_db" ("" when none did).
	setup func(step string, slot store.Slot) (ran string, err error)
	prove []string // the slots ProveSchema marked, until a repair passed
}

func (f *fakeSlots) PinTools(_ context.Context, pool config.Pool) error {
	f.record("pin_tools:" + pool.Repo)
	return nil
}

func (f *fakeSlots) ToolCandidate(_ context.Context, pool config.Pool) (slots.ToolCandidate, bool, error) {
	if f.candidate == nil || len(pool.MiseTools) == 0 {
		return slots.ToolCandidate{}, false, nil
	}
	return *f.candidate, true, nil
}

func (f *fakeSlots) WorthTrying(_ context.Context, pool config.Pool, c slots.ToolCandidate, _ []string) (bool, error) {
	f.record(fmt.Sprintf("worth:%s:%s:%s", pool.Repo, c.Tool, c.Version))
	return !f.pointless, nil
}

func (f *fakeSlots) TryTool(_ context.Context, slot store.Slot, _ config.Pool, c slots.ToolCandidate) (string, error) {
	f.record(fmt.Sprintf("try:%s:%s:%s", slot.Name, c.Tool, c.Version))
	if f.onTry != nil {
		f.onTry(slot)
	}
	return f.tryCause, f.tryErr
}

// setUp runs setup for step of slot.
func (f *fakeSlots) setUp(ctx context.Context, step string, slot store.Slot) error {
	f.mu.Lock()
	setup := f.setup
	f.mu.Unlock()
	if setup == nil {
		return nil
	}
	ran, err := setup(step, slot)
	if ran != "" {
		slots.NoteScripts(ctx, ran, err)
	}
	return err
}

func (f *fakeSlots) record(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeSlots) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeSlots) Claim(ctx context.Context, pr store.PR, pool config.Pool, not ...int64) (store.Slot, error) {
	f.record(fmt.Sprintf("claim:%d", pr.ID))
	free, err := f.st.FreeSlots(ctx, pool.Repo, pr.ID)
	if err != nil {
		return store.Slot{}, err
	}
	for _, s := range free {
		if slices.Contains(not, s.ID) {
			continue
		}
		if _, err := f.st.ClaimSlot(ctx, pr.ID, s.ID, pool.DBNames(s.Name)...); err != nil {
			continue
		}
		return f.st.SlotByID(ctx, s.ID)
	}
	return store.Slot{}, slots.ErrNoFreeSlot
}

// Fetch "fetches" the PR's head as Checkout does first: moveHead, else the
// head the registry has now (GitHub's, which a push in a test updates);
// fetchErr makes it fail.
func (f *fakeSlots) Fetch(ctx context.Context, slot store.Slot, pr store.PR, _ config.Pool) (string, error) {
	f.record(fmt.Sprintf("fetch:%s:%d", slot.Name, pr.ID))
	f.mu.Lock()
	move, ferr := f.moveHead, f.fetchErr
	f.mu.Unlock()
	if ferr != nil {
		return "", ferr
	}
	cur, err := f.st.PRByID(ctx, pr.ID)
	if err != nil {
		return "", err
	}
	return cmp.Or(move, cur.HeadSHA), nil
}

// CheckoutFetched checks out the head Fetch returned, fetching nothing.
func (f *fakeSlots) CheckoutFetched(ctx context.Context, slot store.Slot, pr store.PR, pool config.Pool, target, fetched string) error {
	f.record(fmt.Sprintf("checkout-fetched:%s:%d:%s", slot.Name, pr.ID, fetched))
	return f.checkout(ctx, slot, pr, pool, target, fetched)
}

func (f *fakeSlots) Checkout(ctx context.Context, slot store.Slot, pr store.PR, pool config.Pool, target string) error {
	f.record(fmt.Sprintf("fetch:%s:%d", slot.Name, pr.ID))
	return f.checkout(ctx, slot, pr, pool, target, "")
}

func (f *fakeSlots) checkout(ctx context.Context, slot store.Slot, pr store.PR, _ config.Pool, target, fetched string) error {
	f.record(fmt.Sprintf("checkout:%s:%d:%s", slot.Name, pr.ID, target))
	f.mu.Lock()
	gate, started := f.checkoutGate, f.checkoutStarted
	f.mu.Unlock()
	if gate != nil {
		if started != nil {
			started <- struct{}{}
		}
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if f.holdErr != nil {
		return f.holdErr
	}
	if err := f.setUp(ctx, "checkout", slot); err != nil {
		return err
	}
	sha := cmp.Or(fetched, f.moveHead, target)
	f.mu.Lock()
	schema := f.schemaChange
	f.mu.Unlock()
	return f.st.UpdateSlotFields(ctx, slot.ID, func(u *store.SlotUpdate) {
		u.Set("checked_out_sha", sha)
		if schema {
			u.Set("dirty_schema", true)
		}
	})
}

func (f *fakeSlots) CreatePRWorktree(ctx context.Context, _ config.Watch, repo string, pr store.PR, target string) (store.Slot, error) {
	f.record(fmt.Sprintf("worktree:%s#%d", repo, pr.Number))
	name := slots.PRSlotName(repo, pr.Number)
	sl, err := f.st.CreateSlot(ctx, store.Slot{Name: name, RepoFullName: repo,
		Kind: store.SlotKindPerPR, Path: "/tmp/wt/" + repo + fmt.Sprint(pr.Number), MainClone: "/tmp/main", State: store.SlotProvisioning})
	if errors.Is(err, store.ErrConflict) {
		// Like slots.Manager (perPRRow): a lost or broken row of the same
		// name is revived (path kept) instead of failing on the conflict.
		old, gerr := f.st.SlotByName(ctx, name)
		if gerr != nil || (old.State != store.SlotLost && old.State != store.SlotBroken) {
			return store.Slot{}, err
		}
		err = f.st.TransitionSlot(ctx, old.ID, []string{store.SlotLost, store.SlotBroken}, store.SlotProvisioning, func(u *store.SlotUpdate) {
			u.Set("pr_id", nil)
			u.Set("checked_out_sha", nil)
			u.Set("last_error", nil)
		})
		sl = old
	}
	if err != nil {
		return store.Slot{}, err
	}
	if err := f.st.TransitionSlot(ctx, sl.ID, []string{store.SlotProvisioning}, store.SlotClaimed, func(u *store.SlotUpdate) {
		u.Set("pr_id", pr.ID)
		u.Set("checked_out_sha", target)
	}); err != nil {
		return store.Slot{}, err
	}
	return f.st.SlotByID(ctx, sl.ID)
}

func (f *fakeSlots) Release(ctx context.Context, slot store.Slot, _ config.Pool, reason string) error {
	f.record(fmt.Sprintf("release:%s:%s", slot.Name, reason))
	f.mu.Lock()
	err, touches, hook := f.releaseErr, f.releaseTouches, f.onRelease
	f.mu.Unlock()
	if hook != nil {
		hook(slot)
	}
	if err != nil {
		if touches {
			_ = f.st.UpdateSlotFields(ctx, slot.ID, func(u *store.SlotUpdate) { u.Set("last_error", err.Error()) })
		}
		return err
	}
	if err := f.setUp(ctx, "release", slot); err != nil { // the slot stalls in releasing, as a failed step leaves it
		if terr := f.st.TransitionSlot(ctx, slot.ID, []string{store.SlotClaimed, store.SlotHeld, store.SlotReleasing}, store.SlotReleasing, func(u *store.SlotUpdate) {
			u.Set("last_error", err.Error())
		}); terr != nil {
			return terr
		}
		return err
	}
	if err := f.st.ReleaseSlot(ctx, slot.ID, []string{store.SlotClaimed, store.SlotHeld, store.SlotReleasing}, store.SlotFree, reason); err != nil {
		return err
	}
	return f.st.UpdateSlotFields(ctx, slot.ID, func(u *store.SlotUpdate) { u.Set("checked_out_sha", nil) })
}

func (f *fakeSlots) Remove(_ context.Context, slot store.Slot, _ config.Pool, force bool) error {
	f.record(fmt.Sprintf("remove:%s:%v", slot.Name, force))
	return nil
}

func (f *fakeSlots) RemovePRWorktree(ctx context.Context, slot store.Slot, force bool) error {
	f.record(fmt.Sprintf("remove_worktree:%s:%v", slot.Name, force))
	return f.st.ReleaseSlot(ctx, slot.ID, nil, store.SlotRemoved, "closed")
}

func (f *fakeSlots) Guard(ctx context.Context, slot store.Slot) error {
	sl := slot
	if slot.ID != 0 {
		var err error
		if sl, err = f.st.SlotByID(ctx, slot.ID); err != nil {
			return err
		}
	}
	switch {
	case sl.Pinned:
		return slots.ErrHold{Reason: slots.HoldPinned, Detail: sl.Name + " is pinned"}
	case deref(sl.HoldReason) != "":
		return slots.ErrHold{Reason: *sl.HoldReason, Detail: sl.Name + " is held"}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.guardErr
}

// GuardLive is Guard: the fake saves nothing either way.
func (f *fakeSlots) GuardLive(ctx context.Context, slot store.Slot) error { return f.Guard(ctx, slot) }

// Resync records "resync:<slot>:<sha>" and, like slots.Resync, refuses a
// slot GuardLive refuses (a pin set meanwhile) before it records sha as the
// slot's checked-out head; resyncErr makes it fail after the record.
func (f *fakeSlots) Resync(ctx context.Context, slot store.Slot, sha string) error {
	f.record(fmt.Sprintf("resync:%s:%s", slot.Name, sha))
	if len(sha) < 7 || len(sha) > 64 || strings.Trim(sha, "0123456789abcdef") != "" { // as slots.Manager.Resync refuses one
		return fmt.Errorf("slots: resync %s: %q is not a commit id", slot.Name, sha)
	}
	if err := f.GuardLive(ctx, slot); err != nil {
		return err
	}
	f.mu.Lock()
	rerr := f.resyncErr
	f.mu.Unlock()
	if rerr != nil {
		return rerr
	}
	return f.st.UpdateSlotFields(ctx, slot.ID, func(u *store.SlotUpdate) { u.Set("checked_out_sha", sha) })
}

func (f *fakeSlots) ClearPin(ctx context.Context, slot store.Slot) error {
	f.record("clear_pin:" + slot.Name)
	return f.st.UpdateSlotFields(ctx, slot.ID, func(u *store.SlotUpdate) { u.Set("pinned", false) })
}

// CheckSchema compares the checkout's schema, "pr" when schemaChange is set
// and "base" otherwise, with the slot's recorded schema_fp, as
// slots.CheckSchema does with real fingerprints.
func (f *fakeSlots) CheckSchema(ctx context.Context, slot store.Slot, _ config.Pool) (slots.SchemaCheck, error) {
	f.record("check_schema:" + slot.Name)
	sl, err := f.st.SlotByID(ctx, slot.ID)
	if err != nil {
		return slots.SchemaCheck{}, err
	}
	f.mu.Lock()
	fp := map[bool]string{true: "pr", false: "base"}[f.schemaChange]
	f.mu.Unlock()
	c := slots.SchemaCheck{FP: fp, SHA: deref(sl.CheckedOutSHA)}
	switch since := textx.ShortSHA(deref(sl.SchemaSHA)); {
	case sl.SchemaFP == nil:
		c.Need, c.Why = true, "the schema its databases carry is unknown"
	case *sl.SchemaFP != fp:
		c.Need, c.Why = true, "its databases carry the schema of "+since
	default:
		c.Why = "schema unchanged since " + since + ": no reset"
	}
	return c, nil
}

func (f *fakeSlots) ForgetSchema(ctx context.Context, slot store.Slot) error {
	f.record("forget_schema:" + slot.Name)
	return f.setSchema(ctx, slot.ID, "", "")
}

// RecordSchema records the schema and, as slots.RecordSchema does, clears
// the slot's count of failed resets.
func (f *fakeSlots) RecordSchema(ctx context.Context, slot store.Slot, c slots.SchemaCheck) error {
	f.record("record_schema:" + slot.Name + ":" + c.FP)
	f.mu.Lock()
	delete(f.resetFailures, slot.ID)
	f.mu.Unlock()
	return f.setSchema(ctx, slot.ID, c.FP, c.SHA)
}

// ResetFailed counts the slot's rounds in a row whose reset failed, as
// slots.ResetFailed does.
func (f *fakeSlots) ResetFailed(_ context.Context, slot store.Slot, cause string) (int, error) {
	f.record("reset_failed:" + slot.Name)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resetFailures == nil {
		f.resetFailures = map[int64]int{}
	}
	f.resetFailures[slot.ID]++
	return f.resetFailures[slot.ID], nil
}

// RecreateDatabases records the recreation of the slot's databases (the
// readiness plan's Recreate after MySQL's 3730).
func (f *fakeSlots) RecreateDatabases(_ context.Context, slot store.Slot, pool config.Pool) error {
	f.record("recreate_dbs:" + slot.Name + ":" + pool.Repo)
	return nil
}

// EmptyDatabases records the emptying of the slot's databases before a load
// magnum does not run itself (the staging resolver's agent's reset_db): the
// names its pool lists for the slot's slug, as slots.EmptyDatabases
// recreates them; it fails with emptyErr.
func (f *fakeSlots) EmptyDatabases(_ context.Context, slot store.Slot, pool config.Pool, _ string) error {
	f.record("empty_dbs:" + slot.Name + ":" + strings.Join(pool.DBNames(slots.SlotDBSlug(slot)), ","))
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.emptyErr
}

// InstallGems records an install of the gems the slot's tree locks; it
// fails with gemsErr.
func (f *fakeSlots) InstallGems(_ context.Context, slot store.Slot, _ config.Pool) error {
	f.record("gems:" + slot.Name)
	if f.onGems != nil {
		f.onGems()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gemsErr
}

// setSchema records fp loaded from sha on slot id ("" = unknown).
func (f *fakeSlots) setSchema(ctx context.Context, id int64, fp, sha string) error {
	return f.st.UpdateSlotFields(ctx, id, func(u *store.SlotUpdate) {
		if fp == "" {
			u.Set("schema_fp", nil)
			u.Set("schema_sha", nil)
			return
		}
		u.Set("schema_fp", fp)
		u.Set("schema_sha", sha)
	})
}

func (f *fakeSlots) EnsureSchema(ctx context.Context, slot store.Slot, _ config.Pool) (string, error) {
	f.record("ensure_schema:" + slot.Name)
	f.mu.Lock()
	hook := f.onEnsure
	f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx); err != nil {
			return "", err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ensureErr != nil {
		slots.NoteScripts(ctx, "reset_db", f.ensureErr)
		return "", f.ensureErr
	}
	if strings.HasPrefix(f.ensureNote, "loaded") {
		slots.NoteScripts(ctx, "reset_db", nil)
	}
	return f.ensureNote, nil
}

func (f *fakeSlots) ProveSchema(_ context.Context, slot store.Slot) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prove = append(f.prove, slot.Name)
	return nil
}

func (f *fakeSlots) HumanEvidence(context.Context, store.Slot) (string, error) { return "", nil }

func (f *fakeSlots) ProvisionPool(ctx context.Context, pool config.Pool, n int) error {
	f.record(fmt.Sprintf("provision:%d", n))
	_, err := f.st.CreateSlot(ctx, store.Slot{Name: pool.Slot(n), RepoFullName: pool.Repo, Kind: store.SlotKindPool,
		Path: pool.Path(n), MainClone: pool.MainClone, PlaceholderBranch: new(pool.Slot(n)), DBSlug: new(pool.Slot(n)), State: store.SlotFree})
	return err
}

func (f *fakeSlots) NextSlotNumber(ctx context.Context, pool config.Pool) (int, error) {
	sls, err := f.st.ListSlots(ctx, store.SlotFilter{RepoFullName: pool.Repo})
	return len(sls) + 1, err
}

func (f *fakeSlots) Pin(ctx context.Context, slot store.Slot) error {
	f.record("pin:" + slot.Name)
	return f.st.UpdateSlotFields(ctx, slot.ID, func(u *store.SlotUpdate) { u.Set("pinned", true) })
}

func (f *fakeSlots) Reserve(ctx context.Context, pr store.PR, pool config.Pool) (store.Slot, error) {
	f.record(fmt.Sprintf("reserve:%d", pr.ID))
	f.mu.Lock()
	rerr, gate := f.reserveErr, f.reserveGate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return store.Slot{}, ctx.Err()
		}
	}
	if rerr != nil {
		return store.Slot{}, rerr
	}
	if sl, err := f.st.SlotByPR(ctx, pr.ID); err == nil && (sl.State == store.SlotClaimed || sl.State == store.SlotHeld) {
		return sl, nil
	}
	free, err := f.st.FreeSlots(ctx, pool.Repo, pr.ID)
	if err != nil {
		return store.Slot{}, err
	}
	for _, s := range free {
		if _, err := f.st.AssignSlot(ctx, pr.ID, s.ID, pool.DBNames(s.Name)...); err != nil {
			continue
		}
		return f.st.SlotByID(ctx, s.ID)
	}
	return store.Slot{}, slots.ErrNoFreeSlot
}

func (f *fakeSlots) Repair(ctx context.Context, slot store.Slot, _ config.Pool) error {
	f.record("repair:" + slot.Name)
	if f.holdErr != nil {
		return f.holdErr
	}
	if f.onRepair != nil {
		f.onRepair(slot)
	}
	from := []string{store.SlotFree, store.SlotBroken, store.SlotProvisioning, store.SlotLost}
	step := "repair"
	if slices.Contains(f.prove, slot.Name) {
		step = "prove"
	}
	if rerr := cmp.Or(f.repairErr, f.setUp(ctx, step, slot)); rerr != nil {
		if err := f.st.TransitionSlot(ctx, slot.ID, from, store.SlotProvisioning, func(u *store.SlotUpdate) {
			u.Set("last_error", rerr.Error())
		}); err != nil {
			return err
		}
		return rerr
	}
	return f.st.TransitionSlot(ctx, slot.ID, from, store.SlotFree, func(u *store.SlotUpdate) { u.Set("last_error", nil) })
}

func (f *fakeSlots) Adopt(ctx context.Context, pool config.Pool, path string) (store.Slot, error) {
	f.record("adopt:" + path)
	for n := 1; n < 100; n++ {
		if pool.Path(n) == path {
			return f.st.CreateSlot(ctx, store.Slot{Name: pool.Slot(n), RepoFullName: pool.Repo, Kind: store.SlotKindPool,
				Path: path, MainClone: pool.MainClone, State: store.SlotFree})
		}
	}
	return store.Slot{}, fmt.Errorf("%s is not a slot path", path)
}

func (f *fakeSlots) Unpin(ctx context.Context, slot store.Slot) error {
	f.record("unpin:" + slot.Name)
	f.mu.Lock()
	head := f.heads[slot.Name]
	f.mu.Unlock()
	return f.st.UpdateSlotFields(ctx, slot.ID, func(u *store.SlotUpdate) {
		u.Set("pinned", false)
		if r := deref(slot.HoldReason); head != "" && (r == slots.HoldHeadDrift || r == slots.HoldUnpushed) {
			u.Set("checked_out_sha", head)
		}
		u.Set("hold_reason", nil)
	})
}

// ---- inventory, git, identities ----

type fakeInventory struct {
	now   func() time.Time
	drift []inventory.Finding
	scans int
	// gate, when set before the engine starts, makes Scan wait until it is
	// closed (at most 2*clockGuard): a slow reconcile on the heavy worker.
	gate chan struct{}
}

func (f *fakeInventory) Scan(ctx context.Context, _ inventory.Options) (inventory.Inventory, error) {
	f.scans++
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
		case <-time.After(2 * clockGuard):
		}
	}
	return inventory.Inventory{ScannedAt: f.now(), Drift: f.drift}, nil
}

func (f *fakeInventory) UpsertSlotDatabases(context.Context, inventory.Inventory) (inventory.SyncResult, error) {
	return inventory.SyncResult{}, inventory.ErrNotListed
}

type fakeGit struct {
	clones map[string]string // owner/name -> discovered clone
	// stats are DiffStat's answers by "base...head"; a range without one
	// cannot be measured.
	stats map[string][]gitx.FileStat
	// links are the links of a commit's tree Tree gives: each link of its
	// tree, by its path, with its text; a commit without one has no links.
	// files are its regular files, by path, with their content, which
	// Tree lists and Blobs reads. linksErr fails every read.
	links    map[string]map[string]string
	files    map[string]map[string]string
	linksErr error
}

// Tree is the tree of rev a test names (links, files), an empty one for
// another commit: a gate that reads it finds nothing to refuse unless the
// test says so.
func (g fakeGit) Tree(_ context.Context, _, rev string, keep func(string) bool) (gitx.Tree, error) {
	if g.linksErr != nil {
		return gitx.Tree{}, g.linksErr
	}
	t := gitx.Tree{Links: maps.Clone(g.links[rev])}
	if t.Links == nil {
		t.Links = map[string]string{}
	}
	for _, f := range slices.Sorted(maps.Keys(g.files[rev])) {
		if keep != nil && keep(f) {
			t.Files = append(t.Files, f)
		}
	}
	return t, nil
}

// Blobs reads the files (and the links' texts) of rev's tree a test names.
func (g fakeGit) Blobs(_ context.Context, _, rev string, paths []string) (map[string]string, error) {
	if g.linksErr != nil {
		return nil, g.linksErr
	}
	out := map[string]string{}
	for _, p := range paths {
		if c, ok := g.files[rev][p]; ok {
			out[p] = c
		} else if c, ok := g.links[rev][p]; ok {
			out[p] = c
		}
	}
	return out, nil
}

func (g fakeGit) DiffStat(_ context.Context, _, base, head string) ([]gitx.FileStat, error) {
	if s, ok := g.stats[base+"..."+head]; ok {
		return slices.Clone(s), nil
	}
	return nil, fmt.Errorf("fake git: no diff --numstat of %s...%s", base, head)
}

func (g fakeGit) FindClone(_ context.Context, _, owner, name string) (string, error) {
	if p, ok := g.clones[owner+"/"+name]; ok {
		return p, nil
	}
	return "", fmt.Errorf("%w: %s/%s", gitx.ErrNoClone, owner, name)
}

// RevParse knows no commit: a post-merge round falls back to the recorded
// base tip (postMergeBase).
func (fakeGit) RevParse(_ context.Context, _, ref string) (string, error) {
	return "", fmt.Errorf("rev-parse %s: %w", ref, gitx.ErrNoSuchRef)
}

func (fakeGit) FetchCommit(context.Context, string, string, int) error { return nil }

// FetchPR fetches nothing: every head is in the clone (Tree reads any),
// unless a test's git (headGit) lacks it.
func (fakeGit) FetchPR(context.Context, string, int) (string, error) { return "", nil }

// ChangedNames cannot tell: a session that reloads its project config is
// quit unless a test's git (projectGit) or the stored file list says the
// head leaves that config alone.
func (fakeGit) ChangedNames(_ context.Context, _, base, head string) ([]string, error) {
	return nil, fmt.Errorf("fake git: no diff of %s...%s", base, head)
}

// ChangedBetween cannot tell either: the evidence map marks stale what an
// older head examined, unless a test's git (evidenceGit) names the files.
func (fakeGit) ChangedBetween(_ context.Context, _, from, to string) ([]string, error) {
	return nil, fmt.Errorf("fake git: no diff of %s..%s", from, to)
}

// FetchBranch fetches nothing and MergeConflicts finds every merge clean:
// a fix job's check of its base finds no conflict unless a test's git
// (fixGit) says otherwise.
func (fakeGit) FetchBranch(context.Context, string, string) error { return nil }

func (fakeGit) MergeConflicts(context.Context, string, string, string) ([]string, error) {
	return nil, nil
}

// IsAncestor says no: a fix push leaves a PR row whose head the poller
// moved during the run as it is, unless a test's git (fixGit) says the
// push descends from it.
func (fakeGit) IsAncestor(context.Context, string, string, string) (bool, error) { return false, nil }

func (fakeGit) MergeBase(_ context.Context, _, a, _ string) (string, error) {
	if strings.HasPrefix(a, "origin/") {
		return "base0000", nil
	}
	return a, nil // every reviewed sha is an ancestor (no force push)
}

type fakeIdentity struct {
	name, login, kind string

	mu       sync.Mutex
	checks   int
	ensures  int
	checkErr string
	// runErr: the check could not run to completion (a transport failure:
	// a FAIL line and the error, as identity's appCheck.transport).
	runErr string
	// ensureErr: EnsureConfigDir (the tick's token refresh) fails with it.
	ensureErr string
	// pushErr: an App's DaemonPushEnv fails with it; pushMints are its
	// calls' workflows arguments, released its releases.
	pushErr   error
	pushMints []bool
	released  int
	// actionsErr: an App's ActionsEnv fails with it; actionsMints and
	// actionsReleased count its mints and releases.
	actionsErr      error
	actionsMints    int
	actionsReleased int
}

// actionsTokens are the App's ActionsEnv mints and releases so far.
func (f *fakeIdentity) actionsTokens() (mints, released int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.actionsMints, f.actionsReleased
}

// daemonPushes are an App's DaemonPushEnv calls (their workflows
// arguments) and the releases of their tokens so far.
func (f *fakeIdentity) daemonPushes() ([]bool, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.pushMints), f.released
}

// fail sets what the fake's next checks and token refreshes fail with (""
// = they pass).
func (f *fakeIdentity) fail(checkErr, runErr, ensureErr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkErr, f.runErr, f.ensureErr = checkErr, runErr, ensureErr
}

// counts returns the checks and token refreshes run so far.
func (f *fakeIdentity) counts() (checks, ensures int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checks, f.ensures
}

func (f *fakeIdentity) Name() string  { return f.name }
func (f *fakeIdentity) Login() string { return f.login }
func (f *fakeIdentity) Kind() string  { return f.kind }
func (f *fakeIdentity) Env(context.Context) (map[string]string, error) {
	if f.kind == "app" {
		return map[string]string{"GH_CONFIG_DIR": "/state/gh/" + f.name, "GH_TOKEN": "", "GITHUB_TOKEN": ""}, nil
	}
	return map[string]string{}, nil
}
func (f *fakeIdentity) Check(context.Context) (identity.Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	if f.runErr != "" {
		return identity.Report{Pass: false, Lines: []string{"FAIL " + f.runErr}}, errors.New("identity " + f.name + " check: " + f.runErr)
	}
	if f.checkErr != "" {
		return identity.Report{Pass: false, Lines: []string{"FAIL " + f.checkErr}}, nil
	}
	return identity.Report{Pass: true, Lines: []string{"PASS ok"}}, nil
}

type fakeAppIdentity struct{ fakeIdentity }

// DaemonPushEnv is identity.App's: a push token of the daemon's own as
// GH_TOKEN ("<name>-push-token") over the App's gh config dir
// /state/gh/<name>, whose hosts.yml keeps the pane's, or pushErr.
func (f *fakeAppIdentity) DaemonPushEnv(_ context.Context, workflows bool) (map[string]string, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pushMints = append(f.pushMints, workflows)
	if f.pushErr != nil {
		return nil, nil, f.pushErr
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			f.mu.Lock()
			f.released++
			f.mu.Unlock()
		})
	}
	return map[string]string{"GH_CONFIG_DIR": "/state/gh/" + f.name, "GH_TOKEN": f.name + "-push-token", "GITHUB_TOKEN": "", "GH_HOST": "github.com"}, release, nil
}

// ActionsEnv is identity.App's: a token of the daemon's own with Actions
// write as GH_TOKEN ("<name>-actions-token<n>") over a gh config dir of
// the batch's own (/state/gh/.actions-<name>-<n>, not the pane's
// /state/gh/<name>), or actionsErr; actionsMints counts the mints,
// actionsReleased the releases.
func (f *fakeAppIdentity) ActionsEnv(context.Context) (map[string]string, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actionsMints++
	if f.actionsErr != nil {
		return nil, nil, f.actionsErr
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			f.mu.Lock()
			f.actionsReleased++
			f.mu.Unlock()
		})
	}
	tok, dir := fmt.Sprintf("%s-actions-token%d", f.name, f.actionsMints), fmt.Sprintf("/state/gh/.actions-%s-%d", f.name, f.actionsMints)
	return map[string]string{"GH_CONFIG_DIR": dir, "GH_TOKEN": tok, "GITHUB_TOKEN": "", "GH_HOST": "github.com"}, release, nil
}

func (f *fakeAppIdentity) EnsureConfigDir(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensures++
	if f.ensureErr != "" {
		return "", errors.New(f.ensureErr)
	}
	return "/state/gh/" + f.name, nil
}

// ---- harness ----

const testConfigTOML = `
[daemon]
poll_interval = "30s"
max_concurrent_reviews = 3
max_total_working_codex = 5
push_quiet_period = "5m"
min_rereview_interval = "30m"
draft_min_rereview_interval = "2h"
max_rounds_per_pr_per_day = 6
close_grace = "10m"
agent_start_stagger = "15s"
min_warm = "30m"
human_cooldown = "15m"
reconcile_interval = "10m"
default_repo = "talkable/talkable"

[herdr]
notify = true
toast_every_review = true

[[identity]]
name = "zhuravel"
kind = "gh"
login = "zhuravel"
no_findings_event = "APPROVE"

[[identity]]
name = "talkable-app"
kind = "app"
login = "talkable[bot]"
app_id = 1
client_id = "Iv-test"
installation_id = 2
private_key_env = "MAGNUM_TEST_KEY"
no_findings_event = "COMMENT"
blocking_event = "REQUEST_CHANGES"

[[watch]]
owner = "talkable"
include = ["talkable"]
identity = "talkable-app"
poll_identity = "zhuravel"
skip_authors = ["dependabot"]

[[watch]]
owner = "zhuravel"
include = ["*"]
identity = "zhuravel"
poll_identity = "zhuravel"

[[pool]]
repo = "talkable/talkable"
main_clone = "HOME/talkable"
slot_name = "review{n}"
slot_path = "HOME/talkable.review{n}"
base = "master"
min = 1
max = 1
idle_remove_after = "48h"
setup = ["true"]
teardown = ["true"]
databases = ["talkable_development__{slug}", "talkable_test__{slug}"]
  [pool.env]
  WT_BRANCH = "{slot}"
`

type harness struct {
	t      *testing.T
	ctx    context.Context
	e      *Engine
	d      Deps
	st     *store.Store
	cfg    *config.Config
	layout paths.Layout
	clock  *storetest.Clock
	gh     *fakeGH
	hd     *fakeHerdr
	ag     *fakeAgents
	rd     *fakeRounds
	sl     *fakeSlots
	inv    *fakeInventory
	nh     *fakeNotifyHerdr
	ids    map[string]*fakeIdentity
	app    *fakeAppIdentity
	runs   sync.WaitGroup // Run loops goRun started
	// replies are the pane agents' replies at work (fakePaneAgents.replies).
	replies sync.WaitGroup
	// phoneErr is how a message to the phone ends (phone()); set it before the toast.
	phoneErr error
}

// leakWait bounds how long a test's cleanup waits for what its engine still
// runs once the test's context has ended.
const leakWait = 20 * time.Second

// newHarness builds a daemon on fakes with a registry and a config of its
// own, and runs t in parallel with the other tests (storetest.Parallel;
// storetest.Serial before it keeps a test serial). Its context is the
// test's, and when the test ends stop checks that nothing the engine started
// outlives it.
func newHarness(t *testing.T, mods ...func(*harness)) *harness {
	t.Helper()
	storetest.Parallel(t)
	home := t.TempDir()
	cfgText := strings.ReplaceAll(testConfigTOML, "HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}
	layout := paths.Layout{Home: home}
	if err := layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(layout, filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t, filepath.Join(home, "state", "magnum.db"))
	clock := storetest.NewClock(time.Date(2026, 10, 5, 10, 0, 0, 0, time.Local))
	st.Clock = clock.Now

	h := &harness{t: t, ctx: t.Context(), st: st, cfg: cfg, layout: layout, clock: clock,
		gh: newFakeGH(), hd: &fakeHerdr{}, ag: &fakeAgents{st: st}, rd: &fakeRounds{st: st}, sl: &fakeSlots{st: st},
		nh: &fakeNotifyHerdr{}}
	h.inv = &fakeInventory{now: clock.Now}
	gh := &fakeIdentity{name: "zhuravel", login: "zhuravel", kind: "gh"}
	h.app = &fakeAppIdentity{fakeIdentity{name: "talkable-app", login: "talkable[bot]", kind: "app"}}
	h.ids = map[string]*fakeIdentity{"zhuravel": gh, "talkable-app": &h.app.fakeIdentity}

	// The pool's one slot exists and is free.
	pool := cfg.Pools[0]
	if _, err := st.CreateSlot(h.ctx, store.Slot{Name: pool.Slot(1), RepoFullName: pool.Repo, Kind: store.SlotKindPool,
		Path: pool.Path(1), MainClone: pool.MainClone, PlaceholderBranch: new("review1"), DBSlug: new("review1"),
		State: store.SlotFree}); err != nil {
		t.Fatal(err)
	}

	h.ag.layout, h.ag.cfg = layout, cfg
	h.ag.identityEnv = func(name string) (map[string]string, bool) { // app.App.identityEnv's
		src, ok := h.d.Identities[name]
		if !ok {
			return nil, false
		}
		env, err := src.Env(context.Background())
		return env, err == nil
	}

	h.ag.fixerEnv = identity.FixerEnv(cfg) // app.App's

	notifier := &notify.Notifier{Herdr: h.nh, Store: st, Enabled: true}
	planner := &cleanup.Planner{Store: st, Slots: h.sl, Inventory: h.inv, Config: cfg, Clock: clock.Now, Park: h.ag.Park}
	h.d = Deps{
		Config: cfg, Layout: layout, Store: st, Now: clock.Now,
		Logger: slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Sleep:  func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		// The observe clock passes only when a test steps it (observeSteps).
		ObserveSleep: func(ctx context.Context, _ time.Duration) error { <-ctx.Done(); return ctx.Err() },
		GitHub: func(id string) GitHub {
			if id == "zhuravel" {
				return h.gh
			}
			return nil
		},
		Herdr:  h.hd,
		Agents: h.ag,
		Rounds: func(string) Rounds { return h.rd },
		Slots:  h.sl, Git: fakeGit{}, Inventory: h.inv, Cleanup: planner, Notifier: notifier, Sidebar: notifier.Sidebar,
		Identities: map[string]identity.Source{"zhuravel": gh, "talkable-app": h.app},
	}
	for _, m := range mods {
		m(h)
	}
	h.e = New(h.d)
	t.Cleanup(h.stop) // after storetest.Open's: it runs before the registry closes
	return h
}

// stop runs when the test ends, once the test's context (h.ctx) has ended,
// which stops the rounds, the Run loops and the gates a test left waiting:
// it cancels what still runs, waits up to leakWait for the rounds, the
// retro, the notes curation, the Run loops, a retry of the login shell's
// PATH and the replies of the test's pane agents (fakePaneAgents), stops the
// toasts, and fails the test on anything left, which would log after the
// test ended or write to a closed registry. Queued heavy jobs only run on a
// Run loop's worker or in settle, so none is left running. It checks the
// engine the test ended with (h.e), not one a test replaced.
func (h *harness) stop() {
	e := h.e
	e.mu.Lock()
	for _, rh := range e.rounds {
		rh.cancel()
	}
	e.mu.Unlock()
	e.stopRetro()
	e.stopCurate()
	e.stopCritic()
	e.stopOperator()
	e.stopEdit()
	e.stopGate()
	e.stopShellPATHRetry()
	done := make(chan struct{})
	go func() {
		e.roundWG.Wait()
		e.retroWG.Wait()
		e.curateWG.Wait()
		e.criticWG.Wait()
		e.operatorWG.Wait()
		e.editWG.Wait()
		e.gateWG.Wait()
		h.runs.Wait()
		e.memWG.Wait()
		e.mergeWG.Wait()
		e.stagingWG.Wait()
		e.sweepWG.Wait()
		e.shellWG.Wait()
		h.d.Alerts.WaitNeeds()
		h.replies.Wait() // last: the jobs above submit the prompts
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(leakWait):
		h.t.Errorf("rounds, a retro, a notes curation or critique, a skill edit, a skill gate, a Run loop, a memory sample, a scratch sweep, a retry of the login shell's PATH or a pane agent's reply still ran %s after the test ended", leakWait)
		dropTestLogs(h.t)
		return
	}
	e.stopToasts()
	toasts := make(chan struct{})
	go func() { e.toastWG.Wait(); close(toasts) }()
	select {
	case <-toasts:
	case <-time.After(leakWait):
		h.t.Errorf("urgent toasts still ran %s after the test ended", leakWait)
		dropTestLogs(h.t)
	}
}

// goRun runs the daemon loop on a goroutine of its own until ctx ends and
// returns its result; the test's cleanup waits for it.
func (h *harness) goRun(ctx context.Context, opts Options) <-chan error {
	done := make(chan error, 1)
	h.runs.Go(func() { done <- h.e.Run(ctx, opts) })
	return done
}

// testWriter logs what it is given in t's log, until dropTestLogs.
type testWriter struct{ t testing.TB }

// droppedLogs are the tests whose log takes no more lines. A line is logged
// under the read lock, so none is on its way once dropTestLogs returned.
var droppedLogs = struct {
	sync.RWMutex
	tests map[testing.TB]bool
}{tests: map[testing.TB]bool{}}

// dropTestLogs makes every testWriter of tb drop its lines from now on: for
// a cleanup that gave up on work still running, whose next line would log
// after the test ended, a panic that ends the whole test binary.
func dropTestLogs(tb testing.TB) {
	tb.Helper()
	droppedLogs.Lock()
	defer droppedLogs.Unlock()
	droppedLogs.tests[tb] = true
}

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Helper()
	droppedLogs.RLock()
	defer droppedLogs.RUnlock()
	if droppedLogs.tests[w.t] {
		return len(p), nil
	}
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// openScratch opens a pane agent's scratch registry (paneDeps.OpenScratch)
// as store.Open would, from a file seeded with storetest's migrated image
// instead of a new one every migration runs on.
func openScratch(path string) (*store.Store, error) {
	if err := storetest.SeedFile(path); err != nil {
		return nil, err
	}
	return store.Open(path)
}

// tick runs one tick, then lets launched rounds and heavy jobs finish.
func (h *harness) tick() {
	h.t.Helper()
	if err := h.e.Tick(h.ctx); err != nil {
		h.t.Fatalf("tick: %v", err)
	}
	h.settle()
}

// awaitRound waits until more than before rounds reached the pipeline: a
// round the tick dispatched runs in its own goroutine, which takes the PR
// from claiming to reviewing before it enters RunRound (and waits at
// h.rd.gate, when set).
func (h *harness) awaitRound(before int) {
	h.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); len(h.rd.all()) <= before; time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			h.t.Fatal("the round never reached the pipeline")
		}
	}
}

func (h *harness) settle() {
	h.settleWork()
	h.e.d.Services.Wait() // services.go: the probes the tick started answer, so the next tick reads them
}

// settleWork is settle but for the machine's services' probes, which a test
// that holds them unanswered leaves running (services_test.go's holdDials).
func (h *harness) settleWork() {
	h.e.roundWG.Wait()
	h.e.retroWG.Wait()
	h.e.curateWG.Wait()
	h.e.criticWG.Wait()
	h.e.editWG.Wait()
	h.e.gateWG.Wait()
	for on, _ := h.e.operatorRunning(); on; on, _ = h.e.operatorRunning() { // its steps wait for the heavy worker
		h.e.drainHeavy(h.ctx)
		time.Sleep(time.Millisecond)
	}
	h.e.operatorWG.Wait()
	h.e.drainHeavy(h.ctx)
	h.e.memWG.Wait()   // a memory sample the health check started
	h.e.mergeWG.Wait() // the merge facts' reads a poll started
	h.e.sweepWG.Wait() // a scratch sweep the reconcile started
	h.e.toastWG.Wait() // urgent toasts run in goroutines
}

func (h *harness) startup() {
	h.t.Helper()
	h.e.startup(h.ctx)
	h.settle()
}

func (h *harness) advance(d time.Duration) { h.clock.Add(d) }

// pr is talkable/talkable#n, on the test's goroutine (a round script calls
// lookupPR).
func (h *harness) pr(n int) store.PR {
	h.t.Helper()
	pr, err := h.lookupPR(n)
	if err != nil {
		h.t.Fatal(err)
	}
	return pr
}

// lookupPR is talkable/talkable#n.
func (h *harness) lookupPR(n int) (store.PR, error) {
	repo, err := h.st.RepoByFullName(h.ctx, "talkable/talkable")
	if err != nil {
		return store.PR{}, err
	}
	pr, err := h.st.PRByRepoNumber(h.ctx, repo.ID, n)
	if err != nil {
		return store.PR{}, fmt.Errorf("pr %d: %w", n, err)
	}
	return pr, nil
}

// slot is the slot named name, on the test's goroutine (a round script or a
// fake's hook calls lookupSlot).
func (h *harness) slot(name string) store.Slot {
	h.t.Helper()
	sl, err := h.lookupSlot(name)
	if err != nil {
		h.t.Fatal(err)
	}
	return sl
}

// lookupSlot is the slot named name.
func (h *harness) lookupSlot(name string) (store.Slot, error) {
	sl, err := h.st.SlotByName(h.ctx, name)
	if err != nil {
		return store.Slot{}, fmt.Errorf("slot %s: %w", name, err)
	}
	return sl, nil
}

func (h *harness) wantState(n int, state string) store.PR {
	h.t.Helper()
	pr := h.pr(n)
	if pr.State != state {
		h.t.Fatalf("PR #%d state = %s, want %s (last_error %q)", n, pr.State, state, deref(pr.LastError))
	}
	return pr
}

func (h *harness) open(prs ...prSpec) {
	for i := range prs {
		if prs[i].updated.IsZero() {
			prs[i].updated = h.clock.Now()
		}
	}
	h.gh.set("talkable/talkable", prs...)
}

// reviewedPR runs the standard flow to a reviewed PR #n at head.
func (h *harness) reviewedPR(n int, head string) store.PR {
	h.t.Helper()
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick() // first sync: #1 baseline
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: n, head: head})
	h.tick() // #n queued
	h.advance(5 * time.Minute)
	h.tick() // dispatched and reviewed
	return h.wantState(n, store.PRReviewed)
}

// lastWorkspaceHas reports whether the PR's latest EnsureWorkspace laid out
// role.
func (h *harness) lastWorkspaceHas(prID int64, role string) bool {
	h.t.Helper()
	prefix := fmt.Sprintf("ensure_workspace:%d:", prID)
	last := ""
	for _, c := range h.ag.all() {
		if strings.HasPrefix(c, prefix) {
			last = c
		}
	}
	if last == "" {
		h.t.Fatalf("no EnsureWorkspace for pr %d: %v", prID, h.ag.all())
	}
	roles := last[strings.LastIndexByte(last, ':')+1:]
	return slices.Contains(strings.Split(roles, ","), role)
}

func agentInfo(i int) herdr.AgentInfo {
	return herdr.AgentInfo{PaneID: fmt.Sprintf("p%d", i), Name: fmt.Sprintf("human-%d", i), Agent: "codex", AgentStatus: herdr.StatusWorking}
}

func itoa(n int64) string { return fmt.Sprint(n) }

// pauseReason is why dispatch is closed for everything ("" = open): the
// daemon pause, a drain before a restart, an infrastructure pause. A paused
// agent kind only holds the rounds whose roles use it (kindPauseReason).
func (e *Engine) pauseReason(ctx context.Context) string {
	if r := e.userPause(ctx); r != "" {
		return r
	}
	return e.holdReason(ctx)
}
