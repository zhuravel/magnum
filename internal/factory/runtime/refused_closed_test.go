package runtime

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// A refusal a read finds fails closed (the T6 review's P3-2 to P3-5): a
// store error in the reads after it never leaves a Codex role on the work,
// a refusal is told once its event is built, and a refusal found inside a
// send is one.

// failRead has read, one of the reads of a refusal's end, of a fixer's
// work or of a work's Codex sessions (refused.go's fault: "session",
// "owner", "row", "task", "work", "fix-row", "rows", "sessions"),
// fail with a store error until liftReads.
func (g *rig) failRead(read string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.faults == nil {
		g.faults = map[string]error{}
	}
	g.faults[read] = errors.New("database is locked")
}

// liftReads ends the store errors failRead set.
func (g *rig) liftReads() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.faults = nil
}

// codexLiaison has the rig's task's liaison run on Codex, with
// fx-liaison-claude (the liaison on Claude) as its codex_fallback, and
// restarts the runtime on that configuration.
func (g *rig) codexLiaison() {
	g.t.Helper()
	i := slices.IndexFunc(g.cfg.Factory.Roles, func(r config.Role) bool { return r.Name == LiaisonRole })
	if i < 0 {
		g.t.Fatal("no liaison role")
	}
	fb := g.cfg.Factory.Roles[i]
	fb.Name = "fx-liaison-claude"
	g.cfg.Factory.Roles[i].Kind, g.cfg.Factory.Roles[i].Model = agents.KindCodex, ""
	g.cfg.Factory.Roles = append(g.cfg.Factory.Roles, fb)
	g.cfg.Factory.CodexFallback = maps.Clone(g.cfg.Factory.CodexFallback)
	g.cfg.Factory.CodexFallback[LiaisonRole] = fb.Name
	g.restart()
}

// cleanAsk asks role on Codex for the rig's task and ends its turn clean:
// a live session at rest on the liaison's row, which AskAgain types into.
func (g *rig) cleanAsk(role string) {
	g.t.Helper()
	if _, err := g.r.Ask(g.ctx, g.task, g.role(role), askPrompt); err != nil {
		g.t.Fatalf("Ask %s: %v", role, err)
	}
	name := g.askAgent(role)
	g.h.setSession(name, "6a1d5e0c-0000-4000-8000-0000000000d1")
	g.h.screen(name, shown("›", askPrompt, false)+"\n• Wrote recommend-questions.json.\n"+codexAtRest)
	g.h.setStatus(name, herdr.StatusIdle)
	if evs := g.observeN(3); len(only(evs, EventRefused)) != 0 {
		g.t.Fatalf("events %+v, want the ask clean", evs)
	}
}

