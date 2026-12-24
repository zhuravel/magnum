package factory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// The seen notes (seen_notes.go; DECISIONS "A finding nobody works on gets
// a seen note"): which threads get one, its words, the caps, and that each
// thread gets it once.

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
	whyPaused   = " Not worked on now: the factory's fixes are paused."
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

// threadReads counts the reads of the review threads so far.
func (g *seenGitHub) threadReads() int {
	n := 0
	for _, r := range g.readsOf() {
		if r.what == "threads" {
			n++
		}
	}
	return n
}

// thread is the app PR's thread whose first comment is id, as GitHub shows
// it now.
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
// "on", the PR example/app#7 of zhuravel's handed to the factory and
// imported, open at headA in magnum's registry, which reviews it as the
// identity rev-ann (the App rev-ann[bot]; the watch polls as talkable-app)
// and whose review 1 stands at headA and is an hour old; its work is idle
// with no loop record, and GitHub (gh) shows no thread.
type seenRig struct {
	*harness
	fixes *fakeMagnumFixes
	gh    *seenGitHub
	w     registry.PRWork
}

func newSeenRig(t *testing.T) *seenRig {
	t.Helper()
	gh := &seenGitHub{fakeThreads: newFakeThreads(), nextID: 9000}
	h, fixes := fixHarness(t, func(d *Deps) { d.Threads = gh })
	h.cfg.Identities = append(h.cfg.Identities, config.Identity{Name: "rev-ann", Kind: "app", Login: "rev-ann[bot]", AppID: 7, UserID: 97})
	if id := h.cfg.IdentityByName("fixer-app"); id != nil {
		id.TokenRepositories = append(id.TokenRepositories, "app") // the fixer's tokens reach the app repository too
	}
	gh.cfg, gh.now = h.cfg, h.clock.Now
	r := &seenRig{harness: h, fixes: fixes, gh: gh}
	r.w = r.own(appPR)
	return r
}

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
	now := r.clock.Now()
	page := fmt.Sprintf("https://github.com/%s/pull/%d", ref.Repo, ref.Number)
	pr := store.PR{ID: int64(ref.Number) * 10, RepoID: 2, Number: ref.Number, URL: page, HeadSHA: headA, ReviewedSHA: new(headA),
		State: store.PRReviewed, GHState: store.GHOpen, HeadChangedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour),
		AuthorLogin: new("zhuravel"), AuthorType: new("User"), Identity: "rev-ann", BaseRef: new("master"), HeadRef: new("fix-totals")}
	sum := store.ReviewSummary{RunID: "r-review", ReviewID: 1, SHA: headA, URL: page + "#pullrequestreview-1", At: now.Add(-time.Hour),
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
// with its loop's record as edit leaves it (nil: no record).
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
	}
	if w.ID == r.w.ID {
		r.w = w
	}
	return w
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

// seenThread is a thread magnum's review 1 started on the app PR as rev-ann:
// one comment, id, whose body is heading and the lines after it.
func seenThread(id int64, heading string, more ...string) github.Thread {
	body := heading + "\n\nThe total is wrong when the cart holds a refund.\n\n" + strings.Join(append(more, ""), "\n")
	return github.Thread{ID: fmt.Sprintf("PRRT_%d", id), Path: "app/total.rb", Line: int(id % 100), OriginalLine: int(id % 100), DiffSide: "RIGHT",
		Comments: []github.ThreadComment{{ID: id, AuthorLogin: "rev-ann", AuthorType: "Bot", AuthorAssociation: "NONE",
			Body: strings.TrimSpace(body), URL: fmt.Sprintf("%s#discussion_r%d", appPage, id), CreatedAt: t0.Add(-time.Hour), ReviewID: 1}}}
}

