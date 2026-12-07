package agents

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// The backends whose panes report their programs' status as a hint (the
// shim's Rex and herdr-core), with the traits their fakes take.
var hintBackends = []struct {
	name, backend string
	traits        terminal.Traits
}{
	{"rex", terminal.BackendRex, terminal.Traits{Splits: true, IDsSurviveRestart: true, StatusTimes: true}},
	{"herdr-core", terminal.BackendHerdrCore, hcEnvTraits},
}

// The process of claude-review's Claude Code in the proof tests, the shell
// that runs its hook script (Claude Code starts each hook detached, so the
// hook's own process group is its own), and the conversation its row
// records.
const (
	proofClaudePID = 7311
	proofHookPID   = 7390
	proofSID       = "5f0c2a8e-3b1d-4c6e-9a7f-0d2e4b6c8a10"
)

// idleClaudeOverShim starts the core roles over a fake of backend and
// traits tr: claude-review's Claude Code (pid proofClaudePID) idle at a bare
// composer, deaf to ctrl+c and quit by its exit keys' enter (its pane an
// idle shell again), its row recording conversation proofSID. It returns
// the env, the backend, the review's pane and its session.
func idleClaudeOverShim(t *testing.T, backend string, tr terminal.Traits) (*env, *shellBackend, string, store.Session) {
	t.Helper()
	e, b := newShimEnvOn(t, backend, tr)
	var pane string
	script(b, atRest, nil, func(p, key string) {
		if p == pane && key == string(terminal.KeyEnter) {
			b.SetForeground(p) // its /exit: the shell again
		}
	})
	ws := e.started()
	pane = ws.Panes[RoleClaude]
	b.SetForeground(pane, terminal.Proc{PID: proofClaudePID, Name: "2.1.336", Argv: []string{"claude"}})
	show(b, pane, claudeAtPrompt)
	s := e.session(RoleClaude)
	if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", proofSID) }); err != nil {
		t.Fatal(err)
	}
	s = e.session(RoleClaude)
	return e, b, pane, s
}

// ownEvent is a hook event of conversation sid from session s's pane as a
// Rex or herdr-core pane sends it: its key (MAGNUM_AGENT, the row's agent
// name), no herdr pane id, and the ancestors of the hook claude-review's
// Claude Code (proofClaudePID) ran (sentBy).
func ownEvent(s store.Session, name, sid string) agenthooks.Event {
	return sentBy(agenthooks.Event{V: agenthooks.Version, Agent: agenthooks.AgentClaude, Name: name, SessionID: sid,
		PaneKey: store.Deref(s.AgentName)}, proofClaudePID)
}

// sentBy is ev as the hook that the agent of pid ran sends it: its
// ancestors are the hook script's shell, the agent, and the agent's shell
// and on up.
func sentBy(ev agenthooks.Event, pid int) agenthooks.Event {
	ev.Ancestors = []int{proofHookPID, pid, 501, 400}
	return ev
}

// keysPressed are the keys the backend was asked to press in pane (its Keys
// calls, kept after the pane closed), in order.
func keysPressed(b *shellBackend, pane string) []string {
	var out []string
	for _, c := range b.Calls() {
		if c.Method == "Keys" && c.Target == pane {
			out = append(out, c.Args...)
		}
	}
	return out
}

// Off herdr, the early park and the quit of an idle Claude at its bare
// composer go as on herdr once the agent's own hooks named the pane's
// conversation: one ctrl+c, then its exit keys (/exit and enter), its pane
// an idle shell, its session parked with its conversation. Before, the
// shim gave no agent_session and every such quit failed busy with no key
// ("no longer shows claude-review's conversation before its ctrl+c").
func TestAnIdleClaudeOffHerdrIsQuitOnceItsHooksNamedItsConversation(t *testing.T) {
	for _, on := range hintBackends {
		for _, c := range []struct {
			name string
			quit func(e *env, s store.Session) error
		}{
			{"the early park", func(e *env, s store.Session) error {
				parked, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
				if err == nil && (len(parked) != 1 || parked[0].ID != s.ID) {
					err = errors.New("it parked no session")
				}
				return err
			}},
			{"the quit before the checkout moves", func(e *env, s store.Session) error { return e.m.Quit(e.ctx, s) }},
		} {
			t.Run(on.name+", "+c.name, func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				if err := c.quit(e, s); err != nil {
					t.Fatalf("%s: %v", c.name, err)
				}
				want := append([]string{"ctrl+c"}, e.exitKeys(KindClaude)...)
				if got := keysPressed(b, pane); !slices.Equal(got, want) {
					t.Fatalf("keys to the review's pane %q, want %q: one ctrl+c, then the exit keys", got, want)
				}
				if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionParked || store.Deref(got.SessionID) != proofSID {
					t.Fatalf("session %+v, want parked with its conversation", got)
				}
			})
		}
	}
}

