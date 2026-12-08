package agents

// The gate (DECISIONS "The agents manager reads a work's Codex sessions
// before every Codex start and text"): after a Codex cybersecurity refusal
// on a PR or a task, Codex never sees that work again. Three reviews in a
// row found a caller that started Codex, or typed into it, after reading
// only a flag, so the read of the work moved to the one place every Codex
// start and every text passes: before StartAgent starts a Codex session (a
// resume included), before RunShell runs a role whose tool is Codex, and
// before every text into a Codex session (typeText: Submit, Prompt, Tell,
// Retell, a continuation, a command; submitSession too), the Manager reads
// every Codex session that ever ran on the work, in any state, its helpers
// and former conversations included, through its reader (Deps.Refusals),
// which knows where the work's sessions are: the Manager's own registry
// and, for the same PR or task, the other daemon's. A refusal there is a
// *RefusedError, which the callers' handling of a refused text already
// takes (a flag of the PR, a mark of the task); a read that cannot tell is
// ErrRefusalUnknown; nothing starts and nothing is typed either way. A
// Manager without a reader refuses every Codex start and text so, and a
// role of another kind never reads. The callers' own reads (a flag before
// a round, a mark before a stage) stay where they give a better outcome,
// the fallback chosen before a launch, but no longer hold the safety.

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/zhuravel/magnum/internal/store"
)

// WorkSession is a Codex session that ran on a work, as a reader of the
// gate (WorkReader) finds it in a registry: its row there, its former
// conversations as that registry records them
// (store.KVSessionFormerConversations; the Manager reads its own registry's
// itself), and which registry it is in ("" for the Manager's own; another's
// name, such as "magnum's registry" or "the factory's", names it in a
// refusal). Cleared marks a session the operator's word put out of the
// reads (`magnum codex-flag clear` after it started): the gate reads it only
// as the conversation a start resumes, which that word never reopens.
type WorkSession struct {
	Session  store.Session
	Formers  []string
	Registry string
	Cleared  bool
}

// WorkReader is the gate's reader (Deps.Refusals): every Codex session that
// ever ran on the work of row prID of the Manager's registry, in any state
// and in every registry that holds one (WorkSession). An error is a read
// that cannot tell, which the gate never takes as clear.
type WorkReader func(ctx context.Context, prID int64) ([]WorkSession, error)

// RegistrySessions are the sessions of rows prIDs in st that may be Codex
// sessions (agent kind codex, or none recorded), in any state, for a
// WorkReader: in registry registry ("" for the Manager's own, whose former
// conversations the Manager reads itself), each with its former
// conversations read from st. A row with no sessions has none; a read that
// fails is the error.
func RegistrySessions(ctx context.Context, st *store.Store, registry string, prIDs ...int64) ([]WorkSession, error) {
	var out []WorkSession
	for _, id := range prIDs {
		ss, err := st.SessionsByPR(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read the sessions of row %d: %w", id, err)
		}
		for _, s := range ss {
			if k := store.Deref(s.AgentKind); k != KindCodex && k != "" {
				continue
			}
			ws := WorkSession{Session: s, Registry: registry}
			if registry != "" {
				if ws.Formers, _, err = storedFormers(ctx, st, s.ID); err != nil {
					return nil, err
				}
			}
			out = append(out, ws)
		}
	}
	return out, nil
}

// RegistryReader is the WorkReader of the Codex sessions of a row in the
// Manager's own registry st alone: a Manager whose work is in no other
// registry (a test's, a scratch job with no PR's work), and the part every
// daemon's reader reads of its own registry.
func RegistryReader(st *store.Store) WorkReader {
	return func(ctx context.Context, prID int64) ([]WorkSession, error) {
		return RegistrySessions(ctx, st, "", prID)
	}
}

// errNoReader is the gate's refusal on a Manager built without a reader.
var errNoReader = errors.New("this agents manager reads no work's Codex sessions (no agents.Deps.Refusals)")

