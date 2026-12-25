package agents

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// loginRefused is Claude Code's record of an API call its lost login failed:
// error names the cause (authentication_failed).
func loginRefused(at time.Time, cause string) tline {
	l := apiError(at, "Please run /login · API Error: 401 Unauthorized")
	l["message"].(map[string]any)["model"] = "<synthetic>"
	l["error"] = cause
	return l
}

// loginStuck is claude-review's Claude Code blocked on its login error in a
// pane of the herdr-core kind: the run it was prompted for is over, and its
// transcript holds that prompt's turn and then end (its own lines).
func loginStuck(t *testing.T, end func(at time.Time) []tline) (*env, *shellBackend, string, store.Session) {
	t.Helper()
	e, b, pane, s := idleClaudeOverShim(t, hintBackends[1].backend, hintBackends[1].traits)
	tr := e.claudeTranscript()
	if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", claudeSID) }); err != nil {
		t.Fatal(err)
	}
	s = e.session(RoleClaude)
	run := e.runIn(RoleClaude, s)
	at := e.clock.Now()
	if err := e.st.UpdateRun(e.ctx, run.ID, func(u *store.RunUpdate) { u.Set("submitted_at", at) }); err != nil {
		t.Fatal(err)
	}
	if err := e.st.TransitionRun(e.ctx, run.ID, nil, store.RunFailed, func(u *store.RunUpdate) { u.Set("ended_at", at.Add(time.Minute)) }); err != nil {
		t.Fatal(err)
	}
	tr.add(humanPrompt(at.Add(time.Second), run.PromptText))
	tr.add(end(at.Add(time.Minute))...)
	b.SetBlocked(pane, KindClaude, authBlock)
	show(b, pane, claudeLoggedOut)
	shell := paneShell(t, b, pane)
	e.run.Rules = append(e.run.Rules, execx.Rule{Prefix: []string{"ps"}, Fn: func(execx.Cmd) (execx.Result, error) {
		row := fmt.Sprintf("%d %d %d S+ Wed Oct 28 10:15:00 2026 claude\n", proofClaudePID, shell, proofClaudePID)
		if e.psRow != nil {
			row = e.psRow(row)
		}
		return execx.Result{Stdout: fmt.Appendf(nil, "%d 1 %d Ss Wed Oct 28 09:00:00 2026 /bin/zsh\n%s", shell, shell, row)}, nil
	}})
	e.sigs.on = func(pid int, sig syscall.Signal) error { // it ends on the signal alone: no key reaches it
		if pid == proofClaudePID && sig == syscall.SIGTERM {
			b.SetForeground(pane)
		}
		return nil
	}
	e.clock.Add(time.Hour)
	return e, b, pane, s
}

func authFailed(at time.Time) []tline { return []tline{loginRefused(at, "authentication_failed")} }

