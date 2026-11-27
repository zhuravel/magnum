package factory

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
)

// markNow marks task a never for Codex in the registry, as a refusal of its
// own does.
func (r *readyRig) markNow(a registry.Task) {
	r.t.Helper()
	if err := r.reg.TransitionTask(r.ctx, a.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		r.t.Fatal(err)
	}
}

// waitOnYou moves task b to wait on you, as a stop of its stage does.
func (r *readyRig) waitOnYou(b registry.Task) {
	r.t.Helper()
	if err := r.reg.TransitionTask(r.ctx, b.ID, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("waits_who", waitsYou)
		u.Set("waits_what", "the fx-writer agent stopped")
	}); err != nil {
		r.t.Fatal(err)
	}
}

// An unstack reads what B's branch holds from its tip in the main clone,
// never from the head the registry recorded, which the coding stage writes
// only when it passes (the review's probe P2a): after the factory's own
// clean merge of A's head, and after B's writer committed its merge of a
// conflict, B waits on you with the registry still at its old head; the
// unstack keeps the link (held.json, unstacked.json), says B keeps A's
// changes, and a later mark of A marks B.
func TestAnUnstackReadsTheBranchTipForWhatItHolds(t *testing.T) {
	t.Run("the factory's merge", func(t *testing.T) {
		r := newStackRig(t)
		a, b, aHead, bHead := r.stackPair("PR-12610", "PR-12611", "app/notes.rb",
			map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
		r.stack(b, a)
		for range 6 {
			if r.git(r.copyDir, "rev-parse", "HEAD") != bHead {
				break
			}
			r.tick()
		}
		if r.git(r.copyDir, "rev-parse", "HEAD") == bHead || r.reload(b.ID).HeadSHA != bHead {
			t.Fatalf("B's copy at %s, its recorded head %s: want the factory's merge on the branch, the registry at %s", short(r.git(r.copyDir,
				"rev-parse", "HEAD")), short(r.reload(b.ID).HeadSHA), short(bHead))
		}
		r.e.waitBackground()
		r.waitOnYou(b)
		r.unstackKeeps(a, b, aHead)
	})
	t.Run("the writer's merge", func(t *testing.T) {
		r := newStackRig(t)
		a, b, aHead, bHead := r.stackPair("PR-12612", "PR-12613", "app/credit.rb",
			map[string]string{"app/credit.rb": twentyRB, "spec/models/credit_twenty_spec.rb": twentySpec}, "spec/models/credit_twenty_spec.rb")
		writer := len(r.rt.promptsTo("fx-writer"))
		r.stack(b, a)
		r.run(4, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
		r.gitOut(r.copyDir, "merge", "--quiet", "--no-commit", "--no-ff", aHead)
		r.write(r.copyDir, "app/credit.rb", strings.Replace(creditRB, "    0\n", resolvedSum, 1))
		r.git(r.copyDir, "add", "-A")
		r.git(r.copyDir, "commit", "--quiet", "--no-edit")
		if r.reload(b.ID).HeadSHA != bHead {
			t.Fatal("the registry moved B's head before its coding stage passed")
		}
		r.waitOnYou(b)
		r.unstackKeeps(a, b, aHead)
	})
}

// unstackKeeps unstacks task b from a, whose head aHead b's branch holds,
// and checks what it keeps and that a later mark of a reaches b.
func (r *readyRig) unstackKeeps(a, b registry.Task, aHead string) {
	r.t.Helper()
	q := r.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "its branch holds "+a.JiraKey+"'s head "+short(aHead)+", so its PR would "+
		"carry both") || !strings.Contains(q.Result, "it keeps a link to "+a.JiraKey+"'s head "+short(aHead)+": if "+a.JiraKey+" is ever "+
		"marked never for Codex, "+b.JiraKey+" is marked too") {
		r.t.Fatalf("the unstack: %s %q, want B keeping A's changes and a link to them", q.State, q.Result)
	}
	if u, ok := readUnstacked(r.layout.FactoryTaskDir(b.ID)); !ok || u.Kept != aHead {
		r.t.Fatalf("unstacked.json %+v (%v), want A's head %s kept", u, ok, short(aHead))
	}
	if held := readHeld(r.layout.FactoryTaskDir(b.ID)); !slices.ContainsFunc(held, func(h heldCode) bool {
		return h.On == a.ID && h.Head == aHead && h.Sure
	}) {
		r.t.Fatalf("held.json %+v, want A's head %s held", held, short(aHead))
	}
	r.markNow(a)
	r.tick()
	if !r.reload(b.ID).CodexNever {
		r.t.Fatal("B, which holds A's code, is not marked after A's mark")
	}
}

// A new stack keeps the link to the code B's branch merged before (the
// review's probe P2b): B merged A, was unstacked, and is stacked on C; A is
// then marked, and the tick marks B, which still holds A's commits.
func TestANewStackKeepsTheLinkToTheCodeTheBranchMergedBefore(t *testing.T) {
	r := newStackRig(t)
	c, _ := r.toCard("PR-12614")
	a, b, aHead, _ := r.stackPair("PR-12615", "PR-12616", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	r.stack(b, a)
	r.toStackedCard(b)
	if q := r.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"}); q.State != registry.RequestDone {
		t.Fatalf("the unstack: %s %q", q.State, q.Result)
	}
	if q := r.stack(r.reload(b.ID), r.reload(c.ID)); q.State != registry.RequestDone {
		t.Fatalf("the stack on C: %s %q", q.State, q.Result)
	}
	if held := readHeld(r.layout.FactoryTaskDir(b.ID)); !slices.ContainsFunc(held, func(h heldCode) bool { return h.On == a.ID && h.Head == aHead }) {
		t.Fatalf("held.json %+v after the new stack, want A's head %s still held", held, short(aHead))
	}
	r.markNow(a)
	r.tick()
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B is not marked after A's mark: the new stack dropped its link to A's code")
	}
}

