package factory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
)

// The rows of the engine's stage check (stageMay, the runtime's
// GuardStages; the review of f3c5bee6, P2): a step the runtime takes on its
// own with a stage role on Codex (here a lost pane's recovery, which the
// fake asks it for as the runtime's mayRestart does) asks the stage's own
// check, so a flag since the tick's codexPass refuses it at once and marks
// the task, and a flag that cannot be read holds it.

// A's PR flagged after the tick's codexPass, then B's fx-cause pane lost:
// the observe pass recovers nothing, and B is marked, naming A's PR.
func TestALinkedPRFlaggedAfterTheTicksCodexPassStopsALostCodexPanesRecovery(t *testing.T) {
	h, m := flagHarness(t)
	a := h.published(h.kindTask("PR-12799", "bug", "ready").ID, refA)
	b := h.kindTask("PR-12800", "bug", "investigate")
	h.stackedByHand(b, a)
	h.startStage(b)
	if !h.launched("fx-cause") {
		t.Fatalf("launches %v, want fx-cause on Codex before the flag", h.rt.launchedRoles())
	}
	m.flag(refA, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"}) // no tick since: after its codexPass
	h.rt.losePane(b.ID, "fx-cause")
	h.e.observe(h.ctx)
	if got := h.rt.paneRecoveries(); len(got) != 0 {
		t.Fatalf("lost panes recovered %v after A's PR was flagged, want none", got)
	}
	if !h.reload(b.ID).CodexNever {
		t.Fatal("B is not marked when the runtime would recover its Codex role")
	}
	if evs := h.events(b.ID, "codex_never"); len(evs) == 0 || !strings.Contains(evs[0].Text, "example/shop#7 is flagged") {
		t.Fatalf("B's codex_never events %+v, want one naming A's flagged PR", evs)
	}
}

// With magnum's flags unreadable, B's lost fx-cause pane waits, naming A's
// PR, and is recovered once the flags read clean.
func TestALostCodexPaneWaitsWhileTheLinkedPRsFlagCannotBeRead(t *testing.T) {
	h, m := flagHarness(t)
	a := h.published(h.kindTask("PR-12801", "bug", "ready").ID, refA)
	b := h.kindTask("PR-12802", "bug", "investigate")
	h.stackedByHand(b, a)
	h.startStage(b)
	m.failFlags(errors.New("magnum's registry is a version behind this build"))
	h.rt.losePane(b.ID, "fx-cause")
	h.e.observe(h.ctx)
	if got := h.rt.paneRecoveries(); len(got) != 0 {
		t.Fatalf("lost panes recovered %v while the flags cannot be read, want none", got)
	}
	if w := h.rt.paneWaitWords(); len(w) == 0 || !strings.Contains(w[0], "example/shop#7") {
		t.Fatalf("the recovery's waits %q, want one naming A's PR example/shop#7", w)
	}
	m.failFlags(nil)
	h.e.observe(h.ctx)
	if got := h.rt.paneRecoveries(); !slices.Equal(got, []string{"PR-12802/fx-cause"}) {
		t.Fatalf("lost panes recovered %v once the flags read clean, want B's fx-cause", got)
	}
	if h.reload(b.ID).CodexNever {
		t.Fatal("B is marked, though no PR its work is tied to is flagged")
	}
}

// A task with no stack whose own PR is flagged after the tick's codexPass
// gets no Codex recovery of its lost pane, and is marked.
func TestATasksOwnPRFlaggedAfterTheTicksCodexPassStopsALostCodexPanesRecovery(t *testing.T) {
	h, m := flagHarness(t)
	task := h.kindTask("PR-12803", "bug", "investigate")
	if err := h.reg.LinkPR(h.ctx, registry.PRLink{TaskID: task.ID, Repo: refZ.Repo, Number: refZ.Number, Branch: task.Branch}); err != nil {
		t.Fatal(err)
	}
	h.startStage(task)
	m.flag(refZ, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"})
	h.rt.losePane(task.ID, "fx-cause")
	h.e.observe(h.ctx)
	if got := h.rt.paneRecoveries(); len(got) != 0 {
		t.Fatalf("lost panes recovered %v after the task's PR was flagged, want none", got)
	}
	if !h.reload(task.ID).CodexNever {
		t.Fatal("the task is not marked when the runtime would recover its Codex role")
	}
}

// markAfterCodexPass marks task id never for Codex in the registry alone
// in the next tick, after that tick's codexPass and its markStacked (the
// tick's MySQL check is the seam), as a markHolders that failed leaves it,
// once.
func markAfterCodexPass(h *harness, id int64) {
	done := false
	h.e.d.MySQL = func(context.Context) error {
		if !done {
			done = true
			if err := h.reg.TransitionTask(h.ctx, id, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
				h.t.Error(err)
			}
		}
		return nil
	}
}

// waitingOnYou moves task id to NEEDS YOU at head, so no pass of it runs.
func (h *harness) waitingOnYou(id int64, head string) {
	h.t.Helper()
	if err := h.reg.TransitionTask(h.ctx, id, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("head_sha", head)
		u.Set("waits_who", waitsYou)
		u.Set("waits_what", "your answer")
	}); err != nil {
		h.t.Fatal(err)
	}
}

// The linked mark (the review of f3c5bee6, P3-1): Z, with no PR, marked
// after the tick's markStacked; A, stacked on Z once, holding its code; B
// stacked on A. In that tick B starts no Codex role and is marked, naming
// Z: the walk reaches Z's mark, not only the PRs.
func TestATaskTwoLinksFromAMarkedTaskWithNoPRStartsNoCodexRole(t *testing.T) {
	h, _ := flagHarness(t)
	z := h.kindTask("PR-12806", "bug", "ready")
	h.waitingOnYou(z.ID, headA)
	a := h.kindTask("PR-12807", "bug", "investigate")
	h.waitingOnYou(a.ID, headC)
	b := h.kindTask("PR-12808", "bug", "investigate")
	h.taskFile(z.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12807", "head": "%s", "sure": true, "above": true, "at": "2026-11-25T09:00:00Z"}]`,
		a.ID, headC))
	h.taskFile(a.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12806", "head": "%s", "sure": true, "at": "2026-11-25T09:00:00Z"},
		{"on": %d, "key": "PR-12808", "head": "", "above": true, "at": "2026-11-26T09:00:00Z"}]`, z.ID, headA, b.ID))
	h.taskFile(b.ID, stackFile, fmt.Sprintf(`{"on": %d, "key": "PR-12807", "base": "%s", "stacked": "2026-11-26T09:00:00Z"}`, a.ID, headC))
	h.taskFile(b.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12807", "head": "%s", "at": "2026-11-26T09:00:00Z"}]`, a.ID, headC))
	h.tick() // the claim
	h.e.waitBackground()
	markAfterCodexPass(h, z.ID)
	h.tick()
	if h.launched("fx-cause") {
		t.Fatalf("launches %v in the tick Z was marked, want no Codex role", h.rt.launchedRoles())
	}
	if !h.reload(b.ID).CodexNever {
		t.Fatal("B is not marked in the tick Z, two links away, was marked")
	}
	if evs := h.events(b.ID, "codex_never"); len(evs) == 0 || !strings.Contains(evs[0].Text, "PR-12806, a task a stack links PR-12808 to, is marked "+
		"never for Codex") {
		t.Fatalf("B's codex_never events %+v, want one naming Z's mark", evs)
	}
}

