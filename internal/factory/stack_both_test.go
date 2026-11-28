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

// harnessPair is the harness's task A (key ka, at its ready card) and task
// B (key kb, at its investigation), with B's mark first when marked, before
// any stack.
func harnessPair(h *harness, ka, kb string, marked bool) (a, b registry.Task) {
	h.t.Helper()
	a = h.kindTask(ka, "bug", "ready")
	h.taskFile(a.ID, readyCardFile, `{"revision": 1, "head": "`+headA+`"}`)
	b = h.kindTask(kb, "bug", "investigate")
	if marked {
		if err := h.reg.TransitionTask(h.ctx, b.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
			h.t.Fatal(err)
		}
	}
	return h.reload(a.ID), h.reload(b.ID)
}

// stackIn stacks task b on task a in harness h, as the screen's s sends it,
// and fails unless it is taken.
func (h *harness) stackIn(b, a registry.Task) {
	h.t.Helper()
	if q := h.ask(ReqStack, StackPayload{TaskID: b.ID, On: a.ID, Surface: "screen"}); q.State != registry.RequestDone {
		h.t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
}

// A's pass reads the stack requests' reverse direction for its links when
// its held.json cannot be read (the review of 956779fc's surviving mutant
// M7b): B is marked after the tick's codexPass, in the registry alone (no
// call marks its holders), and A's pass in that tick marks A.
func TestATaskBelowsPassReadsTheStackRequestsReverseDirection(t *testing.T) {
	h := newHarness(t)
	a, b := harnessPair(h, "PR-12730", "PR-12731", false)
	h.stackIn(b, a)
	if err := os.WriteFile(filepath.Join(h.layout.FactoryTaskDir(a.ID), heldFile), []byte("[{\"on\": "), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.TransitionTask(h.ctx, a.ID, nil, registry.TaskActive, func(u *registry.TaskUpdate) { u.Set("stage", "investigate") }); err != nil {
		t.Fatal(err)
	}
	markLater(&h.e.d, h.reg, b)
	h.tick()
	if !h.reload(a.ID).CodexNever {
		t.Fatal("A is not marked by its pass in the tick of B's mark, its held.json unreadable")
	}
	if evs := h.events(a.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12731 was stacked on PR-12730 (its stack requests say so") {
		t.Fatalf("A's codex_never events %+v, want one saying the stack requests link it to B", evs)
	}
}

// A stack is refused when A's held.json does not parse, with words naming
// A's file (the review of 956779fc's surviving mutant M10): neither link is
// written, and A's file is left as it was.
func TestAStackIsRefusedWhenTheTaskBelowsHeldJSONDoesNotParse(t *testing.T) {
	h := newHarness(t)
	a, b := harnessPair(h, "PR-12732", "PR-12733", false)
	path := filepath.Join(h.layout.FactoryTaskDir(a.ID), heldFile)
	if err := os.WriteFile(path, []byte("[{\"on\": "), 0o600); err != nil {
		t.Fatal(err)
	}
	q := h.ask(ReqStack, StackPayload{TaskID: b.ID, On: a.ID, Surface: "screen"})
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "PR-12733 cannot be stacked on PR-12732: PR-12732's held.json") ||
		!strings.Contains(q.Result, "(move it aside to stack it") {
		t.Fatalf("the stack request: %s %q, want it refused naming A's held.json, and to move it aside", q.State, q.Result)
	}
	if got, _ := os.ReadFile(path); string(got) != "[{\"on\": " {
		t.Fatalf("A's held.json is %q after the refusal, want it left as it was", got)
	}
	if _, err := os.Stat(filepath.Join(h.layout.FactoryTaskDir(b.ID), heldFile)); err == nil {
		t.Fatal("B's held.json was written by a refused stack")
	}
	if _, ok := readStack(h.layout.FactoryTaskDir(b.ID)); ok {
		t.Fatal("stack.json was written by a refused stack")
	}
}

// A B marked never for Codex stacked on an unmarked A marks A in the
// request itself, with one event (the review of 956779fc's surviving mutant
// M11): no tick between.
func TestAMarkedTaskStackedOnAnUnmarkedOneMarksItInTheRequest(t *testing.T) {
	h := newHarness(t)
	a, b := harnessPair(h, "PR-12734", "PR-12735", true)
	h.stackIn(b, a)
	if !h.reload(a.ID).CodexNever {
		t.Fatal("A is not marked by the request that stacked the marked B on it")
	}
	if evs := h.events(a.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12735 is stacked on PR-12734 and is marked never for Codex") {
		t.Fatalf("A's codex_never events %+v, want one naming B", evs)
	}
}

// The tick marks a published A through its link to B, stacked on it, when
// B is marked in the registry alone (the review of 956779fc's surviving
// mutant M13): no pass of a published task runs, so the tick is its reach.
func TestTheTickMarksAPublishedTaskBelowThroughItsLink(t *testing.T) {
	h := newHarness(t)
	a, b := harnessPair(h, "PR-12736", "PR-12737", false)
	h.stackIn(b, a)
	if err := h.reg.TransitionTask(h.ctx, a.ID, nil, registry.TaskPublished, func(u *registry.TaskUpdate) { u.Set("pr_number", 7) }); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.TransitionTask(h.ctx, b.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if !h.reload(a.ID).CodexNever {
		t.Fatal("the published A is not marked at the tick after B's mark")
	}
	if evs := h.events(a.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12737 was stacked on PR-12736") {
		t.Fatalf("A's codex_never events %+v, want one saying B was stacked on it", evs)
	}
}
