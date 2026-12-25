package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// LastReviews answers nothing: only pastOwnGH's PRs have older reviews.
func (g *fakeGH) LastReviews(ctx context.Context, owner, repo string, numbers []int) (map[int]github.ReviewWindow, error) {
	github.BetweenCalls(ctx)
	g.record(fmt.Sprintf("last_reviews:%s/%s:%v", owner, repo, numbers))
	return map[int]github.ReviewWindow{}, nil
}

// pastOwnGH is fakeGH with every review of #2 in reviews (oldest first), of
// which Details reads the last two and LastReviews the last ten, as GitHub's
// answers do. The reviews in notes (by ID) are seen notes, no activity.
type pastOwnGH struct {
	*fakeGH
	reviews []github.Remark
	notes   map[string]bool
	err     error // LastReviews fails
}

func (g *pastOwnGH) window(last int) github.ReviewWindow {
	var w github.ReviewWindow
	from := max(0, len(g.reviews)-last)
	w.Remarks = slices.Clone(g.reviews[from:])
	if from > 0 {
		w.From = g.reviews[from].At
	}
	for _, r := range w.Remarks {
		if !g.notes[r.ID] && r.At.After(w.ActivityAt) {
			w.ActivityAt = r.At
		}
	}
	return w
}

func (g *pastOwnGH) Details(ctx context.Context, owner, repo string, numbers []int) (map[int]github.PRDetails, []int, error) {
	out, missing, err := g.fakeGH.Details(ctx, owner, repo, numbers)
	if d, ok := out[2]; ok {
		d.AddReviews(g.window(2))
		out[2] = d
	}
	return out, missing, err
}

func (g *pastOwnGH) LastReviews(ctx context.Context, owner, repo string, numbers []int) (map[int]github.ReviewWindow, error) {
	out, _ := g.fakeGH.LastReviews(ctx, owner, repo, numbers)
	if g.err != nil {
		return out, g.err
	}
	for _, n := range numbers {
		out[n] = g.window(10)
	}
	return out, nil
}

// reply adds a review of #2 that replies in one of magnum's threads now, by
// by, ten seconds after the last one (so a burst stays inside reply_debounce).
func (g *pastOwnGH) reply(h *harness, by string, note bool) github.Remark {
	h.advance(10 * time.Second)
	r := threadReply(h, by)
	r.ID = fmt.Sprintf("PRR_%d", len(g.reviews)+1)
	r.Bot = by == magnumApp
	g.reviews = append(g.reviews, r)
	if note {
		g.notes[r.ID] = true
	}
	return r
}

// pastOwnHarness is a harness with #2 reviewed at b1 ten minutes ago, whose
// GitHub answers with the returned fake's reviews. Its first review is an
// old one, so GitHub always has more than the two Details reads.
func pastOwnHarness(t *testing.T) (*harness, *pastOwnGH) {
	t.Helper()
	g := &pastOwnGH{notes: map[string]bool{}}
	h := newHarness(t, func(h *harness) {
		g.fakeGH = h.gh
		h.d.GitHub = func(id string) GitHub {
			if id == "zhuravel" {
				return g
			}
			return nil
		}
	})
	h.reviewedPR(2, "b1")
	h.advance(10 * time.Minute)
	return h, g
}

// quiet is #2's spec with a timeline that lists nothing (a reply in a thread
// never is) and the last activity it shows.
func quiet(at time.Time) prSpec {
	return prSpec{n: 2, head: "b1", remarks: []github.Remark{}, activity: at}
}

