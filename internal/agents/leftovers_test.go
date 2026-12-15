package agents

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// The processes of a claude agent's pane in a procWorld: the agent (the
// pane's foreground leader under its shell), an MCP server it runs, a
// background shell it started in a process group of its own with the
// loop's sleep under it, a shell of its turn in the agent's own group with
// a sleep under it, and a shell outside the pane.
const (
	agentPID      = 600
	mcpPID        = 610
	bgShellPID    = 620
	bgSleepPID    = 621
	turnShellPID  = 630
	turnSleepPID  = 631
	strayShellPID = 700
)

// agentWorld is pane's world with a claude agent that left background
// shells running, and herdr's process info that shows the agent leading
// the pane.
func (e *env) agentWorld(pane string) *procWorld {
	w := e.world(pane)
	w.add(agentPID, shellPID, agentPID, "claude", []string{"claude"}, true)
	w.add(mcpPID, agentPID, agentPID, "node", []string{"node", "mcp-server.js"}, false)
	w.add(bgShellPID, agentPID, bgShellPID, "zsh", []string{"zsh", "-c", "while true; do sleep 5; done"}, false)
	w.add(bgSleepPID, bgShellPID, bgShellPID, "sleep", []string{"sleep", "5"}, false)
	w.add(turnShellPID, agentPID, agentPID, "bash", []string{"bash", "-c", "sleep 600"}, false)
	w.add(turnSleepPID, turnShellPID, agentPID, "sleep", []string{"sleep", "600"}, false)
	w.add(strayShellPID, 1, strayShellPID, "zsh", []string{"zsh"}, false)
	e.setProcs(pane, herdr.ProcessInfo{PaneID: pane, ShellPID: shellPID, ForegroundPGID: agentPID,
		Foreground: []herdr.Process{{PID: agentPID, Name: "claude", Argv: []string{"claude"}}}})
	return w
}

// agentRun is a run of role's live session on the PR, in state, and the
// session's pane.
func (e *env) agentRun(role Role, state string) (store.Run, string) {
	e.t.Helper()
	sess := e.session(role)
	run, err := e.m.NewRun(e.ctx, e.pr, role, store.RunInitial, 1)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.TransitionRun(e.ctx, run.ID, nil, state, func(u *store.RunUpdate) { u.Set("session_id", sess.ID) }); err != nil {
		e.t.Fatal(err)
	}
	if run, err = e.st.RunByID(e.ctx, run.ID); err != nil {
		e.t.Fatal(err)
	}
	return run, store.Deref(sess.HerdrPaneID)
}

// A claude reviewer that its round could not stop left a background shell
// loop (in a process group of its own) and a shell of its turn (in the
// agent's group) running. EndLeftovers ends both shells and what runs
// under them: SIGTERM to the loop's whole group, and to each process of
// the turn's shell (its group is the agent's). The agent itself, its MCP
// server, the pane's shell and any process outside the pane get nothing.
// One event before the signals names the role, the run and the processes
// by pid, group and name, never argv.
func TestEndLeftoversTermsTheShellsTheAgentStartedAndNothingElse(t *testing.T) {
	e := newEnv(t)
	e.started()
	run, pane := e.agentRun(RoleClaude, store.RunAbandoned)
	w := e.agentWorld(pane)

	n, err := e.m.EndLeftovers(e.ctx, run)
	if err != nil || n != 4 {
		t.Fatalf("EndLeftovers = %d, %v; want 4 processes ended", n, err)
	}
	got := e.signalsTo()
	for _, want := range []string{fmt.Sprintf("-%d:TERM", bgShellPID), fmt.Sprintf("%d:TERM", turnShellPID), fmt.Sprintf("%d:TERM", turnSleepPID)} {
		if !slices.Contains(got, want) {
			t.Errorf("signals = %v, want %s", got, want)
		}
	}
	for _, pid := range []int{agentPID, mcpPID, shellPID, otherPID, strayShellPID} {
		for _, s := range []string{fmt.Sprintf("%d:TERM", pid), fmt.Sprintf("-%d:TERM", pid)} {
			if slices.Contains(got, s) {
				t.Errorf("signals = %v: %s reached a process that is no leftover", got, s)
			}
		}
	}
	begin := e.eventsOf(EventLeftoversEnd)
	if len(begin) != 1 {
		t.Fatalf("%s events = %+v", EventLeftoversEnd, begin)
	}
	if d := eventData(t, begin[0]); d["role"] != string(RoleClaude) || d["run"] != run.ID || d["pane"] != pane {
		t.Errorf("begin data = %v", d)
	}
	if raw := string(begin[0].Data); !strings.Contains(raw, `"name":"zsh"`) || strings.Contains(raw, "while true") || strings.Contains(raw, "argv") {
		t.Errorf("begin data %s, want the processes by pid, group and name, never argv", raw)
	}
	for pid, alive := range map[int]bool{agentPID: true, mcpPID: true, strayShellPID: true,
		bgShellPID: false, bgSleepPID: false, turnShellPID: false, turnSleepPID: false} {
		if w.alive(pid) != alive {
			t.Errorf("pid %d alive = %v, want %v", pid, !alive, alive)
		}
	}
}

