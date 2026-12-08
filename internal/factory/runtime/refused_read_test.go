package runtime

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// The factory reads a Codex session's refusals outside a turn's end
// (refused.go): before it types into the session, before it starts
// another Codex session of the same work, and on each observe pass of an
// idle one (the T4 fix-2 review's P2-1).

const (
	lateSID    = "6a1d5e0c-0000-4000-8000-0000000000c6"
	lateHelper = "6a1d5e0c-0000-4000-8000-0000000000c7"
	lateWords  = "This content was flagged for possible cybersecurity risk."
)

// lateTurn runs the turn of text sent at sent in session lateSID: it
// starts helper agent lateHelper, which works on (token_count) as the
// session's own turn ends clean; the factory reads that end (EventEnded of
// id) with name's screen at rest.
func (g *rig) lateTurn(name, id, text string, sent time.Time) {
	g.t.Helper()
	g.metaRollout(lateSID, sent.Add(-time.Hour))
	g.addRollout(lateSID, rolloutUserMessage(sent.Add(time.Second), text), rolloutSubAgent(sent.Add(10*time.Second), lateHelper),
		rolloutTaskComplete(sent.Add(time.Minute), "", ""))
	g.helperRollout(lateHelper, lateSID, sent.Add(10*time.Second), map[string]any{
		"timestamp": sent.Add(50 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg",
		"payload": map[string]any{"type": "token_count"}})
	g.observe()
	g.h.screen(name, shown("›", text, false)+"\n• Wrote cause.md.\n"+codexAtRest)
	g.h.setStatus(name, herdr.StatusIdle)
	if evs := g.observeN(2); len(only(evs, EventEnded)) != 1 || only(evs, EventEnded)[0].RunID != id || len(only(evs, EventRefused)) != 0 {
		g.t.Fatalf("events %+v, want run %s ended while its helper works on", evs, id)
	}
}

// lateRefusal has helper lateHelper, started at sent+10s, refuse once its
// parent's turn ended: no read of the session's has seen it.
func (g *rig) lateRefusal(sent time.Time) {
	g.t.Helper()
	g.helperRollout(lateHelper, lateSID, sent.Add(10*time.Second), rolloutTaskComplete(sent.Add(3*time.Minute), lateWords,
		agents.CodexCyberPolicy))
}

// lateStage is the rig's task's fx-cause on Codex, on backend, whose run
// ended while its helper worked on: it returns the run's send time.
func lateStage(t *testing.T, backend string) (*rig, time.Time) {
	t.Helper()
	g := newRig(t)
	g.onBackend(backend)
	g.launch("fx-cause")
	g.h.setSession(g.agent("fx-cause"), lateSID)
	g.observe() // the row takes the session id
	sent := g.clock.Now()
	id := g.send("fx-cause", turnPrompt)
	g.lateTurn(g.agent("fx-cause"), id, turnPrompt, sent)
	return g, sent
}

// refusedOff checks that events evs hold the one refusal of role, naming
// lateHelper, on surface (want run id when id is set, none when it is
// "-"), that the session of role on row pr is quit, and that fx-cause runs
// as fx-cause-claude.
func (g *rig) refusedOff(evs []Event, role string, pr store.PR, surface, id string) Event {
	g.t.Helper()
	r := only(evs, EventRefused)
	if len(r) != 1 || r[0].Role != role || r[0].Surface != surface || !strings.Contains(r[0].Reason, lateHelper) ||
		(id == "-" && r[0].RunID != "") || (id != "-" && id != "" && r[0].RunID != id) {
		g.t.Fatalf("events %+v, want one refusal of %s on surface %q naming helper %s", evs, role, surface, lateHelper)
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, pr.ID, role); !errors.Is(err, store.ErrNotFound) {
		g.t.Fatalf("the refused session %+v (%v), want it quit", s, err)
	}
	if runs, err := g.r.RunsAs(g.task, g.role("fx-cause")); err != nil || runs.Name != "fx-cause-claude" {
		g.t.Fatalf("fx-cause runs as %q (%v), want fx-cause-claude", runs.Name, err)
	}
	return r[0]
}

// The T4 fix-2 review's probe at factory level: a stage agent's run ends
// while its helper agent works on, then the helper's turn is refused, and
// no read of the session's sees it. The next prompt to the role types
// nothing: Send fails with agents.ErrCodexRefused, never a failed send
// whose recovery starts the role on Codex again; the run it made ends
// refused (abandoned "refused: …", its RoleRun failed:refused), the
// session is quit, the next Observe has the run's EventRefused naming the
// helper, and the role runs as its Claude fallback. On herdr, Rex and
// herdr-core alike.
func TestAPromptToAStageAgentWhoseHelperRefusedLateTypesNothing(t *testing.T) {
	for _, backend := range []string{"herdr", "rex", "herdr-core"} {
		t.Run(backend, func(t *testing.T) {
			g, sent := lateStage(t, backend)
			g.lateRefusal(sent)
			g.clock.Add(5 * time.Minute)
			prompts := len(g.h.promptTexts())
			id, err := g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-cause"), "Now write cause.md from what you found.")
			if !errors.Is(err, agents.ErrCodexRefused) || id != "" {
				t.Fatalf("Send = %q, %v; want nothing typed, agents.ErrCodexRefused", id, err)
			}
			if n := len(g.h.promptTexts()); n != prompts {
				t.Fatalf("%d prompts after %d, want nothing typed", n, prompts)
			}
			r := g.refusedOff(g.observe(), "fx-cause", g.owner(), "", "")
			run, err := g.st.RunByID(g.ctx, r.RunID)
			if err != nil || run.State != store.RunAbandoned || !strings.HasPrefix(store.Deref(run.Error), "refused: ") {
				t.Fatalf("the refused run %+v (%v), want abandoned as refused", run, err)
			}
			rr, err := g.reg.RoleRuns(g.ctx, g.attempt.ID)
			if err != nil || !slicesContainsOutcome(rr, "fx-cause", "failed:refused") {
				t.Fatalf("role runs %+v (%v), want fx-cause failed:refused", rr, err)
			}
		})
	}
}

// slicesContainsOutcome reports whether rr holds role's run with outcome.
func slicesContainsOutcome(rr []registry.RoleRun, role, outcome string) bool {
	for _, r := range rr {
		if r.Role == role && r.Outcome == outcome {
			return true
		}
	}
	return false
}

// A session that gets no next text is read by the observe pass: each
// full pass reads each live idle Codex session (what its rollouts gained
// since the last read), so the probe's refusal no text follows refuses
// the task (an EventRefused on the session's surface: no run to end), the
// session is quit, and the role runs as its Claude fallback. A clean
// session reads clean pass after pass.
func TestAnIdleCodexSessionWhoseHelperRefusedLateIsReadByTheObservePass(t *testing.T) {
	for _, backend := range []string{"herdr", "rex", "herdr-core"} {
		t.Run(backend, func(t *testing.T) {
			g, sent := lateStage(t, backend)
			if evs := g.observeN(3); len(only(evs, EventRefused)) != 0 {
				t.Fatalf("events %+v of a clean idle session, want no refusal", evs)
			}
			g.lateRefusal(sent)
			g.refusedOff(g.observe(), "fx-cause", g.owner(), SurfaceSession, "-")
			if evs := g.observeN(2); len(only(evs, EventRefused)) != 0 {
				t.Fatalf("events %+v, want the refusal told once", evs)
			}
		})
	}
}

// Before a Codex session of a task's role starts, the refusals of the
// task's other Codex sessions are read, in any state: one a park left
// unread refuses the task, and the launch of a later stage's Codex role
// starts its Claude fallback instead, with the refusal on the session's
// surface at the next Observe.
func TestALaunchReadsTheTasksEarlierCodexSessionsFirst(t *testing.T) {
	g, sent := lateStage(t, "herdr")
	if err := g.r.Park(g.ctx, g.task); err != nil {
		t.Fatalf("Park: %v", err)
	}
	g.lateRefusal(sent) // after the last read, before the park's quit took the helper with it
	a := g.begin(g.task, "plan")
	starts := len(g.h.startCalls())
	if err := g.r.Launch(g.ctx, g.task, a, g.claimed(), g.roles("fx-critic")); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	got := g.h.startCalls()[starts:]
	if len(got) != 1 || !strings.Contains(got[0].Name, "-fx-critic-claude-") {
		t.Fatalf("started %+v, want fx-critic-claude alone", got)
	}
	r := only(g.observe(), EventRefused)
	if len(r) != 1 || r[0].Role != "fx-cause" || r[0].Surface != SurfaceSession || !strings.Contains(r[0].Reason, lateHelper) {
		t.Fatalf("refusals %+v, want fx-cause's parked session's on the session's surface", r)
	}
}

// lateAsk is an Ask of the rig's task's fx-cause on Codex, in session
// lateSID, whose turn ended clean while its helper lateHelper worked on,
// and whose helper then refused, unread: it returns the liaison's row.
func (g *rig) lateAsk() store.PR {
	g.t.Helper()
	sent := g.clock.Now()
	if _, err := g.r.Ask(g.ctx, g.task, g.role("fx-cause"), askPrompt); err != nil {
		g.t.Fatalf("Ask: %v", err)
	}
	name := g.askAgent("fx-cause")
	g.h.setSession(name, lateSID)
	g.observe()
	ask := g.liaisonRowOf()
	runs, err := g.st.RunsByPR(g.ctx, ask.ID)
	if err != nil || len(runs) != 1 {
		g.t.Fatalf("the Ask's runs %+v (%v)", runs, err)
	}
	g.metaRollout(lateSID, sent.Add(-time.Hour))
	g.addRollout(lateSID, rolloutUserMessage(sent.Add(time.Second), askPrompt), rolloutSubAgent(sent.Add(10*time.Second), lateHelper),
		rolloutTaskComplete(sent.Add(time.Minute), "", ""))
	g.helperRollout(lateHelper, lateSID, sent.Add(10*time.Second), map[string]any{
		"timestamp": sent.Add(50 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg",
		"payload": map[string]any{"type": "token_count"}})
	g.h.screen(name, shown("›", askPrompt, false)+"\n• Wrote recommend-questions.json.\n"+codexAtRest)
	g.h.setStatus(name, herdr.StatusIdle)
	if evs := g.observeN(3); len(only(evs, EventRefused)) != 0 {
		g.t.Fatalf("events %+v, want the Ask's turn clean", evs)
	}
	g.lateRefusal(sent)
	return ask
}

// A stage's prompt to a Codex role whose own session is clean reads the
// task's other Codex sessions first: an Ask's whose helper refused late
// refuses the task, nothing is typed into the stage's session, and the
// role runs as its fallback.
func TestAPromptReadsTheTasksOtherCodexSessionsFirst(t *testing.T) {
	g := newRig(t)
	g.launch("fx-cause")
	g.h.setSession(g.agent("fx-cause"), "6a1d5e0c-0000-4000-8000-0000000000c8")
	g.observe() // the row takes the session id
	ask := g.lateAsk()
	prompts := len(g.h.promptTexts())
	id, err := g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-cause"), turnPrompt)
	if !errors.Is(err, agents.ErrCodexRefused) || id != "" {
		t.Fatalf("Send = %q, %v; want nothing typed, agents.ErrCodexRefused", id, err)
	}
	if n := len(g.h.promptTexts()); n != prompts {
		t.Fatalf("%d prompts after %d, want nothing typed", n, prompts)
	}
	g.refusedOff(g.observe(), "fx-cause", ask, SurfaceLiaison, "-")
}

// A turn on the task's liaison's row (an Ask) whose helper refused late:
// asking the role again types nothing, its session is quit, the task's
// refusal is on the liaison's surface, and the role runs as its fallback.
func TestAskingAgainAnAskWhoseHelperRefusedLateTypesNothing(t *testing.T) {
	g := newRig(t)
	role := g.role("fx-cause")
	ask := g.lateAsk()
	prompts := len(g.h.promptTexts())
	if err := g.r.AskAgain(g.ctx, g.task, role, "Look again at question 2."); err == nil {
		t.Fatal("AskAgain = nil, want nothing typed")
	}
	if n := len(g.h.promptTexts()); n != prompts {
		t.Fatalf("%d prompts after %d, want nothing typed", n, prompts)
	}
	g.refusedOff(g.observe(), "fx-cause", ask, SurfaceLiaison, "-")
}

// A PR's fixer on Codex: its time-up line into a session whose helper
// refused late types nothing, its run ends refused, its session is quit
// and the PR's work gets the refusal; a fixer on Codex of the same work
// then starts nothing.
func TestAFixerWhoseHelperRefusedLateGetsNothingAndStartsNoMore(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	role := g.role(config.FactoryFixerRole)
	role.Kind, role.Model = agents.KindCodex, ""
	sent := g.clock.Now()
	ft := g.startFixerTurnAs(5, 7, role)
	name := fixerAgent(5)
	g.h.setSession(name, lateSID)
	prompts := g.h.promptTexts()
	prompt := prompts[len(prompts)-1]
	g.metaRollout(lateSID, sent.Add(-time.Hour))
	g.addRollout(lateSID, rolloutUserMessage(sent.Add(time.Second), prompt), rolloutSubAgent(sent.Add(10*time.Second), lateHelper))
	g.helperRollout(lateHelper, lateSID, sent.Add(10*time.Second), map[string]any{
		"timestamp": sent.Add(50 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg",
		"payload": map[string]any{"type": "token_count"}})
	g.observe()
	g.lateRefusal(sent)
	g.clock.Add(30 * time.Minute)
	n := len(g.h.promptTexts())
	if err := g.r.TellFixer(g.ctx, ft.Run, "Your time is up: write your report now."); !errors.Is(err, agents.ErrCodexRefused) {
		t.Fatalf("TellFixer = %v, want nothing typed, agents.ErrCodexRefused", err)
	}
	if got := len(g.h.promptTexts()); got != n {
		t.Fatalf("%d prompts after %d, want nothing typed", got, n)
	}
	r := only(g.observe(), EventRefused)
	if len(r) != 1 || r[0].Work != 5 || r[0].RunID != ft.Run || !strings.Contains(r[0].Reason, lateHelper) {
		t.Fatalf("refusals %+v, want the fixer's run's, of work 5", r)
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, g.fixRow(5, "example/shop", 7, fixerHead).ID,
		config.FactoryFixerRole); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the refused fixer's session %+v (%v), want it quit", s, err)
	}
	if run, err := g.st.RunByID(g.ctx, ft.Run); err != nil || !strings.HasPrefix(store.Deref(run.Error), "refused: ") {
		t.Fatalf("the fixer's run %+v (%v), want it ended as refused", run, err)
	}
	starts := len(g.h.startCalls())
	if _, err := g.r.StartFixer(g.ctx, FixerStart{Work: 5, Key: "example/shop#7", Checkout: g.copy, Role: role, Cycle: 2,
		Input: agents.FixPromptInput{HeadRef: "fix-totals", OwnPR: true}}); !errors.Is(err, agents.ErrCodexRefused) {
		t.Fatalf("StartFixer = %v, want nothing started on Codex, agents.ErrCodexRefused", err)
	}
	if got := len(g.h.startCalls()); got != starts {
		t.Fatalf("%d starts after %d, want none", got, starts)
	}
}

// A PR's fixer on Codex whose turn ended clean while its helper worked on,
// and whose helper then refused: the rewrite of its report (RetellFixer,
// into the ended turn) types nothing, the run ends refused, the session
// is quit and the PR's work gets the refusal.
func TestARetellIntoAFixerWhoseHelperRefusedLateTypesNothing(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	role := g.role(config.FactoryFixerRole)
	role.Kind, role.Model = agents.KindCodex, ""
	sent := g.clock.Now()
	ft := g.startFixerTurnAs(5, 7, role)
	name := fixerAgent(5)
	g.h.setSession(name, lateSID)
	prompts := g.h.promptTexts()
	prompt := prompts[len(prompts)-1]
	g.observe()
	g.lateTurn(name, ft.Run, prompt, sent)
	g.lateRefusal(sent)
	n := len(g.h.promptTexts())
	if err := g.r.RetellFixer(g.ctx, ft.Run, "Write your report again in the fix skill's format."); !errors.Is(err, agents.ErrCodexRefused) {
		t.Fatalf("RetellFixer = %v, want nothing typed, agents.ErrCodexRefused", err)
	}
	if got := len(g.h.promptTexts()); got != n {
		t.Fatalf("%d prompts after %d, want nothing typed", got, n)
	}
	r := only(g.observe(), EventRefused)
	if len(r) != 1 || r[0].Work != 5 || r[0].RunID != ft.Run || !strings.Contains(r[0].Reason, lateHelper) {
		t.Fatalf("refusals %+v, want the fixer's run's, of work 5", r)
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, g.fixRow(5, "example/shop", 7, fixerHead).ID,
		config.FactoryFixerRole); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the refused fixer's session %+v (%v), want it quit", s, err)
	}
}

// hungLate is the rig's task's fx-cause on Codex, whose turn hangs while
// helper agent lateHelper works on, nudged once by the watchdog (clean:
// no refusal yet): it returns the run's id and its send time.
func hungLate(t *testing.T) (*rig, string, time.Time) {
	t.Helper()
	g := newRig(t)
	g.launch("fx-cause")
	g.h.setSession(g.agent("fx-cause"), lateSID)
	g.observe() // the row takes the session id
	sent := g.clock.Now()
	id := g.send("fx-cause", turnPrompt)
	g.metaRollout(lateSID, sent.Add(-time.Hour))
	g.addRollout(lateSID, rolloutUserMessage(sent.Add(time.Second), turnPrompt), rolloutSubAgent(sent.Add(10*time.Second), lateHelper))
	g.helperRollout(lateHelper, lateSID, sent.Add(10*time.Second), map[string]any{
		"timestamp": sent.Add(50 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg",
		"payload": map[string]any{"type": "token_count"}})
	g.observe()
	g.h.screen(g.agent("fx-cause"), "Bash(bin/rspec spec/models/user_spec.rb)\nrunning rspec\n")
	g.clock.Add(g.role("fx-cause").Timeout.Duration - NoProgressAfter)
	g.watchdog()
	g.clock.Add(NoProgressAfter)
	g.watchdog() // the climb's first step: the nudge, typed
	if p := g.h.promptTexts(); p[len(p)-1] != nudgeText {
		t.Fatalf("prompts %q, want the watchdog's nudge last", p)
	}
	return g, id, sent
}

// A hung turn whose helper refused after the watchdog's nudge is never
// resumed: the watchdog's next step (a hard quit and a resume of the
// session) reads the task's Codex sessions first (mayRestart), and the run
// still in flight in the refused session ends refused instead, the session
// quit, nothing started, and the role on its Claude fallback.
func TestAHungTurnWhoseHelperRefusedAfterItsNudgeIsNotResumed(t *testing.T) {
	g, id, sent := hungLate(t)
	g.lateRefusal(sent)
	starts := len(g.h.startCalls())
	g.clock.Add(NoProgressAfter)
	g.watchdog() // the climb's second step: a resume, which the refusal holds
	if got := g.h.startCalls()[starts:]; len(got) != 0 {
		t.Fatalf("started %+v, want no resume of the refused session", got)
	}
	g.refusedOff(g.observe(), "fx-cause", g.owner(), "", id)
	run, err := g.st.RunByID(g.ctx, id)
	if err != nil || run.State != store.RunAbandoned || !strings.HasPrefix(store.Deref(run.Error), "refused: ") {
		t.Fatalf("the hung run %+v (%v), want it abandoned as refused", run, err)
	}
}

// The T6 fix-1 review's P2-4 for the runtime's own steps (mayRestart): the
// watchdog's resume of a hung turn whose read of the task's Codex sessions
// fails waits, nothing started; the reads back, its next pass resumes it.
func TestAHungTurnsResumeWaitsForTheReadOfTheTasksCodexSessions(t *testing.T) {
	g, _, _ := hungLate(t)
	g.failRead("sessions")
	starts := len(g.h.startCalls())
	g.clock.Add(NoProgressAfter)
	g.watchdog() // the climb's second step: a resume, which the read holds
	if got := g.h.startCalls()[starts:]; len(got) != 0 {
		t.Fatalf("started %+v while the task's Codex sessions cannot be read, want nothing", got)
	}
	g.liftReads()
	g.watchdog()
	if got := g.h.startCalls()[starts:]; len(got) != 1 || got[0].Kind != agents.KindCodex {
		t.Fatalf("started %+v once the reads are back, want the resume on Codex", got)
	}
}

// The watchdog's nudge into a session that holds a refusal no read had
// seen yet (written after the watchdog's own read of the task's sessions)
// types nothing: its ledger entry is never delivered (abandoned with its
// run), the run ends refused, never a nudge of unknown fate.
func TestANudgeIntoARefusedSessionTypesNothing(t *testing.T) {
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
	prompts := len(g.h.promptTexts())
	g.r.nudge(g.ctx, g.task, g.attempt, st, run)
	if n := len(g.h.promptTexts()); n != prompts {
		t.Fatalf("%d prompts after %d, want no nudge typed", n, prompts)
	}
	es := g.ledger()
	if last := es[len(es)-1]; last.Text != nudgeText || (last.Delivered != registry.DeliveredNo && last.Delivered != registry.DeliveredAbandoned) {
		t.Fatalf("the last ledger entry %+v, want the nudge never delivered", last)
	}
	g.refusedOff(g.observe(), "fx-cause", g.owner(), "", id)
}

// A refused session whose quit fails (it stays live) is told once: the
// observe passes that read it again, and a read after a text's refusal,
// tell nothing more.
func TestARefusedSessionThatStaysLiveIsToldOnce(t *testing.T) {
	quitFails := func(g *rig) {
		g.h.mu.Lock()
		g.h.keysErr = func(string) error { return errors.New("herdr: the pane does not answer") }
		g.h.closeErr = errors.New("herdr: the workspace does not answer")
		g.h.mu.Unlock()
	}
	t.Run("the idle read", func(t *testing.T) {
		g, sent := lateStage(t, "herdr")
		quitFails(g)
		g.lateRefusal(sent)
		evs := g.observeN(4)
		if r := only(evs, EventRefused); len(r) != 1 || r[0].Surface != SurfaceSession {
			t.Fatalf("events %+v, want the one refusal on the session's surface", evs)
		}
	})
	t.Run("a prompt", func(t *testing.T) {
		g, sent := lateStage(t, "herdr")
		quitFails(g)
		g.lateRefusal(sent)
		if _, err := g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-cause"), "Now write cause.md."); !errors.Is(err, agents.ErrCodexRefused) {
			t.Fatalf("Send = %v, want agents.ErrCodexRefused", err)
		}
		evs := g.observeN(4)
		if r := only(evs, EventRefused); len(r) != 1 || r[0].RunID == "" {
			t.Fatalf("events %+v, want the one refusal of the prompt's run", evs)
		}
	})
}

// An idle Codex session that never had a prompt has no turn to hold a
// refusal: an observe pass does not read it (no glob for a rollout Codex
// has not written yet, no warning).
func TestAnIdleCodexSessionWithNoPromptIsNotRead(t *testing.T) {
	g := newRig(t)
	g.launch("fx-cause")
	g.h.setSession(g.agent("fx-cause"), lateSID)
	g.observeN(3)
	if strings.Contains(g.logs.String(), "for a refusal") {
		t.Fatalf("log %s, want no read of a session that had no prompt", g.logs.String())
	}
}