// The conversations of the proof tests that are not the session's.
const (
	otherSID = "9d8c7b6a-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	newerSID = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
)

// The reasons the look gives for a pane off herdr without the proof.
const (
	noHook       = "has no hook of claude-review's agent naming its conversation"
	otherConv    = "last had claude-review's hooks name another conversation"
	otherShell   = "runs another shell than the one where claude-review's hooks named its conversation"
	otherProcess = "runs another process than the one whose hooks named claude-review's conversation"
)

// unreadDuring runs f while every Process b answers goes through blank.
func unreadDuring(b *shellBackend, blank func(*terminal.Process), f func()) {
	b.mu.Lock()
	b.unread = blank
	b.mu.Unlock()
	f()
	b.mu.Lock()
	b.unread = nil
	b.mu.Unlock()
}

// parkRefused runs the early park of s and checks it failed busy saying
// why, with no key pressed in pane and s still live.
func parkRefused(t *testing.T, e *env, b *shellBackend, pane string, s store.Session, why string) {
	t.Helper()
	_, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
	if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), why) {
		t.Fatalf("park = %v, want ErrBusy because the pane %s", err, why)
	}
	if got := keysPressed(b, pane); len(got) != 0 {
		t.Fatalf("keys to the review's pane %q, want none (%v)", got, err)
	}
	if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionLive {
		t.Fatalf("session %s, want live", got.State)
	}
}

// parked runs the early park of s and checks it quit the agent with one
// ctrl+c and the exit keys and parked s.
func parked(t *testing.T, e *env, b *shellBackend, pane string, s store.Session) {
	t.Helper()
	got, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
	if err != nil || len(got) != 1 || got[0].ID != s.ID {
		t.Fatalf("park = %+v, %v; want the session parked", got, err)
	}
	if want := append([]string{"ctrl+c"}, e.exitKeys(KindClaude)...); !slices.Equal(keysPressed(b, pane), want) {
		t.Fatalf("keys to the review's pane %q, want %q", keysPressed(b, pane), want)
	}
}

