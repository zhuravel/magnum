package factory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// The rows of the link a stack makes at its request and keeps for good
// (stack_held.go; the review of bf7ba5ae): each path the reviews found an
// unstack losing the link, and held.json gone or unreadable.

// unstackNow undoes task b's stack as the screen's s sends it, and fails
// unless it is done and its answer names b's link to the task below key at
// head.
func (r *readyRig) unstackNow(b registry.Task, key, head string) registry.Request {
	r.t.Helper()
	q := r.ask(ReqStack, StackPayload{TaskID: b.ID, Off: true, Surface: "screen"})
	want := b.JiraKey + " keeps its link to " + key + "'s head " + short(head) + ": if " + key + " is ever marked never for Codex, " +
		b.JiraKey + " is marked too"
	if q.State != registry.RequestDone || !strings.Contains(q.Result, want) {
		r.t.Fatalf("the unstack: %s %q, want %q", q.State, q.Result, want)
	}
	return q
}

// linkedTo fails unless task b's held.json links it to task a at head (not
// sure when sure is false).
func (r *readyRig) linkedTo(b, a registry.Task, head string, sure bool) {
	r.t.Helper()
	held := mustHeld(r.t, r.layout.FactoryTaskDir(b.ID))
	if !slices.ContainsFunc(held, func(h heldCode) bool { return h.On == a.ID && h.Head == head && h.Sure == sure }) {
		r.t.Fatalf("held.json %+v, want %s linked to %s's head %s (sure %v)", held, b.JiraKey, a.JiraKey, short(head), sure)
	}
}

// markedNow marks task a through markCodexNever, as a refusal of its own
// does, and fails unless task b is marked in that same call.
func (r *readyRig) markedNow(a, b registry.Task) {
	r.t.Helper()
	if err := r.e.markCodexNever(r.ctx, r.reload(a.ID), "Codex refused round 1 of the local review"); err != nil {
		r.t.Fatal(err)
	}
	if !r.reload(b.ID).CodexNever {
		r.t.Fatalf("%s, stacked on %s once, is not marked in the call that marked it", b.JiraKey, a.JiraKey)
	}
}

// The link exists from the stack request on, before the stack's first
// merge, turn or change of B's copy: held.json names A's head, not sure,
// right after the request, and a mark of A then marks B in that call.
func TestTheLinkIsMadeAtTheStackRequestBeforeAnyMerge(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, bHead := r.stackPair("PR-12660", "PR-12661", "app/notes.rb",
		map[string]string{"app/notes.rb": noteRB, "spec/models/notes_spec.rb": noteSpec}, "spec/models/notes_spec.rb")
	if q := r.stack(b, a); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	if got := r.git(r.copyDir, "rev-parse", "HEAD"); got != bHead {
		t.Fatalf("B's copy at %s right after the request, want it untouched at %s", short(got), short(bHead))
	}
	r.linkedTo(b, a, aHead, false)
	r.markedNow(a, b)
}

// A task stacked at its investigation and unstacked at once stays linked
// (the accepted over-mark: it took nothing of A's, and only a mark of A
// costs it its Codex roles): the unstack says so, held.json keeps A's
// head, and A's later mark marks B at the next tick.
func TestATaskStackedAtItsInvestigationAndUnstackedAtOnceStaysLinked(t *testing.T) {
	r := newStackRig(t)
	a, aHead := r.toCard("PR-12662")
	b := r.kindTask("PR-12663", "bug", "investigate")
	if q := r.stack(b, r.reload(a.ID)); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	r.unstackNow(r.reload(b.ID), "PR-12662", aHead)
	r.linkedTo(b, a, aHead, false)
	r.markNow(a)
	r.tick()
	if !r.reload(b.ID).CodexNever {
		t.Fatal("B, stacked on A once, is not marked after A's mark")
	}
}

// The cap's merge the factory asks of you (the review of bf7ba5ae's probe):
// B's three merges in a row before were of master, so its first merge of
// A's head that conflicts needs you; you start that merge (resolved and
// staged, MERGE_HEAD set), unstack B, then commit it, so B's branch holds
// A's head. The unstack keeps B's link from the stack, and A's mark marks
// B in that call.
func TestTheCapsMergeYouMakeByHandAfterAnUnstackKeepsBLinked(t *testing.T) {
	r := newStackRig(t)
	a, b, aHead, _ := r.stackPair("PR-12664", "PR-12665", "app/credit.rb",
		map[string]string{"app/credit.rb": twentyRB, "spec/models/credit_twenty_spec.rb": twentySpec}, "spec/models/credit_twenty_spec.rb")
	for k := 1; k <= maxBaseMerges; k++ {
		rw, _ := json.Marshal(reworkRecord{Kind: reworkMergeBase, Base: "origin/master", BaseSHA: strings.Repeat(fmt.Sprint(k), 40),
			Conflicts: []string{"app/credit.rb"}, Card: k})
		r.taskFile(b.ID, fmt.Sprintf("rework-%d.json", k), string(rw))
	}
	writer := len(r.rt.promptsTo("fx-writer"))
	r.stack(b, a)
	r.run(6, func() bool { return r.reload(b.ID).State == registry.TaskNeedsYou })
	if got := r.reload(b.ID); got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, "PR-12664's head conflicts with "+b.Branch+
		", now in app/credit.rb, after 3 merges in a row the writer was sent for: origin/master 3 times") ||
		len(r.rt.promptsTo("fx-writer")) != writer {
		t.Fatalf("B %s waits %q, want the cap's merge asked of you, its words naming the merges of master, and no writer turn", got.State,
			got.WaitsWhat)
	}
	r.gitOut(r.copyDir, "merge", "--quiet", "--no-commit", "--no-ff", aHead)
	r.write(r.copyDir, "app/credit.rb", strings.Replace(creditRB, "    0\n", resolvedSum, 1))
	r.git(r.copyDir, "add", "-A")
	if got := r.git(r.copyDir, "rev-parse", "--verify", "MERGE_HEAD"); got != aHead {
		t.Fatalf("MERGE_HEAD %q, want your merge of A's head %s in progress", got, short(aHead))
	}
	r.unstackNow(r.reload(b.ID), "PR-12664", aHead)
	r.git(r.copyDir, "commit", "--quiet", "--no-edit")
	r.linkedTo(b, a, aHead, false)
	r.markedNow(a, b)
}

