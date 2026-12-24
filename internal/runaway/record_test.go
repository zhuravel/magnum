package runaway

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTheRecordFileKeepsTheNewestRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "runaway.jsonl")
	if rs, err := ReadSince(path, time.Time{}); err != nil || rs != nil {
		t.Fatalf("a missing file: %v, %v; want none", rs, err)
	}
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for i := range keepRecords + 5 {
		if err := putRecord(path, Record{At: at.Add(time.Duration(i) * time.Minute), Kind: KindStopped, PGID: i}); err != nil {
			t.Fatal(err)
		}
	}
	rs, err := ReadSince(path, time.Time{})
	if err != nil || len(rs) != keepRecords || rs[0].PGID != 5 || rs[len(rs)-1].PGID != keepRecords+4 {
		t.Fatalf("%d records, %v; want the newest %d", len(rs), err, keepRecords)
	}
	if rs, _ = ReadSince(path, at.Add((keepRecords+3)*time.Minute)); len(rs) != 2 {
		t.Fatalf("%d records since the last two, want 2", len(rs))
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v; want 0600", fi.Mode(), err)
	}
	if err := os.WriteFile(path, []byte("garbage\n{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rs, err := ReadSince(path, time.Time{}); err != nil || rs != nil {
		t.Fatalf("lines that are no records: %v, %v; want none", rs, err)
	}
}

// A later try to stop the same group takes the place of the try before it,
// and of no other record.
func TestALaterTryReplacesTheRecordOfTheOneBefore(t *testing.T) {
	path, at := filepath.Join(t.TempDir(), "runaway.jsonl"), time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for _, r := range []Record{{PGID: 5, Tries: 1}, {PGID: 6, Tries: 1}, {PGID: 5}, {PGID: 5, Tries: 2}, {PGID: 5, Tries: 3}} {
		r.At, r.Kind = at, KindKept
		if err := putRecord(path, r); err != nil {
			t.Fatal(err)
		}
	}
	rs, err := ReadSince(path, time.Time{})
	if err != nil || len(rs) != 3 || rs[0].PGID != 6 || rs[1].Tries != 0 || rs[2].Tries != 3 {
		t.Fatalf("records %+v, %v; want group 6's, 5's without a try, and 5's third", rs, err)
	}
}