// WorkRefusal is the gate's read of the work of row prID with nothing to
// start or type: a *RefusedError when one of its Codex sessions holds a
// refusal, an error of ErrRefusalUnknown when the read cannot tell, else
// nil. A caller that picks a work's roles reads it before a Codex role
// starts, so a refusal hands the role to its fallback before the launch.
func (m *Manager) WorkRefusal(ctx context.Context, prID int64) error {
	return m.gate(ctx, prID, nil, "")
}

// gate reads the work of row prID before a Codex session of it starts
// (resume: the conversation a start resumes, "" for none) or gets a text
// (own: the session typed into, read whatever the reader returns): every
// Codex session the reader (Deps.Refusals) finds of the work, but one the
// operator's word cleared unless it is the conversation to resume, in one
// batch that lists each Codex home's day folders once (readSessions). It
// returns a *RefusedError naming the first session that holds a refusal,
// an error of ErrRefusalUnknown when no reader is set, the reader fails or
// a session cannot be read, else nil.
func (m *Manager) gate(ctx context.Context, prID int64, own *store.Session, resume string) error {
	if m.d.Refusals == nil {
		return fmt.Errorf("%w: %w; nothing typed or started", ErrRefusalUnknown, errNoReader)
	}
	ws, err := m.d.Refusals(ctx, prID)
	if err != nil {
		return fmt.Errorf("%w: the work's Codex sessions cannot be read (%w); nothing typed or started, the next read reads them again",
			ErrRefusalUnknown, err)
	}
	return m.readWork(ctx, ws, own, resume)
}

// ReadWork is the gate's read of ws, a work's Codex sessions its caller
// found (the factory's read of a task's sessions before its local round
// starts a Codex role, which hands the role to its fallback at once): a
// *RefusedError naming the first that holds a refusal, an error of
// ErrRefusalUnknown when one cannot be read, else nil. It starts and types
// nothing.
func (m *Manager) ReadWork(ctx context.Context, ws []WorkSession) error {
	return m.readWork(ctx, ws, nil, "")
}

// readWork reads ws, and own first when set, as gate says: a session
// listed twice (one registry, one row id) is read once, and one the
// operator's word cleared only as the conversation to resume.
func (m *Manager) readWork(_ context.Context, ws []WorkSession, own *store.Session, resume string) error {
	var reads []sessionRead
	var where []string
	listed := map[string]bool{}
	add := func(s store.Session, formers []string, unread error, registry string) {
		reads = append(reads, sessionRead{s: s, formers: formers, unread: unread})
		where = append(where, registry)
		listed[registry+"\x00"+strconv.FormatInt(s.ID, 10)] = true
	}
	if own != nil {
		formers, err := m.formerConversations(*own)
		add(*own, formers, err, "")
	}
	for _, w := range ws {
		switch {
		case listed[w.Registry+"\x00"+strconv.FormatInt(w.Session.ID, 10)]:
			continue // read already (own: first)
		case w.Cleared && (resume == "" || store.Deref(w.Session.SessionID) != resume):
			continue // the clear stands
		}
		if w.Registry != "" {
			add(w.Session, w.Formers, nil, w.Registry)
			continue
		}
		formers, err := m.formerConversations(w.Session)
		add(w.Session, formers, err, "")
	}
	at, te, found, err := m.readSessions(reads, false)
	switch {
	case found:
		s := reads[at].s
		return &RefusedError{Session: s.ID, Role: s.Role, End: te, Registry: where[at]}
	case err != nil:
		return fmt.Errorf("%w (%w); nothing typed or started, the next read reads it again", ErrRefusalUnknown, err)
	}
	return nil
}

// codexWork is the gate for a start or a text of kind on the work of row
// prID: a kind other than Codex reads nothing.
func (m *Manager) codexWork(ctx context.Context, kind string, prID int64, own *store.Session, resume string) error {
	if kind != KindCodex {
		return nil
	}
	return m.gate(ctx, prID, own, resume)
}
