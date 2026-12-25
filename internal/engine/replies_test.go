package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// magnumApp is the talkable watch's posting login (Account form).
const magnumApp = "talkable[bot]"

// threadReply is a reply by by (a user) in one of magnum's threads now.
func threadReply(h *harness, by string) github.Remark {
	return github.Remark{Review: true, At: h.clock.Now(), Author: by, Answers: []string{magnumApp}, AnswersKnown: true, Comments: 1}
}

// repliedRounds makes a reply round (pipeline.RoundInput.Replies) end
// replied, prompted at its start, with one rebuttal; any other round posts.
func repliedRounds(h *harness, stops ...pipeline.StopThread) {
	h.rd.mu.Lock()
	defer h.rd.mu.Unlock()
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if in.Replies == 0 {
			return h.rd.posted(h.ctx, in, 99)
		}
		return pipeline.RoundResult{Outcome: pipeline.OutcomeReplied, Round: 2, TargetSHA: in.TargetSHA, JudgePromptedAt: h.clock.Now(),
			Replies:     []pipeline.PostedReply{{CommentID: 101, ID: 800, Kind: "rebuttal"}},
			ThreadsRead: true, Stops: stops}, nil
	}
}

// The live cases (2026-10-06): three author replies waited 16.5 hours for
// the next push, and an operator forced a 17-minute round to have a
// declined finding re-decided. A reply in one of magnum's threads on the
// head magnum reviewed starts a round of the judge alone on that head once
// reply_debounce (3m) passed since the last reply, with no other timing
// rule holding it; a later reply moves the wait.
func TestRepliesOnTheReviewedHeadStartAReplyRoundAfterTheDebounce(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	h.advance(10 * time.Minute)
	first := threadReply(h, "alice")
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{first}})
	pr := h.wantState(2, store.PRRereviewPending)
	if pr.NextEligibleAt == nil || !pr.NextEligibleAt.Equal(first.At.Add(3*time.Minute)) {
		t.Fatalf("next eligible = %v, want 3m after the reply (%v)", pr.NextEligibleAt, first.At)
	}
	if n := len(pr.PendingReplies()); n != 1 {
		t.Fatalf("pending replies = %d", n)
	}
	queued := approvalEvents(t, h, 2, "pr.rereview_pending")
	if len(queued) == 0 || !strings.Contains(queued[len(queued)-1].Message, "reviewed → rereview_pending (1 reply to the review)") {
		t.Fatalf("queue events: %+v", queued)
	}

	h.advance(2 * time.Minute)
	second := threadReply(h, "alice")
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{first, second}})
	if pr := h.pr(2); !pr.NextEligibleAt.Equal(second.At.Add(3 * time.Minute)) {
		t.Fatalf("after a second reply: next eligible = %v, want 3m after it", pr.NextEligibleAt)
	}
	h.advance(2 * time.Minute)
	h.tick()
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("rounds = %d inside the debounce", n)
	}
	repliedRounds(h)
	h.advance(time.Minute)
	h.tick()
	ins := h.rd.all()
	if len(ins) != 2 {
		t.Fatalf("rounds = %d, want the reply round", len(ins))
	}
	in := ins[1]
	if in.Kind != pipeline.KindRereview || !in.SameHead || in.Replies != 2 || in.TargetSHA != "b1" ||
		!slices.Equal(roleNames(in.Roles), []string{"codex-judge"}) {
		t.Fatalf("reply round input: kind %s same head %v replies %d target %s roles %v", in.Kind, in.SameHead, in.Replies, in.TargetSHA, roleNames(in.Roles))
	}
	starts := approvalEvents(t, h, 2, "engine.round_start")
	if got := starts[len(starts)-1].Message; got != "reply round (2 replies) in review1 at b1: codex-judge" {
		t.Fatalf("round start = %q", got)
	}
	if rr := h.e.lastReplyRound(h.ctx, h.pr(2)); rr.Head != "b1" || rr.Replies != 2 || rr.At.IsZero() {
		t.Fatalf("reply round record = %+v", rr)
	}
}

// emptyRepliedRounds makes a reply round end replied with no replies,
// prompted at its start (nothing of magnum's to answer); any other round
// posts.
func emptyRepliedRounds(h *harness) {
	h.rd.mu.Lock()
	defer h.rd.mu.Unlock()
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if in.Replies == 0 {
			return h.rd.posted(h.ctx, in, 99)
		}
		return pipeline.RoundResult{Outcome: pipeline.OutcomeReplied, Round: 2, TargetSHA: in.TargetSHA, JudgePromptedAt: h.clock.Now(), ThreadsRead: true}, nil
	}
}

// The live case (2026-10-15): a reply round with nothing of its own to
// answer ended blocked and parked the PR for 15 hours. A reply round whose
// judge result is replied with no replies ends as a reply round that
// answered nothing: the PR stays reviewed with its review standing, the
// replies it counted are read (no new round for them, the reply-round
// record names the head), round.replies_none says how many replies started
// it and why none was magnum's to answer, and nothing needs attention.
func TestAReplyRoundWithNothingToAnswerEndsReplied(t *testing.T) {
	storetest.Parallel(t)
	for name, c := range map[string]struct {
		remarks func(h *harness) []github.Remark
		want    string
		threads int
	}{
		"none in magnum's threads": {func(h *harness) []github.Remark {
			return []github.Remark{{At: h.clock.Now(), Author: "alice"}, {Review: true, At: h.clock.Now(), Author: "alice", AnswersKnown: true}}
		}, "reply round (2 replies) on b1 answered nothing: none of them is in one of magnum's threads, so none was its to answer; review 101 stands", 0},
		"one in magnum's thread": {func(h *harness) []github.Remark {
			return []github.Remark{{At: h.clock.Now(), Author: "alice"}, threadReply(h, "alice")}
		}, "reply round (2 replies) on b1 answered nothing: the 1 reply in magnum's threads needed no answer; review 101 stands", 1},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			reviewed := h.reviewedPR(2, "b1")
			emptyRepliedRounds(h)
			h.advance(10 * time.Minute)
			remarks := c.remarks(h)
			reqPoll(h, prSpec{n: 2, head: "b1", remarks: remarks})
			h.wantState(2, store.PRRereviewPending)
			h.advance(3 * time.Minute)
			h.tick()
			start := h.clock.Now()
			if ins := h.rd.all(); len(ins) != 2 || ins[1].Replies != 2 {
				t.Fatalf("rounds = %d, want the reply round", len(ins))
			}
			pr := h.wantState(2, store.PRReviewed)
			if deref(pr.LastReviewID) != deref(reviewed.LastReviewID) || deref(pr.ReviewedSHA) != "b1" || pr.LastError != nil || pr.Attempts != 0 {
				t.Fatalf("review %v at %v, error %v, attempts %d", pr.LastReviewID, pr.ReviewedSHA, pr.LastError, pr.Attempts)
			}
			if pr.RepliesReadAt == nil || !pr.RepliesReadAt.Equal(start) || len(pr.PendingReplies()) != 0 {
				t.Fatalf("replies read at %v (want %v), pending %d", pr.RepliesReadAt, start, len(pr.PendingReplies()))
			}
			if rr := h.e.lastReplyRound(h.ctx, pr); rr.Head != "b1" || rr.Replies != 2 {
				t.Fatalf("reply round record = %+v", rr)
			}
			evs := approvalEvents(t, h, 2, "round.replies_none")
			if len(evs) != 1 || evs[0].Level != "info" || evs[0].Message != c.want {
				t.Fatalf("round.replies_none events: %+v", evs)
			}
			var data struct {
				Replies   int    `json:"replies"`
				InThreads int    `json:"in_threads"`
				Target    string `json:"target_sha"`
			}
			if err := json.Unmarshal(evs[0].Data, &data); err != nil || data.Replies != 2 || data.InThreads != c.threads || data.Target != "b1" {
				t.Fatalf("data = %s (%v)", evs[0].Data, err)
			}
			if evs := approvalEvents(t, h, 2, "pr.needs_attention"); len(evs) != 0 {
				t.Fatalf("needs attention: %+v", evs)
			}
			h.advance(5 * time.Minute)
			reqPoll(h, prSpec{n: 2, head: "b1", remarks: remarks})
			h.tick()
			if n := len(h.rd.all()); n != 2 {
				t.Fatalf("rounds = %d: the replies it read started another", n)
			}
			h.wantState(2, store.PRReviewed)
		})
	}
}