// Every reply through GitHub's API is a review of its own, and Details reads
// a PR's last two reviews: two replies of magnum's own (the factory's seen
// notes come in bursts of six, a fixer's turn posts several) hid a person's
// reply before them, and nobody answered it until the next push. When the
// last two are magnum's own the poll reads the last ten, so a reply with up
// to nine of magnum's after it starts its reply round, by its own time. With
// ten after it, it stays unseen: the stated limit.
func TestAReplyBehindUpToNineOwnReviewsStartsAReplyRoundAndBehindTenNot(t *testing.T) {
	storetest.Parallel(t)
	for own, starts := range map[int]bool{2: true, 6: true, 9: true, 10: false} {
		t.Run(fmt.Sprintf("%d own reviews", own), func(t *testing.T) {
			h, g := pastOwnHarness(t)
			g.reply(h, magnumApp, false)
			reply := g.reply(h, "alice", false)
			for range own {
				g.reply(h, magnumApp, true)
			}
			reqPoll(h, quiet(h.clock.Now().Add(-24*time.Hour)))
			if n := h.gh.count("last_reviews:talkable/talkable:[2]"); n != 1 {
				t.Errorf("wider reads = %d, want one, of #2 alone", n)
			}
			if !starts {
				h.wantState(2, store.PRReviewed)
				return
			}
			h.wantState(2, store.PRRereviewPending)
			pending := h.pr(2).PendingReplies()
			if len(pending) != 1 || !pending[0].At.Equal(reply.At) || pending[0].By != "alice" || !pending[0].Thread {
				t.Fatalf("pending replies = %+v, want alice's", pending)
			}
			h.advance(3 * time.Minute)
			h.tick()
			if ins := h.rd.all(); len(ins) != 2 || ins[1].Replies != 1 || !ins[1].SameHead {
				t.Fatalf("rounds = %d, want the reply round", len(ins))
			}
		})
	}
}

// The fixer App's replies hide a person's as magnum's do; anyone else's
// review among the two, a ghost's too, asks for no wider read.
func TestOnlyReviewsOfMagnumsLoginsAndTheFixersAskForTheWiderRead(t *testing.T) {
	remark := func(by string) github.Remark { return github.Remark{Review: true, AnswersKnown: true, Author: by} }
	logins := []string{magnumApp, "fixer[bot]"}
	for name, c := range map[string]struct {
		remarks []github.Remark
		want    bool
	}{
		"both magnum's":            {[]github.Remark{remark(magnumApp), remark("fixer[bot]")}, true},
		"one beside a pending one": {[]github.Remark{remark(magnumApp)}, true},
		"a person's last":          {[]github.Remark{remark(magnumApp), remark("alice")}, false},
		"a ghost's":                {[]github.Remark{remark(magnumApp), remark("")}, false},
		"none read":                {[]github.Remark{{Review: true, Author: magnumApp}, {Author: magnumApp}}, false},
	} {
		if got := onlyOwn(c.remarks, logins); got != c.want {
			t.Errorf("%s: onlyOwn = %v, want %v", name, got, c.want)
		}
	}
}

// The wider read costs a point, so it is for the PRs that need it: none when
// one of the last two reviews is a person's, none when GitHub has no older
// review.
func TestAPRWhoseLastTwoReviewsAreAPersonsOrAllItHasCostsNoWiderRead(t *testing.T) {
	h, g := pastOwnHarness(t)
	g.reply(h, magnumApp, false)
	g.reply(h, magnumApp, false)
	reqPoll(h, quiet(h.clock.Now()))
	g.reply(h, "bob-rev", false)
	g.reply(h, "bob-rev", false)
	reqPoll(h, quiet(h.clock.Now()))
	if n := h.gh.count("last_reviews:"); n != 0 {
		t.Fatalf("wider reads = %d, want none", n)
	}
}

// A reply that a reply round answered is behind the answers of that round at
// every later poll: the wider read finds it again, and it starts nothing,
// since it is older than the judge's read of the threads (replies_read_at).
func TestAnAnsweredReplyBehindOwnReviewsStartsNoSecondRound(t *testing.T) {
	h, g := pastOwnHarness(t)
	repliedRounds(h)
	g.reply(h, magnumApp, false)
	reply := g.reply(h, "alice", false)
	reqPoll(h, quiet(reply.At))
	h.advance(3 * time.Minute)
	h.tick()
	if n := len(h.rd.all()); n != 2 {
		t.Fatalf("rounds = %d, want the reply round", n)
	}
	g.reply(h, magnumApp, false)
	g.reply(h, magnumApp, false)
	reqPoll(h, quiet(reply.At))
	if n := h.gh.count("last_reviews:"); n != 1 {
		t.Fatalf("wider reads = %d, want one", n)
	}
	h.advance(3 * time.Hour)
	reqPoll(h, quiet(reply.At))
	pr := h.wantState(2, store.PRReviewed)
	if n := len(h.rd.all()); n != 2 || len(pr.PendingReplies()) != 0 || len(pr.Replies) != 1 {
		t.Fatalf("rounds = %d, pending %+v of %+v: the answered reply counts again", n, pr.PendingReplies(), pr.Replies)
	}
}

