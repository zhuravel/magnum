package agents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// shimStart is what a scripted agent does when its launch line runs: the
// status it reports ("" none), the screen it shows and the name of its
// process (the kind when ""; it is started as the kind).
type shimStart struct {
	status terminal.Status
	screen string
	proc   string
}

// script makes the shim env's panes run the agents a test launches: a
// launch line of a kind in starts puts that kind in the pane's foreground,
// showing its screen and reporting its status; a paste has the pane's agent
// report each of onPaste in turn; a key goes to onKey, when set.
func script(b *shellBackend, starts map[string]shimStart, onPaste []terminal.Status, onKey func(pane, key string)) {
	var mu sync.Mutex
	kinds := map[string]string{}
	b.onRun = func(pane, line string) {
		kind, _, _ := strings.Cut(strings.TrimLeft(line, " "), " ") // a shell skips the leading blanks
		st, ok := starts[kind]
		if !ok {
			return
		}
		mu.Lock()
		kinds[pane] = kind
		mu.Unlock()
		b.SetForeground(pane, terminal.Proc{PID: 7000, Name: cmp.Or(st.proc, kind), Argv: []string{kind}})
		if st.screen != "" {
			show(b, pane, st.screen)
		}
		if st.status != "" {
			b.SetStatus(pane, kind, st.status)
		}
	}
	b.OnInput(func(pane string, typed []string) {
		for _, in := range typed {
			switch {
			case strings.HasPrefix(in, "paste:"):
				mu.Lock()
				kind := kinds[pane]
				mu.Unlock()
				for _, st := range onPaste {
					b.SetStatus(pane, kind, st)
				}
			case strings.HasPrefix(in, "key:") && onKey != nil:
				onKey(pane, strings.TrimPrefix(in, "key:"))
			}
		}
	})
}

// show puts screen alone on the pane's visible screen, the rows above it
// blank.
func show(b *shellBackend, pane, screen string) {
	b.Print(pane, strings.Repeat("\n", terminaltest.ScreenRows)+screen)
}

// atRest are both agents of the core roles starting idle at their
// composers.
var atRest = map[string]shimStart{
	KindCodex:  {status: terminal.StatusIdle, screen: codexIdleScreen},
	KindClaude: {status: terminal.StatusIdle, screen: claudeIdleScreen},
}

// sends counts the Send calls b got.
func sends(b *shellBackend) int {
	return len(slices.DeleteFunc(b.Calls(), func(c terminaltest.Call) bool { return c.Method != "Send" }))
}

// StartAgent launches an agent over the shim as over herdr: the kind as its
// command word (a shell function of that name runs, as the operator's codex
// wrapper does) and its args in single quotes, typed once into the pane's
// idle shell; the session goes live under its name, idle as the agent
// reports, and the snapshot names the agent from the row.
func TestStartAgentLaunchesOverTheTerminalShim(t *testing.T) {
	e, b := newShimEnv(t)
	script(b, atRest, nil, nil)
	ws := e.started()
	want := `run: claude '--name' 'PR #11920 claude-review - talkable' '--model' 'opus' '--effort' 'high' '--strict-mcp-config'`
	if typed := b.Typed(ws.Panes[RoleClaude]); len(typed) != 1 || typed[0] != want {
		t.Fatalf("typed into the review's pane %q, want the launch line once: %q", typed, want)
	}
	if typed := b.Typed(ws.Panes[RoleJudge]); len(typed) == 0 || !strings.HasPrefix(typed[0], "run: codex '-c' 'model_reasoning_effort=xhigh' ") {
		t.Fatalf("typed into the judge's pane %q, want codex's launch line first", typed)
	}
	snap, err := e.m.d.Herdr.Snapshot(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Role{RoleJudge, RoleClaude} {
		s := e.session(r)
		a, ok := snap.AgentByName(store.Deref(s.AgentName))
		if s.State != store.SessionLive || store.Deref(s.AgentStatus) != "idle" || store.Deref(s.HerdrPaneID) != ws.Panes[r] || !ok || a.PaneID != ws.Panes[r] {
			t.Fatalf("%s session %+v, its agent %+v (%v); want live and idle in %s, named in the snapshot", r, s, a, ok, ws.Panes[r])
		}
	}
}

// A launch line longer than a terminal line before the shell's line editor
// runs (a Codex judge's -c overrides can pass 1,500 bytes) goes in whole,
// after the shell ran the driver's probe.
func TestALongLaunchLineGoesInAfterTheShellsProbe(t *testing.T) {
	e, b := newShimEnv(t)
	script(b, atRest, nil, nil)
	ws := e.workspace()
	role := e.spec(RoleJudge)
	role.Args = append(role.Args, "-c", "developer_instructions="+strings.Repeat("x", 1200))
	if err := e.m.StartAgent(e.ctx, e.pr, role, ws.Panes[RoleJudge], ""); err != nil {
		t.Fatal(err)
	}
	typed := b.Typed(ws.Panes[RoleJudge])
	if len(typed) < 2 || !probePrint.MatchString(strings.TrimPrefix(typed[0], "run:")) || !strings.HasPrefix(typed[1], "run: codex ") ||
		!strings.Contains(typed[1], strings.Repeat("x", 1200)+"'") {
		t.Fatalf("typed %q, want the probe, then the whole launch line", typed)
	}
	if s := e.session(RoleJudge); s.State != store.SessionLive {
		t.Fatalf("judge session %+v, want live", s)
	}
}

// A pane the shim finds busy at the launch (agent_pane_busy: the shell still
// runs its rc files) is retried as on herdr: the start waits, checks the
// idle shell again and launches once.
func TestStartAgentOverTheShimRetriesABusyPane(t *testing.T) {
	e, b := newShimEnv(t)
	script(b, atRest, nil, nil)
	ws := e.workspace()
	pane := ws.Panes[RoleJudge]
	b.mu.Lock()
	b.busyAt = map[string]int{pane: 2} // WaitIdleShell's Process finds the idle shell, the start's a program
	b.mu.Unlock()
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""); err != nil {
		t.Fatal(err)
	}
	if typed := slices.DeleteFunc(b.Typed(pane), func(s string) bool { return !strings.HasPrefix(s, "run: codex ") }); len(typed) != 1 {
		t.Fatalf("launch lines %q, want one", typed)
	}
	if recs := e.logs.records("busy (attempt 1/"); len(recs) != 1 {
		t.Fatalf("logs %q, want the retry said", e.logs.all())
	}
	if s := e.session(RoleJudge); s.State != store.SessionLive {
		t.Fatalf("judge session %+v, want live", s)
	}
}

