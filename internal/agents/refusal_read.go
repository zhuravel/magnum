package agents

// The read of a Codex session's cybersecurity refusals (SessionRefusal):
// Codex never goes on with content it refused (DECISIONS "A refused helper
// agent ends the round"), so TurnEnd reads them before a turn's own end,
// and the gate (gate.go) reads every Codex session of a work before a
// Codex session of it starts or gets a text. Those are many reads per send
// and per observe pass of an idle session, so they are incremental: a
// rollout only grows, and each read takes only what each rollout gained
// since the last one, from the end of the last whole line it read, a line
// at a time (never a whole rollout in memory); and each rollout is found
// once, where a glob of every day folder of the Codex home per helper per
// read took about a second on a long session. A read, the gate's of many
// sessions too, lists the day folders of a Codex home at most once. What a
// read looks for again (rollouts): a helper none of whose rollouts was
// found, at every read but an observe pass's read of an idle session
// (IdleRefusal), which looks for it again only past rolloutListAge, so a
// read before a text, a start or a renewal, and a turn's end, never miss a
// helper Codex wrote since the last read; a live session's own thread, at
// every read while none of its rollouts was found, else past
// rolloutListAge (another rollout of it); the own thread of a session
// whose agent is gone (closed, parked, lost), and a conversation a session
// ran before its agent moved to another, never again once a read looked
// for them as such, but a former none of whose rollouts was found, past
// rolloutListAge (the T6 fix-2 review's P3-4). A read that cannot tell is
// never clear (the T6 fix-1 review's P3-4): a rollout that cannot be
// opened or read, a folder of the Codex home that cannot be listed, and a
// line longer than the read holds that may hold a refusal or a helper make
// it unknown (an error), and the text waits (ErrRefusalUnknown). A
// session's reads keep the conversations it ran before its agent moved to
// another (formerConversations; P3-5).

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

const (
	// rolloutListAge is how long the found rollouts of a session's own
	// thread are kept before they are looked for again (another rollout of
	// the thread), and how long an idle read (IdleRefusal) waits before it
	// looks again for a helper none was found of; a helper's found
	// rollouts are looked for again only when one is gone.
	rolloutListAge = 5 * time.Minute
	// refusalGuard is how many bytes before where a rollout's last read
	// stopped tell, when they are other ones, that it was written anew.
	refusalGuard = 256
	// refusalKeep caps the rollouts, threads and sessions the read keeps
	// state for (capped): past it the quarter used least lately is
	// dropped, and their next reads begin anew.
	refusalKeep = 4096
	// rolloutReadBuf is the buffer of a rollout's streamed read: a line
	// longer than it is held only when the read parses it (wholeLine), the
	// rollout never.
	rolloutReadBuf = 64 << 10
	// rolloutLineMax is the longest line the read holds to parse: a longer
	// one that may hold what the read parses (lineMarkers) is never held,
	// and makes the read unknown.
	rolloutLineMax = 16 << 20
	// markerSpan is how many bytes of a chunk's end a marker may span into
	// the next one: one less than the longest of lineMarkers.
	markerSpan = len(`"SubAgentActivity"`) - 1
)

// lineMarkers are the words a line the read parses holds: a refusal's
// (codex_error_info cyber_policy) and a helper agent's record
// (SubAgentActivity). A line with none is no record the read keeps.
var lineMarkers = [][]byte{[]byte(CodexCyberPolicy), []byte(`"SubAgentActivity"`)}

// hasMarker reports whether b holds one of lineMarkers.
func hasMarker(b []byte) bool {
	return slices.ContainsFunc(lineMarkers, func(mk []byte) bool { return bytes.Contains(b, mk) })
}

// ErrCodexRefused is the error of a text magnum did not type into a Codex
// session because Codex refused content in it (a *RefusedError).
var ErrCodexRefused = errors.New("codex refused content in the session")

// ErrRefusalUnknown is the error of a text magnum did not type into a
// Codex session because whether Codex refused content in it is unknown: a
// rollout of the session could not be read (SessionRefusal's error).
// Nothing was typed; the next text reads the session again.
var ErrRefusalUnknown = errors.New("whether codex refused content in the session is unknown")