// seenAnswered is th with a reply by login (a "[bot]" login is an App's).
func seenAnswered(th github.Thread, login, body string) github.Thread {
	typ := "User"
	if l, bot := strings.CutSuffix(login, "[bot]"); bot {
		login, typ = l, "Bot"
	}
	id := th.Comments[0].ID + 5000
	th.Comments = append(slices.Clone(th.Comments), github.ThreadComment{ID: id, AuthorLogin: login, AuthorType: typ, Body: body,
		URL: fmt.Sprintf("%s#discussion_r%d", appPage, id), CreatedAt: t0.Add(-30 * time.Minute)})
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

	r.tick()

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
	if evs := r.events(r.w.TaskID, "fix.seen_notes"); len(evs) != 1 || !strings.Contains(evs[0].Text, "example/app#7") ||
		!strings.Contains(evs[0].Text, "6 threads") {
		t.Errorf("the notes' event: %+v, want one that names the PR and 6 threads", evs)
	}
	if starts := r.rt.fixerStarts(); len(starts) != 0 {
		t.Errorf("the notes started %d fixers, want none", len(starts))
	}

	// The second tick, and the ticks of a new daemon, post nothing and read
	// no thread: the record says the review's threads have their notes.
	reads := r.gh.threadReads()
	r.clock.Add(time.Minute)
	r.tick()
	r.restart()
	r.clock.Add(time.Minute)
	r.tick()
	r.clock.Add(time.Hour)
	r.tick()
	if n := len(r.gh.posted()); n != 6 {
		t.Fatalf("%d notes after the later ticks and a new daemon, want the same 6", n)
	}
	if got := r.gh.threadReads(); got != reads {
		t.Errorf("the later ticks read the threads %d times more, want none: the record saves the read", got-reads)
	}

	// Without the record the threads themselves say it: each holds a reply.
	if err := os.Remove(filepath.Join(r.e.workDir(r.w), "seen-notes.json")); err != nil {
		t.Fatal(err)
	}
	r.clock.Add(time.Minute)
	r.tick()
	if n := len(r.gh.posted()); n != 6 {
		t.Fatalf("%d notes once the record is gone, want the same 6: a thread that holds a reply gets no note", n)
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
		paused  time.Duration // the factory's pause, this long ago (0: none)
		autofix bool          // autofix queued the fix (its ask says so)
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
		{name: "off", phase: registry.PRWorkIdle, loop: loopEndedAs("ended"), set: off, threads: all(), want: every(whyOff)},
		{name: "off with no loop", phase: registry.PRWorkIdle, set: off, threads: all(), want: every(whyOff)},
		{name: "failed", phase: registry.PRWorkHeld, loop: loopEndedAs(causeFailed), threads: all(), want: every(whyFailed)},
		{name: "a next cycle paused for fifteen minutes", phase: registry.PRWorkQueued, set: func(u *registry.PRWorkUpdate) { u.Set("cycle", 2) },
			loop: func(*fixLoop) {}, paused: 15 * time.Minute, threads: all(), want: every(whyPaused)},
		{name: "a first cycle autofix queued, paused for an hour", phase: registry.PRWorkQueued, autofix: true, paused: time.Hour, threads: all(),
			want: every(whyPaused)},
		{name: "ended clean", phase: registry.PRWorkIdle, loop: loopEndedAs("done"), threads: all(), want: map[int64]string{
			p3: noteOptional + whyEnded, fallout: noteOptional + whyFallout, simplify: noteOptional + whyEnded, p2: noteOpen + whyEnded}},
		{name: "ended", phase: registry.PRWorkIdle, loop: loopEndedAs("ended"), threads: all(), want: map[int64]string{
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
		{name: "no loop ran", phase: registry.PRWorkIdle, threads: all(), want: every("")},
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
			if tc.paused > 0 {
				r.e.ctl.pause.Store(&Pause{Generation: 1, Since: r.clock.Now().Add(-tc.paused)})
			}
			if tc.autofix {
				if err := r.e.writeAsk(r.w, fixAsk{Head: headA, At: r.clock.Now().Add(-tc.paused), By: engine.AutofixBy, Look: true}); err != nil {
					t.Fatal(err)
				}
			}
			r.gh.set(7, tc.threads...)
			r.pass()
			r.wantNotes(tc.want)
			r.pass()
			r.wantNotes(tc.want)
		})
	}
}

