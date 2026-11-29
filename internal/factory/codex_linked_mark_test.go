package factory

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
)

// The rows of a linked task's mark outside the stage (the GO review of
// b4a918ce, P3-1), in the review's probe shape: Z, with no PR, is marked
// never for Codex in the registry alone, after the tick's codexPass and its
// markStacked; A holds Z's code (its held.json links Z); B is linked to A
// (B's held.json). So no mark has reached A or B yet, and only the walk's
// marks (markedRoundOff, fixerOff) keep Codex off B's work: the local
// round's wait (taskRoundOff) and its last check (review.go), and for a
// published B its fixer (fixerOff, fixerMay) and its fix round's wait and
// last check (linkedRoundOff).

// markAlone marks task id never for Codex in the registry alone, as a
// markHolders that failed leaves it.
func (h *harness) markAlone(id int64) {
	if err := h.reg.TransitionTask(h.ctx, id, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		h.t.Error(err)
	}
}

// linksZ writes A's held.json linking Z (key kz): A holds Z's code.
func (h *harness) linksZ(a, z registry.Task, kz string) {
	h.taskFile(a.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": %q, "head": "%s", "sure": true, "at": "2026-11-25T09:00:00Z"}]`, z.ID, kz, headC))
}

// markedWords are the words of B's work held by Z's mark two links away.
func markedWords(kz, of string) string {
	return kz + ", a task a stack links " + of + " to, is marked never for Codex"
}

// B's local round with a Codex role, Z marked inside its wait, before the
// wait's linked check (magnum's real rounds are read first): the wait
// holds the round, naming Z, and no round runs.
func TestAMarkTwoLinksAwayHoldsTheLocalRoundAtItsWait(t *testing.T) {
	r := newReviewRig(t, result())
	a, b := r.linkedRound("PR-12981", "PR-12982")
	z := r.kindTask("PR-12980", "bug", "ready")
	r.waitingOnYou(z.ID, headC)
	r.linksZ(a, z, "PR-12980")
	var once sync.Once
	fired := false
	r.magnum.mu.Lock()
	r.magnum.onBusy = func() { once.Do(func() { fired = true; r.markAlone(z.ID) }) }
	r.magnum.mu.Unlock()
	r.run(4, func() bool { return fired })
	if !fired {
		t.Fatal("B's round never reached its wait")
	}
	if got := r.reload(b.ID); got.WaitsWho != waitReview || !strings.Contains(got.WaitsWhat, "the local review's round waits: the round runs "+
		"Codex, and "+markedWords("PR-12980", "PR-12982")) {
		t.Fatalf("B waits %q: %q, want its round held at its wait, naming Z's mark", got.WaitsWho, got.WaitsWhat)
	}
	if len(r.rv.calls()) > 0 || len(r.notStarted(b.ID)) > 0 {
		t.Fatalf("B's round went past its wait: rounds %d, stopped %+v", len(r.rv.calls()), r.notStarted(b.ID))
	}
}

// Z marked after the wait's check, at the ask of magnum's review session:
// the round's last check stops it, naming Z, and no round of B's runs
// Codex.
func TestAMarkTwoLinksAwayStopsTheLocalRoundAtItsLastCheck(t *testing.T) {
	r := newReviewRig(t, result())
	a, b := r.linkedRound("PR-12984", "PR-12985")
	z := r.kindTask("PR-12983", "bug", "ready")
	r.waitingOnYou(z.ID, headC)
	r.linksZ(a, z, "PR-12983")
	r.onReviewHerdr(func() { r.markAlone(z.ID) })
	r.run(4, func() bool { return len(r.notStarted(b.ID)) > 0 })
	if evs := r.notStarted(b.ID); len(evs) == 0 || !strings.Contains(evs[0].Text, markedWords("PR-12983", "PR-12985")) {
		t.Fatalf("B's stopped rounds %+v, want one naming Z's mark", evs)
	}
	if rs := r.roundsWithCodex(); len(rs) > 0 {
		t.Fatalf("B's rounds ran Codex roles after Z was marked: %v", rs)
	}
}

// linkedFixZ is the fix rig's B (example/shop#7, key kb) linked to A
// (example/shop#9, key ka), A to Z (key kz, no PR): Z is an active task, so
// the tick checks MySQL (the seam after its codexPass), its stage idle.
func (r *localFixRig) linkedFixZ(kz, ka, kb string) registry.Task {
	r.t.Helper()
	a := r.linkedFix(ka, kb)
	z := r.task(kz, registry.TaskActive, "investigate")
	for typ := range r.e.runners {
		r.e.runners[typ] = idleStage
	}
	r.linksZ(a, z, kz)
	return z
}

// Z marked, no tick since: `magnum fix` of B's PR is refused naming Z, and
// the runtime's last check refuses B's Codex fixer.
func TestAMarkTwoLinksAwayRefusesTheStackedTasksCodexFixer(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	codexFixer(&r.deps)
	z := r.linkedFixZ("PR-12986", "PR-12987", "PR-12988")
	r.fixes.handOver(shopPR)
	r.markAlone(z.ID)
	want := "fx-fixer runs on Codex, and " + markedWords("PR-12986", "example/shop#7")
	if _, err := r.e.fixQueue(r.ctx, shopPR); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("magnum fix of B's PR = %v, want it refused naming Z's mark", err)
	}
	err := r.fixerMayErr()
	if _, wait := errors.AsType[*runtime.WaitError](err); err == nil || wait || !strings.Contains(err.Error(), markedWords("PR-12986", "example/shop#7")) {
		t.Fatalf("the runtime's check of B's fixer = %v, want it refused naming Z's mark", err)
	}
}

