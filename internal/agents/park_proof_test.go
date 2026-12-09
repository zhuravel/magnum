package agents

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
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
	e.lineage = []int{paneShell(t, b, pane), 400} // the hooks' lineage holds the pane's own shell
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
// Claude Code (proofClaudePID) ran in e's review pane (sentBy).
func ownEvent(e *env, s store.Session, name, sid string) agenthooks.Event {
	return sentBy(e, agenthooks.Event{V: agenthooks.Version, Agent: agenthooks.AgentClaude, Name: name, SessionID: sid,
		PaneKey: store.Deref(s.AgentName)}, proofClaudePID)
}

// sentBy is ev as the hook that agent ran sends it, under agent's own
// parents (parents: a wrapper that started it, or the agent and the tool's
// shell that started a nested one): its ancestors are the hook script's
// shell, the agent, its parents, and then the pane's lineage (e.lineage:
// the pane's shell and on up), as `magnum hook-event` reads them.
func sentBy(e *env, ev agenthooks.Event, agent int, parents ...int) agenthooks.Event {
	ev.Ancestors = append(append([]int{proofHookPID, agent}, parents...), e.lineage...)
	return ev
}

// hookPayload is the hook event `magnum hook-event` sends when session s's
// agent ran hook name with payload (the JSON Claude Code writes to the
// hook's stdin) in e's review pane: Parse's event with the pane's key and
// the ancestors of the hook claude-review's Claude Code ran (sentBy).
func hookPayload(e *env, s store.Session, name, payload string) agenthooks.Event {
	e.t.Helper()
	ev, err := agenthooks.Parse(agenthooks.AgentClaude, name, []byte(payload), func(k string) string {
		if k == agenthooks.EnvAgent {
			return store.Deref(s.AgentName)
		}
		return ""
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return sentBy(e, ev, proofClaudePID)
}

// clearStart is the SessionStart of conversation sid that claude-review's
// Claude Code sends after a /clear typed in its pane (ownEvent, its source
// clear): the one source, with resume, that can move the session.
func clearStart(e *env, s store.Session, sid string) agenthooks.Event {
	ev := ownEvent(e, s, agenthooks.NameSessionStart, sid)
	ev.Source = agenthooks.SourceClear
	return ev
}

// paneShell is the pid of pane's shell as b shows it.
func paneShell(t *testing.T, b *shellBackend, pane string) int {
	t.Helper()
	pi, err := b.Fake.Process(t.Context(), pane)
	if err != nil || pi.ShellPID <= 0 {
		t.Fatalf("the shell of %s: %+v, %v", pane, pi, err)
	}
	return pi.ShellPID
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
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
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
	leftConv     = "last had claude-review's agent leave its conversation (a /clear or a /resume) and name no new one"
	voidConv     = "last had a hook end claude-review's conversation, and no hook of its agent named it since"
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
				e.wake(ownEvent(e, s, agenthooks.NameStop, otherSID))
			}},
			{"a new conversation in another process of the pane", otherConv, func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				b.SetForeground(pane, terminal.Proc{PID: proofClaudePID + 1, Name: "2.1.336", Argv: []string{"claude"}})
				e.wake(sentBy(e, clearStart(e, s, newerSID), proofClaudePID+1))
			}},
			{"a later prompt of another conversation without its SessionStart", otherConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				e.wake(ownEvent(e, s, agenthooks.NameUserPromptSubmit, newerSID)) // only a SessionStart moves the row's id
			}},
			{"a new conversation whose id another session holds", otherConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				judge := e.session(RoleJudge)
				if err := e.st.UpdateSession(e.ctx, judge.ID, func(u *store.SessionUpdate) { u.Set("session_id", newerSID) }); err != nil {
					e.t.Fatal(err)
				}
				e.wake(clearStart(e, s, newerSID))
			}},
			{"a new conversation in another shell of the pane's id", otherConv, func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				b.Restart() // new shells under the same ids, an agent with the old pid in this one
				b.SetForeground(pane, terminal.Proc{PID: proofClaudePID, Name: "2.1.336", Argv: []string{"claude"}})
				b.SetStatus(pane, KindClaude, terminal.StatusIdle)
				e.lineage = []int{paneShell(e.t, b, pane), 400}
				e.wake(clearStart(e, s, newerSID))
			}},
			{"a second /clear after one whose id another session held", otherConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				judge := e.session(RoleJudge)
				if err := e.st.UpdateSession(e.ctx, judge.ID, func(u *store.SessionUpdate) { u.Set("session_id", newerSID) }); err != nil {
					e.t.Fatal(err)
				}
				e.wake(clearStart(e, s, newerSID)) // the row keeps proofSID
				// A move from newerSID, which the row never had: the row keeps its id.
				e.wake(clearStart(e, s, "5e6f7a8b-9c0d-4e1f-8a2b-3c4d5e6f7a8b"))
			}},
			// Only the pane's agent proves its conversation: the event must
			// list the process that leads the pane's foreground among its
			// sender's ancestors. One that lists none (an older hook-event,
			// or a hook whose agent exited before it ran: its parent is pid
			// 1) or another process's (P3-1: the same conversation resumed
			// in another pane, which carries the same key) proves nothing.
			{"an event with no ancestors", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				ev := ownEvent(e, s, agenthooks.NameStop, proofSID)
				ev.Ancestors = nil
				e.wake(ev)
			}},
			{"an event with an empty list of ancestors", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				ev := ownEvent(e, s, agenthooks.NameStop, proofSID)
				ev.Ancestors = []int{}
				e.wake(ev)
			}},
			{"an event from another process than the pane's agent", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(sentBy(e, ownEvent(e, s, agenthooks.NameStop, proofSID), 9001))
			}},
			{"an event with another key naming the pane", noHook, func(e *env, _ *shellBackend, pane string, _ store.Session) {
				e.wake(sentBy(e, agenthooks.Event{V: agenthooks.Version, Agent: agenthooks.AgentClaude, Name: agenthooks.NameStop,
					SessionID: proofSID, Pane: pane, PaneKey: "mg-11920-claude-review-0ther0"}, proofClaudePID))
			}},
			// The look itself needs the shell and the group it recorded: a
			// backend that names no foreground or no shell at the look
			// proves neither.
			{"a look while the backend named no foreground", otherProcess, func(e *env, b *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				b.mu.Lock()
				b.unread = func(p *terminal.Process) { p.ForegroundGroup, p.Foreground = 0, nil }
				b.mu.Unlock()
			}},
			{"a look while the backend named no shell", otherShell, func(e *env, b *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				b.mu.Lock()
				b.unread = func(p *terminal.Process) { p.ShellPID = 0 }
				b.mu.Unlock()
			}},
			{"an agent started later in the pane", otherProcess, func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				b.SetForeground(pane, terminal.Proc{PID: proofClaudePID + 1, Name: "2.1.336", Argv: []string{"claude"}})
			}},
			{"the pane's id with another shell", otherShell, func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				b.Restart() // new shells under the same ids, the programs gone
				b.SetForeground(pane, terminal.Proc{PID: proofClaudePID, Name: "2.1.336", Argv: []string{"claude"}})
				b.SetStatus(pane, KindClaude, terminal.StatusIdle)
			}},
			{"the recorded conversation ended", voidConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				e.wake(ownEvent(e, s, agenthooks.NameSessionEnd, proofSID))
			}},
			// A /clear's or a /resume's SessionEnd from the pane's own agent
			// (the T7 review's P2-1) leaves the record ended, so that the
			// SessionStart after it can move the session: until one does, the
			// agent runs a conversation no hook named yet, and the look refuses
			// it, also after a late hook of the conversation it left: a Stop, a
			// prompt or a compaction's SessionStart of it (the T7 fix round's
			// review, P3-4, its mutant K4), or its SessionStart from another
			// process that leads the pane now (only the agent's own /resume
			// of it ends the mark: P3-3). Any other SessionEnd of the
			// recorded conversation leaves the record void (the T8 review's
			// P3-1): one for another reason (the agent quit), or a /clear's
			// from a process deeper than the agent's own hooks or not placed.
			{"the agent left its conversation with a /clear", leftConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
				e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"clear"`))
			}},
			{"the agent left its conversation with a /resume, then a late hook of it", leftConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
				e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"resume"`))
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
			}},
			{"the agent left its conversation with a /clear, then a late prompt of it", leftConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
				e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"clear"`))
				e.wake(claudeHook(e, s, agenthooks.NameUserPromptSubmit, proofSID, ""))
			}},
			{"the agent left its conversation with a /clear, then a compaction of it", leftConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
				e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"clear"`))
				e.wake(claudeHook(e, s, agenthooks.NameSessionStart, proofSID, `"source":"compact"`))
			}},
			{"the agent left its conversation, then another agent in the pane resumed it", leftConv, func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
				e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"resume"`))
				b.SetForeground(pane, terminal.Proc{PID: 9001, Name: "2.1.336", Argv: []string{"claude"}})
				e.wake(sentBy(e, claudeHook(e, s, agenthooks.NameSessionStart, proofSID, `"source":"resume"`), 9001))
			}},
			{"the recorded conversation ended for another reason", voidConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
				e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"prompt_input_exit"`))
			}},
			{"a /clear's SessionEnd of the recorded conversation from a nested agent", voidConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
				e.wake(sentBy(e, claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"clear"`),
					nestedClaudePID, toolShellPID, proofClaudePID))
			}},
			{"a /clear's SessionEnd of the recorded conversation with no ancestors", voidConv, func(e *env, _ *shellBackend, _ string, s store.Session) {
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
				ev := claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"clear"`)
				ev.Ancestors = nil
				e.wake(ev)
			}},
			{"an agent at work", "claude-review is working", func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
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
				ev := ownEvent(e, s, agenthooks.NameStop, proofSID)
				ev.AgentID = "a1b2c3"
				e.wake(ev)
			}},
			{"a Codex helper's", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				ev := ownEvent(e, s, agenthooks.NameStop, proofSID)
				ev.CodexThread = otherSID
				e.wake(ev)
			}},
			{"another kind's", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				ev := ownEvent(e, s, agenthooks.NameStop, proofSID)
				ev.Agent = agenthooks.AgentCodex
				e.wake(ev)
			}},
			{"an id of another shape", noHook, func(e *env, _ *shellBackend, _ string, s store.Session) {
				if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", "claude-id") }); err != nil {
					e.t.Fatal(err)
				}
				e.wake(ownEvent(e, s, agenthooks.NameStop, "claude-id"))
			}},
			// The process read right after a hook proves nothing when the
			// pane shows its shell then (the agent gone), or when the backend
			// names no foreground (herdr-core, a moment after a start) or no
			// shell (Rex, a process it cannot place under one).
			// The pane's shell is among every hook's ancestors (e.lineage), so
			// its idle shell would lead the foreground the list names: the
			// idle-shell clause is what places such a hook nowhere (the T7
			// review's R1).
			{"a hook while the pane showed its shell", noHook, func(e *env, b *shellBackend, pane string, s store.Session) {
				b.SetForeground(pane)
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				b.SetForeground(pane, terminal.Proc{PID: proofClaudePID, Name: "2.1.336", Argv: []string{"claude"}})
			}},
			{"a SessionStart while the pane showed its shell", noHook, func(e *env, b *shellBackend, pane string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				b.SetForeground(pane)
				e.wake(claudeHook(e, s, agenthooks.NameSessionStart, proofSID, `"source":"resume"`)) // removes the record
				b.SetForeground(pane, terminal.Proc{PID: proofClaudePID, Name: "2.1.336", Argv: []string{"claude"}})
			}},
			{"a hook while the backend named no foreground", noHook, func(e *env, b *shellBackend, _ string, s store.Session) {
				unreadDuring(b, func(p *terminal.Process) { p.ForegroundGroup, p.Foreground = 0, nil },
					func() { e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID)) })
			}},
			// A SessionStart of another conversation while the backend names
			// no foreground places its sender nowhere and removes the record:
			// the agent may run that conversation now (the T7 review's R3).
			{"another conversation's SessionStart while the backend named no foreground", noHook, func(e *env, b *shellBackend, _ string, s store.Session) {
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				unreadDuring(b, func(p *terminal.Process) { p.ForegroundGroup, p.Foreground = 0, nil },
					func() { e.wake(claudeHook(e, s, agenthooks.NameSessionStart, otherSID, `"source":"startup"`)) })
			}},
			{"a hook while the backend named no shell", noHook, func(e *env, b *shellBackend, _ string, s store.Session) {
				unreadDuring(b, func(p *terminal.Process) { p.ShellPID = 0 },
					func() { e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID)) })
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
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			b.SetForeground(pane, terminal.Proc{PID: proofClaudePID + 7, Name: "2.1.336", Argv: []string{"claude"}})
			e.wake(sentBy(e, ownEvent(e, s, agenthooks.NameSessionStart, proofSID), proofClaudePID+7))
			parked(t, e, b, pane, s)
		})
		t.Run(on.name+", another conversation from another process", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			e.wake(sentBy(e, ownEvent(e, s, agenthooks.NameSessionStart, otherSID), 9001)) // says nothing of the pane
			parked(t, e, b, pane, s)
		})
		t.Run(on.name+", a resume whose sender is not known", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			ev := ownEvent(e, s, agenthooks.NameSessionStart, proofSID)
			ev.Ancestors = nil
			e.wake(ev)
			parkRefused(t, e, b, pane, s, noHook)
		})
		t.Run(on.name+", the end of another conversation", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			e.wake(ownEvent(e, s, agenthooks.NameSessionEnd, otherSID))
			parked(t, e, b, pane, s)
		})
		t.Run(on.name+", a resume whose process cannot be read", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			b.Fail("Process", terminal.ErrUnavailable)
			e.wake(ownEvent(e, s, agenthooks.NameSessionStart, proofSID))
			b.Fail("Process", nil)
			parkRefused(t, e, b, pane, s, noHook)
		})
		t.Run(on.name+", another conversation whose process cannot be read", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			b.Fail("Process", terminal.ErrUnavailable)
			e.wake(ownEvent(e, s, agenthooks.NameUserPromptSubmit, otherSID))
			b.Fail("Process", nil)
			parkRefused(t, e, b, pane, s, noHook)
		})
		t.Run(on.name+", a Stop whose process cannot be read", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			b.Fail("Process", terminal.ErrUnavailable)
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID)) // the same process's: the proof stays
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
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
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
		e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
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
		e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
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
	e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
	if slices.Contains(e.h.calls[n:], "PaneProcessInfo "+ws.Panes[RoleClaude]) {
		t.Fatalf("herdr calls %q, want no process read for the hook", e.h.calls[n:])
	}
	if keys, err := e.st.KVKeys(e.ctx, store.KVSessionConversations); err != nil || len(keys) != 0 {
		t.Fatalf("records %q (%v), want none on herdr", keys, err)
	}
}