// A task whose branch holds a marked task's code, stacked no more, is
// marked at its own pass when that task is marked inside the tick, after
// its codexPass (the review's P2c): the pass ends with the mark, so its
// stage starts at its next pass with no Codex role; never a Codex role
// launched from the task as read before the mark.
func TestAnUnstackedTasksPassMarksItBeforeItsStageLaunchesCodex(t *testing.T) {
	h := newHarness(t)
	a := h.kindTask("PR-12617", "bug", "ready")
	b := h.kindTask("PR-12618", "bug", "investigate")
	h.taskFile(b.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12617", "head": "abc1234abc1234abc1234abc1234abc1234abc12", "sure": true, `+
		`"at": %q}]`, a.ID, t0.Format(time.RFC3339)))
	h.tick() // the claim
	h.e.waitBackground()
	markLater(&h.e.d, h.reg, a)
	h.tick()
	if !h.reload(b.ID).CodexNever {
		t.Fatal("B is not marked by its pass in the tick of A's mark")
	}
	h.tick()
	for _, roles := range h.rt.launchedRoles() {
		if slices.Contains(roles, "fx-cause") {
			t.Fatalf("launches %v: B's Codex role fx-cause ran after A's mark", h.rt.launchedRoles())
		}
	}
	if launches := h.rt.launchedRoles(); len(launches) == 0 || !slices.Contains(launches[0], "fx-cause-claude") {
		t.Fatalf("launches %v, want B's investigation with the fallback fx-cause-claude", launches)
	}
}