// Z marked in the tick B's fix round would start, after that tick's
// codexPass: the round waits at its wait, naming Z, and none runs Codex.
func TestAMarkTwoLinksAwayHoldsAFixRoundAtItsWait(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	z := r.linkedFixZ("PR-12989", "PR-12990", "PR-12991")
	_, run := r.fixerAtWork(r.fixes, shopPR)
	markAfterCodexPass(r.harness, z.ID)
	r.heldTurn(run, headB)
	if evs := r.eventsWith("fix.waits", "the fix's local round waits: the round runs Codex, and "+markedWords("PR-12989", "example/shop#7")); len(evs) == 0 {
		t.Fatalf("fix.waits %+v, want the round held at its wait, naming Z's mark", r.events(0, "fix.waits"))
	}
	for _, c := range r.review.calls() {
		if cr := codexRoles(r.cfg, c.Roles); len(cr) > 0 {
			t.Fatalf("a fix round of B's PR ran the Codex roles %v after Z was marked", cr)
		}
	}
}

// Z marked once the fix round's wait passed (magnum's real rounds, read
// after its linked check): the round's last check stops it, naming Z, and
// no round of B's PR runs Codex.
func TestAMarkTwoLinksAwayStopsAFixRoundAtItsLastCheck(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	z := r.linkedFixZ("PR-12992", "PR-12993", "PR-12994")
	_, run := r.fixerAtWork(r.fixes, shopPR)
	var once sync.Once
	r.magnum.mu.Lock()
	r.magnum.onBusy = func() { once.Do(func() { r.markAlone(z.ID) }) }
	r.magnum.mu.Unlock()
	r.heldTurn(run, headB)
	if evs := r.eventsWith("fix.local_round", "does not start: the round runs Codex, and "+markedWords("PR-12992", "example/shop#7")); len(evs) == 0 {
		t.Fatalf("the fix rounds %+v, want one stopped at its last check, naming Z's mark", r.events(0, "fix.local_round"))
	}
	for _, c := range r.review.calls() {
		if cr := codexRoles(r.cfg, c.Roles); len(cr) > 0 {
			t.Fatalf("a fix round of B's PR ran the Codex roles %v after Z was marked", cr)
		}
	}
}