// The tick reads the pause `magnum pause` asked for: a queued fix under it
// gets its notes once the pause is fifteen minutes old.
func TestAPausedFactorySaysSoInTheNote(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkQueued, func(*fixLoop) {}, func(u *registry.PRWorkUpdate) { u.Set("cycle", 2) }) // a loop's next cycle
	r.gh.set(7, seenThread(301, seenHeadP2))
	if err := WritePause(r.layout, Pause{Generation: 1, Since: r.clock.Now()}.Value()); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.clock.Add(14 * time.Minute)
	r.tick()
	if got := r.work(r.w.ID).Phase; got != registry.PRWorkQueued {
		t.Fatalf("the fix is %s under the pause, want it queued still", got)
	}
	r.wantNotes(nil)
	r.clock.Add(time.Minute)
	r.tick()
	r.wantNotes(map[int64]string{301: noteOpen + whyPaused})
}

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
		{name: "a next cycle queued under a pause of five minutes", phase: registry.PRWorkQueued, cycle: 2, paused: 5 * time.Minute},
		{name: "a fix you asked, queued under a pause of an hour", phase: registry.PRWorkQueued, paused: time.Hour}, // the pause holds no fix you asked
		{name: "held with no end recorded", phase: registry.PRWorkHeld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			cycle := func(u *registry.PRWorkUpdate) { u.Set("cycle", max(tc.cycle, 1)) }
			r.state(r.w, tc.phase, func(l *fixLoop) {}, cycle)
			if tc.paused > 0 {
				r.e.ctl.pause.Store(&Pause{Generation: 1, Since: r.clock.Now().Add(-tc.paused)})
			}
			r.gh.set(7, threads()...)
			r.pass()
			r.wantNotes(nil)
			if n := r.gh.threadReads(); n != 0 {
				t.Errorf("the pass read the threads %d times for a loop at work with no call, want none", n)
			}

			// The call the loop's record names gets its note, and nothing else does.
			r.state(r.w, tc.phase, func(l *fixLoop) {
				l.NeedsYou = []string{"404 P2 app/total.rb:4: not fixed. The author's call: keep the old total or round it"}
				l.CallsAt = map[string]time.Time{"404": r.clock.Now().Add(-20 * time.Minute)}
			}, cycle)
			r.pass()
			r.wantNotes(map[int64]string{404: noteCall})
			reads := r.gh.threadReads()
			r.clock.Add(time.Minute)
			r.pass()
			r.wantNotes(map[int64]string{404: noteCall})
			if got := r.gh.threadReads(); got != reads {
				t.Errorf("the next pass read the threads again (%d more) for a call it looked at", got-reads)
			}
		})
	}
}

// The loop's end after a call got its note at work gives the other threads
// theirs, and the call no second one.
func TestTheThreadsOfALoopThatStopsGetTheirNotesThen(t *testing.T) {
	r := newSeenRig(t)
	call := heldForCall(504, r.clock.Now().Add(-20*time.Minute))
	r.state(r.w, registry.PRWorkFixing, func(l *fixLoop) { call(l); l.Ended = "" })
	r.gh.set(7, seenThread(501, seenHeadP3), seenThread(504, seenHeadP2, seenAuthorsCall))
	r.pass()
	r.wantNotes(map[int64]string{504: noteCall})

	r.state(r.w, registry.PRWorkHeld, call)
	r.clock.Add(time.Minute)
	r.pass()
	r.wantNotes(map[int64]string{504: noteCall, 501: noteOptional + whyDecision})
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

	r.tick()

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
		{name: "a reviewing identity the config does not name", edit: func(r *seenRig) {
			r.edit(appPR, func(l *FixLook) { l.PR.Identity = "gone-app" })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
			r.gh.set(7, seenThread(701, seenHeadP3), seenThread(702, seenHeadP2))
			tc.edit(r)
			r.pass() // the pass alone: a tick's lane imports a PR handed over, and it is the factory's then
			r.clock.Add(time.Hour)
			r.pass()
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
	r.tick()
	if n := len(r.gh.posted()); n != 0 {
		t.Fatalf("%d notes went out as the PR's author, want none", n)
	}
}

func TestAReviewYoungerThanTenMinutesGetsNoNote(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(901, seenHeadP2))
	posted := r.clock.Now().Add(-9 * time.Minute)
	r.edit(appPR, func(l *FixLook) { l.Stands.At = posted })

	r.tick()
	r.clock.Add(59 * time.Second)
	r.tick()
	r.wantNotes(nil)
	if n := r.gh.threadReads(); n != 0 {
		t.Errorf("the pass read the threads %d times of a review younger than ten minutes, want none", n)
	}

	r.clock.Add(time.Second)
	r.tick()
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
			r.tick()
			r.wantNotes(nil)
			if n := r.gh.threadReads(); n != 0 {
				t.Errorf("the pass read the threads %d times, want none", n)
			}
		})
	}
}