// Off herdr the keys reach only the pane whose agent's own hooks named the
// session's conversation from it, while the process that ran those hooks
// is still the pane's foreground in the shell it ran in, idle: a pane with
// no hook since the daemon knew it, whose hooks named another conversation
// (someone else's Claude, a /clear), whose foreground is another process
// (an agent someone started later in the pane, whatever its name), whose id
// came back with another shell (a server's restart, the core's wipe), whose
// recorded conversation ended, whose agent works, or whose only events are
// not the session's own conversation (an event naming the pane alone, a
// subagent's, a Codex helper's, another kind's, an id of another shape)
// gets no key: the park fails busy saying why and the session stays live.
func TestAPaneOffHerdrGetsNoKeyWithoutProofOfTheSessionsOwnConversation(t *testing.T) {
	for _, on := range hintBackends {
		for _, c := range []struct {
			name, why string
			before    func(e *env, b *shellBackend, pane string, s store.Session)
		}{
			{"no hook since the daemon knew the pane", noHook, func(*env, *shellBackend, string, store.Session) {}},
			{"hooks of another conversation", otherConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, otherSID))
			}},
			{"a new conversation in another process of the pane", otherConv, func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				b.SetForeground(pane, terminal.Proc{PID: proofClaudePID + 1, Name: "2.1.336", Argv: []string{"claude"}})
				e.wake(sentBy(ownEvent(s, agenthooks.NameSessionStart, newerSID), proofClaudePID+1))
			}},
			{"a later prompt of another conversation without its SessionStart", otherConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				e.wake(ownEvent(s, agenthooks.NameUserPromptSubmit, newerSID)) // only a SessionStart moves the row's id
			}},
			{"a new conversation whose id another session holds", otherConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				judge := e.session(RoleJudge)
				if err := e.st.UpdateSession(e.ctx, judge.ID, func(u *store.SessionUpdate) { u.Set("session_id", newerSID) }); err != nil {
					e.t.Fatal(err)
				}
				e.wake(ownEvent(s, agenthooks.NameSessionStart, newerSID))
			}},
			{"a new conversation in another shell of the pane's id", otherConv, func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				b.Restart() // new shells under the same ids, an agent with the old pid in this one
				b.SetForeground(pane, terminal.Proc{PID: proofClaudePID, Name: "2.1.336", Argv: []string{"claude"}})
				b.SetStatus(pane, KindClaude, terminal.StatusIdle)
				e.wake(ownEvent(s, agenthooks.NameSessionStart, newerSID))
			}},
			{"a second /clear after one whose id another session held", otherConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				judge := e.session(RoleJudge)
				if err := e.st.UpdateSession(e.ctx, judge.ID, func(u *store.SessionUpdate) { u.Set("session_id", newerSID) }); err != nil {
					e.t.Fatal(err)
				}
				e.wake(ownEvent(s, agenthooks.NameSessionStart, newerSID)) // the row keeps proofSID
				// A move from newerSID, which the row never had: the row keeps its id.
				e.wake(ownEvent(s, agenthooks.NameSessionStart, "5e6f7a8b-9c0d-4e1f-8a2b-3c4d5e6f7a8b"))
			}},
			// Only the pane's agent proves its conversation: the event must
			// list the process that leads the pane's foreground among its
			// sender's ancestors. One that lists none (an older hook-event,
			// or a hook whose agent exited before it ran: its parent is pid
			// 1) or another process's (P3-1: the same conversation resumed
			// in another pane, which carries the same key) proves nothing.
			{"an event with no ancestors", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				ev := ownEvent(s, agenthooks.NameStop, proofSID)
				ev.Ancestors = nil
				e.wake(ev)
			}},
			{"an event with an empty list of ancestors", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				ev := ownEvent(s, agenthooks.NameStop, proofSID)
				ev.Ancestors = []int{}
				e.wake(ev)
			}},
			{"an event from another process than the pane's agent", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(sentBy(ownEvent(s, agenthooks.NameStop, proofSID), 9001))
			}},
			{"an event with another key naming the pane", noHook, func(e *env, _ *shellBackend, pane string, _ store.Session) {
				e.wake(sentBy(agenthooks.Event{V: agenthooks.Version, Agent: agenthooks.AgentClaude, Name: agenthooks.NameStop,
					SessionID: proofSID, Pane: pane, PaneKey: "mg-11920-claude-review-0ther0"}, proofClaudePID))
			}},
			// The look itself needs the shell and the group it recorded: a
			// backend that names no foreground or no shell at the look
			// proves neither.
			{"a look while the backend named no foreground", otherProcess, func(e *env, b *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				b.mu.Lock()
				b.unread = func(p *terminal.Process) { p.ForegroundGroup, p.Foreground = 0, nil }
				b.mu.Unlock()
			}},
			{"a look while the backend named no shell", otherShell, func(e *env, b *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				b.mu.Lock()
				b.unread = func(p *terminal.Process) { p.ShellPID = 0 }
				b.mu.Unlock()
			}},
			{"an agent started later in the pane", otherProcess, func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				b.SetForeground(pane, terminal.Proc{PID: proofClaudePID + 1, Name: "2.1.336", Argv: []string{"claude"}})
			}},
			{"the pane's id with another shell", otherShell, func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				b.Restart() // new shells under the same ids, the programs gone
				b.SetForeground(pane, terminal.Proc{PID: proofClaudePID, Name: "2.1.336", Argv: []string{"claude"}})
				b.SetStatus(pane, KindClaude, terminal.StatusIdle)
			}},
			{"the recorded conversation ended", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				e.wake(ownEvent(s, agenthooks.NameSessionEnd, proofSID))
			}},
			{"an agent at work", "claude-review is working", func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				b.SetStatus(pane, KindClaude, terminal.StatusWorking)
			}},
			{"an event naming the pane alone", noHook, func(e *env, _ *shellBackend, pane string, _ store.Session) {
				e.wake(agenthooks.Event{V: agenthooks.Version, Agent: agenthooks.AgentClaude, Name: agenthooks.NameStop, SessionID: proofSID, Pane: pane})
			}},
			{"a row without its key and an event naming the pane alone", noHook, func(e *env, _ *shellBackend, pane string, s store.Session) {
				if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("agent_name", nil) }); err != nil {
					e.t.Fatal(err)
				}
				e.wake(agenthooks.Event{V: agenthooks.Version, Agent: agenthooks.AgentClaude, Name: agenthooks.NameStop, SessionID: proofSID, Pane: pane})
			}},
			{"a subagent's", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				ev := ownEvent(s, agenthooks.NameStop, proofSID)
				ev.AgentID = "a1b2c3"
				e.wake(ev)
			}},
			{"a Codex helper's", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				ev := ownEvent(s, agenthooks.NameStop, proofSID)
				ev.CodexThread = otherSID
				e.wake(ev)
			}},
			{"another kind's", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				ev := ownEvent(s, agenthooks.NameStop, proofSID)
				ev.Agent = agenthooks.AgentCodex
				e.wake(ev)
			}},
			{"an id of another shape", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", "claude-id") }); err != nil {
					e.t.Fatal(err)
				}
				e.wake(ownEvent(s, agenthooks.NameStop, "claude-id"))
			}},
			// The process read right after a hook proves nothing when the
			// pane shows its shell then (the agent gone), or when the backend
			// names no foreground (herdr-core, a moment after a start) or no
			// shell (Rex, a process it cannot place under one).
			{"a hook while the pane showed its shell", noHook, func(e *env, b *shellBackend, pane string, s store.Session) {
				b.SetForeground(pane)
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				b.SetForeground(pane, terminal.Proc{PID: proofClaudePID, Name: "2.1.336", Argv: []string{"claude"}})
			}},
			{"a hook while the backend named no foreground", noHook, func(e *env, b *shellBackend, _ string, s store.Session) {
				unreadDuring(b, func(p *terminal.Process) { p.ForegroundGroup, p.Foreground = 0, nil },
					func() { e.wake(ownEvent(s, agenthooks.NameStop, proofSID)) })
			}},
			{"a hook while the backend named no shell", noHook, func(e *env, b *shellBackend, _ string, s store.Session) {
				unreadDuring(b, func(p *terminal.Process) { p.ShellPID = 0 },
					func() { e.wake(ownEvent(s, agenthooks.NameStop, proofSID)) })
			}},
		} {
			t.Run(on.name+", "+c.name, func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
				c.before(e, b, pane, s)
				parkRefused(t, e, b, pane, e.session(RoleClaude), c.why)
			})
		}
	}
}