// On herdr the hard quit reads no record either: one a run off herdr left
// for the session, naming its pane, its shell and its foreground group,
// gives the keys no leader to check, so herdr's keys go as they always did
// (two ctrl+c, the exit keys, then the pane's close).
func TestOnHerdrTheHardQuitReadsNoRecord(t *testing.T) {
	e := newEnv(t)
	ws := e.started()
	stuck := ws.Panes[RoleClaude]
	e.h.busy[stuck] = true // the herdr fake's shell 10, its foreground group 20
	s := e.session(RoleClaude)
	rec := fmt.Sprintf(`{"pane":%q,"conversation":%q,"group":20,"shell":10,"depth":2}`, stuck, proofSID)
	if err := e.st.SetKV(e.ctx, store.KVSessionConversation(s.ID), rec); err != nil {
		t.Fatal(err)
	}
	if err := e.m.QuitHard(e.ctx, s); err != nil {
		t.Fatalf("QuitHard: %v", err)
	}
	if got, want := e.keysTo(stuck), [][]string{{"ctrl+c"}, {"ctrl+c"}, e.exitKeys(KindClaude)}; !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("keys to %s = %q, want %q", stuck, got, want)
	}
	if !slices.Equal(e.h.paneCloses, []string{stuck}) {
		t.Fatalf("pane closes %v, want the stuck pane", e.h.paneCloses)
	}
}

