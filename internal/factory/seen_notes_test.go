package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// The seen notes (seen_notes.go; DECISIONS "A finding nobody works on gets
// a seen note"): which threads get one and when, its words, the caps, and
// that each thread gets it once.

// appPR is the PR of the seen notes' tests, and appPage its page.
var appPR = PRRef{Repo: "example/app", Number: 7}

const appPage = "https://github.com/example/app/pull/7"

// The notes' words, as the tests expect them word for word.
const (
	noteOptional     = "**Fix loop:** seen. This one is optional: no reply is owed and it does not block the merge."
	noteOpen         = "**Fix loop:** seen, not fixed yet."
	noteCall         = "**Fix loop:** seen. The review leaves this choice to the author, so the fixer changed nothing. Reply here with the choice."
	noteOptionalCall = "**Fix loop:** seen. This one is optional and the choice is the author's, so the fixer changed nothing."

	whyDecision = " Not worked on now: the loop waits for the author's decision on another finding of this PR."
	whyCap5     = " Not worked on now: the loop stopped at its limit of 5 cycles."
	whyAborted  = " Not worked on now: the author stopped the loop."
	whyOff      = " Not worked on now: automatic fixes are off for this PR."
	whyFailed   = " Not worked on now: the loop stopped on an error and waits for the author."
	whyFallout  = " Not worked on: the loop ended, and a finding in the code of the loop's own fix starts no new fix cycle. It stays open for the author."
	whyEnded    = " Not worked on now: the loop ended. It stays open for the author."
)

// The headings of magnum's findings, as its judge writes them.
const (
	seenHeadP3       = "**[P3] A crafted amount shows a long error (optional, no reply needed)**"
	seenHeadFallout  = "**[P3] An empty cart renders a blank row (in the fix for Wrong total) (optional, no reply needed)**"
	seenHeadSimplify = "**Simplification** (keeps behavior: apply it, or reply with the risk)"
	seenHeadP2       = "**[P2] The total changes for old orders**"
	seenAuthorsCall  = "**Fix**: keep the old total, or round it. This is the author's call."
)

// seenGitHub is GitHub as the seen notes use it: fakeThreads' reads by
// identity, and the replies posted in the threads (posts: who posted each,
// where and what), each added to its thread as GitHub shows it afterwards.
// postErr fails every post.
type seenGitHub struct {
	*fakeThreads
	cfg     *config.Config
	now     func() time.Time
	posts   []seenPost
	postErr error
	nextID  int64
}

// seenPost is one reply the fake took: the identity that posted it, the
// PR's number, the thread's first comment and the body.
type seenPost struct {
	identity string
	number   int
	thread   int64
	body     string
}

func (g *seenGitHub) Reader(name string) (ThreadReader, bool) {
	return seenClient{fakeThreadReader: fakeThreadReader{f: g.fakeThreads, id: name}, g: g}, true
}

// posted are the replies posted so far.
func (g *seenGitHub) posted() []seenPost {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.posts)
}

// threadReads counts the reads of the review threads so far, by anyone.
func (g *seenGitHub) threadReads() int { return g.readsAs("") }

// pollReads counts the reads of the review threads as the watch's poll
// identity so far: the look's and the pass's own (the posting tool reads
// as the reviewing identity).
func (g *seenGitHub) pollReads() int { return g.readsAs("talkable-app") }

// readsAs counts the reads of the review threads as identity ("": anyone).
func (g *seenGitHub) readsAs(identity string) int {
	n := 0
	for _, r := range g.readsOf() {
		if r.what == "threads" && (identity == "" || r.identity == identity) {
			n++
		}
	}
	return n
}

// thread is the PR's thread whose first comment is id, as GitHub shows it
// now.
func (g *seenGitHub) thread(t *testing.T, number int, id int64) github.Thread {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, th := range g.threads[number] {
		if th.Comments[0].ID == id {
			return th
		}
	}
	t.Fatalf("no thread starts with comment %d", id)
	return github.Thread{}
}

// fail makes every read fail with err (nil: none).
func (g *seenGitHub) fail(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.err = err
}

// seenClient is one identity's client of the fake: the fix lane's reader
// and the posting tool's GitHub (postreview.GitHub).
type seenClient struct {
	fakeThreadReader
	g *seenGitHub
}

var _ postreview.GitHub = seenClient{}

var errSeenUnused = errors.New("the seen notes never call this")

func (c seenClient) ReviewThreads(ctx context.Context, owner, repo string, number int) ([]github.Thread, error) {
	out, _, err := c.AllReviewThreads(ctx, owner, repo, number)
	return out, err
}

// ReplyToReviewComment posts body under the thread commentID starts, as the
// client's identity (an App's GraphQL login has no "[bot]").
func (c seenClient) ReplyToReviewComment(_ context.Context, _, _ string, number int, commentID int64, body string) (github.ReviewCommentReply, error) {
	g := c.g
	login, typ := c.id, "User"
	if id := g.cfg.IdentityByName(c.id); id != nil {
		login = id.Login
	}
	if l, bot := strings.CutSuffix(login, "[bot]"); bot {
		login, typ = l, "Bot"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.postErr != nil {
		return github.ReviewCommentReply{}, g.postErr
	}
	for i, th := range g.threads[number] {
		if th.Comments[0].ID != commentID {
			continue
		}
		g.nextID++
		reply := github.ThreadComment{ID: g.nextID, AuthorLogin: login, AuthorType: typ, Body: body,
			URL: fmt.Sprintf("https://github.com/example/app/pull/%d#discussion_r%d", number, g.nextID), CreatedAt: g.now()}
		th.Comments = append(slices.Clone(th.Comments), reply)
		g.threads[number][i] = th
		g.posts = append(g.posts, seenPost{identity: c.id, number: number, thread: commentID, body: body})
		return github.ReviewCommentReply{ID: reply.ID, URL: reply.URL, CreatedAt: reply.CreatedAt, AuthorLogin: github.Account(login, typ),
			AuthorType: typ}, nil
	}
	return github.ReviewCommentReply{}, fmt.Errorf("no thread starts with comment %d", commentID)
}

func (seenClient) PullSHAs(context.Context, string, string, int) (string, string, error) {
	return "", "", errSeenUnused
}

func (seenClient) PullFiles(context.Context, string, string, int) ([]github.FileDelta, bool, error) {
	return nil, false, errSeenUnused
}

func (seenClient) CompareFiles(context.Context, string, string, string, string) ([]github.FileDelta, error) {
	return nil, errSeenUnused
}

func (seenClient) SubmitReview(context.Context, string, string, int, github.ReviewRequest) (github.RESTReview, error) {
	return github.RESTReview{}, errSeenUnused
}

func (seenClient) ReviewREST(context.Context, string, string, int, int64) (github.RESTReview, error) {
	return github.RESTReview{}, errSeenUnused
}

func (seenClient) ReviewComments(context.Context, string, string, int, int64) ([]github.ReviewComment, error) {
	return nil, errSeenUnused
}

// seenRig is the fix lane's harness for the seen notes: [factory] fix
// "on", the watch example under autofix "open", the PR example/app#7 of
// zhuravel's handed to the factory and imported, open at headA in magnum's
// registry and quiet for two hours, which reviews it as the identity
// rev-ann (the App rev-ann[bot]; the watch polls as talkable-app, and
// magnum's poll of it is fresh at every look) and whose review 1 (run
// r-review) stands at headA and is two hours old; its work is idle with no
// loop record and no verdict of the look's, and GitHub (gh) shows no
// thread.
type seenRig struct {
	*harness
	fixes *fakeMagnumFixes
	gh    *seenGitHub
	reqs  *fakeMagnumRequests
	w     registry.PRWork
}

func newSeenRig(t *testing.T) *seenRig {
	t.Helper()
	gh := &seenGitHub{fakeThreads: newFakeThreads(), nextID: 9000}
	h, fixes := fixHarness(t, func(d *Deps) { d.Threads = gh })
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	h.cfg.Identities = append(h.cfg.Identities, config.Identity{Name: "rev-ann", Kind: "app", Login: "rev-ann[bot]", AppID: 7, UserID: 97})
	if id := h.cfg.IdentityByName("fixer-app"); id != nil {
		id.TokenRepositories = append(id.TokenRepositories, "app") // the fixer's tokens reach the app repository too
	}
	gh.cfg, gh.now = h.cfg, h.clock.Now
	r := &seenRig{harness: h, fixes: fixes, gh: gh, reqs: &fakeMagnumRequests{fixes: fixes}}
	r.deps.MagnumRequests, r.e.d.MagnumRequests = r.reqs, r.reqs
	r.w = r.own(appPR)
	return r
}

// poll is magnum's poll interval.
func (r *seenRig) poll() time.Duration { return r.cfg.Daemon.PollInterval.Duration }

// own hands ref over to the factory, imports it and makes magnum's registry
// hold it as the rig's doc says; it returns its work.
func (r *seenRig) own(ref PRRef) registry.PRWork {
	r.t.Helper()
	r.fixes.handOver(ref)
	w, err := r.reg.EnsurePRWork(r.ctx, ref.Repo, ref.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.Set("flipped_at", flipAt)
		u.Set("imported_at", flipAt)
	}); err != nil {
		r.t.Fatal(err)
	}
	owner, name, _ := strings.Cut(ref.Repo, "/")
	quiet := r.clock.Now().Add(-2 * time.Hour)
	page := fmt.Sprintf("https://github.com/%s/pull/%d", ref.Repo, ref.Number)
	pr := store.PR{ID: int64(ref.Number) * 10, RepoID: 2, Number: ref.Number, URL: page, HeadSHA: headA, ReviewedSHA: new(headA),
		State: store.PRReviewed, GHState: store.GHOpen, HeadChangedAt: quiet.Add(-time.Hour), ActivityAt: new(quiet), GHUpdatedAt: new(quiet),
		UpdatedAt: quiet, AuthorLogin: new("zhuravel"), AuthorType: new("User"), Identity: "rev-ann", BaseRef: new("master"),
		HeadRef: new("fix-totals")}
	sum := store.ReviewSummary{RunID: "r-review", ReviewID: 1, SHA: headA, URL: page + "#pullrequestreview-1", At: quiet,
		Counts: [4]int{0, 0, 1, 3}, Simplifications: 2, Event: "REQUEST_CHANGES", Verdict: store.VerdictBlocking}
	r.fixes.mu.Lock()
	r.fixes.looks[ref] = FixLook{FixCIPR: FixCIPR{Found: true, Repo: store.Repo{ID: 2, Owner: owner, Name: name, DefaultBranch: "master"},
		PR: pr, HasReview: true, Review: sum}, Stands: &sum}
	r.fixes.prs[ref] = r.fixes.looks[ref].fixPR()
	r.fixes.mu.Unlock()
	return r.work(w.ID)
}

