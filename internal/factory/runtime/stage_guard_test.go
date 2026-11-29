package runtime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
)

// The rows of the engine's stage check (GuardStages; the review of
// f3c5bee6, P2): every step the runtime takes on its own with a stage role
// on Codex asks it first (mayRestart): the lost pane's recovery, each step
// of a hung turn's climb and RecoverLost. A check that refuses stops the
// step for good; one that holds keeps it due, and it runs once the check
// lets it go; a role of another kind never asks it.

// stageCheck is a check the rig gives the runtime (GuardStages): its answer
// (nil lets every step go) and the roles it was asked for.
type stageCheck struct {
	mu    sync.Mutex
	err   error
	asked []string
}

func (c *stageCheck) guard(_ context.Context, _ registry.Task, role config.Role) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, role.Name)
	return c.err
}

func (c *stageCheck) answer(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = err
}

func (c *stageCheck) askedFor() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

// The check's two answers that stop a step: a refusal (a PR the task's
// work is tied to is flagged) and a hold (the flag cannot be read).
var stageAnswers = []struct {
	name  string
	err   error
	holds bool
}{
	{"refuses", errors.New("it runs on Codex, and example/shop#7 is flagged (Codex flagged · judge claude-judge): Codex never works on it again"), false},
	{"holds", &WaitError{Who: "codex flag", What: "whether Codex flagged example/shop#7 cannot be read (magnum's registry: database is locked): " +
		"its Codex work waits until it can"}, true},
}

// codexSID is the conversation of the rig's Codex role.
const codexSID = "11111111-1111-4111-8111-111111111111"

// checked gives the rig's runtime a stage check that lets every step go.
func (g *rig) checked() *stageCheck {
	c := &stageCheck{}
	g.r.GuardStages(c.guard)
	return c
}

// A lost pane of a Codex role is not recovered while the check refuses or
// holds: a refusal stops it for good, a hold keeps it due, and it runs once
// the check lets it go.
func TestTheStageCheckStopsALostCodexPanesRecovery(t *testing.T) {
	for _, ans := range stageAnswers {
		t.Run(ans.name, func(t *testing.T) {
			g := newRig(t)
			c := g.checked()
			g.launch("fx-cause")
			g.h.setSession(g.agent("fx-cause"), codexSID)
			g.send("fx-cause", "work on the task")
			g.observeN(2)
			starts := len(g.h.startCalls())
			c.answer(ans.err)
			g.h.losePane(g.agent("fx-cause"))
			g.observe()
			g.quietHour()
			if n := len(g.h.startCalls()); n != starts {
				t.Fatalf("%d starts while the check %s, want no recovery", n-starts, ans.name)
			}
			if !slices.Contains(c.askedFor(), "fx-cause") {
				t.Fatalf("the check was asked for %v, want fx-cause", c.askedFor())
			}
			c.answer(nil)
			g.clock.Add(NoProgressAfter)
			g.watchdog()
			g.observe()
			switch n := len(g.h.startCalls()); {
			case ans.holds && n != starts+1:
				t.Fatalf("%d starts once the hold lifted, want the recovery that stayed due", n-starts)
			case !ans.holds && n != starts:
				t.Fatalf("%d starts after a refusal, want none ever", n-starts)
			}
		})
	}
}

// hungCodexTurn is a turn of fx-cause that hangs, its watchdog one step
// short of the climb's first step.
func (g *rig) hungCodexTurn(first string) {
	g.t.Helper()
	g.launch("fx-cause")
	g.h.setSession(g.agent("fx-cause"), codexSID)
	g.send("fx-cause", first)
	g.observe()
	g.h.screen(g.agent("fx-cause"), "Bash(bin/rspec spec/models/user_spec.rb)\nrunning rspec\n")
	g.clock.Add(g.role("fx-cause").Timeout.Duration - NoProgressAfter)
	g.watchdog()
}

// climbed takes the climb's first n steps of the hung Codex turn: the
// nudge, the resume, the fresh session.
func (g *rig) climbed(n int) {
	g.t.Helper()
	for i := range n {
		g.clock.Add(NoProgressAfter)
		g.watchdog()
		if i > 0 { // a new session that hangs again
			g.h.screen(g.agent("fx-cause"), "resumed\nrunning rspec\n")
			g.watchdog()
		}
	}
}

// Each step of a hung Codex turn's climb (1: the nudge, 2: the resume, 3:
// the fresh session) waits while the check refuses or holds: no prompt and
// no start; a held step runs once the check lets it go.
func TestTheStageCheckStopsEachClimbStepOfAHungCodexTurn(t *testing.T) {
	for step := 1; step <= 3; step++ {
		for _, ans := range stageAnswers {
			t.Run(ans.name+" step "+string(rune('0'+step)), func(t *testing.T) {
				g := newRig(t)
				c := g.checked()
				g.hungCodexTurn("find the cause")
				g.climbed(step - 1)
				starts, prompts := len(g.h.startCalls()), len(g.h.promptTexts())
				c.answer(ans.err)
				g.clock.Add(NoProgressAfter)
				g.watchdog()
				g.clock.Add(NoProgressAfter)
				g.watchdog()
				if s, p := len(g.h.startCalls()), len(g.h.promptTexts()); s != starts || p != prompts {
					t.Fatalf("step %d while the check %s: %d starts, %d prompts, want none", step, ans.name, s-starts, p-prompts)
				}
				if !ans.holds {
					return
				}
				c.answer(nil)
				g.watchdog()
				if s, p := len(g.h.startCalls()), len(g.h.promptTexts()); s == starts && p == prompts {
					t.Fatalf("step %d did not run once the hold lifted", step)
				}
			})
		}
	}
}

