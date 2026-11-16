package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

const (
	// mergePlan is the daemon's answer to a dry run of a merge of the
	// parent, and mergeAnswer to the merge.
	mergePlan   = "dry run: would merge the parent of talkable/talkable#5: magnum merges master at c0c0c0c into feature as fixer-app[bot], with no conflict"
	mergeAnswer = "merging the parent of talkable/talkable#5: magnum merges master at c0c0c0c into feature as fixer-app[bot], with no conflict; " +
		"`magnum abort talkable/talkable#5` stops it"
)

// mergeAsked is what the daemon's plan (mergePlan) asks about: the PR's
// head, master at c0c0c0c, no conflict, planned at mergePlannedAt.
var mergeAsked = engine.MergeAsked{Head: "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1", Base: "master",
	Tip: "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0", At: time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)}

// mergePlanResult is the daemon's answer to the dry run, as the engine
// writes it: the plan as JSON on its first line, then its words
// (mergePlan).
func mergePlanResult(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(engine.MergePlan{Ref: "talkable/talkable#5", Asked: mergeAsked, Text: mergePlan})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n" + mergePlan
}

// mergeDaemon answers each pending request as the daemon does: a dry run
// with mergePlanResult, a merge with mergeAnswer.
func (h *actHarness) mergeDaemon() {
	h.onSleep = func(h *actHarness) {
		for _, r := range h.requests() {
			if r.State != store.RequestPending {
				continue
			}
			res := mergeAnswer
			if actDecode[engine.FixPayload](h.t, r.Payload).DryRun {
				res = mergePlanResult(h.t)
			}
			if err := h.st.CompleteRequest(h.ctx, r.ID, store.RequestDone, res); err != nil {
				h.t.Fatal(err)
			}
		}
	}
}

// `magnum merge-parent` merges the PR's base into it as the fixer App's
// bot. On a terminal its y/N names what the daemon would do, the branch,
// the base's tip and the bot's login, from a dry run asked first: only y
// queues the merge, a request of kind fix in the merge mode, bound to what
// the plan asked about (the head, master at c0c0c0c, no conflict, when),
// which the daemon checks again before it merges.
func TestMergeParentAsksWithTheDaemonsPlanThenQueuesTheMerge(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	h.mergeDaemon()
	const question = "Merge the parent of talkable/talkable#5: magnum merges master at c0c0c0c into feature as fixer-app[bot], with no conflict? [y/N]"

	h.stdin("n\n")
	if code := h.cmd("merge-parent", "5"); code != 1 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	actContains(t, h.out.String(), question)
	actContains(t, h.errb.String(), "nothing queued")
	reqs := h.requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %+v, want the dry run alone", reqs)
	}
	if p := actDecode[engine.FixPayload](t, reqs[0].Payload); !p.DryRun || p.Mode != engine.FixModeMerge || p.Number != 5 {
		t.Fatalf("the plan's payload = %+v", p)
	}

	h.stdin("y\n")
	h.out.Reset()
	if code := h.cmd("merge-parent", "5"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	reqs = h.requests()
	if len(reqs) != 3 {
		t.Fatalf("requests = %d, want a dry run and the merge more", len(reqs))
	}
	if p := actDecode[engine.FixPayload](t, reqs[2].Payload); p.DryRun || p.Mode != engine.FixModeMerge || reqs[2].Kind != engine.ReqFix {
		t.Fatalf("the merge's payload = %+v (%s)", p, reqs[2].Kind)
	} else if p.Asked == nil || !sameAsked(*p.Asked, mergeAsked) {
		t.Errorf("the merge is bound to %+v, want the plan's %+v", p.Asked, mergeAsked)
	}
	actContains(t, h.out.String(), question, mergeAnswer)
}

// sameAsked reports whether two bindings name the same plan.
func sameAsked(a, b engine.MergeAsked) bool {
	return a.Head == b.Head && a.Base == b.Base && a.Tip == b.Tip && a.Conflicts == b.Conflicts && a.At.Equal(b.At)
}

const (
	// factoryMergePlan is the factory daemon's plan of a merge of the shop
	// PR's parent, and factoryMergeAnswer its answer to the merge.
	factoryMergePlan   = "would merge the parent of zhuravel/trial#5: fx-fixer merges master at c0c0c0c into feature as fixer-app[bot], with no conflict"
	factoryMergeAnswer = "queued a merge of the parent of zhuravel/trial#5: fx-fixer merges master at c0c0c0c into feature as fixer-app[bot]"
	factoryMergeAsk    = "Merge the parent of zhuravel/trial#5: fx-fixer merges master at c0c0c0c into feature as fixer-app[bot], with no conflict?"
)

