package factory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// markLater marks task a never for Codex in the next tick, after that
// tick's codexPass and before the tasks' passes, as a refusal in a's own
// pass of the tick marks it (the tick's MySQL check is the seam between
// the two), once.
func markLater(d *Deps, reg *registry.Registry, a registry.Task) {
	done := false
	d.MySQL = func(ctx context.Context) error {
		if done {
			return nil
		}
		done = true
		return reg.TransitionTask(ctx, a.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) })
	}
}

// A mark of the task below that lands after the tick's codexPass marks the
// stacked task at its pass, and that pass ends there: nothing of it runs on
// the copy of the task read before the mark. B merged an unmarked A, and
// its local round waits on magnum's busy wait; A is marked in the tick that
// lifts the hold: that tick marks B and starts no round of B's, and B's
// round at its next pass runs no Codex role.
func TestAStackedTaskMarkedAtItsPassRunsNoCodexRoleInThatPass(t *testing.T) {
	r := newStackRig(t)
	a, b, _, _ := r.stackPair("PR-12570", "PR-12571", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	r.stack(b, a)
	r.toStackedCard(b)

	writer := len(r.rt.promptsTo("fx-writer"))
	if q := r.decideOn(b.ID, r.card(b.ID), ChoiceSendBack, "scope", "keep the note's class short"); q.State != registry.RequestDone {
		t.Fatalf("B's send back: %s %q", q.State, q.Result)
	}
	r.run(3, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	r.magnum.set("magnum reviews example/shop#9")
	r.commit("PR-12571 a shorter note", map[string]string{"app/notes.rb": "class Note\n  # short\nend\n"})
	r.taskFile(b.ID, proofFile, `{"specs": ["spec/models/notes_spec.rb"]}`)
	r.ended(b, "fx-writer")
	held := func() bool { got := r.reload(b.ID); return got.Stage == "local_review" && got.WaitsWho == waitMagnum }
	r.run(10, held)
	if !held() {
		got := r.reload(b.ID)
		t.Fatalf("B %s at %s waits %q: %q, want its local round held by magnum's busy wait", got.State, got.Stage, got.WaitsWho, got.WaitsWhat)
	}
	rounds := len(r.rv.calls())

	markLater(&r.e.d, r.reg, a)
	r.magnum.set("")
	r.tick()
	r.e.waitBackground()
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B is not marked by its pass after A's mark")
	}
	if calls := r.rv.calls(); len(calls) != rounds {
		t.Fatalf("the pass that marked B started round %+v, on B as read before the mark", calls[len(calls)-1])
	}
	r.run(4, func() bool { return len(r.rv.calls()) > rounds })
	calls := r.rv.calls()
	if len(calls) == rounds {
		t.Fatal("no local round of B after its mark")
	}
	for _, c := range calls[rounds:] {
		for _, role := range c.Roles {
			if rl, ok := r.cfg.RoleByNameOrAlias(nil, role); ok && rl.AgentKind() == config.KindCodex {
				t.Errorf("round %d of B after A's mark runs the Codex role %s", c.Round, role)
			}
		}
	}
}

// stackedAtWork is the harness's task B at its investigation, its Codex
// role fx-cause at work, stacked on task A (A's card at abc1234abc12):
// both tasks.
func stackedAtWork(h *harness, keyA, keyB string) (a, b registry.Task) {
	h.t.Helper()
	a = h.kindTask(keyA, "bug", "ready")
	if err := h.reg.TransitionTask(h.ctx, a.ID, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("waits_who", waitsYou)
		u.Set("waits_what", readyWait+" (card 1): "+keyA+" title")
	}); err != nil {
		h.t.Fatal(err)
	}
	b = h.kindTask(keyB, "bug", "investigate")
	h.taskFile(b.ID, stackFile, fmt.Sprintf(`{"on": %d, "key": %q, "branch": %q, "base": "abc1234abc1234abc1234abc1234abc1234abc12", `+
		`"stacked": "2026-11-26T09:00:00Z"}`, a.ID, keyA, a.Branch))
	h.startStage(b)
	if got := h.rt.launchedRoles(); len(got) != 1 || !slices.Contains(got[0], "fx-cause") {
		h.t.Fatalf("launches %v, want B's investigation with its Codex role fx-cause", got)
	}
	return h.reload(a.ID), h.reload(b.ID)
}

// The stacked task's agents stage at work quits its Codex sessions at the
// mark its pass makes (the task below marked after the tick's codexPass):
// the pass ends with the mark, which dropped the stage's run, so the next
// pass rebuilds the run from B read again, quits B's Codex session and runs
// the role as its Claude fallback; never a run rebuilt from B as read
// before the mark, which would keep the Codex session.
func TestAStackedTasksPassMarkQuitsItsCodexSessions(t *testing.T) {
	h := newHarness(t)
	a, b := stackedAtWork(h, "PR-12572", "PR-12573")
	markLater(&h.e.d, h.reg, a)
	h.tick()
	if !h.reload(b.ID).CodexNever {
		t.Fatal("B is not marked by its pass after A's mark")
	}
	h.tick()
	if got := h.rt.codexQuits(); !slices.Equal(got, []int64{b.ID}) {
		t.Fatalf("QuitCodex calls %v, want B's after its mark", got)
	}
	if launches := h.rt.launchedRoles(); len(launches) != 2 || !slices.Equal(launches[1], []string{"fx-cause-claude"}) {
		t.Fatalf("launches %v, want the fallback fx-cause-claude after the first", launches)
	}
}

