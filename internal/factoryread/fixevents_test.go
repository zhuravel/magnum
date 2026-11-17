package factoryread

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/scrub"
)

// fixEventRow is an event of the factory's audit log, its id given, with
// text as the factory writes it (the work's key in front).
func fixEventRow(id int, kind, text string) string {
	return `INSERT INTO events (id, at, kind, phase, text) VALUES (` + strconv.Itoa(id) + `, '2026-11-16T09:0` + strconv.Itoa(id%10) +
		`:00Z', '` + kind + `', 'info', '` + strings.ReplaceAll(text, "'", "''") + `')`
}

// `magnum fix --wait` follows the factory's loop of a PR it fixes by the
// work's events: the newest event's id is the cursor read before the
// request goes out (LastEvent), and each poll reads the work's events after
// it (FixEventsAfter), oldest first, with the work's key cut off, at most
// FixEventsMax of them. An event of another PR (another number, or a
// number that only starts the same, #50 beside #5), of the same PR in
// another repository, or whose text names the PR elsewhere than in front is
// not the work's; neither is one at or before the cursor.
func TestFixEventsAfterReadTheWorksEventsAfterTheCursor(t *testing.T) {
	ctx := context.Background()
	l := loopsLayout(t,
		fixEventRow(1, "fix.queued", "example/shop#5: a fix of magnum's review at c3c3c3c is queued (cycle 1 of 3)"),
		fixEventRow(2, "fix.waits", "example/shop#5: the fix waits for a free loop: 2 of [factory] fix_max_active = 2 are at work"),
		fixEventRow(3, "fix.done", "example/shop#50: the fix loop ends clean after 1 fix cycle: the re-review of a1a1a1a found nothing"),
		fixEventRow(4, "fix.done", "example/other#5: the fix loop ends clean after 1 fix cycle: the re-review of a1a1a1a found nothing"),
		fixEventRow(5, "alert", "merged the parent of example/shop#5: …"),
		fixEventRow(6, "fix.done", "example/shop#5: the fix loop ends clean after 2 fix cycles: the re-review of b2b2b2b found nothing"),
	)
	last, err := LastEvent(ctx, l)
	if err != nil || last != 6 {
		t.Fatalf("LastEvent = %d, %v; want 6", last, err)
	}
	pr := PR{Repo: "example/shop", Number: 5}
	got, err := FixEventsAfter(ctx, l, pr, 1)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, ev := range got {
		ids = append(ids, ev.ID)
	}
	if !slices.Equal(ids, []int64{2, 6}) {
		t.Fatalf("events after 1 = %v, want 2 and 6 (the work's own, after the cursor)", ids)
	}
	if ev := got[1]; ev.Kind != "fix.done" || ev.Text != "the fix loop ends clean after 2 fix cycles: the re-review of b2b2b2b found nothing" ||
		ev.At.IsZero() {
		t.Errorf("the end = %+v, want its kind, its time and its words without the key", ev)
	}
	if got, err := FixEventsAfter(ctx, l, pr, 6); err != nil || len(got) != 0 {
		t.Errorf("after the newest: %+v, %v; want none", got, err)
	}

	many := make([]string, 0, FixEventsMax+5)
	for i := 1; i <= FixEventsMax+5; i++ {
		many = append(many, fixEventRow(i, "fix.waits", "example/shop#5: the fix waits"))
	}
	ml := loopsLayout(t, many...)
	first, err := FixEventsAfter(ctx, ml, pr, 0)
	if err != nil || len(first) != FixEventsMax || first[len(first)-1].ID != FixEventsMax {
		t.Fatalf("the first read: %d events, %v; want the oldest %d", len(first), err, FixEventsMax)
	}
	if rest, err := FixEventsAfter(ctx, ml, pr, first[len(first)-1].ID); err != nil || len(rest) != 5 {
		t.Fatalf("the read after it: %d events, %v; want the 5 left", len(rest), err)
	}
}

