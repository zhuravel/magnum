package runtime

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// The T6 review's P3-8: the ends of a refusal no test pinned (its
// mutants R7, R8b, R12 and R14).

// lateRefused is lateStage's fx-cause after its helper refused late, and
// the refusal as the observe pass reads it.
func lateRefused(t *testing.T) (*rig, agents.Health) {
	t.Helper()
	g, sent := lateStage(t, "herdr")
	g.lateRefusal(sent)
	te, found, _ := g.r.mgr.SessionRefusal(g.session("fx-cause"))
	if !found {
		t.Fatal("SessionRefusal found none, want the helper's")
	}
	return g, refusedHealth(te)
}

// R7: a refused session that is still starting is quit, as a live one.
func TestARefusedSessionStillStartingIsQuit(t *testing.T) {
	g, h := lateRefused(t)
	s := g.session("fx-cause")
	s.State = store.SessionStarting // its agent not confirmed yet
	g.refusedOff(g.r.refusedSession(g.ctx, s, h), "fx-cause", g.owner(), SurfaceSession, "-")
}

// R8b: a run of the refused session's role on its row that no session
// took yet (pending, made while the role had no live session) ends refused
// with the idle session: it is never sent.
func TestAPendingRunNoSessionTookEndsWithItsRefusedSession(t *testing.T) {
	g, h := lateRefused(t)
	made, err := g.r.mgr.NewRun(g.ctx, g.owner(), agents.Role("fx-cause"), store.RunContinue, 1)
	if err != nil {
		t.Fatal(err)
	}
	made.ID, made.SessionID = made.ID+"-unbound", nil
	pending, err := g.st.CreateRun(g.ctx, made)
	if err != nil {
		t.Fatal(err)
	}
	g.r.refusedSession(g.ctx, g.session("fx-cause"), h)
	if run := g.storeRun(pending.ID); run.State != store.RunAbandoned || !strings.HasPrefix(store.Deref(run.Error), "refused: ") {
		t.Fatalf("the pending run %s (%q), want it abandoned as refused", run.State, store.Deref(run.Error))
	}
}

// R12: the watchdog's nudge into a session that holds a refusal is never
// delivered, not of unknown fate, also when its run's end cannot read the
// run's owner and so lets go of none of the run's prompts.
func TestARefusedNudgeIsNeverDeliveredWhenItsRunsEndCannotReadItsOwner(t *testing.T) {
	g, id, sent := hungLate(t)
	run, err := g.st.RunByID(g.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	st, err := g.r.stateFor(g.ctx, g.attempt.ID, "fx-cause")
	if err != nil {
		t.Fatal(err)
	}
	g.lateRefusal(sent)
	g.failRead("owner")
	g.r.nudge(g.ctx, g.task, g.attempt, st, run)
	es := g.ledger()
	if last := es[len(es)-1]; last.Text != nudgeText || last.Delivered != registry.DeliveredNo {
		t.Fatalf("the last ledger entry %+v, want the nudge never delivered", last)
	}
}

// R14: a fixer's idle Codex session whose helper refused after its turn's
// end, read by the observe pass, names the PR's work.
func TestAFixersIdleRefusalNamesItsPRWork(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	role := g.role(config.FactoryFixerRole)
	role.Kind, role.Model = agents.KindCodex, ""
	sent := g.clock.Now()
	ft := g.startFixerTurnAs(5, 7, role)
	name := fixerAgent(5)
	g.h.setSession(name, lateSID)
	prompts := g.h.promptTexts()
	g.observe()
	g.lateTurn(name, ft.Run, prompts[len(prompts)-1], sent)
	g.lateRefusal(sent)
	r := only(g.observe(), EventRefused)
	if len(r) != 1 || r[0].Work != 5 || r[0].RunID != "" || !strings.Contains(r[0].Reason, lateHelper) {
		t.Fatalf("refusals %+v, want one of the idle fixer's session, of work 5", r)
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, g.fixRow(5, "example/shop", 7, fixerHead).ID,
		config.FactoryFixerRole); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the refused fixer's session %+v (%v), want it quit", s, err)
	}
}

// The T6 fix-1 review's K12 (its P3-8): a text the agents manager did not
// type into a session that holds a refusal, whose run's row cannot be
// read, still ends the session at once, before any later read: the session
// is quit, its refusal told (an EventRefused of the session, no run), and
// the task's Codex roles run as their fallback.
func TestARefusedTextWhoseRunCannotBeReadEndsItsSession(t *testing.T) {
	g, h := lateRefused(t)
	s := g.session("fx-cause")
	te := agents.TurnError{Message: strings.TrimPrefix(h.Detail, "helper agent "+lateHelper+": "), Info: agents.CodexCyberPolicy, Helper: lateHelper}
	err := fmt.Errorf("agents: submit r-gone: %w", &agents.RefusedError{Session: s.ID, Role: s.Role, End: te})
	if !g.r.refusedSend(g.ctx, "r-gone", err) {
		t.Fatal("refusedSend = false, want the refusal taken")
	}
	g.refusedOff(g.r.drain(), "fx-cause", g.owner(), SurfaceSession, "-")
}