// A published task stacked on a task that gets marked never for Codex is
// marked at the next tick, with an event naming the task below, and magnum
// is asked to flag its PR, once, by the factory (askTaskFlags): no pass of
// a published task runs, so the tick's mark (markStacked) is the one that
// reaches it.
func TestAPublishedStackedTaskIsMarkedAndItsPRFlaggedOnceTheTaskBelowIs(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	a := r.task("PR-99082", registry.TaskNeedsYou, "ready")
	b := r.task("PR-99083", registry.TaskPublished, "publish")
	if err := r.reg.TransitionTask(r.ctx, b.ID, nil, "", func(u *registry.TaskUpdate) {
		u.Set("pr_number", 8)
		u.Set("head_sha", headC)
	}); err != nil {
		t.Fatal(err)
	}
	w, err := r.reg.EnsurePRWork(r.ctx, "example/shop", 8)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Task(b.ID) }); err != nil {
		t.Fatal(err)
	}
	r.taskFile(b.ID, stackFile, fmt.Sprintf(`{"on": %d, "key": "PR-99082", "base": "%s", "merged": "%s", "stacked": "2026-11-26T09:00:00Z"}`,
		a.ID, headA, headA))
	r.tick()
	if r.reload(b.ID).CodexNever || len(r.codexRequests()) != 0 {
		t.Fatal("B is marked, or its PR asked for, before A is marked")
	}

	if err := r.reg.TransitionTask(r.ctx, a.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if !r.reload(b.ID).CodexNever {
		t.Fatal("the published B is not marked after A's mark")
	}
	if evs := r.events(b.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-99083 is stacked on PR-99082, which is marked never for Codex") {
		t.Fatalf("codex_never events %+v, want one naming A", evs)
	}
	reqs := r.codexRequests()
	if len(reqs) != 1 || reqs[0].Repo != "example/shop" || reqs[0].Number != 8 || reqs[0].By != "the factory" || reqs[0].Head != headC {
		t.Fatalf("codex-flag requests %+v, want one for example/shop#8 by the factory at B's head", reqs)
	}
	r.tick()
	if reqs := r.codexRequests(); len(reqs) != 1 {
		t.Fatalf("codex-flag requests %+v after another tick, want the one", reqs)
	}
}

// Each tick marks every task that holds the code of a task marked never
// for Codex, before the tasks are read and any stage runs (codexPass:
// markStacked), in any state: one at work at an agents stage (its Codex
// session quits in that same tick), one that waits on you at its card (no
// pass of it runs), one whose stack ended, and one unstacked after its
// branch merged the marked task's head; each with an event naming the task
// below. A task stacked on an unmarked task, and one unstacked before any
// merge, are left.
func TestTheTickMarksEveryTaskThatHoldsAMarkedTasksCode(t *testing.T) {
	h := newHarness(t)
	a, b := stackedAtWork(h, "PR-12574", "PR-12575")
	waiting := h.kindTask("PR-12576", "bug", "ready")
	if err := h.reg.TransitionTask(h.ctx, waiting.ID, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("waits_who", waitsYou)
		u.Set("waits_what", readyWait+" (card 2): PR-12576 title")
	}); err != nil {
		t.Fatal(err)
	}
	stack := func(id int64, on registry.Task, ended string) {
		h.taskFile(id, stackFile, fmt.Sprintf(`{"on": %d, "key": %q, "base": "abc1234abc1234abc1234abc1234abc1234abc12", `+
			`"stacked": "2026-11-26T09:00:00Z"%s}`, on.ID, TaskKey(on), ended))
	}
	stack(waiting.ID, a, "")
	ended := h.kindTask("PR-12577", "bug", "ready")
	stack(ended.ID, a, `, "ended": {"at": "2026-11-26T10:00:00Z"}`)
	unstacked := h.kindTask("PR-12578", "bug", "ready")
	h.taskFile(unstacked.ID, unstackedFile, fmt.Sprintf(`{"on": %d, "key": "PR-12574", "kept": "abc1234abc1234abc1234abc1234abc1234abc12", `+
		`"at": "2026-11-26T10:00:00Z"}`, a.ID))
	other := h.kindTask("PR-12579", "bug", "ready")
	onOther := h.kindTask("PR-12580", "bug", "ready")
	stack(onOther.ID, other, "")
	for _, id := range []int64{waiting.ID, ended.ID, unstacked.ID, other.ID, onOther.ID} {
		if err := h.reg.TransitionTask(h.ctx, id, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
			u.Set("waits_who", waitsYou)
			u.Set("waits_what", readyWait+" (card 1): a title")
		}); err != nil {
			t.Fatal(err)
		}
	}

	if err := h.reg.TransitionTask(h.ctx, a.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		t.Fatal(err)
	}
	h.tick()
	for _, tc := range []struct {
		task  registry.Task
		words string
	}{
		{b, "PR-12575 is stacked on PR-12574, which is marked never for Codex"},
		{waiting, "PR-12576 is stacked on PR-12574, which is marked never for Codex"},
		{ended, "PR-12577 is stacked on PR-12574, which is marked never for Codex"},
		{unstacked, "PR-12578 was stacked on PR-12574, which is marked never for Codex, and its branch merged PR-12574's head abc1234abc12"},
	} {
		if !h.reload(tc.task.ID).CodexNever {
			t.Errorf("%s is not marked after one tick", TaskKey(tc.task))
			continue
		}
		if evs := h.events(tc.task.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, tc.words) {
			t.Errorf("%s's codex_never events %+v, want one saying %q", TaskKey(tc.task), evs, tc.words)
		}
	}
	if got := h.rt.codexQuits(); !slices.Equal(got, []int64{b.ID}) {
		t.Fatalf("QuitCodex calls %v, want B's in the tick that marked it", got)
	}
	if h.reload(onOther.ID).CodexNever {
		t.Fatal("a task stacked on an unmarked task was marked")
	}
}