// RefusedError is the error of a text magnum did not type into a Codex
// session, or of a Codex session it did not start, because Codex session
// Session of role Role, one of the same work (the gate, gate.go), holds
// the cybersecurity refusal End, recorded anywhere in it (SessionRefusal),
// and Codex never goes on with content it refused. Registry is the name
// the gate's reader gave the registry of that session's row
// (WorkSession.Registry), whose ids Session is one of: "" for a row the
// reader reads as the Manager's own, else a name, which can be that of the
// Manager's own registry read as another's (the review daemon's reader
// names its rows of a PR a stack links to the work RegistryReview, with
// Linked: the T9 review's P3-5). Linked is the PR a stack links to the
// work whose row it is ("" for a row of the work's own:
// WorkSession.Linked). Nothing was typed or started. errors.Is(err,
// ErrCodexRefused) holds.
type RefusedError struct {
	Session  int64
	Role     string
	End      TurnError
	Registry string
	Linked   string
}

func (e *RefusedError) Error() string {
	who := "the session"
	if e.End.Helper != "" {
		who = "helper agent " + e.End.Helper
	}
	if e.Registry != "" {
		who += " (session " + strconv.FormatInt(e.Session, 10) + " in " + e.Registry + ")"
	}
	role := e.Role
	if e.Linked != "" {
		role += " of " + e.Linked + ", which a stack links to the work"
	}
	return fmt.Sprintf("%s: Codex refused content in %s (%s), nothing typed", role, who, e.End.Info)
}

// Own reports whether the gate's reader read the refused session as a row
// of the Manager's own (Registry ""): a row of the work's own, one of the
// Manager's ids, whose runs its caller may name. It is false for a row of
// another daemon's registry, and for one of the Manager's own registry that
// the reader names as another's (Registry), whose Session is still one of
// the Manager's ids: the review daemon's reader names its rows of a linked
// PR that way since bridge T9, and a refusal there gets no run of the
// reviewed PR (the engine's prRefusalOf, the pipeline's restartRefused,
// where a role of the same name got the round's own run before; the T9
// review's P3-5).
func (e *RefusedError) Own() bool { return e.Registry == "" }

// Where names where the refused session is when it is not a row of the
// work's own (the T6 fix-5 review's P3-1), for the words after its role:
// the PR a stack links to the work ("of talkable/talkable#7, which a stack
// links to it"), else its registry and its id there ("(session 12 in the
// factory's agents store)"); "" for a row of the work's own in the
// Manager's registry.
func (e *RefusedError) Where() string {
	switch {
	case e.Linked != "":
		return "of " + e.Linked + ", which a stack links to it"
	case e.Registry != "":
		return "(session " + strconv.FormatInt(e.Session, 10) + " in " + e.Registry + ")"
	}
	return ""
}

func (e *RefusedError) Unwrap() error { return ErrCodexRefused }

// refusalReads is the state of the incremental refusal read; its counters
// are the tests' measure of what the reads cost.
type refusalReads struct {
	mu     sync.Mutex
	scans  capped[string, *rolloutScan] // by path and parent (scanKey)
	lists  capped[string, *rolloutList] // by Codex home and thread id
	warned map[string]bool              // what was logged once
	bytes  int64                        // bytes read from rollouts
	globs  int                          // looks for a thread's rollouts
	// listings counts the listings of a Codex home's day folders, one at
	// most per read however many threads it looks for (dayFolders).
	listings int
	// formers are the conversations each session ran before its agent
	// moved to the one its row names, as the registry holds them
	// (storedFormers).
	formers capped[int64, []string]
	// formerRace runs between keepFormer's read of a session's record of
	// former conversations and its write (the tests' seam; nil: nothing).
	formerRace func()
}

// capped is a map of at most refusalKeep entries (max, when set: the
// tests'), which drops the quarter of them used least lately when it is
// full and another comes (the T6 fix-3 review's P3-6: the gate reads every
// work of a Manager into one state, and a cap that dropped all of it made
// the next reads take every rollout again from its first byte). Its user
// holds the lock that guards it.
type capped[K comparable, V any] struct {
	m    map[K]*cappedEntry[V]
	tick uint64
	max  int
}

// cappedEntry is a value of a capped map and when it was last used.
type cappedEntry[V any] struct {
	v    V
	used uint64
}

// get is k's value, used now; false when there is none.
func (c *capped[K, V]) get(k K) (V, bool) {
	e := c.m[k]
	if e == nil {
		var zero V
		return zero, false
	}
	c.tick++
	e.used = c.tick
	return e.v, true
}

