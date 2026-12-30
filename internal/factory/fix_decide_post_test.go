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
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// The ports of the engine's tests of `magnum fix --decide` (fix_decide_test,
// fix_optional_test's decide): the factory's decide handler (fix_decide.go).

// fakeReplies is GitHub as the decide posts your replies, by identity
// (PRReplies): each post (posts: the identity, the thread, the body), err
// failing every post, and each reply that goes out added to its thread on
// the fake GitHub (threads) as the identity's login, now, as GitHub shows
// it after the post. errFrom, when set, has err fail only the posts from
// that one on (from 1). onPost, when set, runs after each post that went
// out (outside the lock): what the daemon meets right after it.
type fakeReplies struct {
	mu      sync.Mutex
	threads *fakeThreads
	cfg     *config.Config
	now     func() time.Time
	posts   []replyPost
	err     error
	errFrom int
	seq     int64
	onPost  func()
}

// replyPost is one post of the fake: who posted, in which thread, what.
type replyPost struct {
	identity string
	thread   int64
	body     string
}

func (f *fakeReplies) Replier(name string) (ThreadReplier, bool) {
	return fakeReplier{f: f, name: name}, true
}

// postsOf are the posts made so far.
func (f *fakeReplies) postsOf() []replyPost {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.posts)
}

type fakeReplier struct {
	f    *fakeReplies
	name string
}

func (r fakeReplier) ReplyToReviewComment(ctx context.Context, owner, repo string, number int, commentID int64, body string) (
	github.ReviewCommentReply, error) {
	reply, err := r.reply(ctx, owner, repo, number, commentID, body)
	r.f.mu.Lock()
	fn := r.f.onPost
	r.f.mu.Unlock()
	if err == nil && fn != nil {
		fn()
	}
	return reply, err
}

// reply is ReplyToReviewComment under the fake's lock.
func (r fakeReplier) reply(_ context.Context, _, _ string, number int, commentID int64, body string) (github.ReviewCommentReply, error) {
	f := r.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, replyPost{identity: r.name, thread: commentID, body: body})
	if f.err != nil && len(f.posts) >= f.errFrom {
		return github.ReviewCommentReply{}, f.err
	}
	f.seq++
	id := 4322470000 + f.seq
	login := r.name
	if ident := f.cfg.IdentityByName(r.name); ident != nil {
		login = ident.Login
	}
	reply := github.ThreadComment{ID: id, AuthorLogin: login, AuthorType: "User", AuthorAssociation: "OWNER", Body: body,
		URL: fmt.Sprintf("%s#discussion_r%d", shopPage, id), CreatedAt: f.now()}
	f.threads.mu.Lock()
	for i, th := range f.threads.threads[number] {
		if all := th.AllComments(); len(all) > 0 && all[0].ID == commentID {
			f.threads.threads[number][i].Comments = append(slices.Clone(th.Comments), reply)
		}
	}
	f.threads.mu.Unlock()
	return github.ReviewCommentReply{ID: id, URL: reply.URL, CreatedAt: reply.CreatedAt, AuthorLogin: login, AuthorType: "User"}, nil
}

// decideAsk asks the decide of replies on the shop PR (dry: its dry run;
// asked: the plan its y binds), and answers the request.
func (r *settleRig) decideAsk(dry bool, asked *FixAsked, replies ...FixDecision) registry.Request {
	r.t.Helper()
	return r.ask(ReqFixDecide, FixDecidePayload{PRRef: shopPR, Decide: replies, DryRun: dry, Asked: asked})
}

// keepStderr is your reply to rev-ann's thread that decides it.
var keepStderr = FixDecision{Thread: decideThread, Reply: "Keep stderr: fix the drop."}