// RecoverLost of a Codex role a recovery left with no turn (after a
// restart) starts nothing while the check refuses or holds: a refusal is
// errRefusedRole, a hold its *WaitError and the role stays due, recovered
// by the watchdog once the check lets it go.
func TestTheStageCheckStopsRecoverLostOfACodexRole(t *testing.T) {
	for _, ans := range stageAnswers {
		t.Run(ans.name, func(t *testing.T) {
			g := newRig(t)
			g.checked()
			g.hungCodexTurn("find the cause")
			g.climbed(1)
			stepFaults[1].inject(g) // the resume's start fails, after the quit: the turn is left to a recovery
			g.clock.Add(NoProgressAfter)
			g.watchdog()
			g.h.startErr = nil
			g.restart()
			c := g.checked() // the new runtime's check, as New gives it
			c.answer(ans.err)
			starts := len(g.h.startCalls())
			err := g.r.RecoverLost(g.ctx, g.task, g.attempt, g.role("fx-cause"))
			if _, wait := errors.AsType[*WaitError](err); (ans.holds && !wait) || (!ans.holds && !errors.Is(err, errRefusedRole)) {
				t.Fatalf("RecoverLost = %v while the check %s", err, ans.name)
			}
			if n := len(g.h.startCalls()); n != starts {
				t.Fatalf("%d starts from RecoverLost while the check %s, want none", n-starts, ans.name)
			}
			c.answer(nil)
			g.watchdog() // the due role's reading, then its recovery NoProgressAfter later
			g.clock.Add(NoProgressAfter)
			g.watchdog()
			switch n := len(g.h.startCalls()); {
			case ans.holds && n != starts+1:
				t.Fatalf("%d starts once the hold lifted, want the recovery that stayed due", n-starts)
			case !ans.holds && n != starts:
				t.Fatalf("%d starts after a refusal, want none ever", n-starts)
			}
		})
	}
}

// A Claude role goes on under a check that refuses everything: its lost
// pane is recovered, and the check is never asked for it.
func TestTheStageCheckNeverStopsAClaudeRole(t *testing.T) {
	g := newRig(t)
	c := g.checked()
	c.answer(stageAnswers[0].err)
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	g.send("fx-repro", "reproduce the bug")
	g.observeN(2)
	starts := len(g.h.startCalls())
	g.h.losePane(g.agent("fx-repro"))
	g.observe()
	if n := len(g.h.startCalls()); n != starts+1 {
		t.Fatalf("%d starts after fx-repro's pane was lost, want its recovery", n-starts)
	}
	if asked := c.askedFor(); len(asked) != 0 {
		t.Fatalf("the check was asked for %v, want never for a Claude role", asked)
	}
}

// The continuation on a fallback model is a step of the runtime's own (the
// GO review of b4a918ce, P3-2): a turn of fx-cause on Codex, whose kind can
// switch models, ends on its model's own limit while the stage check
// refuses or holds. The session is switched, but no continuation goes: the
// role pauses, as for a continuation that never left, and the stage's
// prompt to go on asks the check.
func TestTheStageCheckStopsAFallbackModelsContinuation(t *testing.T) {
	for _, ans := range stageAnswers {
		t.Run(ans.name, func(t *testing.T) {
			g := newRig(t)
			k := g.cfg.Kinds[config.KindCodex]
			k.SwitchModel, k.FallbackModels = "/model {model}", []string{"sonnet"}
			g.cfg.Kinds[config.KindCodex] = k
			g.restart()
			c := g.checked()
			g.launch("fx-cause")
			g.h.setSession(g.agent("fx-cause"), codexSID)
			first := g.send("fx-cause", "work on the task")
			g.observe()
			g.h.onRun = func(f *fakeHerdr, pane, command string) {
				if command == "/model sonnet" {
					f.screens[pane] = "Switched.\nSonnet 5 | copy | 12% context\n"
				}
			}
			c.answer(ans.err)
			g.h.screen(g.agent("fx-cause"), "You've hit your Opus limit · resets 3:45pm\n")
			g.h.setStatus(g.agent("fx-cause"), herdr.StatusIdle)
			evs := g.observeN(2)
			if runs := g.h.runCalls(); !slices.ContainsFunc(runs, func(c paneRunCall) bool { return c.Command == "/model sonnet" }) {
				t.Fatalf("pane runs %+v, want the switch to sonnet", runs)
			}
			for _, p := range g.h.promptTexts() {
				if strings.Contains(p, "switched this session to sonnet") {
					t.Fatalf("the continuation %q went while the check %s", p, ans.name)
				}
			}
			if len(evs) != 1 || evs[0].Kind != EventPaused || evs[0].RunID != first || evs[0].Role != "fx-cause" {
				t.Fatalf("events %+v, want fx-cause's limited run paused", evs)
			}
			if !slices.Contains(c.askedFor(), "fx-cause") {
				t.Fatalf("the check was asked for %v, want fx-cause", c.askedFor())
			}
		})
	}
}
