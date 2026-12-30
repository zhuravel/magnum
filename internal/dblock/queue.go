package dblock

// The queue of a lock's waiters. The flock alone gives a freed lock to
// whoever tries first, so a role with six waiting commands got six chances
// where another had one, and an older command waited behind newer ones. Each
// waiter keeps a ticket in the lock's queue folder and tries the lock only
// at its turn: the role whose last turn is the longest ago goes next, and
// the commands of one role keep the order they came in. The flock stays
// what protects the databases; the queue only orders the tries, so one that
// cannot be written or read stops nobody.

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/zhuravel/magnum/internal/fsx"
)

const (
	// ticketExt ends a ticket's name; a ticket not published yet, and the
	// file of the turns, end otherwise.
	ticketExt = ".ticket"
	turnsFile = "turns.json"
	// ticketBeat is how often a waiter marks its ticket as alive.
	ticketBeat = time.Second
	// ticketStale is how long a ticket without a new mark still counts: one
	// that is older is passed over, since its process is stopped (ctrl+z, a
	// frozen group), holds its ticket and cannot try.
	ticketStale = 10 * time.Second
	// turnsKept is how many roles' last turns are remembered.
	turnsKept = 32
	// roleClip bounds a role's name in a ticket's name.
	roleClip = 80
	// leftoverAge is the age from which a file that is no ticket, not the
	// turns and nobody's is what a waiter killed while it came left.
	leftoverAge = time.Minute
)

// queueDir is the queue's folder of the lock file at path.
func queueDir(path string) string { return path + ".queue" }

// ticketRole is role as a ticket names it: escaped, so any name is one file
// name, and a long one cut with its hash behind it, so no two roles share
// one. Callers without a role are one role, "".
func ticketRole(role string) string {
	esc := url.QueryEscape(role)
	if len(esc) <= roleClip {
		return esc
	}
	sum := sha256.Sum256([]byte(role))
	return esc[:roleClip] + "~" + hex.EncodeToString(sum[:8])
}

// clock is the machine's monotonic clock, which its processes share: what the
// queue orders and ages the waiters by, since nobody sets it back. It stands
// while the machine sleeps, so no waiter is old when it wakes, and starts
// again with the machine, which leaves no waiter.
func clock() time.Duration {
	var ts unix.Timespec
	if err := unix.ClockGettime(uptimeClock, &ts); err != nil {
		return 0 // no order but the names', and no waiter ages
	}
	return time.Duration(ts.Nano())
}

// ticketName is the name of the ticket of a waiter of role that came at at
// (clock): <nanoseconds>-<role>.ticket.
func ticketName(at time.Duration, role string) string {
	return strconv.FormatInt(int64(at), 10) + "-" + ticketRole(role) + ticketExt
}

// readTicketName reads when the waiter of the ticket name came and its role.
func readTicketName(name string) (at time.Duration, role string, ok bool) {
	name, ok = strings.CutSuffix(name, ticketExt)
	if !ok {
		return 0, "", false
	}
	nanos, role, ok := strings.Cut(name, "-")
	if !ok {
		return 0, "", false
	}
	n, err := strconv.ParseInt(nanos, 10, 64)
	return time.Duration(n), role, err == nil
}

// ticket is a waiter's place in the queue. Its file is locked (flock) while
// the waiter lives, so the ticket of a killed one is known as dead at once,
// and holds the waiter's last mark (clock).
type ticket struct {
	dir, name string
	f         *os.File
	marked    time.Duration
}

// mark writes at into the ticket, always as many bytes, so no reader sees a
// part of it.
func (t *ticket) mark(at time.Duration) {
	_, _ = t.f.WriteAt(fmt.Appendf(nil, "%020d", int64(at)), 0)
	t.marked = at
}

// join puts a waiter of role into the queue of the lock at path; nil when
// the queue cannot be written, and the waiter then goes without one. The
// ticket is locked before its name is one of a ticket, so no other waiter
// takes a new one for a dead one's.
func join(path, role string) *ticket {
	dir := queueDir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil
	}
	f, err := os.CreateTemp(dir, "new-*")
	if err != nil {
		return nil
	}
	defer os.Remove(f.Name()) // the ticket is another name of the file
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		// Link, not Rename: it never replaces the ticket of a waiter of the
		// same role that came in the same nanosecond, and this one then comes
		// right behind it.
		now := clock()
		for i := range 100 {
			t := &ticket{dir: dir, name: ticketName(now+time.Duration(i), role), f: f}
			t.mark(now)
			if err = os.Link(f.Name(), filepath.Join(dir, t.name)); err == nil {
				return t
			}
			if !errors.Is(err, fs.ErrExist) {
				break
			}
		}
	}
	_ = f.Close()
	return nil
}

