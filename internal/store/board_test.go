package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"
)

// TestMigrationV1ToV2KeepsData builds a registry the deployed binary would
// have written (0001 only, user_version 1) and reopens it with Open.
func TestMigrationV1ToV2KeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "magnum.db")
	ctx := context.Background()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	ts := FormatTime(t0)
	for _, q := range []string{
		migrations[0].SQL,
		"PRAGMA user_version = 1",
		`INSERT INTO repos (id, node_id, owner, name, watch_owner, mode, last_seen_at) VALUES (1, 'R_1', 'talkable', 'talkable', 'talkable', 'pool', '` + ts + `')`,
		`INSERT INTO prs (id, repo_id, node_id, number, url, title, head_sha, head_changed_at, labels_json, state, identity,
		   reviewed_sha, last_review_event, reviewed_at, created_at, updated_at)
		 VALUES (1, 1, 'PR_1', 7, 'https://github.com/talkable/talkable/pull/7', 'seven', 'h2', '` + ts + `', '["WIP"]',
		   'reviewed', 'talkable-app', 'h1', 'COMMENTED', '` + ts + `', '` + ts + `', '` + ts + `')`,
		`INSERT INTO prs (id, repo_id, node_id, number, url, head_sha, head_changed_at, state, identity, created_at, updated_at)
		 VALUES (2, 1, 'PR_2', 8, 'u8', 'x1', '` + ts + `', 'baseline', 'talkable-app', '` + ts + `', '` + ts + `')`,
		`INSERT INTO runs (id, pr_id, round, role, kind, target_sha, identity, reviewer_login, state, review_id, prompt_text, created_at, verified_at)
		 VALUES ('r1', 1, 1, 'judge', 'initial', 'h0', 'zhuravel', 'zhuravel', 'verified', 10, 'p', '` + ts + `', '` + FormatTime(t0.Add(-time.Hour)) + `'),
		        ('r2', 1, 2, 'judge', 'rereview', 'h1', 'talkable-app', 'talkable[bot]', 'verified', 11, 'p', '` + ts + `', '` + ts + `'),
		        ('r3', 1, 2, 'claude', 'rereview', 'h1', 'talkable-app', 'someone', 'verified', NULL, 'p', '` + ts + `', '` + FormatTime(t0.Add(time.Hour)) + `')`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("v1 setup: %v\n%s", err, q)
		}
	}
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open v1 database: %v", err)
	}
	defer st.Close()
	if v, _ := st.SchemaVersion(ctx); v != LatestSchemaVersion() || v < 2 {
		t.Fatalf("schema version = %d (latest %d)", v, LatestSchemaVersion())
	}
	var cols []string
	rows, err := st.DB().QueryContext(ctx, "SELECT name FROM pragma_table_info('prs')")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if !reflect.DeepEqual(cols, prColumns) {
		t.Fatalf("prs columns after 0002 =\n%v\nwant (prColumns)\n%v", cols, prColumns)
	}

	pr, err := st.PRByID(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if Deref(pr.Title) != "seven" || pr.State != PRReviewed || Deref(pr.ReviewedSHA) != "h1" ||
		!reflect.DeepEqual(pr.Labels, []string{"WIP"}) || Deref(pr.LastReviewEvent) != "COMMENTED" {
		t.Fatalf("v1 data changed: %+v", pr)
	}
	if !reflect.DeepEqual(pr.Assignees, []string{}) || !reflect.DeepEqual(pr.RequestedReviewers, []string{}) ||
		!reflect.DeepEqual(pr.LatestReviews, []LatestReview{}) || pr.SinceReview != nil || pr.BaseSHA != nil || pr.DetailsAt != nil {
		t.Fatalf("new columns must default to empty: %+v", pr)
	}
	// Backfilled from the latest verified judge run with a review, "[bot]" stripped.
	if Deref(pr.LastReviewLogin) != "talkable" {
		t.Fatalf("last_review_login = %v", pr.LastReviewLogin)
	}
	if other, _ := st.PRByID(ctx, 2); other.LastReviewLogin != nil {
		t.Fatalf("unreviewed PR got a login: %q", *other.LastReviewLogin)
	}
	board, err := st.Board(ctx, BoardFilter{})
	if err != nil || len(board) != 2 {
		t.Fatalf("board on a migrated registry = %+v, %v", board, err)
	}
}