// edit changes magnum's facts of ref.
func (r *seenRig) edit(ref PRRef, fn func(l *FixLook)) {
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	l := r.fixes.looks[ref]
	fn(&l)
	r.fixes.looks[ref] = l
	r.fixes.prs[ref] = l.fixPR()
}

// state puts the work of w in phase (cycle 1 of 5 unless set says another),
// with its loop's record as edit leaves it (nil: no record), a cycle of
// that loop that fixed magnum's review r-review, which the look's ledger
// tracks the PR long enough to count, and the look's verdict needs_you of
// headA, decided half an hour ago.
func (r *seenRig) state(w registry.PRWork, phase string, edit func(l *fixLoop), set ...func(u *registry.PRWorkUpdate)) registry.PRWork {
	r.t.Helper()
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, phase, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 1)
		u.Set("cap", 5)
		u.Set("head", headA)
	}); err != nil {
		r.t.Fatal(err)
	}
	for _, f := range set {
		if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", f); err != nil {
			r.t.Fatal(err)
		}
	}
	w = r.work(w.ID)
	if edit != nil {
		l := fixLoop{Work: w.ID, StartedAt: r.clock.Now().Add(-90 * time.Minute)}
		edit(&l)
		if err := r.e.writeLoop(w, l); err != nil {
			r.t.Fatal(err)
		}
		r.cycle(w, "r-review", l.StartedAt.Add(time.Minute))
		if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
			u.Ledger(fixwork.Ledger{Since: l.StartedAt.Add(-time.Hour)})
		}); err != nil {
			r.t.Fatal(err)
		}
		w = r.work(w.ID)
	}
	r.verdict(w, fixwork.OpenNeedsYou, headA, r.clock.Now().Add(-30*time.Minute))
	if w.ID == r.w.ID {
		r.w = w
	}
	return w
}

// cycle makes the record of w's cycles hold one cycle, which fixed magnum's
// review of run review at at and ended final.
func (r *seenRig) cycle(w registry.PRWork, review string, at time.Time) {
	r.t.Helper()
	rec := lookCycles{Seq: 1, Cycles: []lookCycle{{Seq: 1, Run: "fix-1", Cycle: 1, Review: review, At: at, Marked: true, End: cycleEndFinal}}}
	if err := saveCycles(r.e.cyclesPath(w), rec); err != nil {
		r.t.Fatal(err)
	}
}

// seenByHand is the reason of a verdict of the look's that a test wrote
// (seenRig.verdict): the look itself never says it.
const seenByHand = "as the test says"

// verdict writes the look's verdict of w (open.json) by hand: verdict of
// head, decided at at.
func (r *seenRig) verdict(w registry.PRWork, verdict, head string, at time.Time) {
	r.t.Helper()
	v := fixwork.OpenVerdict{Verdict: verdict, Why: seenByHand, Head: head, At: at, Since: at}
	if verdict == fixwork.OpenOff {
		v.Off = fixwork.OpenOffFixOff
	}
	b, err := json.Marshal(v)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(r.e.openPath(w)), 0o700)
	}
	if err == nil {
		err = fsx.WriteFileAtomic(r.e.openPath(w), b, 0o600)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// loopEndedAs is a loop record that ended as word.
func loopEndedAs(word string) func(l *fixLoop) { return func(l *fixLoop) { l.Ended = word } }

// heldForCall is a loop record that ended needing you for the author's
// call in the thread comment id starts.
func heldForCall(id int64, at time.Time) func(l *fixLoop) {
	return func(l *fixLoop) {
		l.Ended = causeNeedsYou
		l.NeedsYou = []string{fmt.Sprintf("%d P2 app/total.rb:6: not fixed. The author's call: keep the old total or round it", id)}
		l.Calls = map[string]time.Time{fmt.Sprint(id): at}
	}
}

// pass runs the seen notes' pass alone, as the tick calls it.
func (r *seenRig) pass() {
	r.t.Helper()
	r.e.seenNotes(r.ctx)
}

// passes runs the pass a minute apart, each after a poll of magnum's
// (polled), until two in a row post nothing: every note the PRs get.
func (r *seenRig) passes() {
	r.t.Helper()
	for quiet := 0; quiet < 2; {
		n := len(r.gh.posted())
		if n > 200 {
			r.t.Fatal("the passes never go quiet")
		}
		r.polled()
		r.pass()
		r.clock.Add(time.Minute)
		if quiet++; len(r.gh.posted()) != n {
			quiet = 0
		}
	}
}

// polled is magnum's poll reading the PRs' details from GitHub now (details).
// A row whose PR GitHub changed since the row's read takes GitHub's updatedAt
// and the activity the poll's reader tells, and is written now; a verdict of
// the look's that a test wrote by hand is decided the same again, as the look
// after such a poll does.
func (r *seenRig) polled() {
	r.t.Helper()
	r.fixes.mu.Lock()
	looks := maps.Clone(r.fixes.looks)
	r.fixes.mu.Unlock()
	rows, err := r.reg.PRWorkIn(r.ctx, allPRWorkPhases...)
	if err != nil {
		r.t.Fatal(err)
	}
	now := r.clock.Now()
	for ref, l := range looks {
		d := r.details(ref, l)
		if l.PR.GHUpdatedAt != nil && !d.UpdatedAt.After(*l.PR.GHUpdatedAt) {
			continue
		}
		r.edit(ref, func(l *FixLook) {
			l.PR.GHUpdatedAt, l.PR.ActivityAt, l.PR.UpdatedAt = new(d.UpdatedAt), new(d.ActivityAt), now
		})
		for _, w := range rows {
			if v, ok := readOpenFile(r.e.openPath(w)); ok && w.Repo == ref.Repo && w.Number == ref.Number && v.Why == seenByHand {
				r.verdict(w, v.Verdict, v.Head, now)
			}
		}
	}
}

// details is what magnum's poll reads of ref's PR, which magnum holds as l,
// from GitHub now: the poll's own reader (github.Client.Details) over the
// answer GitHub gives for the fake's threads. The first comments of the
// reviewing identity's threads are magnum's review, which the timeline
// lists; every other comment is a review of its own, as GitHub makes one of
// each reply, which the timeline does not list; the reader gets the last two
// reviews, and each account's latest one but the author's. GitHub's
// updatedAt is the time of the newest of them all.
func (r *seenRig) details(ref PRRef, l FixLook) github.PRDetails {
	r.t.Helper()
	type review struct {
		at   time.Time
		by   string // the account
		node map[string]any
	}
	actor := func(account string) map[string]any {
		if login, bot := strings.CutSuffix(account, "[bot]"); bot {
			return map[string]any{"login": login, "__typename": "Bot"}
		}
		return map[string]any{"login": account, "__typename": "User"}
	}
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
	pr, sum := l.PR, l.Review
	author := github.Account(store.Deref(pr.AuthorLogin), store.Deref(pr.AuthorType))
	reviewer := ""
	if id := r.cfg.IdentityByName(pr.Identity); id != nil {
		reviewer = id.Login
	}
	magnums := review{at: sum.At, by: reviewer}
	var roots []any
	var reviews []review
	r.gh.mu.Lock()
	for _, th := range r.gh.threads[ref.Number] {
		root := github.Account(th.Comments[0].AuthorLogin, th.Comments[0].AuthorType)
		for i, c := range th.Comments {
			by := github.Account(c.AuthorLogin, c.AuthorType)
			node := map[string]any{"body": c.Body, "replyTo": nil}
			if i > 0 {
				node["replyTo"] = map[string]any{"author": actor(root)}
			} else if l.HasReview && by == reviewer {
				roots = append(roots, node)
				continue
			}
			reviews = append(reviews, review{at: c.CreatedAt, by: by, node: map[string]any{"id": fmt.Sprintf("PRR_c%d", c.ID),
				"submittedAt": stamp(c.CreatedAt), "author": actor(by), "authorAssociation": "NONE", "comments": map[string]any{"nodes": []any{node}}}})
		}
	}
	r.gh.mu.Unlock()
	timeline := []any{}
	if l.HasReview {
		magnums.node = map[string]any{"id": fmt.Sprintf("PRR_%d", sum.ReviewID), "submittedAt": stamp(sum.At), "author": actor(reviewer),
			"authorAssociation": "NONE", "comments": map[string]any{"nodes": roots}}
		reviews = append(reviews, magnums)
		timeline = append(timeline, map[string]any{"__typename": "PullRequestReview", "id": magnums.node["id"], "submittedAt": stamp(sum.At),
			"author": actor(reviewer), "authorAssociation": "NONE"})
	}
	slices.SortStableFunc(reviews, func(a, b review) int { return a.at.Compare(b.at) })
	updated := store.Deref(pr.GHUpdatedAt)
	last, latest := []any{}, map[string]review{}
	for i, rv := range reviews {
		if rv.at.After(updated) {
			updated = rv.at
		}
		if i >= len(reviews)-2 {
			last = append(last, rv.node)
		}
		if rv.by != author {
			latest[rv.by] = rv
		}
	}
	latestNodes := []any{}
	for _, by := range slices.Sorted(maps.Keys(latest)) {
		latestNodes = append(latestNodes, map[string]any{"state": "COMMENTED", "submittedAt": stamp(latest[by].at), "author": actor(by),
			"commit": map[string]any{"oid": pr.HeadSHA}})
	}
	none := map[string]any{"nodes": []any{}}
	body, err := json.Marshal(map[string]any{"data": map[string]any{
		"rateLimit": map[string]any{"limit": 5000, "cost": 1, "remaining": 4990, "used": 10, "resetAt": stamp(r.clock.Now().Add(time.Hour))},
		"repository": map[string]any{fmt.Sprintf("p%d", ref.Number): map[string]any{
			"id": fmt.Sprintf("PR_%d", ref.Number), "number": ref.Number, "title": "t", "url": pr.URL, "author": actor(author),
			"authorAssociation": "MEMBER", "labels": map[string]any{"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}},
			"headRefName": store.Deref(pr.HeadRef), "baseRefName": store.Deref(pr.BaseRef), "isCrossRepository": false, "state": "OPEN",
			"merged": false, "mergedAt": nil, "closedAt": nil, "createdAt": stamp(pr.HeadChangedAt), "updatedAt": stamp(updated),
			"lastEditedAt": nil, "isDraft": false, "headRefOid": pr.HeadSHA, "baseRefOid": strings.Repeat("b0", 20), "additions": 1,
			"deletions": 1, "changedFiles": 1, "commits": map[string]any{"totalCount": 1}, "assignees": none, "reviewRequests": none,
			"latestReviews": map[string]any{"totalCount": len(latestNodes), "pageInfo": map[string]any{"hasNextPage": false}, "nodes": latestNodes},
			"timelineItems": none, "activity": map[string]any{"nodes": timeline}, "replies": map[string]any{"nodes": last},
			"headCommit": map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": pr.HeadSHA,
				"committedDate": stamp(pr.HeadChangedAt), "statusCheckRollup": nil}}}},
		}},
	}})
	if err != nil {
		r.t.Fatal(err)
	}
	owner, name, _ := strings.Cut(ref.Repo, "/")
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api", "graphql"}, Result: execx.Result{Stdout: body}}}}
	got, missing, err := (&github.Client{Run: run}).Details(r.ctx, owner, name, []int{ref.Number})
	if err != nil || len(missing) != 0 {
		r.t.Fatalf("the poll's read of %s#%d: missing %v, err %v", ref.Repo, ref.Number, missing, err)
	}
	return got[ref.Number]
}