// The newest event of the session's own conversation from the pane's agent
// wins: a resume's SessionStart in a new process of the pane (the same
// conversation, the new process among its ancestors) moves the proof to
// that process, or removes it when the pane's process cannot be read then
// or its sender is not known (no ancestors), as does an event of another
// conversation then; an event of another conversation from another process
// than the pane's agent, a SessionEnd of another conversation, and a later
// event of the same conversation whose process cannot be read leave it
// alone.
func TestTheNewestHookOfTheSessionsConversationMovesItsProof(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name+", a resume in a new process", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			b.SetForeground(pane, terminal.Proc{PID: proofClaudePID + 7, Name: "2.1.336", Argv: []string{"claude"}})
			e.wake(sentBy(ownEvent(s, agenthooks.NameSessionStart, proofSID), proofClaudePID+7))
			parked(t, e, b, pane, s)
		})
		t.Run(on.name+", another conversation from another process", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			e.wake(sentBy(ownEvent(s, agenthooks.NameSessionStart, otherSID), 9001)) // says nothing of the pane
			parked(t, e, b, pane, s)
		})
		t.Run(on.name+", a resume whose sender is not known", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			ev := ownEvent(s, agenthooks.NameSessionStart, proofSID)
			ev.Ancestors = nil
			e.wake(ev)
			parkRefused(t, e, b, pane, s, noHook)
		})
		t.Run(on.name+", the end of another conversation", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			e.wake(ownEvent(s, agenthooks.NameSessionEnd, otherSID))
			parked(t, e, b, pane, s)
		})
		t.Run(on.name+", a resume whose process cannot be read", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			b.Fail("Process", terminal.ErrUnavailable)
			e.wake(ownEvent(s, agenthooks.NameSessionStart, proofSID))
			b.Fail("Process", nil)
			parkRefused(t, e, b, pane, s, noHook)
		})
		t.Run(on.name+", another conversation whose process cannot be read", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			b.Fail("Process", terminal.ErrUnavailable)
			e.wake(ownEvent(s, agenthooks.NameUserPromptSubmit, otherSID))
			b.Fail("Process", nil)
			parkRefused(t, e, b, pane, s, noHook)
		})
		t.Run(on.name+", a Stop whose process cannot be read", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			b.Fail("Process", terminal.ErrUnavailable)
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID)) // the same process's: the proof stays
			b.Fail("Process", nil)
			parked(t, e, b, pane, s)
		})
	}
}

