package dblock

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// waiters queues roles for the lock at path one after the other, each only
// once the one before it stands in the queue, and returns the channel that
// names them in the order they got the lock. Each holds it for hold.
func waiters(t *testing.T, path string, hold time.Duration, commands ...Holder) <-chan string {
	t.Helper()
	got := make(chan string, len(commands))
	for _, h := range commands {
		before := len(tickets(t, path))
		go func() {
			l, err := Acquire(context.Background(), path, h, 20*time.Second, nil)
			if err != nil {
				got <- "error of " + h.Command + ": " + err.Error()
				return
			}
			got <- h.Command
			time.Sleep(hold)
			l.Release()
		}()
		for deadline := time.Now().Add(10 * time.Second); len(tickets(t, path)) == before; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s never stood in the queue", h.Command)
			}
		}
	}
	return got
}

// tickets are the names of the tickets in the queue of the lock at path.
func tickets(t *testing.T, path string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(queueDir(path), "*"+ticketExt))
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func order(t *testing.T, got <-chan string, n int) []string {
	t.Helper()
	var names []string
	for range n {
		select {
		case name := <-got:
			names = append(names, name)
		case <-time.After(20 * time.Second):
			t.Fatalf("only %v got the lock", names)
		}
	}
	return names
}

// A reviewer that queued many spec runs held the lock with one of them; the
// judge came last, and waited behind all of them (a 13 second run waited
// for more than 5 minutes). The role that had its turn longest ago goes
// next, and the runs of one role keep their own order.
func TestARoleWithManyRunsLetsAnotherRoleInBetween(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db-locks", "review4.lock")
	held, err := Acquire(context.Background(), path, Holder{Role: "claude-review", Command: "r0", PID: 1}, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := waiters(t, path, 0,
		Holder{Role: "claude-review", Command: "r1", PID: 1}, Holder{Role: "claude-review", Command: "r2", PID: 1},
		Holder{Role: "claude-review", Command: "r3", PID: 1}, Holder{Role: "codex-judge", Command: "j1", PID: 2},
		Holder{Role: "codex-judge", Command: "j2", PID: 2}, Holder{Role: "claude-simplify", Command: "s1", PID: 3})
	held.Release()
	if names, want := order(t, got, 6), []string{"j1", "s1", "r1", "j2", "r2", "r3"}; !slices.Equal(names, want) {
		t.Errorf("the turns went %v, want %v", names, want)
	}
	if left := tickets(t, path); len(left) != 0 {
		t.Errorf("the queue still holds %v", left)
	}
}

// Without a role the waiters go in the order they came.
func TestWaitersWithoutARoleGoInTheirOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review4.lock")
	held, err := Acquire(context.Background(), path, Holder{Command: "c0", PID: 1}, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := waiters(t, path, 0, Holder{Command: "c1", PID: 2}, Holder{Command: "c2", PID: 3}, Holder{Command: "c3", PID: 4})
	held.Release()
	if names, want := order(t, got, 3), []string{"c1", "c2", "c3"}; !slices.Equal(names, want) {
		t.Errorf("the turns went %v, want %v", names, want)
	}
}

// A waiter that was killed leaves its ticket with no lock on it, and one
// that is stopped (ctrl+z, a frozen process group) keeps its lock and marks
// its ticket no more: neither keeps the others waiting, and what the dead
// ones left goes, behind the last waiter too.
func TestADeadOrStoppedWaiterBlocksNobody(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review4.lock")
	if err := os.MkdirAll(queueDir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Duration{1, clock() + time.Hour} {
		if err := os.WriteFile(filepath.Join(queueDir(path), ticketName(at, "judge")), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stopped := liveTicket(t, path, 2, clock()-2*ticketStale, "claude-simplify")
	l, err := Acquire(context.Background(), path, Holder{Role: "claude-review", PID: 3}, 2*time.Second, nil)
	if err != nil {
		t.Fatalf("behind a dead and a stopped waiter: %v", err)
	}
	l.Release()
	if left := tickets(t, path); !slices.Equal(left, []string{stopped.Name()}) {
		t.Errorf("the queue holds %v, want the stopped waiter's ticket alone", left)
	}
}

// A live waiter that came first and has its turn is not passed, though the
// lock is free: it takes it at its next look.
func TestAFreeLockWaitsForTheWaiterWhoseTurnItIs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review4.lock")
	liveTicket(t, path, 1, clock()+time.Hour, "judge") // a machine that stands still for 10 seconds here does not age it
	if l, err := Acquire(context.Background(), path, Holder{Role: "claude-review", PID: 3}, 3*poll, nil); err == nil {
		l.Release()
		t.Error("claude-review went before the judge, whose turn it is")
	}
	// A caller that does not wait stands in no queue: it takes a free lock.
	l, err := Acquire(context.Background(), path, Holder{Role: "claude-review", PID: 3}, 0, nil)
	if err != nil {
		t.Fatalf("one try at a free lock: %v", err)
	}
	l.Release()
}

// The queue only orders the turns: where it cannot be kept, the lock is
// taken without it.
func TestAQueueThatCannotBeWrittenStopsNobody(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review4.lock")
	if err := os.WriteFile(queueDir(path), []byte("a file, no folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := Acquire(context.Background(), path, Holder{Role: "judge", PID: 3}, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
}

// A waiter that was paused between its look at the queue and its try of the
// lock acts on an old order: with the lock in hand it looks again, and
// gives it back to the role whose turn it is by then.
func TestAWaiterLooksAgainOnceItHoldsTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review4.lock")
	if err := os.MkdirAll(queueDir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var judge *os.File
	beforeTry = func() {
		if judge != nil {
			return
		}
		// Meanwhile another command of claude-review had its turn, and the
		// judge came.
		if err := os.WriteFile(filepath.Join(queueDir(path), turnsFile), []byte(`{"claude-review":1}`), 0o600); err != nil {
			t.Error(err)
		}
		judge = liveTicket(t, path, clock(), clock()+time.Hour, "judge")
	}
	t.Cleanup(func() { beforeTry = func() {} })
	if l, err := Acquire(context.Background(), path, Holder{Role: "claude-review", PID: 3}, 3*poll, nil); err == nil {
		l.Release()
		t.Error("claude-review had two turns in a row while the judge waited")
	}
	if judge == nil {
		t.Fatal("claude-review never tried the lock")
	}
}

// The queue's times are the machine's own clock: after the time of day was
// set back, the files of the stopped waiters are of the future, and they
// still block nobody, not even a caller with a short wait.
func TestStoppedWaitersBlockNobodyAfterTheClockWasSetBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review4.lock")
	later := time.Now().Add(time.Hour)
	for i, role := range []string{"judge", "claude-simplify"} {
		stopped := liveTicket(t, path, time.Duration(i+1), clock()-2*ticketStale, role)
		if err := os.Chtimes(stopped.Name(), later, later); err != nil {
			t.Fatal(err)
		}
	}
	l, err := Acquire(context.Background(), path, Holder{Role: "claude-review", PID: 3}, 2*time.Second, nil)
	if err != nil {
		t.Fatalf("behind two stopped waiters: %v", err)
	}
	l.Release()
}

// Two waiters that look at a dead one's ticket in the same moment do not
// take each other for its owner.
func TestTheLookOfAnotherWaiterIsNoOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review4.lock")
	if err := os.MkdirAll(queueDir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	dead := filepath.Join(queueDir(path), ticketName(1, "judge"))
	if err := os.WriteFile(dead, fmt.Appendf(nil, "%d", clock()+time.Hour), 0o600); err != nil {
		t.Fatal(err)
	}
	other, err := os.Open(dead)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	l, err := Acquire(context.Background(), path, Holder{Role: "claude-review", PID: 3}, 2*time.Second, nil)
	if err != nil {
		t.Fatalf("behind a dead waiter another one looks at: %v", err)
	}
	l.Release()
	if left := tickets(t, path); len(left) != 0 {
		t.Errorf("the queue still holds %v", left)
	}
}

// Callers without a role are one role: a stream of new ones, each a process
// that never had a turn, does not go before a role that had one.
func TestCallersWithoutARoleShareTheirTurns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review4.lock")
	for _, h := range []Holder{{Role: "judge", PID: 1}, {PID: 2}} {
		l, err := Acquire(context.Background(), path, h, time.Second, nil)
		if err != nil {
			t.Fatal(err)
		}
		l.Release()
	}
	held, err := Acquire(context.Background(), path, Holder{PID: 3}, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := waiters(t, path, 0, Holder{Command: "c1", PID: 4}, Holder{Command: "c2", PID: 5}, Holder{Role: "judge", Command: "j1", PID: 1})
	held.Release()
	if names, want := order(t, got, 3), []string{"j1", "c1", "c2"}; !slices.Equal(names, want) {
		t.Errorf("the turns went %v, want %v", names, want)
	}
}

// What a waiter killed while it came leaves in the folder goes with the next
// turn, once it is old; the file of one that comes now stays, also when it
// was paused for long on its way.
func TestATurnSweepsWhatAKilledWaiterLeft(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review4.lock")
	if err := os.MkdirAll(queueDir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	left, fresh, paused := filepath.Join(queueDir(path), "new-1"), filepath.Join(queueDir(path), "new-2"), filepath.Join(queueDir(path), "new-3")
	for _, name := range []string{left, fresh, paused} {
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * leftoverAge)
	for _, name := range []string{left, paused} {
		if err := os.Chtimes(name, old, old); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Open(paused)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	l, err := Acquire(context.Background(), path, Holder{Role: "judge", PID: 1}, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
	names, _ := filepath.Glob(filepath.Join(queueDir(path), "*"))
	if want := []string{fresh, paused, filepath.Join(queueDir(path), turnsFile)}; !slices.Equal(names, want) {
		t.Errorf("the folder holds %v, want %v", names, want)
	}
}

// liveTicket is the ticket of a waiter of role that came at at, lives, never
// tries the lock and marked its ticket last at marked.
func liveTicket(t *testing.T, path string, at, marked time.Duration, role string) *os.File {
	t.Helper()
	if err := os.MkdirAll(queueDir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(queueDir(path), ticketName(at, role)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	(&ticket{f: f}).mark(marked)
	return f
}

// A role's name is an agent's word: it never leaves the queue's folder, and
// two long names that begin alike are two roles.
func TestATicketNamesAnyRoleInTheQueuesFolder(t *testing.T) {
	now := clock()
	long := strings.Repeat("x", 300)
	if ticketRole(long+"1") == ticketRole(long+"2") {
		t.Error("two long names are one role")
	}
	for _, role := range []string{"claude-review", "../../x", "a/b c", "", "ж", long} {
		name := ticketName(now, role)
		if filepath.Base(name) != name {
			t.Errorf("role %q: the ticket %q is a path", role, name)
		}
		if at, got, ok := readTicketName(name); !ok || got != ticketRole(role) || at != now {
			t.Errorf("role %q: the ticket %q reads %d %q %v", role, name, at, got, ok)
		}
	}
}
