package agents

// The conversation a pane off herdr runs (bridge T5). The early park and a
// quit send their keys only into a pane that still runs the session's own
// conversation (idlePrompt): on herdr, herdr's agent_session of the pane,
// which herdr's own hook integration reports. The terminal bridge
// (herdrshim) reports none, so on Rex and herdr-core each such quit failed
// busy before its first key. There the agent's own hooks name it: a hook
// event of the session's own conversation (ownConversation) that came with
// the session's pane key (MAGNUM_AGENT, its row's agent name, never a pane
// id alone, which comes back after a wipe) and from the pane's agent
// records, per session, that conversation, the pane, and the pane's shell
// and foreground process group as the backend shows them right after the
// event (noteConversation). From the pane's agent (bridge T7): the process
// that leads the pane's foreground then is one of the ancestors the event
// lists (agenthooks.Event.Ancestors, which `magnum hook-event` reads of
// itself: the hook script's shell, the agent, ...). The key alone is every
// pane's of the role, so the same conversation resumed in another pane
// would otherwise prove whatever runs in this one; and the hook's own
// process group says nothing of its agent, since Claude Code starts each
// hook detached. An agent a wrapper started (`mise exec -- claude`) fits
// the same rule: the wrapper leads the foreground and is an ancestor of
// the agent's hooks.
//
// The newest event wins. One from the pane's agent replaces the record, but
// for one from deeper below the pane's leader than the record's own (an
// agent the pane's agent started through its tool, whose hooks sit deeper:
// nestedBelow), which leaves it; and a /clear or a /resume typed in the
// pane moves the session (the T7 review's P2-1 and P2-2): the SessionStart
// of the conversation the agent goes to, its source clear or resume, sent
// by the agent the record proved (the same shell and group, its leader at
// the same depth among the ancestors), makes that conversation the
// session's, the row's id too (takeConversation), as herdr's reported
// conversation wins on herdr. Claude Code's SessionEnd of the conversation
// it leaves (its reason the same word, from the same agent) leaves the
// record ended rather than removing it, since its async hook can come
// before the SessionStart or after it; an ended record proves nothing until
// that SessionStart, or until the agent's own SessionStart of the
// conversation the record names (a /resume of the one it runs) ends the
// mark, and a later hook of that conversation keeps it ended. One
// whose sender cannot be placed (no ancestors: an older hook-event, or a
// hook whose agent exited first) or whose pane's process cannot be read
// then proves nothing, and removes the record when it is a SessionStart or
// names another conversation; one sent by another process than the pane's
// agent says nothing of the pane and changes nothing. Any other SessionEnd
// of the recorded conversation (the agent quit, a nested agent's, one
// whose sender cannot be placed) leaves the record void: it proves nothing
// until the agent's next hook, and keeps the pane, shell, group and depth
// that keep a nested agent's later hooks out (the T8 review's P3-1). The
// look then needs a record of the pane that names the conversation the
// quit found (the row's), neither ended nor void, with the pane's shell and
// foreground group as they were (paneConversation.gap): an agent someone
// started later in the pane (its own group), a pane whose id came back
// with another shell, another conversation, an ended or a void one and no
// record get no key. On herdr nothing is recorded and herdr's
// agent_session decides, as before.
//
// The record is in the registry (store.KVSessionConversation): an idle
// agent sends no hook until its next prompt, so a restart of the daemon
// must not lose it. The observe passes remove the records of the sessions
// no longer starting or live (forgetConversations).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// paneConversation is what a session's agent's own hooks last named from
// its pane off herdr: the pane, the conversation, the pane's foreground
// process group and shell when the event came (both known, never 0:
// noteConversation keeps no other), and Depth, how far below the group's
// leader the event's sender sat: the leader's place in the event's
// ancestors, 1 for the sender's parent (0 in a record of an older build,
// which moves nothing). Ended is set by a /clear's or a /resume's
// SessionEnd of the conversation from the same agent: the agent left it,
// and until a SessionStart of the agent names the one it went to (that
// one, or this one again), the record proves nothing (gap). Void is set by
// any other SessionEnd of the conversation (the agent quit, or a sender
// that is not that agent: a nested agent's, one with no ancestors): the
// record proves nothing until the agent's next hook writes it again, but
// keeps its pane, shell, group and depth, so a nested agent's hooks still
// leave it (nestedBelow; the T8 review's P3-1).
type paneConversation struct {
	Pane         string `json:"pane"`
	Conversation string `json:"conversation"`
	Group        int    `json:"group"`
	Shell        int    `json:"shell"`
	Depth        int    `json:"depth,omitempty"`
	Ended        bool   `json:"ended,omitempty"`
	Void         bool   `json:"void,omitempty"`
}