// A merge of A's head B's writer makes without being asked, while B codes
// stacked on A (the review of bf7ba5ae's P3-1): the writer's turn runs
// (B's branch from master), the merge is in progress when you unstack B,
// and the writer commits it after; A's mark marks B in that call.
func TestAWritersUnaskedMergeWhileStackedKeepsBLinked(t *testing.T) {
	r := newStackRig(t)
	a, aHead := r.toCard("PR-12666")
	b := r.codingTask("PR-12667", "bug")
	r.taskFile(b.ID, reportFile, planReport("app/notes.rb", "spec/models/"))
	r.taskFile(b.ID, acceptanceFile, acceptanceJSON)
	r.startStage(b)
	if q := r.stack(r.reload(b.ID), r.reload(a.ID)); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	if got := r.reload(b.ID); got.Stage != "coding" || !isLive(got) {
		t.Fatalf("B %s at %s, want its writer at work", got.State, got.Stage)
	}
	r.gitOut(r.copyDir, "merge", "--quiet", "--no-commit", "--no-ff", aHead)
	if got := r.git(r.copyDir, "rev-parse", "--verify", "MERGE_HEAD"); got != aHead {
		t.Fatalf("MERGE_HEAD %q, want the writer's merge of A's head %s in progress", got, short(aHead))
	}
	r.unstackNow(r.reload(b.ID), "PR-12666", aHead)
	r.git(r.copyDir, "commit", "--quiet", "--no-edit")
	r.linkedTo(b, a, aHead, false)
	r.markedNow(a, b)
}

// A held.json that is gone, or that does not parse, keeps B linked to every
// task it was ever stacked on, read back from the factory registry's stack
// requests, with an alert that says so; one that does not parse is never
// written over (a new stack is refused with words).
func TestAHeldJSONGoneOrUnreadableKeepsBLinked(t *testing.T) {
	cases := []struct {
		name    string
		damage  func(path string) error
		refused bool
	}{
		{"gone", os.Remove, false},
		{"unreadable", func(path string) error { return os.WriteFile(path, []byte("[{\"on\": "), 0o600) }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newStackRig(t)
			other, _ := r.toCard("PR-12668")
			a, aHead := r.toCard("PR-12669")
			b := r.kindTask("PR-12670", "bug", "investigate")
			if q := r.stack(b, r.reload(a.ID)); q.State != registry.RequestDone {
				t.Fatalf("the stack request: %s %q", q.State, q.Result)
			}
			r.unstackNow(r.reload(b.ID), "PR-12669", aHead)
			path := filepath.Join(r.layout.FactoryTaskDir(b.ID), heldFile)
			if err := c.damage(path); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			if c.refused {
				q := r.stack(r.reload(b.ID), r.reload(other.ID))
				if q.State != registry.RequestFailed || !strings.Contains(q.Result, "PR-12670 cannot be stacked") ||
					!strings.Contains(q.Result, heldFile) {
					t.Fatalf("the stack on another task: %s %q, want it refused over the unreadable %s", q.State, q.Result, heldFile)
				}
				if after, _ := os.ReadFile(path); string(after) != string(before) {
					t.Fatalf("%s is %q after the refused stack, want it left as %q", heldFile, after, before)
				}
			}
			r.markNow(a)
			r.tick()
			if !r.reload(b.ID).CodexNever {
				t.Fatal("B, stacked on A once, is not marked after A's mark")
			}
			if evs := r.events(b.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "its stack requests say so") {
				t.Fatalf("codex_never events %+v, want one saying the stack requests link B to A", evs)
			}
			if !slices.ContainsFunc(r.events(b.ID, "alert"), func(ev registry.Event) bool {
				return strings.Contains(ev.Text, heldAlertWords) && strings.Contains(ev.Text, "PR-12669")
			}) {
				t.Fatalf("alerts %+v, want one saying B is marked with the tasks it was stacked on", r.events(b.ID, "alert"))
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Fatalf("%s is %q after the mark, want it left as %q", heldFile, after, before)
			}
		})
	}
}
