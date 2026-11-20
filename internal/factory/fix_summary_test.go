package factory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// The look answers a colleague's review body every thread of whose review
// has its answer, on a fixer's judgment that it asks for nothing more, and
// asks the colleague to review again (fix_summary.go; DECISIONS "The fixer
// takes the safer option of an author's call and goes on, and a
// colleague's change request gets one answer and a new review request").

// fakeSummaries is GitHub as the fixer's identity answers a review body and
// asks a review (PRSummaries), on the fake GitHub of the PR's threads,
// reviews and conversation (threads): each comment it posts lands in the
// conversation as the identity's login (an App's a bot), now; pull is the
// PR as GitHub shows it to the request's read; posts and asks record who
// did what.
type fakeSummaries struct {
	mu      sync.Mutex
	threads *fakeThreads
	cfg     *config.Config
	now     func() time.Time
	pull    github.Pull
	posts   []summaryPost
	asks    []summaryPost
	seq     int64
}

// summaryPost is one post or request of the fake: the identity, and the
// body or the logins asked.
type summaryPost struct {
	identity, what string
}

func (f *fakeSummaries) Summarizer(name string) (SummaryGitHub, bool) {
	return fakeSummarizer{f: f, name: name}, true
}

func (f *fakeSummaries) postsOf() []summaryPost {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.posts)
}

func (f *fakeSummaries) asksOf() []summaryPost {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asks)
}

type fakeSummarizer struct {
	f    *fakeSummaries
	name string
}

func (s fakeSummarizer) AllReviewThreads(ctx context.Context, owner, repo string, number int) ([]github.Thread, bool, error) {
	return fakeThreadReader{f: s.f.threads, id: s.name}.AllReviewThreads(ctx, owner, repo, number)
}

func (s fakeSummarizer) IssueComments(ctx context.Context, owner, repo string, number int, stop func(github.PRComment) bool) ([]github.PRComment,
	bool, error) {
	return fakeThreadReader{f: s.f.threads, id: s.name}.IssueComments(ctx, owner, repo, number, stop)
}

func (s fakeSummarizer) ReplyToReviewComment(context.Context, string, string, int, int64, string) (github.ReviewCommentReply, error) {
	return github.ReviewCommentReply{}, errors.New("the look replies in no thread")
}

func (s fakeSummarizer) CreateIssueComment(_ context.Context, _, _ string, number int, body string) (github.IssueComment, error) {
	f := s.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, summaryPost{identity: s.name, what: body})
	f.seq++
	id := 4400001000 + f.seq
	login, typ := s.name, "User"
	if ident := f.cfg.IdentityByName(s.name); ident != nil {
		login = ident.Login
		if ident.Kind == "app" {
			login, typ = strings.TrimSuffix(login, "[bot]"), "Bot"
		}
	}
	c := github.PRComment{ID: id, URL: fmt.Sprintf("%s#issuecomment-%d", shopPage, id), Body: body, CreatedAt: f.now(), AuthorLogin: login,
		AuthorType: typ, AuthorAssociation: "NONE"}
	f.threads.mu.Lock()
	f.threads.comments[number] = append(f.threads.comments[number], c)
	f.threads.mu.Unlock()
	return github.IssueComment{ID: id, URL: c.URL, AuthorLogin: login, AuthorType: typ}, nil
}

func (s fakeSummarizer) Pull(context.Context, string, string, int) (github.Pull, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return s.f.pull, nil
}

func (s fakeSummarizer) RequestReviewers(_ context.Context, _, _ string, _ int, logins []string) error {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.asks = append(s.f.asks, summaryPost{identity: s.name, what: strings.Join(logins, ",")})
	return nil
}

// colleagueReview is alice's review that requests changes on the shop PR:
// its id, and its summary, which only asks for what its threads ask.
const (
	colleagueReview  = 4100000700
	colleagueSummary = "Please fix the totals before this goes in.\n\nDetails are in the threads."
)