// The stage check's clear ends its own wait alone (the review of f3c5bee6,
// P3-3): a task that waits on a paused role or on you in its pane passes
// the check, and its wait stays.
func TestTheStageChecksClearEndsOnlyItsOwnWait(t *testing.T) {
	for _, w := range []struct{ who, what string }{
		{waitUsage, "usage: codex limit until 16:00"},
		{waitAgent, "you're in a pane of factory1; the local review waits until you leave it"},
	} {
		t.Run(w.who, func(t *testing.T) {
			h, _ := flagHarness(t)
			task := h.kindTask("PR-12815", "bug", "investigate")
			if err := h.reg.TransitionTask(h.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) {
				u.Set("waits_who", w.who)
				u.Set("waits_what", w.what)
			}); err != nil {
				t.Fatal(err)
			}
			cause, ok := h.cfg.FactoryRole("fx-cause")
			if !ok {
				t.Fatal("no fx-cause role")
			}
			cur := h.reload(task.ID)
			if stop, err := h.e.stageCodexOff(h.ctx, &cur, &agentsRun{roles: []*stageRole{{role: cause, runAs: cause}}}); stop || err != nil {
				t.Fatalf("the check = %v, %v, want it to let the pass go on", stop, err)
			}
			if got := h.reload(task.ID); got.WaitsWho != w.who || got.WaitsWhat != w.what {
				t.Fatalf("the task waits %q: %q after the check, want its wait %q kept", got.WaitsWho, got.WaitsWhat, w.who)
			}
		})
	}
}

