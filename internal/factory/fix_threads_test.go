package factory

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// shopPage is the shop PR's page, as magnum's registry has it.
const shopPage = "https://github.com/example/shop/pull/7"

// shopShown is the shop PR's page as the factory's events show it (its host
// scrubbed).
const shopShown = "https://<host>/example/shop/pull/7"

// fakeThreads is GitHub as the fix lane reads a PR's threads, reviews and
// conversation by identity (PRThreads): what each PR shows (threads,
// reviews, comments, by number), err failing every read, block holding a
// read until its context ends, the rate each identity's reads showed
// (rates), and each read made (reads: the identity and what it read, and
// whether its context had a deadline).
type fakeThreads struct {
	mu       sync.Mutex
	threads  map[int][]github.Thread
	reviews  map[int][]github.Review
	comments map[int][]github.PRComment
	err      error
	block    bool
	rates    map[string]github.RateLimit
	reads    []threadRead
	// onRead runs at each read, before it answers (what it reads).
	onRead func(what string)
	// cut has GitHub list the review threads cut short (complete false).
	cut bool
	// heads are the PRs' heads as GitHub shows them, by number.
	heads map[int]string
	// errOn, when set, has err fail only the reads of what it names.
	errOn string
}

// threadRead is one read of the fake: the identity, what ("threads",
// "reviews", "comments") and whether its context had a deadline.
type threadRead struct {
	identity, what string
	bounded        bool
}

func newFakeThreads() *fakeThreads {
	return &fakeThreads{threads: map[int][]github.Thread{}, reviews: map[int][]github.Review{}, comments: map[int][]github.PRComment{},
		heads: map[int]string{}, rates: map[string]github.RateLimit{}}
}

func (f *fakeThreads) Reader(name string) (ThreadReader, bool) {
	return fakeThreadReader{f: f, id: name}, true
}

func (f *fakeThreads) Rate(name string) (github.RateLimit, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rates[name]
	return r, ok
}

// read records a read of what as id and answers its error: f.err, or the
// context's end for a read that blocks.
func (f *fakeThreads) read(ctx context.Context, id, what string) error {
	_, bounded := ctx.Deadline()
	f.mu.Lock()
	f.reads = append(f.reads, threadRead{identity: id, what: what, bounded: bounded})
	block, err, on := f.block, f.err, f.onRead
	if f.errOn != "" && f.errOn != what {
		err = nil
	}
	f.mu.Unlock()
	if on != nil {
		on(what)
	}
	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	return err
}

// readsOf are the reads made so far.
func (f *fakeThreads) readsOf() []threadRead {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reads)
}

// set makes the PR number show threads.
func (f *fakeThreads) set(number int, threads ...github.Thread) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.threads[number] = threads
}

type fakeThreadReader struct {
	f  *fakeThreads
	id string
}

func (r fakeThreadReader) AllReviewThreads(ctx context.Context, _, _ string, number int) ([]github.Thread, bool, error) {
	if err := r.f.read(ctx, r.id, "threads"); err != nil {
		return nil, false, err
	}
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	out := slices.Clone(r.f.threads[number])
	for i := range out {
		out[i] = out[i].WithoutPushNotes() // as github.Client gives them
	}
	return out, !r.f.cut, nil
}

func (r fakeThreadReader) ReviewThreadsAtHead(ctx context.Context, owner, repo string, number int) ([]github.Thread, string, bool, error) {
	out, complete, err := r.AllReviewThreads(ctx, owner, repo, number)
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	return out, r.f.heads[number], complete, err
}

func (r fakeThreadReader) AllReviews(ctx context.Context, _, _ string, number int) ([]github.Review, bool, error) {
	if err := r.f.read(ctx, r.id, "reviews"); err != nil {
		return nil, false, err
	}
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	return slices.Clone(r.f.reviews[number]), true, nil
}

func (r fakeThreadReader) IssueComments(ctx context.Context, _, _ string, number int, stop func(github.PRComment) bool) ([]github.PRComment,
	bool, error) {
	if err := r.f.read(ctx, r.id, "comments"); err != nil {
		return nil, false, err
	}
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	all := r.f.comments[number]
	var out []github.PRComment
	for _, c := range slices.Backward(all) { // newest first, back to stop, as GitHub's client pages
		out = append(out, c)
		if stop != nil && stop(c) {
			break
		}
	}
	slices.Reverse(out)
	return out, true, nil
}