// A Claude that comes up blocked on its first-launch trust dialog is
// agent_not_ready over the shim, and the trust fallback reads its screen by
// the agent's name, moves to the trust option, reads it again and confirms;
// the agent, idle at its composer, goes live.
func TestStartAgentOverTheShimAnswersTheTrustDialog(t *testing.T) {
	e, b := newShimEnv(t)
	ws := e.workspace()
	pane := ws.Panes[RoleClaude]
	script(b, map[string]shimStart{KindClaude: {status: terminal.StatusBlocked, screen: claudeTrustScreen}}, nil, func(p, key string) {
		switch key {
		case "down":
			show(b, p, claudeYesSelected)
		case "enter":
			show(b, p, claudeIdleScreen)
			b.SetStatus(p, KindClaude, terminal.StatusIdle)
		}
	})
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), pane, ""); err != nil {
		t.Fatal(err)
	}
	if typed := b.Typed(pane); len(typed) != 3 || !strings.HasPrefix(typed[0], "run: claude ") || typed[1] != "key:down" || typed[2] != "key:enter" {
		t.Fatalf("typed %q, want the launch, then down and enter", typed)
	}
	if s := e.session(RoleClaude); s.State != store.SessionLive || store.Deref(s.AgentStatus) != "idle" {
		t.Fatalf("session %+v, want live and idle", s)
	}
	if n := len(e.trustEvents()); n != 1 {
		t.Fatalf("trust events = %d, want 1", n)
	}
}

// A native Claude Code runs as a process named by its version (2.1.336),
// started as claude, and reports app claude: over the shim it starts and
// goes live as a process named claude does, and the snapshot names it.
func TestStartAgentOverTheShimFindsAClaudeNamedByItsVersion(t *testing.T) {
	e, b := newShimEnv(t)
	script(b, map[string]shimStart{KindClaude: {status: terminal.StatusIdle, screen: claudeIdleScreen, proc: "2.1.336"}}, nil, nil)
	pane := e.workspace().Panes[RoleClaude]
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), pane, ""); err != nil {
		t.Fatal(err)
	}
	s := e.session(RoleClaude)
	snap, err := e.m.d.Herdr.Snapshot(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := snap.AgentByName(store.Deref(s.AgentName)); s.State != store.SessionLive || !ok || a.PaneID != pane || a.Agent != KindClaude {
		t.Fatalf("session %+v, its agent %+v (%v); want live, a claude named in the snapshot in %s", s, a, ok, pane)
	}
}

// While a session starts, its row names its pane only once its kind runs
// there: a snapshot taken while the pane runs another program (the shell's
// rc files running mise) has no agent of that name, so a start never adopts
// what it did not launch. Once the agent runs, it is named.
func TestAStartingSessionNamesItsPaneOnlyOnceItsKindRuns(t *testing.T) {
	e, b := newShimEnv(t)
	script(b, atRest, nil, nil)
	pane := e.workspace().Panes[RoleClaude]
	launch := b.onRun
	var during []string
	b.onRun = func(p, line string) {
		if p == pane && strings.HasPrefix(line, "claude ") {
			b.SetForeground(p, terminal.Proc{PID: 6000, Name: "mise", Argv: []string{"mise", "hook-env"}})
			snap, err := e.m.d.Herdr.Snapshot(e.ctx)
			if err != nil {
				t.Errorf("snapshot during the launch: %v", err)
			}
			for _, a := range snap.Agents {
				during = append(during, a.Name+"@"+a.PaneID)
			}
		}
		launch(p, line)
	}
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), pane, ""); err != nil {
		t.Fatal(err)
	}
	if len(during) != 0 {
		t.Fatalf("the snapshot while mise ran named the agents %q, want none", during)
	}
	snap, err := e.m.d.Herdr.Snapshot(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := snap.AgentByName(store.Deref(e.session(RoleClaude).AgentName)); !ok || a.PaneID != pane {
		t.Fatalf("the agent once claude runs: %+v (%v), want it named in %s", a, ok, pane)
	}
}