// A replied round leaves the review standing: the PR is reviewed again with
// its review fields as they were, the replies read up to the judge's prompt
// (no new round for them), an event names what was answered. A reply after
// the prompt starts the next reply round, no sooner than reply_min_interval
// (2h) after the last one on that head.
func TestARepliedRoundLeavesTheReviewAndSpacesTheNextOneByTheInterval(t *testing.T) {
	h := newHarness(t)
	reviewed := h.reviewedPR(2, "b1")
	repliedRounds(h)
	h.advance(10 * time.Minute)
	first := threadReply(h, "alice")
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{first}})
	h.advance(3 * time.Minute)
	h.tick()
	start := h.clock.Now()
	pr := h.wantState(2, store.PRReviewed)
	if deref(pr.LastReviewID) != deref(reviewed.LastReviewID) || deref(pr.LastReviewEvent) != deref(reviewed.LastReviewEvent) ||
		!pr.ReviewedAt.Equal(*reviewed.ReviewedAt) || deref(pr.ReviewedSHA) != "b1" {
		t.Fatalf("review fields moved: %v %v %v %v", pr.LastReviewID, pr.LastReviewEvent, pr.ReviewedAt, pr.ReviewedSHA)
	}
	if pr.RepliesReadAt == nil || !pr.RepliesReadAt.Equal(start) || len(pr.PendingReplies()) != 0 {
		t.Fatalf("replies read at %v (want %v), pending %d", pr.RepliesReadAt, start, len(pr.PendingReplies()))
	}
	evs := approvalEvents(t, h, 2, "pr.replied")
	if len(evs) != 1 || evs[0].Message != "replied in 1 thread on b1; no new review: review 101 stands" {
		t.Fatalf("pr.replied events: %+v", evs)
	}
	h.tick()
	if n := len(h.rd.all()); n != 2 {
		t.Fatalf("rounds = %d: the replies it read started another", n)
	}

	h.advance(10 * time.Minute)
	later := threadReply(h, "alice")
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{first, later}})
	pr = h.wantState(2, store.PRRereviewPending)
	if !pr.NextEligibleAt.Equal(start.Add(2 * time.Hour)) {
		t.Fatalf("next eligible = %v, want 2h after the last reply round (%v)", pr.NextEligibleAt, start)
	}
	if w, ok := ParseWait(mustKV(t, h, KVPRWait(pr.ID))); !ok || w.Reason != WaitReplyInterval || w.Short(h.clock.Now()) != "re-decision · reply interval → "+waitClock(start.Add(2*time.Hour), h.clock.Now()) {
		t.Fatalf("wait = %+v", w)
	}
	h.advance(2*time.Hour - 10*time.Minute)
	h.tick()
	if ins := h.rd.all(); len(ins) != 3 || ins[2].Replies != 1 {
		t.Fatalf("rounds = %d, want the next reply round with 1 reply", len(ins))
	}
}

// A push while the reply round waits wins: the PR waits for an ordinary
// re-review of the new head, whose judge reads the replies with the rest.
func TestAPushWinsOverAReplyRound(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	h.advance(10 * time.Minute)
	reply := threadReply(h, "alice")
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{reply}})
	h.wantState(2, store.PRRereviewPending)
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2", remarks: []github.Remark{reply}})
	h.advance(10 * time.Minute)
	h.tick()
	h.advance(30 * time.Minute)
	h.tick()
	ins := h.rd.all()
	if len(ins) != 2 {
		t.Fatalf("rounds = %d, want the re-review of b2", len(ins))
	}
	if in := ins[1]; in.TargetSHA != "b2" || in.SameHead || in.Replies != 0 {
		t.Fatalf("round after the push: target %s same head %v replies %d", in.TargetSHA, in.SameHead, in.Replies)
	}
}

// Only replies that may answer magnum count: the PR author's own reviews
// and comments ("(Claude)" replies an author's agent posts are the
// author's), and a reply in one of magnum's threads by the author or by an
// owner, member or collaborator of the repository (authorAssociation). In
// a public repository anyone could reply, and a reply round's decision can
// become a standing one in the notes: a non-member's reply, a bot's
// without that association, magnum's own logins, a teammate's review
// elsewhere and a bot's top-level comment never start a round (the judge
// still reads them in the threads file).
func TestOnlyRepliesThatMayAnswerMagnumStartARound(t *testing.T) {
	storetest.Parallel(t)
	inThread := func(by, assoc string) func(h *harness) github.Remark {
		return func(h *harness) github.Remark {
			r := threadReply(h, by)
			r.Association = assoc
			return r
		}
	}
	for name, c := range map[string]struct {
		remark func(h *harness) github.Remark
		starts bool
	}{
		"the author's comment":       {func(h *harness) github.Remark { return github.Remark{At: h.clock.Now(), Author: "alice"} }, true},
		"the author in a thread":     {inThread("alice", "CONTRIBUTOR"), true},
		"a member in a thread":       {inThread("bob-rev", "MEMBER"), true},
		"an owner in a thread":       {inThread("bob-rev", "OWNER"), true},
		"a collaborator in a thread": {inThread("bob-rev", "COLLABORATOR"), true},
		"a non-member in a thread":   {inThread("rev-ann", "CONTRIBUTOR"), false},
		"a first-timer in a thread":  {inThread("rev-ann", "FIRST_TIME_CONTRIBUTOR"), false},
		"no association in a thread": {inThread("rev-ann", ""), false},
		"a bot without one in a thread": {func(h *harness) github.Remark {
			r := inThread("coder[bot]", "NONE")(h)
			r.Bot = true
			return r
		}, false},
		"magnum's own reply": {func(h *harness) github.Remark {
			r := threadReply(h, magnumApp)
			r.Bot = true
			return r
		}, false},
		// The factory posts it as the PR's reviewing identity (seen_note_test.go).
		"the fix loop's seen note": {func(h *harness) github.Remark {
			r := threadReply(h, magnumApp)
			r.Bot, r.Association = true, "NONE"
			return r
		}, false},
		"a teammate's review elsewhere": {func(h *harness) github.Remark {
			return github.Remark{Review: true, At: h.clock.Now(), Author: "bob-rev", Answers: []string{"alice"}, AnswersKnown: true}
		}, false},
		"a bot's comment": {func(h *harness) github.Remark {
			return github.Remark{At: h.clock.Now(), Author: "coder[bot]", Bot: true}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.reviewedPR(2, "b1")
			h.advance(10 * time.Minute)
			reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{c.remark(h)}})
			want := store.PRReviewed
			if c.starts {
				want = store.PRRereviewPending
			}
			h.wantState(2, want)
		})
	}
}

