package factory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// The rows of a linked task's flagged PR (the review of e12e4c74, P1): the
// PRs a task's work is tied to are its own and its linked tasks'
// (taskRefs), so magnum's flag of A's PR refuses Codex to B at once, and
// B's Codex work waits while magnum's flags cannot be read, naming A's PR,
// before any tick marks the two.

// flagHarness is the harness with magnum's registry (the fake m).
func flagHarness(t *testing.T) (*harness, *fakeMagnum) {
	t.Helper()
	m := &fakeMagnum{}
	return newHarness(t, func(d *Deps) { d.Magnum = m }), m
}

// published makes task id published as PR ref of the harness's repository.
func (h *harness) published(id int64, ref PRRef) registry.Task {
	h.t.Helper()
	t := h.reload(id)
	if err := h.reg.LinkPR(h.ctx, registry.PRLink{TaskID: id, Repo: ref.Repo, Number: ref.Number, Branch: t.Branch}); err != nil {
		h.t.Fatal(err)
	}
	if err := h.reg.TransitionTask(h.ctx, id, nil, registry.TaskPublished, func(u *registry.TaskUpdate) {
		u.Set("pr_number", ref.Number)
		u.Set("head_sha", headA)
	}); err != nil {
		h.t.Fatal(err)
	}
	return h.reload(id)
}