// hcEnvTraits are herdr-core's traits as the shim env needs them: a Send
// only into a program at rest (Traits.SendsOnlyAtRest).
var hcEnvTraits = terminal.Traits{Splits: true, IDsSurviveRestart: true, StatusTimes: true, SendsOnlyAtRest: true}

// tellingAtWork is a shim env of traits tr whose review agent is at work on
// a prompt magnum sent: it returns the env, the backend, the review's pane
// and its run. onKey gets each key pressed in a pane.
func tellingAtWork(t *testing.T, tr terminal.Traits, onKey func(pane, key string)) (*env, *shellBackend, string, store.Run) {
	t.Helper()
	e, b := newShimEnvWith(t, tr)
	script(b, atRest, []terminal.Status{terminal.StatusWorking}, onKey)
	ws := e.started()
	tx := e.claudeTranscript()
	id, err := e.m.Prompt(e.ctx, e.pr, RoleClaude, store.RunInitial, "/code-review https://x high")
	if err != nil {
		t.Fatal(err)
	}
	// The agent took the prompt, as its transcript shows: the proof the
	// prompt's delivery record waits for before a note may follow it.
	tx.add(humanPrompt(e.clock.Now(), "/code-review https://x high"))
	run := e.run1(id)
	if run.State != store.RunWorking {
		t.Fatalf("run %+v, want working", run)
	}
	return e, b, ws.Panes[RoleClaude], run
}

// keyed is what was pressed or pasted into pane since its n-th input.
func keyed(b *shellBackend, pane string, n int) []string { return b.Typed(pane)[n:] }

// Tell's text (a reviewer's time-up call) reaches an agent at work over the shim. Where the backend's Send
// looks at the status again right before its Enter (Rex), it goes as over
// herdr, with no key pressed. Where Send types only at rest
// (Traits.SendsOnlyAtRest, herdr-core), Tell presses esc first and types
// the text once the agent is at rest, the log saying so; meanwhile the
// observe pass holds the run's turn going, so the rest the interrupt brings
// never ends the run before the text is typed.
func TestTellOverTheShimStopsAnAgentAtWorkOnlyWhereSendTypesAtRestAlone(t *testing.T) {
	for _, onlyAtRest := range []bool{false, true} {
		t.Run(fmt.Sprintf("sends only at rest %v", onlyAtRest), func(t *testing.T) {
			var (
				e       *env
				b       *shellBackend
				obs     []Observation
				holding []bool // whether the observe pass held the turn at each Enter
			)
			tr := hcEnvTraits
			tr.SendsOnlyAtRest = onlyAtRest
			e, b, pane, run := tellingAtWork(t, tr, func(pane, key string) {
				if key == "enter" && e != nil { // e is nil during the Prompt that set the run to work
					holding = append(holding, e.m.isTelling(e.session(RoleClaude).ID))
				}
				if key != "esc" {
					return
				}
				// The interrupt ends the turn: passes CompletionGap apart see the agent at rest.
				b.SetStatus(pane, KindClaude, terminal.StatusIdle)
				for range CompletionIdleTicks + 1 {
					e.clock.Add(CompletionGap + time.Second)
					obs = append(obs, e.observe()[RoleClaude])
				}
			})
			n, before := sends(b), len(b.Typed(pane))
			if err := e.m.Tell(e.ctx, run, "Your time is up: write your report now."); err != nil || sends(b) != n+1 {
				t.Fatalf("Tell to an agent at work = %v after %d more sends, want it sent once", err, sends(b)-n)
			}
			want := []string{"paste:Your time is up: write your report now.", "key:enter"}
			if onlyAtRest {
				want = append([]string{"key:esc"}, want...)
			}
			if got := keyed(b, pane, before); !slices.Equal(got, want) {
				t.Fatalf("typed %q, want %q", got, want)
			}
			if onlyAtRest && len(obs) == 0 {
				t.Fatal("no observe pass ran while Tell waited: the test proves nothing")
			}
			if len(holding) == 0 || holding[len(holding)-1] != onlyAtRest {
				t.Fatalf("the turn held at the text's Enter: %v, want %v (no hold where no interrupt is pressed)", holding, onlyAtRest)
			}
			for i, o := range obs {
				if o.Kind == ObsCompleted || o.Session.IdleTicks != 0 {
					t.Fatalf("observe pass %d while Tell waited = kind %q, idle_ticks %d: the interrupt's rest ended the run", i+1, o.Kind, o.Session.IdleTicks)
				}
			}
			if r := e.run1(run.ID); r.State != store.RunWorking || e.m.isTelling(*run.SessionID) {
				t.Fatalf("after Tell the run is %s, telling %v; want it at work on the text, the hold let go", r.State, e.m.isTelling(*run.SessionID))
			}
			if said := len(e.logs.records("pressed the interrupt (esc)")) > 0; said != onlyAtRest {
				t.Fatalf("the log says the interrupt was pressed: %v, want %v", said, onlyAtRest)
			}
		})
	}
}