// The live case (2026-10-15): the author of a PR posted eight inline
// comments on it, the findings of their own review tool, each a review that
// started a new thread, and they counted as "8 replies to the review": a
// reply round whose judge could answer none of them ended blocked and parked
// the PR for 15 hours. An author's review whose inline comments start
// threads (or answer another reviewer's) is the author's own, never a reply;
// one that answers in magnum's thread is, and so is a review with a body
// alone or an issue comment, which answer the review as a whole. A review
// older than the last two reviews Details resolves (AnswersKnown false)
// keeps counting as before.
func TestAnAuthorsOwnInlineThreadsAreNotReplies(t *testing.T) {
	at := time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)
	review := func(i int, answers []string, known bool, comments int) github.Remark {
		return github.Remark{Review: true, At: at.Add(time.Duration(i) * time.Minute), Author: "alice", Association: "CONTRIBUTOR",
			Answers: answers, AnswersKnown: known, Comments: comments}
	}
	var eight []github.Remark
	for i := range 8 {
		eight = append(eight, review(i, nil, true, 1))
	}
	for name, c := range map[string]struct {
		remarks []github.Remark
		want    []store.Reply
	}{
		"eight reviews starting threads": {eight, []store.Reply{}},
		"a review starting two threads":  {[]github.Remark{review(0, nil, true, 2)}, []store.Reply{}},
		"a review in another's thread":   {[]github.Remark{review(0, []string{"rev-ann"}, true, 1)}, []store.Reply{}},
		"a review in magnum's thread": {[]github.Remark{review(0, []string{magnumApp}, true, 1)},
			[]store.Reply{{At: at, By: "alice", Thread: true}}},
		"magnum's and a new thread": {[]github.Remark{review(0, []string{magnumApp}, true, 2)},
			[]store.Reply{{At: at, By: "alice", Thread: true}}},
		"a review with a body alone":  {[]github.Remark{review(0, nil, true, 0)}, []store.Reply{{At: at, By: "alice"}}},
		"an issue comment":            {[]github.Remark{{At: at, Author: "alice"}}, []store.Reply{{At: at, By: "alice"}}},
		"an older, unresolved review": {[]github.Remark{review(0, nil, false, 0)}, []store.Reply{{At: at, By: "alice"}}},
		"two unresolved, two own threads": {append([]github.Remark{review(0, nil, false, 0), review(1, nil, false, 0)}, review(2, nil, true, 1), review(3, nil, true, 1)),
			[]store.Reply{{At: at, By: "alice"}, {At: at.Add(time.Minute), By: "alice"}}},
	} {
		t.Run(name, func(t *testing.T) {
			d := github.PRDetails{AuthorLogin: "alice", AuthorType: "User", Remarks: c.remarks}
			if got := repliesOf(d, []string{magnumApp}, nil); !slices.EqualFunc(got, c.want, store.Reply.Equal) {
				t.Fatalf("replies = %+v, want %+v", got, c.want)
			}
		})
	}

	// On the board's PR: the eight start no reply round, and a ninth that
	// answers in magnum's thread does.
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	h.advance(10 * time.Minute)
	var own []github.Remark
	for range 8 {
		r := threadReply(h, "alice")
		r.Answers = nil
		own = append(own, r)
		h.advance(10 * time.Second)
	}
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: own})
	if pr := h.wantState(2, store.PRReviewed); len(pr.PendingReplies()) != 0 {
		t.Fatalf("pending replies = %+v, want none", pr.PendingReplies())
	}
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: append(own, threadReply(h, "alice"))})
	if pr := h.wantState(2, store.PRRereviewPending); len(pr.PendingReplies()) != 1 {
		t.Fatalf("pending replies = %+v, want the one in magnum's thread", pr.PendingReplies())
	}
}

// The 12031 shape: eight author reviews in one minute, each starting a
// thread, and Details resolves the threads of the last two reviews only
// (AnswersKnown), so six kept counting under the old rule. The poll now asks
// GitHub (ReviewAnswers, one call for the batch) what every review newer
// than magnum's latest review that Details left unresolved answers, up to
// ten per PR: the eight count no reply, and one of them answering in
// magnum's thread counts one. A review older than magnum's review is not
// asked about, a poll with nothing unresolved makes no call, and a failed
// call leaves the reviews unresolved (the old rule) with a warning.
func TestEightOwnThreadsInAMinuteCountNoReplies(t *testing.T) {
	// eight are the author's reviews since magnum's review at reviewed,
	// PRR_1 to PRR_8 ten seconds apart, the last two resolved by Details,
	// and PRR_0, an older one Details did not resolve either.
	eight := func(h *harness, reviewed time.Time) []github.Remark {
		out := []github.Remark{{Review: true, ID: "PRR_0", At: reviewed.Add(-time.Hour), Author: "alice"}}
		for i := 1; i <= 8; i++ {
			r := github.Remark{Review: true, ID: fmt.Sprintf("PRR_%d", i), At: h.clock.Now().Add(-time.Duration(9-i) * 10 * time.Second), Author: "alice"}
			if i > 6 {
				r.Resolve(github.ReviewAnswer{Comments: 1})
			}
			out = append(out, r)
		}
		return out
	}
	asked := "answers:[PRR_1 PRR_2 PRR_3 PRR_4 PRR_5 PRR_6]"
	for name, c := range map[string]struct {
		answers map[string]github.ReviewAnswer
		fail    bool
		pending int
		thread  bool
	}{
		"eight new threads": {answers: map[string]github.ReviewAnswer{"PRR_1": {Comments: 1}, "PRR_2": {Comments: 1}, "PRR_3": {Comments: 1},
			"PRR_4": {Comments: 1}, "PRR_5": {Comments: 1}, "PRR_6": {Comments: 1}, "PRR_0": {}}},
		"one in magnum's thread": {answers: map[string]github.ReviewAnswer{"PRR_1": {Comments: 1}, "PRR_2": {Comments: 1},
			"PRR_3": {Answers: []string{magnumApp}, Comments: 1}, "PRR_4": {Comments: 1}, "PRR_5": {Comments: 1}, "PRR_6": {Comments: 1}},
			pending: 1, thread: true},
		"the call fails": {fail: true, pending: 6},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			reviewed := h.reviewedPR(2, "b1")
			h.gh.mu.Lock()
			h.gh.answers = c.answers
			if c.fail {
				h.gh.answersErr = errors.New("HTTP 502")
			}
			h.gh.mu.Unlock()
			h.advance(10 * time.Minute)
			before := h.gh.count("answers:")
			reqPoll(h, prSpec{n: 2, head: "b1", remarks: eight(h, *reviewed.ReviewedAt)})
			if n := h.gh.count("answers:"); n != before+1 {
				t.Fatalf("ReviewAnswers calls = %d, want one", n-before)
			}
			if h.gh.count(asked) != 1 {
				t.Fatalf("ReviewAnswers not asked for %q", asked)
			}
			pr := h.pr(2)
			pending := pr.PendingReplies()
			if len(pending) != c.pending || (c.pending == 1 && pending[0].Thread != c.thread) {
				t.Fatalf("pending replies = %+v, want %d", pending, c.pending)
			}
			want := store.PRReviewed
			if c.pending > 0 {
				want = store.PRRereviewPending
			}
			h.wantState(2, want)
			if warned := len(h.events("poll.answers_error")) > 0; warned != c.fail {
				t.Fatalf("answers warning = %v, want %v", warned, c.fail)
			}
		})
	}

	// Nothing unresolved since the review: no call.
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	h.advance(10 * time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{threadReply(h, "alice")}})
	if n := h.gh.count("answers:"); n != 0 {
		t.Fatalf("ReviewAnswers calls = %d with nothing to resolve", n)
	}

	// Twelve unresolved reviews since the review: the newest ten are asked
	// about; the two oldest stay unresolved and count as before.
	h = newHarness(t)
	h.reviewedPR(2, "b1")
	h.advance(10 * time.Minute)
	var twelve []github.Remark
	h.gh.mu.Lock()
	h.gh.answers = map[string]github.ReviewAnswer{}
	for i := 1; i <= 12; i++ {
		id := fmt.Sprintf("PRR_%d", i)
		twelve = append(twelve, github.Remark{Review: true, ID: id, At: h.clock.Now().Add(-time.Duration(13-i) * time.Second), Author: "alice"})
		h.gh.answers[id] = github.ReviewAnswer{Comments: 1}
	}
	h.gh.mu.Unlock()
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: twelve})
	if h.gh.count("answers:[PRR_3 PRR_4 PRR_5 PRR_6 PRR_7 PRR_8 PRR_9 PRR_10 PRR_11 PRR_12]") != 1 {
		t.Fatalf("ReviewAnswers not asked for the newest ten")
	}
	if pending := h.pr(2).PendingReplies(); len(pending) != 2 || !pending[1].At.Equal(twelve[1].At.UTC()) {
		t.Fatalf("pending replies = %+v, want the two oldest", pending)
	}
}