// summaryRig is a look over the shop PR with alice's change request, two
// threads of it (theirs) and the fixer's judgment of its summary as the
// loop's record keeps it (judged: the text's time it judged), and the fake
// GitHub of the answers and the requests.
type summaryRig struct {
	*lookRig
	sums     *fakeSummaries
	reviewAt time.Time
}

// newSummaryRig is a summaryRig whose fixer acts as identity (fixer-app,
// the App; zhuravel, your gh identity).
func newSummaryRig(t *testing.T, identity string) *summaryRig {
	t.Helper()
	sums := &fakeSummaries{pull: github.Pull{Number: 7, State: "open"}}
	r := &summaryRig{lookRig: newLookRig(t, func(d *Deps) { d.Summaries = sums }), sums: sums}
	sums.threads, sums.cfg, sums.now = r.threads, r.cfg, r.clock.Now
	r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = identity
	r.reviewAt = r.clock.Now().Add(-3 * time.Hour).Truncate(time.Second)
	r.threads.mu.Lock()
	r.threads.reviews[7] = []github.Review{{DatabaseID: colleagueReview, State: "CHANGES_REQUESTED", Body: colleagueSummary,
		URL: shopPage + "#pullrequestreview-4100000700", SubmittedAt: r.reviewAt, AuthorLogin: "alice", AuthorType: "User", AuthorAssociation: "MEMBER"}}
	r.threads.mu.Unlock()
	return r
}

// judged records, in the PR work's loop record, a fixer's judgment that
// alice's summary asks for nothing, on its text of at.
func (r *summaryRig) judged(at time.Time) {
	r.t.Helper()
	w := r.work(r.w.ID)
	l, _, _ := r.e.readLoop(w)
	l.Work = w.ID
	l.Judged = []summaryJudged{{Review: colleagueReview, Text: at.UTC().Truncate(time.Second), At: r.clock.Now().Add(-time.Hour)}}
	if err := r.e.writeLoop(w, l); err != nil {
		r.t.Fatal(err)
	}
}

// reviewThread is a thread of alice's review at path, started by her, with
// the replies of the logins after her, each with its body.
func (r *summaryRig) reviewThread(id int64, path string, replies ...[2]string) github.Thread {
	at := r.reviewAt
	authors, bodies := []string{"alice"}, []string{"The total is wrong here."}
	for _, rep := range replies {
		authors, bodies = append(authors, rep[0]), append(bodies, rep[1])
	}
	th := thread(id, path, 10, at, authors, bodies...)
	th.Comments[0].ReviewID = colleagueReview
	for i := range th.Comments {
		if th.Comments[i].AuthorLogin == "fixer-app" {
			th.Comments[i].AuthorType, th.Comments[i].AuthorAssociation = "Bot", "NONE"
		}
	}
	return th
}

// fixedReply and wontFixReply are the fixer App's fix-marked answers, and
// fixedBy and wontFixBy the same answers of the fixer acting as login (a gh
// fixer posts as you).
var (
	fixedReply   = fixedBy("fixer-app")
	wontFixReply = wontFixBy("fixer-app")
)

func fixedBy(login string) [2]string {
	return [2]string{login, "Fixed in bbbbbbbcafe: the total skips discounted items.\n\n" + postreview.FixReplyMarker}
}

func wontFixBy(login string) [2]string {
	return [2]string{login, "Won't fix: the cap stays, as you decided (decided at " + shopPage + "#discussion_r1).\n\n" + postreview.FixReplyMarker}
}

// wantAnswer is the answer to alice's summary over threads 4300000001
// (fixed) and 4300000101 (won't fix).
const wantAnswer = "> Please fix the totals before this goes in.\n" + shopPage + "#pullrequestreview-4100000700\n\n" +
	"- " + shopPage + "#discussion_r4300000001: fixed in bbbbbbb\n" +
	"- " + shopPage + "#discussion_r4300000101: won't fix by the author's decision\n\n" + postreview.FixReplyMarker