// The proof is in the registry: an idle agent sends no hook until its next
// prompt, so a daemon that restarts after the agent's last hook still
// parks it.
func TestThePaneConversationsProofOutlivesARestartOfTheDaemon(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			sleep := e.m.sleep
			e.m = New(e.m.d) // the daemon's restart: a new Manager over the same registry and panes
			e.m.sleep = sleep
			parked(t, e, b, pane, s)
		})
	}
}

// A record goes once its session is no longer starting or live: the first
// pass of a daemon removes one an earlier run left for a session no longer
// live and keeps a live session's, and the pass after a park removes the
// record a hook wrote since the first pass.
func TestAPaneConversationsProofGoesWithItsSession(t *testing.T) {
	t.Run("an earlier run's", func(t *testing.T) {
		e, _, _, s := idleClaudeOverShim(t, terminal.BackendRex, hintBackends[0].traits)
		e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
		left := store.KVSessionConversation(9999) // an earlier run's, of a session no longer live
		if err := e.st.SetKV(e.ctx, left, `{"pane":"p9","conversation":"`+otherSID+`","group":1,"shell":2}`); err != nil {
			t.Fatal(err)
		}
		e.observe()
		if _, ok := e.kv(left); ok {
			t.Fatal("the record of a session no longer live is still there after the first pass")
		}
		if _, ok := e.kv(store.KVSessionConversation(s.ID)); !ok {
			t.Fatal("the first pass removed the record of a live session")
		}
	})
	t.Run("an earlier run's, over the router", func(t *testing.T) {
		e, _ := newRouterEnv(t) // the router's own Herdr names no hint: its panes may be off herdr all the same
		e.started()
		left := store.KVSessionConversation(9999)
		if err := e.st.SetKV(e.ctx, left, `{"pane":"p9","conversation":"`+otherSID+`","group":1,"shell":2}`); err != nil {
			t.Fatal(err)
		}
		e.observe()
		if _, ok := e.kv(left); ok {
			t.Fatal("the record of a session no longer live is still there after the router's first pass")
		}
	})
	t.Run("a parked session's", func(t *testing.T) {
		e, b, pane, s := idleClaudeOverShim(t, terminal.BackendRex, hintBackends[0].traits)
		e.observe() // the first pass, before any record
		e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
		if _, ok := e.kv(store.KVSessionConversation(s.ID)); !ok {
			t.Fatal("no record of the pane's conversation after its agent's hook")
		}
		parked(t, e, b, pane, s)
		e.observe()
		if v, ok := e.kv(store.KVSessionConversation(s.ID)); ok {
			t.Fatalf("the record %s is still there after the session parked", v)
		}
	})
}

// On herdr alone, the observe passes read no record of the panes'
// conversations (the T5 review's P3-7): a Manager on herdr writes none, so
// its first pass leaves a row an earlier run off herdr left (of a session
// no longer live, which nothing reads) where it is.
func TestOnHerdrThePassesReadNoConversationRecord(t *testing.T) {
	e := newEnv(t)
	e.started()
	left := store.KVSessionConversation(9999)
	if err := e.st.SetKV(e.ctx, left, `{"pane":"p9","conversation":"`+otherSID+`","group":1,"shell":2}`); err != nil {
		t.Fatal(err)
	}
	e.observe()
	if _, ok := e.kv(left); !ok {
		t.Fatal("the first pass on herdr read the records and removed one: want no read on herdr")
	}
}

