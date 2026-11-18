package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// A call you decided stays a call until a fix run is handed it
// (kvPRFixDecided): `magnum fix --decide` records the calls it planned
// against before its replies go out, so a start it could not make at once
// still reads your reply as a decision after the look dropped its call.

// The decide posts your reply, then its start is refused: a round took the
// PR as the reply went out, and the start says to run `magnum fix` again
// shortly. The look then reads GitHub, finds the finding answered by your
// reply, drops its key and its call, and lifts its raise. The `magnum fix`
// after it hands its fixer your reply as your decision: the run's external
// file lists the thread under decisions, your posted reply the decision.
func TestADecidedCallReachesAStartTheDecideCouldNotMake(t *testing.T) {
	h, _ := lookRaised(t, lookCallEntry)
	fixerBy(h, nil, func(run store.Run) (string, string) { return "", fixReport(run.ID, "nothing", noReplies, "none") })
	pr := h.pr(2)
	h.gh.mu.Lock()
	h.gh.onReply = func() { // a round takes the PR as your reply goes out
		if !h.e.reserve(pr.ID, &roundHandle{cancel: func() {}}) {
			t.Error("the PR could not be reserved")
		}
	}
	h.gh.mu.Unlock()
	id := h.fix(FixPayload{Decide: []FixDecision{{Thread: lookCallThread, Text: lookCallReply}}})
	h.handle()
	r := h.request(id)
	if res := deref(r.Result); r.State != store.RequestFailed || !strings.Contains(res, "replied in 1 thread as zhuravel: ") ||
		!strings.Contains(res, "but no loop started") {
		t.Fatalf("the decide %s %q, want your reply posted and no loop started", r.State, res)
	}
	h.gh.mu.Lock()
	h.gh.onReply = nil
	all := h.gh.threads[2][0].AllComments()
	posted := all[len(all)-1].URL
	h.gh.mu.Unlock()
	h.e.unreserve(pr.ID)

	h.advance(time.Minute)
	h.touch(fixHead)
	if err := h.e.autofixOpen(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.settle()
	if l := h.ledgerOf(2); slices.Contains(l.Raised, "rthread:4302866800") || len(l.LookCalls) != 0 {
		t.Fatalf("after the look's read the ledger raised %v with look calls %+v, want the answered key and its call dropped", l.Raised,
			l.LookCalls)
	}
	if runs := h.fixRuns(pr.ID); len(runs) == 1 {
		id = h.fix(FixPayload{})
		h.handle()
		h.wantDone(id)
	}
	runs := h.fixRuns(pr.ID)
	if len(runs) != 2 {
		t.Fatalf("fix runs = %d, want the loop after your decide", len(runs))
	}
	x := readExternalOf(t, runs[1])
	if i := slices.IndexFunc(x.Decisions, func(th externalThread) bool { return th.CommentID == lookCallThread }); i < 0 ||
		!x.Decisions[i].Decision || x.Decisions[i].DecisionURL != posted {
		t.Fatalf("decisions %+v, want thread %d with your decision at %s", x.Decisions, lookCallThread, posted)
	}
}