// factoryMergeAsked is what the factory's plan (factoryMergePlan) asks
// about.
var factoryMergeAsked = factory.FixAsked{Head: mergeAsked.Head, Base: "master", Tip: mergeAsked.Tip, At: mergeAsked.At}

// mergeFactory answers each pending request of the factory's as its daemon
// does: a dry run with plan (the merge's plan, binding asked), the merge
// with factoryMergeAnswer.
func (fh *factoryHarness) mergeFactory(asked factory.FixAsked, plan string) {
	fh.answer = func(q registry.Request) (string, string) {
		if dryRun(fh.t, q) {
			return registry.RequestDone, planResult(fh.t, factory.ReqMergeParent, asked, plan)
		}
		return registry.RequestDone, factoryMergeAnswer
	}
}

// sameFactoryAsked reports whether binding a names the plan of a merge of
// the shop PR's parent that b asks about, with the plan's own Ref and Kind.
func sameFactoryAsked(a *factory.FixAsked, b factory.FixAsked) bool {
	return a != nil && a.Ref == shopRef && a.Kind == factory.ReqMergeParent && a.Head == b.Head && a.Base == b.Base && a.Tip == b.Tip &&
		a.Conflicts == b.Conflicts && a.Merge == b.Merge && a.At.Equal(b.At)
}

