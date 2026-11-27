package factory

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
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
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "it keeps "+a.JiraKey+"'s changes (its head "+short(aHead)+"), which its branch merged") {
		r.t.Fatalf("the unstack: %s %q, want B keeping A's changes", q.State, q.Result)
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

// An unstack keeps the link to every head of A that B's branch merged,
// whichever it was (the review of 93fd832f's probe): with no fixer App, B's
// writer merges A's head H1; A's card moves to H2 while that turn runs; the
// coding stage's check of the merge notes H1 in held.json; B is sent back to
// merge H2 and waits on you; the unstack finds H1 in B's branch among the
// bases the stack named, says B keeps A's changes at H1, and A's later
// mark marks B.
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
	if held := readHeld(r.layout.FactoryTaskDir(b.ID)); !slices.ContainsFunc(held, func(h heldCode) bool {
		return h.On == a.ID && h.Head == h1 && h.Sure
	}) {
		t.Fatalf("held.json %+v after the coding stage checked the merge of %s, want it held for sure", held, short(h1))
	}
	if rw, ok := readRework(r.layout.FactoryTaskDir(b.ID)); !ok || rw.BaseSHA != h2 {
		t.Fatalf("rework.json %+v (%v), want B sent back to merge A's new head %s", rw, ok, short(h2))
	}
	r.waitOnYou(b)

	q := r.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "it keeps PR-12625's changes (its head "+short(h1)+"), which its branch merged") {
		t.Fatalf("the unstack: %s %q, want B keeping A's changes at %s", q.State, q.Result, short(h1))
	}
	r.markNow(a)
	r.tick()
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B, whose branch holds A's head H1, is not marked after A's mark")
	}
}