// GitHubLow is magnum's record of identity's run of low budget (lows).
func (f *fakeMagnumFixes) GitHubLow(_ context.Context, identity string) (engine.GitHubLow, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	low, ok := f.lows[identity]
	return low, ok, nil
}

// thread is a review thread of the shop PR: its first comment's id, at
// path:line, started at at by the first of authors and answered by the
// others a minute apart (bodies: the first's body, then the replies';
// "a reply" for any not given). "talkable" and a "-bot" login are bots,
// every other author a member of the repository.
func thread(id int64, path string, line int, at time.Time, authors []string, bodies ...string) github.Thread {
	t := github.Thread{ID: "PRRT_" + path, Path: path, Line: line, OriginalLine: line}
	for i, a := range authors {
		c := github.ThreadComment{ID: id + int64(i), AuthorLogin: a, AuthorType: "User", AuthorAssociation: "MEMBER", Body: "a reply",
			URL: fmt.Sprintf("%s#discussion_r%d", shopPage, id+int64(i)), CreatedAt: at.Add(time.Duration(i) * time.Minute)}
		if a == "talkable" || strings.HasSuffix(a, "-bot") {
			c.AuthorType, c.AuthorAssociation = "Bot", "NONE"
		}
		if i < len(bodies) {
			c.Body = bodies[i]
		}
		t.Comments = append(t.Comments, c)
	}
	return t
}

// magnumsThread is one of magnum's threads (started by the PR's identity,
// the talkable App) at path:line, resolved or not, with your replies.
func magnumsThread(id int64, path string, line int, at time.Time, resolved bool, replies ...string) github.Thread {
	authors := []string{"talkable"}
	for range replies {
		authors = append(authors, "zhuravel")
	}
	t := thread(id, path, line, at, authors, append([]string{"**[P1] the owner can be nil**"}, replies...)...)
	t.Resolved = resolved
	return t
}

// unpushedTurn starts the fixer's turn on shopPR and ends it with a report
// of no push and needs; it returns the work and the run.
func (r *settleRig) unpushedTurn(needs ...string) (registry.PRWork, string) {
	r.t.Helper()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.report(run, nil, needs...)
	r.rt.endFixer(run, store.RunEnded, "", false)
	return w, run
}