// Replies older than reply tracking (an upgrade) start nothing, though the
// board still counts them; `magnum review --replies` re-decides them, and a
// plain `magnum review` of the same head stays a review (no reply round).
func TestOldRepliesWaitForTheOperatorWhoMayAskForTheReDecision(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	h.advance(10 * time.Minute)
	reply := threadReply(h, "alice")
	h.e.setKV(h.ctx, kvRepliesSince, store.FormatTime(h.clock.Now().Add(time.Minute)))
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{reply}})
	pr := h.wantState(2, store.PRReviewed)
	if len(pr.PendingReplies()) != 1 {
		t.Fatalf("pending = %d, want the old reply", len(pr.PendingReplies()))
	}

	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
	h.tick()
	if ins := h.rd.all(); len(ins) != 2 || !ins[1].SameHead || ins[1].Replies != 0 {
		t.Fatalf("magnum review: rounds %d, same head %v replies %d", len(ins), ins[len(ins)-1].SameHead, ins[len(ins)-1].Replies)
	}
	repliedRounds(h)
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{reply, threadReply(h, "alice")}})
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}, Replies: true})
	h.tick()
	ins := h.rd.all()
	if len(ins) != 3 || !ins[2].SameHead || ins[2].Replies != 1 {
		t.Fatalf("magnum review --replies: rounds %d, same head %v replies %d", len(ins), ins[len(ins)-1].SameHead, ins[len(ins)-1].Replies)
	}
	if pr := h.wantState(2, store.PRReviewed); pr.Forced {
		t.Fatal("the forced mark outlived the re-decision")
	}
	if _, ok := kvValue(h, kvPRRedecide(pr.ID)); ok {
		t.Fatal("the re-decision mark outlived its round")
	}
}

// After two rebuttals and an answer in a thread, the board flags the PR for
// the operator (KVPRStalemate, with an event); the operator acting on the PR
// (a review they ask for) clears the flag, and the same answer does not
// raise it again; a newer answer there does.
func TestAThreadMagnumStoppedArguingInFlagsThePRUntilTheOperatorActs(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	stop := pipeline.StopThread{ID: "PRRT_A", URL: "https://github.com/talkable/talkable/pull/2#discussion_r1", LastReply: 206}
	repliedRounds(h, stop)
	h.advance(10 * time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{threadReply(h, "alice")}})
	h.advance(3 * time.Minute)
	h.tick()
	pr := h.wantState(2, store.PRReviewed)
	st, ok := ParseStalemate(mustKV(t, h, KVPRStalemate(pr.ID)))
	if !ok || len(st.Threads) != 1 || st.Threads[0].URL != stop.URL {
		t.Fatalf("stalemate = %+v", st)
	}
	evs := approvalEvents(t, h, 2, "pr.stalemate")
	if len(evs) != 1 || evs[0].Message != "magnum stopped arguing in 1 thread after two rebuttals and an answer; the operator decides" {
		t.Fatalf("stalemate events: %+v", evs)
	}

	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}, Replies: true})
	h.tick() // the request, then its round, which finds the same answer
	if _, ok := kvValue(h, KVPRStalemate(pr.ID)); ok {
		t.Fatal("the flag outlived the operator's request, or the same answer raised it again")
	}
	if seen := mustKV(t, h, kvPRStalemateSeen(pr.ID)); seen != `{"PRRT_A":206}` {
		t.Fatalf("seen = %s", seen)
	}

	repliedRounds(h, pipeline.StopThread{ID: stop.ID, URL: stop.URL, LastReply: 207})
	h.advance(3 * time.Hour)
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{threadReply(h, "alice")}})
	h.advance(3 * time.Minute)
	h.tick()
	if st, ok := ParseStalemate(mustKV(t, h, KVPRStalemate(pr.ID))); !ok || st.Threads[0].LastReply != 207 {
		t.Fatalf("a newer answer: stalemate %+v", st)
	}
}

