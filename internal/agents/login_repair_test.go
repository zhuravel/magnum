package agents

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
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
// pane of the herdr-core kind: the run it was prompted for is over, its
// transcript holds that prompt's turn and then end (its own lines), and its
// StopFailure hook named its conversation from the pane.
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
	e.m.noteConversation(e.ctx, s, ownEvent(e, s, agenthooks.NameStopFailure, claudeSID))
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

// nobody is a caller's recheck that finds nothing against the replacement.
func nobody(context.Context) error { return nil }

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
		}, nil, LoginHoldPerson},
		{"a turn since still at work", func(at time.Time) []tline {
			return append(authFailed(at), humanPrompt(at.Add(time.Minute), "go on"))
		}, nil, LoginHoldPerson},
		{"a person's turn since that failed on the login too", func(at time.Time) []tline {
			return append(authFailed(at), append([]tline{humanPrompt(at.Add(20*time.Minute), "are you there?")}, authFailed(at.Add(21*time.Minute))...)...)
		}, nil, LoginHoldPerson},
		{"a command since, and its own login error", func(at time.Time) []tline {
			return append(authFailed(at), append([]tline{userPrompt(at.Add(time.Minute), "<command-name>/review</command-name>")}, authFailed(at.Add(2*time.Minute))...)...)
		}, nil, LoginHoldPerson},
		{"a person's prompt that waits in its queue", func(at time.Time) []tline {
			return append(authFailed(at), tline{"type": "queue-operation", "operation": "enqueue", "timestamp": at.Add(time.Minute).Format(time.RFC3339Nano), "content": "are you there?"})
		}, nil, LoginHoldPerson},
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
		{"a wrapper that leads its pane, all the backend names", authFailed, func(_ *env, b *shellBackend, pane string, _ store.Session) {
			b.SetForeground(pane, terminal.Proc{PID: 7, Name: "mise", Argv: []string{"mise", "exec", "--", "claude"}})
			b.SetBlocked(pane, KindClaude, authBlock)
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
		humanPrompt(now.Add(time.Second), run.PromptText), loginRefused(now.Add(time.Minute), "authentication_failed")) // not even rows of Claude Code's shape
	if at, hold := e.m.loginEndOf(e.ctx, s, run); hold != LoginHoldNoProof {
		t.Fatalf("a Codex session is proven stuck at %v (%q)", at, hold)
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
	if err := e.m.ReplaceLoggedOut(e.ctx, s, end, nobody); err != nil {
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
	if err := e.m.ReplaceLoggedOut(e.ctx, s, end, nobody); err == nil || errors.Is(err, ErrLoginChanged) {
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
	if err := e.m.ReplaceLoggedOut(e.ctx, s, end, nobody); !errors.Is(err, ErrLoginChanged) {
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
			if err := e.m.ReplaceLoggedOut(e.ctx, s, end, nobody); !errors.Is(err, ErrLoginChanged) {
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

// A lost login blocks every Claude Code at once, a person's own in the same
// pane too. The process gets the signal only while the pane is the
// session's and its agent's own hooks named the session's conversation from
// that very process; with no record, or one that says anything else, a
// person decides. Checked again right before the signal.
func TestOnlyTheSessionsOwnConversationsProcessIsEnded(t *testing.T) {
	storetest.Parallel(t)
	for name, change := range map[string]func(c *paneConversation){
		"no record":            nil,
		"another conversation": func(c *paneConversation) { c.Conversation = proofSID },
		"another process":      func(c *paneConversation) { c.Group = 4242 },
		"another shell":        func(c *paneConversation) { c.Shell++ },
		"another pane":         func(c *paneConversation) { c.Pane += "x" },
		"an ended session":     func(c *paneConversation) { c.Void = true },
		"a /clear under way":   func(c *paneConversation) { c.Ended = true },
	} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, late %v", name, late), func(t *testing.T) {
				e, _, _, s := loginStuck(t, authFailed)
				spoil := func() {
					c, ok := e.m.paneConversation(e.ctx, s.ID)
					if !ok {
						t.Fatal("the agent's StopFailure hook left no record")
					}
					e.m.dropConversation(e.ctx, s.ID)
					if change != nil {
						change(&c)
						e.m.keepConversation(e.ctx, s.ID, c)
					}
				}
				if !late {
					spoil()
					if _, hold, err := e.m.LoginStuck(e.ctx, s); err != nil || hold != LoginHoldConversation {
						t.Fatalf("LoginStuck: %q, %v; want %q", hold, err, LoginHoldConversation)
					}
					return
				}
				end, hold, err := e.m.LoginStuck(e.ctx, s)
				if err != nil || hold != "" {
					t.Fatalf("LoginStuck: %q, %v", hold, err)
				}
				err = e.m.ReplaceLoggedOut(e.ctx, s, end, func(context.Context) error { spoil(); return nil })
				if !errors.Is(err, ErrLoginChanged) || len(e.sigs.all()) != 0 {
					t.Fatalf("ReplaceLoggedOut = %v, signals %+v; want ErrLoginChanged and none", err, e.sigs.all())
				}
			})
		}
	}
}

// A pane whose agent the backend names as another one is not the session's,
// whatever its hooks said there before.
func TestAnotherAgentsPaneGetsNoSignal(t *testing.T) {
	e, _, pane, s := loginStuck(t, authFailed)
	s.AgentName = new("mg-t-11920-other")
	if _, hold, err := e.m.loginProcess(e.ctx, s, pane); err != nil || hold != LoginHoldConversation {
		t.Fatalf("loginProcess: %q, %v; want %q", hold, err, LoginHoldConversation)
	}
}

// The pids of another machine's terminal mean nothing here: nothing is read
// for them.
func TestATerminalOfAnotherMachineHasNoProcessHere(t *testing.T) {
	e, b, pane, s := loginStuck(t, authFailed)
	before := len(b.Calls())
	if _, hold, err := e.m.loginProcess(e.ctx, s, "far/"+pane); err != nil || hold != LoginHoldNoProcess || len(b.Calls()) != before {
		t.Fatalf("loginProcess: %q, %v, calls %+v; want %q and none", hold, err, b.Calls()[before:], LoginHoldNoProcess)
	}
}

// The link of the process to the conversation is in the registry, so a
// daemon that started again since still has it.
func TestALoginProofSurvivesARestartOfTheDaemon(t *testing.T) {
	e, _, _, s := loginStuck(t, authFailed)
	sleep := e.m.sleep
	e.m = New(e.m.d)
	e.m.sleep = sleep
	if _, err := e.m.Observe(e.ctx); err != nil { // the passes remove the records of sessions that ended
		t.Fatal(err)
	}
	end, hold, err := e.m.LoginStuck(e.ctx, s)
	if err != nil || hold != "" {
		t.Fatalf("LoginStuck after a restart: %q, %v", hold, err)
	}
	if err := e.m.ReplaceLoggedOut(e.ctx, s, end, nobody); err != nil || len(e.sigs.all()) != 1 {
		t.Fatalf("ReplaceLoggedOut = %v, signals %+v", err, e.sigs.all())
	}
}

// A text magnum typed later within the run (a continuation) is magnum's
// newest prompt: the turn it began proves the login lost, and is no
// person's.
func TestAContinuationsFailedTurnIsMagnumsOwn(t *testing.T) {
	const text = "Go on with the review."
	e, _, pane, s := loginStuck(t, func(at time.Time) []tline {
		return append([]tline{assistantSays(at, "Done."), turnEnded(at), humanPrompt(at.Add(time.Minute), text)}, authFailed(at.Add(2*time.Minute))...)
	})
	if _, hold, _ := e.m.LoginStuck(e.ctx, s); hold != LoginHoldPerson {
		t.Fatalf("a prompt magnum has no record of: %q, want %q", hold, LoginHoldPerson)
	}
	run, _, err := e.m.newestPrompted(e.ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now()
	e.clock.Add(-time.Hour) // when it was typed
	if _, err := e.st.OpenDelivery(e.ctx, store.Delivery{SessionID: s.ID, RunID: &run.ID, What: store.DeliverPrompt, Backend: terminal.BackendHerdrCore,
		Pane: pane, Digest: PromptDigest(text), Bytes: len(text), State: store.DeliveryIntent}, false); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(now.Sub(e.clock.Now()))
	if end, hold, err := e.m.LoginStuck(e.ctx, s); err != nil || hold != "" || !end.Prompted.Equal(*run.SubmittedAt) {
		t.Fatalf("LoginStuck = %+v, %q, %v; want it proven, prompted at the run's submission", end, hold, err)
	}
}

// What only the caller knows (a pin, a person) is asked again right before
// the signal, and a wait for the pane's turn ends: neither acts.
func TestTheCallersRecheckAndAHeldPaneStopTheReplacement(t *testing.T) {
	storetest.Serial(t)
	wait := loginTurnWait
	loginTurnWait = 10 * time.Millisecond
	t.Cleanup(func() { loginTurnWait = wait })
	e, _, _, s := loginStuck(t, authFailed)
	end, hold, err := e.m.LoginStuck(e.ctx, s)
	if err != nil || hold != "" {
		t.Fatalf("LoginStuck: %q, %v", hold, err)
	}
	pinned := errors.New("pinned")
	if err := e.m.ReplaceLoggedOut(e.ctx, s, end, func(context.Context) error { return pinned }); !errors.Is(err, ErrLoginChanged) || !errors.Is(err, pinned) {
		t.Fatalf("ReplaceLoggedOut with a recheck against it = %v", err)
	}
	release, err := e.m.turnAt(e.ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	began := time.Now()
	if err := e.m.ReplaceLoggedOut(e.ctx, s, end, nobody); !errors.Is(err, ErrLoginChanged) || time.Since(began) > 10*time.Second {
		t.Fatalf("ReplaceLoggedOut while a note holds the pane = %v after %s", err, time.Since(began))
	}
	if sent := e.sigs.all(); len(sent) != 0 {
		t.Fatalf("signals %+v, want none", sent)
	}
}