// put sets k's value, used now, first dropping the quarter used least
// lately when the map is full and k is not in it.
func (c *capped[K, V]) put(k K, v V) {
	if c.m == nil {
		c.m = map[K]*cappedEntry[V]{}
	}
	c.tick++
	if e := c.m[k]; e != nil {
		e.v, e.used = v, c.tick
		return
	}
	if limit := cmp.Or(c.max, refusalKeep); len(c.m) >= limit {
		c.drop(len(c.m) / 4)
	}
	c.m[k] = &cappedEntry[V]{v: v, used: c.tick}
}

// drop drops the n entries used least lately (at least one).
func (c *capped[K, V]) drop(n int) {
	used := make([]uint64, 0, len(c.m))
	for _, e := range c.m {
		used = append(used, e.used)
	}
	slices.Sort(used)
	cut := used[min(max(n, 1), len(used))-1]
	for k, e := range c.m {
		if e.used <= cut {
			delete(c.m, k)
		}
	}
}

// len is how many entries the map holds.
func (c *capped[K, V]) len() int { return len(c.m) }

// rolloutScan is how far the refusal read got in one rollout read as the
// rollout of a thread of parent ("" for a session's own).
type rolloutScan struct {
	mu sync.Mutex
	// off is past the last whole line read, guard the bytes before off
	// (at most refusalGuard), which a rollout written anew does not hold.
	off   int64
	guard []byte
	// checked is set once the first line, a helper's session_meta, was
	// read; orphan when it did not name parent, so the rollout holds
	// nothing of parent's.
	checked bool
	orphan  bool
	found   bool
	te      TurnError
	helpers []string // the helper agents the thread started or messaged, in order
	// unread is why the rollout's reads are unknown for good, until it is
	// written anew: a line over rolloutLineMax that may hold a refusal or a
	// helper (wholeLine).
	unread error
}

// rolloutList is the rollouts found of one thread, when, and whether a read
// looked for them as a thread Codex writes no new rollout of (final: the
// own thread of a session whose agent is gone, or a former conversation).
type rolloutList struct {
	paths []string
	at    time.Time
	final bool
}

// lookAs is what a thread a read looks for the rollouts of is to its
// session (rollouts).
type lookAs int

const (
	lookOwn    lookAs = iota // a live (or starting) session's own conversation
	lookGone                 // the own conversation of a session whose agent is gone: closed, parked, lost
	lookFormer               // a conversation the session ran before its agent moved to another
	lookHelper               // a helper agent's, of any depth
)

func scanKey(path, parent string) string { return path + "\x00" + parent }

// SessionRefusal is the cybersecurity refusal (cyber_policy) Codex recorded
// anywhere in Codex session s, with no time bound: in the session's own
// rollouts, else in that of a helper agent it started or messaged (Helper
// naming the helper), or a helper of a helper, to any depth, each read as
// a helper of its own parent: a helper's rollout whose first line does not
// name its parent holds none of the session's. A helper whose rollout is
// not written yet hides no later one's, and is looked for again at the
// next read. The conversations the session ran before its agent moved to
// another are read as its own (formerConversations). found is false for a
// session of another kind or without an id, and a rollout not found holds
// none. err is set, with found false, when the read cannot tell: a rollout
// that cannot be opened or read, a folder of the Codex home that cannot be
// listed, a line over rolloutLineMax that may hold a refusal or a helper,
// or the session's former conversations unread; each is logged once. A
// refusal found wins over any of them.
func (m *Manager) SessionRefusal(s store.Session) (te TurnError, found bool, err error) {
	return m.sessionRefusal(s, false)
}

// IdleRefusal is SessionRefusal for an observe pass's read of an idle
// session, which no text follows: a helper none of whose rollouts was found
// is looked for again only past rolloutListAge, not at each pass.
func (m *Manager) IdleRefusal(s store.Session) (te TurnError, found bool, err error) {
	return m.sessionRefusal(s, true)
}

// sessionRefusal is SessionRefusal, or IdleRefusal when idle.
func (m *Manager) sessionRefusal(s store.Session, idle bool) (te TurnError, found bool, err error) {
	formers, unread := m.formerConversations(s)
	_, te, found, err = m.readSessions([]sessionRead{{s: s, formers: formers, unread: unread}}, idle)
	return te, found, err
}