// 31 of the 37 threads the pr.stalemate events named ended in the author's
// "fixed": nothing was left to argue, yet the PR waited on the operator, two
// of them for over 30 days. A stopped thread whose last answer is a fix
// (pipeline.StopThread.Fixed) raises no flag and no event; beside a declined
// one it is not named; and a flagged thread whose author then says fixed
// leaves the flag, with no seen mark.
func TestAStoppedThreadWhoseLastAnswerIsAFixIsNoStalemate(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	fixed := pipeline.StopThread{ID: "PRRT_A", URL: "https://github.com/talkable/talkable/pull/2#discussion_r1", LastReply: 206, Fixed: true}
	declined := pipeline.StopThread{ID: "PRRT_B", URL: "https://github.com/talkable/talkable/pull/2#discussion_r2", LastReply: 306}
	id := h.pr(2).ID
	round := func(stops ...pipeline.StopThread) {
		t.Helper()
		repliedRounds(h, stops...)
		h.advance(3 * time.Hour)
		reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{threadReply(h, "alice")}})
		h.advance(3 * time.Minute)
		h.tick()
		h.wantState(2, store.PRReviewed)
	}
	round(fixed)
	if v, ok := kvValue(h, KVPRStalemate(id)); ok {
		t.Errorf("stalemate = %s for a thread its author fixed", v)
	}
	if evs := approvalEvents(t, h, 2, "pr.stalemate"); len(evs) != 0 {
		t.Errorf("stalemate events for a thread its author fixed: %+v", evs)
	}
	round(fixed, declined)
	if st, ok := ParseStalemate(mustKV(t, h, KVPRStalemate(id))); !ok || len(st.Threads) != 1 || st.Threads[0].ID != declined.ID {
		t.Errorf("stalemate = %+v, want the declined thread alone", st)
	}
	evs := approvalEvents(t, h, 2, "pr.stalemate")
	if len(evs) != 1 || evs[0].Message != "magnum stopped arguing in 1 thread after two rebuttals and an answer; the operator decides" ||
		strings.Contains(string(evs[0].Data), fixed.URL) {
		t.Errorf("stalemate events = %+v, want one that names the declined thread alone", evs)
	}
	declined.LastReply, declined.Fixed = 307, true
	round(fixed, declined)
	if v, ok := kvValue(h, KVPRStalemate(id)); ok {
		t.Errorf("stalemate = %s after the declined thread was fixed", v)
	}
	if v, ok := kvValue(h, kvPRStalemateSeen(id)); ok {
		t.Errorf("stalemate_seen = %s: a fix is no act of the operator", v)
	}
}

