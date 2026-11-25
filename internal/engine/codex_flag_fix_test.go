package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// The factory asks magnum to flag a PR whose agent of the PR's work Codex
// refused (DECISIONS "The factory never runs Codex on a PR magnum
// flagged"): the request names the refused kind, role, run and the head it
// worked on, and the flag records them, with the fallback judge of that
// kind, in place of the PR's head and a flag set by hand; the CLI's flag
// (no role, no run) keeps the PR's head.
func TestTheFactorysFlagRequestRecordsTheRefusedRoleRunAndHead(t *testing.T) {
	h := fallbackHarness(t)
	h.reviewedPR(2, "b1")
	id := h.enqueue(ReqCodexFlag, CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, By: "the factory",
		Reason: "Codex refused round 1 of the factory's local review of the fix", Kind: "codex", Role: "codex-judge", Run: "r-local-1",
		Head: "c3c3c3c"})
	h.handle()
	r := h.request(id)
	if r.State != store.RequestDone {
		t.Fatalf("the factory's flag request = %s: %s", r.State, store.Deref(r.Result))
	}
	f, ok := h.flagOf(2)
	if !ok || f.Kind != "codex" || f.Role != "codex-judge" || f.Run != "r-local-1" || f.Head != "c3c3c3c" || f.By != "the factory" ||
		f.Fallback != "claude-judge" {
		t.Fatalf("flag = %+v, %v; want the factory's refusal of codex-judge's run r-local-1 at c3c3c3c, judged by claude-judge from now on", f, ok)
	}
	if s := f.Sentence("talkable/talkable#2"); !strings.Contains(s, "(codex-judge, run r-local-1, head c3c3c3c)") {
		t.Errorf("the flag's sentence %q names no role, run and head", s)
	}

	// The CLI's flag keeps the PR's head and names no role (TestCodexFlagSetAndClear).
	g := fallbackHarness(t)
	g.reviewedPR(2, "b1")
	g.setFlag(2, "")
	if f, ok := g.flagOf(2); !ok || f.Head != "b1" || f.Role != "" || f.Run != "" || f.Kind != "codex" {
		t.Fatalf("the CLI's flag = %+v, %v; want Codex's at the PR's head, no role or run", f, ok)
	}
}

// codexFixRole makes h's fix role run on Codex (a configuration the live
// one is not: claude-fix), for the engine's starts of a fix role.
func codexFixRole(h *harness) { h.fixRole().Kind = "codex" }

// The engine's own fix starts no fix role of the kind a PR's Codex flag
// names (CF8 of the codexflag brief): `magnum fix` on a flagged PR whose fix
// role runs on Codex is refused, naming the flag, and no fixer starts; the
// same PR's fix with a Claude fix role starts as before.
func TestTheEnginesFixRefusesAFlaggedKindsFixRole(t *testing.T) {
	h, hgit := fixHarness(t, codexFixRole)
	pr := fixablePR(h, "zhuravel", map[string]int{"P2": 1})
	if err := h.e.setCodexFlag(h.ctx, pr.ID, CodexFlag{Kind: "codex", At: h.clock.Now(), By: "round 1", Fallback: "claude-judge"}); err != nil {
		t.Fatal(err)
	}
	// A fixer that ends its turn at once, so a fix that wrongly starts ends.
	fixer(h, hgit, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixReplied, "none") })
	id := h.fix(FixPayload{})
	h.handle()
	r := h.request(id)
	if r.State != store.RequestFailed || !strings.Contains(store.Deref(r.Result), "claude-fix runs on Codex, and the PR is flagged (Codex flagged") ||
		!strings.Contains(store.Deref(r.Result), "`magnum codex-flag clear talkable/talkable#2` lifts the flag") {
		t.Fatalf("magnum fix on a flagged PR = %s %q, want it refused naming the flag", r.State, store.Deref(r.Result))
	}
	if h.ag.count("submit:") != 0 {
		t.Fatal("a Codex fixer started on a flagged PR")
	}
	// The fixer's start itself refuses it, whatever asked for it.
	job := &fixJob{repo: store.Repo{Owner: "talkable", Name: "talkable"}, pr: pr, role: *h.fixRole()}
	if err := h.e.fixStart(h.ctx, job); err == nil || !strings.Contains(err.Error(), "claude-fix runs on Codex") {
		t.Fatalf("fixStart of a Codex fixer on a flagged PR = %v, want it refused", err)
	}
	if h.ag.count("submit:") != 0 {
		t.Fatal("fixStart started a Codex fixer on a flagged PR")
	}

	g, git := fixHarness(t) // claude-fix on Claude: the flag is Codex's
	pr = fixablePR(g, "zhuravel", map[string]int{"P2": 1})
	if err := g.e.setCodexFlag(g.ctx, pr.ID, CodexFlag{Kind: "codex", At: g.clock.Now(), By: "round 1", Fallback: "claude-judge"}); err != nil {
		t.Fatal(err)
	}
	fixer(g, git, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixReplied, "none") })
	id = g.fix(FixPayload{})
	g.handle()
	if res := g.wantDone(id); !strings.Contains(res, "fixing talkable/talkable#2") {
		t.Fatalf("a Claude fixer on a Codex-flagged PR = %q, want the loop started", res)
	}
}

