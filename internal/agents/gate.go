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
// refusal, and the gate reads the row as another daemon's: foreignKind; a
// reader may name rows of the Manager's own registry so too, as the review
// daemon's names its rows of a linked PR: RefusedError.Own). Cleared marks
// a session the operator's word put out of the reads (`magnum codex-flag
// clear` after it started): the gate reads it only as the conversation a
// start resumes, which that word never reopens.
// Unread is why the session cannot be read (the other daemon's registry
// lacks a column its read needs, a value of it does not parse: the T6 fix-3
// review's P2-1): the gate takes it as a read that cannot tell, never
// clear, and reads the work's other sessions all the same, so a refusal
// one of them holds still refuses. Linked is the PR a stack links to the
// work whose row holds the session ("owner/name#7"; "" for a row of the
// work's own), which a refusal there names (RefusedError.Where).
type WorkSession struct {
	Session  store.Session
	Formers  []string
	Registry string
	Cleared  bool
	Unread   error
	Linked   string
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

// ForeignSessions are the sessions ss of another daemon's registry, named
// registry, as the gate reads them (store.Foreign.Sessions: its registry
// read only over mode=ro, whatever its schema): those that may be Codex
// sessions (agent kind codex, or none recorded), each with its former
// conversations and why it cannot be read, if it cannot.
func ForeignSessions(registry string, ss []store.ForeignSession) []WorkSession {
	var out []WorkSession
	for _, fs := range ss {
		if k := store.Deref(fs.Session.AgentKind); k != KindCodex && k != "" {
			continue
		}
		out = append(out, WorkSession{Session: fs.Session, Formers: fs.Formers, Registry: registry, Unread: fs.Unread})
	}
	return out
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
// operator's word cleared unless it is the conversation to resume or the
// session typed into (own's row), in one
// batch that lists each Codex home's day folders once (readSessions). It
// returns a *RefusedError naming the first session that holds a refusal,
// an error of ErrRefusalUnknown when no reader is set, the reader fails or
// a session cannot be read, else nil.
func (m *Manager) gate(ctx context.Context, prID int64, own *store.Session, resume string) error {
	if err := ctx.Err(); err != nil {
		return ctxEnded(err)
	}
	if m.d.Refusals == nil {
		return fmt.Errorf("%w: %w; nothing typed or started", ErrRefusalUnknown, errNoReader)
	}
	ws, err := m.d.Refusals(ctx, prID)
	switch {
	case ctx.Err() != nil:
		return ctxEnded(ctx.Err())
	case err != nil:
		return fmt.Errorf("%w: the work's Codex sessions cannot be read (%w); nothing typed or started, the next read reads them again",
			ErrRefusalUnknown, err)
	}
	return m.readWork(ctx, ws, own, resume)
}

// ctxEnded is the gate's answer on a context a push or a stop ended
// (err): the context's error, never a read that cannot tell (the T6 fix-3
// review's P3-4), whose words send you to take Codex off the work.
func ctxEnded(err error) error {
	return fmt.Errorf("the work's Codex sessions are not read: %w; nothing typed or started", err)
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
// listed twice (one registry, one row id, one conversation) is read once,
// and one the operator's word cleared only as the conversation to resume.
// A caller's copy of its own row (own) older than a move of the session's
// conversation is read with the registry's row, whose conversation is the
// current one (the T6 fix-3 review's P3-3), whatever the clear's mark on
// that row: the session typed into is read as own is, and a clear never
// reopens a conversation to a text (the T6 fix-4 review's P3-4). A context
// a push or a stop ended reads nothing (ctxEnded).
func (m *Manager) readWork(ctx context.Context, ws []WorkSession, own *store.Session, resume string) error {
	if err := ctx.Err(); err != nil {
		return ctxEnded(err)
	}
	var reads []sessionRead
	var where, linked []string
	listed := map[string]bool{}
	key := func(registry string, s store.Session) string {
		return registry + "\x00" + strconv.FormatInt(s.ID, 10) + "\x00" + store.Deref(s.SessionID)
	}
	add := func(rd sessionRead, registry, link string) {
		reads = append(reads, rd)
		where = append(where, registry)
		linked = append(linked, link)
		listed[key(registry, rd.s)] = true
	}
	if own != nil {
		formers, err := m.formerConversations(*own)
		add(sessionRead{s: *own, formers: formers, unread: err}, "", "")
	}
	typedInto := func(w WorkSession) bool { return own != nil && w.Registry == "" && w.Session.ID == own.ID }
	for _, w := range ws {
		switch {
		case listed[key(w.Registry, w.Session)]:
			continue // read already (own: first)
		case w.Cleared && (resume == "" || store.Deref(w.Session.SessionID) != resume) && !typedInto(w):
			continue // the clear stands
		}
		if w.Registry != "" {
			add(sessionRead{s: w.Session, formers: w.Formers, rowUnread: w.Unread, foreign: true}, w.Registry, w.Linked)
			continue
		}
		formers, err := m.formerConversations(w.Session)
		add(sessionRead{s: w.Session, formers: formers, unread: err, rowUnread: w.Unread}, "", w.Linked)
	}
	at, te, found, err := m.readSessions(reads, false)
	switch {
	case found:
		s := reads[at].s
		return &RefusedError{Session: s.ID, Role: s.Role, End: te, Registry: where[at], Linked: linked[at]}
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