// An agent that does not come to rest after the interrupt gets nothing
// typed: Tell fails with agent_not_ready (the factory's ledger counts that
// as never sent), the log says the interrupt was pressed and nothing was
// typed, and the hold is let go, the run still at work.
func TestTellTypesNothingIntoAnAgentTheInterruptDidNotStop(t *testing.T) {
	e, b, pane, run := tellingAtWork(t, hcEnvTraits, nil)
	n, before := sends(b), len(b.Typed(pane))
	err := e.m.Tell(e.ctx, run, "Your time is up: write your report now.")
	if !herdr.IsCode(err, herdr.CodeAgentNotReady) || sends(b) != n {
		t.Fatalf("Tell to an agent that stays at work = %v after %d more sends, want agent_not_ready and no Send", err, sends(b)-n)
	}
	if got := keyed(b, pane, before); !slices.Equal(got, slices.Concat([]string{"key:esc"}, claudeStopAgents, []string{"key:esc"})) {
		t.Fatalf("typed %q, want esc, the keys that stop claude's background agents and esc again, no text", got)
	}
	if rs := e.logs.records("pressed the interrupt (esc)"); len(rs) != 1 || !strings.Contains(rs[0].line, "typed nothing") {
		t.Fatalf("log %q, want one line that says the interrupt was pressed and nothing typed", e.logs.lines)
	}
	if r := e.run1(run.ID); r.State != store.RunWorking || e.m.isTelling(*run.SessionID) {
		t.Fatalf("after Tell the run is %s, telling %v; want it at work, the hold let go", r.State, e.m.isTelling(*run.SessionID))
	}
}

// claudeStopAgents are the claude kind's stop_agents_keys as they are typed.
var claudeStopAgents = []string{"key:ctrl+x", "key:ctrl+k", "key:ctrl+x", "key:ctrl+k"}

// The live case (2026-12-31): a push cut a reviewer's turn short, its three
// background agents worked on, and Claude Code reported working for their
// four minutes, so the note that asks to stop them was refused and the
// restart's prompt after it. Tell stops them with the kind's
// stop_agents_keys and types the note. It leaves them alone, and the note
// untyped, when the kind has no such keys and when a person's prompt began
// the turn they hold; a Nudge, whose text lets the agent keep them, always
// does.
func TestTellStopsTheBackgroundAgentsThatKeepAnInterruptedClaudeAtWork(t *testing.T) {
	const note = "Stop every background task you started with TaskStop and do nothing else."
	esc := []string{"key:esc"}
	for _, c := range []struct {
		name  string
		setup func(e *env)
		atEsc func(e *env)
		tell  func(e *env, run store.Run) error
		want  []string
		told  bool
	}{
		{"told", nil, nil, nil, slices.Concat(esc, claudeStopAgents, []string{"paste:" + note, "key:enter"}), true},
		{"a kind without the keys", func(e *env) {
			k := e.cfg.Kinds[KindClaude]
			k.StopAgentsKeys = nil
			e.cfg.Kinds[KindClaude] = k
		}, nil, nil, esc, false},
		{"a person's turn", func(e *env) {
			tr := &transcript{t: e.t, path: filepath.Join(e.m.d.ClaudeDir, "projects", claudeProject, claudeSID+".jsonl")}
			tr.add(humanPrompt(e.clock.Now().Add(time.Minute), "wait, what did you find so far?"))
		}, nil, nil, esc, false},
		{"another conversation, which a person resumed", nil, func(e *env) {
			if err := e.st.UpdateSession(e.ctx, e.session(RoleClaude).ID, func(u *store.SessionUpdate) { u.Set("session_id", codexSID) }); err != nil {
				e.t.Error(err)
			}
		}, nil, esc, false},
		{"a nudge", nil, nil, func(e *env, run store.Run) error { return e.m.Nudge(e.ctx, run, note) }, esc, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var e *env
			var b *shellBackend
			e, b, pane, run := tellingAtWork(t, hcEnvTraits, func(pane, key string) {
				switch {
				case key == "ctrl+k":
					b.SetStatus(pane, KindClaude, terminal.StatusDone)
				case key == "esc" && c.atEsc != nil:
					c.atEsc(e)
				}
			})
			if c.setup != nil {
				c.setup(e)
			}
			tell := c.tell
			if tell == nil {
				tell = func(e *env, run store.Run) error { return e.m.Tell(e.ctx, run, note) }
			}
			before := len(b.Typed(pane))
			if err := tell(e, run); c.told && err != nil || !c.told && !herdr.IsCode(err, herdr.CodeAgentNotReady) {
				t.Fatalf("the note = %v, want told %v, else agent_not_ready", err, c.told)
			}
			if got := keyed(b, pane, before); !slices.Equal(got, c.want) {
				t.Fatalf("typed %q, want %q", got, c.want)
			}
		})
	}
}