// claudeHook is the event `magnum hook-event` sends when claude-review's
// Claude Code (session s's agent) runs its hook name for conversation sid
// in e's review pane: the payload Claude Code writes to the hook's stdin
// (its transcript, its directory, the event's name, and fields, the
// event's own: a SessionStart's source, a SessionEnd's reason), as Parse
// reads it (hookPayload).
func claudeHook(e *env, s store.Session, name, sid, fields string) agenthooks.Event {
	e.t.Helper()
	hookName := map[string]string{agenthooks.NameStop: "Stop", agenthooks.NameSessionStart: "SessionStart",
		agenthooks.NameSessionEnd: "SessionEnd", agenthooks.NameUserPromptSubmit: "UserPromptSubmit"}[name]
	payload := `{"session_id":"` + sid + `","transcript_path":"/Users/x/.claude/projects/-Users-x-review1/` + sid + `.jsonl",` +
		`"cwd":"/Users/x/review1","hook_event_name":"` + hookName + `"`
	if fields != "" {
		payload += "," + fields
	}
	return hookPayload(e, s, name, payload+"}")
}

// Claude Code's own hooks for a /clear or a /resume typed in its pane (its
// hooks reference): the SessionEnd of the conversation it leaves, its
// reason clear or resume, then the SessionStart of the one it goes to, its
// source the same word, and later that one's Stop. magnum installs both
// hooks async, so their datagrams can come in either order. Either way, off
// herdr, the session's own agent (whose earlier hooks proved the row's
// conversation from the pane, at the same depth below the pane's leader)
// moves the session: the new conversation becomes the session's, the row's
// id and the proof, with one EventSessionID naming the id it replaced, as
// herdr's reported conversation wins on herdr, and the park reaches the
// agent and parks the conversation it runs. Before, the SessionEnd removed
// the record, so the SessionStart after it moved nothing and every later
// park failed busy (the T7 review's P2-1). The same holds once a nested
// agent's SessionEnd of the session's conversation left the record void
// (the agent's own /clear or /resume still moves it: the T9 review's P3-1,
// its probe PE2).
func TestAClearOrAResumeInTheSessionsOwnAgentMakesItsNewConversationTheSessions(t *testing.T) {
	for _, on := range hintBackends {
		for _, word := range []string{"clear", "resume"} {
			for _, c := range []struct {
				endFirst, void bool
			}{{true, false}, {false, false}, {true, true}, {false, true}} {
				order := "its SessionEnd first"
				if !c.endFirst {
					order = "its SessionStart first"
				}
				if c.void {
					order += ", after a nested agent's SessionEnd left the record void"
				}
				t.Run(on.name+", a /"+word+", "+order, func(t *testing.T) {
					e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
					e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, `"stop_hook_active":false`))
					if c.void {
						e.wake(nested(e, claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"other"`)))
						parkRefused(t, e, b, pane, s, voidConv)
					}
					end := claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"`+word+`"`)
					start := claudeHook(e, s, agenthooks.NameSessionStart, newerSID, `"source":"`+word+`"`)
					if c.endFirst {
						e.wake(end)
						e.wake(start)
					} else {
						e.wake(start)
						e.wake(end)
					}
					e.wake(claudeHook(e, s, agenthooks.NameStop, newerSID, `"stop_hook_active":false`))
					if got := e.session(RoleClaude); store.Deref(got.SessionID) != newerSID {
						t.Fatalf("the row's id %q after the /%s, want %q", store.Deref(got.SessionID), word, newerSID)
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
}

// The pids of a nested agent in the move tests: a Claude Code the
// session's agent started through its Bash tool (`claude -p`, or `claude
// --resume <id>`), and the tool's shell between them. Both carry the
// pane's env, so their hooks name the pane's key; the agent leads the
// pane, so it is among their ancestors, two levels deeper than in its own
// hooks.
const (
	nestedClaudePID = 7420
	toolShellPID    = 7415
)

// nested is ev as a hook of the nested agent (nestedClaudePID, under the
// tool's shell of claude-review's Claude Code) sends it.
func nested(e *env, ev agenthooks.Event) agenthooks.Event {
	return sentBy(e, ev, nestedClaudePID, toolShellPID, proofClaudePID)
}

// noMove checks that the review's row still names conversation proofSID,
// with no EventSessionID written.
func noMove(t *testing.T, e *env) {
	t.Helper()
	if got := e.session(RoleClaude); store.Deref(got.SessionID) != proofSID {
		t.Fatalf("the row's id %q, want it still %q", store.Deref(got.SessionID), proofSID)
	}
	if evs := e.eventsOf(EventSessionID); len(evs) != 0 {
		t.Fatalf("%s events = %+v, want none", EventSessionID, evs)
	}
}

// Only the pane's own agent moves the session (the T7 review's P2-2): a
// move needs a SessionStart whose source is clear or resume (the words
// Claude Code and Codex send for a /clear and a /resume typed in the pane),
// sent at the same depth below the pane's leader as the event that proved
// the record. A nested agent's SessionStart (its hooks deeper), whatever
// its source, moves nothing: the row keeps its id and no EventSessionID is
// written, and once it ended and the agent's next Stop names the row's
// conversation again, the park reaches the agent and parks that
// conversation. The recorded agent's own startup, compaction or fork, or a
// SessionStart with no source, moves nothing either, and the look then
// refuses the other conversation; nor does a fork's SessionStart after the
// agent's /clear's SessionEnd (the T7 fix round's review, P3-4, its mutant
// K5: an ended record moves at no other source either), nor a SessionStart
// of the conversation the record names (a compaction, a /resume of the one
// it runs), which writes no event.
func TestOnlyTheAgentsOwnClearOrResumeMovesTheSession(t *testing.T) {
	for _, on := range hintBackends {
		for _, source := range []string{"startup", "resume", "clear"} {
			t.Run(on.name+", a nested agent's SessionStart, source "+source, func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
				e.wake(nested(e, claudeHook(e, s, agenthooks.NameSessionStart, newerSID, `"source":"`+source+`"`)))
				e.wake(nested(e, claudeHook(e, s, agenthooks.NameStop, newerSID, "")))
				noMove(t, e)
				e.wake(nested(e, claudeHook(e, s, agenthooks.NameSessionEnd, newerSID, `"reason":"other"`)))
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, "")) // the agent's next turn
				noMove(t, e)
				parked(t, e, b, pane, s)
				if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionParked || store.Deref(got.SessionID) != proofSID {
					t.Fatalf("session %+v, want parked with its own conversation", got)
				}
			})
		}
		for _, source := range []string{"startup", "compact", "fork", ""} {
			t.Run(on.name+", the agent's own SessionStart, source "+cmp.Or(source, "none"), func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
				e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
				fields := ""
				if source != "" {
					fields = `"source":"` + source + `"`
				}
				e.wake(claudeHook(e, s, agenthooks.NameSessionStart, newerSID, fields))
				noMove(t, e)
				parkRefused(t, e, b, pane, s, otherConv)
			})
		}
		t.Run(on.name+", the agent's /clear's SessionEnd, then a fork's SessionStart", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
			e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"clear"`))
			e.wake(claudeHook(e, s, agenthooks.NameSessionStart, newerSID, `"source":"fork"`))
			noMove(t, e)
			parkRefused(t, e, b, pane, s, otherConv)
		})
		t.Run(on.name+", a record of an older build, which names no depth", func(t *testing.T) {
			e, _, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			rec := fmt.Sprintf(`{"pane":%q,"conversation":%q,"group":%d,"shell":%d}`, pane, proofSID, proofClaudePID, e.lineage[0])
			if err := e.st.SetKV(e.ctx, store.KVSessionConversation(s.ID), rec); err != nil {
				t.Fatal(err)
			}
			e.wake(clearStart(e, s, newerSID))
			noMove(t, e)
		})
		t.Run(on.name+", a SessionStart of the recorded conversation", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
			e.wake(claudeHook(e, s, agenthooks.NameSessionStart, proofSID, `"source":"resume"`))
			noMove(t, e)
			parked(t, e, b, pane, s)
		})
	}
}

// A nested agent's hooks never replace the record of the pane's own agent
// (the T7 fix round's review, P3-2): in the record's shell and group, an
// event from deeper below the pane's leader than the record's (a shallower,
// known depth) leaves it. So a park while a nested agent runs parks the
// agent's own conversation, and a nested agent that first resumes the
// session's own conversation and then a second nested one that resumes
// another moves nothing (the review's probe C). A record of an older build
// (no depth) is still replaced, and so is the agent's record by a deeper
// hook of another process that leads the pane now or by one in another
// shell than the record's; a record a nested agent wrote first (the agent
// sent no hook yet) gives way to the agent's own next hook.
func TestANestedAgentsHooksLeaveTheAgentsRecord(t *testing.T) {
	// record writes the agent's record of the session's conversation in
	// pane, of shell and depth (0: none, as an older build wrote it).
	record := func(e *env, s store.Session, pane string, shell, depth int) {
		rec := fmt.Sprintf(`{"pane":%q,"conversation":%q,"group":%d,"shell":%d,"depth":%d}`, pane, proofSID, proofClaudePID, shell, depth)
		if err := e.st.SetKV(e.ctx, store.KVSessionConversation(s.ID), strings.Replace(rec, `,"depth":0`, "", 1)); err != nil {
			e.t.Fatal(err)
		}
	}
	for _, on := range hintBackends {
		t.Run(on.name+", a park while a nested agent runs", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
			e.wake(nested(e, claudeHook(e, s, agenthooks.NameSessionStart, newerSID, `"source":"startup"`)))
			e.wake(nested(e, claudeHook(e, s, agenthooks.NameUserPromptSubmit, newerSID, "")))
			e.wake(nested(e, claudeHook(e, s, agenthooks.NameStop, newerSID, "")))
			noMove(t, e)
			parked(t, e, b, pane, s)
		})
		// A nested agent right below the agent (a tool that runs `exec
		// claude`, no shell between) sits one level deeper than the agent,
		// and its hooks leave the record too (the T8 review's A8).
		t.Run(on.name+", a park while a nested agent one level below runs", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
			e.wake(sentBy(e, claudeHook(e, s, agenthooks.NameSessionStart, newerSID, `"source":"resume"`), nestedClaudePID, proofClaudePID))
			e.wake(sentBy(e, claudeHook(e, s, agenthooks.NameStop, newerSID, ""), nestedClaudePID, proofClaudePID))
			noMove(t, e)
			parked(t, e, b, pane, s)
		})
		t.Run(on.name+", a nested resume of the session's own conversation, then a second nested resume", func(t *testing.T) {
			const secondPID, secondToolShell = 7520, 7515
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
			e.wake(nested(e, claudeHook(e, s, agenthooks.NameSessionStart, proofSID, `"source":"resume"`)))
			e.wake(sentBy(e, claudeHook(e, s, agenthooks.NameSessionStart, newerSID, `"source":"resume"`),
				secondPID, secondToolShell, proofClaudePID))
			noMove(t, e)
			parked(t, e, b, pane, s)
		})
		t.Run(on.name+", a record of an older build", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			record(e, s, pane, e.lineage[0], 0)
			e.wake(nested(e, claudeHook(e, s, agenthooks.NameStop, newerSID, "")))
			parkRefused(t, e, b, pane, s, otherConv)
		})
		t.Run(on.name+", a deeper hook of another process that leads the pane", func(t *testing.T) {
			const wrapperPID, agentPID = 9001, 9002
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
			b.SetForeground(pane, terminal.Proc{PID: wrapperPID, Name: "mise", Argv: []string{"mise", "exec", "--", "claude"}},
				terminal.Proc{PID: agentPID, Name: "2.1.336", Argv: []string{"claude"}})
			e.wake(sentBy(e, claudeHook(e, s, agenthooks.NameStop, newerSID, ""), agentPID, wrapperPID)) // depth 3
			parkRefused(t, e, b, pane, s, otherConv)
		})
		t.Run(on.name+", a deeper hook in another shell than the record's", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			record(e, s, pane, 4242, 2)
			e.wake(nested(e, claudeHook(e, s, agenthooks.NameStop, newerSID, "")))
			parkRefused(t, e, b, pane, s, otherConv)
		})
		t.Run(on.name+", a nested agent's record, then the agent's own hook", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(nested(e, claudeHook(e, s, agenthooks.NameStop, newerSID, "")))
			e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
			parked(t, e, b, pane, s)
		})
		// The T8 review's probe E: a nested agent's SessionEnd of the
		// session's own conversation leaves the record void, never gone, so
		// the nested resumes after it still sit deeper than the record and
		// move nothing; the park refuses until the agent's own next hook.
		t.Run(on.name+", a nested agent's SessionEnd of the session's own conversation, then nested resumes", func(t *testing.T) {
			const secondPID, secondToolShell = 7520, 7515
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
			e.wake(nested(e, claudeHook(e, s, agenthooks.NameSessionStart, proofSID, `"source":"resume"`)))
			e.wake(nested(e, claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"other"`)))
			e.wake(nested(e, claudeHook(e, s, agenthooks.NameSessionStart, proofSID, `"source":"resume"`)))
			e.wake(sentBy(e, claudeHook(e, s, agenthooks.NameSessionStart, newerSID, `"source":"resume"`),
				secondPID, secondToolShell, proofClaudePID))
			noMove(t, e)
			parkRefused(t, e, b, pane, s, voidConv)
			e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, "")) // the agent's own next turn
			parked(t, e, b, pane, s)
		})
	}
}

// A /resume that picks the conversation the agent already runs (the T7 fix
// round's review, P3-3, its probe A): Claude Code sends that conversation's
// SessionEnd, its reason resume, which leaves the record ended, and then
// its SessionStart, its source resume. That SessionStart, from the agent the
// record proved, ends the mark: the agent runs that conversation again, so
// its later hooks keep the record and the park parks it, with no move and no
// event. Before, the record stayed ended and every park failed busy until
// the next /clear or the PR's park.
func TestAResumeOfTheConversationTheAgentRunsKeepsItsProof(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
			e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"resume"`))
			e.wake(claudeHook(e, s, agenthooks.NameSessionStart, proofSID, `"source":"resume"`))
			e.wake(claudeHook(e, s, agenthooks.NameUserPromptSubmit, proofSID, ""))
			e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
			noMove(t, e)
			parked(t, e, b, pane, s)
		})
	}
}