// A reply the poll read keeps its wait however many of magnum's own reviews
// come after it: past the ten the wider read holds, its absence says nothing.
func TestAReplyThatWaitsForItsRoundStaysWhenABurstPushesItOut(t *testing.T) {
	h, g := pastOwnHarness(t)
	g.reply(h, magnumApp, false)
	reply := g.reply(h, "alice", false)
	reqPoll(h, quiet(reply.At))
	h.wantState(2, store.PRRereviewPending)
	for range 12 {
		g.reply(h, magnumApp, true)
	}
	reqPoll(h, quiet(reply.At))
	pr := h.wantState(2, store.PRRereviewPending)
	if p := pr.PendingReplies(); len(p) != 1 || !p[0].At.Equal(reply.At) {
		t.Fatalf("pending replies = %+v, want alice's", p)
	}
}

// A wider read that fails loses nothing: the replies and the activity the
// registry holds stay, the PR's updatedAt is not recorded, and the next poll
// reads the PR again. The failure is said once.
func TestAFailedWiderReadIsTriedAgainAtTheNextPoll(t *testing.T) {
	h, g := pastOwnHarness(t)
	g.reply(h, magnumApp, false)
	reply := g.reply(h, "alice", false)
	before := h.pr(2)
	g.reply(h, magnumApp, true)
	g.reply(h, magnumApp, true)
	g.err = errors.New("HTTP 502")
	comment := h.clock.Now() // what Details itself read: the merge line's "yes" must not stand over it
	spec := quiet(comment)
	spec.updated = comment
	reqPoll(h, spec)
	reqPoll(h, spec)
	pr := h.wantState(2, store.PRReviewed)
	if pr.ActivityAt == nil || !pr.ActivityAt.Equal(comment) {
		t.Fatalf("activity = %v, want what Details read, %v", pr.ActivityAt, comment)
	}
	if !pr.GHUpdatedAt.Equal(*before.GHUpdatedAt) {
		t.Fatalf("gh_updated_at = %v, want the last whole read's %v", pr.GHUpdatedAt, before.GHUpdatedAt)
	}
	if evs := h.events("poll.last_reviews_error"); len(evs) != 1 {
		t.Fatalf("poll.last_reviews_error events = %+v, want one", evs)
	}
	g.err = nil
	reqPoll(h, spec)
	pr = h.pr(2)
	if p := pr.PendingReplies(); len(p) != 1 || !p[0].At.Equal(reply.At) || !pr.GHUpdatedAt.Equal(spec.updated) {
		t.Fatalf("pending %+v, gh_updated_at %v: the next poll did not read the reply", p, pr.GHUpdatedAt)
	}
}

// The author's reply is the PR's last activity, and stays it when two seen
// notes, which are none, push it out of the two reviews Details reads.
// Before, the activity went back to what the timeline shows.
func TestTheLastActivityStaysAtAReplyThatTwoNotesHide(t *testing.T) {
	h, g := pastOwnHarness(t)
	earlier := h.clock.Now().Add(-24 * time.Hour)
	want := func(when string, at time.Time) {
		t.Helper()
		if pr := h.pr(2); pr.ActivityAt == nil || !pr.ActivityAt.Equal(at) {
			t.Fatalf("%s: activity = %v, want the reply's %v", when, pr.ActivityAt, at)
		}
	}
	g.reply(h, magnumApp, true)
	reply := g.reply(h, "alice", false)
	reqPoll(h, quiet(earlier))
	want("the reply", reply.At)
	g.reply(h, magnumApp, true)
	g.reply(h, magnumApp, true)
	reqPoll(h, quiet(earlier))
	want("two notes", reply.At)

	// A reply that came with the notes between two polls.
	reply = g.reply(h, "alice", false)
	g.reply(h, magnumApp, true)
	g.reply(h, magnumApp, true)
	reqPoll(h, quiet(earlier))
	want("a reply and two notes in one gap", reply.At)
}
