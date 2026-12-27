package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// clicked is a request's payload of one click.
type clicked struct {
	Receipt string `json:"receipt"`
}

func (c clicked) RequestReceipt() string { return c.Receipt }

// waitingPR is an open PR in needs_attention of kind "failed", and the click
// for a review its button offers.
func waitingPR(t *testing.T, st *Store, receipt string) (PR, ReviewTake) {
	t.Helper()
	ctx := context.Background()
	repo := mustRepo(t, st)
	pr := mustPR(t, st, repo.ID, 7, PRNeedsAttention)
	raise(t, st, repo, pr)
	since, err := st.AttentionRaisedAt(ctx, pr.ID)
	if err != nil || since.IsZero() {
		t.Fatalf("raised at %v, %v", since, err)
	}
	return pr, ReviewTake{Click: Click{Receipt: receipt, PRID: pr.ID, Head: pr.HeadSHA, Attention: "failed", AttentionSince: since, Result: "queued"},
		MaxAge: 30 * time.Minute, AttentionKey: "attention", To: PRQueued, Set: func(u *PRUpdate) { u.Set("forced", true) }}
}

func raise(t *testing.T, st *Store, repo Repo, pr PR) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.AppendEvent(ctx, Event{Level: "warn", Subject: new("pr:" + repo.FullName() + "#7"), Kind: EventPRNeedsAttention, Message: "failed: x"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, "attention", "failed"); err != nil {
		t.Fatal(err)
	}
}

func wantOver(t *testing.T, err error, why string) {
	t.Helper()
	over, ok := errors.AsType[OfferOverError](err)
	if !ok || over.Why != why || !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want the offer over: %s", err, why)
	}
}