// The fix lane reads a PR's threads on GitHub as its watch's poll identity
// (the engine's fixReader: e.gh(watch.PollIdentity)), through
// Deps.Threads, never as your gh login (Deps.GitHub, whose ViewPR the
// settle's confirmation keeps): the poll identity's budget is magnum's
// polling budget, the App's own. The floor holds the reads, as magnum's
// fix loop waits on its meter (githubLow): while magnum's record of the
// identity's run of low budget (engine.KVGitHubLow) or the rate the
// factory's own client of it showed at its last read is below [github]
// budget_floor within its reset, the settle waits (said once), and reads
// once the reset passed. A watch that polls as another identity than it
// reviews as (poll_identity, as the operator's watches poll as the App)
// has every read, and the floor's record and rate, as its poll identity.
func TestTheFactorysThreadReadsGoAsThePollIdentity(t *testing.T) {
	record := func(r *settleRig, id string) {
		r.fixes.mu.Lock()
		defer r.fixes.mu.Unlock()
		r.fixes.lows[id] = engine.GitHubLow{Since: t0, Remaining: 312, Limit: 5000, Floor: 500, Until: r.clock.Now().Add(20 * time.Minute)}
	}
	rate := func(r *settleRig, id string) {
		r.threads.mu.Lock()
		defer r.threads.mu.Unlock()
		r.threads.rates[id] = github.RateLimit{Limit: 5000, Remaining: 312, ResetAt: r.clock.Now().Add(20 * time.Minute)}
	}
	for _, tc := range []struct {
		name string
		poll string // the watch's poll_identity ("": none, it polls as its identity, talkable-app)
		low  func(r *settleRig, id string)
		// fine sets a reading of the budget that is no wait.
		fine func(r *settleRig, id string)
	}{
		{name: "the budget is fine"},
		{name: "the factory's rate at the floor, no wait", fine: func(r *settleRig, id string) { // the engine's Remaining < floor
			r.threads.mu.Lock()
			defer r.threads.mu.Unlock()
			r.threads.rates[id] = github.RateLimit{Limit: 5000, Remaining: 500, ResetAt: r.clock.Now().Add(20 * time.Minute)}
		}},
		{name: "magnum's record of a run of low budget", low: record},
		{name: "the rate the factory's own read showed", low: rate},
		{name: "a poll identity apart from the watch's identity, magnum's record of it low", poll: "poller", low: record},
		{name: "a poll identity apart from the watch's identity, the factory's rate of it low", poll: "poller", low: rate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.cfg.GitHub.BudgetFloor = 500
			id := cmp.Or(tc.poll, "talkable-app")
			r.cfg.Watches[len(r.cfg.Watches)-1].PollIdentity = tc.poll
			r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, t0.Add(-time.Hour), true))
			w, _ := r.unpushedTurn("2101 P1 app/models/offer.rb:42: not fixed. Which of the two owners wins?")
			views, started := r.gh.views, len(r.threads.readsOf()) // the start's read of the other reviewers' items
			if tc.low != nil {
				tc.low(r, id)
				r.fixTick()
				r.clock.Add(time.Minute)
				r.fixTick()
				if reads := r.threads.readsOf()[started:]; len(reads) != 0 {
					t.Fatalf("reads %+v below the floor, want none", reads)
				}
				if evs := r.eventsWith("fix.waits", "its settle waits to read the PR's threads on GitHub: github budget: "+id+" at 312 points"); len(evs) != 1 {
					t.Fatalf("fix.waits %+v, want the wait said once", r.events(0, "fix.waits"))
				}
				if got := r.work(w.ID); got.Phase != registry.PRWorkFixing || !got.Leased(r.clock.Now()) {
					t.Fatalf("below the floor the loop is %s, want fixing under its lease", got.Phase)
				}
				r.clock.Add(20 * time.Minute) // the reset passed
			}
			if tc.fine != nil {
				tc.fine(r, id)
			}
			r.fixTick()
			if tc.low == nil {
				if evs := r.eventsWith("fix.waits", "github budget"); len(evs) != 0 {
					t.Fatalf("fix.waits %+v, want no wait for the budget", evs)
				}
			}
			for _, rd := range r.threads.readsOf() { // the start's and the settle's
				if rd.identity != id || !rd.bounded {
					t.Fatalf("read %+v, want each as the poll identity %s, under a deadline", rd, id)
				}
			}
			reads := r.threads.readsOf()[started:]
			var threads []threadRead
			for _, rd := range reads {
				if rd.what == "threads" {
					threads = append(threads, rd)
				}
			}
			if len(threads) != 1 {
				t.Fatalf("reads %+v, want one of the threads at the settle", reads)
			}
			r.gh.mu.Lock()
			got := r.gh.views - views
			r.gh.mu.Unlock()
			if got > 1 {
				t.Fatalf("your gh client read the PR %d times at the settle, want only the end's look at its head", got)
			}
			if evs := r.eventsWith("fix.calls_settled", "1 finding left to you is resolved in magnum's thread and asks nothing (read from the github)"); len(evs) != 1 {
				t.Fatalf("fix.calls_settled %+v, want the resolved thread named", r.events(0, "fix.calls_settled"))
			}
			if evs := r.events(0, "fix.needs_you"); len(evs) != 0 {
				t.Fatalf("fix.needs_you %+v for a call you resolved by hand", evs)
			}
			if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
				t.Fatalf("the loop is %s, want it ended with nothing left", got.Phase)
			}
		})
	}
}