// A note whose Send is uncertain after the interrupt brought the agent to
// rest may be in the agent: the log says the interrupt was pressed and the
// note may have been typed, never that nothing was (the factory's ledger
// counts it unknown, not never sent).
func TestTheLogAfterAnInterruptNeverSaysNothingWasTypedWhenTheNoteMayHaveBeen(t *testing.T) {
	var b *shellBackend
	e, b, pane, run := tellingAtWork(t, hcEnvTraits, func(pane, key string) {
		if key == "esc" {
			b.SetStatus(pane, KindClaude, terminal.StatusIdle)
		}
	})
	b.Fail("Send", fmt.Errorf("hc terminal.send: %w: %w: the answer was lost", terminal.ErrUncertain, terminal.ErrUnavailable))
	if err := e.m.Tell(e.ctx, run, "Your time is up: write your report now."); err == nil {
		t.Fatal("Tell with an uncertain Send = nil, want its error")
	}
	if got := keyed(b, pane, 0); !slices.Contains(got, "key:esc") {
		t.Fatalf("typed %q, want the interrupt pressed", got)
	}
	rs := e.logs.records("pressed the interrupt (esc)")
	if len(rs) != 1 || strings.Contains(rs[0].line, "typed nothing") || !strings.Contains(rs[0].line, "may have been typed") {
		t.Fatalf("log %q, want one line that says the interrupt was pressed and the note may have been typed", e.logs.lines)
	}
}

// A blocked agent, or a dialog on screen, gets no key and no text: Tell
// fails with ErrBlocked, where it also stops an agent at work.
func TestTellPressesNothingIntoADialog(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(b *shellBackend, pane string)
	}{
		{"the agent reports blocked", func(b *shellBackend, pane string) { b.SetBlocked(pane, KindClaude, "permission") }},
		{"a dialog on screen", func(b *shellBackend, pane string) { show(b, pane, claudeRmPrompt) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, b, pane, run := tellingAtWork(t, hcEnvTraits, nil)
			c.set(b, pane)
			n, before := sends(b), len(b.Typed(pane))
			if err := e.m.Tell(e.ctx, run, "Your time is up."); !errors.Is(err, ErrBlocked) || sends(b) != n {
				t.Fatalf("Tell = %v after %d more sends, want %v and no Send", err, sends(b)-n, ErrBlocked)
			}
			if got := keyed(b, pane, before); len(got) > 0 {
				t.Fatalf("typed %q into a dialog, want nothing", got)
			}
		})
	}
}

// Retell, of a run whose turn ended, never presses an interrupt: an agent
// at work again (its own turn, or a person's) where the backend types only
// at rest is refused, agent_not_ready, with nothing pressed or typed, and
// the run stays ended.
func TestRetellNeverStopsAnAgentAtWork(t *testing.T) {
	e, b, pane, run := tellingAtWork(t, hcEnvTraits, nil)
	b.SetStatus(pane, KindClaude, terminal.StatusIdle)
	for range CompletionIdleTicks + 1 {
		e.clock.Add(CompletionGap + time.Second)
		e.observe()
	}
	if r := e.run1(run.ID); r.State != store.RunEnded {
		t.Fatalf("run %s, want ended", r.State)
	}
	b.SetStatus(pane, KindClaude, terminal.StatusWorking)
	n, before := sends(b), len(b.Typed(pane))
	err := e.m.Retell(e.ctx, e.run1(run.ID), "Rewrite the report.")
	if !herdr.IsCode(err, herdr.CodeAgentNotReady) || sends(b) != n {
		t.Fatalf("Retell to an agent at work = %v after %d more sends, want agent_not_ready and no Send", err, sends(b)-n)
	}
	if got := keyed(b, pane, before); len(got) > 0 {
		t.Fatalf("Retell typed %q, want nothing pressed", got)
	}
	if r := e.run1(run.ID); r.State != store.RunEnded {
		t.Fatalf("run %s after a refused Retell, want still ended", r.State)
	}
}

// inputs are the calls since the n-th that type, press or close: a read
// is none.
func inputs(b *shellBackend, n int) []string {
	var out []string
	for _, c := range b.Calls()[n:] {
		if slices.Contains([]string{"Run", "Send", "Keys", "ClosePane", "CloseGroup", "End"}, c.Method) {
			out = append(out, c.Method+" "+c.Target)
		}
	}
	return out
}

// turnHolders is how many have session id's turn at its pane or wait for
// it (turnAt).
func (m *Manager) turnHolders(id int64) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t := m.turns[id]; t != nil {
		return t.n
	}
	return 0
}

