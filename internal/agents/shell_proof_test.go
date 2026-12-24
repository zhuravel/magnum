package agents

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// namesGrant fails t unless err names the volume grant (it does when grant)
// and says also.
func namesGrant(t *testing.T, err error, grant bool, also string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), also) || strings.Contains(err.Error(), "Removable Volumes") != grant {
		t.Fatalf("err = %v, want one that says %q and names the grant: %v", err, also, grant)
	}
	if grant {
		return
	}
	r := attention.Explain("", "3 attempts on 5d01cfa: start codex-judge: "+err.Error(), "talkable#11920")
	if strings.Contains(r.Cause+r.Fix, "Removable Volumes") {
		t.Fatalf("the attention line of %v = %+v, want the real error first", err, r)
	}
}

// A shell's proof is of the shell that answered (the T2 review's P3-1):
// once the server of the pane counted a restart since (herdr-core's new
// core state numbers its terminals from t1 again, Rex's panes come back as
// new shells), or the pane's id holds another shell (a new pid), the proof
// is gone, even with no launch's look in between, and the first wait there
// that times out names the grant again. The same shell under a server that
// did not restart keeps it.
func TestAShellsProofIsOfTheShellThatAnswered(t *testing.T) {
	notReady := &herdr.Error{Method: "agent.start", Code: herdr.CodeTimeout, Message: "not ready"}
	setupUnread := func(t *testing.T, unread bool) (*env, *routerFake, *[]heldAsk, string) {
		t.Helper()
		e, rf := newRouterEnv(t)
		asked := withHeldVolume(e, onWork)
		ws, err := e.m.EnsureWorkspace(e.ctx, e.pr, slot1, nil, "talkable#11920", []config.Role{e.spec(RoleJudge)})
		if err != nil {
			t.Fatal(err)
		}
		pane := ws.Panes[RoleJudge]
		rf.rex[pane] = true
		e.setKind(KindCodex, func(k *config.Kind) { k.Wrapper = config.WrapperBypass })
		// The echo comes back, then the agent's start times out: the shell answered.
		e.h.errs["AgentStart"] = notReady
		if unread { // the proof is noted with no pid
			e.h.errs["PaneProcessInfo"] = &herdr.Error{Method: "pane.process_info", Code: "internal", Message: "no read"}
		}
		namesGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), false, "not ready")
		delete(e.h.errs, "AgentStart")
		delete(e.h.errs, "PaneProcessInfo")
		if len(*asked) != 0 {
			t.Fatalf("HeldVolume was asked %+v after the shell answered", *asked)
		}
		return e, rf, asked, pane
	}
	setup := func(t *testing.T) (*env, *routerFake, *[]heldAsk, string) {
		t.Helper()
		return setupUnread(t, false)
	}
	t.Run("the server counted a restart since", func(t *testing.T) {
		e, rf, asked, pane := setup(t)
		rf.restart = herdrshim.Restart{N: 1, At: e.clock.Now(), Why: herdrshim.WhyNewState}
		e.h.busy[pane] = true // the new terminal under the old id hangs in its startup files
		namesGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), true, "shell not idle")
		if len(*asked) != 1 {
			t.Fatalf("HeldVolume was asked %+v, want once", *asked)
		}
	})
	t.Run("another shell under the pane's id", func(t *testing.T) {
		e, _, asked, pane := setup(t)
		e.setProcs(pane, herdr.ProcessInfo{PaneID: pane, ShellPID: 11, ForegroundPGID: 21}) // a new shell, at its startup files
		namesGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), true, "shell not idle")
		if len(*asked) != 1 {
			t.Fatalf("HeldVolume was asked %+v, want once", *asked)
		}
		// The old proof is gone, not only hidden: a process that cannot be
		// read at the next wait brings it back no more.
		e.h.errs["PaneProcessInfo"] = &herdr.Error{Method: "pane.process_info", Code: "internal", Message: "no read"}
		namesGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), true, "shell not idle")
		if len(*asked) != 2 {
			t.Fatalf("HeldVolume was asked %+v, want twice", *asked)
		}
	})
	t.Run("the same shell, no restart", func(t *testing.T) {
		e, _, asked, pane := setup(t)
		e.h.busy[pane] = true
		namesGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), false, "shell not idle")
		if len(*asked) != 0 {
			t.Fatalf("HeldVolume was asked %+v for the shell that answered", *asked)
		}
	})
	t.Run("a process that cannot be read now, no restart", func(t *testing.T) {
		e, _, asked, pane := setup(t)
		e.h.busy[pane] = true
		e.h.errs["PaneProcessInfo"] = &herdr.Error{Method: "pane.process_info", Code: "internal", Message: "no read"}
		namesGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), false, "shell not idle")
		if len(*asked) != 0 {
			t.Fatalf("HeldVolume was asked %+v: an unread process is no other shell", *asked)
		}
	})
	// A proof noted while the pane's process could not be read holds no pid,
	// so a pid read later is no other shell's: the proof stays (the T3
	// review's P3-3) and only a counted restart drops it.
	t.Run("a pid shown after a proof noted with none", func(t *testing.T) {
		e, _, asked, pane := setupUnread(t, true)
		e.setProcs(pane, herdr.ProcessInfo{PaneID: pane, ShellPID: 11, ForegroundPGID: 21})
		namesGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), false, "shell not idle")
		if len(*asked) != 0 {
			t.Fatalf("HeldVolume was asked %+v: the shell answered, and no pid said it was another", *asked)
		}
	})
}

