package agents

// The read of a Codex session's cybersecurity refusals (SessionRefusal):
// Codex never goes on with content it refused (DECISIONS "A refused helper
// agent ends the round"), so TurnEnd reads them before a turn's own end,
// and every text magnum types into a Codex session reads them first
// (refusedText). That is a read per send and per observe pass of an idle
// session, so it is incremental: a rollout only grows, and each read takes
// only what each rollout gained since the last one, from the end of the
// last whole line it read; and each rollout is found once, where a glob of
// every day folder of the Codex home per helper per read took about a
// second on a long session.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

const (
	// rolloutListAge is how long the found rollouts of a session's own
	// thread are kept before they are looked for again (another rollout of
	// the thread); a helper's, and those of a thread none was found for,
	// are looked for again only when one is gone (or none was there).
	rolloutListAge = 5 * time.Minute
	// refusalGuard is how many bytes before where a rollout's last read
	// stopped tell, when they are other ones, that it was written anew.
	refusalGuard = 256
	// refusalKeep caps the rollouts and threads the read keeps state for;
	// past it all of it is dropped, and the next reads begin anew.
	refusalKeep = 4096
)

// ErrCodexRefused is the error of a text magnum did not type into a Codex
// session because Codex refused content in it (a *RefusedError).
var ErrCodexRefused = errors.New("codex refused content in the session")

// RefusedError is the error of a text magnum did not type into Codex
// session Session of role Role: Codex recorded the cybersecurity refusal
// End anywhere in the session (SessionRefusal), and Codex never goes on
// with content it refused. Nothing was typed. errors.Is(err,
// ErrCodexRefused) holds.
type RefusedError struct {
	Session int64
	Role    string
	End     TurnError
}

func (e *RefusedError) Error() string {
	who := "the session"
	if e.End.Helper != "" {
		who = "helper agent " + e.End.Helper
	}
	return fmt.Sprintf("%s: Codex refused content in %s (%s), nothing typed", e.Role, who, e.End.Info)
}

func (e *RefusedError) Unwrap() error { return ErrCodexRefused }

// refusalReads is the state of the incremental refusal read; its counters
// are the tests' measure of what the reads cost.
type refusalReads struct {
	mu     sync.Mutex
	scans  map[string]*rolloutScan // by path and parent (scanKey)
	lists  map[string]*rolloutList // by Codex home and thread id
	warned map[string]bool         // what was logged once
	bytes  int64                   // bytes read from rollouts
	globs  int                     // looks for a thread's rollouts
}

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
}

// rolloutList is the rollouts found of one thread.
type rolloutList struct {
	paths []string
	at    time.Time
}

func scanKey(path, parent string) string { return path + "\x00" + parent }

// SessionRefusal is the cybersecurity refusal (cyber_policy) Codex recorded
// anywhere in Codex session s, with no time bound: in the session's own
// rollouts, else in that of a helper agent it started or messaged (Helper
// naming the helper), or a helper of a helper, to any depth, each read as
// a helper of its own parent: a helper's rollout whose first line does not
// name its parent holds none of the session's. A helper whose rollout is
// not written yet hides no later one's. found is false for a session of
// another kind or without an id. A rollout not found or not read is logged
// once and holds none.
func (m *Manager) SessionRefusal(s store.Session) (te TurnError, found bool) {
	sid := store.Deref(s.SessionID)
	if m.sessionKind(s) != KindCodex || !rolloutID(sid) {
		return TurnError{}, false
	}
	home := m.codexHome(s)
	if home == "" {
		return TurnError{}, false
	}
	type thread struct{ id, parent string }
	queue := []thread{{id: sid}}
	// seen is by thread and parent: a helper another helper messaged
	// first is read as its own parent's too.
	seen := map[thread]bool{{id: sid}: true}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		for _, path := range m.refusals.rollouts(m, s, home, t.id, t.parent == "") {
			sc := m.refusals.scan(path, t.parent)
			te, found, helpers := m.readRefusals(s, sc, path, t.parent)
			if found {
				if t.parent != "" {
					te.Helper = t.id
				}
				return te, true
			}
			for _, h := range helpers {
				if next := (thread{id: h, parent: t.id}); !seen[next] {
					seen[next] = true
					queue = append(queue, next)
				}
			}
		}
	}
	return TurnError{}, false
}