// `magnum fix --decide <thread>="<text>"` (ReqFixDecide) posts your
// decision in the thread as you (the gh identity the fix role uses), then
// queues the loop in one step, whose fixer gets it as a decision. Its dry
// run posts nothing and answers its plan, whose y binds the threads and
// the PR's head (F3 of the brief check). fix.decided names the threads and
// the reply's link, never your words. The reply, made as the run starts,
// is never named as an unmarked reply of the fixer's (a gh fixer posts as
// you: the review of T4a.3a's mutant that names your decision unmarked).
func TestFixDecidePostsYourReplyThenStartsTheLoop(t *testing.T) {
	r := newSettleRig(t)
	r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "zhuravel" // a gh fixer: it posts as you, and the decide as its identity
	w := r.leftADecision()
	dry := r.decideAsk(true, nil, keepStderr)
	plan, ok := ParseFixPlan(dry.Result)
	if dry.State != registry.RequestDone || !ok || !strings.HasPrefix(plan.Text, "would reply in 1 thread as zhuravel, then queue a fix of ") {
		t.Fatalf("the dry run %s %q, want its plan", dry.State, dry.Result)
	}
	if plan.Asked.Head != headA || !slices.Equal(plan.Asked.Threads, []int64{decideThread}) || plan.Kind != ReqFixDecide {
		t.Fatalf("the plan asks about %+v, want the head and the thread", plan.Asked)
	}
	if posts := r.replies.postsOf(); len(posts) != 0 {
		t.Fatalf("the dry run posted %+v", posts)
	}
	q := r.decideAsk(false, &plan.Asked, keepStderr)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "replied in 1 thread as zhuravel: "+shopPage+"#discussion_r") ||
		!strings.Contains(q.Result, "queued a fix of example/shop#7") {
		t.Fatalf("the decide %s %q, want your reply posted and the fix queued", q.State, q.Result)
	}
	if posts := r.replies.postsOf(); len(posts) != 1 || posts[0] != (replyPost{identity: "zhuravel", thread: decideThread, body: keepStderr.Reply}) {
		t.Fatalf("posts %+v, want your reply in rev-ann's thread as zhuravel", posts)
	}
	if evs := r.eventsWith("fix.decided", "you decided: replied in 1 thread as zhuravel"); len(evs) != 1 || strings.Contains(evs[0].Text, "Keep stderr") {
		t.Fatalf("fix.decided %+v, want it, without your words", r.events(0, "fix.decided"))
	}
	r.fixTick()
	x := r.externalOf(w.ID)
	if len(x.Threads) != 1 || !x.Threads[0].Decision || !strings.HasPrefix(x.Threads[0].DecisionURL, shopPage+"#discussion_r43224700") {
		t.Fatalf("threads %+v, want your posted reply as your decision", x.Threads)
	}
	// The fixer builds it (its fix-marked reply as you), so the settle looks
	// for your replies without the marker: your decision is none of them.
	_, run := r.turnOf(w.ID)
	r.threads.mu.Lock()
	r.threads.threads[7][0] = youSay(r.threads.threads[7][0], 4322459000, "Fixed in 1a2b3c4: the drop is gone.\n\n"+postreview.FixReplyMarker,
		r.clock.Now())
	r.threads.mu.Unlock()
	r.report(run, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if evs := r.eventsWith("fix.decisions", "built your decision in 1 thread"); len(evs) != 1 {
		t.Fatalf("fix.decisions %+v", r.events(0, "fix.decisions"))
	}
	if evs := r.events(0, "fix.unmarked"); len(evs) != 0 {
		t.Fatalf("fix.unmarked %+v: your decision read as the fixer's reply", evs)
	}
}