// EndLeftovers ends nothing where the pane or the agent may not be the
// run's: herdr shows another agent in the session's pane, the pane is an
// idle shell, the session is no longer live, another run of the session
// is in flight, herdr names pid 1 as the pane's shell, or the pane's
// leader is not under the pane's shell.
func TestEndLeftoversEndsNothingWhereThePaneMayNotBeTheRunsAgent(t *testing.T) {
	for name, set := range map[string]func(e *env, run store.Run, pane string){
		"another agent in the pane": func(e *env, _ store.Run, _ string) {
			name := store.Deref(e.session(RoleClaude).AgentName)
			e.h.mu.Lock()
			defer e.h.mu.Unlock()
			for i := range e.h.agents {
				if e.h.agents[i].Name == name {
					e.h.agents[i].Name = "someone-else"
				}
			}
		},
		"an idle shell": func(e *env, _ store.Run, pane string) { e.setProcs(pane, idlePane(pane)) },
		"a session no longer live": func(e *env, _ store.Run, _ string) {
			if err := e.st.TransitionSession(e.ctx, e.session(RoleClaude).ID, []string{store.SessionLive}, store.SessionLost, nil); err != nil {
				e.t.Fatal(err)
			}
		},
		"another run in flight": func(e *env, _ store.Run, _ string) { e.agentRun(RoleClaude, store.RunWorking) },
		"a pane whose shell is pid 1": func(e *env, _ store.Run, pane string) {
			e.setProcs(pane, herdr.ProcessInfo{PaneID: pane, ShellPID: 1, ForegroundPGID: agentPID,
				Foreground: []herdr.Process{{PID: agentPID, Name: "claude", Argv: []string{"claude"}}}})
		},
		"a leader outside the pane's shell": func(e *env, _ store.Run, pane string) {
			e.setProcs(pane, herdr.ProcessInfo{PaneID: pane, ShellPID: 999, ForegroundPGID: agentPID,
				Foreground: []herdr.Process{{PID: agentPID, Name: "claude", Argv: []string{"claude"}}}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.started()
			run, pane := e.agentRun(RoleClaude, store.RunAbandoned)
			e.agentWorld(pane)
			set(e, run, pane)

			n, _ := e.m.EndLeftovers(e.ctx, run)
			if got := e.signalsTo(); n != 0 || len(got) != 0 {
				t.Fatalf("EndLeftovers = %d, signals %v; want nothing ended", n, got)
			}
		})
	}
}

// A leftover shell's process group gets one signal only when it holds
// nothing else: a process of another tree in the loop's group (an orphan
// whose parent ended) keeps the group from a group signal, and the loop's
// processes get SIGTERM each; a leftover in group 1 never makes a signal to
// group 1, which would reach every process.
func TestEndLeftoversSignalsAGroupOnlyWhenItHoldsNothingElse(t *testing.T) {
	e := newEnv(t)
	e.started()
	run, pane := e.agentRun(RoleClaude, store.RunAbandoned)
	w := e.agentWorld(pane)
	const orphanPID, groupOnePID = 622, 623
	w.add(orphanPID, 1, bgShellPID, "node", []string{"node"}, false)
	w.add(groupOnePID, bgShellPID, 1, "sleep", []string{"sleep", "5"}, false)

	if n, err := e.m.EndLeftovers(e.ctx, run); err != nil || n != 5 {
		t.Fatalf("EndLeftovers = %d, %v; want 5 processes ended", n, err)
	}
	got := e.signalsTo()
	for _, s := range []string{fmt.Sprintf("-%d:TERM", bgShellPID), "-1:TERM", fmt.Sprintf("%d:TERM", orphanPID)} {
		if slices.Contains(got, s) {
			t.Errorf("signals = %v, want no %s", got, s)
		}
	}
	for _, pid := range []int{bgShellPID, bgSleepPID, groupOnePID} {
		if s := fmt.Sprintf("%d:TERM", pid); !slices.Contains(got, s) {
			t.Errorf("signals = %v, want %s", got, s)
		}
	}
	if !w.alive(orphanPID) {
		t.Error("the orphan of another tree in the loop's group was ended")
	}
}
