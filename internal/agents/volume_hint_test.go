package agents

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
)

// heldAsk is one question a start asked Deps.HeldVolume.
type heldAsk struct{ backend, dir string }

// withHeldVolume has e's Manager ask held whether a pane's folder is on a
// volume other than the boot volume, recording each question.
func withHeldVolume(e *env, held func(backend, dir string) (string, string, bool)) *[]heldAsk {
	var asked []heldAsk
	d := e.m.d
	d.HeldVolume = func(backend, dir string) (string, string, bool) {
		asked = append(asked, heldAsk{backend, dir})
		return held(backend, dir)
	}
	sleep := e.m.sleep
	e.m = New(d)
	e.m.sleep = sleep
	return &asked
}

// onWork says every folder is on /Volumes/Work, whose server program is
// Rex Server.
func onWork(string, string) (string, string, bool) { return "/Volumes/Work", "Rex Server", true }

// The S13 trial on Rex (bridge T1, F1b): every pane whose folder was on
// /Volumes/Work hung at its login (zsh's path_helper blocked in open() of
// the folder while Rex Server had no Removable Volumes grant), and the start
// failed as "the shell did not echo the removal (attempt 3/3)" alone. A
// launch's wait on a fresh shell that times out on Rex or herdr-core, in a
// pane whose folder is on a volume other than the boot volume, now names the
// likely cause and the fix: the first wait for an idle shell, the bypass
// wrapper's echo and the agent's own start alike.
func TestALaunchThatTimesOutOnAVolumeNamesTheGrant(t *testing.T) {
	want := "the pane's folder " + slot1 + " is on /Volumes/Work, and macOS may hold Rex Server from reading it until you " +
		"allow Rex Server under System Settings > Privacy & Security > Files and Folders > Removable Volumes"
	timeout := &herdr.Error{Method: "pane.wait_output", Code: herdr.CodeTimeout, Message: "timeout"}
	for _, c := range []struct {
		name  string
		setup func(e *env, pane string)
		also  string
	}{
		{"the bypass wrapper's echo", func(e *env, _ string) {
			e.setKind(KindCodex, func(k *config.Kind) { k.Wrapper = config.WrapperBypass })
			e.h.errs["PaneWaitOutput"] = timeout
		}, "the shell did not echo the removal (attempt 3/3)"},
		{"the first wait for an idle shell", func(e *env, pane string) { e.h.busy[pane] = true }, "shell not idle"},
		{"the agent's start", func(e *env, _ string) {
			e.h.errs["AgentStart"] = &herdr.Error{Method: "agent.start", Code: herdr.CodeTimeout, Message: "not ready"}
		}, "not ready"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newHintEnv(t, "rex")
			asked := withHeldVolume(e, onWork)
			ws, err := e.m.EnsureWorkspace(e.ctx, e.pr, slot1, nil, "talkable#11920", []config.Role{e.spec(RoleJudge)})
			if err != nil {
				t.Fatal(err)
			}
			pane := ws.Panes[RoleJudge]
			c.setup(e, pane)
			err = e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, "")
			if err == nil || !strings.Contains(err.Error(), c.also) || !strings.HasSuffix(err.Error(), "; "+want) {
				t.Fatalf("err = %v\nwant one that says %q and ends with %q", err, c.also, want)
			}
			if !herdr.IsTimeout(err) {
				t.Fatalf("err = %v lost its timeout", err)
			}
			if len(*asked) != 1 || (*asked)[0] != (heldAsk{"rex", slot1}) {
				t.Fatalf("HeldVolume was asked %+v, want once for rex and %s", *asked, slot1)
			}
			// The attention line reads it back, as the engine stores a setup's error.
			r := attention.Explain("", "3 attempts on 5d01cfa: start codex-judge: "+err.Error(), "talkable#11920")
			if !strings.HasPrefix(r.Fix, "allow Rex Server under System Settings") || !strings.Contains(r.Cause, "/Volumes/Work") {
				t.Fatalf("the attention line of %v = %+v", err, r)
			}
		})
	}
}

