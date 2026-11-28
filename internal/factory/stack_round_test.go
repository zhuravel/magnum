package factory

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// The rows of a local round's linked check, one layer at a time (the review
// of 8983b56c, P3-2): the round's wait (reviewWait: taskRoundOff) and its
// last check right before its panes start (launchRound) each read the PRs
// of every task the round's task is linked to, and each holds a round with
// a Codex role while those cannot be read.

// linkedRound is review task B (key kb) at its local review, linked by its
// held.json to A (key ka), published with PR refA (#7): stacked on it once.
func (r *reviewRig) linkedRound(ka, kb string) (a, b registry.Task) {
	r.t.Helper()
	b, _ = r.reviewTask(kb)
	a = r.published(r.kindTask(ka, "bug", "ready").ID, refA)
	r.taskFile(b.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": %q, "head": "%s", "at": "2026-11-26T09:00:00Z"}]`, a.ID, ka, headA))
	return a, b
}

// roundsWithCodex are B's rounds that ran a Codex role.
func (r *reviewRig) roundsWithCodex() []string {
	var out []string
	for _, c := range r.rv.calls() {
		if cr := codexRoles(r.cfg, c.Roles); len(cr) > 0 {
			out = append(out, fmt.Sprintf("round %d: %v", c.Round, cr))
		}
	}
	return out
}

// notStarted are task id's events of a round its last check stopped.
func (r *reviewRig) notStarted(id int64) []registry.Event {
	var out []registry.Event
	for _, ev := range r.events(id, "review") {
		if ev.Phase == registry.PhaseFail && strings.Contains(ev.Text, "does not start") {
			out = append(out, ev)
		}
	}
	return out
}

// onReviewHerdr runs f once at the first ask of magnum's review session,
// the last of a round's waits (reviewHerdrDown): after the wait's linked
// check, before the round's last check.
func (r *reviewRig) onReviewHerdr(f func()) {
	var once sync.Once
	r.e.d.ReviewHerdrUp = func(context.Context) error {
		once.Do(f)
		return nil
	}
}

// A's PR flagged after the wait's check (M5): the round's last check
// refuses it, its event naming A's PR, and no round of B's runs Codex.
func TestALinkedPRFlaggedAfterTheRoundsWaitStopsItAtItsStart(t *testing.T) {
	r := newReviewRig(t, result())
	_, b := r.linkedRound("PR-12783", "PR-12784")
	r.onReviewHerdr(func() { r.magnum.flag(refA, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"}) })
	r.run(4, func() bool { return len(r.notStarted(b.ID)) > 0 })
	if evs := r.notStarted(b.ID); len(evs) == 0 || !strings.Contains(evs[0].Text, "example/shop#7 is flagged") {
		t.Fatalf("B's stopped rounds %+v, want one naming A's flagged PR example/shop#7", evs)
	}
	if rs := r.roundsWithCodex(); len(rs) > 0 {
		t.Fatalf("B's rounds ran Codex roles after A's PR was flagged: %v", rs)
	}
}

// A's PR flagged inside the round's wait, before its linked check (M4):
// the wait holds the round, its words naming A's PR.
func TestALinkedPRFlaggedBeforeTheRoundsCheckHoldsItsWaitNamingThePR(t *testing.T) {
	r := newReviewRig(t, result())
	_, b := r.linkedRound("PR-12785", "PR-12786")
	var once sync.Once
	fired := false
	r.magnum.mu.Lock()
	r.magnum.onBusy = func() { // magnum's real rounds, read before the wait's linked check
		once.Do(func() {
			fired = true
			r.magnum.flag(refA, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"})
		})
	}
	r.magnum.mu.Unlock()
	r.run(4, func() bool { return fired })
	if !fired {
		t.Fatal("B's round never reached its wait")
	}
	if got := r.reload(b.ID); got.WaitsWho != waitReview || !strings.Contains(got.WaitsWhat, "the local review's round waits: codex-judge runs "+
		"on Codex, and example/shop#7 is flagged") {
		t.Fatalf("B waits %q: %q, want its round held at its wait, naming A's PR example/shop#7", got.WaitsWho, got.WaitsWhat)
	}
	if len(r.rv.calls()) > 0 || len(r.notStarted(b.ID)) > 0 {
		t.Fatalf("B's round went past its wait: rounds %d, stopped %+v", len(r.rv.calls()), r.notStarted(b.ID))
	}
}

// A taskRefs that fails (B's held.json does not parse) holds a round with
// Codex roles at its wait (M11), saying why, and none runs (M11b).
func TestARoundsWaitHoldsCodexWhileItsLinkedPRsCannotBeRead(t *testing.T) {
	r := newReviewRig(t, result())
	task, _ := r.reviewTask("PR-12787")
	r.taskFile(task.ID, heldFile, `[{"on": `)
	r.run(4, nil)
	if got := r.reload(task.ID); got.WaitsWho != waitReview || !strings.Contains(got.WaitsWhat, "whether Codex may work on the PRs of PR-12787 "+
		"cannot be read") {
		t.Fatalf("B waits %q: %q, want its round held while its PRs cannot be read", got.WaitsWho, got.WaitsWhat)
	}
	if rs := r.roundsWithCodex(); len(rs) > 0 || len(r.notStarted(task.ID)) > 0 {
		t.Fatalf("B's round went past its wait: Codex rounds %v, stopped %+v", rs, r.notStarted(task.ID))
	}
}

// A taskRefs that fails only after the wait's check (B's held.json breaks
// at the review session's ask) holds the round at its last check: it does
// not start, saying why, and none runs Codex.
func TestARoundsLastCheckHoldsCodexWhileItsLinkedPRsCannotBeRead(t *testing.T) {
	r := newReviewRig(t, result())
	task, _ := r.reviewTask("PR-12788")
	r.onReviewHerdr(func() { r.taskFile(task.ID, heldFile, `[{"on": `) })
	r.run(4, func() bool { return len(r.notStarted(task.ID)) > 0 })
	if evs := r.notStarted(task.ID); len(evs) == 0 || !strings.Contains(evs[0].Text, "whether Codex may work on the PRs of PR-12788 cannot be read") {
		t.Fatalf("B's stopped rounds %+v, want one held while its PRs cannot be read", evs)
	}
	if rs := r.roundsWithCodex(); len(rs) > 0 {
		t.Fatalf("B's rounds ran Codex roles while its PRs could not be read: %v", rs)
	}
}