// sessionRead is a session a refusal read reads: its row, the
// conversations it ran before its agent moved to another (its former
// conversations), why those could not be read (unread), why the session
// cannot be read at all (rowUnread: WorkSession.Unread), and whether its
// row is another daemon's (foreign: its kind is read as foreignKind says).
type sessionRead struct {
	s         store.Session
	formers   []string
	unread    error
	rowUnread error
	foreign   bool
}

// readSessions reads sessions reads for a refusal, as SessionRefusal reads
// one, in order, listing the day folders of each Codex home at most once
// for all of them: the first refusal found, the index of the session
// that holds it (at), and with none found, why one of them cannot tell.
func (m *Manager) readSessions(reads []sessionRead, idle bool) (at int, te TurnError, found bool, err error) {
	days := map[string]*dayFolders{}
	var unread error
	for i, rd := range reads {
		te, found, err := m.readSession(rd, days, idle)
		if found {
			return i, te, true, nil
		}
		unread = cmp.Or(unread, err)
	}
	return -1, TurnError{}, false, unread
}

// readSession is readSessions of one session, days the listings of the
// Codex homes made so far.
func (m *Manager) readSession(rd sessionRead, days map[string]*dayFolders, idle bool) (te TurnError, found bool, err error) {
	if rd.rowUnread != nil {
		return TurnError{}, false, rd.rowUnread
	}
	s := rd.s
	sid := store.Deref(s.SessionID)
	kind := m.sessionKind(s)
	if rd.foreign {
		kind = foreignKind(s)
	}
	if kind != KindCodex || !rolloutID(sid) {
		return TurnError{}, false, nil
	}
	home := m.codexHome(s)
	if home == "" {
		return TurnError{}, false, nil
	}
	own := lookOwn
	if !isLive(s) {
		own = lookGone
	}
	type thread struct {
		id, parent string
		as         lookAs
	}
	queue := []thread{{id: sid, as: own}}
	for _, id := range rd.formers {
		if id != sid && rolloutID(id) {
			queue = append(queue, thread{id: id, as: lookFormer})
		}
	}
	unread := rd.unread
	// seen is by thread and parent: a helper another helper messaged
	// first is read as its own parent's too.
	type seenKey struct{ id, parent string }
	seen := map[seenKey]bool{}
	for _, t := range queue {
		seen[seenKey{t.id, t.parent}] = true
	}
	d := days[home]
	if d == nil {
		d = &dayFolders{home: home}
		days[home] = d
	}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		paths, err := m.refusals.rollouts(m, s, d, t.id, t.as, idle)
		unread = cmp.Or(unread, err)
		for _, path := range paths {
			sc := m.refusals.scan(path, t.parent)
			te, found, helpers, err := m.readRefusals(s, sc, path, t.parent)
			if found {
				if t.parent != "" {
					te.Helper = t.id
				}
				return te, true, nil
			}
			unread = cmp.Or(unread, err)
			for _, h := range helpers {
				if key := (seenKey{h, t.id}); !seen[key] {
					seen[key] = true
					queue = append(queue, thread{id: h, parent: t.id, as: lookHelper})
				}
			}
		}
	}
	return TurnError{}, false, unread
}

// foreignKind is the kind of a row of another daemon's registry as the
// gate reads it (the T6 fix-3 review's P3-5): the kind it records, else
// Codex when its conversation has a rollout id's form (a UUID, as a Codex
// thread's id is), else none: this Manager's roles say nothing of another
// daemon's rows, and a row of a registry older than the kind's record may
// be a Codex session of a role this daemon does not run.
func foreignKind(s store.Session) string {
	if k := store.Deref(s.AgentKind); k != "" {
		return k
	}
	if rolloutForm.MatchString(store.Deref(s.SessionID)) {
		return KindCodex
	}
	return ""
}

// rolloutForm is the form of a Codex thread's id, which its rollouts'
// names end with.
var rolloutForm = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// formerConversations are the conversations session s ran before its agent
// moved to the one its row names (keepFormer), as the registry holds them,
// kept in memory once read. A record that cannot be read is the error, and
// the next read reads it again.
func (m *Manager) formerConversations(s store.Session) ([]string, error) {
	r := &m.refusals
	r.mu.Lock()
	ids, ok := r.formers.get(s.ID)
	r.mu.Unlock()
	if ok || m.d.Store == nil {
		return ids, nil
	}
	ids, _, err := storedFormers(context.Background(), m.d.Store, s.ID)
	if err != nil {
		return nil, err
	}
	m.keptFormers(s.ID, ids, false)
	return ids, nil
}