// A flag an earlier build raised for a fix stays on a PR that gets no more
// rounds, so the daemon's start drops it: the PR's newest threads file
// says that the flagged answer is a fix. A thread it calls declined, one
// answered again since (another last reply), and a PR whose rounds left no
// such file keep their flag.
func TestAStartDropsAStalemateThatEndedInAFix(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	flag := func(n int, threads ...StalemateThread) int64 {
		t.Helper()
		v, _ := json.Marshal(Stalemate{Threads: threads, Since: h.clock.Now()})
		id := h.pr(n).ID
		if err := h.st.SetKV(h.ctx, KVPRStalemate(id), string(v)); err != nil {
			t.Fatal(err)
		}
		return id
	}
	thread := func(id string, reply int64, class string) string {
		return fmt.Sprintf(`{"id":%q,"stop":true,"replies":[{"id":1,"author":"alice","class":"other"},{"id":%d,"author":"alice","class":%q}]}`, id, reply, class)
	}
	threadsRun := func(prID int64, round int, threads ...string) {
		t.Helper()
		dir := t.TempDir()
		if threads != nil {
			if err := os.WriteFile(filepath.Join(dir, pipeline.ThreadsFile), []byte("["+strings.Join(threads, ",")+"]"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		h.advance(time.Minute)
		if _, err := h.st.CreateRun(h.ctx, store.Run{PRID: prID, Round: round, Role: store.RoleJudge, Kind: pipeline.KindRereview, TargetSHA: "b1",
			ReviewerLogin: magnumApp, State: store.RunFailed, PromptText: "judge", ReportPath: new(filepath.Join(dir, "codex-judge.json"))}); err != nil {
			t.Fatal(err)
		}
	}
	two := flag(2, StalemateThread{ID: "A", URL: "u1", LastReply: 206}, StalemateThread{ID: "B", URL: "u2", LastReply: 306},
		StalemateThread{ID: "C", URL: "u3", LastReply: 407})
	one := flag(1, StalemateThread{ID: "D", URL: "u4", LastReply: 506})
	threadsRun(two, 2, thread("A", 206, "won't fix"), thread("B", 306, "fixed")) // an older round's
	threadsRun(two, 3, thread("A", 206, "fixed"), thread("B", 306, "won't fix"), thread("C", 406, "fixed"))
	threadsRun(two, 4) // a continued turn reads no threads
	threadsRun(one, 1)
	h.startup()
	st, _ := ParseStalemate(mustKV(t, h, KVPRStalemate(two)))
	if len(st.Threads) != 2 || st.Threads[0].ID != "B" || st.Threads[1].ID != "C" {
		t.Errorf("#2's flag = %+v, want B (declined) and C (answered since)", st.Threads)
	}
	if st, _ := ParseStalemate(mustKV(t, h, KVPRStalemate(one))); len(st.Threads) != 1 {
		t.Errorf("#1's flag = %+v, want it kept: no threads file says its answer", st.Threads)
	}
	h.advance(time.Minute)
	threadsRun(two, 5, thread("B", 306, "fixed"), thread("C", 407, "fixed"))
	h.startup()
	if v, ok := kvValue(h, KVPRStalemate(two)); ok {
		t.Errorf("#2's flag = %s, want none: both answers are fixes", v)
	}
}

// A stalemate waits on the operator since the round that raised it
// (Stalemate.Since, which the screens and the list of what waits on you
// show): a later round that flags another thread too keeps that time, and
// any other write of the PR leaves it; once the flag is gone, the next one
// starts at its own round. Before, the screens took magnum's last write of
// the PR row, which every poll moves.
func TestAStalemateKeepsTheTimeItWasRaised(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	a := pipeline.StopThread{ID: "PRRT_A", URL: "https://github.com/talkable/talkable/pull/2#discussion_r1", LastReply: 206}
	b := pipeline.StopThread{ID: "PRRT_B", URL: "https://github.com/talkable/talkable/pull/2#discussion_r2", LastReply: 306}
	round := func(stops ...pipeline.StopThread) (Stalemate, time.Time) {
		t.Helper()
		repliedRounds(h, stops...)
		h.advance(3 * time.Hour)
		reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{threadReply(h, "alice")}})
		h.advance(3 * time.Minute)
		at := h.clock.Now()
		h.tick()
		pr := h.wantState(2, store.PRReviewed)
		v, _ := kvValue(h, KVPRStalemate(pr.ID))
		st, _ := ParseStalemate(v)
		return st, at
	}
	first, raised := round(a)
	if len(first.Threads) != 1 || first.Since.Before(raised) || first.Since.After(h.clock.Now()) {
		t.Fatalf("the first flag %+v: want its round's time (%v)", first, raised)
	}
	grown, _ := round(a, b)
	if len(grown.Threads) != 2 || !grown.Since.Equal(first.Since) {
		t.Fatalf("a second thread: flag %+v, want the first's time %v", grown, first.Since)
	}
	if cleared, _ := round(); len(cleared.Threads) != 0 {
		t.Fatalf("the judge settled both: flag %+v", cleared)
	}
	again, at := round(a)
	if len(again.Threads) != 1 || again.Since.Before(at) {
		t.Fatalf("a flag after none: %+v, want its own round's time (%v)", again, at)
	}
}

// A stalemate flagged by a build that kept no time for it (Stalemate.Since
// zero) takes, at the daemon's start, the oldest time the registry proves
// it stood: of each of its threads, the newest pr.stalemate event that
// names it (the flag holds that answer since), the oldest of those; with no
// such event left (a prune took them), the start itself. That time then
// stays, at a later start too. Before, such a flag kept no time until it
// cleared, and both screens counted it from magnum's last write of the PR's
// row, which every poll moves.
func TestAStalemateFlaggedBeforeItsTimeWasKeptTakesTheTimeItsEventsProve(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	a := StalemateThread{ID: "PRRT_A", URL: "https://github.com/talkable/talkable/pull/2#discussion_r1", LastReply: 206}
	b := StalemateThread{ID: "PRRT_B", URL: "https://github.com/talkable/talkable/pull/2#discussion_r2", LastReply: 306}
	c := StalemateThread{ID: "PRRT_C", URL: "https://github.com/talkable/talkable/pull/1#discussion_r3", LastReply: 406}
	now := h.clock.Now()
	flagged := now.Add(-50 * time.Hour)
	for _, ev := range []struct {
		at  time.Time
		url string
	}{
		{now.Add(-200 * time.Hour), a.URL}, // an earlier flag of thread A, which the operator saw
		{flagged, a.URL},                   // A's answer the flag holds
		{now.Add(-20 * time.Hour), b.URL},  // B joined later
	} {
		data, _ := json.Marshal(map[string]any{"threads": []string{ev.url}})
		if _, err := h.st.AppendEvent(h.ctx, store.Event{At: ev.at, Level: "warn", Subject: new("pr:talkable/talkable#2"),
			Kind: "pr.stalemate", Message: "magnum stopped arguing", Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	old := func(n int, threads ...StalemateThread) int64 {
		t.Helper()
		v, _ := json.Marshal(map[string]any{"threads": threads}) // a build before Since
		id := h.pr(n).ID
		if err := h.st.SetKV(h.ctx, KVPRStalemate(id), string(v)); err != nil {
			t.Fatal(err)
		}
		return id
	}
	two, one := old(2, a, b), old(1, c)
	h.advance(time.Minute)
	started := h.clock.Now()
	h.startup()
	since := func(id int64) time.Time {
		t.Helper()
		st, ok := ParseStalemate(mustKV(t, h, KVPRStalemate(id)))
		if !ok {
			t.Fatalf("the flag of %d is gone", id)
		}
		return st.Since
	}
	if got := since(two); !got.Equal(flagged) {
		t.Errorf("#2's flag since %v, want %v: the newest event of A, older than B's", got, flagged)
	}
	if got := since(one); !got.Equal(started) {
		t.Errorf("#1's flag since %v, want the start %v: no event names its thread", got, started)
	}
	h.advance(time.Hour)
	h.startup()
	if got := since(one); !got.Equal(started) {
		t.Errorf("#1's flag since %v after a later start, want %v kept", got, started)
	}
}

// A round whose judge settles a stopped thread (pipeline.RoundResult.Stops
// leaves it out: the judge accepted the answer) clears the flag an earlier
// round raised, and marks nothing seen: when a later round's judge holds the
// same answer open again, the PR is flagged again.
func TestAStalemateTheJudgeSettlesClearsWithoutASeenMark(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	stop := pipeline.StopThread{ID: "PRRT_A", URL: "https://github.com/talkable/talkable/pull/2#discussion_r1", LastReply: 206}
	round := func(stops ...pipeline.StopThread) {
		t.Helper()
		repliedRounds(h, stops...)
		h.advance(3 * time.Hour)
		reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{threadReply(h, "alice")}})
		h.advance(3 * time.Minute)
		h.tick()
		h.wantState(2, store.PRReviewed)
	}
	round(stop)
	pr := h.wantState(2, store.PRReviewed)
	if _, ok := ParseStalemate(mustKV(t, h, KVPRStalemate(pr.ID))); !ok {
		t.Fatal("the first round raised no flag")
	}
	round()
	if v, ok := kvValue(h, KVPRStalemate(pr.ID)); ok {
		t.Fatalf("stalemate = %s after the judge settled the thread", v)
	}
	if v, ok := kvValue(h, kvPRStalemateSeen(pr.ID)); ok {
		t.Fatalf("stalemate_seen = %s: the judge's settling is no act of the operator", v)
	}
	round(stop)
	if st, ok := ParseStalemate(mustKV(t, h, KVPRStalemate(pr.ID))); !ok || st.Threads[0].LastReply != 206 {
		t.Fatalf("the same answer held open again: stalemate %+v", st)
	}
	if evs := approvalEvents(t, h, 2, "pr.stalemate"); len(evs) != 2 {
		t.Fatalf("stalemate events: %+v", evs)
	}
}

// A round paused on a usage limit flags its stopped threads before its
// judge decided them; the continued turn that finishes the judge's work
// reads no threads but carries that judge's stops_open
// (pipeline.RoundResult.StopsOpen): the flag keeps only the threads the
// judge holds open, marks nothing seen and raises no event. A continue
// whose result names none leaves the flag as it is.
func TestAContinuedTurnSettlesTheStalemateItsPausedRoundFlagged(t *testing.T) {
	storetest.Parallel(t)
	a := pipeline.StopThread{ID: "PRRT_A", URL: "https://github.com/talkable/talkable/pull/2#discussion_r1", LastReply: 206}
	d := pipeline.StopThread{ID: "PRRT_D", URL: "https://github.com/talkable/talkable/pull/2#discussion_r5", LastReply: 506}
	for _, tc := range []struct {
		name  string
		given bool
		open  []string
		want  []string // the flag's threads after the continue; nil: no flag
	}{
		{"the judge holds one open", true, []string{"PRRT_D", "PRRT_B"}, []string{"PRRT_D"}},
		{"the judge settles both", true, []string{}, nil},
		{"a result without stops_open", false, nil, []string{"PRRT_A", "PRRT_D"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reviewedPR(2, "b1")
			resetAt := h.clock.Now().Add(5 * time.Hour)
			h.rd.mu.Lock()
			h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
				switch {
				case in.Kind == pipeline.KindContinue:
					return pipeline.RoundResult{Outcome: pipeline.OutcomePosted, Round: in.Round, TargetSHA: in.TargetSHA, ReviewID: 99, Event: "COMMENTED",
						StopsOpen: tc.open, StopsOpenGiven: tc.given}, nil
				case in.Replies == 0:
					return h.rd.posted(h.ctx, in, 99)
				}
				run, err := h.st.CreateRun(h.ctx, store.Run{PRID: in.PR.ID, Round: 2, Role: store.RoleJudge, Kind: in.Kind,
					TargetSHA: in.TargetSHA, Identity: in.PR.Identity, ReviewerLogin: magnumApp, State: store.RunPending, PromptText: "judge"})
				if err != nil {
					return failRound(t, err)
				}
				now := h.clock.Now()
				if err := h.st.TransitionRun(h.ctx, run.ID, nil, store.RunFailed, func(u *store.RunUpdate) {
					u.Set("submitted_at", now)
					u.Set("outcome", pipeline.OutcomeUsageLimit)
					u.Set("error", "judge pane: usage limit")
				}); err != nil {
					return failRound(t, err)
				}
				return pipeline.RoundResult{Outcome: pipeline.OutcomeUsageLimit, Round: 2, TargetSHA: in.TargetSHA, JudgeRunID: run.ID,
					JudgePromptedAt: now, ThreadsRead: true, Stops: []pipeline.StopThread{a, d},
					Pause: &pipeline.Pause{Kind: string(agents.HealthUsageLimit), Tool: agents.KindCodex, Until: resetAt}}, nil
			}
			h.rd.mu.Unlock()
			h.advance(3 * time.Hour)
			reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{threadReply(h, "alice")}})
			h.advance(3 * time.Minute)
			h.tick()
			pr := h.wantState(2, store.PRPaused)
			if st, ok := ParseStalemate(mustKV(t, h, KVPRStalemate(pr.ID))); !ok || len(st.Threads) != 2 {
				t.Fatalf("the paused round's flag: %+v", st)
			}

			h.advance(5 * time.Hour)
			h.tick()
			if ins := h.rd.all(); len(ins) != 3 || ins[2].Kind != pipeline.KindContinue {
				t.Fatalf("rounds: %d, the last %+v", len(ins), ins[len(ins)-1].Kind)
			}
			var got []string
			if v, ok := kvValue(h, KVPRStalemate(pr.ID)); ok {
				st, _ := ParseStalemate(v)
				for _, th := range st.Threads {
					got = append(got, th.ID)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("flag after the continue: %v, want %v", got, tc.want)
			}
			if v, ok := kvValue(h, kvPRStalemateSeen(pr.ID)); ok {
				t.Fatalf("stalemate_seen = %s: the judge's decision is no act of the operator", v)
			}
			if evs := approvalEvents(t, h, 2, "pr.stalemate"); len(evs) != 1 {
				t.Fatalf("stalemate events: %+v", evs)
			}
		})
	}
}