// The staging resolution's agent is the watch's fix role: one of the kind
// a PR's Codex flag names never starts on that PR (CF8), naming the flag,
// while the same role starts on a PR without a flag.
func TestTheStagingResolutionRefusesAFlaggedKindsFixRole(t *testing.T) {
	h := newHarness(t, codexFixRole)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1", author: "zhuravel"}, prSpec{n: 3, head: "b2", author: "zhuravel"})
	h.tick()
	if err := h.e.setCodexFlag(h.ctx, h.pr(2).ID, CodexFlag{Kind: "codex", At: h.clock.Now(), By: "round 1"}); err != nil {
		t.Fatal(err)
	}
	_, err := h.e.resolveRole(h.ctx, "talkable/talkable", 2, 10*time.Minute)
	if err == nil || !strings.Contains(err.Error(), "its agent does not start: talkable/talkable#2: claude-fix runs on Codex, and the PR is flagged") {
		t.Fatalf("the resolver's role on a flagged PR = %v, want it refused naming the flag", err)
	}
	if role, err := h.e.resolveRole(h.ctx, "talkable/talkable", 3, 10*time.Minute); err != nil || role.AgentKind() != "codex" {
		t.Fatalf("the resolver's role on a PR without a flag = %+v, %v, want the fix role", role, err)
	}
}

// The factory asks magnum to flag the PR a task marked never for Codex
// publishes, at the publish, with no refused role (DECISIONS "The factory
// never runs Codex on a PR magnum flagged"): a request for a PR the poll
// has not recorded yet fails, magnum not knowing the PR (the factory sends
// it again once magnum's registry has it); the first round of a new PR
// waits the push quiet period from the poll that recorded it, so the
// request sent again inside it flags the PR before that round, which runs
// no Codex role and has claude-judge as judge. The flag's event says the
// factory asked, never that it was set by hand.
func TestAFlagTheFactoryAsksInANewPRsQuietPeriodKeepsItsFirstRoundOffCodex(t *testing.T) {
	h := fallbackHarness(t)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick() // first sync: #1 baseline
	p := CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, By: "the factory", Kind: "codex", Head: "b1",
		Reason: "the factory's task 11 is marked never for Codex: Codex refused its work as a cybersecurity risk"}
	id := h.enqueue(ReqCodexFlag, p)
	h.handle()
	if r := h.request(id); r.State != store.RequestFailed || !strings.Contains(store.Deref(r.Result), "talkable/talkable#2 is not in the registry") {
		t.Fatalf("the factory's request before the poll recorded the PR = %s: %s; want magnum not knowing it", r.State, store.Deref(r.Result))
	}
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"})
	h.tick() // the poll records #2: its first round waits the push quiet period
	h.wantState(2, store.PRQueued)
	reqWantRounds(t, h, 0)

	h.advance(time.Minute) // the factory's next tick, inside the quiet period
	id = h.enqueue(ReqCodexFlag, p)
	h.handle()
	if r := h.request(id); r.State != store.RequestDone {
		t.Fatalf("the factory's request sent again = %s: %s", r.State, store.Deref(r.Result))
	}
	if f, ok := h.flagOf(2); !ok || f.By != "the factory" || f.Role != "" || f.Head != "b1" || f.Fallback != "claude-judge" {
		t.Fatalf("flag = %+v, %v; want the factory's at b1, judged by claude-judge", f, ok)
	}
	evs := h.events("pr.codex_flagged")
	if len(evs) != 1 || !strings.HasPrefix(evs[0].Message, "flagged talkable/talkable#2 as the factory asked: the factory's task 11") {
		t.Fatalf("pr.codex_flagged events %+v, want the factory named as who asked", evs)
	}

	h.advance(5 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 1)
	names := roleNames(h.rd.all()[0].Roles)
	if !slices.Contains(names, "claude-judge") || slices.Contains(names, "codex-judge") || slices.Contains(names, "codex-review") {
		t.Fatalf("the PR's first round's roles = %v, want no Codex role and claude-judge as judge", names)
	}
}