// Only the CLI's own record of the session's last turn proves a lost login.
// The words on the screen, an earlier turn's error, another API error, a
// helper's one or a turn since do not, and neither does a session at a
// dialog, with a run in flight, or with text in its composer.
func TestOnlyTheTurnsOwnRecordProvesASessionStuckOnItsLogin(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(at time.Time) []tline
		set  func(e *env, b *shellBackend, pane string, s store.Session)
		want LoginHold
	}{
		{"the turn's own authentication error", authFailed, nil, ""},
		{"the error, then its turn's duration", func(at time.Time) []tline {
			return append(authFailed(at), turnEnded(at.Add(time.Second)))
		}, nil, ""},
		{"the words of it, another cause", func(at time.Time) []tline { return []tline{loginRefused(at, "rate_limit")} }, nil, LoginHoldNoProof},
		{"the words of it, no cause", func(at time.Time) []tline {
			return []tline{apiError(at, "Please run /login · API Error: 401 Unauthorized")}
		}, nil, LoginHoldNoProof},
		{"a turn that ended well", func(at time.Time) []tline { return []tline{assistantSays(at, "Done."), turnEnded(at)} }, nil, LoginHoldNoProof},
		{"a turn since that ended well", func(at time.Time) []tline {
			return append(authFailed(at), humanPrompt(at.Add(time.Minute), "go on"), assistantSays(at.Add(2*time.Minute), "Done."), turnEnded(at.Add(2*time.Minute)))
		}, nil, LoginHoldNoProof},
		{"a turn since still at work", func(at time.Time) []tline {
			return append(authFailed(at), humanPrompt(at.Add(time.Minute), "go on"))
		}, nil, LoginHoldNoProof},
		{"a subagent's error alone", func(at time.Time) []tline {
			l := loginRefused(at.Add(time.Second), "authentication_failed")
			l["isSidechain"] = true
			return []tline{assistantSays(at, "Done."), turnEnded(at), l}
		}, nil, LoginHoldNoProof},
		{"a subagent's work after the turn's own error", func(at time.Time) []tline {
			l := assistantSays(at.Add(time.Second), "Checked.")
			l["isSidechain"] = true
			return append(authFailed(at), l)
		}, nil, LoginHoldNoProof},
		{"bookkeeping rows after it", func(at time.Time) []tline {
			return append(authFailed(at), tline{"type": "cost-state"}, tline{"type": "last-prompt", "lastPrompt": "review"}, tline{"type": "api-request-route"})
		}, nil, ""},
		{"a permission prompt", authFailed, func(_ *env, b *shellBackend, pane string, _ store.Session) {
			b.SetBlocked(pane, KindClaude, "permission")
		}, LoginHoldNotLoggedOut},
		{"a question", authFailed, func(_ *env, b *shellBackend, pane string, _ store.Session) {
			b.SetBlocked(pane, KindClaude, "question")
		}, LoginHoldNotLoggedOut},
		{"at rest", authFailed, func(_ *env, b *shellBackend, pane string, _ store.Session) {
			b.SetStatus(pane, KindClaude, terminal.StatusIdle)
		}, LoginHoldNotLoggedOut},
		{"a dialog on the screen of a login's block", authFailed, func(_ *env, b *shellBackend, pane string, _ store.Session) {
			show(b, pane, claudeAsks)
		}, LoginHoldDialog},
		{"a draft in its composer", authFailed, func(_ *env, b *shellBackend, pane string, _ store.Session) {
			show(b, pane, "⏺ Review written.\n\n"+composerTop+"\n❯ please also look at\n"+composerRule+"\n")
		}, LoginHoldDraft},
		{"no composer", authFailed, func(_ *env, b *shellBackend, pane string, _ store.Session) {
			show(b, pane, "Select login method:\n")
		}, LoginHoldUnreadable},
		{"a later prompt the transcript lacks", authFailed, func(e *env, _ *shellBackend, _ string, s store.Session) {
			run := e.runIn(RoleClaude, s)
			if err := e.st.UpdateRun(e.ctx, run.ID, func(u *store.RunUpdate) { u.Set("submitted_at", e.clock.Now()) }); err != nil {
				e.t.Fatal(err)
			}
			if err := e.st.TransitionRun(e.ctx, run.ID, nil, store.RunFailed, nil); err != nil {
				e.t.Fatal(err)
			}
		}, LoginHoldNoProof},
		{"a program of another kind leads its pane", authFailed, func(e *env, b *shellBackend, pane string, _ store.Session) {
			e.psRow = func(row string) string { return strings.ReplaceAll(row, fmt.Sprint(proofClaudePID), "7") }
			b.SetForeground(pane, terminal.Proc{PID: 7, Name: "node"}, terminal.Proc{PID: proofClaudePID, Name: "2.1.336", Argv: []string{"claude"}})
		}, LoginHoldNoProcess},
		{"no start of its process", authFailed, func(e *env, _ *shellBackend, _ string, _ store.Session) {
			e.psRow = func(string) string { return "" }
		}, LoginHoldNoProcess},
		{"a run in flight", authFailed, func(e *env, _ *shellBackend, _ string, s store.Session) { e.runIn(RoleClaude, s) }, LoginHoldRunning},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, b, pane, s := loginStuck(t, c.end)
			if c.set != nil {
				c.set(e, b, pane, s)
			}
			end, hold, err := e.m.LoginStuck(e.ctx, s)
			if err != nil || hold != c.want {
				t.Fatalf("LoginStuck = %+v, %q, %v; want %q", end, hold, err, c.want)
			}
			if proven := !end.At.IsZero() && end.Session == s.ID && end.Pane == pane && end.Conversation == claudeSID && end.Run != ""; proven != (c.want == "") {
				t.Fatalf("the proof %+v, want one: %v", end, c.want == "")
			}
			if keys := keysPressed(b, pane); len(keys) != 0 {
				t.Fatalf("keys %q, want none", keys)
			}
		})
	}
}

