package alertspool

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root writes into a directory whatever its mode")
	}
}

// readOnlySpool is a spool whose directory exists with mode 0555: every
// write and heartbeat fails, each try naming a new temporary file.
func readOnlySpool(t *testing.T) (*Spool, string) {
	t.Helper()
	skipAsRoot(t)
	s, dir := testSpool(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	return s, dir
}

// unprunable leaves in dir an old record that no prune can remove (a
// directory with a file in it, at a record's name), as a record of another
// user in a shared folder would be, and returns the path of its file.
func unprunable(t *testing.T, dir string) string {
	t.Helper()
	old := filepath.Join(dir, "1-factory-kind_paused.json")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(old, "held")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

func testLog() (*slog.Logger, *bytes.Buffer) {
	var b bytes.Buffer
	return slog.New(slog.NewTextHandler(&b, nil)), &b
}

// A record whose prune failed is in place: Write says so with ErrNotPruned,
// which tells it apart from a write that left nothing.
func TestAFailedPruneLeavesTheRecordInPlaceAndSaysSo(t *testing.T) {
	s, dir := testSpool(t)
	unprunable(t, dir)
	err := s.Write(Record{At: at, Kind: PanesDown})
	if !errors.Is(err, ErrNotPruned) {
		t.Fatalf("Write = %v, want ErrNotPruned", err)
	}
	if got := records(t, dir); len(got) != 2 || got[1] != fmt.Sprintf("%d-review-panes_down.json", at.UnixNano()) {
		t.Fatalf("records %v, want the old one and the new record", got)
	}
}

// A write that left no record is never ErrNotPruned.
func TestAFailedWriteIsNotAFailedPrune(t *testing.T) {
	s, _ := readOnlySpool(t)
	err := s.Write(Record{At: at, Kind: PanesDown})
	if err == nil || errors.Is(err, ErrNotPruned) {
		t.Fatalf("Write into a read-only spool = %v, want an error that is not ErrNotPruned", err)
	}
}

// A write tried again on each tick that keeps failing is warned once, not
// once per try, though each try names a new temporary file; once it works
// again that is said once; a failure of another kind is warned again.
// Before, the warning was keyed on the error's text, so it came on every
// tick: 2,880 lines a day at a 30 s tick.
func TestFailingWarnsOnceForAWriteThatKeepsFailing(t *testing.T) {
	s, dir := readOnlySpool(t)
	log, out := testLog()
	var f Failing
	for tick := range uint64(4) {
		if !f.Log(log, s.Beat(at, tick), "heartbeat not written", "heartbeat written again") {
			t.Fatalf("tick %d: the beat into a read-only spool did not fail", tick)
		}
	}
	if n := strings.Count(out.String(), "heartbeat not written"); n != 1 {
		t.Fatalf("%d warnings in 4 failed tries, want 1:\n%s", n, out)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for tick := range uint64(2) {
		if f.Log(log, s.Beat(at, tick), "heartbeat not written", "heartbeat written again") {
			t.Fatal("the beat failed in a writable spool")
		}
	}
	if n := strings.Count(out.String(), "heartbeat written again"); n != 1 {
		t.Fatalf("%d lines of the recovery, want 1:\n%s", n, out)
	}
	perm := &fs.PathError{Op: "openat", Path: ".a.tmp-1", Err: syscall.EACCES}
	space := &fs.PathError{Op: "write", Path: ".a.tmp-2", Err: syscall.ENOSPC}
	for _, err := range []error{perm, &fs.PathError{Op: "openat", Path: ".a.tmp-3", Err: syscall.EACCES}, space,
		&fs.PathError{Op: "write", Path: ".a.tmp-4", Err: syscall.ENOSPC}, fmt.Errorf("wrapped: %w", space)} {
		f.Log(log, err, "heartbeat not written", "heartbeat written again")
	}
	if n := strings.Count(out.String(), "heartbeat not written"); n != 3 {
		t.Fatalf("%d warnings, want 3: the first run, then EACCES, then ENOSPC:\n%s", n, out)
	}
}

// WriteLogged returns only the write's own error: a record whose prune
// failed is in place, so it is no error, and the failed prune is warned
// once for every writer of the spool, not at each record, and its end
// once.
func TestWriteLoggedWarnsAFailedPruneOnce(t *testing.T) {
	s, dir := testSpool(t)
	held := unprunable(t, dir)
	log, out := testLog()
	other, otherOut := testLog() // a second writer of the same spool: the factory's runtime beside its engine
	for i := range 3 {
		if err := s.WriteLogged(log, Record{At: at.Add(-1), Kind: PanesDown}); err != nil {
			t.Fatalf("write %d: %v, want nil: the record is in place", i, err)
		}
		if err := s.WriteLogged(other, Record{At: at, Kind: PanesUp}); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if got := len(records(t, dir)); got != 7 {
		t.Fatalf("%d records, want 7: the old one and the 6 written", got)
	}
	warned := out.String() + otherOut.String()
	if n := strings.Count(warned, "alert spool: old records not pruned"); n != 1 {
		t.Fatalf("%d warnings of the prune, want 1:\n%s", n, warned)
	}
	if err := os.Remove(held); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.WriteLogged(log, Record{At: at, Kind: PanesUp}); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(out.String(), "alert spool: old records pruned again"); n != 1 {
		t.Fatalf("%d lines of the prune's recovery, want 1:\n%s", n, out)
	}
	var off *Spool
	if err := off.WriteLogged(log, Record{At: at, Kind: PanesUp}); err != nil {
		t.Fatalf("an unset spool: %v", err)
	}
}

// WriteLogged returns a failed write's error, and does not take it for a
// prune's.
func TestWriteLoggedReturnsAFailedWrite(t *testing.T) {
	s, _ := readOnlySpool(t)
	log, out := testLog()
	if err := s.WriteLogged(log, Record{At: at, Kind: PanesDown}); err == nil || errors.Is(err, ErrNotPruned) {
		t.Fatalf("WriteLogged into a read-only spool = %v, want the write's error", err)
	}
	if strings.Contains(out.String(), "pruned") {
		t.Fatalf("a failed write was logged as a prune:\n%s", out)
	}
}