// A start whose first probe gets no answer (the shell has not drawn its
// prompt yet: agent_start_input_failed) is tried again, and the retry's
// probe that answers is the shell's answer too (the T3 review's P3-2): the
// launch that then times out names no grant, nor does the pane's next
// start.
func TestAProbeThatAnswersOnTheRetryIsTheShellsAnswer(t *testing.T) {
	e, b := newShimEnv(t)
	asked := withHeldVolume(e, onWork)
	pane := e.workspace().Panes[RoleJudge]
	judge := e.spec(RoleJudge)
	judge.Args = append(judge.Args, "-c", "developer_instructions="+strings.Repeat("x", 1200)) // the probe goes first
	b.mu.Lock()
	b.muteProbes = 1
	b.mu.Unlock()

	err := e.m.StartAgent(e.ctx, e.pr, judge, pane, "")
	probes := 0
	for _, l := range b.Typed(pane) {
		if probePrint.MatchString(strings.TrimPrefix(l, "run:")) {
			probes++
		}
	}
	if probes != 2 {
		t.Fatalf("typed %q, want two probes: the first unanswered, the retry's answered", b.Typed(pane))
	}
	namesGrant(t, err, false, "was not ready within")
	b.SetForeground(pane, terminal.Proc{PID: 999, Name: "mise", Argv: []string{"mise", "hook-env"}}) // the shell is busy at the next launch
	namesGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), false, "the wait for an idle shell ran out")
	if len(*asked) != 0 {
		t.Fatalf("HeldVolume was asked %+v after the retry's probe answered", *asked)
	}
}

// The shim's probe before a long launch line (over 1000 bytes: every review
// pane's first Codex launch) is the shell's answer too (the T2 review's
// P3-2): its sum came back, so the shell is past its startup files, and an
// agent that then does not come up in time fails with its own error, the
// grant unnamed, in that start and in the pane's next one whose first wait
// times out. A short line, which no probe precedes, still names it.
func TestTheShimsProbeIsTheShellsAnswer(t *testing.T) {
	launch := func(t *testing.T, long bool) (*env, *shellBackend, *[]heldAsk, string, error) {
		t.Helper()
		e, b := newShimEnv(t)
		asked := withHeldVolume(e, onWork)
		ws := e.workspace()
		pane := ws.Panes[RoleJudge]
		judge := e.spec(RoleJudge)
		if long {
			judge.Args = append(judge.Args, "-c", "developer_instructions="+strings.Repeat("x", 1200)) // the probe goes first
		}
		// No agent comes up: the start runs out of time.
		return e, b, asked, pane, e.m.StartAgent(e.ctx, e.pr, judge, pane, "")
	}
	t.Run("a long launch line", func(t *testing.T) {
		e, b, asked, pane, err := launch(t, true)
		if typed := b.Typed(pane); len(typed) < 2 || !probePrint.MatchString(strings.TrimPrefix(typed[0], "run:")) {
			t.Fatalf("typed %q, want the probe first", typed)
		}
		namesGrant(t, err, false, "was not ready within")
		if !herdr.IsTimeout(err) {
			t.Fatalf("err = %v lost its timeout", err)
		}
		b.SetForeground(pane, terminal.Proc{PID: 999, Name: "mise", Argv: []string{"mise", "hook-env"}}) // the shell is busy at the next launch
		namesGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), false, "the wait for an idle shell ran out")
		if len(*asked) != 0 {
			t.Fatalf("HeldVolume was asked %+v after the probe's answer", *asked)
		}
	})
	t.Run("a short launch line", func(t *testing.T) {
		_, _, asked, _, err := launch(t, false)
		namesGrant(t, err, true, "was not ready within")
		if len(*asked) != 1 {
			t.Fatalf("HeldVolume was asked %+v, want once", *asked)
		}
	})
}