// A read of the PR's threads that GitHub does not answer in time never
// holds the factory's tick: it runs under a deadline (fixReadFor), and a
// read cut by it is a read that failed, so the calls stay as the fixer's
// entries make them and nothing says a call settled (the engine's rule).
// The start's read of the other reviewers' items is bounded so too: the
// fixer starts without the file, answering magnum's findings alone.
func TestASlowThreadReadDoesNotHoldTheTick(t *testing.T) {
	block := func(r *settleRig) {
		r.e.fixReadBound = 50 * time.Millisecond
		r.threads.mu.Lock()
		defer r.threads.mu.Unlock()
		r.threads.block = true
	}
	tick := func(r *settleRig) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.fixTick()
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			r.t.Fatal("the tick waited for a read GitHub did not answer")
		}
	}
	t.Run("the start's read", func(t *testing.T) {
		r := newSettleRig(t)
		block(r)
		r.fixes.handOver(shopPR)
		w := r.queueFix(shopPR, headA)
		tick(r)
		_, run := r.turnOf(w.ID)
		if reads := r.threads.readsOf(); len(reads) == 0 || slices.ContainsFunc(reads, func(rd threadRead) bool { return !rd.bounded }) {
			t.Fatalf("reads %+v, want each under a deadline", reads)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(r.reportOf(run)), fixwork.ExternalFile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("external file: %v, want none", err)
		}
		if evs := r.eventsWith("fix.external", "fx-fixer answers magnum's findings alone"); len(evs) != 1 {
			t.Fatalf("fix.external %+v, want the fixer started without the other reviewers' items", r.events(0, "fix.external"))
		}
	})
	t.Run("the settle's read", func(t *testing.T) {
		r := newSettleRig(t)
		r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, t0.Add(-time.Hour), true))
		w, run := r.unpushedTurn("2101 P1 app/models/offer.rb:42: not fixed. Which of the two owners wins?")
		started := len(r.threads.readsOf())
		block(r)
		tick(r)
		if reads := r.threads.readsOf()[started:]; len(reads) == 0 || reads[0].what != "threads" || slices.ContainsFunc(reads, func(rd threadRead) bool {
			return !rd.bounded || rd.what == "threads" && rd != reads[0]
		}) {
			t.Fatalf("reads %+v, want one of the threads, each under a deadline", reads)
		}
		if evs := r.events(0, "fix.calls_settled"); len(evs) != 0 {
			t.Fatalf("fix.calls_settled %+v on a read that timed out", evs)
		}
		want := "the fixer declined it; reply won't fix at " + shopShown + "#discussion_r2101, or `magnum fix example/shop#7` sends it back; " +
			"details: " + r.reportOf(run)
		if evs := r.eventsWith("fix.needs_you", want); len(evs) != 1 {
			t.Fatalf("fix.needs_you %+v, want the call kept: %q", r.events(0, "fix.needs_you"), want)
		}
		if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
			t.Fatalf("the loop is %s, want held for you", got.Phase)
		}
	})
}

// The ports of fix_calls_test's reads of magnum's threads on GitHub at the
// settle, where no re-review read them after the fixer's report.

// A thread of magnum's that GitHub shows open with the answer the call asks
// for ("Fixed in" for a fix) asks only for the resolution at the settle,
// and the loop keeps that call for its re-review's end.
func TestAnAnsweredOpenThreadOfMagnumsReviewAsksOnlyToResolveIt(t *testing.T) {
	r := newSettleRig(t)
	r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, t0.Add(-time.Hour), false,
		"Fixed in bbbbbbb: the owner is checked before the total."))
	w, run := r.pushedTurn("2101 P1 app/models/offer.rb:42: fixed in bbbbbbb. Resolving the thread failed.")
	r.fixTick()
	resolve := "resolve magnum's thread, already answered: " + shopShown + "#discussion_r2101"
	want := "fix: " + resolve + "; details: " + r.reportOf(run) + "; the re-review of bbbbbbb runs first"
	if evs := r.eventsWith("fix.needs_you", want); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want %q", r.events(0, "fix.needs_you"), want)
	}
	if evs := r.eventsWith("fix.calls_settled", "1 finding left to you is answered in magnum's thread and asks only for the resolution"); len(evs) != 1 {
		t.Fatalf("fix.calls_settled %+v", r.events(0, "fix.calls_settled"))
	}
	if l := r.loop(w.ID); !slices.Equal(l.Answered, []string{"2101"}) || len(l.NeedsYou) != 1 {
		t.Fatalf("the loop keeps %q answered %q, want the call asking only for the resolution", l.NeedsYou, l.Answered)
	}
}