// wantNoFix fails if anything of the fix lane moved: a fix queued or
// started, a fixer, a claim, or the work in another phase than phase.
func (r *seenRig) wantNoFix(phase string) {
	r.t.Helper()
	if w := r.work(r.w.ID); w.Phase != phase || w.Cycle != r.w.Cycle {
		r.t.Errorf("the PR's work is %s at cycle %d, want %s at cycle %d: a note starts nothing", w.Phase, w.Cycle, phase, r.w.Cycle)
	}
	var evs []registry.Event
	for _, kind := range []string{"fix.queued", "fix.start", "fix.claim", "autofix.open"} {
		evs = append(evs, r.events(0, kind)...)
	}
	if len(evs) > 0 {
		r.t.Errorf("%+v: a note starts no fix", evs)
	}
	if n := len(r.rt.fixerStarts()); n > 0 || r.copies.fixClaims() > 0 {
		r.t.Errorf("%d fixers started, %d claims: a note starts no fix", n, r.copies.fixClaims())
	}
}

// seenThread is a thread magnum's review 1 started on the app PR as rev-ann:
// one comment, id, whose body is heading and the lines after it.
func seenThread(id int64, heading string, more ...string) github.Thread {
	body := heading + "\n\nThe total is wrong when the cart holds a refund.\n\n" + strings.Join(append(more, ""), "\n")
	return github.Thread{ID: fmt.Sprintf("PRRT_%d", id), Path: "app/total.rb", Line: int(id % 100), OriginalLine: int(id % 100), DiffSide: "RIGHT",
		Comments: []github.ThreadComment{{ID: id, AuthorLogin: "rev-ann", AuthorType: "Bot", AuthorAssociation: "NONE",
			Body: strings.TrimSpace(body), URL: fmt.Sprintf("%s#discussion_r%d", appPage, id), CreatedAt: t0.Add(-2 * time.Hour), ReviewID: 1}}}
}

// seenAnswered is th with a reply by login (a "[bot]" login is an App's),
// made half an hour ago.
func seenAnswered(th github.Thread, login, body string) github.Thread {
	return seenAnsweredAt(th, login, body, t0.Add(-30*time.Minute))
}

// seenAnsweredAt is th with a reply by login made at at.
func seenAnsweredAt(th github.Thread, login, body string, at time.Time) github.Thread {
	typ := "User"
	if l, bot := strings.CutSuffix(login, "[bot]"); bot {
		login, typ = l, "Bot"
	}
	id := th.Comments[0].ID + 5000
	th.Comments = append(slices.Clone(th.Comments), github.ThreadComment{ID: id, AuthorLogin: login, AuthorType: typ, Body: body,
		URL: fmt.Sprintf("%s#discussion_r%d", appPage, id), CreatedAt: at})
	return th
}

// seenMarker ends every seen note of review id.
func seenMarker(review int64) string {
	return fmt.Sprintf("\n\n<!-- magnum:reply run=seen-%d kind=ack -->", review)
}

// notesOf are the notes posted so far by thread, without their marker; a
// post that is no seen note of review 1 as rev-ann, or a second one in a
// thread, fails the test.
func (r *seenRig) notesOf() map[int64]string {
	r.t.Helper()
	out := map[int64]string{}
	for _, p := range r.gh.posted() {
		text, ok := strings.CutSuffix(p.body, seenMarker(1))
		switch {
		case p.identity != "rev-ann":
			r.t.Errorf("the note in thread %d went out as %q, want the PR's reviewing identity rev-ann", p.thread, p.identity)
		case !ok:
			r.t.Errorf("the note in thread %d does not end with review 1's ack marker:\n%s", p.thread, p.body)
		case postreview.IsFixReply(p.body):
			r.t.Errorf("the note in thread %d carries the fix marker: it would answer the finding", p.thread)
		}
		if _, twice := out[p.thread]; twice {
			r.t.Errorf("thread %d got a second note", p.thread)
		}
		out[p.thread] = text
	}
	return out
}

// wantNotes fails unless the notes posted so far are want, by thread.
func (r *seenRig) wantNotes(want map[int64]string) {
	r.t.Helper()
	got := r.notesOf()
	for id, w := range want {
		if got[id] != w {
			r.t.Errorf("the note in thread %d:\n got %q\nwant %q", id, got[id], w)
		}
	}
	for id, g := range got {
		if _, ok := want[id]; !ok {
			r.t.Errorf("thread %d got a note it must not get: %q", id, g)
		}
	}
}

// count is how many notes the PR number got so far.
func (r *seenRig) count(number int) int {
	n := 0
	for _, p := range r.gh.posted() {
		if p.number == number {
			n++
		}
	}
	return n
}

// The spec's first case, through whole ticks: the lane's look runs before
// the notes at each one. A loop held for the author's call leaves five
// optional findings without a word: each gets its note, the call its own,
// one a tick, and nothing of the fix lane moves, then or over the later
// ticks in which the look reads the threads that hold the notes.
func TestAStoppedLoopNotesEveryUnansweredThreadOnce(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, heldForCall(106, r.clock.Now().Add(-30*time.Minute)))
	r.gh.set(7,
		seenThread(101, seenHeadP3),
		seenThread(102, "**[P3] The retry logs twice (optional, no reply needed)**"),
		seenThread(103, seenHeadFallout),
		seenThread(104, seenHeadSimplify),
		seenThread(105, seenHeadSimplify),
		seenThread(106, seenHeadP2, seenAuthorsCall))

	for range 9 {
		before := len(r.gh.posted())
		r.polled()
		r.tick()
		if n := len(r.gh.posted()) - before; n > 1 {
			t.Fatalf("one tick posted %d notes on the PR, want one at most: two would fill the two reviews magnum's poll reads", n)
		}
		r.wantNoFix(registry.PRWorkHeld)
		r.clock.Add(time.Minute)
	}

	r.wantNotes(map[int64]string{
		101: noteOptional + whyDecision,
		102: noteOptional + whyDecision,
		103: noteOptional + whyDecision,
		104: noteOptional + whyDecision,
		105: noteOptional + whyDecision,
		106: noteCall,
	})
	for _, p := range r.gh.posted() {
		t.Logf("thread %d, as %s:\n%s", p.thread, p.identity, p.body)
	}
	for id := int64(101); id <= 106; id++ {
		th := r.gh.thread(t, 7, id)
		if len(th.Comments) != 2 {
			t.Fatalf("thread %d holds %d comments, want the finding and its note", id, len(th.Comments))
		}
		note := th.Comments[1]
		if a := github.Account(note.AuthorLogin, note.AuthorType); a != "rev-ann[bot]" {
			t.Errorf("thread %d: the note is by %q, want the reviewing identity rev-ann[bot]", id, a)
		}
		if _, kind, ok := postreview.ParseReplyMarker(note.Body); !ok || kind != postreview.ReplyAck {
			t.Errorf("thread %d: the note's kind is %q (marked %v), want ack", id, kind, ok)
		}
	}
	evs := r.events(r.w.TaskID, "fix.seen_notes")
	if len(evs) != 6 {
		t.Errorf("%d events of the notes, want one a note: %+v", len(evs), evs)
	}
	for _, ev := range evs {
		if !strings.Contains(ev.Text, "example/app#7") || !strings.Contains(ev.Text, "rev-ann") {
			t.Errorf("the notes' event %q, want it to name the PR and the identity", ev.Text)
		}
	}

	// Magnum's poll records the notes, so its row of the PR moves and the
	// look reads the threads that hold them: its verdict stays what it was,
	// and over these ticks nothing of the fix lane moves either.
	before, ok := readOpenFile(r.e.openPath(r.w))
	if !ok || before.Why == seenByHand {
		t.Fatalf("the look left no verdict of its own: %+v", before)
	}
	reads := r.gh.pollReads()
	r.edit(appPR, func(l *FixLook) {
		now := r.clock.Now()
		l.PR.GHUpdatedAt, l.PR.ActivityAt, l.PR.UpdatedAt = new(now), new(now), now
	})
	for range 4 {
		r.fixTick()
		r.wantNoFix(registry.PRWorkHeld)
		r.clock.Add(10 * time.Minute)
	}
	if r.gh.pollReads() == reads {
		t.Error("the look read no thread after the PR changed: the ticks did not show it the notes")
	}
	after, ok := readOpenFile(r.e.openPath(r.w))
	t.Logf("the look's verdict before the notes: %s (%s), %d open; over them: %s (%s), %d open", before.Verdict, before.Why, before.Open,
		after.Verdict, after.Why, after.Open)
	if !ok || after.Verdict != before.Verdict || after.Open != before.Open || len(after.Needs) != len(before.Needs) {
		t.Errorf("the look's verdict over the threads that hold the notes: %+v (%v), want what it said before them: %+v", after, ok, before)
	}

	// The ticks of a new daemon post nothing, and the pass alone reads no
	// thread: the record says the review's threads have their notes.
	r.restart()
	for range 3 {
		r.tick()
		r.clock.Add(time.Minute)
	}
	if n := len(r.gh.posted()); n != 6 {
		t.Fatalf("%d notes after the later ticks and a new daemon, want the same 6", n)
	}
	reads = r.gh.threadReads()
	for range 3 {
		r.pass()
		r.clock.Add(time.Hour)
	}
	if got := r.gh.threadReads(); got != reads {
		t.Errorf("the later passes read the threads %d times more, want none: the record saves the read", got-reads)
	}

	// Without the record the threads themselves say it: each holds a reply.
	if err := os.Remove(filepath.Join(r.e.workDir(r.w), "seen-notes.json")); err != nil {
		t.Fatal(err)
	}
	r.passes()
	if n := len(r.gh.posted()); n != 6 {
		t.Fatalf("%d notes once the record is gone, want the same 6: a thread that holds a reply gets no note", n)
	}
	r.wantNoFix(registry.PRWorkHeld)
}