// holdTurn takes session id's turn as a note or a quit under way would; the
// func it returns gives the turn back, once, and so does the test's end, so a
// test that fails while it holds the turn leaves no one waiting for it.
func holdTurn(t *testing.T, m *Manager, id int64) func() {
	t.Helper()
	release, err := m.turnAt(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	free := func() { once.Do(release) }
	t.Cleanup(free)
	return free
}

// waitTurns waits, up to 5 s, until n hold or wait for session id's turn.
func waitTurns(t *testing.T, m *Manager, id int64, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for m.turnHolders(id) != n {
		if time.Now().After(deadline) {
			t.Fatalf("%d hold or wait for session %d's turn, want %d", m.turnHolders(id), id, n)
		}
		time.Sleep(time.Millisecond)
	}
}

// A note and a quit of one session take turns: a Tell that comes while a
// quit has the session's turn waits for it, then finds the session quit
// (ErrNoSession) with nothing typed; one whose context ends while it waits
// gives up with nothing typed. A quit (Quit, QuitHard, a park's quit of
// one agent) that comes while a Tell has the turn waits too, pressing
// nothing until the Tell is done.
func TestANoteAndAQuitOfOneSessionTakeTurns(t *testing.T) {
	e, b, pane, run := tellingAtWork(t, hcEnvTraits, nil)
	sid := *run.SessionID
	release := holdTurn(t, e.m, sid) // a quit under way
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	cut := make(chan error, 1)
	go func() { cut <- e.m.Tell(ctx, run, "Your time is up.") }()
	select {
	case err := <-cut:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Tell whose context ended while it waited = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Tell whose context ended still waits for the session's turn")
	}
	done := make(chan error, 1)
	go func() { done <- e.m.Tell(e.ctx, run, "Your time is up.") }()
	waitTurns(t, e.m, sid, 2)
	calls := len(b.Calls())
	if err := e.st.TransitionSession(e.ctx, sid, []string{store.SessionLive}, store.SessionParked, nil); err != nil {
		t.Fatal(err)
	}
	release() // the quit parked the session
	if err := <-done; !errors.Is(err, ErrNoSession) {
		t.Fatalf("Tell after the quit = %v, want %v", err, ErrNoSession)
	}
	if got := inputs(b, calls); len(got) > 0 || slices.Contains(b.Typed(pane), "paste:Your time is up.") {
		t.Fatalf("Tell after the quit made the calls %q, typed %q; want none", got, b.Typed(pane))
	}

	// The quits: the agent at rest, its run ended, its conversation named (an
	// early park quits only a session it can resume).
	if err := e.st.TransitionSession(e.ctx, sid, []string{store.SessionParked}, store.SessionLive, nil); err != nil {
		t.Fatal(err)
	}
	b.SetStatus(pane, KindClaude, terminal.StatusIdle)
	for range CompletionIdleTicks + 1 {
		e.clock.Add(CompletionGap + time.Second)
		e.observe()
	}
	if err := e.st.UpdateSession(e.ctx, sid, func(u *store.SessionUpdate) { u.Set("session_id", "sid-quit") }); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		quit func(s store.Session) error
	}{
		{"Quit", func(s store.Session) error { return e.m.Quit(e.ctx, s) }},
		{"QuitHard", func(s store.Session) error { return e.m.QuitHard(e.ctx, s) }},
		{"ParkSessions", func(s store.Session) error {
			_, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			from := []string{store.SessionParked, store.SessionClosed, store.SessionLost, store.SessionLive}
			if err := e.st.TransitionSession(e.ctx, sid, from, store.SessionLive, nil); err != nil {
				t.Fatal(err)
			}
			s, err := e.st.SessionByID(e.ctx, sid)
			if err != nil {
				t.Fatal(err)
			}
			release := holdTurn(t, e.m, sid) // a Tell under way
			calls := len(b.Calls())
			done := make(chan error, 1)
			go func() { done <- c.quit(s) }()
			waitTurns(t, e.m, sid, 2)
			if got := inputs(b, calls); len(got) > 0 {
				t.Fatalf("%s made the calls %q while a Tell had the turn", c.name, got)
			}
			waiting := len(b.Calls())
			release()
			<-done // its outcome is the quit's own (here a look that finds the screen not bare, ErrBusy)
			if waitTurns(t, e.m, sid, 0); len(b.Calls()) == waiting {
				t.Fatalf("%s went on with no call once it had the turn: the test proves nothing", c.name)
			}
		})
	}
}

// promptedOverShim starts the core roles over the shim, their agents
// reporting onPaste when a prompt reaches them, and prompts the review; it
// returns the env, the backend, the review's pane, the run and Prompt's
// error.
func promptedOverShim(t *testing.T, onPaste []terminal.Status, before func(e *env, b *shellBackend, pane string)) (*env, *shellBackend, string, store.Run, error) {
	t.Helper()
	e, b := newShimEnv(t)
	script(b, atRest, onPaste, nil)
	ws := e.started()
	pane := ws.Panes[RoleClaude]
	if before != nil {
		before(e, b, pane)
	}
	id, err := e.m.Prompt(e.ctx, e.pr, RoleClaude, store.RunInitial, "/code-review https://x high")
	if id == "" {
		t.Fatalf("Prompt made no run: %v", err)
	}
	run := e.run1(id)
	return e, b, pane, run, err
}

// A prompt over the shim is one paste and one Enter, acked by the agent's
// working: the run is working.
func TestSubmitOverTheShimAcksWorking(t *testing.T) {
	e, b, pane, run, err := promptedOverShim(t, []terminal.Status{terminal.StatusWorking}, nil)
	if err != nil || run.State != store.RunWorking || run.WorkingSeenAt == nil {
		t.Fatalf("Prompt = %v, run %+v; want working", err, run)
	}
	if typed := b.Typed(pane); !slices.Equal(typed[1:], []string{"paste:/code-review https://x high", "key:enter"}) {
		t.Fatalf("typed %q, want the prompt as one paste and one Enter after the launch", typed)
	}
	if s := e.session(RoleClaude); store.Deref(s.AgentStatus) != "working" || s.LastPromptAt == nil {
		t.Fatalf("session %+v, want working and prompted", s)
	}
}