// A thread of magnum's that you resolved by hand, with no reply, asks
// nothing any more, for a finding the fixer declined as for one it fixed,
// while one still open without an answer keeps its call.
func TestAThreadTheOperatorResolvedByHandDropsItsCall(t *testing.T) {
	r := newSettleRig(t)
	r.magnumThreads(headA, 2101, 2102, 2103)
	at := t0.Add(-time.Hour)
	r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, at, true), magnumsThread(2102, "app/models/offer.rb", 43, at, true),
		magnumsThread(2103, "app/models/offer.rb", 44, at, false))
	w, run := r.pushedTurn("2101 P1 app/models/offer.rb:42: not fixed. Which of the two owners wins?",
		"2102 P2 app/models/offer.rb:43: fixed in bbbbbbb. The reply failed.",
		"2103 P2 app/models/offer.rb:44: fixed in bbbbbbb. The reply failed.")
	r.fixTick()
	want := "fix: reply fixed in bbbbbbb in magnum's thread and resolve it: " + shopShown + "#discussion_r2103; details: " + r.reportOf(run) +
		"; the re-review of bbbbbbb runs first"
	if evs := r.eventsWith("fix.needs_you", want); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want %q", r.events(0, "fix.needs_you"), want)
	}
	if l := r.loop(w.ID); !slices.Equal(l.NeedsYou, []string{"2103 P2 app/models/offer.rb:44: fixed in bbbbbbb. The reply failed."}) {
		t.Fatalf("the loop keeps %q for its end, want the open thread's entry alone", l.NeedsYou)
	}
	if evs := r.eventsWith("fix.calls_settled", "2 findings left to you are resolved in magnum's threads and ask nothing"); len(evs) != 1 {
		t.Fatalf("fix.calls_settled %+v", r.events(0, "fix.calls_settled"))
	}

	// A call a later cycle carries is read again as magnum's threads show
	// it at the settle where the loop ends (freshCarried): one you resolved
	// by hand during that cycle asks nothing (the review of T4a.3a, its
	// P3-8).
	t.Run("a carried call", func(t *testing.T) {
		r := newSettleRig(t)
		r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, at, false))
		w, run := r.carriedToCycle2("2101 P1 app/models/offer.rb:42: not fixed. Which of the two owners wins?", nil)
		r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, at, true)) // you resolved it by hand during cycle 2
		asked := len(r.events(0, "fix.needs_you"))                                 // cycle 1's, with its re-review to run first
		r.report(run, nil)
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		if evs := r.events(0, "fix.needs_you"); len(evs) != asked {
			t.Fatalf("fix.needs_you %+v for a carried call you resolved", evs[asked:])
		}
		if l := r.loop(w.ID); len(l.Carried) != 0 || len(l.Calls) != 0 || len(r.reqs.attentions(t)) != 0 || r.work(w.ID).Phase != registry.PRWorkIdle {
			t.Fatalf("the loop's end carries %+v, calls %v, phase %s: want nothing asked of the resolved thread", l.Carried, l.Calls, r.work(w.ID).Phase)
		}
	})
}

// When GitHub cannot list the threads at the settle, every call stays as the
// fixer's entries make it, and nothing says a call settled.
func TestAFailedThreadsReadKeepsTheCalls(t *testing.T) {
	r := newSettleRig(t)
	r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, t0.Add(-time.Hour), true))
	r.threads.mu.Lock()
	r.threads.err = errors.New("HTTP 502")
	r.threads.mu.Unlock()
	_, run := r.pushedTurn("2101 P1 app/models/offer.rb:42: fixed in bbbbbbb. The reply failed.")
	r.fixTick()
	want := "fix: reply fixed in bbbbbbb in magnum's thread and resolve it: " + shopShown + "#discussion_r2101; details: " + r.reportOf(run) +
		"; the re-review of bbbbbbb runs first"
	if evs := r.eventsWith("fix.needs_you", want); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want %q", r.events(0, "fix.needs_you"), want)
	}
	if evs := r.events(0, "fix.calls_settled"); len(evs) != 0 {
		t.Fatalf("a failed read settled a call: %+v", evs)
	}
}

