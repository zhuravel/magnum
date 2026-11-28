package factory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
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

// One mark of the stacked task, one codex_never event (the review of
// aa46aa02's probe): A's own local round is refused, and A's pass that
// decides it marks A and, through markHolders, B, stacked on A and at work
// at its investigation; B's pass later in that tick, on B as the tick read
// it before the mark, finds A marked and marks B again, which writes
// nothing (markCodexNever reads the task again first): B has one event.
func TestAMarkInTheTaskBelowsPassWritesOneEventForTheStackedTask(t *testing.T) {
	r := newReviewRig(t, refusedRound)
	a, _ := r.reviewTask("PR-12646")
	b := r.kindTask("PR-12647", "bug", "investigate")
	r.taskFile(b.ID, stackFile, fmt.Sprintf(`{"on": %d, "key": "PR-12646", "branch": %q, "base": "abc1234abc1234abc1234abc1234abc1234abc12", `+
		`"stacked": "2026-11-26T09:00:00Z"}`, a.ID, a.Branch))
	r.run(6, func() bool { return r.reload(a.ID).CodexNever })
	if !r.reload(a.ID).CodexNever || !r.reload(b.ID).CodexNever {
		t.Fatal("A and B are not both marked after A's refused round")
	}
	if evs := r.events(b.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12647 is stacked on PR-12646") {
		t.Fatalf("B's codex_never events %+v, want one naming A", evs)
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
// pass of it runs), one whose stack ended, and one whose branch merged the
// marked task's head, stacked no more (held.json); each with an event
// naming the task below. A task stacked on an unmarked task is left.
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
	h.taskFile(unstacked.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12574", "head": "abc1234abc1234abc1234abc1234abc1234abc12", `+
		`"sure": true, "at": "2026-11-26T10:00:00Z"}]`, a.ID))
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
		{unstacked, "PR-12578's branch holds PR-12574's head abc1234abc12, and PR-12574 is marked never for Codex: PR-12578 holds its code"},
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

// holdRounds makes the rig's reviewer hold each round until release, or its
// cancel.
func (r *reviewRig) holdRounds() (release func()) {
	r.t.Helper()
	block := make(chan struct{})
	r.rv.mu.Lock()
	r.rv.block = block
	r.rv.mu.Unlock()
	return func() {
		r.rv.mu.Lock()
		r.rv.block = nil
		r.rv.mu.Unlock()
		close(block)
	}
}

// codexRoles are the Codex roles among a round's roles.
func codexRoles(cfg *config.Config, roles []string) []string {
	var out []string
	for _, name := range roles {
		if rl, ok := cfg.RoleByNameOrAlias(nil, name); ok && rl.AgentKind() == config.KindCodex {
			out = append(out, name)
		}
	}
	return out
}

// ends waits up to 10 seconds for round lr to end; false when it is still
// in flight then.
func ends(lr *localRound) bool {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if lr.ended() {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return false
}

// roundStarts ticks until task id has a local round in flight, waiting for
// the work off the loop between ticks only while it has none (a held
// round would hold that wait): the round.
func (r *reviewRig) roundStarts(id int64) *localRound {
	r.t.Helper()
	for range 16 {
		r.tick()
		if lr := r.e.roundOf(id); lr != nil && !lr.ended() {
			return lr
		}
		r.e.waitBackground()
	}
	r.t.Fatal("no local round started")
	return nil
}

// stackedRoundHeld takes task B (key kb), stacked on task A (key ka) and
// merged, through a send back to a local round of its own that runs a Codex
// role, held in flight (holdRounds: release ends the hold): both tasks, the
// round, the reviewer's calls before it, and release.
func (r *readyRig) stackedRoundHeld(ka, kb string) (a, b registry.Task, first *localRound, rounds int, release func()) {
	r.t.Helper()
	a, b, _, _ = r.stackPair(ka, kb, "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	r.stack(b, a)
	r.toStackedCard(b)
	writer := len(r.rt.promptsTo("fx-writer"))
	if q := r.decideOn(b.ID, r.card(b.ID), ChoiceSendBack, "scope", "keep the note's class short"); q.State != registry.RequestDone {
		r.t.Fatalf("B's send back: %s %q", q.State, q.Result)
	}
	r.run(3, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	rounds = len(r.rv.calls())
	release = r.holdRounds()
	r.commit(kb+" a shorter note", map[string]string{"app/notes.rb": "class Note\n  # short\nend\n"})
	r.taskFile(b.ID, proofFile, `{"specs": ["spec/models/notes_spec.rb"]}`)
	r.ended(b, "fx-writer")
	first = r.roundStarts(b.ID)
	if len(codexRoles(r.cfg, first.roles)) == 0 {
		release()
		r.t.Fatalf("B's round runs %v, want a Codex role among them", first.roles)
	}
	return r.reload(a.ID), r.reload(b.ID), first, rounds, release
}

// The mark of a task marks at once every task that holds its code, in the
// same call (markHolders): A's own round refused in its pass, after B's pass
// of the tick, marks A through markCodexNever, and B, whose round with Codex
// roles is in flight, is marked and its round cancelled then, with no tick
// between, never a poll later at the next tick's markStacked.
func TestAMarkReachesTheTasksThatHoldItsCodeInTheSameCall(t *testing.T) {
	r := newStackRig(t)
	a, b, first, _, release := r.stackedRoundHeld("PR-12627", "PR-12628")
	defer release()
	if err := r.e.markCodexNever(r.ctx, a, "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B is not marked in the call that marked A")
	}
	if !ends(first) {
		t.Fatal("B's round with Codex roles still runs after the call that marked A")
	}
	if evs := r.events(b.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12628 is stacked on PR-12627, which is marked never for Codex") {
		t.Fatalf("B's codex_never events %+v, want one naming A", evs)
	}
}

// The mark of a task reaches, in the same call, a task linked to its code
// only through held.json (the review of aa46aa02, its surviving mutant M9):
// B merged A, is unstacked while its local round with Codex roles is in
// flight (no stack.json any more, A's head in held.json), and the call that
// marks A marks B and cancels that round, with no tick between.
func TestAMarkReachesATaskLinkedOnlyThroughHeldJSONInTheSameCall(t *testing.T) {
	r := newStackRig(t)
	a, b, first, _, release := r.stackedRoundHeld("PR-12644", "PR-12645")
	defer release()
	if q := r.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"}); q.State != registry.RequestDone {
		t.Fatalf("the unstack: %s %q", q.State, q.Result)
	}
	if _, ok := readStack(r.layout.FactoryTaskDir(b.ID)); ok {
		t.Fatal("stack.json stayed after the unstack")
	}
	if held := mustHeld(t, r.layout.FactoryTaskDir(b.ID)); len(held) == 0 || held[0].On != a.ID {
		t.Fatalf("held.json %+v, want B's link to A", held)
	}
	if lr := r.e.roundOf(b.ID); lr != first || first.ended() {
		t.Fatal("B's round did not stay in flight through the unstack")
	}
	if err := r.e.markCodexNever(r.ctx, r.reload(a.ID), "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B, linked to A's code through held.json, is not marked in the call that marked A")
	}
	if !ends(first) {
		t.Fatal("B's round with Codex roles still runs after the call that marked A")
	}
	if evs := r.events(b.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12645's branch holds PR-12644's head") {
		t.Fatalf("B's codex_never events %+v, want one naming A's head its branch merged", evs)
	}
}

// A stacked task's local round already in flight with Codex roles is
// cancelled at the mark it inherits (the review's probe): B merged an
// unmarked A, its round runs codex-judge and codex-review, A is marked, and
// the next ticks mark B and cancel the round, with an event that says why;
// it runs again in its cycle without Codex, and no Codex role of B's runs
// after the mark.
func TestAStackedTasksRoundInFlightIsCancelledAtTheMarkItInherits(t *testing.T) {
	r := newStackRig(t)
	a, b, first, rounds, release := r.stackedRoundHeld("PR-12602", "PR-12603")
	defer func() {
		if release != nil {
			release()
		}
	}()

	if err := r.reg.TransitionTask(r.ctx, a.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.tick()
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B is not marked after A's mark")
	}
	if !ends(first) {
		t.Fatal("B's round with Codex roles still runs after B's mark")
	}
	if !slices.ContainsFunc(r.events(b.ID, "review"), func(ev registry.Event) bool {
		return strings.Contains(ev.Text, "of the local review is cancelled at the mark: PR-12603 is stacked on PR-12602, which is marked never for Codex")
	}) {
		t.Fatalf("review events %+v, want the round's cancel at the mark, saying why", r.events(b.ID, "review"))
	}
	release()
	release = nil
	r.run(6, func() bool { return len(r.rv.calls()) > rounds+1 })
	calls := r.rv.calls()
	if len(calls) < rounds+2 {
		t.Fatal("no round of B's ran again after the cancel")
	}
	for _, c := range calls[rounds+1:] {
		if cr := codexRoles(r.cfg, c.Roles); len(cr) > 0 {
			t.Errorf("round %d of B after the mark runs the Codex roles %v", c.Round, cr)
		}
	}
}

// A task's own local round in flight is cancelled at its own mark too, the
// same path: the round of a published task's PR runs Codex roles, magnum
// flags the PR, and the tick that marks the task cancels the round, which
// runs again without Codex.
func TestATasksRoundInFlightIsCancelledAtItsOwnMark(t *testing.T) {
	r := newReviewRig(t, result())
	task, _ := r.reviewTask("PR-12604")
	task = r.publishedRound(task)
	release := r.holdRounds()
	defer func() {
		if release != nil {
			release()
		}
	}()
	r.startBlockedRound()
	first := r.e.roundOf(task.ID)
	if cr := codexRoles(r.cfg, r.rv.calls()[0].Roles); len(cr) == 0 || first == nil {
		t.Fatalf("round 1 runs %v, want a Codex role among them", r.rv.calls()[0].Roles)
	}
	r.magnum.flag(PRRef{Repo: "example/shop", Number: 7}, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"})
	r.tick()
	if !r.reload(task.ID).CodexNever {
		t.Fatal("the task is not marked after magnum flagged its PR")
	}
	if !ends(first) {
		t.Fatal("the task's round with Codex roles still runs after its mark")
	}
	if !slices.ContainsFunc(r.events(task.ID, "review"), func(ev registry.Event) bool {
		return strings.Contains(ev.Text, "round 1 (cycle 1) of the local review is cancelled at the mark: magnum flagged its PR example/shop#7")
	}) {
		t.Fatalf("review events %+v, want the round's cancel at the mark", r.events(task.ID, "review"))
	}
	release()
	release = nil
	r.run(6, func() bool { return len(r.rv.calls()) > 1 })
	calls := r.rv.calls()
	if len(calls) < 2 {
		t.Fatal("no round ran again after the cancel")
	}
	for _, c := range calls[1:] {
		if cr := codexRoles(r.cfg, c.Roles); len(cr) > 0 {
			t.Errorf("round %d after the mark runs the Codex roles %v", c.Round, cr)
		}
	}
}

// Every mark drops the task's agents stage's run the loop keeps, a mark from
// a flagged PR too (codexPass's markTasks, not a stack's): the task at its
// investigation with its Codex role fx-cause at work is tied to its PR,
// magnum flags the PR, and the tick that marks the task rebuilds the run
// with the mark, quits the task's Codex session and runs the role as its
// Claude fallback.
func TestAMarkFromAFlaggedPRDropsTheAgentsStagesRun(t *testing.T) {
	m := &fakeMagnum{}
	h := newHarness(t, func(d *Deps) { d.Magnum = m })
	task := h.kindTask("PR-12629", "bug", "investigate")
	h.startStage(task)
	if got := h.rt.launchedRoles(); len(got) != 1 || !slices.Contains(got[0], "fx-cause") {
		t.Fatalf("launches %v, want the investigation with its Codex role fx-cause", got)
	}
	if err := h.reg.LinkPR(h.ctx, registry.PRLink{TaskID: task.ID, Repo: "example/shop", Number: 7}); err != nil {
		t.Fatal(err)
	}
	m.flag(PRRef{Repo: "example/shop", Number: 7}, &magnumFlag)
	h.tick()
	if !h.reload(task.ID).CodexNever {
		t.Fatal("the task is not marked after magnum flagged its PR")
	}
	if got := h.rt.codexQuits(); !slices.Equal(got, []int64{task.ID}) {
		t.Fatalf("QuitCodex calls %v, want the task's in the tick that marked it", got)
	}
	if launches := h.rt.launchedRoles(); len(launches) != 2 || !slices.Equal(launches[1], []string{"fx-cause-claude"}) {
		t.Fatalf("launches %v, want the fallback fx-cause-claude after the first", launches)
	}
}