// A Codex session moves as a Claude one does, on its SessionStart alone
// (magnum hooks no SessionEnd of Codex's): Codex's TUI starts the thread a
// /resume picks with source resume, and the fresh one of a /clear with
// source clear (its SessionStartSource follows the thread's initial
// history); its /new starts one with source startup, which moves nothing.
func TestACodexResumeInItsPaneMovesItsSession(t *testing.T) {
	const codexPID, codexSID = 7611, "0e9d8c7b-6a5f-4e3d-8c2b-1a0f9e8d7c6b"
	for _, on := range hintBackends {
		for _, c := range []struct {
			source string
			moves  bool
		}{{"resume", true}, {"clear", true}, {"startup", false}} {
			t.Run(on.name+", source "+c.source, func(t *testing.T) {
				e, b, _, _ := idleClaudeOverShim(t, on.backend, on.traits)
				judge := e.session(RoleJudge)
				pane := store.Deref(judge.HerdrPaneID)
				e.lineage = []int{paneShell(t, b, pane), 400}
				b.SetForeground(pane, terminal.Proc{PID: codexPID, Name: "codex", Argv: []string{"codex"}})
				if err := e.st.UpdateSession(e.ctx, judge.ID, func(u *store.SessionUpdate) { u.Set("session_id", codexSID) }); err != nil {
					t.Fatal(err)
				}
				codexHook := func(name, sid, fields string) agenthooks.Event {
					ev, err := agenthooks.Parse(agenthooks.AgentCodex, name, []byte(`{"session_id":"`+sid+`",`+fields+`}`),
						func(k string) string {
							if k == agenthooks.EnvAgent {
								return store.Deref(judge.AgentName)
							}
							return ""
						})
					if err != nil {
						t.Fatal(err)
					}
					return sentBy(e, ev, codexPID)
				}
				e.wake(codexHook(agenthooks.NameStop, codexSID, `"turn_id":"t1"`))
				e.wake(codexHook(agenthooks.NameSessionStart, newerSID, `"source":"`+c.source+`"`))
				want := codexSID
				if c.moves {
					want = newerSID
				}
				if got := e.session(RoleJudge); store.Deref(got.SessionID) != want {
					t.Fatalf("the judge's id %q after Codex's SessionStart (source %s), want %q", store.Deref(got.SessionID), c.source, want)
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
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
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
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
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
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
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
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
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
		e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
		b.endHere(proofClaudePID)
		parkRefused(t, e, b, pane, s, why+" at its ctrl+c")
	})
}

// An agent that quit right after the early park's look, its pane showing
// its shell alone when the ctrl+c's leader check refuses the key, has
// quit: no key goes into the shell, and the session parks, its pane closed.
func TestOffHerdrAnAgentThatQuitRightAfterTheLookIsParkedWithNoKey(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			b.onRead = func(p string) { // the look's read of the screen, right before the ctrl+c
				if p == pane {
					b.SetForeground(pane)
				}
			}
			got, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
			if err != nil || len(got) != 1 || got[0].ID != s.ID {
				t.Fatalf("park = %+v, %v; want the session parked", got, err)
			}
			if keys := keysPressed(b, pane); len(keys) != 0 {
				t.Fatalf("keys to the review's pane %q, want none", keys)
			}
			if closes(b) != 1 {
				t.Fatalf("%d pane closes, want the session's own pane closed", closes(b))
			}
		})
	}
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
	e.lineage = []int{10}
	e.h.onKeys = deafToCtrlC(pane)
	s := e.session(RoleClaude)
	if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", proofSID) }); err != nil {
		t.Fatal(err)
	}
	s = e.session(RoleClaude)
	e.wake(sentBy(e, ownEvent(e, s, agenthooks.NameStop, proofSID), 20))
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
	e.lineage = []int{10}
	e.h.onKeys = deafToCtrlC(pane)
	s := e.session(RoleClaude)
	if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", proofSID) }); err != nil {
		t.Fatal(err)
	}
	s = e.session(RoleClaude)
	e.wake(sentBy(e, ownEvent(e, s, agenthooks.NameStop, proofSID), 20))
	_, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
	if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "cannot be checked for claude-review's agent (pid 20) leading its foreground") {
		t.Fatalf("park = %v, want ErrBusy because the panes cannot check the leader", err)
	}
	if got := e.keysTo(pane); len(got) != 0 {
		t.Fatalf("keys to the review's pane %q, want none", got)
	}
}