// A call kept for the re-review asks nothing at the loop's end once GitHub
// shows its thread of magnum's resolved, when no re-review read the
// threads after the fixer's report (the engine's freshNeedsYou at
// continueFixLoop): the loop's end reads the threads once, as the poll
// identity, and a clean re-review then ends the loop as done. With every
// call settled at the settle, nothing needs you there either.
func TestTheLoopsEndReadsMagnumsThreadsOnGitHub(t *testing.T) {
	r := newSettleRig(t)
	at := t0.Add(-time.Hour)
	r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, at, false))
	w, _ := r.pushedTurn("2101 P1 app/models/offer.rb:42: not fixed. Which of the two owners wins?")
	ref := r.inReview(w)
	if l := r.loop(w.ID); len(l.NeedsYou) != 1 {
		t.Fatalf("the loop keeps %q for its end, want the open call", l.NeedsYou)
	}
	r.magnumReviews(headB, [4]int{})
	r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, at, true)) // you resolved it by hand meanwhile
	r.fixes.endReReview(ref, "posted", "")
	r.fixTick()
	if a := r.reqs.attentions(t); len(a) != 0 || r.work(w.ID).Phase != registry.PRWorkIdle {
		t.Fatalf("attention requests %+v, phase %s; want none and the loop done", a, r.work(w.ID).Phase)
	}
	if evs := r.eventsWith("fix.done", "clean after 1 fix cycle"); len(evs) != 1 {
		t.Fatalf("fix.done %+v", r.events(0, "fix.done"))
	}
	var threads []threadRead
	for _, rd := range r.threads.readsOf() {
		if rd.what == "threads" {
			threads = append(threads, rd)
		}
	}
	if len(threads) != 3 || threads[2].identity != "talkable-app" { // the start's, the settle's and the loop end's
		t.Fatalf("reads of the threads %+v, want the start's, the settle's and the loop end's, as the poll identity", threads)
	}

	t.Run("every call settled at the settle", func(t *testing.T) {
		r := newSettleRig(t)
		r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, t0.Add(-time.Hour), true))
		w, _ := r.pushedTurn("2101 P1 app/models/offer.rb:42: not fixed. Which owner wins?")
		ref := r.inReview(w)
		if evs := r.events(0, "fix.needs_you"); len(evs) != 0 {
			t.Fatalf("fix.needs_you %+v for a call you settled", evs)
		}
		r.magnumReviews(headB, [4]int{})
		r.fixes.endReReview(ref, "posted", "")
		r.fixTick()
		if evs := r.eventsWith("fix.done", "clean after 1 fix cycle"); len(evs) != 1 {
			t.Fatalf("fix.done %+v, want the clean re-review to end the loop with no call left", r.events(0, "fix.done"))
		}
	})
}

// ThreadClients makes one client per identity, at its first use, and keeps
// the tightest rate limit its GraphQL answers showed (its Meter, which it
// sets, the client's own kept): that reading is the factory's half of the
// floor (threadsLow). A client that cannot be made reads nothing.
func TestThreadClientsKeepTheRateTheirReadsShowed(t *testing.T) {
	now := t0
	made := 0
	var heard []github.Call
	c := NewThreadClients(func(name string) (*github.Client, error) {
		if name == "nobody" {
			return nil, errors.New("no [[identity]] named nobody")
		}
		made++
		return &github.Client{Meter: func(call github.Call) { heard = append(heard, call) }}, nil
	}, func() time.Time { return now }, nil)
	rd, ok := c.Reader("talkable-app")
	again, _ := c.Reader("talkable-app")
	if !ok || rd != again || made != 1 {
		t.Fatalf("readers %v %v (%d made), want one client kept", rd, again, made)
	}
	if _, ok := c.Reader("nobody"); ok {
		t.Fatal("a reader of an identity whose client cannot be made")
	}
	if _, ok := c.Rate("talkable-app"); ok {
		t.Fatal("a rate before any read")
	}
	gh := rd.(*github.Client)
	reset := now.Add(30 * time.Minute)
	gh.Meter(github.Call{GraphQL: true, Rate: github.RateLimit{Limit: 5000, Remaining: 900, ResetAt: reset}})
	gh.Meter(github.Call{GraphQL: true, Rate: github.RateLimit{Limit: 5000, Remaining: 1200, ResetAt: reset}}) // a call in flight answered late
	gh.Meter(github.Call{Kind: "rest"})                                                                        // a REST call shows no rate
	if r, ok := c.Rate("talkable-app"); !ok || r.Remaining != 900 || !r.ResetAt.Equal(reset) {
		t.Fatalf("the rate %+v (%v), want the tightest reading, 900 until the reset", r, ok)
	}
	// The reviews and comments lists are REST calls, whose core budget is
	// another than GraphQL's: a lower rate one shows is not kept, as the
	// engine's meter keeps the GraphQL rate alone.
	gh.Meter(github.Call{Kind: "rest", Rate: github.RateLimit{Limit: 5000, Remaining: 40, ResetAt: reset}})
	if r, ok := c.Rate("talkable-app"); !ok || r.Remaining != 900 {
		t.Fatalf("the rate %+v (%v) after a REST call showed 40, want the GraphQL reading, 900", r, ok)
	}
	if len(heard) != 4 {
		t.Fatalf("the client's own meter heard %d calls, want 4", len(heard))
	}
}