// A seen note is no activity (github.PRDetails.ActivityAt leaves it out). On
// a PR the look calls idle, magnum's poll of a note leaves the PR's last
// activity where it was, so the look's settle does not begin again. Through
// whole ticks a poll interval apart, the lane's look before the notes at
// each one, and magnum's poll before each tick through the poll's own
// reader (polled): a loop that ended clean left four optional calls to the
// author, which nobody answered. The look says idle at every tick, the
// notes go out one a tick, and nothing of the fix lane moves. Counted as
// activity, a note made the next look say "settling" for settle_quiet: the
// next note waited that long, and so did a CI fix's start.
func TestTheNotesLeaveAnIdlePRIdle(t *testing.T) {
	r := newSeenRig(t)
	calls := []int64{1701, 1702, 1703, 1704}
	var threads []github.Thread
	want := map[int64]string{}
	r.state(r.w, registry.PRWorkIdle, func(l *fixLoop) {
		l.Ended = "done"
		for _, id := range calls {
			l.Optional = append(l.Optional, fixwork.OptionalCall{Thread: id, URL: fmt.Sprintf("%s#discussion_r%d", appPage, id),
				At: r.clock.Now().Add(-30 * time.Minute)})
			threads = append(threads, seenThread(id, seenHeadP3, seenAuthorsCall))
			want[id] = noteOptionalCall
		}
	})
	r.gh.set(7, threads...)
	r.edit(appPR, func(l *FixLook) { // magnum's review: four optional P3s, nothing that blocks
		sum := *l.Stands
		sum.Counts, sum.Simplifications, sum.Event, sum.Verdict = [4]int{0, 0, 0, len(calls)}, 0, "COMMENT", store.VerdictNonBlocking
		l.Stands, l.Review = &sum, sum
	})
	if err := os.Remove(r.e.openPath(r.w)); err != nil { // the look decides by itself
		t.Fatal(err)
	}
	if quiet := r.cfg.Pipeline.SettleQuiet.Duration; quiet <= 2*r.poll() {
		t.Fatalf("settle_quiet is %s and a poll interval %s: a settle the notes began would not show", quiet, r.poll())
	}

	activity := *r.fixes.looks[appPR].PR.ActivityAt
	for tick := 1; tick <= len(calls)+4; tick++ {
		r.polled()
		r.tick()
		v, ok := readOpenFile(r.e.openPath(r.w))
		if !ok || v.Verdict != fixwork.OpenIdle || v.Why == seenByHand {
			t.Fatalf("tick %d, after %d notes: the look's verdict is %s (%s, %v), want its own idle at every tick: a note is no activity",
				tick, len(r.gh.posted()), v.Verdict, v.Why, ok)
		}
		// The first tick sees the work at rest; each one after it posts a note.
		if got, want := len(r.gh.posted()), min(tick-1, len(calls)); got != want {
			t.Fatalf("tick %d: %d notes so far, want %d: one a poll interval", tick, got, want)
		}
		r.wantNoFix(registry.PRWorkIdle)
		r.clock.Add(r.poll())
	}
	r.wantNotes(want)
	pr := r.fixes.looks[appPR].PR
	if !pr.ActivityAt.Equal(activity) {
		t.Errorf("the PR's last activity in magnum's row moved from %s to %s over the notes, want it to stay", activity, *pr.ActivityAt)
	}
	if last := r.gh.thread(t, 7, calls[len(calls)-1]).Comments[1].CreatedAt; !pr.GHUpdatedAt.Equal(last) {
		t.Errorf("GitHub's updatedAt in magnum's row is %s, want the last note's %s: the poll read the notes", *pr.GHUpdatedAt, last)
	}
	v, _ := readOpenFile(r.e.openPath(r.w))
	t.Logf("the look's verdict over the notes: %s (%s)", v.Verdict, v.Why)
}

// The look reads a thread that holds a seen note as it reads the thread
// without one: the same verdict, open items and needs, and the same fix
// lane afterwards. The review is too young for the pass to post notes of
// its own in these ticks.
func TestTheLookReadsASeenNoteAsNoAnswer(t *testing.T) {
	type outcome struct {
		verdict fixwork.OpenVerdict
		phase   string
		fixers  int
		queued  int
	}
	look := func(t *testing.T, noted bool) outcome {
		t.Helper()
		r := newSeenRig(t)
		r.state(r.w, registry.PRWorkIdle, loopEndedAs("done"))
		if err := os.Remove(r.e.openPath(r.w)); err != nil { // the look decides by itself
			t.Fatal(err)
		}
		r.edit(appPR, func(l *FixLook) { l.Stands.At = r.clock.Now().Add(-5 * time.Minute) })
		p3, p2 := seenThread(1601, seenHeadP3), seenThread(1602, seenHeadP2)
		if noted {
			p3 = seenAnswered(p3, "rev-ann[bot]", noteOptional+whyEnded+seenMarker(1))
			p2 = seenAnswered(p2, "rev-ann[bot]", noteOpen+whyEnded+seenMarker(1))
		}
		r.gh.set(7, p3, p2)
		r.fixTick()
		r.clock.Add(time.Minute)
		r.fixTick()
		if n := len(r.gh.posted()); n != 0 {
			t.Fatalf("the pass posted %d notes of a review five minutes old", n)
		}
		if r.gh.pollReads() == 0 {
			t.Fatal("the look read no thread")
		}
		v, ok := readOpenFile(r.e.openPath(r.w))
		if !ok {
			t.Fatal("the look left no verdict")
		}
		return outcome{verdict: v, phase: r.work(r.w.ID).Phase, fixers: len(r.rt.fixerStarts()), queued: len(r.events(0, "fix.queued"))}
	}
	with, without := look(t, true), look(t, false)
	t.Logf("the look's verdict over the threads that hold notes: %s (%s), %d open", with.verdict.Verdict, with.verdict.Why, with.verdict.Open)
	if with.verdict.Verdict != without.verdict.Verdict || with.verdict.Open != without.verdict.Open ||
		len(with.verdict.Needs) != len(without.verdict.Needs) {
		t.Errorf("the look's verdict over the threads that hold notes: %+v\nwithout the notes: %+v\nwant the same: a note answers no finding",
			with.verdict, without.verdict)
	}
	if with.phase != without.phase || with.fixers != without.fixers || with.queued != without.queued {
		t.Errorf("with the notes the work is %s, %d fixers, %d fixes queued; without them %s, %d, %d: a note starts and stops nothing",
			with.phase, with.fixers, with.queued, without.phase, without.fixers, without.queued)
	}
}

func TestANoteSaysTheLoopsState(t *testing.T) {
	const (
		p3, fallout, simplify, p2 = int64(201), int64(202), int64(203), int64(204)
	)
	all := func() []github.Thread {
		return []github.Thread{seenThread(p3, seenHeadP3), seenThread(fallout, seenHeadFallout), seenThread(simplify, seenHeadSimplify), seenThread(p2, seenHeadP2)}
	}
	every := func(reason string) map[int64]string {
		return map[int64]string{p3: noteOptional + reason, fallout: noteOptional + reason, simplify: noteOptional + reason, p2: noteOpen + reason}
	}
	off := func(u *registry.PRWorkUpdate) {
		u.FixOff(&fixwork.FixOff{Since: t0.Add(-20 * time.Minute), By: "magnum fix --off"})
	}
	for _, tc := range []struct {
		name    string
		phase   string
		loop    func(l *fixLoop)
		set     func(u *registry.PRWorkUpdate)
		verdict string // the look's ("": needs_you)
		threads []github.Thread
		want    map[int64]string
	}{
		{name: "held for the author's decision", phase: registry.PRWorkHeld, loop: heldForCall(290, t0.Add(-30*time.Minute)),
			threads: append(all(), seenAnswered(seenThread(290, seenHeadP2, seenAuthorsCall), "zhuravel", "Keep the old total.")), want: every(whyDecision)},
		{name: "the cap reached", phase: registry.PRWorkHeld, loop: loopEndedAs(causeCapped),
			set: func(u *registry.PRWorkUpdate) { u.Set("cycle", 5) }, threads: all(), want: every(whyCap5)},
		{name: "a cap of one cycle", phase: registry.PRWorkHeld, loop: loopEndedAs(causeCapped),
			set: func(u *registry.PRWorkUpdate) { u.Set("cap", 1) }, threads: []github.Thread{seenThread(p2, seenHeadP2)},
			want: map[int64]string{p2: noteOpen + " Not worked on now: the loop stopped at its limit of 1 cycle."}},
		{name: "aborted", phase: registry.PRWorkIdle, loop: loopEndedAs("stopped"), threads: all(), want: every(whyAborted)},
		{name: "off", phase: registry.PRWorkIdle, loop: loopEndedAs("ended"), set: off, verdict: fixwork.OpenOff, threads: all(), want: every(whyOff)},
		{name: "off with no loop", phase: registry.PRWorkIdle, set: off, verdict: fixwork.OpenOff, threads: all(), want: every(whyOff)},
		{name: "off, held with no end recorded", phase: registry.PRWorkHeld, loop: func(*fixLoop) {}, set: off, verdict: fixwork.OpenOff,
			threads: all(), want: every(whyOff)},
		{name: "failed", phase: registry.PRWorkHeld, loop: loopEndedAs(causeFailed), threads: all(), want: every(whyFailed)},
		{name: "ended clean", phase: registry.PRWorkIdle, loop: loopEndedAs("done"), verdict: fixwork.OpenIdle, threads: all(), want: map[int64]string{
			p3: noteOptional + whyEnded, fallout: noteOptional + whyFallout, simplify: noteOptional + whyEnded, p2: noteOpen + whyEnded}},
		{name: "ended", phase: registry.PRWorkIdle, loop: loopEndedAs("ended"), verdict: fixwork.OpenIdle, threads: all(), want: map[int64]string{
			p3: noteOptional + whyEnded, fallout: noteOptional + whyFallout, simplify: noteOptional + whyEnded, p2: noteOpen + whyEnded}},
		{name: "a fallout finding that blocks is no polish", phase: registry.PRWorkIdle, loop: loopEndedAs("done"),
			threads: []github.Thread{seenThread(p2, "**[P2] The refund is counted twice (in the fix for Wrong total)**")},
			want:    map[int64]string{p2: noteOpen + whyEnded}},
		{name: "P0 and P1 read as P2 does", phase: registry.PRWorkHeld, loop: loopEndedAs(causeFailed),
			threads: []github.Thread{seenThread(p3, "**[P0] Every order is charged twice**"), seenThread(p2, "**[P1] The total is negative (missed earlier)**")},
			want:    map[int64]string{p3: noteOpen + whyFailed, p2: noteOpen + whyFailed}},
		{name: "the author's call", phase: registry.PRWorkHeld, loop: heldForCall(p2, t0.Add(-30*time.Minute)),
			threads: []github.Thread{seenThread(p3, seenHeadP3), seenThread(p2, seenHeadP2, seenAuthorsCall)},
			want:    map[int64]string{p3: noteOptional + whyDecision, p2: noteCall}},
		{name: "an optional call", phase: registry.PRWorkIdle, loop: func(l *fixLoop) {
			l.Ended = "done"
			l.Optional = []fixwork.OptionalCall{{Thread: p3, URL: fmt.Sprintf("%s#discussion_r%d", appPage, p3), At: t0.Add(-30 * time.Minute)}}
		}, threads: []github.Thread{seenThread(p3, seenHeadP3, seenAuthorsCall), seenThread(simplify, seenHeadSimplify)},
			want: map[int64]string{p3: noteOptionalCall, simplify: noteOptional + whyEnded}},
		{name: "an author's call no loop recorded", phase: registry.PRWorkIdle, loop: loopEndedAs("done"),
			threads: []github.Thread{seenThread(p2, seenHeadP2, seenAuthorsCall), seenThread(p3, seenHeadP3, seenAuthorsCall)},
			want:    map[int64]string{p2: noteOpen + whyEnded, p3: noteOptional + whyEnded}},
		{name: "a call that is not the author's choice", phase: registry.PRWorkHeld, loop: func(l *fixLoop) {
			l.Ended = causeNeedsYou
			l.NeedsYou = []string{fmt.Sprintf("%d P2 app/total.rb:4: not fixed. The fix needs the billing team's answer", p2)}
			l.Calls = map[string]time.Time{fmt.Sprint(p2): t0.Add(-30 * time.Minute)}
		}, threads: []github.Thread{seenThread(p2, seenHeadP2), seenThread(p3, seenHeadP3)},
			want: map[int64]string{p2: noteOpen, p3: noteOptional + whyDecision}},
		{name: "held for you with no call in a thread", phase: registry.PRWorkHeld, loop: loopEndedAs(causeNeedsYou), threads: all(), want: every("")},
		{name: "no loop ran", phase: registry.PRWorkIdle, verdict: fixwork.OpenIdle, threads: all(), want: every("")},
		{name: "a heading that names no kind", phase: registry.PRWorkIdle, loop: loopEndedAs("done"),
			threads: []github.Thread{seenThread(p3, "A remark with no heading"), seenThread(p2, seenHeadP2)}, want: map[int64]string{p2: noteOpen + whyEnded}},
		{name: "an old optional simplification heading", phase: registry.PRWorkIdle, loop: loopEndedAs("done"),
			threads: []github.Thread{seenThread(simplify, "**Simplification** (optional, no reply needed)")},
			want:    map[int64]string{simplify: noteOptional + whyEnded}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			var set []func(u *registry.PRWorkUpdate)
			if tc.set != nil {
				set = append(set, tc.set)
			}
			r.state(r.w, tc.phase, tc.loop, set...)
			if tc.verdict != "" {
				r.verdict(r.w, tc.verdict, headA, r.clock.Now().Add(-30*time.Minute))
			}
			r.gh.set(7, tc.threads...)
			r.passes()
			r.wantNotes(tc.want)
			r.passes()
			r.wantNotes(tc.want)
		})
	}
}

