package factory

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/agents/agentstest"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The local rounds read their work's Codex sessions before a round with a
// Codex role starts (localgate.go), through a runtime's agents manager's
// gate over an agents store of the test's own.

// noHerdr is a herdr no read of a work's sessions reaches.
type noHerdr struct{ agents.Herdr }

// gateRuntime is a runtime over an agents store of the test's own, h's
// registry, config and layout (magnum's registry: the layout's), which
// answers the fake runtime's reads of a work's Codex sessions (setWork).
func gateRuntime(t *testing.T, h *harness) (*runtime.Runtime, *store.Store) {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "agents.db"))
	rt, err := runtime.New(runtime.Deps{Config: h.cfg, Layout: h.layout, Herdr: noHerdr{}, Store: st, Registry: h.reg, Runner: &execx.Fake{}})
	if err != nil {
		t.Fatal(err)
	}
	h.rt.setWork(rt)
	return rt, st
}

// refusedSession records on row prID of st a quit session of role on
// Codex whose conversation sid, started at at, holds a refusal no read saw
// (its rollout in a Codex home of its own).
func refusedSession(t *testing.T, st *store.Store, prID int64, role, sid string, at time.Time) {
	t.Helper()
	home := t.TempDir()
	if _, err := st.CreateSession(context.Background(), store.Session{PRID: prID, Role: role, AgentKind: new(agents.KindCodex), SessionID: new(sid),
		State: store.SessionClosed, StartedAt: at, Env: map[string]string{"CODEX_HOME": home}}); err != nil {
		t.Fatal(err)
	}
	agentstest.RefusedRollout(t, home, sid, at)
}

// liveRefusedJudge records, in magnum's registry of h's layout,
// example/shop#7 with a quit Codex judge session that holds a refusal no
// read saw, and no flag.
func liveRefusedJudge(t *testing.T, h *harness) {
	t.Helper()
	live := storetest.OpenFile(t, h.layout.DB())
	repo, err := live.UpsertRepo(h.ctx, store.Repo{NodeID: "R_shop", Owner: "example", Name: "shop", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := live.UpsertPRFromGitHub(h.ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_7", Number: 7, URL: "https://github.com/example/shop/pull/7",
		HeadSHA: headA, GHState: store.GHOpen, InitialState: store.PRQueued, Identity: "zhuravel"})
	if err != nil {
		t.Fatal(err)
	}
	refusedSession(t, live, up.PR.ID, "codex-judge", judgeSID, h.clock.Now().Add(-time.Hour))
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}
}

// The conversations of the refused sessions.
const (
	causeSID = "6a1d5e0c-0000-4000-8000-0000000000e1"
	judgeSID = "6a1d5e0c-0000-4000-8000-0000000000e2"
)

// The T6 fix-2 review's P2-2: a bug task's fx-cause ran on Codex and was
// quit (a yield, QA, a lost pane) before its helper's refusal was read, so
// the task is not marked. Its local review reads the task's work before
// the round starts (Runtime.WorkRefusal, through the agents manager's
// gate): the task is marked never for Codex, and the round runs with
// Claude roles alone (the fallback judge), never Codex's; the round's own
// agents manager reads the same work (LocalCase.Sessions).
func TestALocalReviewReadsTheTasksQuitCodexSessionsBeforeItsRound(t *testing.T) {
	r := newReviewRig(t, result())
	task, _ := r.reviewTask("PR-12391")
	rt, st := gateRuntime(t, r.harness)
	owner, err := rt.Owner(r.ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	refusedSession(t, st, owner.ID, "fx-cause", causeSID, r.clock.Now().Add(-time.Hour))
	r.run(6, func() bool { return len(r.rv.calls()) > 0 })
	calls := r.rv.calls()
	if len(calls) == 0 {
		t.Fatalf("no round ran; the task waits %q", r.reload(task.ID).WaitsWhat)
	}
	if c := calls[0]; r.e.runsCodex(c.Roles) || !slices.Contains(c.Roles, "claude-judge") {
		t.Fatalf("the round's roles %v, want Claude's alone with the fallback judge", c.Roles)
	}
	if got := r.reload(task.ID); !got.CodexNever {
		t.Fatal("the task is not marked never for Codex")
	}
	if reads := r.rt.workReads(); !slices.Contains(reads, "task "+strconv.FormatInt(task.ID, 10)) {
		t.Fatalf("the work's reads %v, want the task's before its round", reads)
	}
	ws, err := calls[0].Sessions(r.ctx)
	if err != nil || len(ws) != 1 || ws[0].Registry != app.RegistryFactory || ws[0].Session.Role != "fx-cause" {
		t.Fatalf("the round's work %+v (%v), want fx-cause's session of the factory's agents store", ws, err)
	}
}

// A read of the task's work that cannot tell holds the round: no round
// starts, the task waits on the read with the way out named
// (`magnum factory codex-never`), and it is not marked.
func TestALocalReviewWhoseWorkCannotBeReadWaits(t *testing.T) {
	r := newReviewRig(t, result())
	task, _ := r.reviewTask("PR-12392")
	r.rt.setWork(unreadWork{})
	r.run(4, nil)
	if n := len(r.rv.calls()); n != 0 {
		t.Fatalf("%d rounds ran, want none while the work cannot be read", n)
	}
	got := r.reload(task.ID)
	if got.WaitsWho != waitCodexRefusal || !strings.Contains(got.WaitsWhat, "cannot be read") ||
		!strings.Contains(got.WaitsWhat, "magnum factory codex-never") || got.CodexNever {
		t.Fatalf("task waits %q: %q (marked %v), want the read's wait with its way out", got.WaitsWho, got.WaitsWhat, got.CodexNever)
	}
}

// unreadWork is a work whose Codex sessions cannot be read.
type unreadWork struct{}

func (unreadWork) WorkRefusal(context.Context, int64, int64) error {
	return errors.Join(agents.ErrRefusalUnknown, errors.New("permission denied"))
}

func (unreadWork) WorkSessions(context.Context, int64, int64) ([]agents.WorkSession, error) {
	return nil, errors.New("permission denied")
}

// The T6 fix-2 review's P2-1 (c): magnum's Codex judge of PR #7 refused
// after its last read (no flag); a fix loop of the PR then runs its local
// round. The factory reads the PR's work before the round (magnum's
// registry, read only, through the agents manager's gate): the PR's work
// is marked, and the round runs without a Codex role.
func TestAFixCyclesLocalRoundReadsMagnumsSessionsOfThePRFirst(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	gateRuntime(t, r.harness)
	liveRefusedJudge(t, r.harness)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	calls := r.review.calls()
	if len(calls) != 1 {
		t.Fatalf("local rounds %d, want one", len(calls))
	}
	if c := calls[0]; r.e.runsCodex(c.Roles) || !slices.Contains(c.Roles, "claude-judge") {
		t.Fatalf("the round's roles %v, want Claude's alone with the fallback judge", c.Roles)
	}
	if m := r.work(w.ID).CodexMark; m == nil || m.Role != "codex-judge" || !strings.Contains(m.Detail, app.RegistryReview) {
		t.Fatalf("the work's mark %+v, want magnum's codex-judge refusal", m)
	}
	ws, err := calls[0].Sessions(r.ctx)
	if err != nil || len(ws) != 1 || ws[0].Registry != app.RegistryReview || ws[0].Session.Role != "codex-judge" {
		t.Fatalf("the round's work %+v (%v), want magnum's codex-judge session", ws, err)
	}
}