// An agent that reports blocked after the prompt reached it, a dialog on
// its screen, acked it: the run is submitted (never sent again) and Prompt
// says ErrBlocked.
func TestSubmitOverTheShimAcksBlocked(t *testing.T) {
	_, b, _, run, err := promptedOverShim(t, []terminal.Status{terminal.StatusBlocked}, func(_ *env, b *shellBackend, pane string) {
		b.onRead = func(p string) {
			if p == pane && slices.ContainsFunc(b.Typed(p), func(in string) bool { return strings.HasPrefix(in, "paste:") }) {
				show(b, p, claudeRmPrompt)
			}
		}
	})
	if !errors.Is(err, ErrBlocked) || run.State != store.RunSubmitted || sends(b) != 1 {
		t.Fatalf("Prompt = %v, run %+v after %d sends; want ErrBlocked, submitted, one send", err, run, sends(b))
	}
}

// A prompt no status acks within herdr's 5 s window stalled: the run is
// submitted, for Observe to follow, and the text went once.
func TestSubmitOverTheShimThatStallsKeepsTheRunSubmitted(t *testing.T) {
	var sent time.Time
	e, b, pane, run, err := promptedOverShim(t, nil, func(e *env, b *shellBackend, pane string) { sent = e.clock.Now() })
	if !errors.Is(err, ErrStalled) || run.State != store.RunSubmitted || run.SubmittedAt == nil {
		t.Fatalf("Prompt = %v, run %+v; want ErrStalled and the run submitted", err, run)
	}
	if waited := e.clock.Now().Sub(sent); waited < 5*time.Second {
		t.Fatalf("stalled after %s, want herdr's window, 5s", waited)
	}
	if typed := b.Typed(pane); len(typed) != 3 || sends(b) != 1 {
		t.Fatalf("typed %q in %d sends, want the prompt once", typed, sends(b))
	}
}

// A send whose outcome is uncertain (the paste may be in the agent) keeps
// the run submitted with ErrTimeout, and the run is never sent again.
func TestAnUncertainSendOverTheShimIsNeverSentAgain(t *testing.T) {
	e, b, _, run, err := promptedOverShim(t, nil, func(e *env, b *shellBackend, pane string) {
		b.Fail("Send", fmt.Errorf("rexterm: send: %w: %w: the answer was lost", terminal.ErrUncertain, terminal.ErrUnavailable))
	})
	if !errors.Is(err, ErrTimeout) || run.State != store.RunSubmitted {
		t.Fatalf("Prompt = %v, run %+v; want ErrTimeout and the run submitted", err, run)
	}
	if err := e.m.Submit(e.ctx, run, "again"); !errors.Is(err, store.ErrConflict) || sends(b) != 1 {
		t.Fatalf("a second Submit = %v after %d sends; want ErrConflict and one send", err, sends(b))
	}
}

// An agent that ended (its shell alone in the pane) gets no prompt: the run
// fails, nothing typed, no Send.
func TestSubmitOverTheShimTypesNothingIntoABareShell(t *testing.T) {
	_, b, pane, run, err := promptedOverShim(t, nil, func(e *env, b *shellBackend, pane string) { b.SetForeground(pane) })
	if err == nil || run.State != store.RunFailed || sends(b) != 0 || len(b.Typed(pane)) != 1 {
		t.Fatalf("Prompt = %v, run %+v, %d sends, typed %q; want a failed run and nothing typed after the launch", err, run, sends(b), b.Typed(pane))
	}
}

// An agent blocked on a dialog gets no prompt: ErrBlocked, the run failed,
// nothing typed, no Send.
func TestSubmitOverTheShimTypesNothingIntoADialog(t *testing.T) {
	_, b, pane, run, err := promptedOverShim(t, nil, func(e *env, b *shellBackend, pane string) {
		b.SetBlocked(pane, KindClaude, "permission")
	})
	if !errors.Is(err, ErrBlocked) || run.State != store.RunFailed || sends(b) != 0 || len(b.Typed(pane)) != 1 {
		t.Fatalf("Prompt = %v, run %+v, %d sends, typed %q; want ErrBlocked, a failed run and nothing typed", err, run, sends(b), b.Typed(pane))
	}
}

