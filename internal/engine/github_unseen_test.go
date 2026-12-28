package engine

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// unseenErr is GitHub's answer for a repository the token cannot see.
var unseenErr = &github.APIError{Op: "all reviews talkable/talkable#2", Errors: []github.GraphQLError{
	{Type: "NOT_FOUND", Message: "Could not resolve to a Repository with the name 'talkable/talkable'."}}}

// blindGH is an identity whose token sees neither a PR's reviews nor its
// approval to dismiss: both are answered with a 404, and counted.
type blindGH struct {
	*fakeGH
	asked atomic.Int32
}

func (b *blindGH) AllReviews(context.Context, string, string, int) ([]github.Review, bool, error) {
	b.asked.Add(1)
	return nil, false, unseenErr
}

func (b *blindGH) DismissReview(context.Context, string, string, int, int64, string) error {
	b.asked.Add(1)
	return unseenErr
}

// perOwner gives the operator a second identity of the same login, "self",
// which the watch approves as from now on, and makes the old one blind.
func perOwner(h *harness) *blindGH {
	h.cfg.Identities = append(h.cfg.Identities, config.Identity{Name: "self", Kind: "gh", Login: "zhuravel"})
	h.cfg.Watches[0].AutoApproveAs = "self"
	h.d.Identities["self"] = h.d.Identities["zhuravel"]
	see, blind := h.d.GitHub, &blindGH{fakeGH: h.gh}
	h.e.d.GitHub = func(id string) GitHub {
		switch id {
		case "self":
			return see("zhuravel")
		case "zhuravel":
			return blind
		}
		return see(id)
	}
	return blind
}

// An approval posted as one identity of the operator's is followed, and
// withdrawn when a later round finds a problem, as the identity the watch
// names now, when both are the same login: the token of the old one may not
// see the repository (the move to another machine of 2026-12-28).
func TestAnApprovalIsWithdrawnAsTheIdentityTheWatchNamesNow(t *testing.T) {
	h, plan := newAutoHarness(t)
	plan.set(2, cleanRound, blockingRound)
	h.reviewedPR(2, "b1")
	h.tick()
	blind := perOwner(h)
	h.push(2, "b2")
	h.reviewTo(2, "b2")
	h.tick()
	if a := h.autoApproval(2); a.State != store.AutoDismissed || a.EndedBy != store.AutoEndedMagnum {
		t.Fatalf("approval = %+v, want it withdrawn by magnum", a)
	}
	if d := h.ghCalls("dismiss:"); len(d) != 1 {
		t.Fatalf("dismissals = %q, want one", d)
	}
	if n := blind.asked.Load(); n != 0 {
		t.Fatalf("the old identity was asked %d times", n)
	}
}

// `magnum unapprove` withdraws as the watch's identity too.
func TestUnapproveWithdrawsAsTheIdentityTheWatchNamesNow(t *testing.T) {
	h, _ := newAutoHarness(t)
	h.reviewedPR(2, "b1")
	h.tick()
	perOwner(h)
	if res := h.unapprove(2, false); !strings.Contains(res, "withdrew") {
		t.Fatalf("unapprove = %q", res)
	}
	if d := h.ghCalls("dismiss:"); len(d) != 1 {
		t.Fatalf("dismissals = %q, want one", d)
	}
}

// A 404 for the dismissal of an approval that GitHub's list does not
// confirm gone (the token cannot see the repository) never ends the row as
// gone: the approval may stand.
func TestADismissalNotFoundIsGoneOnlyWhenGitHubsListLacksIt(t *testing.T) {
	h, _ := newAutoHarness(t)
	h.reviewedPR(2, "b1")
	h.tick()
	h.gh.mu.Lock()
	h.gh.dismissErr, h.gh.reviewsErr = unseenErr, unseenErr
	h.gh.mu.Unlock()
	h.enqueue(ReqUnapprove, UnapprovePayload{PRTarget: PRTarget{Ref: "2"}})
	h.tick()
	if a := h.autoApproval(2); a.State != store.AutoDismissing {
		t.Fatalf("approval = %+v, want its withdrawal still open", a)
	}
}