// No other CLI writes a record that names a lost login for sure, so a Codex
// session is never proven, whatever its rollout says: a person ends it.
func TestACodexSessionHasNoLoginProof(t *testing.T) {
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	run := e.codexRun(RoleJudge, nil)
	s, err := e.st.SessionByID(e.ctx, *run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now()
	codexRollout(t, home, now.Add(-time.Hour), codexUserMessage(now.Add(time.Second), run.PromptText),
		taskComplete(now.Add(time.Minute), "unexpected status 401 Unauthorized", "unauthorized"),
		loginRefused(now.Add(time.Minute), "authentication_failed")) // not even a row of Claude Code's shape
	if at, ok := e.m.loginEndOf(e.ctx, s, run); ok {
		t.Fatalf("a Codex session is proven stuck at %v", at)
	}
}

// The agent ignores every key, as the real one did on 2026-12-24. The
// replacement types none: one SIGTERM to its one process ends it, and the
// session parks with its conversation for the next prompt.
func TestASessionStuckOnItsLoginEndsByOneSignalAndNoKey(t *testing.T) {
	e, b, pane, s := loginStuck(t, authFailed)
	for range 2 {
		if err := b.Keys(e.ctx, pane, terminal.KeyCtrlC); err != nil {
			t.Fatal(err)
		}
	}
	end, hold, err := e.m.LoginStuck(e.ctx, s)
	if err != nil || hold != "" {
		t.Fatalf("LoginStuck after two ctrl+c: %q, %v; want the agent still there", hold, err)
	}
	typed := len(keysPressed(b, pane))
	if err := e.m.ReplaceLoggedOut(e.ctx, s, end); err != nil {
		t.Fatal(err)
	}
	if keys := keysPressed(b, pane); len(keys) != typed {
		t.Fatalf("keys %q, want none from the replacement", keys[typed:])
	}
	if sent := e.sigs.all(); len(sent) != 1 || sent[0].pid != proofClaudePID || sent[0].sig != syscall.SIGTERM {
		t.Fatalf("signals %+v, want one SIGTERM to pid %d", sent, proofClaudePID)
	}
	if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionParked || store.Deref(got.SessionID) != claudeSID {
		t.Fatalf("session %+v, want parked with its conversation", got)
	}
}

// An agent that ignores the signal too gets no second one and no SIGKILL:
// its session stays live, and the error says that the try failed.
func TestAnAgentThatIgnoresTheSignalIsLeft(t *testing.T) {
	e, _, _, s := loginStuck(t, authFailed)
	e.sigs.on = nil
	end, _, err := e.m.LoginStuck(e.ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.ReplaceLoggedOut(e.ctx, s, end); err == nil || errors.Is(err, ErrLoginChanged) {
		t.Fatalf("ReplaceLoggedOut = %v, want a failed try", err)
	}
	if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionLive || len(e.sigs.all()) != 1 {
		t.Fatalf("session %s, signals %+v; want it live after one", got.State, e.sigs.all())
	}
}

// A pid that went to another process between the last proof and the signal
// gets nothing: the start is read again right before it.
func TestAReusedPidGetsNoSignal(t *testing.T) {
	e, _, _, s := loginStuck(t, authFailed)
	end, _, err := e.m.LoginStuck(e.ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	e.psRow = func(row string) string {
		if reads++; reads > 1 { // the revalidation's own look still sees the agent
			return strings.Replace(row, "10:15:00", "10:59:59", 1)
		}
		return row
	}
	if err := e.m.ReplaceLoggedOut(e.ctx, s, end); !errors.Is(err, ErrLoginChanged) {
		t.Fatalf("ReplaceLoggedOut = %v, want ErrLoginChanged", err)
	}
	if reads != 2 || len(e.sigs.all()) != 0 {
		t.Fatalf("%d looks at the process, signals %+v; want 2 and none", reads, e.sigs.all())
	}
}

// Whatever changed since the proof stops the replacement before it touches
// anything: the session stays live in its pane.
func TestASessionThatChangedSinceItsProofIsNotReplaced(t *testing.T) {
	for name, change := range map[string]func(e *env, b *shellBackend, pane string, s store.Session, end *LoginEnd){
		"a dialog came up": func(_ *env, b *shellBackend, pane string, _ store.Session, _ *LoginEnd) {
			b.SetBlocked(pane, KindClaude, "permission")
		},
		"text in its composer": func(_ *env, b *shellBackend, pane string, _ store.Session, _ *LoginEnd) {
			show(b, pane, "⏺ Review written.\n\n"+composerTop+"\n❯ wait\n"+composerRule+"\n")
		},
		"a run began":     func(e *env, _ *shellBackend, _ string, s store.Session, _ *LoginEnd) { e.runIn(RoleClaude, s) },
		"another process": func(_ *env, _ *shellBackend, _ string, _ store.Session, end *LoginEnd) { end.PID++ },
		"another start of the pid": func(_ *env, _ *shellBackend, _ string, _ store.Session, end *LoginEnd) {
			end.Started = "Thu Jan  1 00:00:00 2026"
		},
		"another pane": func(_ *env, _ *shellBackend, _ string, _ store.Session, end *LoginEnd) { end.Pane += "x" },
		"another turn": func(_ *env, _ *shellBackend, _ string, _ store.Session, end *LoginEnd) {
			end.At = end.At.Add(-time.Hour)
		},
		"another conversation": func(e *env, _ *shellBackend, _ string, s store.Session, _ *LoginEnd) {
			if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", proofSID) }); err != nil {
				e.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, b, pane, s := loginStuck(t, authFailed)
			end, hold, err := e.m.LoginStuck(e.ctx, s)
			if err != nil || hold != "" {
				t.Fatalf("LoginStuck: %q, %v", hold, err)
			}
			change(e, b, pane, s, &end)
			if err := e.m.ReplaceLoggedOut(e.ctx, s, end); !errors.Is(err, ErrLoginChanged) {
				t.Fatalf("ReplaceLoggedOut = %v, want ErrLoginChanged", err)
			}
			if _, err := e.m.d.Herdr.PaneGet(e.ctx, pane); err != nil {
				t.Fatalf("its pane: %v, want it kept", err)
			}
			if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionLive || len(keysPressed(b, pane)) != 0 || len(e.sigs.all()) != 0 {
				t.Fatalf("session %s, keys %q, signals %+v; want it live and neither", got.State, keysPressed(b, pane), e.sigs.all())
			}
		})
	}
}