// refusedEarlier is the rig's task with fx-cause on Codex in session
// lateSID, whose helper refused after every read of the session: its run
// ended clean while the helper worked on, or, hung, its run still in
// flight. liaison has the task's liaison on Codex (codexLiaison) and ask a
// clean live fx-critic on Codex asked first (cleanAsk), both before the
// refusal.
func refusedEarlier(t *testing.T, hung, liaison, ask bool) *rig {
	t.Helper()
	g := newRig(t)
	if liaison {
		g.codexLiaison()
	}
	g.launch("fx-cause")
	name := g.agent("fx-cause")
	g.h.setSession(name, lateSID)
	g.observe() // the row takes the session id
	sent := g.clock.Now()
	id := g.send("fx-cause", turnPrompt)
	if hung {
		g.metaRollout(lateSID, sent.Add(-time.Hour))
		g.addRollout(lateSID, rolloutUserMessage(sent.Add(time.Second), turnPrompt), rolloutSubAgent(sent.Add(10*time.Second), lateHelper))
		g.helperRollout(lateHelper, lateSID, sent.Add(10*time.Second), map[string]any{
			"timestamp": sent.Add(50 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z"), "type": "event_msg",
			"payload": map[string]any{"type": "token_count"}})
		g.observe()
		g.h.screen(name, "Bash(bin/rspec spec/models/user_spec.rb)\nrunning rspec\n")
	} else {
		g.lateTurn(name, id, turnPrompt, sent)
	}
	if ask {
		g.cleanAsk("fx-critic")
	}
	g.lateRefusal(sent)
	if hung {
		if run := g.storeRun(id); !inFlight(run) {
			t.Fatalf("fx-cause's run %+v, want it in flight", run)
		}
	}
	return g
}

// wantStarted checks that the agent starts since starts are one of the role
// labelled label, on no Codex.
func (g *rig) wantStarted(starts int, label string) {
	g.t.Helper()
	got := g.h.startCalls()[starts:]
	if len(got) != 1 || !strings.Contains(got[0].Name, "-"+label+"-") || got[0].Kind == agents.KindCodex {
		g.t.Fatalf("started %+v, want %s alone", got, label)
	}
}

// A read before a Codex role of a task starts or gets a text (codexClear)
// that finds a refusal in the task's other Codex session puts the task's
// Codex roles on their fallbacks in the runtime before any store read, so a
// launch, a talk and an ask start the fallback, and asking a Codex role
// again types nothing, whatever the reads after it return: none fails, the
// refused run's owner cannot be read (refusedRun), the refused session's
// row cannot (refusedSession), or its task cannot. A refusal is told once
// its event is built: a later read, its store back, tells it, once.
func TestARefusalFoundBeforeAStartFailsClosed(t *testing.T) {
	entries := []struct {
		name         string
		liaison, ask bool
		run          func(g *rig)
	}{
		{"Launch", false, false, func(g *rig) {
			a := g.begin(g.task, "plan")
			starts := len(g.h.startCalls())
			if err := g.r.Launch(g.ctx, g.task, a, g.claimed(), g.roles("fx-critic")); err != nil {
				g.t.Fatalf("Launch: %v", err)
			}
			g.wantStarted(starts, "fx-critic-claude")
		}},
		{"Talk", true, false, func(g *rig) {
			starts := len(g.h.startCalls())
			if _, err := g.r.Talk(g.ctx, g.task, talkPrompt, ""); err != nil {
				g.t.Fatalf("Talk: %v", err)
			}
			g.wantStarted(starts, "fx-liaison-claude")
		}},
		{"AskIn", false, false, func(g *rig) {
			starts := len(g.h.startCalls())
			if _, err := g.r.AskIn(g.ctx, g.task, g.role("fx-critic"), askPrompt, nil); err != nil {
				g.t.Fatalf("AskIn: %v", err)
			}
			g.wantStarted(starts, "fx-critic-claude")
		}},
		{"AskAgain", false, true, func(g *rig) {
			starts, prompts := len(g.h.startCalls()), len(g.h.promptTexts())
			if err := g.r.AskAgain(g.ctx, g.task, g.role("fx-critic"), "Look again at question 2."); err == nil {
				g.t.Fatal("AskAgain = nil, want nothing typed")
			}
			if n := len(g.h.promptTexts()); n != prompts {
				g.t.Fatalf("%d prompts after %d: AskAgain typed into fx-critic's Codex session", n, prompts)
			}
			if got := g.h.startCalls()[starts:]; len(got) != 0 {
				g.t.Fatalf("AskAgain started %+v, want nothing", got)
			}
		}},
	}
	faults := []struct {
		read string
		hung bool
	}{{"", false}, {"", true}, {"owner", true}, {"row", false}, {"task", false}}
	for _, e := range entries {
		for _, f := range faults {
			name := e.name + " " + cmpText(f.read, "no fault")
			if f.hung {
				name += ", a run in flight"
			}
			t.Run(name, func(t *testing.T) {
				g := refusedEarlier(t, f.hung, e.liaison, e.ask)
				if f.read != "" {
					g.failRead(f.read)
				}
				e.run(g)
				if runs, err := g.r.RunsAs(g.task, g.role("fx-cause")); err != nil || runs.Name != "fx-cause-claude" {
					t.Fatalf("fx-cause runs as %q (%v), want fx-cause-claude", runs.Name, err)
				}
				g.liftReads()
				if err := g.r.codexClear(g.ctx, g.task, g.role("fx-critic"), 0); !errors.Is(err, agents.ErrCodexRefused) {
					t.Fatalf("a later read = %v, want the refusal", err)
				}
				r := only(g.observeN(2), EventRefused)
				if len(r) != 1 || r[0].Role != "fx-cause" || !strings.Contains(r[0].Reason, lateHelper) {
					t.Fatalf("refusals %+v, want fx-cause's told once", r)
				}
			})
		}
	}
}

// The T6 review's P3-3: a text a refused Codex session took nothing of,
// whose session's row cannot be read, ends the run it made as the refused
// end does, at once: the run abandoned "refused: …" and the task's Codex
// roles on their fallbacks, never a run left pending with Codex on the
// task; the refusal is told once, the store back.
func TestARefusedTextWhoseSessionCannotBeReadEndsItsRunRefused(t *testing.T) {
	g, sent := lateStage(t, "herdr")
	g.lateRefusal(sent)
	g.failRead("session")
	if _, err := g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-cause"), "Now write cause.md from what you found."); !errors.Is(err, agents.ErrCodexRefused) {
		t.Fatalf("Send = %v, want agents.ErrCodexRefused", err)
	}
	runs, err := g.st.RunsByPR(g.ctx, g.owner().ID)
	if err != nil || len(runs) == 0 {
		t.Fatalf("runs %+v (%v)", runs, err)
	}
	last := runs[len(runs)-1]
	if last.State != store.RunAbandoned || !strings.HasPrefix(store.Deref(last.Error), "refused: ") {
		t.Fatalf("the refused text's run %+v, want it abandoned as refused at once", last)
	}
	if runsAs, err := g.r.RunsAs(g.task, g.role("fx-cause")); err != nil || runsAs.Name != "fx-cause-claude" {
		t.Fatalf("fx-cause runs as %q (%v), want fx-cause-claude", runsAs.Name, err)
	}
	g.liftReads()
	r := only(g.observeN(3), EventRefused)
	if len(r) != 1 || r[0].RunID != last.ID || !strings.Contains(r[0].Reason, lateHelper) {
		t.Fatalf("refusals %+v, want the text's run's, once", r)
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, g.owner().ID, "fx-cause"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the refused session %+v (%v), want it quit once its row reads", s, err)
	}
}

