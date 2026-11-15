package factory

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
)

// The fixer gets the repository notes too, frozen beside its report when
// its prompt is written (the port of the engine's test of this name; the
// freeze is the runtime's, runtime.FixerStart.Notes, whose test of this
// name reads the frozen copy): every turn's prompt names the repository's
// notes file, a loop's first cycle's start and a next cycle's prompt alike.
func TestTheFixerReadsAFrozenCopyOfTheNotesInParts(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	r.toNextCycle(w, 1, headB)
	want := engine.NotesPath(r.layout, "example", "shop")
	turns := r.rt.fixerTurns()
	if len(turns) != 2 || want == "" {
		t.Fatalf("the fixer's turns %+v, want cycle 1's start and cycle 2's prompt", turns)
	}
	for _, turn := range turns {
		if turn.Notes != want {
			t.Fatalf("cycle %d's turn names the notes %q, want the repository's, %q", turn.Cycle, turn.Notes, want)
		}
	}
}

// You typed into the fixer's pane while its run was in flight, and nothing
// the loop recorded said so (the port of fix_round_test's typed line): the
// settle asks the fixer's transcript (runtime.FixerTyped, which reads a
// claude fixer's) and fix.replied says "the operator typed into the fixer's
// pane during the run"; a run nobody typed into says nothing of it. A run
// you drove that wrote no report, or whose push failed, matters most: its
// fix.failed says so too, and so does the attention it leaves.
func TestSettlementSaysTheOperatorTypedIntoTheFixersPaneDuringTheRun(t *testing.T) {
	const said = "; the operator typed into the fixer's pane during the run"
	for _, typed := range []bool{true, false} {
		t.Run(map[bool]string{true: "typed", false: "not typed"}[typed], func(t *testing.T) {
			r := newSettleRig(t)
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.rt.mu.Lock()
			r.rt.fixer.typed = map[string]bool{run: typed}
			r.rt.mu.Unlock()
			r.report(run, nil)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			evs := r.events(0, "fix.replied")
			if len(evs) != 1 || strings.HasSuffix(evs[0].Text, "the fixer replied in 2 threads"+said) != typed ||
				!strings.Contains(evs[0].Text, "the fixer replied in 2 threads") {
				t.Fatalf("fix.replied %+v, want the typing said %v", evs, typed)
			}
			_ = w
		})
	}
	t.Run("a run that wrote no report", func(t *testing.T) {
		r := newSettleRig(t)
		w, run := r.fixerAtWork(r.fixes, shopPR)
		r.rt.mu.Lock()
		r.rt.fixer.typed = map[string]bool{run: true}
		r.rt.mu.Unlock()
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		evs := r.events(0, "fix.failed")
		if len(evs) != 1 || !strings.Contains(evs[0].Text, "fix run failed: ") || !strings.HasSuffix(evs[0].Text, said) {
			t.Fatalf("fix.failed %+v, want the run's failure, then %q", evs, said)
		}
		if l := r.loop(w.ID); l.Attention == nil || !strings.HasSuffix(l.Attention.Why, said) {
			t.Fatalf("the attention %+v, want it to end %q", l.Attention, said)
		}
	})
	// A run whose push failed names the typing too, as one that wrote no
	// report does (the review of T4a.3a2, its P3-5).
	t.Run("a failed push", func(t *testing.T) {
		r := newSettleRig(t)
		w, run := r.fixerAtWork(r.fixes, shopPR)
		r.rt.mu.Lock()
		r.rt.fixer.typed = map[string]bool{run: true}
		r.rt.mu.Unlock()
		r.failedPushReport(run)
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		evs := r.events(0, "fix.failed")
		if len(evs) != 1 || !strings.Contains(evs[0].Text, "fix run failed: the fixer's push failed: ") || !strings.HasSuffix(evs[0].Text, said) {
			t.Fatalf("fix.failed %+v, want the failed push, then %q", evs, said)
		}
		if l := r.loop(w.ID); l.Attention == nil || !strings.HasSuffix(l.Attention.Why, said) {
			t.Fatalf("the attention %+v, want it to end %q", l.Attention, said)
		}
	})
}
