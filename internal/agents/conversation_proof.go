package agents

// The conversation a pane off herdr runs (bridge T5). The early park and a
// quit send their keys only into a pane that still runs the session's own
// conversation (idlePrompt): on herdr, herdr's agent_session of the pane,
// which herdr's own hook integration reports. The terminal bridge
// (herdrshim) reports none, so on Rex and herdr-core each such quit failed
// busy before its first key. There the agent's own hooks name it: every
// hook event of the session's own conversation (ownConversation) that came
// with the session's pane key (MAGNUM_AGENT, its row's agent name, never a
// pane id alone, which comes back after a wipe) records, per session, that
// conversation, the pane, and the pane's shell and foreground process
// group as the backend shows them right after the event: the agent that
// ran the hook (noteConversation). The newest event wins: a /clear's or a
// resume's SessionStart replaces the record, or removes it when the pane's
// process cannot be read then, and a SessionEnd of the recorded
// conversation removes it. The look then needs a record of the pane that
// names the conversation the quit found (the row's), with the pane's shell
// and foreground group as they were (paneConversation.gap): an agent
// someone started later in the pane (its own group), a pane whose id came
// back with another shell, another conversation and no record get no key.
// On herdr nothing is recorded and herdr's agent_session decides, as
// before.
//
// The record is in the registry (store.KVSessionConversation): an idle
// agent sends no hook until its next prompt, so a restart of the daemon
// must not lose it. The observe passes remove the records of the sessions
// no longer starting or live (forgetConversations).

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// paneConversation is what a session's agent's own hooks last named from
// its pane off herdr: the pane, the conversation, and the pane's
// foreground process group and shell when the event came (both known,
// never 0: noteConversation keeps no other).
type paneConversation struct {
	Pane         string `json:"pane"`
	Conversation string `json:"conversation"`
	Group        int    `json:"group"`
	Shell        int    `json:"shell"`
}

// gap is why record c does not prove that pane (label: its session's
// role's) runs conversation conv now, its process pi; "" when it does. The
// zero record (none) names no pane.
func (c paneConversation) gap(label, pane, conv string, pi herdr.ProcessInfo) string {
	switch {
	case c.Pane != pane:
		return "has no hook of " + label + "'s agent naming its conversation"
	case c.Conversation != conv:
		return "last had " + label + "'s hooks name another conversation"
	case c.Shell != pi.ShellPID:
		return "runs another shell than the one where " + label + "'s hooks named its conversation"
	case c.Group != pi.ForegroundPGID:
		return "runs another process than the one whose hooks named " + label + "'s conversation"
	}
	return ""
}

// ownConversation reports whether hook event ev names the conversation of
// the session of kind whose pane key is key, from that pane: its key, the
// session's kind, no subagent's (agent_id) nor a Codex helper's
// (CODEX_THREAD_ID other than its id), and an id of Claude's and Codex's
// shape.
func ownConversation(ev agenthooks.Event, kind, key string) bool {
	return key != "" && ev.PaneKey == key && ev.Agent == kind && agentID.MatchString(ev.SessionID) && ev.AgentID == "" &&
		(ev.CodexThread == "" || ev.CodexThread == ev.SessionID)
}

// noteConversation records the conversation hook event ev of session s
// names, off herdr (see the file's comment), with the process its pane
// shows now; nothing on herdr, nor for an event that is not the session's
// own conversation (ownConversation).
func (m *Manager) noteConversation(ctx context.Context, s store.Session, ev agenthooks.Event) {
	pane, key := store.Deref(s.HerdrPaneID), store.Deref(s.AgentName)
	if pane == "" || m.hintAt(pane) == "" || !ownConversation(ev, m.sessionKind(s), key) {
		return
	}
	old, had := m.paneConversation(ctx, s.ID)
	if ev.Name == agenthooks.NameSessionEnd {
		if had && old.Conversation == ev.SessionID {
			m.dropConversation(ctx, s.ID)
		}
		return
	}
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
	if err == nil && pi.ShellPID > 0 && pi.ForegroundPGID > 0 && !herdr.IdleShell(pi) {
		m.keepConversation(ctx, s.ID, paneConversation{Pane: pane, Conversation: ev.SessionID, Group: pi.ForegroundPGID, Shell: pi.ShellPID})
		return
	}
	m.logAt(slog.LevelDebug, "agents: %s (session %d): pane %s showed no agent's process after its %s hook (%v)", s.Role, s.ID, pane, ev.Name, err)
	if had && (ev.Name == agenthooks.NameSessionStart || old.Conversation != ev.SessionID) {
		m.dropConversation(ctx, s.ID) // the newest wins, and nothing proves it
	}
}

