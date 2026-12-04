package agents

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
		kind, _, _ := strings.Cut(line, " ")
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
	want := `run:claude '--name' 'PR #11920 claude-review - talkable' '--effort' 'high' '--strict-mcp-config'`
	if typed := b.Typed(ws.Panes[RoleClaude]); len(typed) != 1 || typed[0] != want {
		t.Fatalf("typed into the review's pane %q, want the launch line once: %q", typed, want)
	}
	if typed := b.Typed(ws.Panes[RoleJudge]); len(typed) == 0 || !strings.HasPrefix(typed[0], "run:codex '-c' 'model_reasoning_effort=xhigh' ") {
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
	if len(typed) < 2 || !probePrint.MatchString(strings.TrimPrefix(typed[0], "run:")) || !strings.HasPrefix(typed[1], "run:codex ") ||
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
	if typed := slices.DeleteFunc(b.Typed(pane), func(s string) bool { return !strings.HasPrefix(s, "run:codex ") }); len(typed) != 1 {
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
	if typed := b.Typed(pane); len(typed) != 3 || !strings.HasPrefix(typed[0], "run:claude ") || typed[1] != "key:down" || typed[2] != "key:enter" {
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

// Tell's text (a reviewer's time-up call, the factory's nudge of a hung
// turn) reaches an agent at work over the shim where the backend's Send
// looks at the status again right before its Enter (Rex), as it does over
// herdr. Where Send does not (Traits.SendsOnlyAtRest, herdr-core), nothing
// is typed and Tell fails.
func TestTellOverTheShimReachesAnAgentAtWorkOnlyWhereSendLooksAgain(t *testing.T) {
	for _, onlyAtRest := range []bool{false, true} {
		t.Run(fmt.Sprintf("sends only at rest %v", onlyAtRest), func(t *testing.T) {
			e, b := newShimEnvWith(t, terminal.Traits{Splits: true, IDsSurviveRestart: true, StatusTimes: true, SendsOnlyAtRest: onlyAtRest})
			script(b, atRest, []terminal.Status{terminal.StatusWorking}, nil)
			e.started()
			id, err := e.m.Prompt(e.ctx, e.pr, RoleClaude, store.RunInitial, "/code-review https://x high")
			if err != nil {
				t.Fatal(err)
			}
			run := e.run1(id)
			if run.State != store.RunWorking {
				t.Fatalf("run %+v, want working", run)
			}
			n := sends(b)
			err = e.m.Tell(e.ctx, run, "Your time is up: write your report now.")
			switch {
			case !onlyAtRest && (err != nil || sends(b) != n+1):
				t.Fatalf("Tell to an agent at work = %v after %d more sends, want it sent once", err, sends(b)-n)
			case onlyAtRest && (err == nil || sends(b) != n):
				t.Fatalf("Tell to an agent at work where Send types only at rest = %v after %d more sends, want an error and no Send", err, sends(b)-n)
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

// An agent that reports blocked after the prompt reached it acked it: the
// run is submitted (never sent again) and Prompt says ErrBlocked.
func TestSubmitOverTheShimAcksBlocked(t *testing.T) {
	_, b, _, run, err := promptedOverShim(t, []terminal.Status{terminal.StatusBlocked}, nil)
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