// Reads GitHub answers with "not found" are made again after 15 minutes,
// not at every tick.
func TestAnUnseenPRIsNotReadAtEveryTick(t *testing.T) {
	h, _ := newAutoHarness(t)
	h.reviewedPR(2, "b1")
	h.tick()
	h.gh.mu.Lock()
	h.gh.reviewsErr = unseenErr
	h.gh.mu.Unlock()
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1", updated: h.clock.Now().Add(time.Minute)})
	reads := len(h.ghCalls("all_reviews:"))
	for range 10 {
		h.advance(time.Minute)
		h.tick()
	}
	if got := len(h.ghCalls("all_reviews:")) - reads; got != 1 {
		t.Fatalf("%d reads in 10 minutes, want one", got)
	}
	h.advance(10 * time.Minute)
	h.tick()
	if got := len(h.ghCalls("all_reviews:")) - reads; got != 2 {
		t.Fatalf("%d reads after 20 minutes, want two", got)
	}
}

// The fifth failed read of a repository an identity cannot see says so
// once: a warning event, an urgent toast and an identity_failed record; an
// hour without one forgets it.
func TestARepositoryAnIdentityCannotSeeIsSaidOnce(t *testing.T) {
	h, dir := newSpoolHarness(t)
	call := github.Call{Op: opAutoApprove, GraphQL: true, Unseen: "example/shop"}
	read := h.e.meterGitHub("zhuravel")
	said := func() int { return len(h.events("github.repository_unseen")) }
	for range githubUnseenCalls - 1 {
		read(call)
	}
	h.e.noteGitHubUnseen(h.ctx)
	if n := said(); n != 0 {
		t.Fatalf("%d events after four reads, want none", n)
	}
	for range 3 {
		read(call)
		h.e.noteGitHubUnseen(h.ctx)
	}
	h.flush()
	recs, _ := spooled(t, dir)
	if ks := kinds(recs); said() != 1 || len(toastsWith(h, "zhuravel cannot see example/shop")) != 1 || !slices.Equal(ks, []string{"identity_failed"}) {
		t.Fatalf("%d events, toasts %q, records %v; want one of each", said(), h.nh.shown(), ks)
	}
	h.advance(61 * time.Minute)
	for range githubUnseenCalls {
		read(call)
	}
	h.e.noteGitHubUnseen(h.ctx)
	if n := said(); n != 2 {
		t.Fatalf("%d events after an hour of silence and five new reads, want a second", n)
	}
}

// A dismissal answered 404 whose review GitHub's whole list lacks ends the
// row as gone: nothing is left to withdraw.
func TestADismissalNotFoundOfAReviewThatIsGoneEndsTheRow(t *testing.T) {
	h, _ := newAutoHarness(t)
	h.reviewedPR(2, "b1")
	h.tick()
	h.gh.mu.Lock()
	h.gh.dismissErr, h.gh.allReviews[2] = unseenErr, nil
	h.gh.mu.Unlock()
	h.enqueue(ReqUnapprove, UnapprovePayload{PRTarget: PRTarget{Ref: "2"}})
	h.tick()
	if a := h.autoApproval(2); a.State != store.AutoDismissed || a.EndedBy != store.AutoEndedGone {
		t.Fatalf("approval = %+v, want it ended as gone", a)
	}
}

// An identity name that is another account's now withdraws nothing of the
// account that approved.
func TestAnApprovalIsNeverWithdrawnAsAnotherAccount(t *testing.T) {
	h, _ := newAutoHarness(t)
	h.reviewedPR(2, "b1")
	h.tick()
	for i := range h.cfg.Identities {
		if h.cfg.Identities[i].Name == "zhuravel" {
			h.cfg.Identities[i].Login = "alice"
		}
	}
	h.enqueue(ReqUnapprove, UnapprovePayload{PRTarget: PRTarget{Ref: "2"}})
	h.tick()
	if d := h.ghCalls("dismiss:"); len(d) != 0 {
		t.Fatalf("dismissals = %q, want none", d)
	}
}

// The record a flush writes shares nothing with the live one, and a read
// after an hour of silence starts a new count.
func TestTheUnseenRecordIsCopiedAndStartsAgain(t *testing.T) {
	t0 := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	c := &GitHubCost{Identity: "zhuravel"}
	for range 4 {
		c.unseen("example/shop", opAutoApprove, t0)
	}
	c.Unseen[0].Told = true
	written := c.clone()
	c.unseen("example/shop", opAutoApprove, t0.Add(2*time.Hour))
	if u := c.Unseen[0]; u.Calls != 1 || u.Told || !u.Since.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("after two hours = %+v, want a new count", u)
	}
	if u := written.Unseen[0]; u.Calls != 4 {
		t.Fatalf("the copy changed with the live record: %+v", u)
	}
}