// An agent a wrapper started (`mise exec -- claude`, the wrapper the
// shell's foreground job) has its hooks' record kept and is parked by it:
// the wrapper leads the pane's foreground, and it is the agent's parent in
// the hooks' ancestors, so the leader sits one level deeper in the list
// than right above the agent (the T7 review's R4).
func TestAnAgentAWrapperStartedIsParkedByItsHooksRecord(t *testing.T) {
	const misePID = 7300
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			b.SetForeground(pane, terminal.Proc{PID: misePID, Name: "mise", Argv: []string{"mise", "exec", "--", "claude"}},
				terminal.Proc{PID: proofClaudePID, Name: "2.1.336", Argv: []string{"claude"}})
			e.wake(sentBy(e, ownEvent(e, s, agenthooks.NameStop, proofSID), proofClaudePID, misePID))
			parked(t, e, b, pane, s)
		})
	}
}

// Off herdr the hard quit's look before its exit keys reads the pane's
// process: an agent that quit after all (the pane an idle shell) gets no
// exit keys and its session parks; a process the backend cannot read, or
// one that names no foreground, gives the keys no leader to check, so none
// go and the quit fails busy, its session live and its pane not closed.
func TestOffHerdrTheHardQuitsLookReadsThePanesProcessBeforeItsExitKeys(t *testing.T) {
	for _, on := range hintBackends {
		for _, c := range []struct {
			name, why string // why: "" for the agent that quit
			look      func(b *shellBackend)
		}{
			{"an agent that quit after all", "", func(b *shellBackend) {
				b.mu.Lock()
				b.unread = func(p *terminal.Process) { p.ForegroundGroup, p.Foreground = p.ShellPID, nil }
				b.mu.Unlock()
			}},
			{"a process the backend cannot read", "the process of claude-review's pane p2 is unreadable at its exit keys", func(b *shellBackend) {
				b.Fail("Process", terminal.ErrUnavailable)
			}},
			{"a process that names no foreground", "names no foreground of claude-review's agent at its exit keys", func(b *shellBackend) {
				b.mu.Lock()
				b.unread = func(p *terminal.Process) { p.ForegroundGroup, p.Foreground = 0, nil }
				b.mu.Unlock()
			}},
		} {
			t.Run(on.name+", "+c.name, func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
				ctrlCs := 0
				script(b, atRest, nil, func(p, key string) {
					if p == pane && key == "ctrl+c" {
						if ctrlCs++; ctrlCs == 2 {
							b.mu.Lock()
							b.onList = func() { // the hard quit's snapshot (beforeKeys), right before its look
								b.mu.Lock()
								b.onList = nil
								b.mu.Unlock()
								c.look(b)
							}
							b.mu.Unlock()
						}
					}
				})
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				err := e.m.QuitHard(e.ctx, s)
				if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c"}) {
					t.Fatalf("keys to the review's pane %q, want the two ctrl+c alone (%v)", got, err)
				}
				got, _ := e.st.SessionByID(e.ctx, s.ID)
				switch {
				case c.why == "" && (err != nil || got.State != store.SessionParked):
					t.Fatalf("QuitHard = %v, session %s: want it parked", err, got.State)
				case c.why != "" && (!errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), c.why) || got.State != store.SessionLive):
					t.Fatalf("QuitHard = %v, session %s: want ErrBusy because %s, the session live", err, got.State, c.why)
				case closes(b) != 0:
					t.Fatalf("%d pane closes, want none", closes(b))
				}
			})
		}
	}
}

