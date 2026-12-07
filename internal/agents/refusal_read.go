package agents

// The read of a Codex session's cybersecurity refusals (SessionRefusal):
// Codex never goes on with content it refused (DECISIONS "A refused helper
// agent ends the round"), so TurnEnd reads them before a turn's own end,
// and every text magnum types into a Codex session reads them first
// (refusedText). That is a read per send and per observe pass of an idle
// session, so it is incremental: a rollout only grows, and each read takes
// only what each rollout gained since the last one, from the end of the
// last whole line it read, a line at a time (never a whole rollout in
// memory); and each rollout is found once, where a glob of every day
// folder of the Codex home per helper per read took about a second on a
// long session. A read lists the day folders at most once. A helper whose
// rollout is not found yet is looked for at every read but an observe
// pass's read of an idle session (IdleRefusal), which looks for it again
// only past rolloutListAge: a read before a text, a start or a renewal,
// and a turn's end, never miss a helper Codex wrote since the last read.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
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
	// refusalKeep caps the rollouts and threads the read keeps state for;
	// past it all of it is dropped, and the next reads begin anew.
	refusalKeep = 4096
	// rolloutReadBuf is the buffer of a rollout's streamed read: a line
	// longer than it is held whole, the rollout never.
	rolloutReadBuf = 64 << 10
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
	// listings counts the listings of a Codex home's day folders, one at
	// most per read however many threads it looks for (dayFolders).
	listings int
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
// not written yet hides no later one's, and is looked for again at the
// next read. found is false for a session of another kind or without an
// id. A rollout not found or not read is logged once and holds none.
func (m *Manager) SessionRefusal(s store.Session) (te TurnError, found bool) {
	return m.sessionRefusal(s, false)
}

// IdleRefusal is SessionRefusal for an observe pass's read of an idle
// session, which no text follows: a helper none of whose rollouts was found
// is looked for again only past rolloutListAge, not at each pass.
func (m *Manager) IdleRefusal(s store.Session) (te TurnError, found bool) {
	return m.sessionRefusal(s, true)
}

// sessionRefusal is SessionRefusal, or IdleRefusal when idle.
func (m *Manager) sessionRefusal(s store.Session, idle bool) (te TurnError, found bool) {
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
	days := &dayFolders{home: home}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		for _, path := range m.refusals.rollouts(m, s, days, t.id, t.parent == "", idle) {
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
// kept, looked for again when one is gone, past rolloutListAge for a
// session's own thread (own: another rollout of it), and at every read for
// a thread none was found of (Codex writes the session's own at its first
// turn, a helper's once it starts), but an idle read's (IdleRefusal), which
// looks again for a helper none was found of only past rolloutListAge. A
// look finds them in the listing of home's day folders that days makes
// once per read.
func (r *refusalReads) rollouts(m *Manager, s store.Session, days *dayFolders, id string, own, idle bool) []string {
	key := days.home + "\x00" + id
	now := m.now()
	r.mu.Lock()
	l := r.lists[key]
	r.mu.Unlock()
	if l != nil {
		fresh := now.Sub(l.at) < rolloutListAge
		switch {
		case len(l.paths) == 0 && !own && fresh && idle:
			return nil // a helper none was found of: an idle read looks for it again past rolloutListAge
		case len(l.paths) > 0 && (!own || fresh) && allThere(l.paths):
			return l.paths
		}
	}
	paths, err := days.find(r, id)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.globs++
	if err == nil && len(paths) == 0 {
		err = fmt.Errorf("no rollout of thread %s under %s", id, filepath.Join(days.home, "sessions"))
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
// folders. A day folder that cannot be listed (a file, or one gone since)
// holds none, as for a glob.
func rolloutFiles(home string) ([]string, error) {
	dirs, err := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if name := e.Name(); strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, ".jsonl") {
				out = append(out, filepath.Join(dir, name))
			}
		}
	}
	return out, nil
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
// says how many bytes it read. It streams the rollout line by line, so it
// holds one line at a time, never the whole rollout: sc.off moves past
// each whole line, and the guard is the last bytes before it. A last line
// without its newline yet is read only when it is whole JSON already, and
// read again with what follows it: sc.off stays before it. An orphan's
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
	var long []byte // a line longer than the buffer, gathered
	for {
		chunk, err := br.ReadSlice('\n')
		n += int64(len(chunk))
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long, chunk...)
			continue
		}
		line := chunk // valid until the next read: sc.line and keepGuard keep none of it
		if len(long) > 0 {
			long = append(long, chunk...)
			line = long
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
		more := sc.line(line, parent)
		sc.off += int64(len(line))
		sc.keepGuard(line)
		if !more {
			return n, nil // an orphan: nothing of parent's follows
		}
		long = long[:0]
	}
}

// keepGuard keeps the last refusalGuard bytes read before sc.off, line
// the last whole line read.
func (sc *rolloutScan) keepGuard(line []byte) {
	if len(line) >= refusalGuard {
		sc.guard = append(sc.guard[:0], line[len(line)-refusalGuard:]...)
		return
	}
	sc.guard = append(sc.guard, line...)
	if over := len(sc.guard) - refusalGuard; over > 0 {
		sc.guard = append(sc.guard[:0], sc.guard[over:]...)
	}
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