// The sentence that says why nobody works on a finding is read from a loop
// that saw magnum's standing review: one of its cycles fixed that review,
// or it pushed the head the review stands at. A record of an older head
// (the loop ended or was stopped there, then you pushed and magnum reviewed
// the new head) says nothing of this review: its threads get the lead
// alone, and none while the look has not decided on the new review.
func TestALoopRecordOlderThanTheReviewGivesNoReason(t *testing.T) {
	const p3, p2 = int64(251), int64(252)
	threads := func() []github.Thread { return []github.Thread{seenThread(p3, seenHeadP3), seenThread(p2, seenHeadP2)} }
	lead := map[int64]string{p3: noteOptional, p2: noteOpen}
	for _, tc := range []struct {
		name    string
		phase   string
		loop    func(l *fixLoop)
		pushed  string // a head the loop pushed ("": none)
		verdict string
		want    map[int64]string
	}{
		{name: "a loop that ended on an older head", phase: registry.PRWorkIdle, loop: loopEndedAs("done"), verdict: fixwork.OpenIdle, want: lead},
		{name: "a loop the author stopped on an older head", phase: registry.PRWorkIdle, loop: loopEndedAs("stopped"), verdict: fixwork.OpenNeedsYou, want: lead},
		{name: "a loop held at its cap on an older head", phase: registry.PRWorkHeld, loop: loopEndedAs(causeCapped), verdict: fixwork.OpenNeedsYou, want: lead},
		{name: "the look has not decided on the new review", phase: registry.PRWorkIdle, loop: loopEndedAs("done"), verdict: fixwork.OpenWaits, want: nil},
		{name: "the look starts a loop on the new review", phase: registry.PRWorkIdle, loop: loopEndedAs("stopped"), verdict: fixwork.OpenFixing, want: nil},
		{name: "a loop that pushed the head the review stands at", phase: registry.PRWorkIdle, loop: loopEndedAs("done"), pushed: headA,
			verdict: fixwork.OpenIdle, want: map[int64]string{p3: noteOptional + whyEnded, p2: noteOpen + whyEnded}},
		{name: "a loop that pushed another head", phase: registry.PRWorkIdle, loop: loopEndedAs("done"), pushed: headB, verdict: fixwork.OpenIdle, want: lead},
		{name: "a merge of the parent alone that pushed the head", phase: registry.PRWorkIdle, loop: func(l *fixLoop) {
			l.Ended, l.Mode = "done", FixModeMerge
		}, pushed: headA, verdict: fixwork.OpenIdle, want: lead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			w := r.state(r.w, tc.phase, tc.loop)
			r.cycle(w, "r-older", r.clock.Now().Add(-89*time.Minute)) // the loop's cycle fixed magnum's review of the head before
			if tc.pushed != "" {
				push := []fixwork.CIPush{{Head: tc.pushed, At: r.clock.Now().Add(-80 * time.Minute)}}
				if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Pushed(push) }); err != nil {
					t.Fatal(err)
				}
			}
			r.verdict(w, tc.verdict, headA, r.clock.Now().Add(-30*time.Minute))
			r.gh.set(7, threads()...)
			r.passes()
			r.wantNotes(tc.want)
		})
	}
}

// A note goes out only once the look has decided on the standing review and
// starts nothing on it: its verdict is of this head, newer than the review
// and than magnum's row of the PR, and says needs_you, idle or off. A
// verdict that waits or fixes means a loop will answer the threads, and a
// note is activity on the PR, which would restart the look's settle.
func TestANoteWaitsForTheLooksVerdictOnTheStandingReview(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *seenRig)
		want bool
	}{
		{name: "needs you", edit: func(r *seenRig) {}, want: true},
		{name: "idle", edit: func(r *seenRig) { r.verdict(r.w, fixwork.OpenIdle, headA, r.clock.Now().Add(-30*time.Minute)) }, want: true},
		{name: "no verdict", edit: func(r *seenRig) {
			if err := os.Remove(r.e.openPath(r.w)); err != nil {
				r.t.Fatal(err)
			}
		}},
		{name: "waits", edit: func(r *seenRig) { r.verdict(r.w, fixwork.OpenWaits, headA, r.clock.Now().Add(-30*time.Minute)) }},
		{name: "fixing", edit: func(r *seenRig) { r.verdict(r.w, fixwork.OpenFixing, headA, r.clock.Now().Add(-30*time.Minute)) }},
		{name: "unknown", edit: func(r *seenRig) { r.verdict(r.w, fixwork.OpenUnknown, headA, r.clock.Now().Add(-30*time.Minute)) }},
		{name: "a verdict of another head", edit: func(r *seenRig) {
			r.verdict(r.w, fixwork.OpenNeedsYou, headB, r.clock.Now().Add(-30*time.Minute))
		}},
		{name: "a verdict older than the review", edit: func(r *seenRig) {
			r.verdict(r.w, fixwork.OpenNeedsYou, headA, r.clock.Now().Add(-3*time.Hour))
			r.edit(appPR, func(l *FixLook) { l.PR.UpdatedAt = r.clock.Now().Add(-4 * time.Hour) })
		}},
		{name: "a verdict older than magnum's row of the PR", edit: func(r *seenRig) {
			r.edit(appPR, func(l *FixLook) { l.PR.UpdatedAt = r.clock.Now().Add(-20 * time.Minute) })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
			r.gh.set(7, seenThread(261, seenHeadP2))
			tc.edit(r)
			r.passes()
			if !tc.want {
				r.wantNotes(nil)
				if n := r.gh.threadReads(); n != 0 {
					t.Errorf("the pass read the threads %d times with no verdict to post under, want none", n)
				}
				return
			}
			r.wantNotes(map[int64]string{261: noteOpen + whyFailed})
		})
	}
}

// While a loop is at work nothing gets a note, the call its record names
// neither: the look's verdict is fixing, and the fixer's own replies go out
// in those ticks. A queued fix is at work too, also under a pause.
func TestALoopAtWorkGetsNoNote(t *testing.T) {
	threads := func() []github.Thread {
		return []github.Thread{seenThread(401, seenHeadP3), seenThread(402, seenHeadSimplify), seenThread(403, seenHeadP2), seenThread(404, seenHeadP2, seenAuthorsCall)}
	}
	for _, tc := range []struct {
		name   string
		phase  string
		cycle  int
		paused time.Duration
	}{
		{name: "fixing", phase: registry.PRWorkFixing},
		{name: "local review", phase: registry.PRWorkLocalReview},
		{name: "pushing", phase: registry.PRWorkPushing},
		{name: "reviewing", phase: registry.PRWorkReviewing},
		{name: "queued", phase: registry.PRWorkQueued},
		{name: "a next cycle queued under a pause of an hour", phase: registry.PRWorkQueued, cycle: 2, paused: time.Hour},
		{name: "held with no end recorded", phase: registry.PRWorkHeld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			cycle := func(u *registry.PRWorkUpdate) { u.Set("cycle", max(tc.cycle, 1)) }
			r.state(r.w, tc.phase, func(l *fixLoop) {
				l.NeedsYou = []string{"404 P2 app/total.rb:4: not fixed. The author's call: keep the old total or round it"}
				l.CallsAt = map[string]time.Time{"404": r.clock.Now().Add(-20 * time.Minute)}
			}, cycle)
			if tc.paused > 0 {
				r.e.ctl.pause.Store(&Pause{Generation: 1, Since: r.clock.Now().Add(-tc.paused)})
			}
			r.gh.set(7, threads()...)
			r.passes()
			r.wantNotes(nil)
			if n := r.gh.threadReads(); n != 0 {
				t.Errorf("the pass read the threads %d times for a loop at work, want none", n)
			}
		})
	}
}