// An unstack keeps a link to every head of A the stack named, whichever one
// B's branch merged (the review of 93fd832f's probe): with no fixer App, B's
// writer merges A's head H1; A's card moves to H2 while that turn runs; B is
// sent back to merge H2 and waits on you; the unstack links both heads, H1
// sure (B's branch holds it) and H2 not sure, says B's branch holds A's
// head H1, and A's later mark marks B.
func TestAnUnstackKeepsTheLinkToAnOlderHeadTheWriterMerged(t *testing.T) {
	r := newReadyRig(t)
	a, b, h1, _ := r.stackPair("PR-12625", "PR-12626", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	writer := len(r.rt.promptsTo("fx-writer"))
	r.stack(b, a)
	r.run(4, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	if len(r.rt.promptsTo("fx-writer")) != writer+1 {
		t.Fatal("no writer's turn to merge A's head")
	}
	r.clock.Add(time.Minute)
	r.gitOut(r.copyDir, "merge", "--quiet", "--no-edit", h1)

	// A's card moves to H2 while B's merge turn runs.
	bBranch := b.Branch
	r.git(r.copyDir, "switch", "--quiet", a.Branch)
	h2 := r.commit("PR-12625 a commit for its next card", map[string]string{"app/points.rb": "class Points\nend\n"})
	r.git(r.copyDir, "switch", "--quiet", bBranch)
	card := r.card(a.ID)
	card.Revision, card.Head = card.Revision+1, h2
	cb, _ := json.Marshal(card)
	r.taskFile(a.ID, readyCardFile, string(cb))
	r.tick()
	if rec := r.stackOfTask(b.ID); rec.Base != h2 {
		t.Fatalf("B's base %s, want A's new card head %s", short(rec.Base), short(h2))
	}

	writer = len(r.rt.promptsTo("fx-writer"))
	r.taskFile(b.ID, proofFile, `{"specs": ["spec/models/notes_spec.rb"]}`)
	r.ended(b, "fx-writer")
	r.run(12, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	if rw, ok := readRework(r.layout.FactoryTaskDir(b.ID)); !ok || rw.BaseSHA != h2 {
		t.Fatalf("rework.json %+v (%v), want B sent back to merge A's new head %s", rw, ok, short(h2))
	}
	r.waitOnYou(b)

	q := r.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "it keeps a link to PR-12625's heads "+short(h1)+" and "+short(h2)) ||
		!strings.Contains(q.Result, "its branch holds PR-12625's head "+short(h1)+", so its PR would carry both") {
		t.Fatalf("the unstack: %s %q, want links to A's heads %s and %s, and B keeping A's changes at %s", q.State, q.Result, short(h1),
			short(h2), short(h1))
	}
	held := readHeld(r.layout.FactoryTaskDir(b.ID))
	if !slices.ContainsFunc(held, func(h heldCode) bool { return h.On == a.ID && h.Head == h1 && h.Sure }) ||
		!slices.ContainsFunc(held, func(h heldCode) bool { return h.On == a.ID && h.Head == h2 && !h.Sure }) {
		t.Fatalf("held.json %+v, want %s sure and %s not sure", held, short(h1), short(h2))
	}
	r.markNow(a)
	r.tick()
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B, whose branch holds A's head H1, is not marked after A's mark")
	}
}

// An unstack that cannot read B's branch (here a daemon with no git to read
// the main clone with) keeps the link as not sure, though nothing in B's
// folder says B took A's code: held.json names A's head, sure false, the
// answer names the link, and A's later mark marks B, with words that say B
// may hold A's code.
func TestAnUnstackThatCannotReadTheBranchKeepsTheLinkAsNotSure(t *testing.T) {
	h := newHarness(t)
	a := h.kindTask("PR-12630", "bug", "ready")
	b := h.kindTask("PR-12631", "bug", "ready")
	const aHead = "abc1234abc1234abc1234abc1234abc1234abc12"
	h.taskFile(b.ID, stackFile, fmt.Sprintf(`{"on": %d, "key": "PR-12630", "base": %q, "bases": [%q], "stacked": %q}`, a.ID, aHead, aHead,
		t0.Format(time.RFC3339)))
	for _, id := range []int64{a.ID, b.ID} {
		if err := h.reg.TransitionTask(h.ctx, id, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
			u.Set("waits_who", waitsYou)
			u.Set("waits_what", readyWait+" (card 1): a title")
		}); err != nil {
			t.Fatal(err)
		}
	}
	q := h.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "it keeps a link to PR-12630's head "+short(aHead)+": if PR-12630 is "+
		"ever marked never for Codex, PR-12631 is marked too") || strings.Contains(q.Result, "its branch holds") {
		t.Fatalf("the unstack: %s %q, want it naming the link alone", q.State, q.Result)
	}
	if held := readHeld(h.layout.FactoryTaskDir(b.ID)); len(held) != 1 || held[0].On != a.ID || held[0].Head != aHead || held[0].Sure {
		t.Fatalf("held.json %+v, want A's head kept as not sure", held)
	}
	if err := h.reg.TransitionTask(h.ctx, a.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if !h.reload(b.ID).CodexNever {
		t.Fatal("B, which may hold A's code, is not marked after A's mark")
	}
	if evs := h.events(b.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "PR-12631's branch may hold PR-12630's head") {
		t.Fatalf("codex_never events %+v, want one saying B may hold A's code", evs)
	}
}