// One click is one request, whatever became of it, and a request of
// anything else has no receipt.
func TestOneClickIsOneRequest(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	first, err := st.EnqueueRequest(ctx, "review", clicked{"r1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteRequest(ctx, first, RequestFailed, "no"); err != nil {
		t.Fatal(err)
	}
	again, err := st.EnqueueRequest(ctx, "release", clicked{"r1"})
	if err != nil || again != first {
		t.Fatalf("the same receipt = request %d, %v; want %d", again, err, first)
	}
	if req, _ := st.RequestByID(ctx, first); req.Receipt != "r1" || req.Kind != "review" || req.State != RequestFailed {
		t.Fatalf("request = %+v", req)
	}
	a, _ := st.EnqueueRequest(ctx, "kick", nil)
	b, err := st.EnqueueRequest(ctx, "kick", clicked{})
	if err != nil || a == b {
		t.Fatalf("requests without a receipt = %d and %d, %v; want two", a, b, err)
	}
}

func TestAReviewClickIsTakenOnce(t *testing.T) {
	st, clk := newStore(t)
	ctx := context.Background()
	pr, take := waitingPR(t, st, "r1")
	c, first, err := st.TakeReviewClick(ctx, take)
	if err != nil || !first || c.Result != "queued" {
		t.Fatalf("take = %+v, %v, %v", c, first, err)
	}
	if cur, _ := st.PRByID(ctx, pr.ID); cur.State != PRQueued || !cur.Forced {
		t.Fatalf("PR = %s forced %v", cur.State, cur.Forced)
	}
	// The same receipt gets its first result and does nothing, whatever the
	// PR did since and however late it is.
	if err := st.TransitionPR(ctx, pr.ID, nil, PRNeedsAttention, func(u *PRUpdate) { u.Set("forced", false) }); err != nil {
		t.Fatal(err)
	}
	clk.Set(t0.Add(48 * time.Hour))
	take.Click.Result = "queued again"
	c, first, err = st.TakeReviewClick(ctx, take)
	if err != nil || first || c.Result != "queued" || !c.At.Equal(t0) {
		t.Fatalf("the same receipt = %+v, %v, %v", c, first, err)
	}
	if cur, _ := st.PRByID(ctx, pr.ID); cur.State != PRNeedsAttention || cur.Forced {
		t.Fatalf("the same receipt moved the PR: %s forced %v", cur.State, cur.Forced)
	}
	// The receipt of another offer is refused.
	take.Click.Head = "other"
	if _, _, err := st.TakeReviewClick(ctx, take); !errors.Is(err, ErrReceiptUsed) {
		t.Fatalf("a receipt of another offer: %v", err)
	}
	if open, ok, err := st.OpenReviewClick(ctx, pr.ID); err != nil || !ok || open.Receipt != "r1" {
		t.Fatalf("open = %+v, %v, %v", open, ok, err)
	}
	if err := st.EndClick(ctx, "r1", NewerCommit); err != nil {
		t.Fatal(err)
	}
	if err := st.EndClick(ctx, "r1", "later"); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := st.ClickByReceipt(ctx, "r1"); c.Outcome != NewerCommit || c.EndedAt == nil {
		t.Fatalf("ended = %+v", c)
	}
}

func TestAReviewClickIsForItsHeadAndItsAttention(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, st *Store, clk *clock, pr PR, take *ReviewTake)
		why    string
	}{
		"a new head": {func(t *testing.T, st *Store, _ *clock, pr PR, _ *ReviewTake) {
			t.Helper()
			if err := st.UpdatePR(context.Background(), pr.ID, func(u *PRUpdate) { u.Set("head_sha", "new") }); err != nil {
				t.Fatal(err)
			}
		}, NewerCommit},
		"another state": {func(t *testing.T, st *Store, _ *clock, pr PR, _ *ReviewTake) {
			t.Helper()
			if err := st.TransitionPR(context.Background(), pr.ID, nil, PRReviewed, nil); err != nil {
				t.Fatal(err)
			}
		}, "the PR does not need your attention any more"},
		"merged": {func(t *testing.T, st *Store, _ *clock, pr PR, _ *ReviewTake) {
			t.Helper()
			if err := st.UpdatePR(context.Background(), pr.ID, func(u *PRUpdate) { u.Set("gh_state", GHMerged) }); err != nil {
				t.Fatal(err)
			}
		}, "the PR is not open any more"},
		"a later attention": {func(t *testing.T, st *Store, clk *clock, pr PR, _ *ReviewTake) {
			t.Helper()
			clk.Set(t0.Add(time.Minute))
			repo, _ := st.RepoByID(context.Background(), pr.RepoID)
			raise(t, st, repo, pr)
		}, "the PR needs your attention again since, so this button is of an earlier time"},
		"another kind": {func(t *testing.T, st *Store, _ *clock, _ PR, take *ReviewTake) {
			t.Helper()
			take.Click.Attention = "overloaded"
		}, "the PR needs your attention again since, so this button is of an earlier time"},
	} {
		t.Run(name, func(t *testing.T) {
			st, clk := newStore(t)
			pr, take := waitingPR(t, st, "r1")
			tc.change(t, st, clk, pr, &take)
			before, _ := st.PRByID(context.Background(), pr.ID)
			_, _, err := st.TakeReviewClick(context.Background(), take)
			wantOver(t, err, tc.why)
			if cur, _ := st.PRByID(context.Background(), pr.ID); cur.State != before.State || cur.Forced {
				t.Fatalf("a refused click moved the PR to %s, forced %v", cur.State, cur.Forced)
			}
			if _, ok, _ := st.ClickByReceipt(context.Background(), "r1"); ok {
				t.Fatal("a refused click is recorded as taken")
			}
		})
	}
}

func TestAClickWhoseRequestIsTooOldIsNotTaken(t *testing.T) {
	st, clk := newStore(t)
	ctx := context.Background()
	_, take := waitingPR(t, st, "r1")
	if _, err := st.EnqueueRequest(ctx, "review", clicked{"r1"}); err != nil {
		t.Fatal(err)
	}
	clk.Set(t0.Add(31 * time.Minute))
	if _, _, err := st.TakeReviewClick(ctx, take); !errors.Is(err, ErrClickExpired) {
		t.Fatalf("err = %v, want ErrClickExpired", err)
	}
}