// remarkAnswered reads alice's summary as the fixer's file would now
// (fixwork.ExternalOf over the fake GitHub): answered or not.
func (r *summaryRig) remarkAnswered() bool {
	r.t.Helper()
	r.threads.mu.Lock()
	in := fixwork.ExternalInput{Threads: slices.Clone(r.threads.threads[7]), Reviews: slices.Clone(r.threads.reviews[7]),
		Comments: slices.Clone(r.threads.comments[7]), CommentsComplete: true, Author: "zhuravel", Own: []string{"talkable[bot]", "fixer-app[bot]"}}
	r.threads.mu.Unlock()
	x, _ := fixwork.ExternalOf(in)
	i := slices.IndexFunc(x.Conversation, func(rm fixwork.ExternalRemark) bool { return rm.ID == colleagueReview })
	if i < 0 {
		r.t.Fatalf("alice's summary is not in the file: %+v", x.Conversation)
	}
	return x.Conversation[i].Answered
}

// A colleague's change request whose every inline thread has an answer,
// whose summary a fixer judged to ask for nothing (FA6: its judgment kept):
// the look posts one fix-marked answer under it as the fixer App, in the
// answer's form (its first line quoted, its link alone under it, a line per
// thread with its outcome), which the fixer's file reads as its answer, and
// asks alice for a new review as the App, once: a later look posts and asks
// nothing more. Mutant: no answer when the summary asks nothing.
func TestAColleaguesChangeRequestGetsOneAnswerOnceEveryThreadHasOne(t *testing.T) {
	r := newSummaryRig(t, "fixer-app")
	r.judged(r.reviewAt)
	r.threads.set(7, r.reviewThread(4300000001, "app/models/offer.rb", fixedReply), r.reviewThread(4300000101, "app/models/cart.rb", wontFixReply))
	r.tick()
	posts := r.sums.postsOf()
	if len(posts) != 1 || posts[0].identity != "fixer-app" || posts[0].what != wantAnswer {
		t.Fatalf("posts %+v, want the one answer as the fixer App:\n%s", posts, wantAnswer)
	}
	if !r.remarkAnswered() {
		t.Error("the fixer's file does not read the summary answered")
	}
	if asks := r.sums.asksOf(); len(asks) != 1 || asks[0] != (summaryPost{identity: "fixer-app", what: "alice"}) {
		t.Fatalf("review requests %+v, want alice asked once as the App", asks)
	}
	if evs := r.eventsWith("fix.review_request", "asked alice for a new review after every thread of their review had an answer"); len(evs) != 1 ||
		strings.Contains(evs[0].Text, "Please fix") {
		t.Errorf("fix.review_request %+v, want it said with links alone", r.events(0, "fix.review_request"))
	}
	if evs := r.eventsWith("fix.summary_answered", "answered alice's review"); len(evs) != 1 || strings.Contains(evs[0].Text, "Please fix") {
		t.Errorf("fix.summary_answered %+v, want it said with links alone", r.events(0, "fix.summary_answered"))
	}
	r.clock.Add(31 * time.Minute)
	r.touch(shopPR)
	r.tick()
	if posts, asks := r.sums.postsOf(), r.sums.asksOf(); len(posts) != 1 || len(asks) != 1 {
		t.Fatalf("posts %+v, asks %+v after a later look, want nothing more", posts, asks)
	}
}

// The answer is posted again only when GitHub lost it (the comment gone):
// the request is never made twice at the same head, its record written
// before the call. Mutant: the record not read (alice asked twice).
func TestTheReviewRequestIsAskedOncePerReviewAndHead(t *testing.T) {
	r := newSummaryRig(t, "fixer-app")
	r.judged(r.reviewAt)
	r.threads.set(7, r.reviewThread(4300000001, "app/models/offer.rb", fixedReply), r.reviewThread(4300000101, "app/models/cart.rb", wontFixReply))
	r.tick()
	r.threads.mu.Lock()
	r.threads.comments[7] = nil // the answer is gone from GitHub
	r.threads.mu.Unlock()
	r.clock.Add(time.Minute)
	r.touch(shopPR)
	r.tick()
	if posts, asks := r.sums.postsOf(), r.sums.asksOf(); len(posts) != 2 || len(asks) != 1 {
		t.Fatalf("posts %d, asks %+v: want the answer again and alice asked once at the head", len(posts), asks)
	}
}

