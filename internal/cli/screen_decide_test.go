package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// The factory screen's call card posts its replies through the board's
// actions (screenActions), as `magnum fix --decide` does: the plan first, a
// dry run of the daemon that fixes the PR, whose words are the screen's
// y/N, then the replies, the same ones in the same order, bound to the
// factory's plan (magnum's binds nothing, as on the terminal).

// screenReplies are a call card's two replies, in its order.
var screenReplies = []tui.CallReply{{Thread: 4322458360, Text: "(b) keep field choices, show every conflicting setting"},
	{Thread: 4322458400, Text: "Won't fix: no migration here"}}

// screenDecisions are screenReplies as magnum's request carries them.
var screenDecisions = []engine.FixDecision{{Thread: 4322458360, Text: "(b) keep field choices, show every conflicting setting"},
	{Thread: 4322458400, Text: "Won't fix: no migration here"}}

// magnumDecidePlan is magnum's answer to a dry run of the decide.
const magnumDecidePlan = "dry run: would reply in 2 threads as zhuravel, then start fixing talkable#5: claude-fix fixes 2 findings, " +
	"cycle 1 of 3, then a forced re-review of what it pushes"

// The plan on magnum's PR is magnum's dry run of `magnum fix --decide` with
// the replies in their order: its words are the y/N ("dry run: would " cut,
// the first letter up), and it binds nothing.
func TestScreenDecidePlanOnMagnumsPRAsksMagnumsDryRunWithTheReplies(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRNeedsAttention)
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, magnumDecidePlan) }
	acts := newScreenActions(h.c)
	defer acts.Close()
	res, err := acts.FixDecidePlan(context.Background(), "talkable#5", screenReplies)
	want := "Reply in 2 threads as zhuravel, then start fixing talkable#5: claude-fix fixes 2 findings, cycle 1 of 3, " +
		"then a forced re-review of what it pushes?"
	if err != nil || res.Ask != want || res.Decide != nil {
		t.Fatalf("the plan = %q (bound %+v), %v; want %q, unbound", res.Ask, res.Decide, err, want)
	}
	reqs := h.requests()
	if len(reqs) != 1 || reqs[0].Kind != engine.ReqFix {
		t.Fatalf("requests = %+v", reqs)
	}
	if p := actDecode[engine.FixPayload](t, reqs[0].Payload); !p.DryRun || !slices.Equal(p.Decide, screenDecisions) || p.Number != 5 {
		t.Errorf("the plan's payload = %+v, want a dry run of the replies in their order", p)
	}
}

// The y on magnum's PR sends the replies as the terminal's --decide does:
// the payload's Decide in their order, no dry run, unbound; a binding the
// screen passes is the factory's alone and changes nothing here.
func TestScreenDecideOnMagnumsPRSendsTheRepliesAsTheTerminalsDecideDoes(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRNeedsAttention)
	const answer = "fixing talkable#5: claude-fix fixes 2 findings, cycle 1 of 3; replied in 2 threads as zhuravel"
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, answer) }
	acts := newScreenActions(h.c)
	defer acts.Close()
	res, err := acts.FixDecide(context.Background(), "talkable#5", screenReplies, nil)
	if err != nil || !strings.Contains(res.Text, answer) {
		t.Fatalf("the decide = %q, %v", res.Text, err)
	}
	reqs := h.requests()
	if len(reqs) != 1 || reqs[0].Kind != engine.ReqFix {
		t.Fatalf("requests = %+v", reqs)
	}
	if p := actDecode[engine.FixPayload](t, reqs[0].Payload); p.DryRun || !slices.Equal(p.Decide, screenDecisions) || p.Done || p.Off || p.On {
		t.Errorf("the decide's payload = %+v, want the replies in their order", p)
	}
}