// keptFormers keeps ids as session id's former conversations in memory; a
// read (moved false) leaves a record a keepFormer kept meanwhile.
func (m *Manager) keptFormers(id int64, ids []string, moved bool) {
	r := &m.refusals
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.formers.get(id); ok && !moved {
		return
	}
	r.formers.put(id, ids)
}

// storedFormers is st's record of the conversations session id ran before
// (store.KVSessionFormerConversations) and the record's raw value ("" and
// found false for none).
func storedFormers(ctx context.Context, st *store.Store, id int64) (ids []string, raw string, err error) {
	v, found, err := st.GetKV(ctx, store.KVSessionFormerConversations(id))
	if err == nil && found {
		err = json.Unmarshal([]byte(v), &ids)
	}
	if err != nil {
		return nil, "", fmt.Errorf("read the conversations session %d ran before: %w", id, err)
	}
	return ids, v, nil
}

// keepFormerTries bounds keepFormer's compare-and-set: another move of the
// same session that wrote the record between its read and its write.
const keepFormerTries = 5

// keepFormer records conversation from, which Codex session s ran until
// its agent moved to conversation to (a /clear or a /resume typed in its
// pane, or herdr's report of the pane's conversation), before the row's id
// moves: the reads of the session's refusals keep reading it (the T6 fix-1
// review's P3-5), so a refusal in it that no read saw yet still holds the
// session's next text. It reports whether the row's id may move: the
// record holds from (or there is nothing to record). The record is a
// compare-and-set of the registry's (store.AddKV, SetKVIf), so two moves of
// one session at once both stay in it (the T6 fix-2 review's P3-5). A
// record the registry does not take is logged, and the row keeps from
// (false): a move it does not record is a move not made, which the next
// observe pass or proof makes again (the T6 fix-2 review's P3-3).
func (m *Manager) keepFormer(ctx context.Context, s store.Session, from, to string) bool {
	if from == "" || from == to || m.sessionKind(s) != KindCodex || m.d.Store == nil {
		return true
	}
	err := errFormerRace
	for range keepFormerTries {
		var ids []string
		if ids, err = addFormer(ctx, m.d.Store, s.ID, from, m.refusals.formerRace); err == nil {
			m.keptFormers(s.ID, ids, true)
			return true
		}
		if !errors.Is(err, errFormerRace) {
			break
		}
	}
	m.logErr(ctx, err, "agents: %s (session %d): record conversation %s, which it ran before %s, for the reads of its Codex refusals: %v; "+
		"the row keeps %s until the move is recorded", s.Role, s.ID, from, to, err, from)
	return false
}

// errFormerUnrecorded is a move of a session's conversation keepFormer
// could not record: the row keeps its conversation.
var errFormerUnrecorded = errors.New("the conversation it ran before is not recorded for the reads of its Codex refusals, so the row keeps it")

// errFormerRace is addFormer's compare-and-set that another write of the
// record beat.
var errFormerRace = errors.New("another move of the session changed the record of its former conversations meanwhile")

// addFormer adds conversation from to session id's record of former
// conversations in st, compare-and-set (errFormerRace when another write
// beat it), and returns the record. between, when set, runs between the
// read of the record and its write (the tests' seam: another move then).
func addFormer(ctx context.Context, st *store.Store, id int64, from string, between func()) ([]string, error) {
	ids, raw, err := storedFormers(ctx, st, id)
	if err != nil || slices.Contains(ids, from) {
		return ids, err
	}
	if between != nil {
		between()
	}
	ids = append(ids, from)
	b, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	var done bool
	if raw == "" {
		done, err = st.AddKV(ctx, store.KVSessionFormerConversations(id), string(b))
	} else {
		done, err = st.SetKVIf(ctx, store.KVSessionFormerConversations(id), raw, string(b))
	}
	switch {
	case err != nil:
		return nil, err
	case !done:
		return nil, errFormerRace
	}
	return ids, nil
}