// The loop's end gives its threads their notes: the call the record named
// while it worked, and the others.
func TestTheThreadsOfALoopThatStopsGetTheirNotesThen(t *testing.T) {
	r := newSeenRig(t)
	call := heldForCall(504, r.clock.Now().Add(-20*time.Minute))
	r.state(r.w, registry.PRWorkFixing, func(l *fixLoop) { call(l); l.Ended = "" })
	r.gh.set(7, seenThread(501, seenHeadP3), seenThread(504, seenHeadP2, seenAuthorsCall))
	r.passes()
	r.wantNotes(nil)

	r.state(r.w, registry.PRWorkHeld, call)
	r.passes()
	r.wantNotes(map[int64]string{504: noteCall, 501: noteOptional + whyDecision})
}

// The pass never posts in the tick in which the lane brought the work to
// rest (its fixer's replies of that turn may be seconds old): the first
// pass that sees a rest posts nothing, and the next one does. A rest that
// changes (another end, a later turn's) is seen first again.
func TestNoNoteGoesOutInTheTickTheLaneBroughtTheWorkToRest(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(511, seenHeadP2), seenThread(512, seenHeadP3))

	r.pass()
	r.wantNotes(nil)
	if n := r.gh.threadReads(); n != 0 {
		t.Errorf("the pass that first saw the work at rest read the threads %d times, want none", n)
	}
	r.clock.Add(time.Minute)
	r.pass()
	r.wantNotes(map[int64]string{511: noteOpen + whyFailed})

	// The loop ran again and ended otherwise: its rest is a new one.
	r.clock.Add(time.Minute)
	r.state(r.w, registry.PRWorkIdle, func(l *fixLoop) {
		l.Ended = "done"
		l.Spans = []loopSpan{{From: r.clock.Now().Add(-40 * time.Minute), To: r.clock.Now().Add(-10 * time.Minute)}}
	})
	r.polled()
	r.pass()
	r.wantNotes(map[int64]string{511: noteOpen + whyFailed})
	r.clock.Add(time.Minute)
	r.pass()
	r.wantNotes(map[int64]string{511: noteOpen + whyFailed, 512: noteOptional + whyEnded})
}

// Magnum's poll reads a PR's two newest reviews, and a note is a review of
// its own. So no note goes out while something on the PR may be newer than
// what magnum's last poll read: its row of the PR changed within the last
// poll, the PR's fixer worked within it, or a thread holds a comment newer
// than it (a reply the registry does not show yet).
func TestANoteWaitsUntilMagnumPolledPastTheLastWordOnThePR(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *seenRig, at time.Time)
	}{
		{name: "GitHub's updatedAt in magnum's row", edit: func(r *seenRig, at time.Time) {
			r.edit(appPR, func(l *FixLook) { l.PR.GHUpdatedAt = new(at) })
		}},
		{name: "the PR's activity in magnum's row", edit: func(r *seenRig, at time.Time) {
			r.edit(appPR, func(l *FixLook) { l.PR.ActivityAt = new(at) })
		}},
		{name: "the head's move in magnum's row", edit: func(r *seenRig, at time.Time) {
			r.edit(appPR, func(l *FixLook) { l.PR.HeadChangedAt = at })
		}},
		{name: "the fixer's last work", edit: func(r *seenRig, at time.Time) {
			r.state(r.w, registry.PRWorkHeld, func(l *fixLoop) {
				l.Ended = causeFailed
				l.Spans = []loopSpan{{From: at.Add(-20 * time.Minute), To: at}}
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
			r.gh.set(7, seenThread(521, seenHeadP2))
			last := r.clock.Now().Add(-10 * time.Second) // the last word on the PR
			tc.edit(r, last)
			r.pass() // sees the work at rest
			r.pass()
			r.clock.Add(r.poll() - 11*time.Second) // magnum's last poll answered a second short of a whole interval after it
			r.pass()
			r.wantNotes(nil)
			if n := r.gh.threadReads(); n != 0 {
				t.Errorf("the pass read the threads %d times before magnum polled past the PR's last change, want none", n)
			}
			r.clock.Add(time.Second)
			r.pass()
			r.wantNotes(map[int64]string{521: noteOpen + whyFailed})
		})
	}

	// A reply magnum's row does not show yet: the pass's own read finds it,
	// posts nothing, and looks again ten minutes later.
	t.Run("a reply in a thread that magnum has not polled yet", func(t *testing.T) {
		r := newSeenRig(t)
		r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
		r.gh.set(7, seenThread(531, seenHeadP2),
			seenAnsweredAt(seenThread(532, seenHeadP2), "zhuravel", "This one is wrong: the total is frozen.", r.clock.Now().Add(-5*time.Second)))
		r.pass() // sees the work at rest
		r.pass()
		r.wantNotes(nil)
		reads := r.gh.threadReads()
		if reads == 0 {
			t.Fatal("the pass read no thread")
		}
		r.clock.Add(9 * time.Minute)
		r.pass()
		if got := r.gh.threadReads(); got != reads || len(r.gh.posted()) != 0 {
			t.Fatalf("nine minutes later the pass read the threads %d times more and posted %d notes, want it to wait", got-reads, len(r.gh.posted()))
		}
		r.clock.Add(time.Minute)
		r.polled() // magnum's row shows the reply by now
		r.pass()
		r.wantNotes(map[int64]string{531: noteOpen + whyFailed})
	})
}

// A PR gets one note between two polls of magnum's: a person's reply that
// lands beside it stays one of the two reviews the poll reads. The next
// note waits until magnum polled a whole interval past the last one, and
// costs no read before.
func TestAPRGetsOneNoteBetweenTwoPolls(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(541, seenHeadP2), seenThread(542, seenHeadP3), seenThread(543, seenHeadSimplify))
	radar := func(at time.Time) { // magnum's last good poll of the watch
		r.fixes.mu.Lock()
		defer r.fixes.mu.Unlock()
		r.fixes.polls = map[string]engine.WatchPoll{"example": {LastOK: at}}
	}
	radar(r.clock.Now())
	r.pass() // sees the work at rest
	r.pass()
	if n := len(r.gh.posted()); n != 1 {
		t.Fatalf("the pass posted %d notes on a PR with three threads, want one", n)
	}
	posted := r.clock.Now()

	reads := r.gh.threadReads()
	for _, wait := range []time.Duration{0, 10 * time.Second, r.poll() - 11*time.Second} { // up to a second short of the interval
		r.clock.Add(wait)
		radar(r.clock.Now())
		r.polled()
		r.pass()
	}
	if n := len(r.gh.posted()); n != 1 {
		t.Fatalf("%d notes before magnum polled a whole interval past the first, want that one alone", n)
	}
	if got := r.gh.threadReads(); got != reads {
		t.Errorf("the passes that waited for magnum's poll read the threads %d times, want none", got-reads)
	}

	// A poll that answered a whole interval after the note has read it.
	r.clock.Add(time.Second)
	radar(posted.Add(r.poll()))
	r.pass()
	if n := len(r.gh.posted()); n != 2 {
		t.Fatalf("%d notes once magnum polled a whole interval past the first, want the second", n)
	}
	r.fixes.mu.Lock()
	r.fixes.polls = nil // magnum polls well from here on
	r.fixes.mu.Unlock()
	r.passes()
	r.wantNotes(map[int64]string{541: noteOpen + whyFailed, 542: noteOptional + whyFailed, 543: noteOptional + whyFailed})
}

// With the review daemon down or its poll behind, magnum's row of the PR
// may not show what happened on GitHub: no note, and no read (the look's
// own check, pollBehind).
func TestNoNoteGoesOutWhileMagnumsPollIsBehind(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *seenRig)
	}{
		{name: "no poll recorded", edit: func(r *seenRig) { r.fixes.polls = map[string]engine.WatchPoll{} }},
		{name: "the last good poll is five intervals old", edit: func(r *seenRig) {
			r.fixes.polls = map[string]engine.WatchPoll{"example": {LastOK: r.clock.Now().Add(-5 * r.poll())}}
		}},
		{name: "two polls in a row failed", edit: func(r *seenRig) {
			r.fixes.polls = map[string]engine.WatchPoll{"example": {LastOK: r.clock.Now(), Failures: 2, FailingSince: r.clock.Now()}}
		}},
		{name: "the polls cannot be read", edit: func(r *seenRig) { r.fixes.passErr = errors.New("database is locked") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
			r.gh.set(7, seenThread(551, seenHeadP2))
			r.pass() // sees the work at rest
			r.fixes.mu.Lock()
			tc.edit(r)
			r.fixes.mu.Unlock()
			r.pass()
			r.pass()
			r.wantNotes(nil)
			if n := r.gh.threadReads(); n != 0 {
				t.Errorf("the pass read the threads %d times while magnum's poll is behind, want none", n)
			}

			r.fixes.mu.Lock()
			r.fixes.polls, r.fixes.passErr = nil, nil // magnum polls again
			r.fixes.mu.Unlock()
			r.pass()
			r.wantNotes(map[int64]string{551: noteOpen + whyFailed})
		})
	}
}