// conversationGap is why pane does not show that it still runs conv,
// session s's conversation the quit found (a: its agent then, p and pi:
// the pane and its process now); "" when it does. On herdr: herdr's
// agent_session of the pane, and a's terminal when herdr gave one. Off
// herdr: the session's record (paneConversation.gap); none, or one that
// cannot be read, is no proof.
func (m *Manager) conversationGap(ctx context.Context, s store.Session, pane string, a herdr.AgentInfo, p herdr.Pane,
	pi herdr.ProcessInfo, conv string) string {
	label := Role(s.Role).Label()
	if m.hintAt(pane) == "" {
		if conv == "" || p.AgentSession == nil || p.AgentSession.Value != conv || (a.TerminalID != "" && p.TerminalID != a.TerminalID) {
			return "no longer shows " + label + "'s conversation"
		}
		return ""
	}
	c, _ := m.paneConversation(ctx, s.ID) // none: the zero record, which proves nothing
	return c.gap(label, pane, conv, pi)
}

// paneConversation is session id's record; false when there is none or it
// cannot be read.
func (m *Manager) paneConversation(ctx context.Context, id int64) (paneConversation, bool) {
	v, ok, err := m.d.Store.GetKV(ctx, store.KVSessionConversation(id))
	if err != nil {
		m.logErr(ctx, err, "agents: the conversation of session %d's pane: %v", id, err)
		return paneConversation{}, false
	}
	var c paneConversation
	if !ok || json.Unmarshal([]byte(v), &c) != nil {
		return paneConversation{}, false
	}
	return c, true
}

// keepConversation writes session id's record c.
func (m *Manager) keepConversation(ctx context.Context, id int64, c paneConversation) {
	b, err := json.Marshal(c)
	if err == nil {
		err = m.d.Store.SetKV(ctx, store.KVSessionConversation(id), string(b))
	}
	if err != nil {
		m.logErr(ctx, err, "agents: record the conversation of session %d's pane: %v", id, err)
		return
	}
	m.mu.Lock()
	m.conversations[id] = true
	m.mu.Unlock()
}

// dropConversation removes session id's record.
func (m *Manager) dropConversation(ctx context.Context, id int64) {
	if err := m.d.Store.DeleteKV(ctx, store.KVSessionConversation(id)); err != nil {
		m.logErr(ctx, err, "agents: remove the conversation of session %d's pane: %v", id, err)
		return
	}
	m.mu.Lock()
	delete(m.conversations, id)
	m.mu.Unlock()
}

// forgetConversations removes the records of the sessions not in live (the
// starting and live sessions), from the ids of the records this Manager
// wrote and, once, those the registry held when it first looked.
func (m *Manager) forgetConversations(ctx context.Context, live []store.Session) {
	m.mu.Lock()
	loaded := m.conversationsLoaded
	m.mu.Unlock()
	if !loaded {
		keys, err := m.d.Store.KVKeys(ctx, store.KVSessionConversations)
		if err != nil {
			m.logErr(ctx, err, "agents: the records of the panes' conversations: %v", err)
			return
		}
		m.mu.Lock()
		for _, k := range keys {
			var id int64
			if _, err := fmt.Sscanf(k, "session.%d.conversation", &id); err == nil && store.KVSessionConversation(id) == k {
				m.conversations[id] = true
			}
		}
		m.conversationsLoaded = true
		m.mu.Unlock()
	}
	keep := make(map[int64]bool, len(live))
	for _, s := range live {
		keep[s.ID] = true
	}
	m.mu.Lock()
	var gone []int64
	for id := range m.conversations {
		if !keep[id] {
			gone = append(gone, id)
		}
	}
	m.mu.Unlock()
	for _, id := range gone {
		m.dropConversation(ctx, id)
	}
}