// gap is why record c does not prove that pane (label: its session's
// role's) runs conversation conv now, its process pi; "" when it does. The
// zero record (none) names no pane.
func (c paneConversation) gap(label, pane, conv string, pi herdr.ProcessInfo) string {
	switch {
	case c.Pane != pane:
		return "has no hook of " + label + "'s agent naming its conversation"
	case c.Ended:
		return "last had " + label + "'s agent leave its conversation (a /clear or a /resume) and name no new one"
	case c.Void:
		return "last had a hook end " + label + "'s conversation, and no hook of its agent named it since"
	case c.Conversation != conv:
		return "last had " + label + "'s hooks name another conversation"
	case c.Shell != pi.ShellPID:
		return "runs another shell than the one where " + label + "'s hooks named its conversation"
	case c.Group != pi.ForegroundPGID:
		return "runs another process than the one whose hooks named " + label + "'s conversation"
	}
	return ""
}

// leaderIn is the process the hard quit's keys need to lead pane right
// before each of them, as record c says (hardLeader, exitKeysLook): c's
// group, the agent c proved, when c names pane, is neither ended nor void,
// and the pane runs the shell c names or one the backend does not name (pi,
// its process read); 0 for any other record or none (another pane's, an
// ended or a void one, another shell's), and the keys then go as they went
// before it.
func (c paneConversation) leaderIn(pane string, pi herdr.ProcessInfo) int {
	if c.Pane != pane || c.Ended || c.Void || pi.ShellPID > 0 && pi.ShellPID != c.Shell {
		return 0
	}
	return c.Group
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

// hookSender is who sent a hook event, as far as the event and the pane's
// process read right after it say (senderOf).
type hookSender int

const (
	senderUnplaced hookSender = iota // the event names no ancestors, or the pane's process proves no agent
	senderPanes                      // the pane's agent: its foreground's leader is one of the sender's ancestors
	senderOther                      // another process than the pane's agent
)

// senderOf is who sent hook event ev, its pane's process read right after
// it as pi (err: the read's failure): the pane's agent when the pane runs a
// program in its shell (both known) whose foreground's leader is one of
// the ancestors the event lists, depth then the leader's place among them
// (1: the sender's parent); unplaced when the read failed, the pane shows
// its shell alone or names no shell or no foreground, or the event lists
// no ancestors; another process otherwise.
func senderOf(ev agenthooks.Event, pi herdr.ProcessInfo, err error) (sender hookSender, depth int) {
	if err != nil || pi.ShellPID <= 0 || pi.ForegroundPGID <= 0 || herdr.IdleShell(pi) || len(ev.Ancestors) == 0 {
		return senderUnplaced, 0
	}
	if i := slices.Index(ev.Ancestors, pi.ForegroundPGID); i >= 0 {
		return senderPanes, i + 1
	}
	return senderOther, 0
}

// noteConversation records the conversation hook event ev of session s
// names, off herdr (see the file's comment), with the process its pane
// shows now, when the pane's agent sent it (senderOf); nothing on herdr,
// nor for an event that is not the session's own conversation
// (ownConversation). An event from deeper below the pane's leader than the
// record's own leaves the record (nestedBelow: a nested agent's). A
// /clear's or a /resume's SessionStart of a new conversation from the
// agent the record proved makes that conversation the session's
// (movedConversation, takeConversation); a later event of the conversation
// an ended record names leaves it ended (a late hook of the one the agent
// left) unless it is that agent's own such SessionStart (agentsOwnStart: a
// /resume of the conversation it runs), which ends the mark. SessionEnds
// go to noteConversationEnd.
func (m *Manager) noteConversation(ctx context.Context, s store.Session, ev agenthooks.Event) {
	pane, key := store.Deref(s.HerdrPaneID), store.Deref(s.AgentName)
	if pane == "" || m.hintAt(pane) == "" || !ownConversation(ev, m.sessionKind(s), key) {
		return
	}
	old, had := m.paneConversation(ctx, s.ID)
	if ev.Name == agenthooks.NameSessionEnd {
		if had && old.Conversation == ev.SessionID {
			m.noteConversationEnd(ctx, s, pane, ev, old)
		}
		return
	}
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
	switch sender, depth := senderOf(ev, pi, err); sender {
	case senderPanes:
		c := paneConversation{Pane: pane, Conversation: ev.SessionID, Group: pi.ForegroundPGID, Shell: pi.ShellPID, Depth: depth}
		switch {
		case had && nestedBelow(old, c):
			m.logAt(slog.LevelDebug, "agents: %s (session %d): its %s hook came from %d levels below pane %s's leader, deeper than its agent's own (%d): a nested agent's, which leaves the agent's record",
				s.Role, s.ID, ev.Name, c.Depth, pane, old.Depth)
			return
		case had && old.Ended && old.Conversation == c.Conversation && !agentsOwnStart(ev, old, c):
			return // a late hook of the conversation the agent left
		case had && movedConversation(ev, old, c):
			m.takeConversation(ctx, s, old.Conversation, ev.SessionID)
		}
		m.keepConversation(ctx, s.ID, c)
	case senderOther:
		m.logAt(slog.LevelDebug, "agents: %s (session %d): its %s hook came from another process than pane %s's agent (%d): it proves nothing there",
			s.Role, s.ID, ev.Name, pane, pi.ForegroundPGID)
	default:
		m.logAt(slog.LevelDebug, "agents: %s (session %d): its %s hook proves no agent of pane %s (%d ancestors; %v)",
			s.Role, s.ID, ev.Name, pane, len(ev.Ancestors), err)
		if had && (ev.Name == agenthooks.NameSessionStart || old.Conversation != ev.SessionID) {
			m.dropConversation(ctx, s.ID) // the newest wins, and nothing proves it
		}
	}
}

// noteConversationEnd takes SessionEnd ev of session s's recorded
// conversation (old, the record, names it) from pane: one whose reason is
// a /clear or a /resume (agenthooks.SourceClear, SourceResume) sent by the
// agent old proved (sameAgent: its leader at the same depth below the
// pane's) leaves the record ended, so that the SessionStart of the
// conversation the agent goes to, which can come before or after it, moves
// the session (Claude Code's async hooks race); any other SessionEnd of it
// (the agent quit, or a sender that is not that agent: a nested agent's,
// one with no ancestors) leaves the record void: it proves nothing until
// the agent's next hook, and keeps its pane, shell, group and depth, so
// the hooks of a nested agent that resumes the conversation after it still
// sit deeper than the record's and move nothing (the T8 review's P3-1, its
// probe E: with the record gone, a second nested resume moved the row's
// id).
func (m *Manager) noteConversationEnd(ctx context.Context, s store.Session, pane string, ev agenthooks.Event, old paneConversation) {
	if ev.Reason == agenthooks.SourceClear || ev.Reason == agenthooks.SourceResume {
		pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
		if sender, depth := senderOf(ev, pi, err); sender == senderPanes &&
			sameAgent(old, paneConversation{Group: pi.ForegroundPGID, Shell: pi.ShellPID, Depth: depth}) {
			old.Ended = true
			m.keepConversation(ctx, s.ID, old)
			return
		}
	}
	old.Void = true
	m.keepConversation(ctx, s.ID, old)
}

// movedConversation reports whether event ev, which the pane's agent sent
// and which proves c, moved the agent record old proved to a new
// conversation: the agent's own SessionStart (agentsOwnStart) of another
// conversation than old's. Nothing else moves it: a startup, a compaction
// or a fork (a new agent in the pane, the same conversation, a copy), a
// SessionStart with no source, or a later event of another conversation
// replaces the record alone; one from deeper below the leader (an agent
// the pane's agent started through its tool: its own hooks sit at a fixed
// depth) leaves it (nestedBelow).
func movedConversation(ev agenthooks.Event, old, c paneConversation) bool {
	return agentsOwnStart(ev, old, c) && c.Conversation != old.Conversation
}

// agentsOwnStart reports whether event ev, which proves c, is the
// SessionStart of a /clear or a /resume typed in the pane
// (agenthooks.SourceClear, SourceResume) by the agent record old proved
// (sameAgent): the agent entering the conversation ev names, a new one (a
// move: movedConversation) or the one an ended record names (a /resume of
// the conversation it runs, the T7 fix round's review's P3-3: the mark
// ends).
func agentsOwnStart(ev agenthooks.Event, old, c paneConversation) bool {
	return ev.Name == agenthooks.NameSessionStart && (ev.Source == agenthooks.SourceClear || ev.Source == agenthooks.SourceResume) &&
		sameAgent(old, c)
}

// nestedBelow reports whether the sender c places sits deeper below the
// leader of the shell and group record old names than old's own, known
// depth: an agent the recorded agent started through its tool (the T7 fix
// round's review, P3-2), whose events never replace the agent's record. A
// record of an older build (depth 0) names no depth, so any placed sender
// replaces it.
func nestedBelow(old, c paneConversation) bool {
	return old.Shell == c.Shell && old.Group == c.Group && old.Depth > 0 && c.Depth > old.Depth
}

// sameAgent reports whether the sender c places is the agent record old
// proved: the same shell (so the same pane: a shell is one pane's) and
// process group, and the same depth below the group's leader (a placed
// sender's is at least 1, so a record of an older build, which has none,
// never matches).
func sameAgent(old, c paneConversation) bool {
	return old.Shell == c.Shell && old.Group == c.Group && old.Depth == c.Depth
}

// takeConversation makes conversation to session s's own in place of from,
// compare-and-set on a row whose id is from (the conversation the record
// proved is the session's: the row's id) and under the observe lock (the
// passes write session_id too), with one EventSessionID (source
// SessionIDFromSameAgent): the conversation the session's agent runs now
// is the one a park records and a resume reopens, as on herdr. A row with
// another id or none keeps it, and so does one whose new id another
// session holds, as adoptHookID's does.
func (m *Manager) takeConversation(ctx context.Context, s store.Session, from, to string) {
	m.obsMu.Lock()
	defer m.obsMu.Unlock()
	if held, err := m.d.Store.SessionIDHeld(ctx, to, s.ID); err != nil || held {
		m.logAt(slog.LevelInfo, "agents: %s (session %d): its agent moved to conversation %s, which another session holds (%v); the row keeps %s",
			s.Role, s.ID, to, err, from)
		return
	}
	if !m.keepFormer(ctx, s, from, to) { // refusal_read.go: the reads of its refusals keep reading from, else the row keeps it
		return
	}
	err := m.d.Store.TransitionSession(ctx, s.ID, liveStates, "", func(u *store.SessionUpdate) {
		u.Where("session_id", from)
		u.Set("session_id", to)
	})
	if err != nil {
		if !errors.Is(err, store.ErrConflict) {
			m.logErr(ctx, err, "agents: %s (session %d): record conversation %s in place of %s: %v", s.Role, s.ID, to, from, err)
		}
		return
	}
	m.event(ctx, m.prSubject(ctx, s.PRID), "info", EventSessionID,
		fmt.Sprintf("%s: session id %s from its agent's SessionStart hook, in place of %s: the agent moved to a new conversation in its pane",
			s.Role, to, from),
		map[string]any{"role": s.Role, "session": s.ID, "session_id": to, "source": SessionIDFromSameAgent, "replaced": from})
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

// LeaderKeys is a Herdr that presses keys in a pane only while a given
// process leads the pane's foreground right before them, as the pane's
// backend shows it (herdrshim.Shim, app.Router): herdr-core's adapter looks
// on this machine, since the core's sample can still name an agent that
// has just ended (the T5 review's P3-6); Rex's process is read right before
// them. A pane whose foreground the leader does not lead then gets no key,
// and the error is herdr's agent_not_ready. Off herdr, the early park and a
// quit press their keys this way, for the process their look proved
// (idlePrompt); a Herdr without it gets none there (leaderKeys).
type LeaderKeys interface {
	PaneSendKeysToLeader(ctx context.Context, paneID string, leader int, keys ...string) error
}

var _ LeaderKeys = (*herdrshim.Shim)(nil)

// leaderKeys presses keys in pane, session s's (for its errors): on herdr
// (leader 0) as they are, since herdr's agent_session proved the pane's
// conversation; off herdr only while process leader, which the look proved
// runs the session's conversation, leads the pane's foreground right
// before them (LeaderKeys), else none: ErrBusy with herdr's
// agent_not_ready, also from a Herdr without LeaderKeys. when says when,
// for the error.
func (m *Manager) leaderKeys(ctx context.Context, s store.Session, pane string, leader int, when string, keys ...string) error {
	if leader == 0 {
		return m.d.Herdr.PaneSendKeys(ctx, pane, keys...)
	}
	label := Role(s.Role).Label()
	lk, ok := m.d.Herdr.(LeaderKeys)
	if !ok {
		none := &herdr.Error{Method: "pane.send_keys", Code: codeAgentNotReady, Message: "no look at the foreground's leader"}
		return fmt.Errorf("pane %s cannot be checked for %s's agent (pid %d) leading its foreground %s (%w): %w",
			pane, label, leader, when, none, ErrBusy)
	}
	err := lk.PaneSendKeysToLeader(ctx, pane, leader, keys...)
	if herdr.IsCode(err, codeAgentNotReady) {
		return fmt.Errorf("pane %s no longer shows %s's agent (pid %d) leading its foreground %s (%w): %w",
			pane, label, leader, when, err, ErrBusy)
	}
	return err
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
// wrote and, once, those the registry held when it first looked. A Manager
// on herdr alone (no hint backend, no router) writes no record, so it reads
// none: rows an earlier run off herdr left name sessions no longer live,
// which nothing reads, until a run off herdr removes them.
func (m *Manager) forgetConversations(ctx context.Context, live []store.Session) {
	m.mu.Lock()
	loaded := m.conversationsLoaded
	m.mu.Unlock()
	if _, routed := m.d.Herdr.(PaneRouter); !loaded && !routed && m.hintBackend() == "" {
		return
	}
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