// --decide answers a call the fixer made, and only then, and every refusal
// comes before any post (D2 and F1 of the brief check): a thread it made no
// call in, an empty or marked reply, a thread named twice, a loop at work,
// the fixer's answer since its call, no gh identity of yours, a PR that is
// not yours, the ask's own refusals (the fixer App's tokens, your opt-out),
// the floor, a drain (its dry run too, and one that began after the checks,
// right before the post), the threads that cannot be read, and a y bound to
// other threads or to a head that moved since its dry run: each is refused,
// and nothing is posted.
func TestFixDecideRefusals(t *testing.T) {
	keep := FixDecision{Thread: decideThread, Reply: "Keep it."}
	for _, tc := range []struct {
		name   string
		decide []FixDecision
		mod    func(r *settleRig, w registry.PRWork)
		// bind sends the y bound to the dry run's plan, made before mod.
		bind bool
		// asked, when set, edits the plan the y is bound to.
		asked func(a *FixAsked)
		// dry asks the dry run alone, after mod: it too is refused.
		dry  bool
		want string
	}{
		{name: "no call there", decide: []FixDecision{{Thread: 4322450001, Reply: "Keep it."}},
			want: "the fixer left you no call in thread 4322450001 (`magnum status example/shop#7` lists what it left); nothing was posted"},
		{name: "empty", decide: []FixDecision{{Thread: decideThread, Reply: "  "}}, want: "the reply in thread 4322458360 says nothing"},
		{name: "marked", decide: []FixDecision{{Thread: decideThread, Reply: "ok <!-- magnum:fix -->"}},
			want: "the reply in thread 4322458360 carries a magnum marker"},
		{name: "twice", decide: []FixDecision{keep, keep}, want: "thread 4322458360 is named twice"},
		{name: "a loop at work", decide: []FixDecision{keep}, mod: func(r *settleRig, w registry.PRWork) {
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, registry.PRWorkFixing, nil); err != nil {
				r.t.Fatal(err)
			}
		}, want: "a fix loop is at work on example/shop#7 (fixing, cycle 1)"},
		{name: "the fixer answered since its call", decide: []FixDecision{keep}, mod: func(r *settleRig, _ registry.PRWork) {
			r.threads.mu.Lock()
			r.threads.threads[7][0] = fixerSays(r.threads.threads[7][0], 4322459000, "Won't fix: a product choice.\n\n"+postreview.FixReplyMarker,
				r.clock.Now())
			r.threads.mu.Unlock()
		}, want: "the fixer left you no call in thread 4322458360"},
		// The fixer acts as its App, and the watch's operator identity (the
		// first gh identity: it reviews and polls as Apps) is someone else's.
		{name: "not as you", decide: []FixDecision{keep}, mod: func(r *settleRig, _ registry.PRWork) {
			r.cfg.Identities = append([]config.Identity{{Name: "alice-gh", Kind: "gh", Login: "alice"}}, r.cfg.Identities...)
		}, want: "no gh identity of zhuravel, the PR's author, to post your reply as"},
		{name: "not yours", decide: []FixDecision{keep}, mod: func(r *settleRig, _ registry.PRWork) {
			r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Author = "alice" })
		}, want: "example/shop#7 is alice's, not yours: your reply goes out as you"},
		{name: "the fixer App's tokens do not reach the repository", decide: []FixDecision{keep}, mod: func(r *settleRig, _ registry.PRWork) {
			for i := range r.cfg.Identities {
				if r.cfg.Identities[i].Name == "fixer-app" {
					r.cfg.Identities[i].TokenRepositories = []string{"site"}
				}
			}
		}, want: "the fixer App fixer-app's tokens do not reach example/shop"},
		{name: "your opt-out", decide: []FixDecision{keep}, mod: func(r *settleRig, _ registry.PRWork) {
			if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: fixwork.OffOnScreen}); q.State != registry.RequestDone {
				r.t.Fatalf("fix off %+v", q)
			}
		}, want: "you (on the screen) took example/shop#7 out of the factory's fixes"},
		{name: "below the floor", decide: []FixDecision{keep}, mod: func(r *settleRig, _ registry.PRWork) {
			r.cfg.GitHub.BudgetFloor = 500
			r.threads.mu.Lock()
			r.threads.rates["talkable-app"] = github.RateLimit{Limit: 5000, Remaining: 312, ResetAt: r.clock.Now().Add(time.Hour)}
			r.threads.mu.Unlock()
		}, want: "github budget: talkable-app at 312 points"},
		{name: "a drain", decide: []FixDecision{keep}, mod: func(r *settleRig, _ registry.PRWork) {
			r.e.draining.Store(true)
		}, want: "the factory drains for a restart"},
		{name: "a drain, its dry run", decide: []FixDecision{keep}, dry: true, mod: func(r *settleRig, _ registry.PRWork) {
			r.e.draining.Store(true)
		}, want: "the factory drains for a restart"},
		{name: "the threads cannot be read", decide: []FixDecision{keep}, mod: func(r *settleRig, _ registry.PRWork) {
			r.threads.mu.Lock()
			r.threads.err, r.threads.errOn = &github.APIError{Op: "review threads example/shop#7", Status: 502, Message: "Bad Gateway"}, "threads"
			r.threads.mu.Unlock()
		}, want: "example/shop#7: the other reviewers' threads could not be read (HTTP 502); nothing was posted"},
		{name: "a drain that began after the checks", decide: []FixDecision{keep}, mod: func(r *settleRig, _ registry.PRWork) {
			r.threads.mu.Lock()
			r.threads.onRead = func(string) { r.e.draining.Store(true) } // at the decide's read of the threads, its last check
			r.threads.mu.Unlock()
		}, want: "the factory drains for a restart"},
		// P3-5 of T4b's review: the calls the queued loop would ask come from
		// a record that does not read, so nothing is posted over it.
		{name: "the loop's record does not read", decide: []FixDecision{keep}, mod: func(r *settleRig, w registry.PRWork) {
			if err := os.WriteFile(r.e.loopPath(w), []byte(`{"work": 1, "counts": {"by_hand": 1`), 0o600); err != nil {
				r.t.Fatal(err)
			}
		}, want: "does not read (unexpected end of JSON input): it is kept as it is; repair it, or move it aside, and the fix goes on; nothing " +
			"was posted"},
		{name: "a y bound to other threads", decide: []FixDecision{keep}, bind: true, asked: func(a *FixAsked) { a.Threads = []int64{4322450001} },
			want: "the y was asked about replies in threads 4322450001, not in threads 4322458360"},
		{name: "the head moved since the dry run", decide: []FixDecision{keep}, bind: true, mod: func(r *settleRig, _ registry.PRWork) {
			r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = headC })
		}, want: "its head moved from aaaaaaa to ccccccc since you asked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w := r.leftADecision()
			var asked *FixAsked
			if tc.bind {
				dry := r.decideAsk(true, nil, tc.decide...)
				plan, ok := ParseFixPlan(dry.Result)
				if !ok {
					t.Fatalf("the dry run %s %q", dry.State, dry.Result)
				}
				asked = &plan.Asked
				if tc.asked != nil {
					tc.asked(asked)
				}
			}
			if tc.mod != nil {
				tc.mod(r, w)
			}
			q := r.decideAsk(tc.dry, asked, tc.decide...)
			if q.State != registry.RequestFailed || !strings.Contains(q.Result, tc.want) {
				t.Fatalf("the decide %s %q, want %q", q.State, q.Result, tc.want)
			}
			if posts := r.replies.postsOf(); len(posts) != 0 {
				t.Fatalf("a refused decide posted %+v", posts)
			}
			if got := r.work(w.ID); got.Phase == registry.PRWorkQueued {
				t.Fatalf("a refused decide queued a fix")
			}
		})
	}
}

