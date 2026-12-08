package runtime

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/agents/agentstest"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/stacklink"
	"github.com/zhuravel/magnum/internal/store"
)

// The gate of a task's work reads the work of every task a stack links it
// to (the T6 fix-3 review's P2-2): a stacked task's branch holds the code of
// the task below, which the factory's marks and magnum's rounds already
// treat as one body of code (stacklink's walk, both ways, however many
// links away).

// stackedSID is the conversation of the linked task's closed fx-cause
// session that refused.
const stackedSID = "6a1d5e0c-0000-4000-8000-0000000000a1"

// refusedClosed records, in the rig's agents store, a closed fx-cause
// session of task t's owner row on conversation sid, whose rollout holds a
// refusal no read saw, and no flag or mark.
func (g *rig) refusedClosed(t registry.Task, sid string) store.Session {
	g.t.Helper()
	row, err := g.r.Owner(g.ctx, t)
	if err != nil {
		g.t.Fatal(err)
	}
	at := g.clock.Now().Add(-time.Hour)
	s, err := g.st.CreateSession(g.ctx, store.Session{PRID: row.ID, Role: "fx-cause", AgentKind: new(agents.KindCodex),
		SessionID: new(sid), State: store.SessionClosed, StartedAt: at})
	if err != nil {
		g.t.Fatal(err)
	}
	agentstest.RefusedRollout(g.t, g.codexHome, sid, at)
	return s
}

// stackOn writes task b's stack.json, which stacks it on task a.
func (g *rig) stackOn(b, a registry.Task) {
	g.t.Helper()
	dir := g.layout.FactoryTaskDir(b.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		g.t.Fatal(err)
	}
	rec := fmt.Sprintf(`{"on": %d, "key": %q, "base": "abc1234abc1234abc1234abc1234abc1234abc12", "stacked": "2026-11-26T09:00:00Z"}`,
		a.ID, a.JiraKey)
	if err := os.WriteFile(filepath.Join(dir, stacklink.StackFile), []byte(rec), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

// The review's probe P5: task B (the rig's) stacked on task A, whose quit
// fx-cause session holds a refusal: B's work is refused, by WorkRefusal and
// by the gate of B's owner row, though no read of A's work marked A.
func TestTheGateOfAStackedTaskReadsTheTaskBelow(t *testing.T) {
	g := newRig(t)
	a := g.newTask("PR-12399")
	below := g.refusedClosed(a, stackedSID)
	g.stackOn(g.task, a)
	if err := g.r.WorkRefusal(g.ctx, g.task.ID, 0); !refusedBySession(err, below) {
		t.Fatalf("WorkRefusal of B = %v, want A's fx-cause refusal", err)
	}
	brow, err := g.r.Owner(g.ctx, g.task)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.mgr.WorkRefusal(g.ctx, brow.ID); !refusedBySession(err, below) {
		t.Fatalf("the gate of B's owner row = %v, want A's fx-cause refusal", err)
	}
	ws, err := g.r.WorkSessions(g.ctx, g.task.ID, 0)
	if err != nil || !hasSession(ws, below) {
		t.Fatalf("WorkSessions of B = %+v, %v; want A's session in it", ws, err)
	}
}

// The other way: the stack recorded (its stack_link record, which every
// stack writes), task A's work reads the task stacked on it, as the
// factory's marks go both ways: B's quit session, and the PR B published
// in magnum's registry.
func TestTheGateOfATaskReadsTheTaskStackedOnIt(t *testing.T) {
	linked := func(t *testing.T) (*rig, registry.Task) {
		t.Helper()
		g := newRig(t)
		a := g.newTask("PR-12399")
		if _, _, err := g.reg.BeginEffect(g.ctx, stacklink.LinkKey(g.task.ID, a.ID), stacklink.EffectKind, g.task.ID); err != nil {
			t.Fatal(err)
		}
		return g, a
	}
	t.Run("the stacked task's session", func(t *testing.T) {
		g, a := linked(t)
		b := g.refusedClosed(g.task, stackedSID)
		if err := g.r.WorkRefusal(g.ctx, a.ID, 0); !refusedBySession(err, b) {
			t.Fatalf("WorkRefusal of A = %v, want B's fx-cause refusal", err)
		}
		arow, err := g.r.Owner(g.ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.r.mgr.WorkRefusal(g.ctx, arow.ID); !refusedBySession(err, b) {
			t.Fatalf("the gate of A's owner row = %v, want B's fx-cause refusal", err)
		}
	})
	t.Run("the stacked task's PR in magnum's registry", func(t *testing.T) {
		g, a := linked(t)
		g.magnumRefusal() // B published talkable/talkable#41, whose judge in magnum's registry refused
		err := g.r.WorkRefusal(g.ctx, a.ID, 0)
		if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != app.RegistryReview || rerr.Role != "codex-judge" {
			t.Fatalf("WorkRefusal of A = %v, want magnum's codex-judge refusal of B's PR", err)
		}
	})
}

// A link that cannot be read (a held.json on the walk that does not parse)
// is a read that cannot tell: the gate starts and types nothing on Codex,
// never clear.
func TestALinkThatCannotBeReadIsAnUnknownGate(t *testing.T) {
	g := newRig(t)
	a := g.newTask("PR-12399")
	g.stackOn(g.task, a)
	g.stackOn(a, g.newTask("PR-12398"))
	if err := os.WriteFile(filepath.Join(g.layout.FactoryTaskDir(a.ID), stacklink.HeldFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g.r.WorkRefusal(g.ctx, g.task.ID, 0); !errors.Is(err, agents.ErrRefusalUnknown) {
		t.Fatalf("WorkRefusal of B = %v, want ErrRefusalUnknown", err)
	}
	brow, err := g.r.Owner(g.ctx, g.task)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.mgr.WorkRefusal(g.ctx, brow.ID); !errors.Is(err, agents.ErrRefusalUnknown) {
		t.Fatalf("the gate of B's owner row = %v, want ErrRefusalUnknown", err)
	}
}

// The factory side reads magnum's registry one schema ahead of its build
// (the review daemon restarted on a build with a new migration, the
// factory not yet): the refusal of magnum's judge of the task's PR still
// refuses the task's Codex work, never an unknown read.
func TestTheFactorySideReadsMagnumsRegistryAheadOfItsBuild(t *testing.T) {
	g := newRig(t)
	g.magnumRefusal()
	db, err := sql.Open("sqlite", g.layout.DB()+"?_pragma=synchronous(OFF)")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"ALTER TABLE sessions ADD COLUMN transport TEXT",
		fmt.Sprintf("PRAGMA user_version = %d", store.LatestSchemaVersion()+1)} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	err = g.r.WorkRefusal(g.ctx, g.task.ID, 0)
	if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != app.RegistryReview {
		t.Fatalf("WorkRefusal = %v, want magnum's codex-judge refusal", err)
	}
}

// refusedBySession reports whether err is a refusal of session s of the
// runtime's own agents store.
func refusedBySession(err error, s store.Session) bool {
	rerr, ok := errors.AsType[*agents.RefusedError](err)
	return ok && rerr.Session == s.ID && rerr.Own()
}

// hasSession reports whether ws holds session s of the runtime's own agents
// store.
func hasSession(ws []agents.WorkSession, s store.Session) bool {
	for _, w := range ws {
		if w.Session.ID == s.ID && w.Registry == app.RegistryFactory {
			return true
		}
	}
	return false
}
