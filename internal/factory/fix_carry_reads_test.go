package factory

import (
	"testing"

	"github.com/zhuravel/magnum/internal/factory/runtime"
)

// views counts the reads of the PR's head on GitHub so far.
func (r *carryRig) views() int {
	r.gh.mu.Lock()
	defer r.gh.mu.Unlock()
	return r.gh.views
}

// A held cycle's push prompt that waits (the fixer kind's pause, as a
// drain or your pause would hold it) reads GitHub's head once when the
// cycle comes to the push and once more when the hold lifts, as the prompt
// is about to go out, never on each tick in between (P3-5 of the carry's
// review). Mutant: a read on every tick while the prompt waits.
func TestAPushPromptThatWaitsReadsGitHubsHeadOnceAWait(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	_, run := r.start()
	r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	before := r.views()
	r.localFixRig.heldTurn(run, headB) // the round, then the push step, which the pause holds
	waited := r.views()
	if waited != before+2 {
		t.Fatalf("%d reads of GitHub's head at the held turn's end and the push step, want one each", waited-before)
	}
	for range 5 {
		r.fixTick()
	}
	if n := r.views(); n != waited {
		t.Fatalf("%d reads of GitHub's head in the 10 ticks the push prompt waited, want none after the one at the push step", n-waited)
	}
	if conts := r.continues(); len(conts) != 0 {
		t.Fatalf("the cycle's later turns %q during the pause, want none", conts)
	}
	r.rt.setPaused("claude", nil)
	r.fixTick()
	if n := r.views(); n != waited+1 {
		t.Fatalf("%d reads of GitHub's head as the pause lifted, want one", n-waited)
	}
	if conts := r.continues(); len(conts) != 1 {
		t.Fatalf("the cycle's later turns %q after the pause, want the push turn", conts)
	}
}