// A decide that runs again after a crash (its request taken, its reply
// posted, its answer cut) posts no second reply: your reply in the thread,
// already your decision there, is the one it names, and it queues the fix
// (the engine's decidePlan.posted).
func TestADecideRunAgainPostsNoSecondReply(t *testing.T) {
	r := newSettleRig(t)
	w := r.leftADecision()
	r.decide(keepStderr.Reply) // the post of the decide before the crash
	q := r.decideAsk(false, nil, keepStderr)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "replied in 1 thread as zhuravel: "+shopPage+"#discussion_r4322458999") {
		t.Fatalf("the decide %s %q, want your reply already there named", q.State, q.Result)
	}
	if posts := r.replies.postsOf(); len(posts) != 0 {
		t.Fatalf("posts %+v, want no second reply", posts)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued {
		t.Fatalf("the fix is %s, want it queued", got.Phase)
	}

	// Your earlier reply in the thread, in other words, is no post of this
	// decide's: the re-run check compares the words too, so the new reply
	// goes out (the review of T4a.3a2, its P3-3).
	t.Run("your earlier reply in other words", func(t *testing.T) {
		r := newSettleRig(t)
		r.leftADecision()
		r.decide("Drop it: reply won't fix.")
		r.clock.Add(time.Minute)
		q := r.decideAsk(false, nil, keepStderr)
		if q.State != registry.RequestDone || strings.Contains(q.Result, "#discussion_r4322458999") {
			t.Fatalf("the decide %s %q, want your new reply posted, not the earlier one named", q.State, q.Result)
		}
		if posts := r.replies.postsOf(); len(posts) != 1 || posts[0].body != keepStderr.Reply {
			t.Fatalf("posts %+v, want your new reply posted", posts)
		}
	})
}