// The grant is named only while the pane's shell never proved it answers
// (the T1 review's P3-1), in the trial's real setup: a daemon bound to herdr
// whose sandbox watch is routed to Rex (bridge T1, P3-9 M15). A shell that
// hangs in its startup files answers nothing, so the first wait's timeout
// names the grant; once the bypass wrapper's echo came back, the shell is
// past its startup and its server reads the folder, so the wrapper's own
// wait and the agent's start that time out after it name none, and neither
// does a later launch in that pane (a reused pane whose shell answered):
// the real error stays first in the attention line. herdr's pane on the
// same router never asks.
func TestALaunchNamesTheGrantOnlyUntilThePanesShellAnswered(t *testing.T) {
	notReady := &herdr.Error{Method: "agent.start", Code: herdr.CodeTimeout, Message: "not ready"}
	setup := func(t *testing.T) (*env, *[]heldAsk, string, string) {
		t.Helper()
		e, rf := newRouterEnv(t)
		asked := withHeldVolume(e, onWork)
		ws, err := e.m.EnsureWorkspace(e.ctx, e.pr, slot1, nil, "talkable#11920", []config.Role{e.spec(RoleJudge), e.spec(RoleClaude)})
		if err != nil {
			t.Fatal(err)
		}
		rf.rex[ws.Panes[RoleJudge]] = true // the judge's pane is on Rex, the review's on herdr
		e.setKind(KindCodex, func(k *config.Kind) { k.Wrapper = config.WrapperBypass })
		return e, asked, ws.Panes[RoleJudge], ws.Panes[RoleClaude]
	}
	// noGrant: err says also and names no grant, and the attention line's
	// cause is the real error's (cause).
	noGrant := func(t *testing.T, err error, also, cause string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), also) || strings.Contains(err.Error(), "Removable Volumes") {
			t.Fatalf("err = %v, want one that says %q and names no volume grant", err, also)
		}
		r := attention.Explain("", "3 attempts on 5d01cfa: start codex-judge: "+err.Error(), "talkable#11920")
		if strings.Contains(r.Cause+r.Fix, "Removable Volumes") || r.Cause != cause {
			t.Fatalf("the attention line of %v = %+v, want the real error's cause %q first", err, r, cause)
		}
	}

	t.Run("the first wait times out on Rex", func(t *testing.T) {
		e, asked, pane, _ := setup(t)
		e.h.busy[pane] = true
		err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, "")
		if err == nil || !strings.Contains(err.Error(), "Removable Volumes") {
			t.Fatalf("err = %v, want the grant named", err)
		}
		if len(*asked) != 1 || (*asked)[0] != (heldAsk{"rex", slot1}) {
			t.Fatalf("HeldVolume was asked %+v, want once for rex and %s", *asked, slot1)
		}
	})
	t.Run("the echo came back, then the agent's start timed out", func(t *testing.T) {
		e, asked, pane, _ := setup(t)
		e.h.errs["AgentStart"] = notReady
		noGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), "not ready", "not ready")
		// The pane is reused: its next launch's first wait times out, and
		// its shell answered before.
		delete(e.h.errs, "AgentStart")
		e.h.busy[pane] = true
		noGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), "shell not idle", "herdr request timed out")
		if len(*asked) != 0 {
			t.Fatalf("HeldVolume was asked %+v after the shell answered", *asked)
		}
	})
	t.Run("the echo came back, then the wrapper's own wait timed out", func(t *testing.T) {
		e, asked, pane, _ := setup(t)
		e.h.onRun = func(f *fakeHerdr, p, command string) {
			if p == pane && strings.Contains(command, "unset -f codex") {
				f.busy[p] = true // whatever the shell runs next keeps it busy
			}
		}
		noGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), "shell not idle", "herdr request timed out")
		if len(*asked) != 0 {
			t.Fatalf("HeldVolume was asked %+v after the shell answered", *asked)
		}
	})
	t.Run("an agent came up in the pane, then a later launch there timed out", func(t *testing.T) {
		e, asked, pane, _ := setup(t)
		e.setKind(KindCodex, func(k *config.Kind) { k.Wrapper = config.WrapperFalse }) // no echo: the launch line is the proof
		if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""); err != nil {
			t.Fatal(err)
		}
		e.h.mu.Lock()
		e.h.agents = slices.DeleteFunc(e.h.agents, func(a herdr.AgentInfo) bool { return a.PaneID == pane }) // it exited
		e.h.busy[pane] = true
		e.h.mu.Unlock()
		noGrant(t, e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""), "shell not idle", "herdr request timed out")
		if len(*asked) != 0 {
			t.Fatalf("HeldVolume was asked %+v in a pane an agent came up in", *asked)
		}
	})
	t.Run("herdr's pane on the same router", func(t *testing.T) {
		e, asked, _, review := setup(t)
		e.h.busy[review] = true
		if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), review, ""); err == nil || strings.Contains(err.Error(), "Removable Volumes") {
			t.Fatalf("err = %v, want herdr's timeout with no grant", err)
		}
		if len(*asked) != 0 {
			t.Fatalf("HeldVolume was asked %+v for herdr's pane", *asked)
		}
	})
}