// On a PR the factory fixes `magnum merge-parent` asks y/N on the factory's
// plan, asked in a dry run first, and only y sends the factory's
// ReqMergeParent bound to it, the plan's own Ref and Kind with it (which
// the factory checks, askedFor); n sends the plan alone, and magnum's
// registry gets nothing.
func TestMergeParentOnAFactoryPRAsksWithTheFactorysPlanThenQueuesTheMerge(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true
	fh.mergeFactory(factoryMergeAsked, factoryMergePlan)
	fh.stdin("n\n")
	if code := fh.cmd("merge-parent", shopRef); code != 1 {
		t.Fatalf("exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	actContains(t, fh.out.String(), factoryMergeAsk+" [y/N]")
	actContains(t, fh.errb.String(), "nothing queued")
	if reqs := fh.freqs(); len(reqs) != 1 || reqs[0].Kind != factory.ReqMergeParent || !dryRun(t, reqs[0]) {
		t.Fatalf("the factory's requests %+v, want the dry run alone", reqs)
	}
	fh.stdin("y\n")
	fh.out.Reset()
	if code := fh.cmd("merge-parent", shopRef); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	reqs := fh.freqs()
	if len(reqs) != 3 || dryRun(t, reqs[2]) {
		t.Fatalf("the factory's requests %v, want a dry run and the merge more", freqKinds(reqs))
	}
	if p := actDecode[factory.MergeParentPayload](t, reqs[2].Payload); p.Drop || !sameFactoryAsked(p.Asked, factoryMergeAsked) {
		t.Errorf("the merge is bound to %+v, want the plan's %+v with its Ref and Kind", p.Asked, factoryMergeAsked)
	}
	actContains(t, fh.out.String(), factoryMergeAsk, factoryMergeAnswer)
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// --yes asks nothing and sends the merge alone, bound to nothing (the
// daemon merges the tip its fetch brings); --dry-run asks the daemon what
// would happen and asks nothing.
func TestMergeParentWithYesSendsTheMergeAloneAndADryRunAsksNothing(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	h.mergeDaemon()
	if code := h.cmd("merge-parent", "5", "--yes"); code != 0 || strings.Contains(h.out.String(), "[y/N]") {
		t.Fatalf("--yes: exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	if reqs := h.requests(); len(reqs) != 1 || actDecode[engine.FixPayload](t, reqs[0].Payload).DryRun {
		t.Fatalf("requests = %+v, want the merge alone", reqs)
	} else if p := actDecode[engine.FixPayload](t, reqs[0].Payload); p.Asked != nil {
		t.Errorf("--yes bound the merge to %+v, which nobody was asked", p.Asked)
	}
	h.out.Reset()
	if code := h.cmd("merge-parent", "5", "--dry-run"); code != 0 || strings.Contains(h.out.String(), "[y/N]") {
		t.Fatalf("--dry-run: exit %d: %s", code, h.out.String())
	}
	actContains(t, h.out.String(), mergePlan)
	if strings.Contains(h.out.String(), `{"ref"`) {
		t.Errorf("--dry-run printed the plan's JSON line:\n%s", h.out.String())
	}
	if code := h.cmd("merge-parent"); code != 2 {
		t.Errorf("no PR: exit %d", code)
	}
}

// On a PR the factory fixes --yes asks nothing and sends the factory's
// merge alone, bound to nothing (which never pushes a held merge); --dry-run
// asks the factory's plan and prints its words, asking nothing.
func TestMergeParentOnAFactoryPRWithYesSendsTheMergeAloneAndADryRunAsksNothing(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true
	fh.mergeFactory(factoryMergeAsked, factoryMergePlan)
	if code := fh.cmd("merge-parent", shopRef, "--yes"); code != 0 || strings.Contains(fh.out.String(), "[y/N]") {
		t.Fatalf("--yes: exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	if reqs := fh.freqs(); len(reqs) != 1 || dryRun(t, reqs[0]) || actDecode[factory.MergeParentPayload](t, reqs[0].Payload).Asked != nil {
		t.Fatalf("the factory's requests %+v, want the merge alone, bound to nothing", reqs)
	}
	fh.out.Reset()
	if code := fh.cmd("merge-parent", shopRef, "--dry-run"); code != 0 || strings.Contains(fh.out.String(), "[y/N]") {
		t.Fatalf("--dry-run: exit %d: %s", code, fh.out.String())
	}
	actContains(t, fh.out.String(), factoryMergePlan)
	if strings.Contains(fh.out.String(), `{"ref"`) {
		t.Errorf("--dry-run printed the plan's JSON line:\n%s", fh.out.String())
	}
}

// Without a terminal to ask on (an agent's shell, a pipe, a script) a
// merge needs --yes, as a staging deploy does: it never starts on nobody's
// word. --dry-run still asks the daemon's plan, and --yes sends the merge.
func TestMergeParentWithoutATerminalNeedsYes(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.mergeDaemon()
	for _, args := range [][]string{{"5"}, {"5", "--json"}} {
		h.errb.Reset()
		if code := h.cmd("merge-parent", args...); code != 2 {
			t.Errorf("%v: exit %d, want 2: %s%s", args, code, h.out.String(), h.errb.String())
		}
		actContains(t, h.errb.String(), "pass --yes to merge without asking, or --dry-run to see the plan; nothing queued")
	}
	if reqs := h.requests(); len(reqs) != 0 {
		t.Fatalf("requests = %+v, want none", reqs)
	}
	h.out.Reset()
	if code := h.cmd("merge-parent", "5", "--dry-run"); code != 0 {
		t.Fatalf("--dry-run: exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), mergePlan)
	if code := h.cmd("merge-parent", "5", "--yes"); code != 0 {
		t.Fatalf("--yes: exit %d: %s", code, h.errb.String())
	}
	if reqs := h.requests(); len(reqs) != 2 || actDecode[engine.FixPayload](t, reqs[1].Payload).DryRun {
		t.Errorf("requests = %+v, want the plan and the merge", reqs)
	}
}

// On a PR the factory fixes a merge without a terminal needs --yes too:
// nothing is sent to the factory without it; --dry-run asks its plan, and
// --yes sends the merge.
func TestMergeParentOnAFactoryPRWithoutATerminalNeedsYes(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.mergeFactory(factoryMergeAsked, factoryMergePlan)
	for _, args := range [][]string{{shopRef}, {shopRef, "--json"}} {
		fh.errb.Reset()
		if code := fh.cmd("merge-parent", args...); code != 2 {
			t.Errorf("%v: exit %d, want 2: %s%s", args, code, fh.out.String(), fh.errb.String())
		}
		actContains(t, fh.errb.String(), "pass --yes to merge without asking, or --dry-run to see the plan; nothing queued")
	}
	if reqs := fh.freqs(); len(reqs) != 0 {
		t.Fatalf("the factory's requests %v, want none", freqKinds(reqs))
	}
	fh.out.Reset()
	if code := fh.cmd("merge-parent", shopRef, "--dry-run"); code != 0 {
		t.Fatalf("--dry-run: exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), factoryMergePlan)
	if code := fh.cmd("merge-parent", shopRef, "--yes"); code != 0 {
		t.Fatalf("--yes: exit %d: %s", code, fh.errb.String())
	}
	if reqs := fh.freqs(); len(reqs) != 2 || !dryRun(t, reqs[0]) || dryRun(t, reqs[1]) {
		t.Errorf("the factory's requests %+v, want the plan and the merge", reqs)
	}
}

// --wait follows the merge to its end: a merge the daemon made, or the
// fixer pushed, ends the loop with fix.ended, which is a success (exit 0,
// "merged"), not a loop that ended otherwise.
func TestMergeParentWaitSaysTheParentWasMerged(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	step := 0
	h.onSleep = func(h *actHarness) {
		switch step++; step {
		case 1:
			h.completePending(store.RequestDone, mergeAnswer)
			h.setFixRow(pr, engine.FixPhaseFixing, 1)
		case 3:
			h.fixLoopGone(pr)
			h.fixEvent("fix.ended", "the merge of the parent ends: merged master at c0c0c0c with no conflict: the head is e7e7e7e",
				map[string]any{"merged_base": "master", "merged_sha": "c0c0c0c0", "head": "e7e7e7e7"})
		}
	}
	if code := h.cmd("merge-parent", "5", "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	actContains(t, h.out.String(), "talkable#5: merged master at c0c0c0c with no conflict: the head is e7e7e7e")
}

// The twin for a PR the factory fixes: `merge-parent --wait` sends the
// merge, prints the factory's answer and follows the factory's loop of the
// merge from its records, never magnum's loop row of the PR from before
// the flip: its merge, the factory's own or its fixer's push, ends the
// loop with fix.ended in magnum's words, a success (exit 0).
func TestMergeParentWaitOnAFactoryPRSaysTheParentWasMerged(t *testing.T) {
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRReviewed)
	fh.setFixRow(pr, engine.FixPhaseFixing, 1)
	fh.mergeFactory(factoryMergeAsked, factoryMergePlan)
	step := 0
	fh.magnum = func(*actHarness) {
		switch step++; step {
		case 1:
			fh.loopAt(registry.PRWorkFixing, 1)
		case 3:
			fh.loopAt(registry.PRWorkIdle, 1)
			fh.factoryEvent("fix.ended", "the merge of the parent ends: merged master at c0c0c0c with no conflict: the head is e7e7e7e")
		}
	}
	if code := fh.cmd("merge-parent", shopRef, "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	actContains(t, fh.out.String(), factoryMergeAnswer, "zhuravel/trial#5: merged master at c0c0c0c with no conflict: the head is e7e7e7e")
}

// The screens' P runs the command's own path: its plan hands back the
// daemon's plan as the result's question (Ask) and what it asks about
// (Parent), and the merge the screen then asked y/N for queues the merge
// alone, bound to that plan, never asking again; a plan the daemon refuses
// is the screen's error, with no question.
func TestScreenMergeParentPlansThenMerges(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.mergeDaemon()
	acts := newScreenActions(h.c)
	defer acts.Close()
	ctx := context.Background()

	res, err := acts.MergeParentPlan(ctx, "talkable#5")
	if want := "Merge the parent of talkable/talkable#5: magnum merges master at c0c0c0c into feature as fixer-app[bot], with no conflict?"; err != nil || res.Ask != want {
		t.Fatalf("the plan = %q, %v; want the question %q", res.Ask, err, want)
	}
	a := mergeAsked
	if p := res.Parent; p == nil || p.Head != a.Head || p.Base != a.Base || p.Tip != a.Tip || p.Conflicts != a.Conflicts || !p.At.Equal(a.At) {
		t.Fatalf("the plan binds %+v, want %+v", res.Parent, a)
	}
	if strings.Contains(res.Text, `{"ref"`) {
		t.Errorf("the plan's text shows its JSON line:\n%s", res.Text)
	}
	if res, err = acts.MergeParent(ctx, "talkable#5", *res.Parent); err != nil || res.Ask != "" || !strings.Contains(res.Text, mergeAnswer) {
		t.Fatalf("the merge = %+v, %v", res, err)
	}
	reqs := h.requests()
	if len(reqs) != 2 || !actDecode[engine.FixPayload](t, reqs[0].Payload).DryRun || actDecode[engine.FixPayload](t, reqs[1].Payload).DryRun {
		t.Fatalf("requests = %+v, want the plan and the merge", reqs)
	}
	if p := actDecode[engine.FixPayload](t, reqs[1].Payload); p.Asked == nil || !sameAsked(*p.Asked, mergeAsked) {
		t.Errorf("the merge is bound to %+v, want the plan's %+v", p.Asked, mergeAsked)
	}
	h.onSleep = func(h *actHarness) {
		h.completePending(store.RequestFailed, "PR #5 is alice's, not yours: magnum merges the parent of your own PRs alone")
	}
	if res, err := acts.MergeParentPlan(ctx, "talkable#5"); err == nil || res.Ask != "" || res.Parent != nil {
		t.Errorf("a refused plan = %+v, %v; want the error and no question", res, err)
	}
}

// On a PR the factory fixes the screens' P hands back the factory's plan as
// the question and its binding (Parent, with the plan's own Ref and Kind),
// and the merge the screen then asked y/N for sends the factory's merge
// bound to it, Ref and Kind included, so the factory's check of them
// (askedFor) sees what the plan named; a refused plan is the screen's
// error, with no question.
func TestScreenMergeParentOnAFactoryPRPlansThenMerges(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.mergeFactory(factoryMergeAsked, factoryMergePlan)
	acts := newScreenActions(fh.c)
	defer acts.Close()
	ctx := context.Background()
	res, err := acts.MergeParentPlan(ctx, shopRef)
	if err != nil || res.Ask != factoryMergeAsk {
		t.Fatalf("the plan = %q, %v; want the question %q", res.Ask, err, factoryMergeAsk)
	}
	a := factoryMergeAsked
	if p := res.Parent; p == nil || p.Ref != shopRef || p.Kind != factory.ReqMergeParent || p.Head != a.Head || p.Base != a.Base || p.Tip != a.Tip ||
		!p.At.Equal(a.At) {
		t.Fatalf("the plan binds %+v, want %+v named %s (%s)", res.Parent, a, shopRef, factory.ReqMergeParent)
	}
	if strings.Contains(res.Text, `{"ref"`) || len(res.Requests) != 0 {
		t.Errorf("the plan's text shows its JSON line, or requests to follow: %q %+v", res.Text, res.Requests)
	}
	if res, err = acts.MergeParent(ctx, shopRef, *res.Parent); err != nil || res.Ask != "" || !strings.Contains(res.Text, factoryMergeAnswer) {
		t.Fatalf("the merge = %+v, %v", res, err)
	}
	reqs := fh.freqs()
	if len(reqs) != 2 || !dryRun(t, reqs[0]) || dryRun(t, reqs[1]) {
		t.Fatalf("the factory's requests %+v, want the plan and the merge", reqs)
	}
	if p := actDecode[factory.MergeParentPayload](t, reqs[1].Payload); !sameFactoryAsked(p.Asked, a) || p.Surface != screenSurface {
		t.Errorf("the merge is bound to %+v (surface %q), want the plan's %+v with its Ref and Kind", p.Asked, p.Surface, a)
	}
	fh.answerAll(registry.RequestFailed, factoryNotOpen)
	if res, err := acts.MergeParentPlan(ctx, shopRef); err == nil || res.Ask != "" || res.Parent != nil {
		t.Errorf("a refused plan = %+v, %v; want the error and no question", res, err)
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// The factory's refusals of a merge of a PR's parent that say the head has
// what the merge would bring, and the one of a PR that is not open.
const (
	factoryHasTheTip = "nothing to merge: zhuravel/trial#5 has the tip of master already"
	factoryOnGitHub  = "nothing to merge: the merge of master at c0c0c0c is on GitHub already (the head of zhuravel/trial#5 is d1d1d1d): " +
		"the factory settled it as pushed"
	factoryNotOpen = "zhuravel/trial#5 is not open (GitHub CLOSED): nothing to merge"
)

// The factory refuses a merge of the parent of a PR whose head has the tip
// of its base already ("nothing to merge: …", and so for a merge it held
// that GitHub has as the head already), where magnum's daemon answers it:
// `magnum merge-parent` on a PR the factory fixes takes those words as the
// answer magnum gives, on stdout with exit 0, on a terminal (no y/N then),
// with --yes, a dry run and --json alike, and the screens' P shows them as
// the plan's text, no question and no error. A PR that is not open stays a
// refusal ("… is not open (GitHub CLOSED): nothing to merge", which only
// ends in the words), on stderr with exit 1, as magnum refuses it.
func TestMergeParentOnAFactoryPRWithNothingToMergeAnswersAsMagnumDoes(t *testing.T) {
	for _, tc := range []struct {
		name, words string
		args        []string
		tty         bool
	}{
		{"the tip on a terminal", factoryHasTheTip, nil, true},
		{"the tip with --yes", factoryHasTheTip, []string{"--yes"}, false},
		{"the tip on a dry run", factoryHasTheTip, []string{"--dry-run"}, false},
		{"the tip with --wait", factoryHasTheTip, []string{"--yes", "--wait"}, false},
		{"the held merge on GitHub", factoryOnGitHub, []string{"--yes"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t)
			fh.ownPR(store.PRReviewed)
			fh.answerAll(registry.RequestFailed, tc.words)
			fh.d.StdinTTY, fh.d.StdoutTTY = tc.tty, tc.tty
			fh.stdin("y\n")
			if code := fh.cmd("merge-parent", append([]string{shopRef}, tc.args...)...); code != 0 {
				t.Fatalf("exit %d, want 0: %s%s", code, fh.out.String(), fh.errb.String())
			}
			actContains(t, fh.out.String(), tc.words)
			if strings.Contains(fh.errb.String(), "nothing to merge") || strings.Contains(fh.out.String(), "[y/N]") ||
				strings.Contains(fh.out.String()+fh.errb.String(), "not followed yet") {
				t.Errorf("the answer went to stderr, a y/N was asked, or a loop was said to run:\n%s\n%s", fh.out.String(), fh.errb.String())
			}
			if reqs := fh.freqs(); len(reqs) != 1 || reqs[0].Kind != factory.ReqMergeParent {
				t.Errorf("the factory's requests %v, want the one merge_parent", freqKinds(reqs))
			}
		})
	}
	t.Run("as JSON", func(t *testing.T) {
		fh := newFactoryHarness(t)
		fh.ownPR(store.PRReviewed)
		fh.answerAll(registry.RequestFailed, factoryHasTheTip)
		if code := fh.cmd("merge-parent", shopRef, "--yes", "--json"); code != 0 {
			t.Fatalf("exit %d, want 0: %s%s", code, fh.out.String(), fh.errb.String())
		}
		var doc fixJSON
		if err := json.Unmarshal(fh.out.Bytes(), &doc); err != nil || doc.Error != "" || doc.Request == nil || doc.Request.Result != factoryHasTheTip {
			t.Errorf("the JSON %+v (%v), want the answer and no error:\n%s", doc, err, fh.out.String())
		}
	})
	t.Run("a PR that is not open", func(t *testing.T) {
		fh := newFactoryHarness(t)
		fh.ownPR(store.PRReviewed)
		fh.answerAll(registry.RequestFailed, factoryNotOpen)
		for _, args := range [][]string{{"--yes"}, {"--dry-run"}} {
			fh.out.Reset()
			fh.errb.Reset()
			if code := fh.cmd("merge-parent", append([]string{shopRef}, args...)...); code != 1 {
				t.Errorf("%v: exit %d, want 1: %s%s", args, code, fh.out.String(), fh.errb.String())
			}
			actContains(t, fh.errb.String(), factoryNotOpen)
			if strings.Contains(fh.out.String(), "nothing to merge") {
				t.Errorf("%v: the refusal went to stdout:\n%s", args, fh.out.String())
			}
		}
	})
	t.Run("the screens' P", func(t *testing.T) {
		fh := newFactoryHarness(t)
		fh.ownPR(store.PRReviewed)
		fh.answerAll(registry.RequestFailed, factoryHasTheTip)
		acts := newScreenActions(fh.c)
		defer acts.Close()
		res, err := acts.MergeParentPlan(context.Background(), shopRef)
		if err != nil || res.Ask != "" || res.Parent != nil || !strings.Contains(res.Text, factoryHasTheTip) {
			t.Errorf("the plan = %+v, %v; want its words as the text, no question and no error", res, err)
		}
		fh.answerAll(registry.RequestFailed, factoryNotOpen)
		if res, err := acts.MergeParentPlan(context.Background(), shopRef); err == nil || err.Error() != factoryNotOpen || res.Ask != "" {
			t.Errorf("a PR that is not open = %+v, %v; want its refusal as the error", res, err)
		}
	})
}

// mergePredates is the refusal of a plan from a daemon whose build
// predates the merge's plan.
const mergePredates = "this daemon predates the merge's plan: restart it (`magnum daemon-restart`), then ask again; nothing queued"

// A daemon from before the merge's plan answers the dry run with its words
// alone, which name no plan the y could be bound to: `magnum merge-parent`
// asks no y/N then and queues nothing, says to restart the daemon and
// warns of its older build; the screens' P makes it the action's error,
// with no question.
func TestMergeParentRefusesThePlanOfADaemonThatPredatesIt(t *testing.T) {
	h := newActHarness(t)
	h.c.Version, h.d.Version = "v0.9.0", "v0.9.0"
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	recordBuild(t, h.st, engine.Build{Version: "v0.8.0", StartedAt: h.now.Add(-time.Hour)})
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, mergePlan) }
	h.stdin("y\n")
	if code := h.cmd("merge-parent", "5"); code != 1 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	actContains(t, h.errb.String(), mergePredates, "warning: daemon runs v0.8.0 since ")
	if strings.Contains(h.out.String(), "[y/N]") {
		t.Errorf("asked y/N on an old daemon's plan:\n%s", h.out.String())
	}
	if reqs := h.requests(); len(reqs) != 1 {
		t.Fatalf("requests = %+v, want the plan alone", reqs)
	}

	acts := newScreenActions(h.c)
	defer acts.Close()
	res, err := acts.MergeParentPlan(context.Background(), "talkable#5")
	if err == nil || !strings.Contains(err.Error(), mergePredates) || res.Ask != "" || res.Parent != nil {
		t.Errorf("the screens' plan = %+v, %v; want the error %q and no question", res, err, mergePredates)
	}
}

// A daemon run with --dry-run answers the merge the y sends with its plan
// too: `magnum merge-parent` and the screens' P print the plan's words,
// never its JSON line.
func TestMergeParentAnsweredWithAPlanPrintsItsWords(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, mergePlanResult(h.t)) }
	h.stdin("y\n")
	if code := h.cmd("merge-parent", "5"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	if _, after, _ := strings.Cut(h.out.String(), "[y/N]"); strings.Contains(h.out.String(), `{"ref"`) || !strings.Contains(after, mergePlan) {
		t.Errorf("the merge's answer, want the plan's words after the y/N and no JSON line:\n%s", h.out.String())
	}

	acts := newScreenActions(h.c)
	defer acts.Close()
	a := mergeAsked
	res, err := acts.MergeParent(context.Background(), "talkable#5", tui.MergeAsked{Head: a.Head, Base: a.Base, Tip: a.Tip, At: a.At})
	if err != nil || strings.Contains(res.Text, `{"ref"`) || !strings.Contains(res.Text, mergePlan) {
		t.Errorf("the screens' merge = %q, %v; want the plan's words and no JSON line", res.Text, err)
	}
}

// On a PR the factory fixes, a factory run with --dry-run answers the
// merge the y sends with its plan too: `magnum merge-parent` and the
// screens' P print the plan's words, never its JSON line.
func TestMergeParentOnAFactoryPRAnsweredWithAPlanPrintsItsWords(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true
	fh.answerAll(registry.RequestDone, planResult(t, factory.ReqMergeParent, factoryMergeAsked, factoryMergePlan))
	fh.stdin("y\n")
	if code := fh.cmd("merge-parent", shopRef); code != 0 {
		t.Fatalf("exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	if _, after, _ := strings.Cut(fh.out.String(), "[y/N]"); strings.Contains(fh.out.String(), `{"ref"`) || !strings.Contains(after, factoryMergePlan) {
		t.Errorf("the merge's answer, want the plan's words after the y/N and no JSON line:\n%s", fh.out.String())
	}
	acts := newScreenActions(fh.c)
	defer acts.Close()
	a := factoryMergeAsked
	res, err := acts.MergeParent(context.Background(), shopRef, tui.MergeAsked{Ref: shopRef, Kind: factory.ReqMergeParent, Head: a.Head,
		Base: a.Base, Tip: a.Tip, At: a.At})
	if err != nil || strings.Contains(res.Text, `{"ref"`) || !strings.Contains(res.Text, factoryMergePlan) {
		t.Errorf("the screens' merge = %q, %v; want the plan's words and no JSON line", res.Text, err)
	}
}

// `magnum merge-parent --dry-run --json` gives the plan as JSON (plan: the
// PR, what its y/N asks about and its words), and its request's result is
// the plan's words, never JSON inside a string.
func TestMergeParentDryRunJSONGivesThePlan(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.mergeDaemon()
	if code := h.cmd("merge-parent", "5", "--dry-run", "--json"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	var out struct {
		Request struct {
			Result string `json:"result"`
		} `json:"request"`
		Plan *engine.MergePlan `json:"plan"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &out); err != nil {
		t.Fatalf("%v: %s", err, h.out.String())
	}
	if out.Request.Result != mergePlan {
		t.Errorf("request.result = %q, want the plan's words %q", out.Request.Result, mergePlan)
	}
	if p := out.Plan; p == nil || p.Ref != "talkable/talkable#5" || !sameAsked(p.Asked, mergeAsked) || p.Text != mergePlan {
		t.Errorf("plan = %+v, want talkable/talkable#5 asking about %+v", p, mergeAsked)
	}
}

// On a PR the factory fixes `magnum merge-parent --dry-run --json` gives the
// factory's plan as JSON (factory_plan: the PR, the kind, what its y/N asks
// about and its words) with the factory's dry run as factory_payload, and
// its request (daemon "factory") has the plan's words as its result.
func TestMergeParentDryRunJSONOnAFactoryPRGivesTheFactorysPlan(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.mergeFactory(factoryMergeAsked, factoryMergePlan)
	if code := fh.cmd("merge-parent", shopRef, "--dry-run", "--json"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	var out struct {
		Request struct {
			Result string `json:"result"`
			Daemon string `json:"daemon"`
		} `json:"request"`
		Payload *factory.MergeParentPayload `json:"factory_payload"`
		Plan    *factory.FixPlan            `json:"factory_plan"`
	}
	if err := json.Unmarshal(fh.out.Bytes(), &out); err != nil {
		t.Fatalf("%v: %s", err, fh.out.String())
	}
	if out.Request.Result != factoryMergePlan || out.Request.Daemon != "factory" {
		t.Errorf("request = %+v, want the plan's words %q from the factory", out.Request, factoryMergePlan)
	}
	if p := out.Payload; p == nil || !p.DryRun || p.Repo != trialRepo || p.Number != 5 {
		t.Errorf("factory_payload = %+v, want the dry run of #5", p)
	}
	if p := out.Plan; p == nil || p.Ref != shopRef || p.Kind != factory.ReqMergeParent || !sameFactoryAsked(&p.Asked, factoryMergeAsked) ||
		p.Text != factoryMergePlan {
		t.Errorf("factory_plan = %+v", p)
	}
}

// P on the merge the factory holds for your y pushes it after the y
// (carry-over 8, its P half): the factory's plan names the held merge
// (Merge), its question says the push, and the y sends the merge bound to
// that merge (Asked.Merge, with the plan's Ref and Kind), from the command
// and from the screens; --drop drops it instead (MergeParentPayload.Drop,
// alone, bound to nothing), after its own y/N, and its dry run asks the
// factory what it would drop.
func TestPOnTheFactorysHeldMergePushesItAfterTheYAndDropDropsIt(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRNeedsAttention)
	fh.f.held(trialRepo, 5)
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true
	held := factoryMergeAsked
	held.Conflicts, held.Merge = 5, heldMergeSHA
	const heldPlan = "would merge the parent of zhuravel/trial#5: fixer-app[bot] pushes fx-fixer's merge d3d3d3d of master at c0c0c0c into " +
		"feature with the Workflows token; it changes .github/workflows/ci.yml (held-merge.diff)"
	const heldAsk = "Merge the parent of zhuravel/trial#5: fixer-app[bot] pushes fx-fixer's merge d3d3d3d of master at c0c0c0c into " +
		"feature with the Workflows token; it changes .github/workflows/ci.yml (held-merge.diff)?"
	const dropped = "dropped the held merge d3d3d3d of master at c0c0c0c on zhuravel/trial#5: nothing was pushed"
	fh.answer = func(q registry.Request) (string, string) {
		p := actDecode[factory.MergeParentPayload](t, q.Payload)
		switch {
		case p.Drop && p.DryRun:
			return registry.RequestDone, "dry run: would drop the held merge d3d3d3d of master at c0c0c0c on " + shopRef
		case p.Drop:
			return registry.RequestDone, dropped
		case p.DryRun:
			return registry.RequestDone, planResult(t, factory.ReqMergeParent, held, heldPlan)
		}
		return registry.RequestDone, "pushing fx-fixer's merge d3d3d3d of master at c0c0c0c into feature"
	}
	fh.stdin("y\n")
	if code := fh.cmd("merge-parent", shopRef); code != 0 {
		t.Fatalf("exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	actContains(t, fh.out.String(), heldAsk+" [y/N]", "pushing fx-fixer's merge d3d3d3d")
	reqs := fh.freqs()
	if p := actDecode[factory.MergeParentPayload](t, reqs[len(reqs)-1].Payload); len(reqs) != 2 || p.DryRun || !sameFactoryAsked(p.Asked, held) {
		t.Fatalf("the push is bound to %+v, want the held merge %s", p.Asked, heldMergeSHA)
	}
	acts := newScreenActions(fh.c)
	defer acts.Close()
	res, err := acts.MergeParentPlan(fh.ctx, shopRef)
	if err != nil || res.Ask != heldAsk || res.Parent == nil || res.Parent.Merge != heldMergeSHA {
		t.Fatalf("the screens' plan = %q %+v, %v; want %q bound to %s", res.Ask, res.Parent, err, heldAsk, heldMergeSHA)
	}
	if _, err := acts.MergeParent(fh.ctx, shopRef, *res.Parent); err != nil {
		t.Fatal(err)
	}
	reqs = fh.freqs()
	if p := actDecode[factory.MergeParentPayload](t, reqs[len(reqs)-1].Payload); !sameFactoryAsked(p.Asked, held) {
		t.Errorf("the screens' push is bound to %+v, want the held merge %s", p.Asked, heldMergeSHA)
	}

	n := len(reqs)
	fh.out.Reset()
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true // the screens' actions took the terminal off the shared deps
	fh.stdin("n\n")
	if code := fh.cmd("merge-parent", shopRef, "--drop"); code != 1 {
		t.Fatalf("--drop, n: exit %d", code)
	}
	actContains(t, fh.out.String(), "Drop the merge of the parent the factory holds for your y on zhuravel/trial#5 (nothing is pushed)? [y/N]")
	if len(fh.freqs()) != n {
		t.Fatal("a drop declined was sent")
	}
	fh.stdin("y\n")
	fh.out.Reset()
	if code := fh.cmd("merge-parent", shopRef, "--drop"); code != 0 {
		t.Fatalf("--drop: exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), dropped)
	if code := fh.cmd("merge-parent", shopRef, "--drop", "--dry-run"); code != 0 {
		t.Fatalf("--drop --dry-run: exit %d: %s", code, fh.errb.String())
	}
	reqs = fh.freqs()
	if len(reqs) != n+2 {
		t.Fatalf("the factory's requests %v, want the drop and its dry run more", freqKinds(reqs))
	}
	for i, dry := range []bool{false, true} {
		if p := actDecode[factory.MergeParentPayload](t, reqs[n+i].Payload); !p.Drop || p.DryRun != dry || p.Asked != nil {
			t.Errorf("drop request %d: %+v, want the drop alone, bound to nothing", i, p)
		}
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}