// GitHub can answer magnum's radar and fail its read of the PRs' details:
// the watch's poll record is fresh, and the PR's row is what it was. A reply
// made in those minutes is older than what the last good poll covers and
// still unread, and two notes after it would push it out of the two reviews
// the next details read shows: no reply round would ever answer it. So a
// thread comment newer than GitHub's updatedAt in the row, which only a
// details read moves, holds the PR's notes until the row shows it.
func TestNoNoteGoesOutOverAReplyMagnumsRowDoesNotShow(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	replied := r.clock.Now().Add(-time.Minute) // two poll intervals ago: magnum's radar answered since, its details read failed
	r.gh.set(7,
		seenAnsweredAt(seenThread(561, seenHeadP2), "alice", "The old orders are frozen: it stays.", replied),
		seenThread(562, seenHeadP3), seenThread(563, seenHeadSimplify))
	shown := *r.fixes.looks[appPR].PR.GHUpdatedAt
	if !shown.Before(replied) {
		t.Fatalf("the row's GitHub time is %s, want one before the reply at %s", shown, replied)
	}

	r.pass() // sees the work at rest
	r.pass()
	r.wantNotes(nil)
	reads := r.gh.threadReads()
	if reads != 1 {
		t.Fatalf("the pass read the threads %d times, want once: the reply is found by its own read", reads)
	}
	// Two and a half minutes of radar answers without a details read, then
	// the wait after a held look: the row still does not show the reply.
	for range 5 {
		r.clock.Add(30 * time.Second)
		r.pass()
	}
	r.clock.Add(seenNoteRetry)
	r.pass()
	r.wantNotes(nil)
	if got := r.gh.threadReads(); got != reads+1 {
		t.Errorf("the later passes read the threads %d times more, want once more, after the wait", got-reads)
	}

	// The details read recovers: the row shows the reply, and the two
	// threads nobody answered get their notes, one between two polls.
	r.clock.Add(seenNoteRetry)
	r.polled()
	if got := *r.fixes.looks[appPR].PR.GHUpdatedAt; !got.Equal(replied) {
		t.Fatalf("after magnum's poll the row's GitHub time is %s, want the reply's %s", got, replied)
	}
	r.pass()
	r.wantNotes(map[int64]string{562: noteOptional + whyFailed})
	// The same holds for the note: while the row does not show it, the
	// second one stays in, whatever the radar's record says.
	r.clock.Add(seenNoteRetry)
	r.pass()
	r.wantNotes(map[int64]string{562: noteOptional + whyFailed})
	r.clock.Add(seenNoteRetry)
	r.passes()
	r.wantNotes(map[int64]string{562: noteOptional + whyFailed, 563: noteOptional + whyFailed})
}

func TestAnAnsweredThreadGetsNoNote(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	resolved := seenThread(604, seenHeadP3)
	resolved.Resolved, resolved.ResolvedBy = true, "zhuravel"
	theirs := seenThread(605, "Why not a decimal here?")
	theirs.Comments[0].AuthorLogin, theirs.Comments[0].AuthorType, theirs.Comments[0].AuthorAssociation = "alice", "User", "MEMBER"
	otherBot := seenThread(606, seenHeadP3)
	otherBot.Comments[0].AuthorLogin = "lint-app"
	long := seenThread(607, seenHeadP2)
	long.CommentCount = 120 // GitHub counts replies the read did not carry
	r.gh.set(7,
		seenAnswered(seenThread(601, seenHeadP2), "zhuravel", "won't fix: the old orders are frozen"),
		seenAnswered(seenThread(602, seenHeadP2), "fixer-app[bot]", "Fixed in abc1234.\n\n"+postreview.FixReplyMarker),
		seenAnswered(seenThread(603, seenHeadP2), "rev-ann[bot]", "Still wrong at the head.\n\n"+postreview.ReplyMarker("r-review-2", postreview.ReplyRebuttal)),
		resolved, theirs, otherBot, long,
		seenThread(608, seenHeadP3))

	r.passes()

	r.wantNotes(map[int64]string{608: noteOptional + whyFailed})
}

func TestAColleaguesPRGetsNoNote(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *seenRig)
	}{
		{name: "a colleague's PR", edit: func(r *seenRig) {
			r.edit(appPR, func(l *FixLook) { l.PR.AuthorLogin = new("alice") })
		}},
		{name: "a PR with no author", edit: func(r *seenRig) {
			r.edit(appPR, func(l *FixLook) { l.PR.AuthorLogin = nil })
		}},
		{name: "a PR GitHub merged", edit: func(r *seenRig) {
			r.edit(appPR, func(l *FixLook) { l.PR.GHState = store.GHMerged })
		}},
		{name: "a PR GitHub closed", edit: func(r *seenRig) {
			r.edit(appPR, func(l *FixLook) { l.PR.GHState = store.GHClosed })
		}},
		{name: "a PR you muted", edit: func(r *seenRig) {
			r.edit(appPR, func(l *FixLook) { l.PR.Muted = true })
		}},
		{name: "a PR magnum fixes", edit: func(r *seenRig) {
			r.fixes.mu.Lock()
			delete(r.fixes.owners, appPR)
			r.fixes.mu.Unlock()
		}},
		{name: "a PR on its way back to magnum", edit: func(r *seenRig) {
			r.fixes.mu.Lock()
			r.fixes.owners[appPR] = fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: flipAt.Add(time.Minute), Flipped: flipAt}
			r.fixes.mu.Unlock()
		}},
		{name: "a PR handed over again since its import", edit: func(r *seenRig) {
			r.fixes.mu.Lock()
			r.fixes.owners[appPR] = fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: flipAt.Add(time.Minute), By: "magnum fix --handover"}
			r.fixes.mu.Unlock()
		}},
		{name: "a PR magnum's registry does not hold", edit: func(r *seenRig) {
			r.fixes.mu.Lock()
			delete(r.fixes.looks, appPR)
			r.fixes.mu.Unlock()
		}},
		{name: "a PR whose records are not imported", edit: func(r *seenRig) {
			if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("imported_at", time.Time{}) }); err != nil {
				r.t.Fatal(err)
			}
		}},
		{name: "a repository no watch covers", edit: func(r *seenRig) { r.cfg.Watches = nil }},
		{name: "a watch whose autofix is not open", edit: func(r *seenRig) { r.cfg.Pipeline.Autofix = config.AutofixNever }},
		{name: "a reviewing identity the config does not name", edit: func(r *seenRig) {
			r.edit(appPR, func(l *FixLook) { l.PR.Identity = "gone-app" })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
			r.gh.set(7, seenThread(701, seenHeadP3), seenThread(702, seenHeadP2))
			tc.edit(r)
			r.passes() // the pass alone: a tick's lane imports a PR handed over, and it is the factory's then
			r.clock.Add(time.Hour)
			r.passes()
			r.wantNotes(nil)
			if n := r.gh.threadReads(); n != 0 {
				t.Errorf("the pass read the threads %d times, want none", n)
			}
		})
	}
}

// A note the author's own account would post reads as the author's answer
// to the finding (fixwork.MagnumThreadsOf), so none goes out when the PR is
// reviewed as its author.
func TestANoteNeverGoesOutUnderTheAuthorsName(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.edit(appPR, func(l *FixLook) { l.PR.Identity = "zhuravel" })
	th := seenThread(801, seenHeadP2)
	th.Comments[0].AuthorLogin, th.Comments[0].AuthorType = "zhuravel", "User"
	r.gh.set(7, th)
	r.passes()
	if n := len(r.gh.posted()); n != 0 {
		t.Fatalf("%d notes went out as the PR's author, want none", n)
	}
}

func TestAReviewYoungerThanTenMinutesGetsNoNote(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(901, seenHeadP2))
	posted := r.clock.Now().Add(-9 * time.Minute)
	r.edit(appPR, func(l *FixLook) { l.Stands.At, l.PR.UpdatedAt = posted, posted })
	r.verdict(r.w, fixwork.OpenNeedsYou, headA, posted.Add(time.Minute))

	r.pass() // sees the work at rest
	r.pass()
	r.clock.Add(59 * time.Second)
	r.pass()
	r.wantNotes(nil)
	if n := r.gh.threadReads(); n != 0 {
		t.Errorf("the pass read the threads %d times of a review younger than ten minutes, want none", n)
	}

	r.clock.Add(time.Second)
	r.pass()
	r.wantNotes(map[int64]string{901: noteOpen + whyFailed})
}

func TestAHeadMagnumHasNotReviewedGetsNoNote(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(l *FixLook)
	}{
		{name: "no review stands at the head", edit: func(l *FixLook) { l.Stands = nil }},
		{name: "a review with no id", edit: func(l *FixLook) { l.Stands.ReviewID = 0 }},
		{name: "a head that is no full commit id", edit: func(l *FixLook) { l.PR.HeadSHA = "abc1234" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
			r.gh.set(7, seenThread(951, seenHeadP2))
			r.edit(appPR, tc.edit)
			r.verdict(r.w, fixwork.OpenNeedsYou, r.fixes.looks[appPR].PR.HeadSHA, r.clock.Now().Add(-30*time.Minute))
			r.passes()
			r.wantNotes(nil)
			if n := r.gh.threadReads(); n != 0 {
				t.Errorf("the pass read the threads %d times, want none", n)
			}
		})
	}
}

// One note a PR a pass, and twenty a review: the threads past the review's
// cap get none, and magnum's next review gives them theirs under its own
// id.
func TestTheCapsHold(t *testing.T) {
	r := newSeenRig(t)
	other := r.own(PRRef{Repo: "example/app", Number: 8})
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.state(other, registry.PRWorkHeld, loopEndedAs(causeFailed))
	var many []github.Thread
	for i := range 25 {
		many = append(many, seenThread(1000+int64(i), seenHeadP3))
	}
	r.gh.set(7, many...)
	r.gh.set(8, seenThread(2001, seenHeadP3), seenThread(2002, seenHeadP2), seenThread(2003, seenHeadSimplify))

	for range 30 {
		a, b := r.count(7), r.count(8)
		r.polled()
		r.pass()
		if da, db := r.count(7)-a, r.count(8)-b; da > 1 || db > 1 {
			t.Fatalf("one pass posted %d and %d notes on the two PRs, want one a PR at most", da, db)
		}
		r.clock.Add(time.Minute)
	}
	if a, b := r.count(7), r.count(8); a != 20 || b != 3 {
		t.Fatalf("the passes left %d and %d notes, want 20 and 3: twenty notes a review", a, b)
	}
	reads := r.gh.threadReads()
	for range 3 {
		r.clock.Add(10 * time.Minute)
		r.pass()
	}
	if a, b := r.count(7), r.count(8); a != 20 || b != 3 {
		t.Fatalf("the later passes left %d and %d notes, want 20 and 3", a, b)
	}
	if got := r.gh.threadReads(); got != reads {
		t.Errorf("the later passes read the threads %d times more, want none", got-reads)
	}
	for _, th := range many {
		if now := r.gh.thread(t, 7, th.Comments[0].ID); len(now.Comments) > 2 {
			t.Errorf("thread %d holds %d comments, want at most the finding and one note", th.Comments[0].ID, len(now.Comments))
		}
	}

	// The cap is the review's: magnum's next review gives the threads left
	// their notes, under its own id.
	r.edit(appPR, func(l *FixLook) {
		sum := *l.Stands
		sum.ReviewID, sum.RunID, sum.At = 2, "r-review-2", r.clock.Now().Add(-11*time.Minute)
		l.Stands, l.Review, l.PR.UpdatedAt = &sum, sum, sum.At
		l.PR.LastReviewID = new(int64(2))
	})
	r.verdict(r.w, fixwork.OpenNeedsYou, headA, r.clock.Now().Add(-10*time.Minute))
	r.passes()
	if a := r.count(7); a != 25 {
		t.Fatalf("%d notes after the next review, want all 25 threads noted", a)
	}
	second := 0
	for _, p := range r.gh.posted() {
		if strings.HasSuffix(p.body, seenMarker(2)) {
			second++
		}
	}
	if second != 5 {
		t.Errorf("%d notes carry the second review's marker, want the 5 the first review's cap left", second)
	}
}