// heldSlot is a held pool slot of a reviewed PR and the click for its
// release.
func heldSlot(t *testing.T, st *Store, receipt string) (Slot, PR, ReleaseTake) {
	t.Helper()
	ctx := context.Background()
	repo := mustRepo(t, st)
	pr := mustPR(t, st, repo.ID, 7, PRReviewed)
	sl := mustSlot(t, st, "review2", SlotFree)
	a, err := st.AssignSlot(ctx, pr.ID, sl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.TransitionSlot(ctx, sl.ID, []string{SlotClaimed}, SlotHeld, nil); err != nil {
		t.Fatal(err)
	}
	return sl, pr, ReleaseTake{Click: Click{Receipt: receipt, PRID: pr.ID, SlotID: sl.ID, AssignmentID: a.ID}, Steps: "slot:review2:release"}
}

func TestAReleaseClickIsTakenOnceAndEndsWithTheRelease(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	sl, pr, take := heldSlot(t, st, "r1")
	step := "reset"
	if _, err := st.AppendEvent(ctx, Event{Subject: &take.Steps, Kind: KindStep, Step: &step, Phase: new(PhaseOK), Message: "an earlier release's"}); err != nil {
		t.Fatal(err)
	}
	if _, first, err := st.TakeReleaseClick(ctx, take); err != nil || !first {
		t.Fatalf("take = %v, %v", first, err)
	}
	if cur, _ := st.SlotByID(ctx, sl.ID); cur.State != SlotReleasing || Deref(cur.PRID) != pr.ID {
		t.Fatalf("slot = %s of %v", cur.State, cur.PRID)
	}
	if done, err := st.StepDone(ctx, take.Steps, step); err != nil || done {
		t.Fatalf("the reset of an earlier release counts as done: %v, %v", done, err)
	}
	if _, first, err := st.TakeReleaseClick(ctx, take); err != nil || first {
		t.Fatalf("the same receipt = %v, %v", first, err)
	}
	other := take
	other.Click.Receipt = "r2"
	_, _, err := st.TakeReleaseClick(ctx, other)
	wantOver(t, err, "slot review2 is releasing, not held")
	if err := st.ReleaseSlot(ctx, sl.ID, []string{SlotReleasing}, SlotFree, "released"); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := st.ClickByReceipt(ctx, "r1"); c.Outcome != ClickReleased || c.EndedAt == nil {
		t.Fatalf("click = %+v", c)
	}
}

func TestAReleaseThatDoesNotGoOnGivesTheSlotBack(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	sl, pr, take := heldSlot(t, st, "r1")
	c, _, err := st.TakeReleaseClick(ctx, take)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EndReleaseClick(ctx, c, "it is dirty"); err != nil {
		t.Fatal(err)
	}
	cur, _ := st.SlotByID(ctx, sl.ID)
	if a, err := st.OpenAssignmentBySlot(ctx, sl.ID); cur.State != SlotHeld || Deref(cur.PRID) != pr.ID || err != nil || a.ID != take.Click.AssignmentID {
		t.Fatalf("slot = %s of %v, assignment %d, %v", cur.State, cur.PRID, a.ID, err)
	}
	if c, _, _ := st.ClickByReceipt(ctx, "r1"); c.Outcome != "it is dirty" {
		t.Fatalf("click = %+v", c)
	}
	if _, ok, _ := st.OpenReleaseClick(ctx, sl.ID); ok {
		t.Fatal("the click still binds the slot")
	}
}

func TestAReleaseClickIsForItsAssignmentAlone(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		change func(t *testing.T, st *Store, sl Slot, pr PR)
		why    string
	}{
		"given out again to the same PR": {func(t *testing.T, st *Store, sl Slot, pr PR) {
			t.Helper()
			if err := st.ReleaseSlot(ctx, sl.ID, []string{SlotHeld}, SlotFree, "x"); err != nil {
				t.Fatal(err)
			}
			if _, err := st.AssignSlot(ctx, pr.ID, sl.ID); err != nil {
				t.Fatal(err)
			}
			if err := st.TransitionSlot(ctx, sl.ID, nil, SlotHeld, nil); err != nil {
				t.Fatal(err)
			}
		}, "slot review2 was given out again since"},
		"pinned": {func(t *testing.T, st *Store, sl Slot, _ PR) {
			t.Helper()
			if err := st.UpdateSlotFields(ctx, sl.ID, func(u *SlotUpdate) { u.Set("pinned", true) }); err != nil {
				t.Fatal(err)
			}
		}, "slot review2 is pinned"},
		"its PR pinned": {func(t *testing.T, st *Store, _ Slot, pr PR) {
			t.Helper()
			if err := st.UpdatePR(ctx, pr.ID, func(u *PRUpdate) { u.Set("pinned", true) }); err != nil {
				t.Fatal(err)
			}
		}, "the PR of slot review2 is pinned"},
		"held by a guard": {func(t *testing.T, st *Store, sl Slot, _ PR) {
			t.Helper()
			if err := st.UpdateSlotFields(ctx, sl.ID, func(u *SlotUpdate) { u.Set("hold_reason", "head_drift") }); err != nil {
				t.Fatal(err)
			}
		}, "slot review2 is held (head_drift)"},
		"a run in flight": {func(t *testing.T, st *Store, _ Slot, pr PR) {
			t.Helper()
			if _, err := st.CreateRun(ctx, Run{ID: "run-1", PRID: pr.ID, Round: 1, Role: "judge", Kind: "initial", TargetSHA: pr.HeadSHA, Identity: "zhuravel", State: RunWorking}); err != nil {
				t.Fatal(err)
			}
		}, "an agent works on the PR of slot review2"},
	} {
		t.Run(name, func(t *testing.T) {
			st, _ := newStore(t)
			sl, pr, take := heldSlot(t, st, "r1")
			tc.change(t, st, sl, pr)
			_, _, err := st.TakeReleaseClick(ctx, take)
			wantOver(t, err, tc.why)
			if cur, _ := st.SlotByID(ctx, sl.ID); cur.State != SlotHeld {
				t.Fatalf("a refused click left the slot %s", cur.State)
			}
		})
	}
}