// leave takes the ticket out of the queue. A nil ticket is a no-op.
func (t *ticket) leave() {
	if t == nil {
		return
	}
	_ = os.Remove(filepath.Join(t.dir, t.name))
	_ = t.f.Close()
}

// myTurn reports whether no live waiter goes before t, and marks t as alive.
// It removes the dead tickets it finds before its own. A nil ticket, or a
// queue that cannot be read, always has its turn.
func (t *ticket) myTurn() bool {
	if t == nil {
		return true
	}
	if now := clock(); now-t.marked >= ticketBeat {
		t.mark(now)
	}
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return true
	}
	type place struct {
		name string
		turn int64
		at   time.Duration
	}
	turns := readTurns(t.dir)
	var line []place
	for _, e := range entries {
		if at, role, ok := readTicketName(e.Name()); ok {
			line = append(line, place{name: e.Name(), turn: turns[role], at: at})
		}
	}
	slices.SortFunc(line, func(a, b place) int {
		return cmp.Or(cmp.Compare(a.turn, b.turn), cmp.Compare(a.at, b.at), cmp.Compare(a.name, b.name))
	})
	for _, p := range line {
		if p.name == t.name {
			return true
		}
		if t.waits(p.name) {
			return false
		}
	}
	return true // its own ticket is gone: somebody emptied the folder
}

// beforeTry runs between a waiter's look at the queue and its try of the
// lock; the tests replace it.
var beforeTry = func() {}

// try takes the lock on f at t's turn: nil when it has it, EWOULDBLOCK when
// it is not t's turn or another process holds the lock. With the lock in
// hand it looks at the queue again: a process that was paused after its
// first look acts on an old order, and another command of its role may have
// had the turn meanwhile. Only the holder records turns, so the second look
// is right, and a lock taken out of turn goes back.
func (t *ticket) try(f *os.File) error {
	if !t.myTurn() {
		return syscall.EWOULDBLOCK
	}
	beforeTry()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	if !t.myTurn() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return syscall.EWOULDBLOCK
	}
	return nil
}

// waits reports whether the ticket name before t's is that of a waiter that
// lives and tries, and removes a dead one's.
func (t *ticket) waits(name string) bool {
	path := filepath.Join(t.dir, name)
	if !owned(path) {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false // it left just now
	}
	marked, err := strconv.ParseInt(string(b), 10, 64)
	return err == nil && clock()-time.Duration(marked) < ticketStale
}

// owned reports whether the waiter that made the file at path lives, which
// holds its lock, and removes the file of one that is gone. It asks for a
// shared lock: a network drive gives no exclusive one to a reader, and two
// that ask at once do not take each other for the owner. A file it cannot
// ask about is nobody's, and stays.
func owned(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if err == nil {
		_ = os.Remove(path)
	}
	return errors.Is(err, syscall.EWOULDBLOCK)
}

// readTurns is each role's last turn (the role as a ticket names it), by the
// number of the turn, which only grows; none when the file is missing or
// unreadable.
func readTurns(dir string) map[string]int64 {
	var turns map[string]int64
	if b, err := os.ReadFile(filepath.Join(dir, turnsFile)); err != nil || json.Unmarshal(b, &turns) != nil {
		return nil
	}
	return turns
}

// tookTurn records that t's waiter has its turn now, and removes what killed
// waiters left: their tickets, which nobody else looks at behind the last
// live one, and the files of those killed while they came. The holder of the
// lock alone calls it, so one process writes the turns at a time.
func (t *ticket) tookTurn() {
	if t == nil {
		return
	}
	_, role, _ := readTicketName(t.name)
	turns, last := map[string]int64{}, int64(0)
	for r, n := range readTurns(t.dir) {
		turns[r], last = n, max(last, n)
	}
	turns[role] = last + 1
	roles := slices.SortedFunc(maps.Keys(turns), func(a, b string) int { return cmp.Compare(turns[b], turns[a]) })
	for _, r := range roles[min(len(roles), turnsKept):] {
		delete(turns, r)
	}
	if b, err := json.Marshal(turns); err == nil {
		_ = fsx.WriteFileAtomic(filepath.Join(t.dir, turnsFile), b, 0o600)
	}
	entries, _ := os.ReadDir(t.dir)
	for _, e := range entries {
		switch path := filepath.Join(t.dir, e.Name()); {
		case e.Name() == turnsFile || e.Name() == t.name:
		case strings.HasSuffix(e.Name(), ticketExt):
			owned(path)
		default:
			// One that comes now has made its file and may not have locked it.
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) >= leftoverAge {
				owned(path)
			}
		}
	}
}