// rollouts are the rollout files of thread id under home, for a read of
// it as as says (lookAs): found once and kept, looked for again when one
// is gone; a helper's at every read while none was found (Codex writes a
// helper's once it starts), but an idle read's (IdleRefusal), which looks
// again only past rolloutListAge; a live session's own at every read while
// none was found (Codex writes it at the session's first turn), else past
// rolloutListAge (another rollout of it); the own thread of a session
// whose agent is gone, and a former conversation, never again once a read
// looked for them as such (final: Codex writes no new rollout of either),
// but a former none was found of, past rolloutListAge. A look finds them
// in the listing of home's day folders that days makes once per read; a
// listing that failed is the error, and nothing of it is kept, so the next
// read looks again.
func (r *refusalReads) rollouts(m *Manager, s store.Session, days *dayFolders, id string, as lookAs, idle bool) ([]string, error) {
	key := days.home + "\x00" + id
	now := m.now()
	r.mu.Lock()
	l, _ := r.lists.get(key)
	r.mu.Unlock()
	if l != nil && listStands(l, as, now.Sub(l.at) < rolloutListAge, idle) {
		return l.paths, nil
	}
	paths, err := days.find(r, id)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.globs++
	if err != nil {
		err = fmt.Errorf("list the Codex rollouts under %s: %w", filepath.Join(days.home, "sessions"), err)
		r.warnOnce(m, "list\x00"+key, "agents: %s: read the Codex rollouts for a refusal: %v", s.Role, err)
		return nil, err
	}
	if len(paths) == 0 {
		r.warnOnce(m, "list\x00"+key, "agents: %s: read the Codex rollouts for a refusal: no rollout of thread %s under %s",
			s.Role, id, filepath.Join(days.home, "sessions"))
	}
	r.lists.put(key, &rolloutList{paths: paths, at: now, final: as == lookGone || as == lookFormer})
	return paths, nil
}

// listStands reports whether l, the rollouts a look found of a thread,
// stand for a read of it as as with no new look (rollouts): fresh says l
// is younger than rolloutListAge, idle that the read is an observe pass's
// of an idle session. A list one of whose files is gone never does.
func listStands(l *rolloutList, as lookAs, fresh, idle bool) bool {
	found := len(l.paths) > 0
	if found && !allThere(l.paths) {
		return false
	}
	switch as {
	case lookHelper:
		return found || fresh && idle
	case lookGone:
		return l.final || found && fresh
	case lookFormer:
		return found && (l.final || fresh) || l.final && fresh
	default: // lookOwn
		return found && fresh
	}
}

// dayFolders lists the day folders of a Codex home (sessions/<y>/<m>/<d>)
// once per read (SessionRefusal), lazily, for every thread the read looks
// for: a glob per thread listed every day folder again.
type dayFolders struct {
	home   string
	listed bool
	files  []string // the rollout files of the day folders, in the glob's order
	err    error
}

// find is the rollout files of thread id (rollout-*-<id>.jsonl), as a glob
// of the day folders finds them.
func (d *dayFolders) find(r *refusalReads, id string) ([]string, error) {
	if !d.listed {
		d.listed = true
		d.files, d.err = rolloutFiles(d.home)
		r.mu.Lock()
		r.listings++
		r.mu.Unlock()
	}
	if d.err != nil {
		return nil, d.err
	}
	const prefix = "rollout-"
	suffix := "-" + id + ".jsonl"
	var out []string
	for _, p := range d.files {
		if name := filepath.Base(p); len(name) >= len(prefix)+len(suffix) && strings.HasSuffix(name, suffix) {
			out = append(out, p)
		}
	}
	return out, nil
}

// rolloutFiles are the rollout files (rollout-*.jsonl) of home's day
// folders (sessions/<y>/<m>/<d>). A folder that is not there (a file, or
// one gone since) holds none, as for a glob; any other that cannot be
// listed is the error: it may hold the rollout a read looks for.
func rolloutFiles(home string) ([]string, error) {
	dirs := []string{filepath.Join(home, "sessions")}
	for range 3 { // the years, the months, the days
		var next []string
		for _, dir := range dirs {
			entries, err := readFolder(dir)
			if err != nil {
				return nil, err
			}
			for _, e := range entries {
				next = append(next, filepath.Join(dir, e.Name()))
			}
		}
		dirs = next
	}
	var out []string
	for _, dir := range dirs {
		entries, err := readFolder(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if name := e.Name(); strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, ".jsonl") {
				out = append(out, filepath.Join(dir, name))
			}
		}
	}
	return out, nil
}

// readFolder is os.ReadDir of dir, nothing for a dir that is not there or
// is no folder (rolloutFiles).
func readFolder(dir string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if err == nil {
		return entries, nil
	}
	if fi, serr := os.Stat(dir); errors.Is(serr, fs.ErrNotExist) || serr == nil && !fi.IsDir() {
		return nil, nil
	}
	return nil, err
}