// The T6 review's P3-4: a prompt whose loop guard starts the role fresh
// (fromFiles, through mayRestart) and finds the role's own Codex session
// refused, which Send's first read leaves to the text's, is a refusal
// (agents.ErrCodexRefused, which the engine's sendRefused makes a wait for
// the fallback, no stage failure): nothing started, nothing typed.
func TestAFreshStartInsideASendThatFindsARefusalIsARefusal(t *testing.T) {
	g := newRig(t)
	g.launch("fx-cause")
	name := g.agent("fx-cause")
	g.h.setSession(name, lateSID)
	g.observe() // the row takes the session id
	send := func(i int) (string, error) {
		g.h.setStatus(name, herdr.StatusIdle)
		text := turnPrompt
		if i > 1 {
			text = "nudge " + strings.Repeat("!", i)
		}
		return g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-cause"), text)
	}
	sent := g.clock.Now()
	for i := 1; i <= 2*MaxStagePrompts; i++ { // a compaction at the seventh: the next prompt past the budget starts fresh
		if _, err := send(i); err != nil {
			t.Fatalf("prompt %d: %v", i, err)
		}
	}
	g.metaRollout(lateSID, sent.Add(-time.Hour))
	g.addRollout(lateSID, rolloutUserMessage(sent.Add(time.Second), turnPrompt), rolloutSubAgent(sent.Add(10*time.Second), lateHelper))
	g.lateRefusal(sent)
	starts, prompts := len(g.h.startCalls()), len(g.h.promptTexts())
	_, err := send(2*MaxStagePrompts + 1)
	if !errors.Is(err, agents.ErrCodexRefused) || !errors.Is(err, errRefusedRole) {
		t.Fatalf("Send = %v, want the refusal (agents.ErrCodexRefused, errRefusedRole)", err)
	}
	if got := g.h.startCalls()[starts:]; len(got) != 0 {
		t.Fatalf("started %+v, want nothing", got)
	}
	if n := len(g.h.promptTexts()); n != prompts {
		t.Fatalf("%d prompts after %d, want nothing typed", n, prompts)
	}
}

