package store

import (
	"context"
	"testing"
	"time"
)

// A review of magnum's posted at the head whose run stored no result (its
// judge ended its turn without the result file, 2026-12-09) is named by
// its run: only the head's last posted run counts, so one with a result
// after it, a run of another head and a run that posted nothing name none.
func TestPostedNoResultNamesTheHeadsLastPostedRunWithoutAResult(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	pr := mustPR(t, st, repo.ID, 7, PRReviewed)
	want := func(head, run string) {
		t.Helper()
		got, err := st.PostedNoResult(ctx, pr.ID, head)
		if err != nil || got != run {
			t.Errorf("PostedNoResult(%s) = %q, %v; want %q", head, got, err, run)
		}
	}
	withResult := func(r Run) {
		t.Helper()
		if err := st.UpdateRun(ctx, r.ID, func(u *RunUpdate) { u.Set("result_json", `{"status":"posted"}`) }); err != nil {
			t.Fatal(err)
		}
	}
	withResult(roundRun(t, st, pr.ID, 1, RoleJudge, "h1", 100, 0))
	want("h1", "")
	roundRun(t, st, pr.ID, 2, RoleJudge, "h1", 0, time.Hour) // a run that posted nothing
	want("h1", "")
	bare := roundRun(t, st, pr.ID, 3, RoleJudge, "h1", 101, 2*time.Hour)
	want("h1", bare.ID)
	want("h2", "")
	withResult(roundRun(t, st, pr.ID, 4, RoleJudge, "h1", 102, 3*time.Hour)) // the forced re-review stored its result
	want("h1", "")
}