// allThere reports whether every file of paths is still there.
func allThere(paths []string) bool {
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			return false
		}
	}
	return true
}

// scan is the read state of the rollout at path read as one of parent's
// helpers ("" for a session's own).
func (r *refusalReads) scan(path, parent string) *rolloutScan {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := scanKey(path, parent)
	if sc, ok := r.scans.get(key); ok {
		return sc
	}
	sc := &rolloutScan{}
	r.scans.put(key, sc)
	return sc
}

// warnOnce logs one warning per key (under r.mu).
func (r *refusalReads) warnOnce(m *Manager, key, format string, args ...any) {
	if r.warned[key] {
		return
	}
	if r.warned == nil || len(r.warned) >= refusalKeep {
		r.warned = map[string]bool{}
	}
	r.warned[key] = true
	m.logAt(slog.LevelWarn, format, args...)
}

// readRefusals reads what the rollout at path gained since sc's last read
// into sc, and returns what sc holds then: the last refusal recorded in
// the rollout and the helpers it names (none of an orphan, whose read
// stops at its first line), and why the read cannot tell: this read's
// error, else the rollout's unknown line (sc.unread).
func (m *Manager) readRefusals(s store.Session, sc *rolloutScan, path, parent string) (TurnError, bool, []string, error) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	n, err := sc.read(path, parent)
	if err != nil {
		err = fmt.Errorf("read the Codex rollout %s: %w", filepath.Base(path), err)
	} else if sc.unread != nil {
		err = fmt.Errorf("the Codex rollout %s: %w", filepath.Base(path), sc.unread)
	}
	m.refusals.mu.Lock()
	m.refusals.bytes += n
	if err != nil {
		m.refusals.warnOnce(m, "read\x00"+scanKey(path, parent), "agents: %s: read the Codex rollout %s for a refusal: %v",
			s.Role, filepath.Base(path), err)
	}
	m.refusals.mu.Unlock()
	return sc.te, sc.found, slices.Clone(sc.helpers), err
}