// A refusal of a task's liaison's turn while the task's local round runs
// (codexRefused, which marks the task itself) cancels that round when it
// runs a Codex role, and marks at once the tasks that hold the task's code,
// as markCodexNever does: no tick between.
func TestALiaisonsRefusalMidRoundCancelsItAndMarksTheTasksThatHoldItsCode(t *testing.T) {
	r := newReviewRig(t, result())
	task, _ := r.reviewTask("PR-12632")
	holder := r.kindTask("PR-12633", "bug", "ready")
	r.taskFile(holder.ID, stackFile, fmt.Sprintf(`{"on": %d, "key": "PR-12632", "base": %q, "stacked": %q}`, task.ID,
		"abc1234abc1234abc1234abc1234abc1234abc12", t0.Format(time.RFC3339)))
	if err := r.reg.TransitionTask(r.ctx, holder.ID, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("waits_who", waitsYou)
		u.Set("waits_what", readyWait+" (card 1): a title")
	}); err != nil {
		t.Fatal(err)
	}
	release := r.holdRounds()
	defer release()
	r.startBlockedRound()
	first := r.e.roundOf(task.ID)
	if first == nil || len(codexRoles(r.cfg, first.roles)) == 0 {
		t.Fatal("no round in flight with a Codex role")
	}
	r.rt.mu.Lock()
	r.rt.events = append(r.rt.events, runtime.Event{TaskID: task.ID, Role: "fx-cause", RunID: "r-recommend-1", Kind: runtime.EventRefused,
		Reason: "codex: this content was flagged for possible cybersecurity risk", Surface: runtime.SurfaceLiaison})
	r.rt.mu.Unlock()
	r.e.observe(r.ctx)
	if !r.reload(task.ID).CodexNever {
		t.Fatal("the task is not marked after its liaison's refusal")
	}
	if !ends(first) {
		t.Fatal("the task's round with Codex roles still runs after its liaison's refusal")
	}
	if !r.reload(holder.ID).CodexNever {
		t.Fatal("the task stacked on it is not marked at the refusal")
	}
}

// A refusal of a task's liaison's turn while its agents stage is at work
// drops the stage's run, as every mark does (the review of aa46aa02, item 5):
// the next pass rebuilds the run with the mark, quits the task's Codex
// session and runs the role as its Claude fallback.
func TestALiaisonsRefusalDropsTheAgentsStagesRun(t *testing.T) {
	h := newHarness(t)
	task := h.kindTask("PR-12648", "bug", "investigate")
	h.startStage(task)
	if _, ok := h.e.agentRuns[task.ID]; !ok {
		t.Fatal("no run of the task's agents stage at work")
	}
	h.rt.mu.Lock()
	h.rt.events = append(h.rt.events, runtime.Event{TaskID: task.ID, Role: "fx-cause", RunID: "r-recommend-1", Kind: runtime.EventRefused,
		Reason: "codex: this content was flagged for possible cybersecurity risk", Surface: runtime.SurfaceLiaison})
	h.rt.mu.Unlock()
	h.e.observe(h.ctx)
	if !h.reload(task.ID).CodexNever {
		t.Fatal("the task is not marked after its liaison's refusal")
	}
	if _, ok := h.e.agentRuns[task.ID]; ok {
		t.Fatal("the agents stage's run built before the mark is still kept after the liaison's refusal")
	}
	h.tick()
	if got := h.rt.codexQuits(); !slices.Equal(got, []int64{task.ID}) {
		t.Fatalf("QuitCodex calls %v, want the task's at the pass after the refusal", got)
	}
	if launches := h.rt.launchedRoles(); len(launches) != 2 || !slices.Equal(launches[1], []string{"fx-cause-claude"}) {
		t.Fatalf("launches %v, want the fallback fx-cause-claude after the first", launches)
	}
}

// An unstack while B's writer is in the middle of its merge of A's head
// (the review of aa46aa02's probe: the conflict resolved and staged,
// MERGE_HEAD in B's copy, B waiting on you) keeps a link to A's head, not
// sure: a merge of it was asked of B (stack_held.go's rule). The writer then
// commits the merge, so B's branch holds A's head, and A is marked: B is
// marked in that same call, and once you retry it, its next local round
// runs no Codex role.
func TestAnUnstackDuringAMergeInProgressKeepsTheLinkAndBRunsWithoutCodex(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, _ := r.stackPair("PR-12640", "PR-12641", "app/credit.rb",
		map[string]string{"app/credit.rb": twentyRB, "spec/models/credit_twenty_spec.rb": twentySpec}, "spec/models/credit_twenty_spec.rb")
	writer := len(r.rt.promptsTo("fx-writer"))
	r.stack(b, a)
	r.run(4, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	r.gitOut(r.copyDir, "merge", "--quiet", "--no-commit", "--no-ff", aHead)
	r.write(r.copyDir, "app/credit.rb", strings.Replace(creditRB, "    0\n", resolvedSum, 1))
	r.git(r.copyDir, "add", "-A")
	if got := r.git(r.copyDir, "rev-parse", "--verify", "MERGE_HEAD"); got != aHead {
		t.Fatalf("MERGE_HEAD %q, want B's merge of A's head %s in progress", got, short(aHead))
	}
	r.waitOnYou(b)

	q := r.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "it keeps a link to PR-12640's head "+short(aHead)+": if PR-12640 is "+
		"ever marked never for Codex, PR-12641 is marked too") {
		t.Fatalf("the unstack: %s %q, want the link to A's head", q.State, q.Result)
	}
	if held := readHeld(r.layout.FactoryTaskDir(b.ID)); len(held) != 1 || held[0].On != a.ID || held[0].Head != aHead || held[0].Sure {
		t.Fatalf("held.json %+v, want A's head %s linked, not sure", held, short(aHead))
	}

	r.git(r.copyDir, "commit", "--quiet", "--no-edit")
	if err := r.e.markCodexNever(r.ctx, r.reload(a.ID), "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B, whose branch now holds A's head, is not marked in the call that marked A")
	}

	rounds := len(r.rv.calls())
	writer = len(r.rt.promptsTo("fx-writer"))
	if q := r.ask(ReqRetry, RetryPayload{TaskID: b.ID, Surface: "screen"}); q.State != registry.RequestDone {
		t.Fatalf("B's retry: %s %q", q.State, q.Result)
	}
	r.run(3, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	for range 3 {
		r.taskFile(b.ID, proofFile, `{"specs": ["spec/models/credit_twenty_spec.rb"]}`)
		r.ended(b, "fx-writer")
		r.run(3, func() bool { return r.reload(b.ID).Stage != "coding" })
	}
	r.run(8, func() bool { return len(r.rv.calls()) > rounds })
	calls := r.rv.calls()
	if len(calls) == rounds {
		got := r.reload(b.ID)
		t.Fatalf("no local round of B's after its mark (B %s at %s waits %q)", got.State, got.Stage, got.WaitsWhat)
	}
	for _, c := range calls[rounds:] {
		if cr := codexRoles(r.cfg, c.Roles); len(cr) > 0 {
			t.Errorf("round %d of B after the mark runs the Codex roles %v", c.Round, cr)
		}
	}
}

