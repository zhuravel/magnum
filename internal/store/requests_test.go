package store

import (
	"context"
	"slices"
	"testing"
)

// The factory screen reads every pending request and the newest n by id
// in one bounded read: a pending one older than the newest n is kept, a
// pending one among them comes once, the kinds skipped are in neither
// part, and the list is oldest first.
func TestRecentRequestsKeepEveryPendingOne(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	enqueue := func(kind string) int64 {
		t.Helper()
		id, err := st.EnqueueRequest(ctx, kind, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := enqueue("staging_deploy") // pending, older than the newest 5
	skipped := enqueue("focus")      // pending, of a kind left out
	var ids []int64
	for range 8 {
		id := enqueue("review")
		if err := st.CompleteRequest(ctx, id, RequestDone, "ok"); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	newest := enqueue("fix") // pending, and among the newest
	enqueue("focus")         // left out of the newest too
	got, err := st.RecentRequests(ctx, 5, "focus")
	if err != nil {
		t.Fatal(err)
	}
	var gotIDs []int64
	for _, q := range got {
		gotIDs = append(gotIDs, q.ID)
	}
	want := append([]int64{old}, append(slices.Clone(ids[4:]), newest)...)
	if !slices.Equal(gotIDs, want) {
		t.Fatalf("RecentRequests(5) = %v, want %v (the old pending one, the newest 5 not skipped, oldest first; not %d)", gotIDs, want, skipped)
	}
	if got[0].State != RequestPending || got[0].Kind != "staging_deploy" || got[len(got)-1].State != RequestPending {
		t.Errorf("the pending ones read %+v and %+v", got[0], got[len(got)-1])
	}
	if none, err := st.RecentRequests(ctx, 0); err != nil || len(none) != 4 {
		t.Errorf("RecentRequests(0) = %+v, %v; want the 4 pending ones alone, none skipped", none, err)
	}
}
