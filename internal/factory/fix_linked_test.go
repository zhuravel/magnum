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

// The rows of a published stacked task's fix lane (the review of 8983b56c,
// P3-4): the fix of B's PR holds the code of A, the task B is linked to, so
// A's flagged PR keeps Codex off B's fixer and B's fix rounds at once, before
// the tick marks B, and a flag of A's PR that cannot be read holds them,
// naming A's PR.

var refA9 = PRRef{Repo: "example/shop", Number: 9}

// linkedFix ties task B (key kb) to the rig's PR example/shop#7 and task A
// (key ka) to example/shop#9, B's held.json linking it to A: B was stacked
// on A once. It returns A.
func (r *localFixRig) linkedFix(ka, kb string) registry.Task {
	r.t.Helper()
	a := r.task(ka, registry.TaskPublished, "")
	b := r.task(kb, registry.TaskPublished, "")
	for _, l := range []registry.PRLink{{TaskID: a.ID, Repo: refA9.Repo, Number: refA9.Number}, {TaskID: b.ID, Repo: shopPR.Repo, Number: shopPR.Number}} {
		if err := r.reg.LinkPR(r.ctx, l); err != nil {
			r.t.Fatal(err)
		}
	}
	r.taskFile(b.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": %q, "head": "%s", "at": "2026-11-26T09:00:00Z"}]`, a.ID, ka, headA))
	return a
}

// fixerMayErr is the runtime's last check of the rig's fixer on the work of
// example/shop#7.
func (r *localFixRig) fixerMayErr() error {
	r.t.Helper()
	w, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	role, why := r.e.fixerRoleOf(r.cfg.WatchFor(shopPR.Repo), shopPR.Repo)
	if why != "" {
		r.t.Fatal(why)
	}
	return r.e.fixerMay(r.ctx, w.ID, role)
}

// A's PR flagged, no tick since: `magnum fix` of B's PR is refused naming
// A's PR, and the runtime's last check refuses B's Codex fixer.
func TestALinkedPRsFlagRefusesTheStackedTasksCodexFixerAtOnce(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	codexFixer(&r.deps)
	r.linkedFix("PR-12789", "PR-12790")
	r.fixes.handOver(shopPR)
	r.magnum.flag(refA9, &magnumFlag)
	if _, err := r.e.fixQueue(r.ctx, shopPR); err == nil || !strings.Contains(err.Error(), "fx-fixer runs on Codex, and example/shop#9 is flagged") {
		t.Fatalf("magnum fix of B's PR = %v, want it refused naming A's flagged PR example/shop#9", err)
	}
	err := r.fixerMayErr()
	if _, wait := errors.AsType[*runtime.WaitError](err); err == nil || wait || !strings.Contains(err.Error(), "example/shop#9 is flagged") {
		t.Fatalf("the runtime's check of B's fixer = %v, want it refused naming A's flagged PR", err)
	}
}

// A's PR's flag that cannot be read (B's own reads): `magnum fix` of B's
// PR waits, naming A's PR, and the runtime's last check holds B's Codex
// fixer, naming it too.
func TestALinkedPRsUnreadFlagHoldsTheStackedTasksCodexFixer(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	codexFixer(&r.deps)
	r.linkedFix("PR-12791", "PR-12792")
	r.fixes.handOver(shopPR)
	r.magnum.failFlagsOf(refA9, errors.New("database is locked"))
	if _, err := r.e.fixQueue(r.ctx, shopPR); err == nil || !strings.Contains(err.Error(), "whether Codex flagged example/shop#9 cannot be read") {
		t.Fatalf("magnum fix of B's PR = %v, want it held naming A's PR example/shop#9", err)
	}
	err := r.fixerMayErr()
	if w, ok := errors.AsType[*runtime.WaitError](err); !ok || !strings.Contains(w.What, "whether Codex flagged example/shop#9 cannot be read") {
		t.Fatalf("the runtime's check of B's fixer = %v, want a wait naming A's PR", err)
	}
}

// A's PR flagged once the fix round's wait passed (magnum's real rounds,
// read after its linked check): the round does not start, its event naming
// A's PR, and no round of B's PR runs Codex.
func TestALinkedPRFlaggedBeforeAFixRoundsStartStopsIt(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.linkedFix("PR-12793", "PR-12794")
	_, run := r.fixerAtWork(r.fixes, shopPR)
	var once sync.Once
	r.magnum.mu.Lock()
	r.magnum.onBusy = func() { once.Do(func() { r.magnum.flag(refA9, &magnumFlag) }) }
	r.magnum.mu.Unlock()
	r.heldTurn(run, headB)
	if evs := r.eventsWith("fix.local_round", "does not start"); len(evs) == 0 || !strings.Contains(evs[0].Text, "example/shop#9 is flagged") {
		t.Fatalf("the fix rounds stopped %+v, want one naming A's flagged PR example/shop#9", r.events(0, "fix.local_round"))
	}
	for _, c := range r.review.calls() {
		if cr := codexRoles(r.cfg, c.Roles); len(cr) > 0 {
			t.Fatalf("a fix round of B's PR ran the Codex roles %v after A's PR was flagged", cr)
		}
	}
}

// A's PR's flag that cannot be read holds the fix round at its wait,
// naming A's PR, and none runs.
func TestALinkedPRsUnreadFlagHoldsAFixRound(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.linkedFix("PR-12795", "PR-12796")
	_, run := r.fixerAtWork(r.fixes, shopPR)
	r.magnum.failFlagsOf(refA9, errors.New("database is locked"))
	r.heldTurn(run, headB)
	r.fixTick()
	if n := len(r.review.calls()); n != 0 {
		t.Fatalf("%d fix rounds while A's PR's flag cannot be read", n)
	}
	if evs := r.eventsWith("fix.waits", "the fix's local round waits: whether Codex flagged example/shop#9 cannot be read"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the hold naming A's PR said once", r.events(0, "fix.waits"))
	}
}

// The rows of the fix lane's hold when the links cannot be read (the
// review of f3c5bee6, P3-2): A's held.json does not parse, so linkedRefs
// fails, and the Codex work on B's PR waits, whatever A's PR is.

// linkedUnreadWords are the words of that hold for B's PR.
const linkedUnreadWords = "whether Codex may work on the PRs linked to example/shop#7 cannot be read"

// With A's PR flagged and the flags readable (no tick since), `magnum fix`
// of B's PR is held, and the runtime's last check of B's Codex fixer is a
// wait, both saying the links cannot be read (M8).
func TestTheFixersCheckHoldsWhileTheLinksCannotBeRead(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	codexFixer(&r.deps)
	a := r.linkedFix("PR-12809", "PR-12810")
	r.taskFile(a.ID, heldFile, `[{"on": `)
	r.fixes.handOver(shopPR)
	r.magnum.flag(refA9, &magnumFlag)
	if _, err := r.e.fixQueue(r.ctx, shopPR); err == nil || !strings.Contains(err.Error(), linkedUnreadWords) {
		t.Fatalf("magnum fix of B's PR = %v, want it held while the links cannot be read", err)
	}
	err := r.fixerMayErr()
	if w, ok := errors.AsType[*runtime.WaitError](err); !ok || !strings.Contains(w.What, linkedUnreadWords) {
		t.Fatalf("the runtime's check of B's fixer = %v, want a wait while the links cannot be read", err)
	}
}

// A's held.json that does not parse holds B's fix round at its wait, said
// once, and none runs (M9).
func TestAFixRoundsWaitHoldsWhileTheLinksCannotBeRead(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	a := r.linkedFix("PR-12811", "PR-12812")
	_, run := r.fixerAtWork(r.fixes, shopPR)
	r.taskFile(a.ID, heldFile, `[{"on": `)
	r.heldTurn(run, headB)
	r.fixTick()
	if n := len(r.review.calls()); n != 0 {
		t.Fatalf("%d fix rounds while the links cannot be read", n)
	}
	if evs := r.eventsWith("fix.waits", "the fix's local round waits: "+linkedUnreadWords); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the hold said once", r.events(0, "fix.waits"))
	}
}

// A's held.json that breaks once the round's wait passed (at magnum's real
// rounds' read, with A's PR flagged then too) stops the round at its last
// check, saying the links cannot be read, and no round of B's PR runs Codex
// (M9).
func TestAFixRoundsLastCheckHoldsWhileTheLinksCannotBeRead(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	a := r.linkedFix("PR-12813", "PR-12814")
	_, run := r.fixerAtWork(r.fixes, shopPR)
	var once sync.Once
	r.magnum.mu.Lock()
	r.magnum.onBusy = func() {
		once.Do(func() {
			r.taskFile(a.ID, heldFile, `[{"on": `)
			r.magnum.flag(refA9, &magnumFlag)
		})
	}
	r.magnum.mu.Unlock()
	r.heldTurn(run, headB)
	if evs := r.eventsWith("fix.local_round", "does not start: "+linkedUnreadWords); len(evs) == 0 {
		t.Fatalf("the fix rounds %+v, want one stopped while the links cannot be read", r.events(0, "fix.local_round"))
	}
	for _, c := range r.review.calls() {
		if cr := codexRoles(r.cfg, c.Roles); len(cr) > 0 {
			t.Fatalf("a fix round of B's PR ran the Codex roles %v while the links could not be read", cr)
		}
	}
}