// moveCard moves task a's ready card to a new commit on a's branch that adds
// file (back on task b's branch after it), and ticks once, so that the pass
// of b, stacked on a, sees a's settled head move: the commit.
func (r *readyRig) moveCard(a, b registry.Task, file string) string {
	r.t.Helper()
	r.git(r.copyDir, "switch", "--quiet", a.Branch)
	head := r.commit(a.JiraKey+" a commit for its next card: "+file, map[string]string{file: "# " + file + "\n"})
	r.git(r.copyDir, "switch", "--quiet", b.Branch)
	card := r.card(a.ID)
	card.Revision, card.Head = card.Revision+1, head
	cb, err := json.Marshal(card)
	if err != nil {
		r.t.Fatal(err)
	}
	r.taskFile(a.ID, readyCardFile, string(cb))
	r.tick()
	return head
}

// stack.json's Bases grows as A's settled head moves (the review of
// aa46aa02, its surviving mutant M2): B, stacked on A at H1, is sent to its
// writer to merge it; A's card moves to H2, then to H3, each seen at B's
// pass, and stack.json names H1, H2 and H3; once B waits on you, the
// unstack links all three heads, none sure (B's branch merged none).
func TestAStacksBasesGrowAsTheTaskBelowMovesAndTheUnstackLinksThemAll(t *testing.T) {
	r := newReadyRig(t)
	a, b, h1, _ := r.stackPair("PR-12642", "PR-12643", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	writer := len(r.rt.promptsTo("fx-writer"))
	r.stack(b, a)
	r.run(4, func() bool { return len(r.rt.promptsTo("fx-writer")) > writer })
	if len(r.rt.promptsTo("fx-writer")) != writer+1 {
		t.Fatal("no writer's turn to merge A's head")
	}
	h2 := r.moveCard(a, b, "app/points.rb")
	h3 := r.moveCard(a, b, "app/badges.rb")
	if rec := r.stackOfTask(b.ID); rec.Base != h3 || !slices.Equal(rec.Bases, []string{h1, h2, h3}) {
		t.Fatalf("stack.json at %s with bases %v, want A's heads %s, %s and %s", short(rec.Base), rec.Bases, short(h1), short(h2), short(h3))
	}
	r.waitOnYou(b)

	q := r.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "it keeps a link to PR-12642's heads "+short(h1)+", "+short(h2)+" and "+
		short(h3)+": if PR-12642 is ever marked never for Codex, PR-12643 is marked too") {
		t.Fatalf("the unstack: %s %q, want links to all three heads", q.State, q.Result)
	}
	held := readHeld(r.layout.FactoryTaskDir(b.ID))
	var heads []string
	for _, h := range held {
		if h.On != a.ID || h.Sure {
			t.Fatalf("held.json %+v, want A's heads, none sure", held)
		}
		heads = append(heads, h.Head)
	}
	if !slices.Equal(heads, []string{h1, h2, h3}) {
		t.Fatalf("held.json links %v, want %s, %s and %s", heads, short(h1), short(h2), short(h3))
	}
}