// unreadUntilList has b's Process fail until its next List: a hard quit
// with no record to read needs no read before its ctrl+c, and their
// snapshot (beforeKeys) can read again.
func unreadUntilList(b *shellBackend, _ string) {
	b.Fail("Process", terminal.ErrUnavailable)
	b.mu.Lock()
	b.onList = func() {
		b.Fail("Process", nil)
		b.mu.Lock()
		b.onList = nil
		b.mu.Unlock()
	}
	b.mu.Unlock()
}

// closes counts the panes b was asked to close.
func closes(b *shellBackend) int {
	n := 0
	for _, c := range b.Calls() {
		if c.Method == "ClosePane" {
			n++
		}
	}
	return n
}

// The hard quit's exit keys (forceQuit: a fresh start's second try, an
// abort's last) go only into a pane whose screen, read right before them,
// shows no dialog, where an Enter would answer it (the T7 review's P3-1,
// item 1): a dialog on screen, or a screen that cannot be read, gets no
// exit keys and no close, and the quit fails busy saying so, its session
// live, on herdr and off it.
func TestTheHardQuitSendsNoExitKeysIntoADialog(t *testing.T) {
	for _, c := range []struct {
		name, why string
		set       func(f *fakeHerdr, pane string)
	}{
		{"a dialog", "claude-review shows a dialog at its exit keys, no exit keys sent", func(f *fakeHerdr, pane string) {
			f.reads[pane] = claudeRmPrompt
		}},
		{"a screen herdr cannot read", "claude-review's screen is unreadable", func(f *fakeHerdr, _ string) {
			f.errs["PaneRead"] = fmt.Errorf("herdr pane.read: %w", herdr.ErrTimeout)
		}},
	} {
		t.Run("herdr, "+c.name, func(t *testing.T) {
			e := newEnv(t)
			ws := e.started()
			stuck := ws.Panes[RoleClaude]
			e.h.busy[stuck] = true
			e.h.mu.Lock()
			c.set(e.h, stuck)
			e.h.mu.Unlock()
			s := e.session(RoleClaude)
			err := e.m.QuitHard(e.ctx, s)
			if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), c.why) {
				t.Fatalf("QuitHard = %v, want ErrBusy because %s", err, c.why)
			}
			if got, want := e.keysTo(stuck), [][]string{{"ctrl+c"}, {"ctrl+c"}}; !slices.EqualFunc(got, want, slices.Equal) {
				t.Fatalf("keys to %s = %q, want the two ctrl+c alone", stuck, got)
			}
			if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionLive || len(e.h.paneCloses) != 0 {
				t.Fatalf("session %s, pane closes %v: want live, nothing closed", got.State, e.h.paneCloses)
			}
		})
	}
	for _, on := range hintBackends {
		t.Run(on.name+", a dialog", func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			show(b, pane, claudeRmPrompt)
			err := e.m.QuitHard(e.ctx, s)
			if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "claude-review shows a dialog at its exit keys, no exit keys sent") {
				t.Fatalf("QuitHard = %v, want ErrBusy because of the dialog", err)
			}
			if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c"}) {
				t.Fatalf("keys to the review's pane %q, want the two ctrl+c alone", got)
			}
			if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionLive || closes(b) != 0 {
				t.Fatalf("session %s, %d pane closes: want live, nothing closed", got.State, closes(b))
			}
		})
	}
}