// The twin of TestFixDecideOnAFactoryPRBindsTheYToTheFactorysPlan for the
// screen: the plan is the factory's (its words the y/N, "would " cut), its
// binding is the plan's Ref, Kind, head, threads and time as the factory
// gave them, and the y sends the factory's decide with the same replies in
// the same order bound to it whole, from the screen.
func TestScreenDecideOnAFactoryPRBindsTheYToTheFactorysPlan(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRNeedsAttention)
	asked := factory.FixAsked{Head: "abc1234def5678", Threads: []int64{4322458360, 4322458400}, At: fh.now}
	const answer = "replied in 2 threads as zhuravel; queued a fix of zhuravel/trial#5"
	fh.answer = func(q registry.Request) (string, string) {
		if dryRun(t, q) {
			return registry.RequestDone, planResult(t, factory.ReqFixDecide, asked, "would reply in 2 threads as zhuravel, then queue a fix")
		}
		return registry.RequestDone, answer
	}
	acts := newScreenActions(fh.c)
	defer acts.Close()
	ctx := context.Background()
	res, err := acts.FixDecidePlan(ctx, shopRef, screenReplies)
	if err != nil || res.Ask != "Reply in 2 threads as zhuravel, then queue a fix?" {
		t.Fatalf("the plan = %q, %v", res.Ask, err)
	}
	d := res.Decide
	if d == nil || d.Ref != shopRef || d.Kind != factory.ReqFixDecide || d.Head != asked.Head || !slices.Equal(d.Threads, asked.Threads) ||
		!d.At.Equal(asked.At) {
		t.Fatalf("the plan binds %+v, want the factory's plan named %s (%s)", d, shopRef, factory.ReqFixDecide)
	}
	if res, err = acts.FixDecide(ctx, shopRef, screenReplies, d); err != nil || !strings.Contains(res.Text, answer) {
		t.Fatalf("the decide = %q, %v", res.Text, err)
	}
	reqs := fh.freqs()
	if len(reqs) != 2 || !dryRun(t, reqs[0]) || dryRun(t, reqs[1]) || reqs[1].Kind != factory.ReqFixDecide {
		t.Fatalf("the factory's requests %v, want the plan and the decide", freqKinds(reqs))
	}
	want := []factory.FixDecision{{Thread: 4322458360, Reply: screenReplies[0].Text}, {Thread: 4322458400, Reply: screenReplies[1].Text}}
	if p := actDecode[factory.FixDecidePayload](t, reqs[0].Payload); !slices.Equal(p.Decide, want) || p.Asked != nil {
		t.Errorf("the plan's payload %+v, want the replies in their order, unbound", p)
	}
	p := actDecode[factory.FixDecidePayload](t, reqs[1].Payload)
	if !slices.Equal(p.Decide, want) || p.Surface != screenSurface || p.Asked == nil || p.Asked.Ref != shopRef ||
		p.Asked.Kind != factory.ReqFixDecide || p.Asked.Head != asked.Head || !slices.Equal(p.Asked.Threads, asked.Threads) ||
		!p.Asked.At.Equal(asked.At) {
		t.Errorf("the decide's payload %+v (asked %+v), want the replies bound to the plan whole", p, p.Asked)
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// With no factory daemon (R1) neither the plan nor the post queues
// anything, in the words of the fix commands.
func TestScreenDecideOnAFactoryPRWithoutAFactoryDaemonQueuesNothing(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRNeedsAttention)
	fh.fpid = 0
	acts := newScreenActions(fh.c)
	defer acts.Close()
	ctx := context.Background()
	if _, err := acts.FixDecidePlan(ctx, shopRef, screenReplies); err == nil ||
		!strings.Contains(err.Error(), "the factory fixes this PR, and no factory daemon is running: nothing was queued") {
		t.Errorf("the plan's error %v, want R1's words", err)
	}
	if _, err := acts.FixDecide(ctx, shopRef, screenReplies, &tui.DecideAsked{Ref: shopRef, Kind: factory.ReqFixDecide}); err == nil ||
		!strings.Contains(err.Error(), "the factory fixes this PR, and no factory daemon is running: nothing was queued") {
		t.Errorf("the decide's error %v, want R1's words", err)
	}
	if reqs, mreqs := fh.freqs(), fh.requests(); len(reqs) != 0 || len(mreqs) != 0 {
		t.Errorf("queued %v in the factory's and %+v in magnum's", freqKinds(reqs), mreqs)
	}
}

// An answer that is no plan is the error, never a question: magnum's of a
// daemon from before the plan's words (or its dry run of a fix it would
// hold, which posts nothing), the factory's of a build before its plan.
func TestScreenDecidePlanThatIsNoPlanIsAnError(t *testing.T) {
	for name, tc := range map[string]struct{ answer, want string }{
		"magnum's old build": {"dry run: would start fixing talkable#5: claude-fix fixes 2 findings, cycle 1 of 3",
			"this daemon predates the plan of your replies: restart it (`magnum daemon-restart`), then ask again; nothing was posted"},
		"magnum's held fix": {"dry run: would hold the fix of talkable#5 (the GitHub budget is low): it starts when the budget recovers",
			"magnum holds the fix rather than post your replies now (dry run: would hold the fix of talkable#5"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newActHarness(t)
			h.pid = 4242
			h.seedPR("talkable/talkable", 5, store.PRNeedsAttention)
			h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, tc.answer) }
			acts := newScreenActions(h.c)
			defer acts.Close()
			res, err := acts.FixDecidePlan(context.Background(), "talkable#5", screenReplies)
			if err == nil || !strings.Contains(err.Error(), tc.want) || res.Ask != "" {
				t.Errorf("the plan = %q, %v; want the error %q and no question", res.Ask, err, tc.want)
			}
		})
	}
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRNeedsAttention)
	fh.answerAll(registry.RequestDone, "replied in 2 threads as zhuravel")
	acts := newScreenActions(fh.c)
	defer acts.Close()
	res, err := acts.FixDecidePlan(context.Background(), shopRef, screenReplies)
	if err == nil || !strings.Contains(err.Error(), "the factory daemon answered no plan (replied in 2 threads as zhuravel): "+
		"`magnum factory install` restarts it on this build; nothing was sent") || res.Ask != "" || res.Decide != nil {
		t.Errorf("the factory's plan = %q (%+v), %v; want the error and no question", res.Ask, res.Decide, err)
	}
}
