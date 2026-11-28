package factory

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// The rows of a stopped task's flagged PR (the review of 956779fc, P1): the
// tick reads magnum's flags for the PR of every unmarked task, whatever its
// state, so a stopped or done task's flagged PR marks it, and its mark
// reaches the task a stack links it to in the same call.

// publishedTask is a task of the rig in state, tied to PR ref at head as a
// published task is (its pr_links row, its number, its head), with magnum's
// row of the PR open.
func (r *localFixRig) publishedTask(key, state string, ref PRRef, head string) registry.Task {
	r.t.Helper()
	t := r.task(key, registry.TaskPublished, "publish")
	if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: t.ID, Repo: ref.Repo, Number: ref.Number, Branch: "zhuravel-" + key}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.reg.TransitionTask(r.ctx, t.ID, nil, state, func(u *registry.TaskUpdate) {
		u.Set("pr_number", ref.Number)
		u.Set("head_sha", head)
	}); err != nil {
		r.t.Fatal(err)
	}
	r.magnum.setPR(ref, &PRState{Found: true, DaemonUp: true, Watched: true, OpenWatch: true, GHState: store.GHOpen, Head: head})
	return r.reload(t.ID)
}

// stackedPair is task B (key kb, PR #8) stacked on task A (key ka, PR #7),
// both published, as the stack request leaves them: B's stack.json and both
// held.json links. stateA and stateB are each task's state.
func (r *localFixRig) stackedPair(ka, kb, stateA, stateB string) (a, b registry.Task) {
	r.t.Helper()
	a = r.publishedTask(ka, stateA, PRRef{Repo: "example/shop", Number: 7}, headA)
	b = r.publishedTask(kb, stateB, PRRef{Repo: "example/shop", Number: 8}, headC)
	r.taskFile(b.ID, stackFile, fmt.Sprintf(`{"on": %d, "key": %q, "base": "%s", "merged": "%s", "stacked": "2026-11-26T09:00:00Z"}`,
		a.ID, ka, headA, headA))
	r.taskFile(b.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": %q, "head": "%s", "sure": true, "at": "2026-11-26T09:00:00Z"}]`, a.ID, ka, headA))
	r.taskFile(a.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": %q, "head": "%s", "above": true, "at": "2026-11-26T09:00:00Z"}]`, b.ID, kb, headC))
	return a, b
}

// flagged makes magnum flag PR ref for Codex.
func (r *localFixRig) flagged(ref PRRef) {
	r.t.Helper()
	r.magnum.flag(ref, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"})
}

// askedFor reports whether the factory asked magnum to flag PR number.
func (r *localFixRig) askedFor(number int) bool {
	r.t.Helper()
	return slices.ContainsFunc(r.codexRequests(), func(q engine.CodexFlagPayload) bool { return q.Number == number })
}

// A stopped A's flagged PR marks A, and B, stacked on it, in that tick, and
// magnum is asked to flag B's PR (the review of 956779fc's first probe).
func TestAStoppedTaskBelowsFlaggedPRMarksTheStackedTaskInThatTick(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	a, b := r.stackedPair("PR-12710", "PR-12711", registry.TaskStopped, registry.TaskPublished)
	r.flagged(PRRef{Repo: "example/shop", Number: 7})
	r.tick()
	if !r.reload(a.ID).CodexNever {
		t.Fatal("the stopped A is not marked after magnum flagged its PR")
	}
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B, stacked on the stopped A, is not marked in the tick A's PR was flagged")
	}
	if !r.askedFor(8) {
		t.Fatalf("codex-flag requests %+v, want one for B's PR #8", r.codexRequests())
	}
}

// A stopped B's flagged PR marks B, and A, which B is stacked on, in that
// tick, and magnum is asked to flag A's PR (the review of 956779fc's second
// probe: B's PR targets A's branch).
func TestAStoppedStackedTasksFlaggedPRMarksTheTaskBelowInThatTick(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	a, b := r.stackedPair("PR-12712", "PR-12713", registry.TaskPublished, registry.TaskStopped)
	r.flagged(PRRef{Repo: "example/shop", Number: 8})
	r.tick()
	if !r.reload(b.ID).CodexNever {
		t.Fatal("the stopped B is not marked after magnum flagged its PR")
	}
	if !r.reload(a.ID).CodexNever {
		t.Fatal("A, which the stopped B is stacked on, is not marked in the tick B's PR was flagged")
	}
	if evs := r.events(a.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12713 was stacked on PR-12712") {
		t.Fatalf("A's codex_never events %+v, want one saying B was stacked on it", evs)
	}
	if !r.askedFor(7) {
		t.Fatalf("codex-flag requests %+v, want one for A's PR #7", r.codexRequests())
	}
}

// A stopped task with no stack whose PR magnum flagged is marked at the
// next tick, as a published one is.
func TestAStoppedTasksFlaggedPRMarksIt(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	task := r.publishedTask("PR-12714", registry.TaskStopped, PRRef{Repo: "example/shop", Number: 9}, headA)
	r.flagged(PRRef{Repo: "example/shop", Number: 9})
	r.tick()
	if !r.reload(task.ID).CodexNever {
		t.Fatal("the stopped task is not marked after magnum flagged its PR")
	}
	if evs := r.events(task.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "magnum flagged its PR") {
		t.Fatalf("codex_never events %+v, want one naming magnum's flag", evs)
	}
}

// A refused, B, stacked on it and stopped with its PR open, is marked in
// the call that marked A, and magnum is asked to flag B's PR: magnum's own
// reviews of it would run Codex on A's code (the review of e12e4c74, P3-1).
func TestAStoppedTaskMarkedWithTheTaskItIsStackedOnHasItsPRFlagged(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	a, b := r.stackedPair("PR-12750", "PR-12751", registry.TaskPublished, registry.TaskStopped)
	if err := r.e.markCodexNever(r.ctx, a, "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	if !r.reload(b.ID).CodexNever {
		t.Fatal("the stopped B is not marked in the call that marked A")
	}
	if !r.askedFor(8) {
		t.Fatalf("codex-flag requests %+v, want one for the stopped B's PR #8", r.codexRequests())
	}
}

// A marked in the registry alone (its mark's call did not reach B), the
// tick's markStacked marks B, stopped, and magnum is asked to flag B's PR:
// for a stopped or done task, that tick is the only retry (the review of
// e12e4c74, P3-2).
func TestTheTickMarksAStoppedTaskStackedOnAMarkedOne(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	a, b := r.stackedPair("PR-12752", "PR-12753", registry.TaskPublished, registry.TaskStopped)
	if err := r.reg.TransitionTask(r.ctx, a.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		t.Fatal(err)
	}
	if r.reload(b.ID).CodexNever {
		t.Fatal("B is marked before the tick")
	}
	r.tick()
	if !r.reload(b.ID).CodexNever {
		t.Fatal("the stopped B is not marked at the tick after A's mark")
	}
	if evs := r.events(b.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12753 is stacked on PR-12752") {
		t.Fatalf("B's codex_never events %+v, want one saying it is stacked on A", evs)
	}
	if !r.askedFor(8) {
		t.Fatalf("codex-flag requests %+v, want one for the stopped B's PR #8", r.codexRequests())
	}
}