// The proof is of the pane the shell answered in: a pane the server no
// longer lists is forgotten at the next launch's look (the Manager keeps
// no proof of a pane that is gone), so a pane that comes back under its id
// (herdr-core numbers a wiped state's terminals from t1 again) starts
// without one, and its first wait that times out names the grant.
func TestAPaneGoneFromTheServerLosesItsShellsProof(t *testing.T) {
	e, rf := newRouterEnv(t)
	asked := withHeldVolume(e, onWork)
	ws, err := e.m.EnsureWorkspace(e.ctx, e.pr, slot1, nil, "talkable#11920", []config.Role{e.spec(RoleJudge), e.spec(RoleClaude)})
	if err != nil {
		t.Fatal(err)
	}
	judge, review := ws.Panes[RoleJudge], ws.Panes[RoleClaude]
	rf.rex[judge], rf.rex[review] = true, true
	e.setKind(KindCodex, func(k *config.Kind) { k.Wrapper = config.WrapperBypass })
	e.h.errs["AgentStart"] = &herdr.Error{Method: "agent.start", Code: herdr.CodeTimeout, Message: "not ready"}
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), judge, ""); err == nil || strings.Contains(err.Error(), "Removable Volumes") {
		t.Fatalf("err = %v, want the start's timeout with no grant (the echo came back)", err)
	}
	e.h.mu.Lock()
	gone := e.h.panes[slices.IndexFunc(e.h.panes, func(p herdr.Pane) bool { return p.ID == judge })]
	e.h.panes = slices.DeleteFunc(e.h.panes, func(p herdr.Pane) bool { return p.ID == judge })
	e.h.mu.Unlock()
	_ = e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), review, "") // a launch whose look no longer lists the judge's pane
	e.h.mu.Lock()
	e.h.panes = append(e.h.panes, gone) // a new terminal under its id
	e.h.mu.Unlock()
	delete(e.h.errs, "AgentStart")
	e.h.busy[judge] = true
	*asked = nil
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), judge, ""); err == nil || !strings.Contains(err.Error(), "Removable Volumes") {
		t.Fatalf("err = %v, want the grant named in a pane that came back under a gone pane's id", err)
	}
	if len(*asked) != 1 {
		t.Fatalf("HeldVolume was asked %+v, want once", *asked)
	}
}

// A wait cut short by the round's own context, not by the shell, and a
// pane with no folder on record name no volume, and ask nothing.
func TestAWaitTheRoundEndedOrAPaneWithNoFolderNamesNoGrant(t *testing.T) {
	e := newHintEnv(t, "rex")
	asked := withHeldVolume(e, onWork)
	timeout := &herdr.Error{Method: "agent.start", Code: herdr.CodeTimeout, Message: "not ready"}
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	if err := e.m.volumeHint(ctx, timeout, "w1:p1", slot1); err.Error() != timeout.Error() {
		t.Fatalf("volumeHint after the round's context ended = %v, want the error as it is", err)
	}
	if err := e.m.volumeHint(e.ctx, timeout, "w1:p1", ""); err.Error() != timeout.Error() {
		t.Fatalf("volumeHint with no folder = %v, want the error as it is", err)
	}
	if len(*asked) != 0 {
		t.Fatalf("HeldVolume was asked %+v", *asked)
	}
	if err := e.m.volumeHint(e.ctx, timeout, "w1:p1", slot1); !strings.Contains(err.Error(), "Removable Volumes") {
		t.Fatalf("volumeHint = %v, want the grant", err)
	}
}

// The hint is only where it is likely: herdr's panes (herdr asks for its
// own grant, as the app it is), a folder on the boot volume, and an error
// that is not a timeout say nothing of a volume; herdr does not even ask.
func TestALaunchNamesTheGrantOnlyWhereItIsLikely(t *testing.T) {
	timeout := &herdr.Error{Method: "agent.start", Code: herdr.CodeTimeout, Message: "not ready"}
	for _, c := range []struct {
		name    string
		backend string
		held    func(string, string) (string, string, bool)
		err     error
		asks    int
	}{
		{"herdr", "", onWork, timeout, 0},
		{"a folder on the boot volume", "herdr-core", func(string, string) (string, string, bool) { return "", "", false }, timeout, 1},
		{"no timeout", "rex", onWork, &herdr.Error{Method: "agent.start", Code: herdr.CodeInvalidRequest, Message: "boom"}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			if c.backend != "" {
				e = newHintEnv(t, c.backend)
			}
			asked := withHeldVolume(e, c.held)
			ws, err := e.m.EnsureWorkspace(e.ctx, e.pr, slot1, nil, "talkable#11920", []config.Role{e.spec(RoleJudge)})
			if err != nil {
				t.Fatal(err)
			}
			e.h.errs["AgentStart"] = c.err
			err = e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], "")
			if err == nil || strings.Contains(err.Error(), "Removable Volumes") {
				t.Fatalf("err = %v, want the start's error with no volume grant", err)
			}
			if len(*asked) != c.asks {
				t.Fatalf("HeldVolume was asked %+v, want %d times", *asked, c.asks)
			}
		})
	}
}