// A loop's end that has calls or optional calls to look at waits while
// the poll identity is below [github] budget_floor, as the settle does: it
// reads nothing, says so once (fix.waits) and stays in reviewing, and
// once the reset passed it reads the PR's threads once and ends (the
// review of T4a.3a, its P3-6; continueLoop's threadsWait).
func TestALoopsEndWaitsForTheBudget(t *testing.T) {
	for _, tc := range []struct {
		name string
		// toEnd runs a loop to its re-review, which ends posted: the loop's
		// end is next; it returns the work.
		toEnd func(r *settleRig) registry.PRWork
		ended func(r *settleRig, w registry.PRWork)
	}{
		{name: "a call left", toEnd: func(r *settleRig) registry.PRWork {
			r.threads.set(7, magnumsThread(2101, "app/models/offer.rb", 42, t0.Add(-time.Hour), false))
			w, _ := r.pushedTurn("2101 P1 app/models/offer.rb:42: not fixed. Which of the two owners wins?")
			ref := r.inReview(w)
			r.magnumReviews(headB, [4]int{})
			r.fixes.endReReview(ref, "posted", "")
			return w
		}, ended: func(r *settleRig, w registry.PRWork) {
			if got := r.work(w.ID).Phase; got != registry.PRWorkHeld || len(r.events(0, "fix.needs_you")) == 0 {
				r.t.Fatalf("the loop is %s, fix.needs_you %+v: want it held for the call", got, r.events(0, "fix.needs_you"))
			}
		}},
		{name: "only an optional call left", toEnd: func(r *settleRig) registry.PRWork {
			r.cfg.Pipeline.Autofix = config.AutofixOpen
			r.optionalReview(headA, optionalP3)
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.threads.set(7, magnumsThread(optionalThread, "app/models/offer.rb", 42, r.clock.Now().Add(-time.Hour), false))
			r.report(run, []string{headB[:7]})
			withOptional(r.t, r.reportOf(run), optionalEntry)
			r.setPRHead(headB, nil)
			r.rt.endFixer(run, store.RunEnded, "", false)
			ref := r.inReview(w)
			if l := r.loop(w.ID); len(l.Optional) != 1 || l.calls() {
				r.t.Fatalf("the loop's record %+v, want the optional call alone", l)
			}
			r.reReviewLeaves(0, 1)
			r.fixes.endReReview(ref, "posted", "")
			return w
		}, ended: func(r *settleRig, w registry.PRWork) {
			if got := r.work(w.ID).Phase; got != registry.PRWorkIdle || len(r.events(0, "fix.done")) != 1 {
				r.t.Fatalf("the loop is %s, fix.done %+v: want it done over your optional call", got, r.events(0, "fix.done"))
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.cfg.GitHub.BudgetFloor = 500
			w := tc.toEnd(r)
			r.threads.mu.Lock()
			r.threads.rates["talkable-app"] = github.RateLimit{Limit: 5000, Remaining: 312, ResetAt: r.clock.Now().Add(20 * time.Minute)}
			r.threads.mu.Unlock()
			started := len(r.threads.readsOf())
			r.fixTick()
			r.clock.Add(time.Minute)
			r.fixTick()
			if reads := r.threads.readsOf()[started:]; len(reads) != 0 {
				t.Fatalf("reads %+v below the floor, want none", reads)
			}
			if evs := r.eventsWith("fix.waits", "its loop's end waits to read the PR's threads on GitHub: github budget: talkable-app at 312 points"); len(evs) != 1 {
				t.Fatalf("fix.waits %+v, want the wait said once", r.events(0, "fix.waits"))
			}
			if got := r.work(w.ID).Phase; got != registry.PRWorkReviewing {
				t.Fatalf("below the floor the loop is %s, want it in reviewing", got)
			}
			r.clock.Add(20 * time.Minute) // the reset passed
			r.fixTick()
			if reads := r.threads.readsOf()[started:]; len(reads) != 1 || reads[0].what != "threads" || reads[0].identity != "talkable-app" {
				t.Fatalf("reads %+v after the reset, want one of the threads as the poll identity", reads)
			}
			tc.ended(r, w)
		})
	}
}