// The T6 fix-1 review's P2-4: before a Codex role of a task starts or gets
// a text, a read of the task's Codex sessions that fails is a wait, never
// clear (codexClear): with the task's owner or liaison row unread
// (taskRows) or a row's sessions unread (rowsRefused), a launch of a Codex
// role starts nothing and a text into a live one types nothing, each
// answering a *WaitError; once the reads are back, the launch starts the
// role on Codex (the task's sessions hold no refusal).
func TestAnUnreadCodexSessionOfATaskIsAWait(t *testing.T) {
	for _, read := range []string{"rows", "sessions"} {
		t.Run(read, func(t *testing.T) {
			g := newRig(t)
			g.launch("fx-cause") // the task's live Codex session, which holds no refusal
			g.failRead(read)
			a := g.begin(g.task, "plan")
			starts, prompts := len(g.h.startCalls()), len(g.h.promptTexts())
			err := g.r.Launch(g.ctx, g.task, a, g.claimed(), g.roles("fx-critic"))
			if w, ok := errors.AsType[*WaitError](err); !ok || !strings.Contains(w.What, "magnum factory codex-never") {
				t.Fatalf("Launch = %v, want a wait naming its way out", err)
			}
			_, err = g.r.Send(g.ctx, g.task, g.attempt, g.role("fx-cause"), turnPrompt)
			if _, ok := errors.AsType[*WaitError](err); !ok {
				t.Fatalf("Send = %v, want a wait", err)
			}
			if got := g.h.startCalls()[starts:]; len(got) != 0 {
				t.Fatalf("started %+v while the task's Codex sessions cannot be read, want nothing", got)
			}
			if n := len(g.h.promptTexts()); n != prompts {
				t.Fatalf("%d prompts after %d while the task's Codex sessions cannot be read, want nothing typed", n, prompts)
			}
			if runs, err := g.r.RunsAs(g.task, g.role("fx-critic")); err != nil || runs.AgentKind() != agents.KindCodex {
				t.Fatalf("fx-critic runs as %q (%v), want itself: a read that fails is no refusal either", runs.Name, err)
			}
			g.liftReads()
			if err := g.r.Launch(g.ctx, g.task, a, g.claimed(), g.roles("fx-critic")); err != nil {
				t.Fatalf("Launch once the reads are back: %v", err)
			}
			if got := g.h.startCalls()[starts:]; len(got) != 1 || got[0].Kind != agents.KindCodex {
				t.Fatalf("started %+v, want fx-critic on Codex", got)
			}
		})
	}
}

// The T6 fix-1 review's P2-4 for a fixer on Codex (fixerClear): with its
// work's fix row unread, or a row's sessions unread, it waits (a
// *WaitError), nothing started, whether or not the work belongs to a
// task; a fix row not there yet is no wait.
func TestACodexFixerWhoseWorksSessionsCannotBeReadWaits(t *testing.T) {
	for _, tc := range []struct {
		read      string
		ofTask    bool
		noFixRow  bool
		wantStart bool
	}{
		{read: "fix-row"}, {read: "sessions"}, {read: "rows", ofTask: true}, {read: "sessions", ofTask: true},
		{read: "", noFixRow: true, wantStart: true},
	} {
		name := cmpText(tc.read, "no fault")
		if tc.ofTask {
			name += ", of a task"
		}
		if tc.noFixRow {
			name += ", no fix row yet"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.launch("fx-cause") // the task's live Codex session, which holds no refusal
			g.fixerIdentity()
			w, err := g.reg.EnsurePRWork(g.ctx, "example/shop", 7)
			if err != nil {
				t.Fatal(err)
			}
			if tc.ofTask {
				if err := g.reg.UpdatePRWork(g.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Task(g.task.ID) }); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.noFixRow {
				g.fixRow(w.ID, "example/shop", 7, fixerHead)
			}
			role := g.role(config.FactoryFixerRole)
			role.Kind, role.Model, role.Identity = agents.KindCodex, "", "fixer-app"
			if tc.read != "" {
				g.failRead(tc.read)
			}
			err = g.r.fixerClear(g.ctx, w.ID, role)
			if tc.wantStart {
				if err != nil {
					t.Fatalf("fixerClear = %v, want clear", err)
				}
				return
			}
			if w, ok := errors.AsType[*WaitError](err); !ok || !strings.Contains(w.What, "magnum codex-flag set") {
				t.Fatalf("fixerClear = %v, want a wait naming its way out", err)
			}
			starts := len(g.h.startCalls())
			_, err = g.r.StartFixer(g.ctx, FixerStart{Work: w.ID, Key: "example/shop#7", Checkout: g.copy, Role: role, Cycle: 1,
				Input: agents.FixPromptInput{HeadRef: "fix-totals", OwnPR: true}})
			if _, ok := errors.AsType[*WaitError](err); !ok {
				t.Fatalf("StartFixer = %v, want a wait", err)
			}
			if got := g.h.startCalls()[starts:]; len(got) != 0 {
				t.Fatalf("started %+v, want no fixer", got)
			}
		})
	}
}

