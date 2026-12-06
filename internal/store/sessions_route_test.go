package store

import (
	"context"
	"slices"
	"testing"
)

// HerdrIDsByPR names, for each PR whose sessions record a herdr workspace,
// tab or pane, every such id once, in sorted order: a watch's move reads
// which destination a PR's ids are of by their prefixes (bridge S13).
func TestHerdrIDsByPRNamesEachPRsIDs(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	a := mustPR(t, st, repo.ID, 1, PRReviewed)
	b := mustPR(t, st, repo.ID, 2, PRReviewed)
	c := mustPR(t, st, repo.ID, 3, PRReviewed)
	for _, s := range []Session{
		{PRID: a.ID, Role: RoleJudge, HerdrWorkspaceID: new("w1"), HerdrTabID: new("w1:t1"), HerdrPaneID: new("w1:p1"), State: SessionLive},
		{PRID: a.ID, Role: RoleClaude, HerdrWorkspaceID: new("w1"), HerdrPaneID: new("w1:p2"), State: SessionParked},
		{PRID: b.ID, Role: RoleJudge, HerdrWorkspaceID: new("rex:window:x"), HerdrPaneID: new("rex:block:y"), State: SessionLost},
		{PRID: c.ID, Role: RoleJudge, SessionID: new("conv-3"), State: SessionParked}, // no ids
	} {
		if _, err := st.CreateSession(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.HerdrIDsByPR(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64][]string{a.ID: {"w1", "w1:p1", "w1:p2", "w1:t1"}, b.ID: {"rex:block:y", "rex:window:x"}}
	if len(got) != len(want) {
		t.Fatalf("HerdrIDsByPR = %v, want %v", got, want)
	}
	for id, ids := range want {
		if !slices.Equal(got[id], ids) {
			t.Errorf("PR %d: ids %v, want %v", id, got[id], ids)
		}
	}
}

// ForgetHerdrIDsOf is ForgetHerdrIDs for some PRs alone: a watch's move
// forgets its PRs' ids, its starting and live rows lost, and leaves every
// other PR's rows as they are.
func TestForgetHerdrIDsOfForgetsThosePRsAlone(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	moved := mustPR(t, st, repo.ID, 1, PRReviewed)
	stays := mustPR(t, st, repo.ID, 2, PRReviewed)
	var rows []Session
	for _, s := range []Session{
		{PRID: moved.ID, Role: RoleJudge, SessionID: new("conv-1"), HerdrWorkspaceID: new("w1"), HerdrPaneID: new("w1:p1"), State: SessionLive},
		{PRID: moved.ID, Role: RoleClaude, SessionID: new("conv-2"), HerdrPaneID: new("w1:p2"), State: SessionParked},
		{PRID: moved.ID, Role: RoleSimplify, SessionID: new("conv-3"), State: SessionStarting}, // no ids, live: lost too
		{PRID: stays.ID, Role: RoleJudge, SessionID: new("conv-4"), HerdrWorkspaceID: new("w2"), HerdrPaneID: new("w2:p1"), State: SessionLive},
	} {
		x, err := st.CreateSession(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, x)
	}
	n, err := st.ForgetHerdrIDsOf(ctx, []int64{moved.ID})
	if err != nil || n != 3 {
		t.Fatalf("ForgetHerdrIDsOf = %d, %v; want the moved PR's 3 rows changed", n, err)
	}
	for i, want := range []string{SessionLost, SessionParked, SessionLost, SessionLive} {
		got, err := st.SessionByID(ctx, rows[i].ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != want || Deref(got.SessionID) != Deref(rows[i].SessionID) {
			t.Errorf("row %d (%s): state %s, conversation %q; want %s, %q", i, got.Role, got.State, Deref(got.SessionID), want,
				Deref(rows[i].SessionID))
		}
		kept := got.HerdrWorkspaceID != nil || got.HerdrPaneID != nil
		if kept != (i == 3) {
			t.Errorf("row %d (%s): ids kept %v (%v %v)", i, got.Role, kept, Deref(got.HerdrWorkspaceID), Deref(got.HerdrPaneID))
		}
	}
	if n, err := st.ForgetHerdrIDsOf(ctx, []int64{moved.ID}); err != nil || n != 0 {
		t.Fatalf("a second ForgetHerdrIDsOf = %d, %v; want nothing changed", n, err)
	}
	if n, err := st.ForgetHerdrIDsOf(ctx, nil); err != nil || n != 0 {
		t.Fatalf("ForgetHerdrIDsOf of no PR = %d, %v; want nothing changed", n, err)
	}
}

// A routed destination's binding has a kv key of its own beside the
// daemon's (KVHerdrPanes).
func TestARoutedDestinationsBindingHasAKeyOfItsOwn(t *testing.T) {
	if got := KVRoutedPanes("rex"); got != "herdr.panes.rex" || got == KVHerdrPanes {
		t.Fatalf("KVRoutedPanes(rex) = %q", got)
	}
}

// ForgetHerdrIDsBut is ForgetHerdrIDs but for the rows whose ids carry one
// of the prefixes keep (a watch's routed destination's, bridge S13): the
// daemon's own binding bound again forgets its own ids alone, its starting
// and live rows lost, while a routed destination's rows keep their ids and
// their state.
func TestForgetHerdrIDsButKeepsTheRowsOfThePrefixesItIsGiven(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	own := mustPR(t, st, repo.ID, 1, PRReviewed)
	routed := mustPR(t, st, repo.ID, 2, PRReviewed)
	var rows []Session
	for _, s := range []Session{
		{PRID: own.ID, Role: RoleJudge, SessionID: new("conv-1"), HerdrWorkspaceID: new("w1"), HerdrPaneID: new("w1:p1"), State: SessionLive},
		{PRID: own.ID, Role: RoleClaude, SessionID: new("conv-2"), HerdrPaneID: new("block:01a2"), State: SessionParked},
		{PRID: own.ID, Role: RoleSimplify, SessionID: new("conv-3"), State: SessionStarting}, // no ids, live: lost too
		{PRID: routed.ID, Role: RoleJudge, SessionID: new("conv-4"), HerdrWorkspaceID: new("rex:window:x"), HerdrPaneID: new("rex:block:y"),
			State: SessionLive},
		{PRID: routed.ID, Role: RoleClaude, SessionID: new("conv-5"), HerdrTabID: new("hc:t3"), State: SessionLost},
		{PRID: routed.ID, Role: RoleSimplify, SessionID: new("conv-6"), HerdrPaneID: new("rexx:block:z"), State: SessionLive}, // no prefix of keep's
	} {
		x, err := st.CreateSession(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, x)
	}
	keep := []string{"rex:", "hc:", "herdr:"}
	n, err := st.ForgetHerdrIDsBut(ctx, keep)
	if err != nil || n != 4 {
		t.Fatalf("ForgetHerdrIDsBut = %d, %v; want 4 rows changed", n, err)
	}
	for i, want := range []struct {
		state string
		kept  bool
	}{{SessionLost, false}, {SessionParked, false}, {SessionLost, false}, {SessionLive, true}, {SessionLost, true}, {SessionLost, false}} {
		got, err := st.SessionByID(ctx, rows[i].ID)
		if err != nil {
			t.Fatal(err)
		}
		kept := got.HerdrWorkspaceID != nil || got.HerdrTabID != nil || got.HerdrPaneID != nil
		if got.State != want.state || kept != want.kept || Deref(got.SessionID) != Deref(rows[i].SessionID) {
			t.Errorf("row %d (%s): state %s, ids kept %v, conversation %q; want %s, %v, %q", i, got.Role, got.State, kept,
				Deref(got.SessionID), want.state, want.kept, Deref(rows[i].SessionID))
		}
	}
	if n, err := st.ForgetHerdrIDsBut(ctx, keep); err != nil || n != 0 {
		t.Fatalf("a second ForgetHerdrIDsBut = %d, %v; want nothing changed", n, err)
	}
	if n, err := st.ForgetHerdrIDsBut(ctx, []string{""}); err == nil {
		t.Fatalf("ForgetHerdrIDsBut of an empty prefix = %d, nil; want it refused (it would keep every row)", n)
	}
}
