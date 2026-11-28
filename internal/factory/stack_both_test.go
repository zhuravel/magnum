package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// The rows of the link both ways (stack_held.go; the review of a5942dcb):
// the moment B is stacked on A, A holds a link to B too, since B's PR opens
// on A's branch, and a mark of B reaches A.

// heldOf is task id's held.json in rig r, which must parse.
func (r *readyRig) heldOf(id int64) []heldCode {
	r.t.Helper()
	return mustHeld(r.t, r.layout.FactoryTaskDir(id))
}

// The stack request links A to B as it links B to A, before any merge: A's
// held.json names B's head at the request, not sure; each new head of B's
// its pass sees (the factory's merge of A's head here) is linked in A's
// file too; and B's mark marks A in the same call.
func TestAStackLinksTheTaskBelowToTheStackedTaskAndBsMarkMarksA(t *testing.T) {
	r := newStackRig(t)
	a, b, _, bHead := r.stackPair("PR-12680", "PR-12681", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	if q := r.stack(b, a); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	if !slices.ContainsFunc(r.heldOf(a.ID), func(h heldCode) bool { return h.On == b.ID && h.Above && h.Head == bHead && !h.Sure }) {
		t.Fatalf("A's held.json %+v right after the request, want its link to B's head %s, not sure", r.heldOf(a.ID), short(bHead))
	}
	r.toStackedCard(b)
	merge := r.reload(b.ID).HeadSHA
	if merge == bHead || !slices.ContainsFunc(r.heldOf(a.ID), func(h heldCode) bool { return h.On == b.ID && h.Above && h.Head == merge }) {
		t.Fatalf("A's held.json %+v after B's merge %s, want B's new head linked", r.heldOf(a.ID), short(merge))
	}
	if err := r.e.markCodexNever(r.ctx, r.reload(b.ID), "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	if !r.reload(a.ID).CodexNever {
		t.Fatal("A, which B is stacked on, is not marked in the call that marked B")
	}
	if evs := r.events(a.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12681 was stacked on PR-12680") {
		t.Fatalf("A's codex_never events %+v, want one saying B was stacked on it", evs)
	}
}

// A's held.json gone, the stack requests still link A to B (their reverse
// direction): B's mark marks A in the same call, with words that say the
// stack requests link them.
func TestATaskBelowWhoseHeldJSONIsGoneIsMarkedWithTheStackedTask(t *testing.T) {
	r := newStackRig(t)
	a, _ := r.toCard("PR-12682")
	b := r.kindTask("PR-12683", "bug", "investigate")
	if q := r.stack(b, r.reload(a.ID)); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	if err := os.Remove(filepath.Join(r.layout.FactoryTaskDir(a.ID), heldFile)); err != nil {
		t.Fatal(err)
	}
	if err := r.e.markCodexNever(r.ctx, r.reload(b.ID), "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	if !r.reload(a.ID).CodexNever {
		t.Fatal("A, whose held.json is gone, is not marked in the call that marked B")
	}
	if evs := r.events(a.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "its stack requests say so") {
		t.Fatalf("A's codex_never events %+v, want one saying the stack requests link it to B", evs)
	}
}

// A stacked PR merged on GitHub into the task below's branch (the review
// of a5942dcb's probe): B, published and stacked on A (a stack taken before
// the link both ways: A's held.json names nothing, and no stack request
// does), is marked; its PR merges; in that tick A's link to B's head is
// written sure, A is marked, and magnum is asked to flag A's PR.
func TestAStackedPRMergedIntoTheTaskBelowsBranchMarksItInThatTick(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	refA, refB := PRRef{Repo: "example/shop", Number: 7}, PRRef{Repo: "example/shop", Number: 8}
	a := r.task("PR-12684", registry.TaskPublished, "publish")
	b := r.task("PR-12685", registry.TaskPublished, "publish")
	for _, p := range []struct {
		t    registry.Task
		ref  PRRef
		head string
	}{{a, refA, headA}, {b, refB, headC}} {
		if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: p.t.ID, Repo: p.ref.Repo, Number: p.ref.Number, Branch: "zhuravel-" + p.t.JiraKey}); err != nil {
			t.Fatal(err)
		}
		if err := r.reg.TransitionTask(r.ctx, p.t.ID, nil, "", func(u *registry.TaskUpdate) {
			u.Set("pr_number", p.ref.Number)
			u.Set("head_sha", p.head)
		}); err != nil {
			t.Fatal(err)
		}
		r.magnum.setPR(p.ref, &PRState{Found: true, DaemonUp: true, Watched: true, OpenWatch: true, GHState: store.GHOpen, Head: p.head})
	}
	r.taskFile(b.ID, stackFile, fmt.Sprintf(`{"on": %d, "key": "PR-12684", "base": "%s", "merged": "%s", "stacked": "2026-11-26T09:00:00Z"}`,
		a.ID, headA, headA))
	if err := r.reg.TransitionTask(r.ctx, b.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if r.reload(a.ID).CodexNever {
		t.Fatal("A is marked before B's PR merged into its branch: nothing linked it to B yet")
	}

	at := r.clock.Now()
	r.magnum.setPR(refB, &PRState{Found: true, DaemonUp: true, Watched: true, OpenWatch: true, GHState: store.GHMerged, Head: headC,
		MergedAt: &at, ClosedAt: &at})
	r.tick()
	if got := r.reload(b.ID); got.State != registry.TaskDone {
		t.Fatalf("B %s after its PR merged, want done", got.State)
	}
	if !r.reload(a.ID).CodexNever {
		t.Fatal("A, whose branch holds B's code now, is not marked in the tick B's PR merged")
	}
	if !slices.ContainsFunc(r.heldOf(a.ID), func(h heldCode) bool { return h.On == b.ID && h.Above && h.Head == headC && h.Sure }) {
		t.Fatalf("A's held.json %+v, want its link to B's merged head, sure", r.heldOf(a.ID))
	}
	if evs := r.events(a.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "merged into PR-12684's branch") {
		t.Fatalf("A's codex_never events %+v, want one naming B's merge into its branch", evs)
	}
	if !slices.ContainsFunc(r.codexRequests(), func(q engine.CodexFlagPayload) bool { return q.Number == refA.Number }) {
		t.Fatalf("codex-flag requests %+v, want one for A's PR %s", r.codexRequests(), prLabel(refA))
	}
}

// heldOf is task id's held.json in rig r, which must parse.
func (r *localFixRig) heldOf(id int64) []heldCode {
	r.t.Helper()
	return mustHeld(r.t, r.layout.FactoryTaskDir(id))
}