// The T6 review's P3-5: a fixer on Codex of a PR whose work belongs to a
// task reads the task's Codex sessions too, not only the fix row's: one
// whose helper refused unread starts no Codex fixer, puts the task's Codex
// roles on their fallbacks, and is told on the session's surface. A work
// whose task cannot be read waits (a *WaitError), nothing started.
func TestACodexFixerOfATasksPRReadsTheTasksCodexSessionsFirst(t *testing.T) {
	for _, unread := range []bool{false, true} {
		t.Run(map[bool]string{false: "the task's session refused", true: "the work's task unread"}[unread], func(t *testing.T) {
			g, sent := lateStage(t, "herdr")
			g.fixerIdentity()
			g.lateRefusal(sent)
			w, err := g.reg.EnsurePRWork(g.ctx, "example/shop", 7)
			if err != nil {
				t.Fatal(err)
			}
			if err := g.reg.UpdatePRWork(g.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Task(g.task.ID) }); err != nil {
				t.Fatal(err)
			}
			g.fixRow(w.ID, "example/shop", 7, fixerHead)
			role := g.role(config.FactoryFixerRole)
			role.Kind, role.Model, role.Identity = agents.KindCodex, "", "fixer-app"
			if unread {
				g.failRead("work")
			}
			starts := len(g.h.startCalls())
			_, err = g.r.StartFixer(g.ctx, FixerStart{Work: w.ID, Key: "example/shop#7", Checkout: g.copy, Role: role, Cycle: 1,
				Input: agents.FixPromptInput{HeadRef: "fix-totals", OwnPR: true}})
			if got := g.h.startCalls()[starts:]; len(got) != 0 {
				t.Fatalf("started %+v, want no fixer", got)
			}
			if unread {
				if _, ok := errors.AsType[*WaitError](err); !ok {
					t.Fatalf("StartFixer = %v, want a wait", err)
				}
				return
			}
			if !errors.Is(err, agents.ErrCodexRefused) {
				t.Fatalf("StartFixer = %v, want nothing started on Codex, agents.ErrCodexRefused", err)
			}
			g.refusedOff(g.observe(), "fx-cause", g.owner(), SurfaceSession, "-")
		})
	}
}

// The T6 fix-1 review's P3-4 in the factory: a task's Codex session whose
// rollout cannot be read (agents' SessionRefusal's error) is a wait, never
// clear: a launch of another Codex role of the task starts nothing and
// answers a *WaitError, and no fallback takes the role; once the rollout
// reads again, the launch starts the role on Codex.
func TestATaskSessionWhoseRolloutCannotBeReadIsAWait(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file with no permissions")
	}
	g, _ := lateStage(t, "herdr")
	paths, err := filepath.Glob(filepath.Join(g.codexHome, "sessions", "*", "*", "*", "rollout-*-"+lateSID+".jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("the rollout of %s: %v %v", lateSID, paths, err)
	}
	if err := os.Chmod(paths[0], 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(paths[0], 0o600) })
	a := g.begin(g.task, "plan")
	starts := len(g.h.startCalls())
	err = g.r.Launch(g.ctx, g.task, a, g.claimed(), g.roles("fx-critic"))
	if _, ok := errors.AsType[*WaitError](err); !ok {
		t.Fatalf("Launch = %v, want a wait", err)
	}
	if got := g.h.startCalls()[starts:]; len(got) != 0 {
		t.Fatalf("started %+v while a Codex session's rollout cannot be read, want nothing", got)
	}
	if runs, err := g.r.RunsAs(g.task, g.role("fx-critic")); err != nil || runs.AgentKind() != agents.KindCodex {
		t.Fatalf("fx-critic runs as %q (%v), want itself: an unknown read is no refusal either", runs.Name, err)
	}
	if err := os.Chmod(paths[0], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Launch(g.ctx, g.task, a, g.claimed(), g.roles("fx-critic")); err != nil {
		t.Fatalf("Launch once the rollout reads again: %v", err)
	}
	if got := g.h.startCalls()[starts:]; len(got) != 1 || got[0].Kind != agents.KindCodex {
		t.Fatalf("started %+v, want fx-critic on Codex", got)
	}
}