// A post that fails says which replies went out before it, and no loop is
// queued: with two replies whose second post fails, the first one's link
// after "posted before it:" (D2 of the brief check; the review of
// T4a.3a2, its P3-3).
func TestADecideWhosePostFailsQueuesNoLoop(t *testing.T) {
	r := newSettleRig(t)
	w := r.leftADecision()
	r.replies.mu.Lock()
	r.replies.err = errors.New("HTTP 502")
	r.replies.mu.Unlock()
	q := r.decideAsk(false, nil, keepStderr)
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "your reply in thread 4322458360 could not be posted: HTTP 502") ||
		!strings.Contains(q.Result, "no loop was queued") {
		t.Fatalf("the decide %s %q", q.State, q.Result)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
		t.Fatalf("the fix is %s, want the loop held as it was", got.Phase)
	}

	t.Run("two replies, the second post fails", func(t *testing.T) {
		r := newSettleRig(t)
		w := r.leftTwoDecisions()
		r.replies.mu.Lock()
		r.replies.err, r.replies.errFrom = errors.New("HTTP 502"), 2
		r.replies.mu.Unlock()
		q := r.decideAsk(false, nil, keepStderr, FixDecision{Thread: secondThread, Reply: "Keep the flag."})
		first := shopPage + "#discussion_r4322470001"
		if q.State != registry.RequestFailed || !strings.Contains(q.Result, "your reply in thread 4322458370 could not be posted: HTTP 502; "+
			"posted before it: "+first+"; no loop was queued") {
			t.Fatalf("the decide %s %q, want the failed post and the first reply's link before it", q.State, q.Result)
		}
		if posts := r.replies.postsOf(); len(posts) != 2 {
			t.Fatalf("posts %+v, want both tried", posts)
		}
		if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
			t.Fatalf("the fix is %s, want the loop held as it was", got.Phase)
		}
	})
}

// secondThread is rev-ann's second thread on the shop PR that the fixer
// leaves to you (leftTwoDecisions).
const secondThread = 4322458370

// leftTwoDecisions runs one loop on the shop PR whose fixer leaves rev-ann's
// two threads to you, decideThread and secondThread, with no push: the
// loop is held with a call to decide each.
func (r *settleRig) leftTwoDecisions() registry.PRWork {
	r.t.Helper()
	second := thread(secondThread, "lib/sandbox.rb", 190, t0.Add(-3*time.Hour), []string{"rev-ann"}, "Should this keep the flag?")
	r.threads.set(7, decideRoot(), second)
	w, _ := r.unpushedTurn(leftDecision, "4322458370 lib/sandbox.rb:190: not fixed. keeping the flag is a product choice")
	r.threads.set(7, decideRoot(), second)
	r.fixTick()
	if l := r.loop(w.ID); l.Attention == nil || len(l.Calls) != 2 {
		r.t.Fatalf("the held loop's record %+v, want the calls to decide both threads", l)
	}
	r.clock.Add(10 * time.Minute)
	return r.work(w.ID)
}

