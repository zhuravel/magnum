package agents

import (
	"context"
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