// The words of a walk that cannot be read (the review of f3c5bee6, P3-4):
// a held.json on the way names its task by key and its file and says that
// moving it aside lifts the hold; a registry failure keeps its source; and
// the file's alert says what it holds until it is right or moved aside.
func TestTheWordsOfAWalkThatCannotBeRead(t *testing.T) {
	h, _ := flagHarness(t)
	_, a, b := h.twoLinks("PR-12816", "PR-12817", "PR-12818")
	h.taskFile(a.ID, heldFile, `[{"on": `)
	role, _ := h.cfg.FactoryRole("fx-cause")
	_, hold := h.e.taskOff(h.ctx, h.reload(b.ID), role)
	for _, want := range []string{"whether Codex may work on the PRs of PR-12818 cannot be read: PR-12817's held.json cannot be read (",
		"its Codex work waits until that file is right, or moved aside"} {
		if !strings.Contains(hold, want) {
			t.Fatalf("the hold %q, want %q in it", hold, want)
		}
	}
	if got := refsUnread(h.reload(b.ID), errors.New("database is locked")); !strings.Contains(got, "(the factory's registry: database is locked)") {
		t.Fatalf("a registry failure's words %q, want its source named", got)
	}
	h.tick()
	alerts := h.events(a.ID, "alert")
	if !slices.ContainsFunc(alerts, func(ev registry.Event) bool {
		return strings.Contains(ev.Text, "until the file is right or moved aside, the Codex work of PR-12817 and of every task the stacks' links "+
			"reach through it waits: the whole pass of a stage that runs a Codex role waits, its Claude roles too")
	}) {
		t.Fatalf("A's alerts %+v, want one saying what its held.json holds", alerts)
	}
}

// A Codex role's recovery in a run rebuilt after a restart (RecoverLost)
// that the stage check refuses marks the task while the run is built (A's
// PR flagged after the tick's codexPass): the run built with B's Codex
// roles is not kept, so the next pass rebuilds it with the mark, quits B's
// Codex sessions, and sends fx-cause nothing.
func TestARecoveryThatMarksTheTaskWhileItsRunIsRebuiltDropsTheRun(t *testing.T) {
	h, m := flagHarness(t)
	a := h.published(h.kindTask("PR-12804", "bug", "ready").ID, refA)
	b := h.kindTask("PR-12805", "bug", "investigate")
	h.stackedByHand(b, a)
	h.startStage(b)
	h.rt.abandonRun(h.lastRun("fx-cause"), runtime.RecoveryPrefix+"its turn hung")
	prompts := len(h.rt.promptsTo("fx-cause"))
	h.restart()
	h.tick() // the claim of its copy again
	h.e.waitBackground()
	flagAfterCodexPass(h, m, refA)
	h.tick() // the pass: the rebuild's recovery of fx-cause asks the stage check
	if !h.reload(b.ID).CodexNever {
		t.Fatal("B is not marked when the rebuilt run's recovery of fx-cause was refused")
	}
	if got := h.rt.recoveries(); len(got) != 0 {
		t.Fatalf("RecoverLost recovered %v after A's PR was flagged, want none", got)
	}
	h.tick()
	h.tick()
	if n := len(h.rt.promptsTo("fx-cause")); n != prompts {
		t.Fatalf("fx-cause got %d prompts after B's mark, want none", n-prompts)
	}
	if !slices.Contains(h.rt.codexQuits(), b.ID) {
		t.Fatalf("Codex quits %v, want B's Codex sessions quit by the run rebuilt with the mark", h.rt.codexQuits())
	}
}