// A click's request and record outlive the other requests: ClickKeep, and
// for as long as what the click started has not ended.
func TestPruneKeepsClicks(t *testing.T) {
	st, clk := newStore(t)
	ctx := context.Background()
	_, take := waitingPR(t, st, "r1")
	id, err := st.EnqueueRequest(ctx, "review", clicked{"r1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.TakeReviewClick(ctx, take); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteRequest(ctx, id, RequestDone, "queued"); err != nil {
		t.Fatal(err)
	}
	kept := func(at time.Duration) (request, record bool) {
		t.Helper()
		clk.Set(t0.Add(at))
		if _, err := st.Prune(ctx, 0, 7*day); err != nil {
			t.Fatal(err)
		}
		_, rerr := st.RequestByID(ctx, id)
		_, ok, err := st.ClickByReceipt(ctx, "r1")
		if err != nil {
			t.Fatal(err)
		}
		return rerr == nil, ok
	}
	if req, rec := kept(ClickKeep - day); !req || !rec {
		t.Fatalf("a day before its time: request %v, record %v", req, rec)
	}
	if req, rec := kept(ClickKeep + day); req || !rec {
		t.Fatalf("an open click: request %v, record %v; want the record alone", req, rec)
	}
	if err := st.EndClick(ctx, "r1", "x"); err != nil {
		t.Fatal(err)
	}
	if _, rec := kept(2*ClickKeep + 2*day); rec {
		t.Fatal("the record of a click that ended long ago stays")
	}
}