// read reads the rollout at path from sc.off on, from its start when it
// was written anew (shorter than sc.off, or other bytes before it), and
// says how many bytes it read. It streams the rollout line by line, so it
// holds one line at a time, never the whole rollout, and a line longer
// than its buffer only when it must parse it (wholeLine): sc.off moves
// past each whole line, and the guard is the last bytes before it. A last
// line without its newline yet is read only when it is whole JSON already,
// and read again with what follows it: sc.off stays before it. An orphan's
// read stops at its first line.
func (sc *rolloutScan) read(path, parent string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if sc.off > 0 && !sc.guarded(f) {
		sc.reset() // written anew: read it whole
	}
	if sc.orphan || fi.Size() == sc.off {
		return 0, nil
	}
	if _, err := f.Seek(sc.off, io.SeekStart); err != nil {
		return 0, err
	}
	br := bufio.NewReaderSize(f, rolloutReadBuf)
	var n int64
	var long longLine // a line longer than the buffer
	for {
		chunk, err := br.ReadSlice('\n')
		n += int64(len(chunk))
		if errors.Is(err, bufio.ErrBufferFull) {
			long.add(chunk)
			continue
		}
		// chunk is valid until the next read: sc.line and keepGuard keep none of it
		line, size, end := chunk, int64(len(chunk)), chunk
		if long.size > 0 {
			long.add(chunk)
			size, end = long.size, long.end
			var lerr error
			if line, lerr = sc.wholeLine(f, &long, parent, errors.Is(err, io.EOF)); lerr != nil {
				return n, lerr
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			if !sc.orphan && len(line) > 0 && json.Valid(line) {
				sc.line(line, parent)
			}
			return n, nil
		case err != nil:
			return n, err
		}
		more := line == nil || sc.line(line, parent)
		sc.off += size
		sc.keepGuard(end)
		if !more {
			return n, nil // an orphan: nothing of parent's follows
		}
		long.reset()
	}
}

// longLine is a line longer than the streamed read's buffer, held in no
// part while the read takes it: its size, whether it holds a marker of
// what the read parses (lineMarkers; looked for across its chunks' seams
// too), and its last refusalGuard bytes, the guard after it.
type longLine struct {
	size   int64
	marked bool
	end    []byte
	seam   []byte
}

// add takes chunk, the line's next bytes.
func (l *longLine) add(chunk []byte) {
	l.seam = append(append(l.seam[:0], l.end[max(0, len(l.end)-markerSpan):]...), chunk[:min(len(chunk), markerSpan)]...)
	l.marked = l.marked || hasMarker(l.seam) || hasMarker(chunk)
	l.end = keepLast(l.end, chunk, refusalGuard)
	l.size += int64(len(chunk))
}

// reset makes l ready for the next line, keeping its buffers.
func (l *longLine) reset() {
	l.size, l.marked, l.end = 0, false, l.end[:0]
}

// keepLast appends b to dst and keeps the last n bytes.
func keepLast(dst, b []byte, n int) []byte {
	if len(b) >= n {
		return append(dst[:0], b[len(b)-n:]...)
	}
	dst = append(dst, b...)
	if over := len(dst) - n; over > 0 {
		dst = append(dst[:0], dst[over:]...)
	}
	return dst
}

// wholeLine is long, a line longer than the read's buffer that just ended
// at sc.off (unfinished: at the rollout's end, with no newline yet), as
// the read parses it: read again whole from f when it may hold what the
// read parses (a marker, or a helper's first line, which names its parent)
// and is no longer than rolloutLineMax; nil when the read has nothing to
// parse in it. One longer than rolloutLineMax that may hold what the read
// parses is never held: it makes the rollout's reads unknown (sc.unread,
// until the rollout is written anew; a helper's rollout is read on as
// parent's), and the read goes on past it; unfinished, it makes this read
// alone unknown (the error).
func (sc *rolloutScan) wholeLine(f *os.File, long *longLine, parent string, unfinished bool) ([]byte, error) {
	first := parent != "" && !sc.checked
	if !long.marked && !first {
		return nil, nil
	}
	if long.size > rolloutLineMax {
		why := fmt.Errorf("the line at byte %d is %d bytes long, over the %d the read holds, and may hold a refusal or a helper agent",
			sc.off, long.size, rolloutLineMax)
		if unfinished {
			return nil, why
		}
		sc.checked = true
		if sc.unread == nil {
			sc.unread = why
		}
		return nil, nil
	}
	buf := make([]byte, long.size)
	if _, err := f.ReadAt(buf, sc.off); err != nil {
		return nil, err
	}
	return buf, nil
}

// keepGuard keeps the last refusalGuard bytes read before sc.off, line
// the last whole line read (or its end).
func (sc *rolloutScan) keepGuard(line []byte) {
	sc.guard = keepLast(sc.guard, line, refusalGuard)
}

// reset forgets what sc read.
func (sc *rolloutScan) reset() {
	sc.off, sc.guard, sc.checked, sc.orphan, sc.found, sc.te, sc.helpers, sc.unread = 0, nil, false, false, false, TurnError{}, nil, nil
}

// guarded reports whether the rollout open in f still holds sc.guard right
// before sc.off (a rollout now shorter than sc.off does not).
func (sc *rolloutScan) guarded(f *os.File) bool {
	got := make([]byte, len(sc.guard))
	if _, err := f.ReadAt(got, sc.off-int64(len(sc.guard))); err != nil {
		return false
	}
	return bytes.Equal(got, sc.guard)
}

// line reads one line of the rollout into sc: with parent set, the first
// must be a session_meta naming parent (else the rollout is an orphan and
// the read stops: false); a refusal (refusalOf) and the helper agents a
// SubAgentActivity item names are kept.
func (sc *rolloutScan) line(line []byte, parent string) bool {
	if parent != "" && !sc.checked {
		var ev rolloutEvent
		if json.Unmarshal(line, &ev) != nil || ev.Type != "session_meta" || ev.Payload.ParentThreadID != parent {
			sc.orphan = true
			return false
		}
		sc.checked = true
		return true
	}
	if !hasMarker(line) {
		return true // most lines: no JSON decoding
	}
	var ev rolloutEvent
	if json.Unmarshal(line, &ev) != nil {
		return true
	}
	if te, ok := refusalOf(ev); ok {
		sc.te, sc.found = te, true
	}
	if it := ev.Payload.Item; ev.Payload.Type == "item_completed" && it != nil && it.Type == "SubAgentActivity" &&
		rolloutID(it.Thread) && !slices.Contains(sc.helpers, it.Thread) {
		sc.helpers = append(sc.helpers, it.Thread)
	}
	return true
}