// A Codex session's first prompt over the shim still waits for its composer
// with no startup dialog (codexPromptReady reads the screen by the agent's
// name): the composer shows 4 s after the prompt is asked for, and the
// paste comes CodexPromptSettle after that, once.
func TestTheFirstCodexPromptOverTheShimWaitsForItsComposer(t *testing.T) {
	e, b := newShimEnv(t)
	e.clockedSleep()
	starts := map[string]shimStart{KindCodex: {status: terminal.StatusIdle, screen: "  Booting MCP server: docs (0s • esc to interrupt)"},
		KindClaude: atRest[KindClaude]}
	var mu sync.Mutex
	var pasted []time.Time
	script(b, starts, []terminal.Status{terminal.StatusWorking}, nil)
	ws := e.started()
	judge := ws.Panes[RoleJudge]
	asked := e.clock.Now()
	var shown time.Time
	b.onRead = func(pane string) {
		if pane == judge && shown.IsZero() && !e.clock.Now().Before(asked.Add(4*time.Second)) {
			shown = e.clock.Now()
			show(b, pane, codexIdleScreen)
		}
	}
	b.OnInput(func(pane string, typed []string) {
		for _, in := range typed {
			if pane == judge && strings.HasPrefix(in, "paste:") {
				mu.Lock()
				pasted = append(pasted, e.clock.Now())
				mu.Unlock()
				b.SetStatus(pane, KindCodex, terminal.StatusWorking)
			}
		}
	})
	id, err := e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunInitial, "review")
	if err != nil {
		t.Fatal(err)
	}
	if len(pasted) != 1 || shown.IsZero() || pasted[0].Before(shown.Add(CodexPromptSettle)) {
		t.Fatalf("pasted at %v, the composer shown at %s: want one paste %s after it at least", pasted, shown, CodexPromptSettle)
	}
	if r := e.run1(id); r.State != store.RunWorking {
		t.Fatalf("run %+v, want working", r)
	}
}

// bypassEcho finds the marker the bypass line has the shell echo.
var bypassEcho = regexp.MustCompile(`echo bypass:""(\S+)`)

// Every line the Manager types into a shell starts with one space, so a
// shell with HIST_IGNORE_SPACE (oh-my-zsh sets it) keeps none of them in
// your history: on herdr the bypass line and a shell role's command (herdr's
// own agent.start types its launch line), and over the shim on Rex and on
// herdr-core the bypass line, the driver's probe before a long launch line,
// the launch line and the command. A command of magnum's into an agent
// (/rename) is no shell's line: it goes as it is, a slash command at the
// start of the agent's composer.
func TestEveryLineTheManagerTypesIntoAShellStartsWithOneSpace(t *testing.T) {
	bypass := func(e *env) { e.setKind(KindCodex, func(k *config.Kind) { k.Wrapper = config.WrapperBypass }) }
	oneSpace := func(t *testing.T, typed []string, want int) {
		t.Helper()
		var lines []string
		for _, l := range typed {
			if strings.HasPrefix(l, "/rename ") {
				continue // the agent's
			}
			lines = append(lines, l)
			if !strings.HasPrefix(l, " ") || strings.HasPrefix(l, "  ") {
				t.Errorf("typed %.80q, want it after one space", l)
			}
		}
		if len(lines) != want || len(typed) != want+1 {
			t.Fatalf("typed %d lines and the agent's rename (%d in all), want %d and one", len(lines), len(typed), want)
		}
	}
	t.Run("herdr", func(t *testing.T) {
		e := newEnv(t)
		bypass(e)
		ws := e.workspace()
		if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], ""); err != nil {
			t.Fatal(err)
		}
		e.h.waitLine = "MAGNUM_DONE_r-1 0"
		if _, err := e.m.RunShell(e.ctx, e.pr, e.spec(RoleCodexReview), ws.Panes[RoleCodexReview], "true", DoneMarker("r-1"), time.Minute); err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, r := range e.h.runs {
			lines = append(lines, r.Command)
		}
		oneSpace(t, lines, 2)
	})
	for name, on := range map[string]struct {
		backend string
		traits  terminal.Traits
	}{
		"rex":        {terminal.BackendRex, terminal.Traits{Splits: true, IDsSurviveRestart: true, StatusTimes: true}},
		"herdr-core": {terminal.BackendHerdrCore, hcEnvTraits},
	} {
		t.Run(name, func(t *testing.T) {
			e, b := newShimEnvOn(t, on.backend, on.traits)
			bypass(e)
			script(b, atRest, nil, nil)
			launch := b.onRun
			b.onRun = func(pane, line string) {
				if m := bypassEcho.FindStringSubmatch(line); m != nil {
					b.Print(pane, "bypass:"+m[1])
				}
				launch(pane, line)
			}
			ws := e.workspace()
			judge := e.spec(RoleJudge)
			judge.Args = append(judge.Args, "-c", "developer_instructions="+strings.Repeat("x", 1200)) // the probe goes first
			if err := e.m.StartAgent(e.ctx, e.pr, judge, ws.Panes[RoleJudge], ""); err != nil {
				t.Fatal(err)
			}
			role := e.spec(RoleCodexReview)
			line, err := ShellLine(role, ShellData{BaseRef: "origin/master", ReportPath: "/tmp/codex.md", Marker: DoneMarker("r-1")})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.m.RunShell(e.ctx, e.pr, role, ws.Panes[RoleCodexReview], line, DoneMarker("r-1"), time.Minute); err != nil {
				t.Fatal(err)
			}
			var lines []string
			for _, pane := range []string{ws.Panes[RoleJudge], ws.Panes[RoleCodexReview]} {
				for _, in := range b.Typed(pane) {
					if l, ok := strings.CutPrefix(in, "run:"); ok {
						lines = append(lines, l)
					}
				}
			}
			oneSpace(t, lines, 4)
		})
	}
}