// The factory writes every event's words through its scrub (scrub.Text, its
// Engine.event), whose host pass rewrites a dotted name under a top-level
// domain: the work key of a repository named like a host (example/shop.io)
// is stored "example/<host>#5: ". FixEventsAfter reads that work's events
// by its key as the scrub writes it too, and cuts that key from their words;
// a work whose key the scrub leaves alone (example/shop) is still read by
// its plain key, and neither work reads the other's events.
func TestFixEventsAfterReadsTheEventsOfARepositoryNamedLikeAHost(t *testing.T) {
	ctx := context.Background()
	stored := scrub.Text("example/shop.io#5: the fix loop ends clean after 1 fix cycle: the re-review of b2b2b2b found nothing")
	if !strings.HasPrefix(stored, "example/<host>#5: ") {
		t.Fatalf("the scrub wrote %q: the test proves nothing", stored)
	}
	l := loopsLayout(t,
		fixEventRow(1, "fix.waits", scrub.Text("example/shop.io#5: the fix waits for a free loop")),
		fixEventRow(2, "fix.done", "example/shop#5: the fix loop ends clean after 2 fix cycles: the re-review of a1a1a1a found nothing"),
		fixEventRow(3, "fix.done", stored),
	)
	for _, tc := range []struct {
		repo  string
		ids   []int64
		words string // the newest event's words, the key cut
	}{
		{repo: "example/shop.io", ids: []int64{1, 3}, words: "the fix loop ends clean after 1 fix cycle: the re-review of b2b2b2b found nothing"},
		{repo: "example/shop", ids: []int64{2}, words: "the fix loop ends clean after 2 fix cycles: the re-review of a1a1a1a found nothing"},
	} {
		got, err := FixEventsAfter(ctx, l, PR{Repo: tc.repo, Number: 5}, 0)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, ev := range got {
			ids = append(ids, ev.ID)
		}
		if !slices.Equal(ids, tc.ids) {
			t.Fatalf("%s#5 read events %v, want %v", tc.repo, ids, tc.ids)
		}
		if ev := got[len(got)-1]; ev.Text != tc.words {
			t.Errorf("%s#5's end reads %q, want %q", tc.repo, ev.Text, tc.words)
		}
	}
}

// The reads of the work's events open the registry read only: no registry
// is made where none is, they read none, and a registry they read is left
// as it was, its WAL too.
func TestFixEventsAfterWritesNothing(t *testing.T) {
	ctx := context.Background()
	missing := paths.Layout{Home: t.TempDir()}
	if last, err := LastEvent(ctx, missing); err != nil || last != 0 {
		t.Errorf("LastEvent with no registry = %d, %v; want 0", last, err)
	}
	if got, err := FixEventsAfter(ctx, missing, PR{"example/shop", 5}, 0); err != nil || len(got) != 0 {
		t.Errorf("FixEventsAfter with no registry = %+v, %v; want none", got, err)
	}
	if _, err := os.Stat(missing.FactoryDB()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a read created the registry: %v", err)
	}
	l := loopsLayout(t, fixEventRow(1, "fix.waits", "example/shop#5: the fix waits"))
	read := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return b
	}
	db, wal := read(l.FactoryDB()), read(l.FactoryDB()+"-wal")
	if len(wal) == 0 {
		t.Fatal("the fixture has no WAL: the test proves nothing")
	}
	for range 3 {
		if _, err := LastEvent(ctx, l); err != nil {
			t.Fatal(err)
		}
		if got, err := FixEventsAfter(ctx, l, PR{"example/shop", 5}, 0); err != nil || len(got) != 1 {
			t.Fatalf("FixEventsAfter = %+v, %v", got, err)
		}
	}
	if !bytes.Equal(read(l.FactoryDB()), db) || !bytes.Equal(read(l.FactoryDB()+"-wal"), wal) {
		t.Error("the reads changed the registry or its WAL")
	}
}