func TestTheCapsHold(t *testing.T) {
	r := newSeenRig(t)
	other := r.own(PRRef{Repo: "example/app", Number: 8})
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.clock.Add(time.Second) // the other PR's work comes second in the pass
	r.state(other, registry.PRWorkHeld, loopEndedAs(causeFailed))
	var many []github.Thread
	for i := range 25 {
		many = append(many, seenThread(1000+int64(i), seenHeadP3))
	}
	r.gh.set(7, many...)
	r.gh.set(8, seenThread(2001, seenHeadP3), seenThread(2002, seenHeadP2), seenThread(2003, seenHeadSimplify))
	count := func(number int) int {
		n := 0
		for _, p := range r.gh.posted() {
			if p.number == number {
				n++
			}
		}
		return n
	}

	r.tick()
	if a, b := count(7), count(8); a != 10 || b != 0 {
		t.Fatalf("the first tick posted %d and %d notes, want 10 and 0: ten notes a tick", a, b)
	}
	r.clock.Add(time.Minute)
	r.tick()
	if a, b := count(7), count(8); a != 20 || b != 0 {
		t.Fatalf("the second tick left %d and %d notes, want 20 and 0", a, b)
	}
	r.clock.Add(time.Minute)
	r.tick()
	if a, b := count(7), count(8); a != 20 || b != 3 {
		t.Fatalf("the third tick left %d and %d notes, want 20 and 3: twenty notes a review, and the other PR's then", a, b)
	}
	reads := r.gh.threadReads()
	for range 3 {
		r.clock.Add(10 * time.Minute)
		r.tick()
	}
	if a, b := count(7), count(8); a != 20 || b != 3 {
		t.Fatalf("the later ticks left %d and %d notes, want 20 and 3", a, b)
	}
	if got := r.gh.threadReads(); got != reads {
		t.Errorf("the later ticks read the threads %d times more, want none", got-reads)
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
		l.Stands, l.Review = &sum, sum
	})
	r.tick()
	if a := count(7); a != 25 {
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

// A post that fails leaves the threads without a note, and the pass tries
// again ten minutes later, not at every tick: under a stopped loop, and for
// the call of a loop at work.
func TestAFailedPostIsTriedAgainLater(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase string
		loop  func(l *fixLoop)
		want  map[int64]string
	}{
		{name: "a stopped loop", phase: registry.PRWorkHeld, loop: loopEndedAs(causeFailed),
			want: map[int64]string{1101: noteOptional + whyFailed, 1102: noteOpen + whyFailed}},
		{name: "the call of a loop at work", phase: registry.PRWorkFixing, loop: func(l *fixLoop) {
			l.NeedsYou = []string{"1102 P2 app/total.rb:2: not fixed. The author's call: keep the old total or round it"}
			l.CallsAt = map[string]time.Time{"1102": t0.Add(-20 * time.Minute)}
		}, want: map[int64]string{1102: noteCall}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeenRig(t)
			r.state(r.w, tc.phase, tc.loop)
			r.gh.set(7, seenThread(1101, seenHeadP3), seenThread(1102, seenHeadP2, seenAuthorsCall))
			r.gh.postErr = errors.New("502 Bad Gateway")

			r.pass()
			if n := len(r.gh.posted()); n != 0 {
				t.Fatalf("%d notes posted through a failing GitHub", n)
			}
			reads := r.gh.threadReads()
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
			r.pass()
			r.wantNotes(tc.want)
		})
	}
}

// A read of the threads that fails posts nothing and is tried again later.
func TestAFailedReadOfTheThreadsPostsNothing(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(1201, seenHeadP2))
	r.gh.mu.Lock()
	r.gh.err = errors.New("503 Service Unavailable")
	r.gh.mu.Unlock()
	r.tick()
	r.gh.mu.Lock()
	r.gh.err = nil
	r.gh.mu.Unlock()
	r.clock.Add(time.Minute)
	r.tick()
	r.wantNotes(nil)
	r.clock.Add(10 * time.Minute)
	r.tick()
	r.wantNotes(map[int64]string{1201: noteOpen + whyFailed})
}

// A list of threads GitHub cut short is no whole look: the notes it shows
// go out, and the next pass reads again.
func TestAThreadListCutShortIsReadAgain(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(1301, seenHeadP2))
	r.gh.mu.Lock()
	r.gh.cut = true
	r.gh.mu.Unlock()
	r.tick()
	r.wantNotes(map[int64]string{1301: noteOpen + whyFailed})
	reads := r.gh.threadReads()
	r.gh.mu.Lock()
	r.gh.cut = false
	r.gh.threads[7] = append(r.gh.threads[7], seenThread(1302, seenHeadP3))
	r.gh.mu.Unlock()
	r.clock.Add(10 * time.Minute)
	r.tick()
	if got := r.gh.threadReads(); got == reads {
		t.Fatal("the pass after a list cut short read no thread, want it to look again")
	}
	r.wantNotes(map[int64]string{1301: noteOpen + whyFailed, 1302: noteOptional + whyFailed})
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
			tc.edit(r)
			r.pass()
			r.wantNotes(nil)
			if n := r.gh.threadReads(); n != 0 {
				t.Errorf("the pass read the threads %d times, want none", n)
			}
		})
	}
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
	r.pass()
	r.wantNotes(nil)
	if n := r.gh.threadReads(); n != 0 {
		t.Errorf("the pass read the threads %d times below the budget floor, want none", n)
	}
	r.clock.Add(31 * time.Minute)
	r.pass()
	r.wantNotes(map[int64]string{1501: noteOpen + whyFailed})
}
