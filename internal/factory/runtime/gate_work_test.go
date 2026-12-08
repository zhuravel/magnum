package runtime

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// The work of a task or of a PR's work is every task and fix of its PRs
// (workSessions). WorkSessions of the task has its liaison's sessions, its
// PR's other task's (the task the PR's work names), its PR's fix row's and
// magnum's; WorkSessions of
// another PR work of the task, on a PR the task is not linked to, has the
// same through the work's task. The gate of a liaison row and of a fix row
// reads that work, and a Codex fixer of the task's PR starts nothing while
// magnum's judge of the PR holds a refusal (fixerClear reads the rest of
// the work).
func TestTheWorkIsEveryTaskAndFixOfItsPRs(t *testing.T) {
	g := newRig(t)
	g.launch("fx-cause")
	g.magnumRefusal() // the task published talkable/talkable#41, whose judge in magnum's registry refused
	codex := func(row store.PR, role, sid string) {
		t.Helper()
		if _, err := g.st.CreateSession(g.ctx, store.Session{PRID: row.ID, Role: role, AgentKind: new(agents.KindCodex),
			SessionID: new(sid), State: store.SessionClosed, StartedAt: g.clock.Now().Add(-time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	liaison, err := g.r.liaisonRow(g.ctx, g.task)
	if err != nil {
		t.Fatal(err)
	}
	codex(liaison, "fx-liaison", "6a1d5e0c-0000-4000-8000-0000000000e1")
	other := g.newTask("PR-12399")
	orow, err := g.r.Owner(g.ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	codex(orow, "fx-plan", "6a1d5e0c-0000-4000-8000-0000000000e2")
	w, err := g.reg.EnsurePRWork(g.ctx, "talkable/talkable", 41)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.reg.UpdatePRWork(g.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Task(other.ID) }); err != nil {
		t.Fatal(err)
	}
	fix := g.fixRow(w.ID, "talkable/talkable", 41, fixerHead)
	codex(fix, "fx-fixer", "6a1d5e0c-0000-4000-8000-0000000000e3")
	w2, err := g.reg.EnsurePRWork(g.ctx, "talkable/talkable", 42)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.reg.UpdatePRWork(g.ctx, w2.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Task(g.task.ID) }); err != nil {
		t.Fatal(err)
	}

	want := []string{app.RegistryFactory + "/fx-cause", app.RegistryFactory + "/fx-fixer", app.RegistryFactory + "/fx-liaison",
		app.RegistryFactory + "/fx-plan", app.RegistryReview + "/codex-judge"}
	slices.Sort(want)
	for name, of := range map[string][2]int64{"the task": {g.task.ID, 0}, "the task's work on #42": {0, w2.ID}} {
		ws, err := g.r.WorkSessions(g.ctx, of[0], of[1])
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range ws {
			got = append(got, s.Registry+"/"+s.Session.Role)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("the sessions of %s %v, want %v", name, got, want)
		}
	}
	for name, row := range map[string]store.PR{"the liaison's row": liaison, "the fix row": fix} {
		err := g.r.mgr.WorkRefusal(g.ctx, row.ID)
		if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != app.RegistryReview || rerr.Role != "codex-judge" {
			t.Errorf("the gate of %s = %v, want magnum's codex-judge refusal", name, err)
		}
	}
	g.fixerIdentity()
	role := g.role(config.FactoryFixerRole)
	role.Kind, role.Model, role.Identity = agents.KindCodex, "", "fixer-app"
	if err := g.r.fixerClear(g.ctx, w.ID, role); !errors.Is(err, errEarlierRefusal) {
		t.Fatalf("fixerClear of #41's work = %v, want the work's refusal before the fixer starts", err)
	}
}

// workClear passes over only the sessions of the agents store's rows its
// caller read already: a session of magnum's registry whose row has the
// same id as one of those is still read, and its refusal found.
func TestWorkClearReadsAForeignSessionWhoseRowIDTheCallerRead(t *testing.T) {
	g := newRig(t)
	g.launch("fx-cause")
	g.magnumRefusal()
	ws, err := g.r.WorkSessions(g.ctx, g.task.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var row int64
	for _, w := range ws {
		if w.Registry == app.RegistryReview {
			row = w.Session.PRID
		}
	}
	ev := Event{TaskID: g.task.ID, Role: "fx-cause", Surface: SurfaceSession}
	if refused, unread := g.r.workClear(g.ctx, g.task.ID, 0, []store.PR{{ID: row}}, ev); !refused || unread != nil || row == 0 {
		t.Fatalf("workClear = %v, %v (magnum's row %d), want magnum's refusal found", refused, unread, row)
	}
}