// The live cases (2026-11-09): replies in magnum's threads that an earlier
// build could not read (the timeline never lists them) came on PRs whose
// Details that build read after them, and nothing changed on GitHub since,
// so no poll read those Details again. The first poll of a repository on a
// build whose Details read more (detailsEpoch) reads them once for every
// open PR magnum reviewed at its head, unchanged or not: the reply that
// waited is pending and starts the wait for its reply round. A PR magnum
// never reviewed is not read again, and the next poll reads nothing more.
func TestTheFirstPollOfABuildThatReadsMoreDetailsReReadsTheReviewedPRsOnce(t *testing.T) {
	h := newHarness(t)
	pr := h.reviewedPR(2, "b1")
	h.e.delKV(h.ctx, kvRepoDetailsEpoch(pr.RepoID)) // a registry an earlier build polled
	// Neither PR changed on GitHub since that build last read them.
	poll := func(remarks ...github.Remark) {
		t.Helper()
		h.open(prSpec{n: 1, head: "base1", updated: deref(h.pr(1).GHUpdatedAt)},
			prSpec{n: 2, head: "b1", updated: deref(pr.GHUpdatedAt), remarks: remarks})
		h.tick()
	}
	h.advance(10 * time.Minute)
	reply := threadReply(h, "alice")
	h.advance(time.Minute)
	before := h.gh.count("details:")
	poll(reply)
	if n, two := h.gh.count("details:")-before, h.gh.count("details:talkable/talkable:[2]"); n != 1 || two == 0 {
		t.Fatalf("details read %d times (of the reviewed PR alone: %d), want once, of it alone", n, two)
	}
	if got := h.wantState(2, store.PRRereviewPending); len(got.PendingReplies()) != 1 {
		t.Fatalf("pending replies = %d, want the one that waited", len(got.PendingReplies()))
	}
	if v := mustKV(t, h, kvRepoDetailsEpoch(pr.RepoID)); v != detailsEpoch {
		t.Fatalf("details epoch = %q, want %q", v, detailsEpoch)
	}

	h.advance(time.Minute)
	before = h.gh.count("details:")
	poll(reply, threadReply(h, "alice"))
	if n := h.gh.count("details:") - before; n != 0 {
		t.Fatalf("the next poll read the unchanged PRs' details again (%d)", n)
	}
}

// reply_debounce = 0 turns reply rounds off: the replies are kept and
// counted, nothing starts.
func TestReplyDebounceZeroStartsNoReplyRound(t *testing.T) {
	h := newHarness(t)
	h.cfg.Daemon.ReplyDebounce.Duration = 0
	h.reviewedPR(2, "b1")
	h.advance(10 * time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{threadReply(h, "alice")}})
	if pr := h.wantState(2, store.PRReviewed); len(pr.PendingReplies()) != 1 {
		t.Fatalf("pending = %d", len(pr.PendingReplies()))
	}
}

// A continued turn of a paused reply round may still end replied; one of
// another round may not.
func TestAContinuedReplyRoundKeepsItsReplies(t *testing.T) {
	h := newHarness(t)
	pr := h.reviewedPR(2, "b1")
	start := h.clock.Now()
	h.e.noteReplyRound(h.ctx, pr.ID, "b1", 2, start)
	pr.LastRoundStartedAt = &start
	if n := h.e.continuedReplies(h.ctx, pr, "b1"); n != 2 {
		t.Fatalf("continued replies = %d, want 2", n)
	}
	later := start.Add(time.Hour)
	pr.LastRoundStartedAt = &later
	if n := h.e.continuedReplies(h.ctx, pr, "b1"); n != 0 {
		t.Fatalf("another round's continue: replies = %d", n)
	}
	if n := h.e.continuedReplies(h.ctx, pr, "b2"); n != 0 {
		t.Fatalf("another head: replies = %d", n)
	}
}

// A reply round only answers in magnum's threads, so it leaves the
// re-review interval to the last review round: the author's push 10 minutes
// after it, 3 hours after that review, is not held by min_rereview_interval
// (30m), only by the push quiet period. A push 10 minutes after a review
// round still is.
func TestAReplyRoundDoesNotRestartTheRereviewInterval(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		reply bool
	}{{"after a reply round", true}, {"after a review round", false}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			reviewed := h.reviewedPR(2, "b1")
			start := deref(reviewed.LastRoundStartedAt)
			var remarks []github.Remark
			if tc.reply {
				repliedRounds(h)
				h.advance(3 * time.Hour)
				remarks = []github.Remark{threadReply(h, "alice")}
				reqPoll(h, prSpec{n: 2, head: "b1", remarks: remarks})
				h.advance(3 * time.Minute)
				h.tick()
				if n := len(h.rd.all()); n != 2 {
					t.Fatalf("rounds = %d, want the reply round", n)
				}
				if pr := h.wantState(2, store.PRReviewed); !deref(pr.LastRoundStartedAt).Equal(start) {
					t.Fatalf("last_round_started_at = %v, want the review round's %v", pr.LastRoundStartedAt, start)
				}
			}
			h.advance(10 * time.Minute)
			pushed := h.clock.Now()
			reqPoll(h, prSpec{n: 2, head: "b2", remarks: remarks})
			pr := h.wantState(2, store.PRRereviewPending)
			want := pushed.Add(5 * time.Minute) // the push quiet period
			if !tc.reply {
				want = start.Add(30 * time.Minute) // the re-review interval
			}
			if pr.NextEligibleAt == nil || !pr.NextEligibleAt.Equal(want) {
				t.Fatalf("next eligible = %v, want %v", pr.NextEligibleAt, want)
			}
		})
	}
}