// refusedText is the error of a text magnum is about to type into session
// s: a *RefusedError when Codex refused content in it (SessionRefusal),
// else nil.
func (m *Manager) refusedText(s store.Session) error {
	te, found := m.SessionRefusal(s)
	if !found {
		return nil
	}
	return &RefusedError{Session: s.ID, Role: s.Role, End: te}
}

// rollouts are the rollout files of thread id under home: found once and
// kept, looked for again when one is gone, when none was found, or, for a
// session's own thread (own), past rolloutListAge.
func (r *refusalReads) rollouts(m *Manager, s store.Session, home, id string, own bool) []string {
	key := home + "\x00" + id
	now := m.now()
	r.mu.Lock()
	l := r.lists[key]
	r.mu.Unlock()
	if l != nil && len(l.paths) > 0 && (!own || now.Sub(l.at) < rolloutListAge) && allThere(l.paths) {
		return l.paths
	}
	paths, err := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+id+".jsonl"))
	r.mu.Lock()
	defer r.mu.Unlock()
	r.globs++
	if err == nil && len(paths) == 0 {
		err = fmt.Errorf("no rollout of thread %s under %s", id, filepath.Join(home, "sessions"))
	}
	if err != nil {
		r.warnOnce(m, "list\x00"+key, "agents: %s: read the Codex rollouts for a refusal: %v", s.Role, err)
	}
	if r.lists == nil || len(r.lists) >= refusalKeep {
		r.lists = map[string]*rolloutList{}
	}
	r.lists[key] = &rolloutList{paths: paths, at: now}
	return paths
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
	if sc := r.scans[key]; sc != nil {
		return sc
	}
	if r.scans == nil || len(r.scans) >= refusalKeep {
		r.scans = map[string]*rolloutScan{}
	}
	sc := &rolloutScan{}
	r.scans[key] = sc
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
// stops at its first line).
func (m *Manager) readRefusals(s store.Session, sc *rolloutScan, path, parent string) (TurnError, bool, []string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	n, err := sc.read(path, parent)
	m.refusals.mu.Lock()
	m.refusals.bytes += n
	if err != nil {
		m.refusals.warnOnce(m, "read\x00"+scanKey(path, parent), "agents: %s: read the Codex rollout %s for a refusal: %v",
			s.Role, filepath.Base(path), err)
	}
	m.refusals.mu.Unlock()
	return sc.te, sc.found, slices.Clone(sc.helpers)
}

// read reads the rollout at path from sc.off on, from its start when it
// was written anew (shorter than sc.off, or other bytes before it), and
// says how many bytes it read. A last line without its newline yet is
// read only when it is whole JSON already, and read again with what
// follows it: sc.off stays before it.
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
	buf, err := io.ReadAll(f)
	n := int64(len(buf))
	if err != nil {
		return n, err
	}
	whole := bytes.LastIndexByte(buf, '\n') + 1
	for line := range bytes.Lines(buf[:whole]) {
		if !sc.line(line, parent) {
			break
		}
	}
	if !sc.orphan && whole < len(buf) && json.Valid(buf[whole:]) {
		sc.line(buf[whole:], parent)
	}
	if whole > 0 {
		sc.off += int64(whole)
		sc.guard = slices.Clone(buf[max(0, whole-refusalGuard):whole])
	}
	return n, nil
}

// reset forgets what sc read.
func (sc *rolloutScan) reset() {
	sc.off, sc.guard, sc.checked, sc.orphan, sc.found, sc.te, sc.helpers = 0, nil, false, false, false, TurnError{}, nil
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
	if !bytes.Contains(line, []byte(CodexCyberPolicy)) && !bytes.Contains(line, []byte(`"SubAgentActivity"`)) {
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