// The review request's guards: the fixer acting as your gh identity posts
// the answer as you and asks no review (an event says why); GitHub listing
// alice as requested already, a newer review of hers than the summary
// answered, and a PR GitHub shows closed ask none either. Mutant per guard.
func TestTheReviewRequestGoesOutAsTheAppAloneAndOnlyWhenNeeded(t *testing.T) {
	for _, tc := range []struct {
		name, identity string
		edit           func(r *summaryRig)
		why            string
	}{
		{name: "a gh fixer", identity: "zhuravel", why: "the fixer posts as you (a gh identity)"},
		{name: "already requested", identity: "fixer-app", edit: func(r *summaryRig) { r.sums.pull.RequestedReviewers = []string{"alice"} }},
		{name: "a newer review of hers", identity: "fixer-app", edit: func(r *summaryRig) {
			r.threads.reviews[7] = append(r.threads.reviews[7], github.Review{DatabaseID: colleagueReview + 1, State: "COMMENTED",
				URL: shopPage + "#pullrequestreview-4100000701", SubmittedAt: r.reviewAt.Add(time.Hour), AuthorLogin: "alice", AuthorType: "User",
				AuthorAssociation: "MEMBER"})
		}},
		{name: "a closed PR", identity: "fixer-app", edit: func(r *summaryRig) { r.sums.pull.State = "closed" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSummaryRig(t, tc.identity)
			r.judged(r.reviewAt)
			r.threads.set(7, r.reviewThread(4300000001, "app/models/offer.rb", fixedBy(tc.identity)),
				r.reviewThread(4300000101, "app/models/cart.rb", wontFixBy(tc.identity)))
			if tc.edit != nil {
				r.threads.mu.Lock()
				r.sums.mu.Lock()
				tc.edit(r)
				r.sums.mu.Unlock()
				r.threads.mu.Unlock()
			}
			r.tick()
			if posts := r.sums.postsOf(); len(posts) != 1 || posts[0].identity != tc.identity {
				t.Fatalf("posts %+v, want the answer as %s", posts, tc.identity)
			}
			if asks := r.sums.asksOf(); len(asks) != 0 {
				t.Fatalf("review requests %+v, want none", asks)
			}
			if tc.why != "" {
				if evs := r.eventsWith("fix.review_request", tc.why); len(evs) != 1 {
					t.Errorf("fix.review_request %+v, want why", r.events(0, "fix.review_request"))
				}
			}
		})
	}
}