// A fix already in line is no refusal of a decide (concern 2 of the review
// of T4a.3a2, its P3-1): the queued fix only waits for a free loop, so the
// replies go out and the queued fix builds them, its file read at its
// start. The dry run says the fix in line builds them, the y posts once
// and leaves the fix queued at the newest head, and the queued fix's start
// marks your reply your decision, under a gh fixer (which posts as you).
func TestADecideOverAQueuedFixPostsAndTheQueuedFixBuildsIt(t *testing.T) {
	r := newSettleRig(t)
	r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "zhuravel"
	w := r.leftADecision()
	r.clock.Add(time.Minute)
	if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
		t.Fatal(err)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued {
		t.Fatalf("the fix asked over the held loop is %s, want queued", got.Phase)
	}
	r.clock.Add(time.Minute)
	dry := r.decideAsk(true, nil, keepStderr)
	plan, ok := ParseFixPlan(dry.Result)
	if dry.State != registry.RequestDone || !ok || !strings.HasSuffix(plan.Text, "then the fix of example/shop#7 in line builds them") {
		t.Fatalf("the dry run %s %q, want the fix in line to build them", dry.State, dry.Result)
	}
	q := r.decideAsk(false, &plan.Asked, keepStderr)
	if q.State != registry.RequestDone || len(r.replies.postsOf()) != 1 || !strings.Contains(q.Result, "it fixes the newest head") {
		t.Fatalf("the decide over a queued fix: %s %q, posts %+v; want your reply posted once and the fix kept in line", q.State, q.Result,
			r.replies.postsOf())
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Head != headA {
		t.Fatalf("the queued fix is %s at %s, want it queued at the newest head", got.Phase, got.Head)
	}
	r.clock.Add(time.Minute)
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkFixing {
		t.Fatalf("the queued fix is %s, want started", got.Phase)
	}
	x := r.externalOf(w.ID)
	if len(x.Threads) != 1 || !x.Threads[0].Decision || !strings.HasPrefix(x.Threads[0].DecisionURL, shopPage+"#discussion_r43224700") {
		t.Fatalf("threads %+v, want your posted reply as your decision", x.Threads)
	}
}

// Live on an own PR: the fixer left rev-ann's thread to you, you decided in
// that thread, and `magnum fix` ran, but your reply, the thread's last
// comment, made it "answered", so the fixer left it. The call, still asked
// by the held loop, makes your later reply a decision: the next loop hands
// it to the fixer as one. (The factory's loop works magnum's findings too:
// its ask still refuses a review that found nothing, T4d's.)
func TestMagnumFixHandsTheFixerYourDecision(t *testing.T) {
	r := newSettleRig(t)
	w := r.leftADecision()
	r.decide("Keep stderr: fix the drop.")
	r.nextLoop()
	x := r.externalOf(w.ID)
	if len(x.Threads) != 1 || !x.Threads[0].Decision || x.Threads[0].Answered || x.Threads[0].DecisionURL != shopPage+"#discussion_r4322458999" {
		t.Fatalf("threads %+v, want rev-ann's thread as your decision", x.Threads)
	}
}

// A reply of yours with no open call of the fixer's is still an answer: a
// thread whose call `magnum fix --done` lifted is left alone, and the
// decide refuses it.
func TestYourReplyWithNoOpenCallIsNoDecision(t *testing.T) {
	r := newSettleRig(t)
	w := r.leftADecision()
	r.decide("Keep stderr: fix the drop.")
	seen := fixwork.AttentionMessage(r.loop(w.ID).Attention.Why)
	if q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: seen}); q.State != registry.RequestDone {
		t.Fatalf("fix --done %s %q", q.State, q.Result)
	}
	if q := r.decideAsk(false, nil, keepStderr); q.State != registry.RequestFailed ||
		!strings.Contains(q.Result, "the fixer left you no call in thread 4322458360") {
		t.Fatalf("the decide %s %q, want no call left there", q.State, q.Result)
	}
	r.nextLoop()
	x := r.externalOf(w.ID)
	if len(x.Threads) != 1 || x.Threads[0].Decision || !x.Threads[0].Answered {
		t.Fatalf("threads %+v, want your reply an answer", x.Threads)
	}
}

// magnumsCallThread is magnum's thread on the shop PR whose finding's Fix
// ends with the author's call: the fixer leaves it to you.
const magnumsCallThread = 4302866759