// Off herdr, while the session's record names the pane and the shell it
// runs (or a shell the backend does not name) and is not ended, every key of
// the hard quit, its two ctrl+c as well as its exit keys, goes only while
// the agent that record proves still leads the pane right before it (the T7
// fix round's review, P3-1, its probe B): another program that took the
// pane, whatever its name, gets none, before the first ctrl+c, after it, at
// the second or after the look, and the quit fails busy, its pane not
// closed. A pane that shows its shell when a key is refused counts as quit
// (the agent quit at the first ctrl+c, or before the quit): no key goes and
// the session parks. A process that cannot be read before the ctrl+c, where
// such a record names the pane, gets no key either. Without such a record
// (none, an ended or a void one, one of another pane or another shell) the
// ctrl+c go as before, with no read, and the exit keys need the leader the
// look saw, as T7 made them.
func TestOffHerdrTheHardQuitsKeysGoOnlyWhileTheRecordsAgentLeadsThePane(t *testing.T) {
	const notLeading = "no longer shows claude-review's agent (pid 7311) leading its foreground"
	other := terminal.Proc{PID: 9001, Name: "2.1.336", Argv: []string{"claude"}}
	stop := func(e *env, s store.Session, _ string) { e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID)) }
	// record writes a record of the agent's (group proofClaudePID, depth 2)
	// naming another pane or another shell than the review's (its own: "", 0).
	record := func(otherPane string, otherShell int) func(e *env, s store.Session, pane string) {
		return func(e *env, s store.Session, pane string) {
			rec := fmt.Sprintf(`{"pane":%q,"conversation":%q,"group":%d,"shell":%d,"depth":2}`,
				cmp.Or(otherPane, pane), proofSID, proofClaudePID, cmp.Or(otherShell, e.lineage[0]))
			if err := e.st.SetKV(e.ctx, store.KVSessionConversation(s.ID), rec); err != nil {
				e.t.Fatal(err)
			}
		}
	}
	takeAt := func(n int, procs ...terminal.Proc) func(b *shellBackend, pane string, ctrlC int) {
		return func(b *shellBackend, pane string, ctrlC int) {
			if ctrlC == n {
				b.SetForeground(pane, procs...)
			}
		}
	}
	// takeAfterLook has procs take the pane at the look's read of its screen,
	// right before the exit keys (after the second ctrl+c).
	takeAfterLook := func(procs ...terminal.Proc) func(b *shellBackend, pane string, ctrlC int) {
		return func(b *shellBackend, pane string, ctrlC int) {
			if ctrlC == 2 {
				b.onRead = func(p string) {
					if p == pane {
						b.SetForeground(pane, procs...)
					}
				}
			}
		}
	}
	for _, on := range hintBackends {
		for _, c := range []struct {
			name   string
			hooks  func(e *env, s store.Session, pane string) // the record, before the quit
			before func(b *shellBackend, pane string)
			atKey  func(b *shellBackend, pane string, ctrlC int) // at the ctrlC-th ctrl+c
			keys   int                                           // the ctrl+c pressed; 3: both, then the exit keys
			why    string                                        // "": the session parks
		}{
			{name: "the record's agent leading all along", hooks: stop, keys: 3},
			{name: "another agent after the look", hooks: stop, keys: 2, why: notLeading + " at its exit keys",
				atKey: takeAfterLook(other)},
			{name: "another agent at the second ctrl+c", hooks: stop, keys: 2, why: notLeading + " at its exit keys", atKey: takeAt(2, other)},
			{name: "another agent after the first ctrl+c", hooks: stop, keys: 1, why: notLeading + " at its ctrl+c", atKey: takeAt(1, other)},
			{name: "another agent before the quit", hooks: stop, why: notLeading + " at its ctrl+c",
				before: func(b *shellBackend, pane string) { b.SetForeground(pane, other) }},
			{name: "another agent, the backend naming no shell", hooks: stop, why: notLeading + " at its ctrl+c",
				before: func(b *shellBackend, pane string) {
					b.SetForeground(pane, other)
					b.mu.Lock()
					b.unread = func(p *terminal.Process) { p.ShellPID = 0 }
					b.mu.Unlock()
				}},
			{name: "the agent quit at the first ctrl+c", hooks: stop, keys: 1, atKey: takeAt(1)},
			{name: "the agent gone before the quit", hooks: stop, before: func(b *shellBackend, pane string) { b.SetForeground(pane) }},
			{name: "the pane gone before the quit", hooks: stop, before: func(b *shellBackend, pane string) { b.End(pane) }},
			{name: "a process the backend cannot read before the ctrl+c", hooks: stop,
				why:    "the process of claude-review's pane p2 is unreadable before its ctrl+c, no key sent",
				before: func(b *shellBackend, _ string) { b.Fail("Process", terminal.ErrUnavailable) }},
			// Without such a record, the keys go as T7 sent them: the exit
			// keys need the leader the look saw (the T8 review's A7).
			{name: "no record", keys: 3},
			{name: "no record, another agent after the look", keys: 2, why: notLeading + " at its exit keys",
				atKey: takeAfterLook(other)},
			{name: "an ended record, another agent after the look", keys: 2, why: notLeading + " at its exit keys",
				hooks: func(e *env, s store.Session, _ string) {
					e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
					e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"clear"`))
				},
				atKey: takeAfterLook(other)},
			{name: "a void record, another agent after the look", keys: 2, why: notLeading + " at its exit keys",
				hooks: func(e *env, s store.Session, _ string) {
					e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
					e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"other"`))
				},
				atKey: takeAfterLook(other)},
			{name: "no record, a process the backend cannot read before the ctrl+c", keys: 3, before: unreadUntilList},
			{name: "an ended record, another agent leading", keys: 3,
				hooks: func(e *env, s store.Session, _ string) {
					e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
					e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"clear"`))
				},
				before: func(b *shellBackend, pane string) { b.SetForeground(pane, other) }},
			{name: "a void record, another agent leading", keys: 3,
				hooks: func(e *env, s store.Session, _ string) {
					e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
					e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"prompt_input_exit"`))
				},
				before: func(b *shellBackend, pane string) { b.SetForeground(pane, other) }},
			{name: "a void record, a process the backend cannot read before the ctrl+c", keys: 3,
				hooks: func(e *env, s store.Session, _ string) {
					e.wake(claudeHook(e, s, agenthooks.NameStop, proofSID, ""))
					e.wake(claudeHook(e, s, agenthooks.NameSessionEnd, proofSID, `"reason":"other"`))
				},
				before: unreadUntilList},
			{name: "a record of another pane, another agent leading", keys: 3, hooks: record("p9", 0),
				before: func(b *shellBackend, pane string) { b.SetForeground(pane, other) }},
			{name: "a record of another shell, another agent leading", keys: 3, hooks: record("", 4242),
				before: func(b *shellBackend, pane string) { b.SetForeground(pane, other) }},
		} {
			t.Run(on.name+", "+c.name, func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
				ctrlCs := 0
				script(b, atRest, nil, func(p, key string) {
					switch {
					case p != pane:
					case key == "ctrl+c":
						if ctrlCs++; c.atKey != nil {
							c.atKey(b, pane, ctrlCs)
						}
					case key == string(terminal.KeyEnter):
						b.SetForeground(p) // its /exit: the shell again
					}
				})
				if c.hooks != nil {
					c.hooks(e, s, pane)
				}
				if c.before != nil {
					c.before(b, pane)
				}
				err := e.m.QuitHard(e.ctx, s)
				want := []string{}
				for range min(c.keys, 2) {
					want = append(want, "ctrl+c")
				}
				if c.keys == 3 {
					want = append(want, e.exitKeys(KindClaude)...)
				}
				if got := keysPressed(b, pane); !slices.Equal(got, want) {
					t.Fatalf("keys to the review's pane %q, want %q (%v)", got, want, err)
				}
				got, _ := e.st.SessionByID(e.ctx, s.ID)
				switch {
				case c.why == "" && (err != nil || got.State != store.SessionParked):
					t.Fatalf("QuitHard = %v, session %s: want it parked", err, got.State)
				case c.why != "" && (!errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), c.why) || got.State != store.SessionLive):
					t.Fatalf("QuitHard = %v, session %s: want ErrBusy because %s, the session live", err, got.State, c.why)
				case closes(b) != 0:
					t.Fatalf("%d pane closes, want none", closes(b))
				}
			})
		}
	}
}

// The soft quit's ctrl+c go as before T8, with no leader to check, whatever
// the session's record proves (the T8 review's A6): only the hard quit takes
// the record's agent as their leader (hardLeader). Over a kind without exit
// keys, whose Quit is its two ctrl+c (interrupt), a record that proves the
// agent of group 7311 while another Claude leads the pane now still gets
// both ctrl+c, and the agent they quit is parked.
func TestOffHerdrTheSoftQuitsCtrlCGoAsBeforeWhateverTheRecordProves(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			e.setKind(KindClaude, func(k *config.Kind) { k.ExitKeys = nil })
			b.SetForeground(pane, terminal.Proc{PID: proofClaudePID + 1, Name: "2.1.336", Argv: []string{"claude"}})
			script(b, atRest, nil, func(p, key string) {
				if p == pane && key == "ctrl+c" {
					b.SetForeground(p) // the agent quits at its first ctrl+c
				}
			})
			err := e.m.Quit(e.ctx, s)
			if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c"}) {
				t.Fatalf("keys to the review's pane %q, want the two ctrl+c (%v)", got, err)
			}
			if got, _ := e.st.SessionByID(e.ctx, s.ID); err != nil || got.State != store.SessionParked {
				t.Fatalf("Quit = %v, session %s: want it parked", err, got.State)
			}
		})
	}
}