// One tick reads the threads of four PRs at most, as the look does, a
// failed read and one that plans nothing included, the PR looked at longest
// ago first; the first pass after a start reads none.
func TestATickReadsAtMostFourPRsThreads(t *testing.T) {
	rig := func(t *testing.T) *seenRig {
		t.Helper()
		r := newSeenRig(t)
		r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
		r.gh.set(7, seenThread(7001, seenHeadP2))
		for n := 8; n <= 12; n++ {
			r.state(r.own(PRRef{Repo: "example/app", Number: n}), registry.PRWorkHeld, loopEndedAs(causeFailed))
			r.gh.set(n, seenThread(int64(n)*1000+1, seenHeadP2))
		}
		r.pass()
		if n := r.gh.threadReads(); n != 0 {
			t.Fatalf("the first pass read the threads %d times, want none", n)
		}
		return r
	}

	t.Run("six PRs with a note to get", func(t *testing.T) {
		r := rig(t)
		r.clock.Add(time.Minute)
		r.pass()
		if reads, notes := r.gh.pollReads(), len(r.gh.posted()); reads != 4 || notes != 4 {
			t.Fatalf("the pass read %d PRs' threads and posted %d notes, want 4 and 4", reads, notes)
		}
		r.clock.Add(time.Minute)
		r.pass()
		if reads, notes := r.gh.pollReads(), len(r.gh.posted()); reads != 6 || notes != 6 {
			t.Fatalf("after the next pass %d reads and %d notes, want 6 and 6: the two PRs not looked at yet come first", reads, notes)
		}
		for n := 7; n <= 12; n++ {
			if got := r.count(n); got != 1 {
				t.Errorf("example/app#%d got %d notes, want 1", n, got)
			}
		}
	})

	t.Run("reads that fail", func(t *testing.T) {
		r := rig(t)
		r.gh.fail(errors.New("503 Service Unavailable"))
		r.clock.Add(time.Minute)
		r.pass()
		if reads := r.gh.pollReads(); reads != 4 {
			t.Fatalf("the pass tried %d reads through a failing GitHub, want 4", reads)
		}
		r.clock.Add(time.Minute)
		r.pass()
		r.clock.Add(time.Minute)
		r.pass()
		if reads := r.gh.pollReads(); reads != 6 {
			t.Fatalf("%d reads after two more passes, want 6: each PR once, then the wait after a failed read", reads)
		}
		if n := len(r.gh.posted()); n != 0 {
			t.Fatalf("%d notes posted through a failing GitHub", n)
		}
	})

	t.Run("reads that plan nothing", func(t *testing.T) {
		r := rig(t)
		for n := 7; n <= 12; n++ {
			r.gh.set(n, seenAnswered(seenThread(int64(n)*1000+1, seenHeadP2), "zhuravel", "won't fix"))
		}
		r.clock.Add(time.Minute)
		r.pass()
		if reads := r.gh.pollReads(); reads != 4 {
			t.Fatalf("the pass read %d PRs' threads, want 4", reads)
		}
	})
}

// A post that fails leaves the thread without a note, and the pass tries
// again ten minutes later, not at every tick.
func TestAFailedPostIsTriedAgainLater(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(1101, seenHeadP3), seenThread(1102, seenHeadP2, seenAuthorsCall))
	r.gh.postErr = errors.New("502 Bad Gateway")

	r.pass() // sees the work at rest
	r.pass()
	if n := len(r.gh.posted()); n != 0 {
		t.Fatalf("%d notes posted through a failing GitHub", n)
	}
	reads := r.gh.threadReads()
	if reads == 0 {
		t.Fatal("the pass read no thread")
	}
	r.gh.mu.Lock()
	r.gh.postErr = nil
	r.gh.mu.Unlock()
	r.clock.Add(9 * time.Minute)
	r.pass()
	if got := r.gh.threadReads(); got != reads || len(r.gh.posted()) != 0 {
		t.Fatalf("the pass nine minutes after a failed post read the threads %d times more and posted %d notes, want it to wait",
			got-reads, len(r.gh.posted()))
	}
	r.clock.Add(time.Minute)
	r.passes()
	r.wantNotes(map[int64]string{1101: noteOptional + whyFailed, 1102: noteOpen + whyFailed})
}

// A read of the threads that fails posts nothing and is tried again later.
func TestAFailedReadOfTheThreadsPostsNothing(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(1201, seenHeadP2))
	r.gh.fail(errors.New("503 Service Unavailable"))
	r.pass() // sees the work at rest
	r.pass()
	r.gh.fail(nil)
	r.clock.Add(time.Minute)
	r.pass()
	r.wantNotes(nil)
	r.clock.Add(10 * time.Minute)
	r.pass()
	r.wantNotes(map[int64]string{1201: noteOpen + whyFailed})
}

// A list of threads GitHub cut short is no whole look: the note it shows
// goes out, and the pass reads again later.
func TestAThreadListCutShortIsReadAgain(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(1301, seenHeadP2))
	r.gh.mu.Lock()
	r.gh.cut = true
	r.gh.mu.Unlock()
	r.pass() // sees the work at rest
	r.pass()
	r.wantNotes(map[int64]string{1301: noteOpen + whyFailed})
	reads := r.gh.threadReads()
	r.gh.mu.Lock()
	r.gh.cut = false
	r.gh.threads[7] = append(r.gh.threads[7], seenThread(1302, seenHeadP3))
	r.gh.mu.Unlock()
	r.clock.Add(10 * time.Minute)
	r.polled()
	r.pass()
	if got := r.gh.threadReads(); got == reads {
		t.Fatal("the pass after a list cut short read no thread, want it to look again")
	}
	r.wantNotes(map[int64]string{1301: noteOpen + whyFailed, 1302: noteOptional + whyFailed})
}

// "Never a second note" rests on the pass's own record, not on GitHub's
// reads alone: a thread the record says was noted gets nothing when a read
// shows it without its note, and the review's cap of twenty counts the
// notes the threads hold when the record is lost.
func TestAThreadTheRecordSaysWasNotedGetsNoSecondNote(t *testing.T) {
	t.Run("a read that does not show the note", func(t *testing.T) {
		r := newSeenRig(t)
		r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
		r.gh.set(7, seenThread(1701, seenHeadP2))
		r.gh.mu.Lock()
		r.gh.cut = true // no whole look: the pass reads again ten minutes later
		r.gh.mu.Unlock()
		r.pass() // sees the work at rest
		r.pass()
		r.wantNotes(map[int64]string{1701: noteOpen + whyFailed})

		r.gh.set(7, seenThread(1701, seenHeadP2)) // GitHub lists the thread as it was before the note
		reads := r.gh.threadReads()
		r.clock.Add(10 * time.Minute)
		r.passes()
		if r.gh.threadReads() == reads {
			t.Fatal("the pass read no thread again")
		}
		if n := len(r.gh.posted()); n != 1 {
			t.Fatalf("%d notes in the thread, want the one: the record says it was posted", n)
		}
	})

	t.Run("a lost record keeps the review's cap", func(t *testing.T) {
		r := newSeenRig(t)
		r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
		var many []github.Thread
		for i := range 25 {
			many = append(many, seenThread(1800+int64(i), seenHeadP3))
		}
		r.gh.set(7, many...)
		r.passes()
		if n := len(r.gh.posted()); n != 20 {
			t.Fatalf("%d notes, want the review's 20", n)
		}
		if err := os.Remove(filepath.Join(r.e.workDir(r.w), "seen-notes.json")); err != nil {
			t.Fatal(err)
		}
		r.passes()
		if n := len(r.gh.posted()); n != 20 {
			t.Fatalf("%d notes once the record is gone, want the same 20: the threads that hold the review's note count toward its cap", n)
		}
	})
}

func TestNoNoteGoesOutWhileTheFactoryFixesNothingOrDrains(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *seenRig)
	}{
		{name: "[factory] fix is off", edit: func(r *seenRig) { r.cfg.Factory.Fix = config.FactoryFixOff }},
		{name: "the daemon drains", edit: func(r *seenRig) { r.e.draining.Store(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
			r.gh.set(7, seenThread(1401, seenHeadP2))
			r.pass() // sees the work at rest
			tc.edit(r)
			r.passes()
			r.wantNotes(nil)
			if n := r.gh.threadReads(); n != 0 {
				t.Errorf("the pass read the threads %d times, want none", n)
			}
		})
	}
}

// The pass keeps its record beside the look's verdict and nowhere else: a PR
// the look left (its verdict removed: merged, closed, handed back) gets no
// record, and a work folder that is gone is not made again.
func TestAPRTheLookLeftGetsNoRecord(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(1451, seenHeadP2))
	record := filepath.Join(r.e.workDir(r.w), "seen-notes.json")
	if err := os.Remove(r.e.openPath(r.w)); err != nil {
		t.Fatal(err)
	}
	r.passes()
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Errorf("the pass left a record of a PR with no verdict of the look's (stat: %v), want none", err)
	}

	r.verdict(r.w, fixwork.OpenNeedsYou, headA, r.clock.Now().Add(-30*time.Minute))
	r.pass() // sees the work at rest, and records it
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("the pass kept no record beside the look's verdict: %v", err)
	}
	if err := os.RemoveAll(r.e.workDir(r.w)); err != nil {
		t.Fatal(err)
	}
	r.passes()
	if _, err := os.Stat(r.e.workDir(r.w)); !os.IsNotExist(err) {
		t.Errorf("the pass made the PR's work folder again (stat: %v), want it left gone", err)
	}
	r.wantNotes(nil)
}

// The poll identity below the GitHub budget floor reads nothing: the notes
// wait, as the fix lane's other reads do.
func TestTheNotesWaitForTheGitHubBudget(t *testing.T) {
	r := newSeenRig(t)
	r.cfg.GitHub.BudgetFloor = 500
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(1501, seenHeadP2))
	r.gh.mu.Lock()
	r.gh.rates["talkable-app"] = github.RateLimit{Limit: 5000, Remaining: 100, ResetAt: r.clock.Now().Add(30 * time.Minute)}
	r.gh.mu.Unlock()
	r.passes()
	r.wantNotes(nil)
	if n := r.gh.threadReads(); n != 0 {
		t.Errorf("the pass read the threads %d times below the budget floor, want none", n)
	}
	r.clock.Add(31 * time.Minute)
	r.passes()
	r.wantNotes(map[int64]string{1501: noteOpen + whyFailed})
}
