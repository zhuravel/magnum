package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/factory/stacklink"
	"github.com/zhuravel/magnum/internal/factoryread"
)

// One walk (DECISIONS "magnum's rounds go by the factory's stack links at
// once"): the factory's walk of its registry and folders (linkedTasks,
// linkedRefs) and magnum's review side's read of the same registry opened
// read only (factoryread.ReadLinks) are stacklink's one walk over two
// sources, and give the same set over one seeded factory: a stack (B on a
// published A, stack.json and both held.json), a cycle and a link both ways
// (C and B each link the other in held.json), a link the history alone
// holds (D stacked on C by a done request, its files removed), and a link
// the stack's record alone holds (E on D, an effect), E marked never for
// Codex, and a task tied to its PR by its PR work alone (F, example/shop#9:
// pr_work.task_id, no pr_links row; the GO review of 6085fd98, P3-6),
// linked to E. A held.json that does not parse on the way fails both.
func TestTheFactoryAndMagnumWalkTheSameLinks(t *testing.T) {
	h := newHarness(t, func(d *Deps) { d.Registry = registrytest.OpenFile(t, d.Layout.FactoryDB(), registry.Options{}) })
	a := h.published(h.kindTask("PR-12900", "bug", "ready").ID, refA)
	b := h.published(h.kindTask("PR-12901", "bug", "ready").ID, refB)
	c := h.kindTask("PR-12902", "bug", "investigate")
	d := h.kindTask("PR-12903", "bug", "investigate")
	e := h.kindTask("PR-12904", "bug", "investigate")
	f := h.kindTask("PR-12905", "bug", "investigate")
	w, err := h.reg.EnsurePRWork(h.ctx, refA9.Repo, refA9.Number)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.reg.UpdatePRWork(h.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Task(f.ID) }); err != nil {
		t.Fatal(err)
	}
	h.taskFile(f.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12904", "head": ""}]`, e.ID))
	h.taskFile(e.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12905", "head": "", "above": true}]`, f.ID))
	h.stackedByHand(b, a)
	h.taskFile(b.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12900", "head": "%s"}, {"on": %d, "key": "PR-12902", "head": ""}]`,
		a.ID, headA, c.ID))
	h.taskFile(c.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12901", "head": "", "above": true}]`, b.ID))
	id, err := h.reg.EnqueueRequest(h.ctx, ReqStack, StackPayload{TaskID: d.ID, On: c.ID, Surface: "screen"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.reg.CompleteRequest(h.ctx, id, registry.RequestDone, "stacked"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.reg.BeginEffect(h.ctx, stackLinkKey(e.ID, d.ID), effectStackLink, e.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.TransitionTask(h.ctx, e.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.AppendEvent(h.ctx, e.ID, "codex_never", registry.PhaseInfo, "a Codex refusal; Codex never works on PR-12904 again"); err != nil {
		t.Fatal(err)
	}
	sorted := func(ids []int64) []int64 { return slices.Sorted(slices.Values(ids)) }
	read := func() *factoryread.Links {
		t.Helper()
		l, err := factoryread.ReadLinks(h.ctx, h.layout)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	snap := read()
	for _, task := range []registry.Task{a, b, c, d, e, f} {
		task = h.reload(task.ID)
		mine, err := h.e.linkedTasks(h.ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		lt, _, _ := snap.Task(h.ctx, task.ID)
		theirs, err := stacklink.Walk(h.ctx, snap, lt)
		if err != nil {
			t.Fatal(err)
		}
		if want := []int64{a.ID, b.ID, c.ID, d.ID, e.ID, f.ID}; !slices.Equal(sorted(append(mine, task.ID)), want) ||
			!slices.Equal(sorted(mine), sorted(theirs)) {
			t.Errorf("walks from %s: the factory's %v, magnum's %v, want every other task of %v", TaskKey(task), mine, theirs, want)
		}
	}
	for _, ref := range []PRRef{refA, refB} {
		prs, marked, err := h.e.linkedRefs(h.ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		l, err := snap.Of(h.ctx, strings.ToUpper(ref.Repo), ref.Number)
		if err != nil {
			t.Fatal(err)
		}
		if len(l.Tasks) != 1 || !slices.Equal(prs, prRefsOf(l.PRs)) || !slices.Equal(marked, taskKeys(l.Marked)) ||
			!slices.Equal(marked, []string{"PR-12904"}) || l.MarkedAt[e.ID].IsZero() || !slices.Contains(prs, refA9) {
			t.Errorf("%s: the factory's %v %v, magnum's %+v", prLabel(ref), prs, marked, l)
		}
	}

	h.taskFile(c.ID, heldFile, `[{"on": `)
	if _, err := h.e.linkedTasks(h.ctx, h.reload(a.ID)); err == nil {
		t.Error("the factory's walk took C's held.json that does not parse")
	}
	if _, err := read().Of(h.ctx, refA.Repo, refA.Number); err == nil || !strings.Contains(err.Error(), "PR-12902's held.json cannot be read") {
		t.Errorf("magnum's read = %v, want C's held.json named", err)
	}
	if err := os.Remove(filepath.Join(h.layout.FactoryTaskDir(c.ID), heldFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := read().Of(h.ctx, refA.Repo, refA.Number); err != nil {
		t.Errorf("magnum's read with C's held.json moved aside = %v", err)
	}
}