// Off herdr a ctrl+c that the leader check refuses is followed by no other
// key and by a short wait for the pane's shell (refusedShellWait), never by
// one read of the pane (the T8 review's P3-2, its probe H): herdr-core's
// sample (taken about twice a second) can still name an agent that ended on
// this machine, where its adapter's own look refuses the key. The hard quit
// of an agent that ended at its first ctrl+c, and the early park of one
// that ended before its ctrl+c, retire the session once the sample shows
// the shell within the wait (the hard quit as on master, the early park with
// its pane closed, as for an agent that quit right after its look). A
// sample that names the agent past the wait (3 s, or for good) fails the
// quit busy, the session live and no pane closed, and so does a pane that
// the backend cannot read after the refusal, or that names neither shell
// nor foreground then (the T8 review's A3 and A2); a pane gone by the wait
// counts as quit, and the hard quit parks the session with no other key and
// no close (the T9 review's P3-2).
func TestOffHerdrAKeyTheLeaderCheckRefusedWaitsBrieflyForTheShell(t *testing.T) {
	const why = "no longer shows claude-review's agent (pid 7311) leading its foreground at its ctrl+c"
	core := hintBackends[1]
	// ends has the agent end on this machine now and the core's sample show
	// the pane's shell after stale (0: never).
	ends := func(b *shellBackend, stale time.Duration) {
		b.endHere(proofClaudePID)
		if stale == 0 {
			return
		}
		at := b.now().Add(stale)
		b.mu.Lock()
		b.unread = func(p *terminal.Process) {
			if !b.now().Before(at) {
				p.ForegroundGroup, p.Foreground = p.ShellPID, nil
			}
		}
		b.mu.Unlock()
	}
	for _, c := range []struct {
		name  string
		stale time.Duration
		why   string // "": the session parks
	}{
		{"the sample shows the shell half a second later", 500 * time.Millisecond, ""},
		{"the sample names the agent for 3 s", 3 * time.Second, why},
		{"the sample names the agent for good", 0, why},
	} {
		t.Run("herdr-core, the hard quit, "+c.name, func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, core.backend, core.traits)
			ctrlCs := 0
			script(b, atRest, nil, func(p, key string) {
				if p == pane && key == "ctrl+c" {
					if ctrlCs++; ctrlCs == 1 {
						ends(b, c.stale)
					}
				}
			})
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			err := e.m.QuitHard(e.ctx, s)
			if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c"}) {
				t.Fatalf("keys to the review's pane %q, want the first ctrl+c alone (%v)", got, err)
			}
			got, _ := e.st.SessionByID(e.ctx, s.ID)
			switch {
			case c.why == "" && (err != nil || got.State != store.SessionParked):
				t.Fatalf("QuitHard = %v, session %s: want it parked", err, got.State)
			case c.why != "" && (!errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), c.why) || got.State != store.SessionLive):
				t.Fatalf("QuitHard = %v, session %s: want ErrBusy because %s, the session live", err, got.State, c.why)
			case closes(b) != 0:
				t.Fatalf("%d pane closes, want none", closes(b))
			}
		})
		t.Run("herdr-core, the early park, "+c.name, func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, core.backend, core.traits)
			e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
			ends(b, c.stale)
			if c.why != "" {
				parkRefused(t, e, b, pane, s, c.why)
				if closes(b) != 0 {
					t.Fatalf("%d pane closes, want none", closes(b))
				}
				return
			}
			got, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
			if err != nil || len(got) != 1 || got[0].ID != s.ID {
				t.Fatalf("park = %+v, %v; want the session parked", got, err)
			}
			if keys := keysPressed(b, pane); len(keys) != 0 {
				t.Fatalf("keys to the review's pane %q, want none", keys)
			}
			if closes(b) != 1 {
				t.Fatalf("%d pane closes, want the session's own pane closed", closes(b))
			}
		})
	}
	other := terminal.Proc{PID: 9001, Name: "2.1.336", Argv: []string{"claude"}}
	// failsAfter has another agent lead the pane, so the leader check
	// refuses, and every read of the pane's process fail with err once skip
	// more reads answered.
	failsAfter := func(err error) func(b *shellBackend, pane string, skip int) {
		return func(b *shellBackend, pane string, skip int) {
			b.SetForeground(pane, other)
			reads := 0
			b.mu.Lock()
			b.processErr = func(p string) error {
				if p != pane {
					return nil
				}
				if reads++; reads > skip {
					return err
				}
				return nil
			}
			b.mu.Unlock()
		}
	}
	for _, on := range hintBackends {
		for _, c := range []struct {
			name string
			// after runs at the first ctrl+c; skip is how many reads of the
			// pane's process still answer then (Rex's leader check reads
			// it, herdr-core's adapter looks on this machine).
			after func(b *shellBackend, pane string, skip int)
			// gone: the pane is gone by the wait, which counts as quit (the
			// T9 review's P3-2, its probe PH4): the session parks.
			gone bool
		}{
			{"a process the backend cannot read after the refusal", failsAfter(terminal.ErrUnavailable), false},
			{"a pane that names neither shell nor foreground after the refusal", func(b *shellBackend, _ string, _ int) {
				b.endHere(proofClaudePID)
				b.mu.Lock()
				b.unread = func(p *terminal.Process) { p.ShellPID, p.ForegroundGroup, p.Foreground = 0, 0, nil }
				b.mu.Unlock()
			}, false},
			{"a pane gone after the refusal", failsAfter(terminal.ErrGone), true},
		} {
			t.Run(on.name+", the hard quit, "+c.name, func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
				skip := 1
				if on.backend == terminal.BackendHerdrCore {
					skip = 0
				}
				ctrlCs := 0
				script(b, atRest, nil, func(p, key string) {
					if p == pane && key == "ctrl+c" {
						if ctrlCs++; ctrlCs == 1 {
							c.after(b, pane, skip)
						}
					}
				})
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				err := e.m.QuitHard(e.ctx, s)
				if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c"}) {
					t.Fatalf("keys to the review's pane %q, want the first ctrl+c alone (%v)", got, err)
				}
				got, _ := e.st.SessionByID(e.ctx, s.ID)
				switch {
				case c.gone && (err != nil || got.State != store.SessionParked):
					t.Fatalf("QuitHard = %v, session %s: want it parked, its pane gone", err, got.State)
				case !c.gone && (!errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "leading its foreground at its ctrl+c") ||
					got.State != store.SessionLive):
					t.Fatalf("QuitHard = %v, session %s: want ErrBusy at its ctrl+c, the session live", err, got.State)
				}
				if closes(b) != 0 {
					t.Fatalf("%d pane closes, want none", closes(b))
				}
			})
		}
	}
}

// A Claude session off herdr whose SessionStart hook never reached magnum
// has no id, so its quit before a checkout took the plain ctrl+c (two
// ctrl+c, which an idle Claude ignores) and failed with its agent still in
// its pane, however many of its other hooks named its conversation from
// the pane. Once a proof of a text typed to it names that conversation
// (adoptProvenID, the transcript's proof), the quit is the early quit, and
// the record its hooks left lets its keys go: one ctrl+c, its exit keys,
// the session parked with that conversation. With no hook of it at all,
// the look still refuses (LookUnproven, no key sent), which the engine
// waits on and then quits the hard way (reload_quit.go).
func TestAnUnnamedClaudeIsQuitByItsExitKeysOnceAProofNamesItsConversation(t *testing.T) {
	for _, on := range hintBackends {
		for _, hooked := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, hooks named it %t", on.name, hooked), func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
				if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", nil) }); err != nil {
					t.Fatal(err)
				}
				s = e.session(RoleClaude)
				if hooked {
					e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID)) // no SessionStart: no id from the hooks
				}
				if got := e.session(RoleClaude); store.Deref(got.SessionID) != "" {
					t.Fatalf("session id %q before the proof, want none", store.Deref(got.SessionID))
				}
				// Before the proof: two ctrl+c, and the agent stays (the
				// 2026-12-09 failure's "shell not idle after 10s").
				if err := e.m.Quit(e.ctx, s); !errors.Is(err, ErrBusy) || !herdr.IsTimeout(err) {
					t.Fatalf("quit before the proof = %v, want the agent still in its pane", err)
				}
				before := len(keysPressed(b, pane))
				if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c"}) {
					t.Fatalf("keys before the proof %q, want two ctrl+c", got)
				}
				e.m.adoptProvenID(e.ctx, s, proofSID)
				s = e.session(RoleClaude)
				if store.Deref(s.SessionID) != proofSID {
					t.Fatalf("session id %q, want %s from the proof", store.Deref(s.SessionID), proofSID)
				}
				err := e.m.Quit(e.ctx, s)
				after := keysPressed(b, pane)[before:]
				if !hooked {
					look, ok := errors.AsType[*QuitLookError](err)
					if !ok || look.Cause != LookUnproven || !strings.Contains(err.Error(), noHook) {
						t.Fatalf("quit = %v, want the look's refusal: %s", err, noHook)
					}
					if len(after) != 0 {
						t.Fatalf("keys to the review's pane %q, want none", after)
					}
					return
				}
				if err != nil {
					t.Fatalf("quit: %v", err)
				}
				if want := append([]string{"ctrl+c"}, e.exitKeys(KindClaude)...); !slices.Equal(after, want) {
					t.Fatalf("keys to the review's pane %q, want %q", after, want)
				}
				if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionParked || store.Deref(got.SessionID) != proofSID {
					t.Fatalf("session %+v, want parked with its conversation", got)
				}
			})
		}
	}
}