// On herdr, herdr's agent_session decides, as before: a hook event records
// nothing and reads no process.
func TestOnHerdrAHookRecordsNoConversation(t *testing.T) {
	e := newEnv(t)
	ws := e.started()
	s := e.session(RoleClaude)
	n := len(e.h.calls)
	e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
	if slices.Contains(e.h.calls[n:], "PaneProcessInfo "+ws.Panes[RoleClaude]) {
		t.Fatalf("herdr calls %q, want no process read for the hook", e.h.calls[n:])
	}
	if keys, err := e.st.KVKeys(e.ctx, store.KVSessionConversations); err != nil || len(keys) != 0 {
		t.Fatalf("records %q (%v), want none on herdr", keys, err)
	}
}

// A /clear or a /resume typed in a magnum pane off herdr moves the
// session's own agent (the same process, whose earlier hooks proved the
// row's conversation from the pane) to a new conversation: its
// SessionStart names it, and as herdr's reported conversation wins on
// herdr, it becomes the session's, the row's id and the proof, with one
// EventSessionID naming the id it replaced. The park and the quit then
// reach the agent, and the row parks the conversation it runs.
func TestAClearInTheSessionsOwnAgentMakesItsNewConversationTheSessions(t *testing.T) {
	for _, on := range hintBackends {
		for _, source := range []string{"clear", "resume"} {
			t.Run(on.name+", a "+source, func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
				e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
				ev := ownEvent(s, agenthooks.NameSessionStart, newerSID)
				ev.Source = source
				e.wake(ev)
				if got := e.session(RoleClaude); store.Deref(got.SessionID) != newerSID {
					t.Fatalf("the row's id %q after the %s, want %q", store.Deref(got.SessionID), source, newerSID)
				}
				evs := e.eventsOf(EventSessionID)
				if len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"session_id":"`+newerSID+`"`) ||
					!strings.Contains(string(evs[0].Data), `"replaced":"`+proofSID+`"`) ||
					!strings.Contains(string(evs[0].Data), `"source":"`+SessionIDFromSameAgent+`"`) {
					t.Fatalf("%s events = %+v, want one of %s in place of %s", EventSessionID, evs, newerSID, proofSID)
				}
				parked(t, e, b, pane, s)
				if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionParked || store.Deref(got.SessionID) != newerSID {
					t.Fatalf("session %+v, want parked with the new conversation", got)
				}
			})
		}
	}
}

// The look's own status check refuses an agent at work off herdr where no
// earlier snapshot did: a quit whose agent works when it looks (the quit's
// snapshot does not weigh the status), and an agent that went to work
// after the ctrl+c, which gets no exit keys.
func TestOffHerdrTheLookRefusesAnAgentAtWork(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name+", a quit", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			b.SetStatus(pane, KindClaude, terminal.StatusWorking)
			err := e.m.Quit(e.ctx, s)
			if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "claude-review is working before its ctrl+c") {
				t.Fatalf("quit = %v, want ErrBusy because the agent works", err)
			}
			if got := keysPressed(b, pane); len(got) != 0 {
				t.Fatalf("keys to the review's pane %q, want none", got)
			}
		})
		t.Run(on.name+", at work after the ctrl+c", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			script(b, atRest, nil, func(p, key string) {
				if p == pane && key == "ctrl+c" {
					b.SetStatus(pane, KindClaude, terminal.StatusWorking)
				}
			})
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			_, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
			if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "claude-review is working after its ctrl+c") {
				t.Fatalf("park = %v, want ErrBusy because the agent works after the ctrl+c", err)
			}
			if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c"}) {
				t.Fatalf("keys to the review's pane %q, want the ctrl+c alone", got)
			}
		})
	}
}

// Off herdr, each key of a park or a quit goes only while the process the
// look proved still leads the pane's foreground right before it (the T5
// review's P3-6): herdr-core's adapter looks on this machine, where an
// agent can have ended while the core's sample, which the look read, still
// names it; Rex's process is read again. Another agent that took the
// foreground right after the look, before the ctrl+c or before the exit
// keys, gets no key, and the park fails busy saying why.
func TestOffHerdrAParksKeysGoOnlyWhileTheProvenAgentLeadsThePane(t *testing.T) {
	const why = "no longer shows claude-review's agent (pid 7311) leading its foreground"
	other := terminal.Proc{PID: 9001, Name: "2.1.336", Argv: []string{"claude"}}
	for _, on := range hintBackends {
		t.Run(on.name+", another agent right after the look", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			b.onRead = func(p string) {
				if p == pane {
					b.SetForeground(pane, other)
				}
			}
			parkRefused(t, e, b, pane, s, why+" at its ctrl+c")
		})
		t.Run(on.name+", another agent after the ctrl+c", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			script(b, atRest, nil, func(p, key string) {
				if p == pane && key == "ctrl+c" {
					b.onRead = func(p string) {
						if p == pane {
							b.SetForeground(pane, other)
						}
					}
				}
			})
			e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
			_, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
			if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), why+" at its exit keys") {
				t.Fatalf("park = %v, want ErrBusy because another agent leads the pane at the exit keys", err)
			}
			if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c"}) {
				t.Fatalf("keys to the review's pane %q, want the ctrl+c alone", got)
			}
		})
	}
	t.Run("herdr-core, an agent that ended while the core still names it", func(t *testing.T) {
		e, b, pane, s := idleClaudeOverShim(t, terminal.BackendHerdrCore, hintBackends[1].traits)
		e.wake(ownEvent(s, agenthooks.NameStop, proofSID))
		b.endHere(proofClaudePID)
		parkRefused(t, e, b, pane, s, why+" at its ctrl+c")
	})
}

// Over the router (app.Router), whose panes are on more than one backend,
// whether a pane is off herdr is its own backend's answer, never the
// Manager's one Herdr's: a Claude on a Rex pane of the router has its
// hooks' record kept and is parked by it, as on a Rex binding alone.
func TestOverTheRouterAPaneOffHerdrIsParkedByItsHooksRecord(t *testing.T) {
	e, rf := newRouterEnv(t)
	ws := e.started()
	pane := ws.Panes[RoleClaude]
	rf.rex[pane] = true
	e.atPrompt(pane) // its agent the foreground (group 20 under shell 10), at a bare composer
	e.h.onKeys = deafToCtrlC(pane)
	s := e.session(RoleClaude)
	if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", proofSID) }); err != nil {
		t.Fatal(err)
	}
	s = e.session(RoleClaude)
	e.wake(sentBy(ownEvent(s, agenthooks.NameStop, proofSID), 20))
	parked, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
	if err != nil || len(parked) != 1 || parked[0].ID != s.ID {
		t.Fatalf("park = %+v, %v; want claude-review parked", parked, err)
	}
	if got, want := e.keysTo(pane), [][]string{{"ctrl+c"}, e.exitKeys(KindClaude)}; !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("keys to the review's pane %q, want %q", got, want)
	}
}

// Off herdr a key goes only where the panes can check its leader right
// before it (LeaderKeys): over panes that cannot, the pane gets no key and
// the park fails busy, even with the hooks' proof.
func TestOffHerdrPanesThatCannotCheckTheLeaderGetNoKey(t *testing.T) {
	e, rf := newRouterEnv(t)
	d := e.m.d
	d.Herdr = rf // the router without its keys to a leader
	sleep := e.m.sleep
	e.m = New(d)
	e.m.sleep = sleep
	ws := e.started()
	pane := ws.Panes[RoleClaude]
	rf.rex[pane] = true
	e.atPrompt(pane)
	e.h.onKeys = deafToCtrlC(pane)
	s := e.session(RoleClaude)
	if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", proofSID) }); err != nil {
		t.Fatal(err)
	}
	s = e.session(RoleClaude)
	e.wake(sentBy(ownEvent(s, agenthooks.NameStop, proofSID), 20))
	_, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
	if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "cannot be checked for claude-review's agent (pid 20) leading its foreground") {
		t.Fatalf("park = %v, want ErrBusy because the panes cannot check the leader", err)
	}
	if got := e.keysTo(pane); len(got) != 0 {
		t.Fatalf("keys to the review's pane %q, want none", got)
	}
}