// A push during a reply round is settled as one during a review round: its
// delta since the review is measured, so a small one gets a delta check of
// the judge alone, not a full round.
func TestAPushDuringAReplyRoundGetsTheDeltaCheckOfAReviewRound(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	repliedRounds(h)
	h.advance(3 * time.Hour)
	reply := threadReply(h, "alice")
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{reply}})
	h.advance(3 * time.Minute)
	h.rd.gate = make(chan struct{})
	before := len(h.rd.all())
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.awaitRound(before)
	h.advance(time.Minute)
	h.gh.compare["b1...b2"] = github.CompareStats{Commits: 1}
	h.gh.files = map[string][]github.FileDelta{"b1...b2": codePatch(1)}
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2", remarks: []github.Remark{reply}})
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	close(h.rd.gate)
	h.settle()
	pr := h.wantState(2, store.PRRereviewPending)
	if rec, ok := h.e.deltaRecord(h.ctx, pr.ID); !ok || rec.From != "b1" || rec.To != "b2" || rec.Lines != 1 {
		t.Fatalf("delta record = %+v (%v), want b1..b2 measured", rec, ok)
	}
	h.rd.gate = nil
	h.advance(10 * time.Minute)
	h.tick()
	ins := h.rd.all()
	if len(ins) != before+2 {
		t.Fatalf("rounds = %d, want the check of b2", len(ins))
	}
	if in := ins[len(ins)-1]; in.TargetSHA != "b2" || in.DeltaCheck == nil || in.DeltaCheck.Lines != 1 {
		t.Fatalf("round after the push: target %s delta check %+v, want a delta check of b2", in.TargetSHA, in.DeltaCheck)
	}
}

// mustKV reads a kv value that must be set.
func mustKV(t *testing.T, h *harness, key string) string {
	t.Helper()
	v, ok := kvValue(h, key)
	if !ok {
		t.Fatalf("kv %s is not set", key)
	}
	return v
}

// A reply that queued a re-decision and is gone before its round (deleted,
// or past the timeline items GitHub lists) used to leave the PR waiting, and
// the same-head round with nothing to re-decide posted a full review again.
// The PR goes back to reviewed, with an event, and no round follows.
func TestAReplyThatIsGoneTakesThePRBackToReviewed(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	h.advance(10 * time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{threadReply(h, "alice")}})
	h.wantState(2, store.PRRereviewPending)
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{}})
	pr := h.wantState(2, store.PRReviewed)
	if pr.NextEligibleAt != nil || len(pr.PendingReplies()) != 0 || deref(pr.ReviewedSHA) != "b1" {
		t.Fatalf("back to reviewed: next eligible %v, pending %d, reviewed %q", pr.NextEligibleAt, len(pr.PendingReplies()), deref(pr.ReviewedSHA))
	}
	evs := approvalEvents(t, h, 2, "pr.reviewed")
	if len(evs) != 1 || evs[0].Message != "rereview_pending → reviewed: the replies that queued the re-decision are gone; the review stands" {
		t.Fatalf("pr.reviewed events: %+v", evs)
	}
	h.advance(time.Hour)
	h.tick()
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("rounds = %d: a same-head round ran with nothing to re-decide", n)
	}
}

// A same-head wait that is not the replies' stays when they go: a review
// request waits for its round, and so does the retry of a requested round
// that failed.
func TestAWaitThatIsNotTheRepliesStaysWhenTheyGo(t *testing.T) {
	storetest.Parallel(t)
	t.Run("a review request", func(t *testing.T) {
		h := newHarness(t)
		h.reviewedPR(2, "b1")
		h.advance(10 * time.Minute)
		ask := reqAsk(h, "alice", askedPoll)
		reqPoll(h, prSpec{n: 2, head: "b1", requests: []github.ReviewRequestEvent{ask}, remarks: []github.Remark{threadReply(h, "alice")}})
		h.wantState(2, store.PRRereviewPending)
		reqPoll(h, prSpec{n: 2, head: "b1", requests: []github.ReviewRequestEvent{ask}, remarks: []github.Remark{}})
		h.wantState(2, store.PRRereviewPending)
	})
	t.Run("the retry of a requested round", func(t *testing.T) {
		h := newHarness(t)
		pr := h.reviewedPR(2, "b1")
		h.advance(10 * time.Minute)
		started := h.clock.Now()
		if err := h.st.TransitionPR(h.ctx, pr.ID, []string{store.PRReviewed}, store.PRRereviewPending, func(u *store.PRUpdate) {
			u.Set("last_round_started_at", started)
			u.Set("attempts", 1)
			u.Set("next_attempt_at", started.Add(time.Hour))
			u.Set("last_error", "timeout: judge_timeout passed")
		}); err != nil {
			t.Fatal(err)
		}
		reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{}})
		h.wantState(2, store.PRRereviewPending)
	})
}

// `magnum review --replies` marks its forced round a re-decision of the
// replies (kvPRRedecide). A round of it that ended in needs_attention or in
// a dry run left the mark, so a later plain `magnum review` answered in the
// threads instead of posting a review. The mark ends with its request, and
// a plain request clears one an older daemon left.
func TestAReDecisionMarkEndsWithItsRequest(t *testing.T) {
	storetest.Parallel(t)
	for _, end := range []string{"needs attention", "dry run"} {
		t.Run(end, func(t *testing.T) {
			h := newHarness(t)
			pr := h.reviewedPR(2, "b1")
			h.advance(10 * time.Minute)
			// Replies older than reply tracking: no reply round of their own.
			h.e.setKV(h.ctx, kvRepliesSince, store.FormatTime(h.clock.Now().Add(time.Minute)))
			reqPoll(h, prSpec{n: 2, head: "b1", remarks: []github.Remark{threadReply(h, "alice")}})
			h.wantState(2, store.PRReviewed)
			h.rd.mu.Lock()
			h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
				switch {
				case in.Replies == 0:
					return h.rd.posted(h.ctx, in, 99)
				case in.DryRun:
					return pipeline.RoundResult{Outcome: pipeline.OutcomeDryRun, Event: "COMMENTED", TargetSHA: in.TargetSHA}, nil
				}
				return pipeline.RoundResult{Outcome: pipeline.OutcomeNeedsAttention, TargetSHA: in.TargetSHA, Error: "nothing posted"}, nil
			}
			h.rd.mu.Unlock()
			h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}, Replies: true, DryRun: end == "dry run"})
			h.tick()
			if ins := h.rd.all(); len(ins) != 2 || ins[1].Replies != 1 {
				t.Fatalf("magnum review --replies: rounds %d, replies %d", len(ins), ins[len(ins)-1].Replies)
			}
			if _, ok := kvValue(h, kvPRRedecide(pr.ID)); ok {
				t.Fatal("the re-decision mark outlived its round")
			}
			h.e.setKV(h.ctx, kvPRRedecide(pr.ID), "1") // left by an older daemon
			h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
			h.tick()
			ins := h.rd.all()
			if len(ins) != 3 || !ins[2].SameHead || ins[2].Replies != 0 {
				t.Fatalf("magnum review: rounds %d, same head %v, replies %d", len(ins), ins[len(ins)-1].SameHead, ins[len(ins)-1].Replies)
			}
			if got := h.wantState(2, store.PRReviewed); deref(got.LastReviewID) != 199 {
				t.Fatalf("last review %d, want the posted 199", deref(got.LastReviewID))
			}
		})
	}
}