func TestUpsertPRBoardFields(t *testing.T) {
	st, c := newStore(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	sub := t0.Add(-time.Hour)
	reviews := []LatestReview{{Login: "rev-ann", State: "APPROVED", SubmittedAt: &sub, CommitSHA: "h1"}}
	asked := t0.Add(-3 * time.Hour)
	requests := []ReviewRequest{{At: asked, By: "alice", To: "rev-ann"}, {At: asked.Add(time.Hour), By: "alice", To: "team:engineers"}}
	in := GitHubPR{RepoID: repo.ID, NodeID: "PR_9", Number: 9, URL: "u9", HeadSHA: "h1", InitialState: PRQueued, Identity: "zhuravel",
		Assignees: []string{"zhuravel"}, RequestedReviewers: []string{"team:engineers", "rev-ann"}, LatestReviews: reviews,
		ReviewRequests: requests, BaseSHA: new("b1"), DetailsAt: new(t0)}
	res, err := st.UpsertPRFromGitHub(ctx, in)
	if err != nil || !res.New {
		t.Fatalf("insert = %+v, %v", res, err)
	}
	pr := res.PR
	if !reflect.DeepEqual(pr.Assignees, []string{"zhuravel"}) || !reflect.DeepEqual(pr.RequestedReviewers, []string{"team:engineers", "rev-ann"}) ||
		len(pr.LatestReviews) != 1 || !pr.LatestReviews[0].equal(reviews[0]) || Deref(pr.BaseSHA) != "b1" ||
		pr.DetailsAt == nil || !pr.DetailsAt.Equal(t0) {
		t.Fatalf("inserted board fields: %+v", pr)
	}
	if len(pr.ReviewRequests) != 2 || !slices.EqualFunc(pr.ReviewRequests, requests, ReviewRequest.equal) {
		t.Fatalf("inserted review requests = %+v, want %+v", pr.ReviewRequests, requests)
	}

	// Same values with a newer DetailsAt: nothing changed, nothing written.
	c.Add(time.Minute)
	sub2 := sub // equal instant, different pointer
	in.LatestReviews = []LatestReview{{Login: "rev-ann", State: "APPROVED", SubmittedAt: &sub2, CommitSHA: "h1"}}
	in.ReviewRequests = []ReviewRequest{{At: asked.In(time.FixedZone("EEST", 3*3600)), By: "alice", To: "rev-ann"}, requests[1]}
	in.DetailsAt = new(t0.Add(time.Minute))
	if res, err = st.UpsertPRFromGitHub(ctx, in); err != nil || res.Changed || !res.PR.DetailsAt.Equal(t0) || !res.PR.UpdatedAt.Equal(t0) {
		t.Fatalf("no-op refresh = %+v, %v", res, err)
	}

	// nil board fields keep the stored values.
	keep := in
	keep.Assignees, keep.RequestedReviewers, keep.LatestReviews, keep.BaseSHA, keep.DetailsAt = nil, nil, nil, nil, nil
	keep.ReviewRequests = nil
	if res, err = st.UpsertPRFromGitHub(ctx, keep); err != nil || res.Changed || len(res.PR.Assignees) != 1 || len(res.PR.ReviewRequests) != 2 {
		t.Fatalf("nil fields = %+v, %v", res, err)
	}

	// A new request (the author asked again) is stored and stamps details_at,
	// but like the CI it is not Changed: it moves no eligibility. An empty
	// list (no request in the timeline's window) replaces the stored one.
	c.Add(time.Minute)
	again := in
	again.ReviewRequests = append(slices.Clone(requests), ReviewRequest{At: t0, By: "alice", To: "rev-ann"})
	again.DetailsAt = new(t0.Add(2 * time.Minute))
	if res, err = st.UpsertPRFromGitHub(ctx, again); err != nil || res.Changed || len(res.PR.ReviewRequests) != 3 || !res.PR.ReviewRequests[2].At.Equal(t0) ||
		!res.PR.DetailsAt.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("a new review request = %+v, %v", res, err)
	}
	again.ReviewRequests = []ReviewRequest{}
	if res, err = st.UpsertPRFromGitHub(ctx, again); err != nil || res.Changed || len(res.PR.ReviewRequests) != 0 {
		t.Fatalf("no requests = %+v, %v", res, err)
	}
	in.ReviewRequests = requests
	if _, err = st.UpsertPRFromGitHub(ctx, in); err != nil {
		t.Fatal(err)
	}

	// A new review state is a change and stamps details_at.
	in.LatestReviews = []LatestReview{{Login: "rev-ann", State: "CHANGES_REQUESTED", SubmittedAt: &sub, CommitSHA: "h1"}}
	in.Assignees = []string{}
	if res, err = st.UpsertPRFromGitHub(ctx, in); err != nil || !res.Changed {
		t.Fatalf("review change = %+v, %v", res, err)
	}
	if res.PR.LatestReviews[0].State != "CHANGES_REQUESTED" || len(res.PR.Assignees) != 0 || !res.PR.DetailsAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("after change: %+v", res.PR)
	}

	// since_review_json and last_review_login go through UpdatePR.
	since := SinceReview{Source: SinceFromReviewed, Base: "h0", Head: "h1", Commits: 2, Files: -1, Additions: 10, Deletions: 3, ComputedAt: t0}
	if err := st.UpdatePR(ctx, pr.ID, func(u *PRUpdate) {
		u.Set("since_review_json", since)
		u.Set("last_review_login", "talkable")
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.PRByID(ctx, pr.ID)
	if got.SinceReview == nil || *got.SinceReview != since || Deref(got.LastReviewLogin) != "talkable" {
		t.Fatalf("since review = %+v login %v", got.SinceReview, got.LastReviewLogin)
	}
	if err := st.UpdatePR(ctx, pr.ID, func(u *PRUpdate) { u.Set("since_review_json", (*SinceReview)(nil)) }); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.PRByID(ctx, pr.ID); got.SinceReview != nil {
		t.Fatalf("nil *SinceReview must store NULL: %+v", got.SinceReview)
	}
}

func TestBoard(t *testing.T) {
	st, c := newStore(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	other, err := st.UpsertRepo(ctx, Repo{NodeID: "R_2", Owner: "zhuravel", Name: "widgets", Mode: RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	upsert := func(repoID int64, n int, state string, updated time.Time, mod func(*GitHubPR)) PR {
		t.Helper()
		in := GitHubPR{RepoID: repoID, NodeID: "PR_" + itoa(repoID) + "_" + itoa(int64(n)), Number: n, URL: "u" + itoa(int64(n)),
			HeadSHA: "head" + itoa(int64(n)), Title: new("PR " + itoa(int64(n))), AuthorLogin: new("alice"),
			GHState: GHOpen, GHUpdatedAt: new(updated), InitialState: state, Identity: "talkable-app"}
		if mod != nil {
			mod(&in)
		}
		res, err := st.UpsertPRFromGitHub(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return res.PR
	}
	sub := t0.Add(-2 * time.Hour)
	held := upsert(repo.ID, 1, PRReviewed, t0.Add(-time.Hour), func(in *GitHubPR) {
		in.Assignees = []string{"zhuravel"}
		in.RequestedReviewers = []string{"team:engineers"}
		in.ReviewRequested = new(true)
		in.LatestReviews = []LatestReview{{Login: "talkable", State: "COMMENTED", SubmittedAt: &sub, CommitSHA: "head0"}}
		in.ReviewRequests = []ReviewRequest{{At: t0.Add(-3 * time.Hour), By: "alice", To: "team:engineers"}}
		in.Labels = []string{"WIP"}
		in.IsDraft = true
	})
	upsert(repo.ID, 2, PRQueued, t0, nil)
	upsert(other.ID, 3, PRIneligible, t0.Add(-3*time.Hour), nil)
	closed := upsert(repo.ID, 4, PRClosed, t0.Add(time.Hour), nil)
	merged := upsert(repo.ID, 5, PRReviewed, t0.Add(2*time.Hour), func(in *GitHubPR) { in.GHState = GHMerged })
	noTime := upsert(repo.ID, 6, PRBaseline, t0, func(in *GitHubPR) { in.GHUpdatedAt = nil })

	since := SinceReview{Source: SinceFromReviewed, Base: "head0", Head: "head1", Commits: 1, Files: 2, Additions: 5, Deletions: 1, ComputedAt: t0}
	if err := st.UpdatePR(ctx, held.ID, func(u *PRUpdate) {
		u.Set("reviewed_sha", "head0")
		u.Set("last_review_event", "COMMENTED")
		u.Set("reviewed_at", t0.Add(-2*time.Hour))
		u.Set("last_review_login", "talkable")
		u.Set("since_review_json", since)
		u.Set("rounds_today", 2)
		u.Set("rounds_day", DayKey(t0))
		u.Set("pinned", true)
		u.Set("next_eligible_at", t0.Add(30*time.Minute))
		u.Set("last_error", "boom")
	}); err != nil {
		t.Fatal(err)
	}
	sl := mustSlot(t, st, "review1", SlotFree)
	if _, err := st.AssignSlot(ctx, held.ID, sl.ID); err != nil {
		t.Fatal(err)
	}

	rows, err := st.Board(ctx, BoardFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, r := range rows {
		refs = append(refs, r.Ref)
	}
	want := []string{"talkable/talkable#2", "talkable/talkable#1", "zhuravel/widgets#3", "talkable/talkable#6"}
	if !reflect.DeepEqual(refs, want) {
		t.Fatalf("board order = %v, want %v (closed/merged hidden, never-updated last)", refs, want)
	}
	r := rows[1]
	wantRow := BoardRow{
		PRID: held.ID, Ref: "talkable/talkable#1", Owner: "talkable", Name: "talkable", Number: 1, Title: "PR 1", Author: "alice",
		URL: "u1", Draft: true, Labels: []string{"WIP"}, Assignees: []string{"zhuravel"}, RequestedReviewers: []string{"team:engineers"},
		ReviewRequested: true, LatestReviews: held.LatestReviews, ReviewRequests: held.ReviewRequests, SinceReview: &since, State: PRReviewed, GHState: GHOpen,
		UpdatedAt: t0.Add(-time.Hour), ActivityAt: t0.Add(-time.Hour), ChangedAt: t0, HeadSHA: "head1", ReviewedSHA: "head0", LastReviewEvent: "COMMENTED",
		LastReviewAt: t0.Add(-2 * time.Hour), LastReviewLogin: "talkable", Identity: "talkable-app", Slot: "review1",
		SlotPath: sl.Path, Pinned: true, NextEligibleAt: t0.Add(30 * time.Minute), LastError: "boom", RoundsToday: 2,
	}
	if !reflect.DeepEqual(r, wantRow) {
		t.Fatalf("row =\n%+v\nwant\n%+v", r, wantRow)
	}
	if q := rows[0]; q.Slot != "" || q.SinceReview != nil || q.Assignees == nil || q.LatestReviews == nil || q.ReviewRequests == nil || q.RoundsToday != 0 {
		t.Fatalf("bare row = %+v", q)
	}

	// rounds_today from an earlier day reads as 0.
	c.Add(48 * time.Hour)
	rows, _ = st.Board(ctx, BoardFilter{Repo: "TALKABLE/talkable", Limit: 2})
	if len(rows) != 2 || rows[1].Number != 1 || rows[1].RoundsToday != 0 {
		t.Fatalf("repo filter + limit + stale rounds = %+v", rows)
	}

	rows, _ = st.Board(ctx, BoardFilter{IncludeClosed: true})
	if len(rows) != 6 || rows[0].PRID != merged.ID || rows[1].PRID != closed.ID || rows[5].PRID != noTime.ID {
		t.Fatalf("include closed = %d rows, first %+v", len(rows), rows)
	}
	rows, _ = st.Board(ctx, BoardFilter{States: []string{PRClosed, PRIneligible}})
	if len(rows) != 2 || rows[0].Number != 4 || rows[1].Number != 3 {
		t.Fatalf("states filter = %+v", rows)
	}
	rows, _ = st.Board(ctx, BoardFilter{Repo: "widgets"})
	if len(rows) != 1 || rows[0].Ref != "zhuravel/widgets#3" {
		t.Fatalf("name-only filter = %+v", rows)
	}
	rows, err = st.Board(ctx, BoardFilter{Repo: "nobody/nothing"})
	if err != nil || len(rows) != 0 {
		t.Fatalf("unknown repo = %+v, %v", rows, err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// The board row of a PR whose slot a guard holds says which hold (the slot's
// hold_reason), which the board's u and x read; a slot that holds nothing, and
// a PR with no slot, say "".
func TestBoardRowCarriesTheSlotsHold(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	upsert := func(n int) PR {
		t.Helper()
		res, err := st.UpsertPRFromGitHub(ctx, GitHubPR{RepoID: repo.ID, NodeID: "PR_" + itoa(int64(n)), Number: n, URL: "u" + itoa(int64(n)),
			HeadSHA: "head" + itoa(int64(n)), GHState: GHOpen, GHUpdatedAt: new(t0), InitialState: PRReviewed, Identity: "talkable-app"})
		if err != nil {
			t.Fatal(err)
		}
		return res.PR
	}
	held, plain, bare := upsert(1), upsert(2), upsert(3)
	for name, hold := range map[string]struct {
		pr   PR
		hold string
	}{"review1": {held, "head_drift"}, "review2": {plain, ""}} {
		sl := mustSlot(t, st, name, SlotFree)
		if _, err := st.AssignSlot(ctx, hold.pr.ID, sl.ID); err != nil {
			t.Fatal(err)
		}
		if hold.hold != "" {
			if err := st.UpdateSlotFields(ctx, sl.ID, func(u *SlotUpdate) { u.Set("hold_reason", hold.hold) }); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows, err := st.Board(ctx, BoardFilter{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]string{}
	slotOf := map[int]string{}
	for _, r := range rows {
		got[r.Number], slotOf[r.Number] = r.SlotHold, r.Slot
	}
	if got[1] != "head_drift" || got[2] != "" || got[3] != "" || slotOf[1] != "review1" || slotOf[3] != "" || bare.ID == 0 {
		t.Fatalf("slot holds by PR = %v (slots %v), want head_drift for #1 only", got, slotOf)
	}
}

// A PR's attention waits since magnum raised it (BoardRow.AttentionSince,
// AttentionRaisedAt): its newest event that raised one, magnum's or the
// factory's, which any later write of the row leaves where it was; the
// factory's lift of its own attention is no raise. A PR in another state
// has none, and so has an attention no event records (its start unknown).
// Before, the board took magnum's last write of the row, so a colleague's
// comment made a three-day attention read "2m".
func TestAnAttentionWaitsSinceItWasRaised(t *testing.T) {
	st, c := newStore(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	pr := func(n int, state string) PR {
		t.Helper()
		res, err := st.UpsertPRFromGitHub(ctx, GitHubPR{RepoID: repo.ID, NodeID: "PR_" + itoa(int64(n)), Number: n, URL: "u" + itoa(int64(n)),
			HeadSHA: "h", GHState: GHOpen, GHUpdatedAt: new(t0), InitialState: state, Identity: "talkable-app"})
		if err != nil {
			t.Fatal(err)
		}
		return res.PR
	}
	event := func(n int, at time.Time, level, kind string) {
		t.Helper()
		if _, err := st.AppendEvent(ctx, Event{At: at, Level: level, Subject: new("pr:talkable/talkable#" + itoa(int64(n))), Kind: kind, Message: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	raised := t0.Add(-72 * time.Hour)
	byMagnum, byFactory, unknown, reviewed := pr(1, PRNeedsAttention), pr(2, PRNeedsAttention), pr(3, PRNeedsAttention), pr(4, PRReviewed)
	event(1, raised.Add(-24*time.Hour), "warn", EventPRNeedsAttention) // an earlier attention, lifted since
	event(1, raised, "warn", EventPRNeedsAttention)
	event(1, raised.Add(time.Hour), "info", "pr.status_comment")
	event(2, raised, "warn", EventFactoryAttention)
	event(2, raised.Add(time.Hour), "info", EventFactoryAttention) // a lift's: no raise
	event(4, raised, "warn", EventPRNeedsAttention)
	c.Set(t0.Add(time.Hour))
	for _, p := range []PR{byMagnum, byFactory, unknown, reviewed} {
		if err := st.UpdatePR(ctx, p.ID, func(u *PRUpdate) { u.Set("activity_at", t0.Add(time.Hour)) }); err != nil { // a colleague's comment
			t.Fatal(err)
		}
	}
	rows, err := st.Board(ctx, BoardFilter{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]time.Time{1: raised, 2: raised, 3: {}, 4: {}}
	for _, r := range rows {
		if !r.AttentionSince.Equal(want[r.Number]) || !r.ChangedAt.Equal(t0.Add(time.Hour)) {
			t.Errorf("#%d: attention since %v (row changed %v), want %v", r.Number, r.AttentionSince, r.ChangedAt, want[r.Number])
		}
	}
	for n, p := range map[int]PR{1: byMagnum, 2: byFactory, 3: unknown} {
		at, err := st.AttentionRaisedAt(ctx, p.ID)
		if err != nil || !at.Equal(want[n]) {
			t.Errorf("AttentionRaisedAt(#%d) = %v, %v; want %v", n, at, err, want[n])
		}
	}
}

// The data of the newest raise goes with its time, and a PR that needs no
// attention has none.
func TestAnAttentionsDataIsItsNewestRaises(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	res, err := st.UpsertPRFromGitHub(ctx, GitHubPR{RepoID: repo.ID, NodeID: "PR_1", Number: 1, URL: "u1", HeadSHA: "h", GHState: GHOpen,
		GHUpdatedAt: new(t0), InitialState: PRNeedsAttention, Identity: "talkable-app"})
	if err != nil {
		t.Fatal(err)
	}
	if data, err := st.AttentionRaiseData(ctx, res.PR.ID); err != nil || data != nil {
		t.Errorf("without a raise: %q, %v", data, err)
	}
	for _, d := range []string{`{"stage":"fetch"}`, `{"stage":"agents"}`} {
		if _, err := st.AppendEvent(ctx, Event{At: t0, Level: "warn", Subject: new("pr:talkable/talkable#1"), Kind: EventPRNeedsAttention, Message: "m", Data: []byte(d)}); err != nil {
			t.Fatal(err)
		}
	}
	if data, err := st.AttentionRaiseData(ctx, res.PR.ID); err != nil || string(data) != `{"stage":"agents"}` {
		t.Errorf("data = %q, %v", data, err)
	}
	if err := st.TransitionPR(ctx, res.PR.ID, []string{PRNeedsAttention}, PRQueued, nil); err != nil {
		t.Fatal(err)
	}
	if data, err := st.AttentionRaiseData(ctx, res.PR.ID); err != nil || data != nil {
		t.Errorf("in line again: %q, %v", data, err)
	}
}

// Prune keeps the event that raised the attention of a PR still in
// needs_attention, however old: the newest raise of such a PR, which the
// board's and the factory's AttentionSince read. It prunes by age, as
// before, an earlier raise of the same PR, a lift's event and the raise of
// a PR no longer in needs_attention. Before, an attention older than
// keep_events lost its start, and both screens counted it from magnum's
// last write of the row, which every poll moves.
func TestPruneKeepsTheRaiseOfAnAttentionThatStillWaits(t *testing.T) {
	st, c := newStore(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	pr := func(n int, state string) PR {
		t.Helper()
		res, err := st.UpsertPRFromGitHub(ctx, GitHubPR{RepoID: repo.ID, NodeID: "PR_" + itoa(int64(n)), Number: n, URL: "u" + itoa(int64(n)),
			HeadSHA: "h", GHState: GHOpen, GHUpdatedAt: new(t0), InitialState: state, Identity: "talkable-app"})
		if err != nil {
			t.Fatal(err)
		}
		return res.PR
	}
	event := func(n int, at time.Time, level, kind string) int64 {
		t.Helper()
		id, err := st.AppendEvent(ctx, Event{At: at, Level: level, Subject: new("pr:talkable/talkable#" + itoa(int64(n))), Kind: kind, Message: "m"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	raised := t0.Add(-60 * day)
	byMagnum, byFactory := pr(1, PRNeedsAttention), pr(2, PRNeedsAttention)
	pr(3, PRReviewed)
	earlier := event(1, raised.Add(-day), "warn", EventPRNeedsAttention) // an earlier attention, lifted since
	kept1 := event(1, raised, "warn", EventPRNeedsAttention)
	kept2 := event(2, raised, "warn", EventFactoryAttention)
	lift := event(2, raised.Add(time.Hour), "info", EventFactoryAttention) // a lift's: no raise
	gone := event(3, raised, "warn", EventPRNeedsAttention)
	c.Set(t0)
	if _, err := st.Prune(ctx, 30*day, 0); err != nil {
		t.Fatal(err)
	}
	left := map[int64]bool{}
	for _, n := range []int{1, 2, 3} {
		evs, err := st.EventsBySubject(ctx, "pr:talkable/talkable#"+itoa(int64(n)), 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs {
			left[e.ID] = true
		}
	}
	for id, want := range map[int64]bool{earlier: false, kept1: true, kept2: true, lift: false, gone: false} {
		if left[id] != want {
			t.Errorf("event %d kept = %v, want %v", id, left[id], want)
		}
	}
	for _, p := range []PR{byMagnum, byFactory} {
		if at, err := st.AttentionRaisedAt(ctx, p.ID); err != nil || !at.Equal(raised) {
			t.Errorf("AttentionRaisedAt(#%d) = %v, %v after the prune; want %v", p.Number, at, err, raised)
		}
	}
}