// stackedByHand writes task b's stack on task a and both links, as the
// stack request leaves them.
func (h *harness) stackedByHand(b, a registry.Task) {
	h.t.Helper()
	h.taskFile(b.ID, stackFile, fmt.Sprintf(`{"on": %d, "key": %q, "base": "%s", "stacked": "2026-11-26T09:00:00Z"}`, a.ID, a.JiraKey, headA))
	h.taskFile(b.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": %q, "head": "%s", "at": "2026-11-26T09:00:00Z"}]`, a.ID, a.JiraKey, headA))
	h.taskFile(a.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": %q, "head": "", "above": true, "at": "2026-11-26T09:00:00Z"}]`, b.ID, b.JiraKey))
}

// flagAfterCodexPass makes magnum flag PR ref in the next tick, after that
// tick's codexPass and before the tasks' passes (the tick's MySQL check is
// the seam), once.
func flagAfterCodexPass(h *harness, m *fakeMagnum, ref PRRef) {
	done := false
	h.e.d.MySQL = func(context.Context) error {
		if !done {
			done = true
			m.flag(ref, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"})
		}
		return nil
	}
}

// launchedCodex reports whether the harness's runtime ever launched role.
func (h *harness) launched(role string) bool {
	return slices.ContainsFunc(h.rt.launchedRoles(), func(roles []string) bool { return slices.Contains(roles, role) })
}

var refA, refB = PRRef{Repo: "example/shop", Number: 7}, PRRef{Repo: "example/shop", Number: 8}

// While magnum's flags cannot be read, B, stacked on a published A, starts
// no Codex role at its investigation: it waits, naming A's PR, as A's own
// Codex work does.
func TestAStackedTasksCodexWorkWaitsWhileItsLinkedPRsFlagCannotBeRead(t *testing.T) {
	h, m := flagHarness(t)
	a := h.published(h.kindTask("PR-12740", "bug", "ready").ID, refA)
	b := h.kindTask("PR-12741", "bug", "investigate")
	h.stackedByHand(b, a)
	m.flag(refA, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"})
	m.failFlags(errors.New("magnum's registry is a version behind this build"))
	h.startStage(b)
	if len(h.rt.launchedRoles()) != 0 {
		t.Fatalf("launches %v while the flags cannot be read, want none", h.rt.launchedRoles())
	}
	if got := h.reload(b.ID); got.WaitsWho != waitCodexFlag || !strings.Contains(got.WaitsWhat, "example/shop#7") {
		t.Fatalf("B waits %q: %q, want the Codex flag of A's PR example/shop#7", got.WaitsWho, got.WaitsWhat)
	}
}

// The control: with magnum's flags readable at the tick, A's flagged PR
// marks A and B there, and B's investigation runs its Claude fallback.
func TestAStackedTaskWhoseLinkedPRIsFlaggedAtTheTickRunsItsFallback(t *testing.T) {
	h, m := flagHarness(t)
	a := h.published(h.kindTask("PR-12742", "bug", "ready").ID, refA)
	b := h.kindTask("PR-12743", "bug", "investigate")
	h.stackedByHand(b, a)
	m.flag(refA, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"})
	h.startStage(b)
	if !h.reload(a.ID).CodexNever || !h.reload(b.ID).CodexNever {
		t.Fatal("A and B are not both marked after A's PR was flagged")
	}
	if h.launched("fx-cause") || !h.launched("fx-cause-claude") {
		t.Fatalf("launches %v, want the Claude fallback fx-cause-claude alone", h.rt.launchedRoles())
	}
}

// magnum flags A's PR after the tick's codexPass, before B's pass: B's next
// Codex stage agent does not start; B is marked in its pass, and its
// investigation runs the fallback.
func TestALinkedPRFlaggedAfterTheTicksCodexPassStopsTheStackedTasksCodexAgent(t *testing.T) {
	h, m := flagHarness(t)
	a := h.published(h.kindTask("PR-12744", "bug", "ready").ID, refA)
	b := h.kindTask("PR-12745", "bug", "investigate")
	h.stackedByHand(b, a)
	h.tick() // the claim
	h.e.waitBackground()
	flagAfterCodexPass(h, m, refA)
	h.tick()
	if !h.reload(b.ID).CodexNever {
		t.Fatal("B is not marked in its pass after A's PR was flagged")
	}
	if evs := h.events(b.ID, "codex_never"); len(evs) == 0 || !strings.Contains(evs[0].Text, "example/shop#7 is flagged") {
		t.Fatalf("B's codex_never events %+v, want one naming A's flagged PR", evs)
	}
	h.tick()
	if h.launched("fx-cause") || !h.launched("fx-cause-claude") {
		t.Fatalf("launches %v, want no Codex role, and the fallback fx-cause-claude", h.rt.launchedRoles())
	}
}

// The other way round: A at its investigation below a published B whose PR
// magnum flags after the tick's codexPass starts no Codex role either.
func TestAFlaggedPRAboveStopsTheTaskBelowsCodexAgent(t *testing.T) {
	h, m := flagHarness(t)
	a := h.kindTask("PR-12746", "bug", "investigate")
	b := h.published(h.kindTask("PR-12747", "bug", "ready").ID, refB)
	h.stackedByHand(b, a)
	h.tick() // the claim
	h.e.waitBackground()
	flagAfterCodexPass(h, m, refB)
	h.tick()
	h.tick()
	if !h.reload(a.ID).CodexNever {
		t.Fatal("A, below B whose PR was flagged, is not marked")
	}
	if h.launched("fx-cause") || !h.launched("fx-cause-claude") {
		t.Fatalf("launches %v, want no Codex role, and the fallback fx-cause-claude", h.rt.launchedRoles())
	}
}

// magnum flags A's PR between B's local round's choice of roles and its
// start (fakeMagnum's onBusy, at the round's wait): the round with Codex
// roles does not start, and B's rounds after run no Codex role. B is linked
// to A by held.json alone (stacked on it once, unstacked since).
func TestALinkedPRFlaggedBeforeTheStackedTasksLocalRoundStopsItsCodexRoles(t *testing.T) {
	r := newReviewRig(t, result())
	task, _ := r.reviewTask("PR-12748")
	a := r.published(r.kindTask("PR-12749", "bug", "ready").ID, refA)
	r.taskFile(task.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12749", "head": "%s", "at": "2026-11-26T09:00:00Z"}]`, a.ID, headA))
	once := false
	r.magnum.mu.Lock()
	r.magnum.onBusy = func() {
		if !once {
			once = true
			r.magnum.flag(refA, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"})
		}
	}
	r.magnum.mu.Unlock()
	r.run(6, func() bool { return len(r.rv.calls()) > 0 })
	if len(r.rv.calls()) == 0 {
		t.Fatal("no round of B's ran")
	}
	for _, c := range r.rv.calls() {
		if cr := codexRoles(r.cfg, c.Roles); len(cr) > 0 {
			t.Errorf("round %d of B runs the Codex roles %v after A's PR was flagged", c.Round, cr)
		}
	}
	if !r.reload(task.ID).CodexNever {
		t.Fatal("B is not marked after A's PR was flagged")
	}
}

// The rows of the walk (the review of 8983b56c, P1, and P3-3): the PRs a
// task's Codex work is checked against are those of every task the links
// reach, however many links away, as a mark reaches them.

var refZ = PRRef{Repo: "example/shop", Number: 9}

// twoLinks is the review's probe of a task two links from a PR: Z (key kz)
// published with PR refZ; A (ka), stacked on Z once and unstacked since, its
// branch holding Z's code (held.json both ways, no stack.json), waiting on
// you; and B (kb) at its investigation, stacked on A.
func (h *harness) twoLinks(kz, ka, kb string) (z, a, b registry.Task) {
	h.t.Helper()
	z = h.published(h.kindTask(kz, "bug", "ready").ID, refZ)
	a = h.kindTask(ka, "bug", "investigate")
	if err := h.reg.TransitionTask(h.ctx, a.ID, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("head_sha", headC)
		u.Set("waits_who", waitsYou)
		u.Set("waits_what", "your answer")
	}); err != nil {
		h.t.Fatal(err)
	}
	b = h.kindTask(kb, "bug", "investigate")
	h.taskFile(z.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": %q, "head": "%s", "sure": true, "above": true, "at": "2026-11-25T09:00:00Z"}]`,
		a.ID, ka, headC))
	h.taskFile(a.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": %q, "head": "%s", "sure": true, "at": "2026-11-25T09:00:00Z"},
		{"on": %d, "key": %q, "head": "", "above": true, "at": "2026-11-26T09:00:00Z"}]`, z.ID, kz, headA, b.ID, kb))
	h.taskFile(b.ID, stackFile, fmt.Sprintf(`{"on": %d, "key": %q, "base": "%s", "stacked": "2026-11-26T09:00:00Z"}`, a.ID, ka, headC))
	h.taskFile(b.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": %q, "head": "%s", "at": "2026-11-26T09:00:00Z"}]`, a.ID, ka, headC))
	return z, h.reload(a.ID), b
}

// With Z's PR flagged and magnum's flags unreadable, B, two links from Z,
// starts no Codex role and waits, naming Z's PR (the review's first probe).
func TestATaskTwoLinksFromAFlaggedPRWaitsWhileTheFlagsCannotBeRead(t *testing.T) {
	h, m := flagHarness(t)
	_, _, b := h.twoLinks("PR-12764", "PR-12765", "PR-12766")
	m.flag(refZ, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"})
	m.failFlags(errors.New("magnum's registry is a version behind this build"))
	h.startStage(b)
	if len(h.rt.launchedRoles()) != 0 {
		t.Fatalf("launches %v while the flags cannot be read, want none", h.rt.launchedRoles())
	}
	if got := h.reload(b.ID); got.WaitsWho != waitCodexFlag || !strings.Contains(got.WaitsWhat, "example/shop#9") {
		t.Fatalf("B waits %q: %q, want the Codex flag of Z's PR example/shop#9", got.WaitsWho, got.WaitsWhat)
	}
}

// With the flags readable but Z's PR flagged after the tick's codexPass, B,
// two links from Z, starts no Codex role in that tick: its pass marks it,
// naming Z's PR, and its investigation runs the fallback (the review's
// second probe).
func TestATaskTwoLinksFromAPRFlaggedAfterTheTicksCodexPassStartsNoCodexRole(t *testing.T) {
	h, m := flagHarness(t)
	_, _, b := h.twoLinks("PR-12767", "PR-12768", "PR-12769")
	h.tick() // the claim
	h.e.waitBackground()
	flagAfterCodexPass(h, m, refZ)
	h.tick()
	if h.launched("fx-cause") {
		t.Fatalf("launches %v in the tick Z's PR was flagged, want no Codex role", h.rt.launchedRoles())
	}
	if evs := h.events(b.ID, "codex_never"); len(evs) == 0 || !strings.Contains(evs[0].Text, "example/shop#9 is flagged") {
		t.Fatalf("B's codex_never events %+v, want one naming Z's flagged PR", evs)
	}
	h.tick()
	if h.launched("fx-cause") || !h.launched("fx-cause-claude") {
		t.Fatalf("launches %v, want no Codex role, and the fallback fx-cause-claude", h.rt.launchedRoles())
	}
}

// The mirror case: B's PR merged into A's branch (A's link to B sure), then
// C stacked on A; B's PR flagged after the tick's codexPass refuses Codex
// to C, two links from it, at once.
func TestATaskStackedBesideAMergedPRIsRefusedAtOnceOnItsFlag(t *testing.T) {
	h, m := flagHarness(t)
	a := h.published(h.kindTask("PR-12770", "bug", "ready").ID, refA)
	b := h.published(h.kindTask("PR-12771", "bug", "ready").ID, refB)
	c := h.kindTask("PR-12772", "bug", "investigate")
	h.taskFile(b.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12770", "head": "%s", "sure": true, "at": "2026-11-25T09:00:00Z"}]`, a.ID, headA))
	h.taskFile(a.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12771", "head": "%s", "sure": true, "above": true, "at": "2026-11-25T09:00:00Z"},
		{"on": %d, "key": "PR-12772", "head": "", "above": true, "at": "2026-11-26T09:00:00Z"}]`, b.ID, headA, c.ID))
	h.taskFile(c.ID, stackFile, fmt.Sprintf(`{"on": %d, "key": "PR-12770", "base": "%s", "stacked": "2026-11-26T09:00:00Z"}`, a.ID, headA))
	h.taskFile(c.ID, heldFile, fmt.Sprintf(`[{"on": %d, "key": "PR-12770", "head": "%s", "at": "2026-11-26T09:00:00Z"}]`, a.ID, headA))
	h.tick() // the claim
	h.e.waitBackground()
	flagAfterCodexPass(h, m, refB)
	h.tick()
	if h.launched("fx-cause") {
		t.Fatalf("launches %v in the tick B's PR was flagged, want no Codex role", h.rt.launchedRoles())
	}
	if evs := h.events(c.ID, "codex_never"); len(evs) == 0 || !strings.Contains(evs[0].Text, "example/shop#8 is flagged") {
		t.Fatalf("C's codex_never events %+v, want one naming B's flagged PR", evs)
	}
}

// A link only the stack history holds (P3-3): B stacked on A by request, A
// published since, B's held.json and stack.json removed, and magnum's
// flags unreadable: B's Codex work waits, naming A's PR.
func TestALinkOnlyTheStackHistoryHoldsHoldsTheStackedTasksCodexWork(t *testing.T) {
	h, m := flagHarness(t)
	a := h.kindTask("PR-12773", "bug", "ready")
	h.taskFile(a.ID, readyCardFile, `{"revision": 1, "head": "`+headA+`"}`)
	b := h.kindTask("PR-12774", "bug", "investigate")
	if q := h.ask(ReqStack, StackPayload{TaskID: b.ID, On: a.ID, Surface: "screen"}); q.State != registry.RequestDone {
		t.Fatalf("the stack request: %s %q", q.State, q.Result)
	}
	h.published(a.ID, refA)
	for _, name := range []string{heldFile, stackFile} {
		if err := os.Remove(filepath.Join(h.layout.FactoryTaskDir(b.ID), name)); err != nil {
			t.Fatal(err)
		}
	}
	m.failFlags(errors.New("magnum's registry is a version behind this build"))
	role, ok := h.cfg.FactoryRole("fx-cause")
	if !ok || role.AgentKind() != config.KindCodex {
		t.Fatalf("fx-cause is %+v, want a Codex role", role)
	}
	if why, hold := h.e.taskOff(h.ctx, h.reload(b.ID), role); why != "" || !strings.Contains(hold, "example/shop#7") {
		t.Fatalf("taskOff = %q, %q, want B's Codex work held, naming A's PR example/shop#7", why, hold)
	}
}

// A held.json that cannot be read one link away fails the walk, never a
// shorter list: B's Codex work waits, saying the PRs cannot be read.
func TestAWalkThatCannotReadAHeldJSONOnTheWayHoldsCodex(t *testing.T) {
	h, _ := flagHarness(t)
	_, a, b := h.twoLinks("PR-12775", "PR-12776", "PR-12777")
	h.taskFile(a.ID, heldFile, `[{"on": `)
	role, _ := h.cfg.FactoryRole("fx-cause")
	if why, hold := h.e.taskOff(h.ctx, h.reload(b.ID), role); why != "" || !strings.Contains(hold, "whether Codex may work on the PRs of PR-12777 "+
		"cannot be read") || !strings.Contains(hold, "held.json does not parse") {
		t.Fatalf("taskOff = %q, %q, want B's Codex work held while A's held.json cannot be read", why, hold)
	}
}

// A restart while magnum's flags cannot be read (the review of 8983b56c,
// P2): B, stacked on a published A, had its three roles prompted, and
// their runs ended with valid findings before the daemon stopped. The
// first pass after the start rebuilds the run with those ends, and its
// Codex check holds it; once the flags read again, B goes on to its judge,
// its 3 runs verified.
func TestARestartWhileTheFlagsCannotBeReadKeepsTheRebuiltEnds(t *testing.T) {
	h, m := flagHarness(t)
	a := h.published(h.kindTask("PR-12778", "bug", "ready").ID, refA)
	b := h.kindTask("PR-12779", "bug", "investigate")
	h.stackedByHand(b, a)
	h.startStage(b)
	runs := map[string]string{}
	for _, role := range []string{"fx-repro", "fx-cause", "fx-history"} {
		runs[role] = h.lastRun(role)
		h.taskFile(b.ID, findingsFile(role), role+" found it in app/models/campaign.rb:88\n")
		h.rt.endRuns(role)
	}
	m.failFlags(errors.New("magnum's registry is a version behind this build"))
	h.crash()
	h.startStage(b) // the claim of its copy again, then the pass that rebuilds the run
	if got := h.reload(b.ID); got.WaitsWho != waitCodexFlag {
		t.Fatalf("B waits %q: %q after the start, want its Codex check's hold", got.WaitsWho, got.WaitsWhat)
	}
	m.failFlags(nil)
	h.tick()
	h.tick()
	if got := h.reload(b.ID); got.Stage != "judge" {
		t.Fatalf("B %s at %s waits %q, want it at its judge", got.State, got.Stage, got.WaitsWhat)
	}
	for role, run := range runs {
		if !slices.Contains(h.rt.verifies(), verifyCall{RunID: run, OK: true}) {
			t.Errorf("%s's run %s from before the restart was not verified: %+v", role, run, h.rt.verifies())
		}
	}
}

// Row (a) of the walk carried on (P3-1): once magnum's flags read again,
// the tick marks B with Z, its wait on the Codex flag ends, and its
// investigation's roles start, as their fallbacks.
func TestACodexFlagWaitEndsOnceTheFlagsReadAgain(t *testing.T) {
	h, m := flagHarness(t)
	_, _, b := h.twoLinks("PR-12780", "PR-12781", "PR-12782")
	m.flag(refZ, &engine.CodexFlag{Kind: config.KindCodex, By: "magnum"})
	m.failFlags(errors.New("magnum's registry is a version behind this build"))
	h.startStage(b)
	if got := h.reload(b.ID); got.WaitsWho != waitCodexFlag {
		t.Fatalf("B waits %q: %q while the flags cannot be read, want the Codex flag", got.WaitsWho, got.WaitsWhat)
	}
	m.failFlags(nil)
	h.tick()
	h.tick()
	got := h.reload(b.ID)
	if !got.CodexNever {
		t.Fatal("B is not marked once Z's flag reads")
	}
	if got.WaitsWho == waitCodexFlag {
		t.Fatalf("B still waits %q: %q once the flags read again", got.WaitsWho, got.WaitsWhat)
	}
	if h.launched("fx-cause") || !h.launched("fx-cause-claude") {
		t.Fatalf("launches %v, want the roles started, fx-cause as its fallback fx-cause-claude", h.rt.launchedRoles())
	}
}