// The fixer left you the author's call of magnum's own finding (a P2 in
// magnum's thread): the decide takes magnum's thread too, found through the
// fixer's calls, posts your reply there as you and queues the loop, whose
// external file hands the fixer your decision (decisions, never one of the
// other reviewers' threads). The fixer builds it, and the settle checks on
// GitHub that its reply is there: one there lifts the attention, and none
// puts the call back to you.
func TestFixDecideTakesMagnumsOwnAuthorsCall(t *testing.T) {
	decide := FixDecision{Thread: magnumsCallThread, Reply: "Keep the cap: reply won't fix."}
	held := func(r *settleRig) registry.PRWork {
		r.magnumThreads(headA, magnumsCallThread)
		r.threads.set(7, magnumsThread(magnumsCallThread, "app/models/offer.rb", 42, t0.Add(-time.Hour), false))
		w, _ := r.unpushedTurn("4302866759 P2 app/models/offer.rb:42: not fixed. This is the author's call: option A keeps the cap, option B lifts it")
		r.fixTick()
		if l := r.loop(w.ID); l.Attention == nil || !strings.Contains(l.Attention.Why, "decide magnum's P2 on app/models/offer.rb:42: ") {
			r.t.Fatalf("the held loop's attention %+v, want the call to decide magnum's finding", l.Attention)
		}
		r.clock.Add(10 * time.Minute)
		return w
	}
	for _, built := range []bool{true, false} {
		t.Run(map[bool]string{true: "built", false: "not built"}[built], func(t *testing.T) {
			r := newSettleRig(t)
			w := held(r)
			q := r.decideAsk(false, nil, decide)
			if q.State != registry.RequestDone || !strings.Contains(q.Result, "replied in 1 thread as zhuravel: "+shopPage+"#discussion_r") {
				t.Fatalf("the decide %s %q, want your reply posted and the fix queued", q.State, q.Result)
			}
			if posts := r.replies.postsOf(); len(posts) != 1 || posts[0].thread != magnumsCallThread {
				t.Fatalf("posts %+v, want your reply in magnum's thread", posts)
			}
			r.fixTick()
			x := r.externalOf(w.ID)
			if len(x.Threads) != 0 || len(x.Decisions) != 1 || x.Decisions[0].CommentID != magnumsCallThread || !x.Decisions[0].Decision {
				t.Fatalf("threads %+v, decisions %+v, want your decision in magnum's thread alone", x.Threads, x.Decisions)
			}
			_, run := r.turnOf(w.ID)
			if built {
				r.threads.mu.Lock()
				r.threads.threads[7][0] = fixerSays(r.threads.threads[7][0], 4302866900, "Won't fix: the cap stays (decided at "+
					x.Decisions[0].DecisionURL+").\n\n"+postreview.FixReplyMarker, r.clock.Now())
				r.threads.mu.Unlock()
			}
			r.report(run, nil)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			if built {
				if got := r.work(w.ID); got.Phase != registry.PRWorkIdle || len(r.lifts()) != 1 {
					t.Fatalf("the loop is %s with lifts %+v, want the attention lifted", got.Phase, r.lifts())
				}
				if evs := r.eventsWith("fix.decisions", "built your decision in 1 thread"); len(evs) != 1 {
					t.Fatalf("fix.decisions %+v", r.events(0, "fix.decisions"))
				}
				if evs := r.events(0, "fix.unmarked"); len(evs) != 0 {
					t.Fatalf("fix.unmarked %+v: your decision read as the fixer's reply", evs)
				}
				return
			}
			if l := r.loop(w.ID); l.Attention == nil || !strings.Contains(l.Attention.Why, "decide magnum's finding on app/models/offer.rb:42: ") {
				t.Fatalf("the loop's end %+v, want the call back to you", l.Attention)
			}
			if evs := r.eventsWith("fix.decisions", "1 decision goes back to you"); len(evs) != 1 {
				t.Fatalf("fix.decisions %+v", r.events(0, "fix.decisions"))
			}
		})
	}
}

// An optional call raises no attention, but it is still your call: the
// decide takes its thread (the loop's record of the optional calls dates
// it, as an attention dates the others), posts your choice there and
// queues the loop, whose fixer gets it as a decision (the port of
// fix_optional_test's test of this name).
func TestFixDecideTakesAnOptionalCall(t *testing.T) {
	r := newSettleRig(t)
	r.optionalReview(headA, optionalP3)
	th := magnumsThread(optionalThread, "app/models/offer.rb", 42, t0.Add(-time.Hour), false)
	th.Comments[0].Body = optionalP3
	r.threads.set(7, th)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.report(run, nil)
	withOptional(t, r.reportOf(run), optionalEntry)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle || len(r.loop(w.ID).Optional) != 1 {
		t.Fatalf("the loop is %s with optional calls %+v, want it ended with the P3 as an optional call", got.Phase, r.loop(w.ID).Optional)
	}
	r.clock.Add(10 * time.Minute)
	q := r.decideAsk(false, nil, FixDecision{Thread: optionalThread, Reply: "Take option A."})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "replied in 1 thread as zhuravel") {
		t.Fatalf("the decide %s %q, want your reply posted and the fix queued", q.State, q.Result)
	}
	r.fixTick()
	if x := r.externalOf(w.ID); len(x.Decisions) != 1 || x.Decisions[0].CommentID != optionalThread {
		t.Fatalf("decisions %+v, want your choice on the optional call", x.Decisions)
	}
}