// What gets no answer: a summary no fixer judged to ask for nothing (it
// asks something of its own: the fixer left it under Needs you, or waiting
// for the author), a summary its reviewer edited after the judgment (a new
// text no fixer read), a bot's review, a review with no inline thread, and
// one a thread of which has no answer yet. The summary still waits for you
// as before. Mutants: the judgment not required; its text's time not
// compared; the bot check cut; the answer posted before every thread has
// its answer.
func TestASummaryWithoutAFixersJudgmentOfItsTextGetsNoAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *summaryRig)
	}{
		{name: "no judgment", edit: func(*summaryRig) {}},
		{name: "edited after the judgment", edit: func(r *summaryRig) {
			r.judged(r.reviewAt)
			r.threads.mu.Lock()
			r.threads.reviews[7][0].EditedAt = r.reviewAt.Add(time.Hour)
			r.threads.mu.Unlock()
		}},
		{name: "a bot's review", edit: func(r *summaryRig) {
			r.judged(r.reviewAt)
			r.threads.mu.Lock()
			r.threads.reviews[7][0].AuthorLogin, r.threads.reviews[7][0].AuthorType = "lint-bot", "Bot"
			r.threads.mu.Unlock()
		}},
		{name: "no inline thread", edit: func(r *summaryRig) {
			r.judged(r.reviewAt)
			r.threads.set(7)
		}},
		{name: "a thread with no answer yet", edit: func(r *summaryRig) {
			r.judged(r.reviewAt)
			r.threads.set(7, r.reviewThread(4300000001, "app/models/offer.rb", fixedReply), r.reviewThread(4300000101, "app/models/cart.rb"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSummaryRig(t, "fixer-app")
			r.threads.set(7, r.reviewThread(4300000001, "app/models/offer.rb", fixedReply), r.reviewThread(4300000101, "app/models/cart.rb", wontFixReply))
			tc.edit(r)
			r.tick()
			if posts, asks := r.sums.postsOf(), r.sums.asksOf(); len(posts) != 0 || len(asks) != 0 {
				t.Fatalf("posts %+v, asks %+v, want none", posts, asks)
			}
		})
	}
}

// The summary was handed to an earlier loop and waits for the author (the
// ledger marks it handed, and the loop's record keeps the remark's key as
// waiting), as from the live run's second cycle on: the fixer's judgment of
// it, kept by review id, still lets the look answer it once its threads
// are answered (the operator's decision), and nothing raises it. Mutant:
// a waiting summary left alone.
func TestAWaitingSummaryIsAnsweredOnceItsThreadsAre(t *testing.T) {
	r := newSummaryRig(t, "fixer-app")
	r.judged(r.reviewAt)
	w := r.work(r.w.ID)
	l, _, _ := r.e.readLoop(w)
	l.Waits = []string{fmt.Sprintf("remark:%d", colleagueReview)}
	if err := r.e.writeLoop(w, l); err != nil {
		t.Fatal(err)
	}
	r.threads.set(7, r.reviewThread(4300000001, "app/models/offer.rb", fixedReply), r.reviewThread(4300000101, "app/models/cart.rb", wontFixReply))
	r.tick()
	if posts := r.sums.postsOf(); len(posts) != 1 || posts[0].what != wantAnswer {
		t.Fatalf("posts %+v, want the answer", posts)
	}
	if raises := r.raises(); len(raises) != 0 {
		t.Errorf("raises %+v: the answered summary needs nobody", raises)
	}
}

// A thread of the review whose newest comment is its reviewer's own, after
// the fixer's answer, is not answered, and neither is one the fixer
// resolved with no answer; one its reviewer resolved is closed, and a
// thread the fixer took a default in says the default's outcome, never
// "fixed" or "won't fix" (FA7, FA13).
func TestTheAnswerReadsEachThreadOfTheReviewAsTheLookDoes(t *testing.T) {
	t.Run("the reviewer's word after the answer", func(t *testing.T) {
		r := newSummaryRig(t, "fixer-app")
		r.judged(r.reviewAt)
		r.threads.set(7, r.reviewThread(4300000001, "app/models/offer.rb", fixedReply, [2]string{"alice", "Still wrong for refunds."}))
		r.tick()
		if posts := r.sums.postsOf(); len(posts) != 0 {
			t.Fatalf("posts %+v, want none", posts)
		}
	})
	t.Run("resolved by the fixer with no answer", func(t *testing.T) {
		r := newSummaryRig(t, "fixer-app")
		r.judged(r.reviewAt)
		th := r.reviewThread(4300000001, "app/models/offer.rb")
		th.Resolved, th.ResolvedBy = true, "fixer-app[bot]"
		r.threads.set(7, th)
		r.tick()
		if posts := r.sums.postsOf(); len(posts) != 0 {
			t.Fatalf("posts %+v, want none", posts)
		}
	})
	t.Run("resolved by its reviewer, and a default", func(t *testing.T) {
		r := newSummaryRig(t, "fixer-app")
		r.judged(r.reviewAt)
		w := r.work(r.w.ID)
		l, _, _ := r.e.readLoop(w)
		l.Defaults = []fixwork.DefaultCall{{Thread: 4300000101, URL: shopPage + "#discussion_r4300000101", Place: "app/models/cart.rb:10",
			At: r.clock.Now()}}
		if err := r.e.writeLoop(w, l); err != nil {
			t.Fatal(err)
		}
		resolved := r.reviewThread(4300000001, "app/models/offer.rb")
		resolved.Resolved, resolved.ResolvedBy = true, "alice"
		def := r.reviewThread(4300000101, "app/models/cart.rb", [2]string{"fixer-app", "Won't fix: default taken: kept the base's behavior.\n\n" +
			postreview.FixReplyMarker})
		r.threads.set(7, resolved, def)
		r.tick()
		want := "- " + shopPage + "#discussion_r4300000001: resolved by its reviewer\n- " + shopPage + "#discussion_r4300000101: default taken: " +
			"the fixer took the smaller, safer option; the author can pick the other one\n"
		if posts := r.sums.postsOf(); len(posts) != 1 || !strings.Contains(posts[0].what, want) {
			t.Fatalf("posts %+v, want the lines\n%s", posts, want)
		}
	})
}

// A thread is the review's by its first comment's review id (FA7): rev-ann's
// thread of another review, which has no answer yet, neither holds the
// answer to alice's summary back nor is listed in it. Mutant: the review id
// tie cut (every thread read as the review's: no answer).
func TestTheAnswerListsOnlyTheThreadsOfItsReview(t *testing.T) {
	r := newSummaryRig(t, "fixer-app")
	r.judged(r.reviewAt)
	other := thread(4300000201, "app/models/tax.rb", 12, r.reviewAt, []string{"rev-ann"}, "Is the rounding right here?")
	other.Comments[0].ReviewID = colleagueReview + 50
	r.threads.set(7, r.reviewThread(4300000001, "app/models/offer.rb", fixedReply), other,
		r.reviewThread(4300000101, "app/models/cart.rb", wontFixReply))
	r.tick()
	if posts := r.sums.postsOf(); len(posts) != 1 || posts[0].what != wantAnswer {
		t.Fatalf("posts %+v, want the answer over alice's two threads alone:\n%s", posts, wantAnswer)
	}
}

// The look answers a review body on your own PRs alone (FA8): on rev-ann's
// PR that the factory fixes, alice's summary, judged and with every thread
// answered, gets no answer and no review request. Mutant: the own-PR check
// cut (the answer posted).
func TestTheLookAnswersNoSummaryOnAPRThatIsNotYours(t *testing.T) {
	r := newSummaryRig(t, "fixer-app")
	r.edit(shopPR, func(l *FixLook) { l.PR.AuthorLogin = new("rev-ann") })
	r.judged(r.reviewAt)
	r.threads.set(7, r.reviewThread(4300000001, "app/models/offer.rb", fixedReply), r.reviewThread(4300000101, "app/models/cart.rb", wontFixReply))
	r.tick()
	if posts, asks := r.sums.postsOf(), r.sums.asksOf(); len(posts) != 0 || len(asks) != 0 {
		t.Fatalf("posts %+v, asks %+v on rev-ann's PR, want none", posts, asks)
	}
}

// Your stop holds the answer and the review request too (FE3 of the merge
// round with fixstart): it is your word to leave that head alone. Alice's
// change request, judged and with every thread answered, gets no answer and
// no request while your stop holds the head, a later look included, and
// gets both once the head moves. Mutant: the hold not read (the answer and
// the request at the stopped head).
func TestAStoppedHeadGetsNoSummaryAnswerUntilTheHoldEnds(t *testing.T) {
	r := newSummaryRig(t, "fixer-app")
	r.judged(r.reviewAt)
	r.threads.set(7, r.reviewThread(4300000001, "app/models/offer.rb", fixedReply), r.reviewThread(4300000101, "app/models/cart.rb", wontFixReply))
	w := r.work(r.w.ID)
	w.Head = headA
	if held := r.e.holdAutofix(r.ctx, w); held == "" { // fix_autofix_holds.go: your stop's hold, as stopFix writes it
		t.Fatal("no hold recorded")
	}
	r.tick()
	r.clock.Add(31 * time.Minute)
	r.touch(shopPR)
	r.tick()
	if posts, asks := r.sums.postsOf(), r.sums.asksOf(); len(posts) != 0 || len(asks) != 0 {
		t.Fatalf("posts %+v, asks %+v while your stop holds the head, want none", posts, asks)
	}
	if r.ledger().Stopped == nil {
		t.Fatal("the hold is gone at the stopped head")
	}
	r.edit(shopPR, func(l *FixLook) { *l = r.lookPR(shopPR, headB) })
	r.tick()
	if posts := r.sums.postsOf(); len(posts) != 1 || posts[0].what != wantAnswer {
		t.Fatalf("posts %+v at the new head, want the answer:\n%s", posts, wantAnswer)
	}
	if asks := r.sums.asksOf(); len(asks) != 1 || asks[0] != (summaryPost{identity: "fixer-app", what: "alice"}) {
		t.Fatalf("review requests %+v at the new head, want alice asked once as the App", asks)
	}
}

// summaryStep is the look's step over the shop PR as the summary rig's look
// would take it, with the loop's record as it is now.
func (r *summaryRig) summaryStep() *lookStep {
	r.t.Helper()
	w := r.work(r.w.ID)
	l, _, err := r.e.readLoop(w)
	if err != nil {
		r.t.Fatal(err)
	}
	r.fixes.mu.Lock()
	look := r.fixes.looks[shopPR]
	r.fixes.mu.Unlock()
	return &lookStep{c: &openCand{in: lookInput{w: w, loop: l, hasLoop: true}, look: look}}
}

// authorsReview is a review body of the PR's author, zhuravel, as the look's
// items would hold it, judged to ask for nothing on its text of at.
func authorsReview(at time.Time) fixwork.ExternalRemark {
	return fixwork.ExternalRemark{Kind: fixwork.ItemReview, ID: colleagueReview, URL: shopPage + "#pullrequestreview-4100000700", Author: "zhuravel",
		State: "CHANGES_REQUESTED", Body: colleagueSummary, Latest: at}
}

// Never the PR's author's own review body (FA8): the look's read leaves
// your own review out of its items, and the answer refuses it besides, so
// a read that held it, judged and with its threads answered, answers
// nothing. Mutant: the author check cut (the answer posted).
func TestTheLookAnswersNoReviewBodyOfThePRsAuthor(t *testing.T) {
	r := newSummaryRig(t, "fixer-app")
	r.judged(r.reviewAt)
	read := externalRead{items: fixwork.ExternalItems{Conversation: []fixwork.ExternalRemark{authorsReview(r.reviewAt)}},
		threads: []github.Thread{r.reviewThread(4300000001, "app/models/offer.rb", fixedReply), r.reviewThread(4300000101, "app/models/cart.rb",
			wontFixReply)}}
	r.e.answerSummaries(r.ctx, r.summaryStep(), &read)
	if posts, asks := r.sums.postsOf(), r.sums.asksOf(); len(posts) != 0 || len(asks) != 0 {
		t.Fatalf("posts %+v, asks %+v for your own review, want none", posts, asks)
	}
}

// The review request never asks the PR's author (FA8), whatever review it
// follows. Mutant: the author check cut (zhuravel asked).
func TestTheReviewRequestNeverAsksThePRsAuthor(t *testing.T) {
	r := newSummaryRig(t, "fixer-app")
	r.fixes.mu.Lock()
	fp := r.fixes.looks[shopPR].fixPR()
	r.fixes.mu.Unlock()
	r.e.askReviewAgain(r.ctx, r.work(r.w.ID), fp, "fixer-app", authorsReview(r.reviewAt), nil)
	if asks := r.sums.asksOf(); len(asks) != 0 {
		t.Fatalf("review requests %+v, want none of the PR's author", asks)
	}
	r.e.askReviewAgain(r.ctx, r.work(r.w.ID), fp, "fixer-app", fixwork.ExternalRemark{Kind: fixwork.ItemReview, ID: colleagueReview,
		URL: shopPage + "#pullrequestreview-4100000700", Author: "alice", Latest: r.reviewAt}, nil)
	if asks := r.sums.asksOf(); len(asks) != 1 || asks[0].what != "alice" {
		t.Fatalf("review requests %+v, want alice asked: the same call asks a colleague", asks)
	}
}

// The settle keeps a fixer's judgment of a review body by its id, at the
// time of the text its file handed it open: `asks for nothing` is kept, a
// later judgment that it asks something drops it, and a body the fixer was
// given waiting for the author, or answered, is no judgment and keeps what
// the record had (FA6).
func TestTheSettleKeepsTheFixersJudgmentOfASummaryByReviewID(t *testing.T) {
	at := time.Date(2026, 11, 19, 9, 30, 0, 0, time.UTC)
	open := fixwork.ExternalItems{Conversation: []fixwork.ExternalRemark{{Kind: fixwork.ItemReview, ID: colleagueReview, State: "CHANGES_REQUESTED",
		CreatedAt: at.Format(time.RFC3339)}}}
	waiting := open
	waiting.Conversation = []fixwork.ExternalRemark{open.Conversation[0]}
	waiting.Conversation[0].Waits = true
	now := at.Add(time.Hour)
	got := judgedNow(nil, []string{"4100000700 alice review: no reply: asks for nothing"}, open, true, now)
	if len(got) != 1 || got[0].Review != colleagueReview || !got[0].Text.Equal(at) {
		t.Fatalf("judged %+v, want alice's summary at its text's time", got)
	}
	if kept := judgedNow(got, []string{"4100000700 alice review: no reply: waits for the author"}, waiting, true, now); len(kept) != 1 {
		t.Errorf("a waiting body's line dropped the judgment: %+v", kept)
	}
	if kept := judgedNow(got, []string{"4100000700 alice review: no reply: asks for nothing"}, waiting, true, now.Add(time.Hour)); len(kept) != 1 ||
		!kept[0].At.Equal(got[0].At) {
		t.Errorf("a waiting body's line made a judgment of its own: %+v", kept)
	}
	if dropped := judgedNow(got, []string{"4100000700 alice review: no reply: under Needs you"}, open, true, now); len(dropped) != 0 {
		t.Errorf("a body judged to ask something kept the judgment: %+v", dropped)
	}
	if none := judgedNow(nil, []string{"4100000700 alice review: no reply: asks for nothing"}, open, false, now); len(none) != 0 {
		t.Errorf("a turn without its file judged %+v", none)
	}
}

// The settle reads the fixer's "## Other reviewers" for its judgment of a
// person's review body the turn's file handed it open, and keeps it in the
// loop's record by the review's id, at the text's time, which the next
// loop carries: the look answers the body on it later.
func TestTheSettleRecordsTheFixersJudgmentThatASummaryAsksForNothing(t *testing.T) {
	r := newSettleRig(t)
	at := t0.Add(-3 * time.Hour)
	r.threads.mu.Lock()
	r.threads.reviews[7] = []github.Review{{DatabaseID: colleagueReview, State: "CHANGES_REQUESTED", Body: colleagueSummary,
		URL: shopPage + "#pullrequestreview-4100000700", SubmittedAt: at, AuthorLogin: "alice", AuthorType: "User", AuthorAssociation: "MEMBER"}}
	r.threads.mu.Unlock()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.report(run, nil)
	b, err := os.ReadFile(r.reportOf(run))
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, []byte("## Other reviewers\n- 4100000700 alice review: no reply: asks for nothing\n")...)
	if err := os.WriteFile(r.reportOf(run), b, 0o600); err != nil {
		t.Fatal(err)
	}
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	l := r.loop(w.ID)
	if len(l.Judged) != 1 || l.Judged[0].Review != colleagueReview || !l.Judged[0].Text.Equal(at) {
		t.Fatalf("the loop's judgments %+v, want alice's summary at %s", l.Judged, at)
	}
	next, err := r.e.nextLoop(r.work(w.ID), "magnum fix", r.clock.Now())
	if err != nil || len(next.Judged) != 1 {
		t.Fatalf("the next loop's judgments %+v, %v: want the judgment carried", next.Judged, err)
	}
}
