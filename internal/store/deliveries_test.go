package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/sqlitetest"
)

// deliveryFixture is a registry with a PR, a live judge session and a run
// of it.
func deliveryFixture(t *testing.T) (*Store, *clock, Session, Run) {
	t.Helper()
	st, c := newStore(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	pr := mustPR(t, st, repo.ID, 7, PRReviewing)
	s, err := st.CreateSession(ctx, Session{PRID: pr.ID, Role: RoleJudge, State: SessionLive, AgentKind: new("claude"),
		SessionID: new("conv-1"), HerdrPaneID: new("p1")})
	if err != nil {
		t.Fatal(err)
	}
	run := mustRunAt(t, st, pr.ID, 1, RoleJudge, 0)
	return st, c, s, run
}

func newDelivery(s Session, run *Run, what string) Delivery {
	d := Delivery{SessionID: s.ID, Generation: s.Generation, What: what, Backend: "rex", Pane: "p1",
		Digest: strings.Repeat("a", 64), Bytes: 12, Conversation: s.SessionID,
		Cursor: DeliveryCursor{Path: "/t/conv-1.jsonl", Size: 4096}}
	if run != nil {
		d.RunID = &run.ID
	}
	return d
}

// A record is written in intent with what the intent knew, moves to sent,
// and settles once: yes with its proof and the conversation the proof
// found. A record no longer open is ErrConflict for every later move, one
// that is not there ErrNotFound.
func TestADeliveryGoesFromIntentToSentAndSettlesOnce(t *testing.T) {
	st, c, s, run := deliveryFixture(t)
	ctx := context.Background()
	d, err := st.OpenDelivery(ctx, newDelivery(s, &run, DeliverPrompt), false)
	if err != nil {
		t.Fatal(err)
	}
	if d.State != DeliveryIntent || !d.CreatedAt.Equal(t0) || d.SentAt != nil || d.SettledAt != nil || d.Proof != nil ||
		Deref(d.RunID) != run.ID || d.Cursor.Path != "/t/conv-1.jsonl" || d.Cursor.Size != 4096 || d.Bytes != 12 ||
		d.Generation != s.Generation || Deref(d.Conversation) != "conv-1" {
		t.Fatalf("opened %+v", d)
	}
	c.Add(time.Second)
	if err := st.DeliverySent(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	c.Add(time.Second)
	if err := st.SettleDelivery(ctx, d.ID, DeliveryYes, ProofTranscript, "conv-2"); err != nil {
		t.Fatal(err)
	}
	got, err := st.DeliveryByID(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != DeliveryYes || Deref(got.Proof) != ProofTranscript || Deref(got.Conversation) != "conv-2" ||
		got.SentAt == nil || !got.SentAt.Equal(t0.Add(time.Second)) || got.SettledAt == nil || !got.SettledAt.Equal(t0.Add(2*time.Second)) {
		t.Fatalf("settled %+v", got)
	}
	if err := st.SettleDelivery(ctx, d.ID, DeliveryNo, ProofAck, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second settlement = %v, want ErrConflict", err)
	}
	if err := st.DeliverySent(ctx, d.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("sent after the settlement = %v, want ErrConflict", err)
	}
	if err := st.SettleDelivery(ctx, 999, DeliveryYes, ProofAck, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("settle of no record = %v, want ErrNotFound", err)
	}
	if err := st.SettleDelivery(ctx, d.ID, "maybe", "", ""); err == nil {
		t.Fatal("a state the schema does not know was taken")
	}
	if _, err := st.OpenDelivery(ctx, newDelivery(s, nil, "keys"), false); err == nil {
		t.Fatal("a what the schema does not know was taken")
	}
}

// One record of a session is open at a time (the deliveries_open index):
// a second is ErrConflict while the first is in intent, sent or unknown,
// and is taken once the first settled; displace abandons the open one in
// the same transaction (herdr's new prompt). Another session's record is
// no conflict.
func TestASessionHoldsOneOpenDeliveryAtATime(t *testing.T) {
	st, c, s, run := deliveryFixture(t)
	ctx := context.Background()
	first, err := st.OpenDelivery(ctx, newDelivery(s, &run, DeliverPrompt), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func() error{
		func() error { return nil },
		func() error { return st.DeliverySent(ctx, first.ID) },
		func() error { return st.SettleDelivery(ctx, first.ID, DeliveryUnknown, "", "") },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
		if _, err := st.OpenDelivery(ctx, newDelivery(s, &run, DeliverTell), false); !errors.Is(err, ErrConflict) {
			t.Fatalf("a second open record = %v, want ErrConflict", err)
		}
	}
	other, err := st.CreateSession(ctx, Session{PRID: s.PRID, Role: RoleClaude, State: SessionLive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenDelivery(ctx, newDelivery(other, nil, DeliverTell), false); err != nil {
		t.Fatalf("another session's record: %v", err)
	}
	if open, err := st.OpenDeliveryOf(ctx, s.ID); err != nil || open.ID != first.ID || open.State != DeliveryUnknown || open.SettledAt != nil {
		t.Fatalf("OpenDeliveryOf = %+v, %v; want the unknown first, not settled", open, err)
	}
	c.Add(time.Minute)
	second, err := st.OpenDelivery(ctx, newDelivery(s, &run, DeliverTell), true)
	if err != nil {
		t.Fatal(err)
	}
	old, err := st.DeliveryByID(ctx, first.ID)
	if err != nil || old.State != DeliveryAbandoned || old.SettledAt == nil || !old.SettledAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("the displaced record = %+v, %v; want abandoned now", old, err)
	}
	if err := st.SettleDelivery(ctx, second.ID, DeliveryNo, ProofAck, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenDelivery(ctx, newDelivery(s, &run, DeliverPrompt), false); err != nil {
		t.Fatalf("a record after the open one settled: %v", err)
	}
	open, err := st.OpenDeliveries(ctx)
	if err != nil || len(open) != 2 || open[0].SessionID != other.ID || open[1].SessionID != s.ID || open[1].State != DeliveryIntent {
		t.Fatalf("OpenDeliveries = %+v, %v", open, err)
	}
	if _, err := st.OpenDeliveryOf(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("OpenDeliveryOf a session with none = %v, want ErrNotFound", err)
	}
	ofRun, err := st.DeliveriesOfRun(ctx, run.ID)
	if err != nil || len(ofRun) != 3 || ofRun[0].ID != first.ID || ofRun[1].ID != second.ID {
		t.Fatalf("DeliveriesOfRun = %+v, %v", ofRun, err)
	}
}

// The prune deletes the settled records created before the events' window
// and keeps an open one however old, and every record inside the window.
func TestThePruneDeletesOldSettledDeliveriesAndKeepsOpenOnes(t *testing.T) {
	st, c, s, run := deliveryFixture(t)
	ctx := context.Background()
	other, err := st.CreateSession(ctx, Session{PRID: s.PRID, Role: RoleClaude, State: SessionLive})
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for i, state := range []string{DeliveryYes, DeliveryNo, DeliveryAbandoned} {
		sess := s
		if i%2 == 1 {
			sess = other
		}
		d, err := st.OpenDelivery(ctx, newDelivery(sess, &run, DeliverPrompt), false)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SettleDelivery(ctx, d.ID, state, "", ""); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, d.ID)
	}
	open, err := st.OpenDelivery(ctx, newDelivery(s, &run, DeliverPrompt), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SettleDelivery(ctx, open.ID, DeliveryUnknown, "", ""); err != nil {
		t.Fatal(err)
	}
	c.Add(10 * 24 * time.Hour)
	recent, err := st.OpenDelivery(ctx, newDelivery(other, &run, DeliverTell), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SettleDelivery(ctx, recent.ID, DeliveryYes, ProofAck, ""); err != nil {
		t.Fatal(err)
	}
	res, err := st.Prune(ctx, 5*24*time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Deliveries != 3 {
		t.Fatalf("pruned %d deliveries, want the 3 old settled ones", res.Deliveries)
	}
	for _, id := range ids {
		if _, err := st.DeliveryByID(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("old settled record %d: %v, want pruned", id, err)
		}
	}
	for _, id := range []int64{open.ID, recent.ID} {
		if _, err := st.DeliveryByID(ctx, id); err != nil {
			t.Fatalf("record %d: %v, want kept", id, err)
		}
	}
	if res, err := st.Prune(ctx, 0, 0); err != nil || res.Deliveries != 0 {
		t.Fatalf("a prune with no window = %+v, %v; want nothing pruned", res, err)
	}
}

// PruneDeliveries prunes the settled delivery records alone, as Prune
// does with the events' window (the factory's agents store): an old event
// stays, and a keep of zero prunes nothing.
func TestPruneDeliveriesPrunesTheSettledRecordsAlone(t *testing.T) {
	st, c, s, run := deliveryFixture(t)
	ctx := context.Background()
	old, err := st.OpenDelivery(ctx, newDelivery(s, &run, DeliverPrompt), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SettleDelivery(ctx, old.ID, DeliveryYes, ProofTranscript, ""); err != nil {
		t.Fatal(err)
	}
	ev, err := st.AppendEvent(ctx, Event{Subject: new("pr:1"), Kind: "agent.test", Level: "info", Message: "an old event"})
	if err != nil {
		t.Fatal(err)
	}
	open, err := st.OpenDelivery(ctx, newDelivery(s, &run, DeliverPrompt), true)
	if err != nil {
		t.Fatal(err)
	}
	c.Add(10 * 24 * time.Hour)
	if n, err := st.PruneDeliveries(ctx, 0); err != nil || n != 0 {
		t.Fatalf("a prune with no window = %d, %v; want nothing pruned", n, err)
	}
	if n, err := st.PruneDeliveries(ctx, 5*24*time.Hour); err != nil || n != 1 {
		t.Fatalf("PruneDeliveries = %d, %v; want the old settled record", n, err)
	}
	if _, err := st.DeliveryByID(ctx, old.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the old settled record: %v, want pruned", err)
	}
	if _, err := st.DeliveryByID(ctx, open.ID); err != nil {
		t.Fatalf("the open record: %v, want kept", err)
	}
	var n int
	if err := st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM events WHERE id = ?", ev).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the old event: %d rows (%v), want kept", n, err)
	}
}

// CountDeliveries counts the records of a window by how they settled: the
// proven ones by proof, herdr's acks apart, the rest by state.
func TestCountDeliveriesCountsTheWindowByProof(t *testing.T) {
	st, c, s, run := deliveryFixture(t)
	ctx := context.Background()
	settle := func(state, proof string) {
		t.Helper()
		d, err := st.OpenDelivery(ctx, newDelivery(s, &run, DeliverPrompt), true)
		if err != nil {
			t.Fatal(err)
		}
		if state != DeliveryIntent {
			if err := st.SettleDelivery(ctx, d.ID, state, proof, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	settle(DeliveryYes, ProofTranscript) // before the window
	c.Add(time.Hour)
	since := c.Now()
	for _, x := range []struct{ state, proof string }{
		{DeliveryYes, ProofTranscript}, {DeliveryYes, ProofTranscript}, {DeliveryYes, ProofAck}, {DeliveryNo, ProofAck},
		{DeliveryAbandoned, ""}, {DeliveryUnknown, ""},
	} {
		settle(x.state, x.proof)
	}
	other, err := st.CreateSession(ctx, Session{PRID: s.PRID, Role: RoleClaude, State: SessionLive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenDelivery(ctx, newDelivery(other, nil, DeliverTell), false); err != nil {
		t.Fatal(err)
	}
	got, err := st.CountDeliveries(ctx, since)
	if err != nil {
		t.Fatal(err)
	}
	if got.Proven[ProofTranscript] != 2 || got.Proven[ProofAck] != 1 || len(got.Proven) != 2 || got.No != 1 ||
		got.Abandoned != 1 || got.Unknown != 1 || got.Pending != 1 || got.HerdrAcks != 0 {
		t.Fatalf("CountDeliveries = %+v", got)
	}
	herdrAck := newDelivery(s, &run, DeliverPrompt)
	herdrAck.Backend = "herdr"
	d, err := st.OpenDelivery(ctx, herdrAck, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SettleDelivery(ctx, d.ID, DeliveryYes, ProofAck, ""); err != nil {
		t.Fatal(err)
	}
	if got, err = st.CountDeliveries(ctx, since); err != nil || got.Proven[ProofAck] != 2 || got.HerdrAcks != 1 {
		t.Fatalf("CountDeliveries = %+v, %v; want herdr's ack counted apart", got, err)
	}
}

// CountTranscriptDeliveries counts the newest settled records only a
// transcript proves, of one agent kind: its texts on a backend whose records
// decide. A command (the backend's ack settles it), a record on herdr (its
// ack settles it at once), another kind's record, one from before the window
// and one still open are left out, and so is a record older than the newest
// the caller asks for.
func TestCountTranscriptDeliveriesCountsTheNewestSettledTextsOfAKindOffHerdr(t *testing.T) {
	st, c, claude, run := deliveryFixture(t)
	ctx := context.Background()
	codex, err := st.CreateSession(ctx, Session{PRID: claude.PRID, Role: RoleCodexReview, State: SessionLive, AgentKind: new("codex"),
		SessionID: new("conv-2"), HerdrPaneID: new("p2")})
	if err != nil {
		t.Fatal(err)
	}
	record := func(s Session, backend, what, state, proof string) {
		t.Helper()
		d := newDelivery(s, &run, what)
		d.Backend = backend
		d, err := st.OpenDelivery(ctx, d, true)
		if err != nil {
			t.Fatal(err)
		}
		if state != DeliveryIntent {
			if err := st.SettleDelivery(ctx, d.ID, state, proof, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	record(codex, "herdr-core", DeliverPrompt, DeliveryYes, ProofTranscript) // before the window
	c.Add(time.Hour)
	since := c.Now()
	record(codex, "herdr-core", DeliverPrompt, DeliveryAbandoned, "")
	record(codex, "herdr-core", DeliverTell, DeliveryAbandoned, "")
	record(codex, "rex", DeliverContinue, DeliveryYes, ProofTranscript)
	record(codex, "herdr-core", DeliverPrompt, DeliveryNo, ProofScreen)
	record(codex, "herdr-core", DeliverCommand, DeliveryYes, ProofAck)        // a command
	record(codex, "herdr", DeliverPrompt, DeliveryYes, ProofAck)              // herdr's ack
	record(claude, "herdr-core", DeliverPrompt, DeliveryYes, ProofTranscript) // another kind
	record(codex, "herdr-core", DeliverPrompt, DeliveryIntent, "")

	got, err := st.CountTranscriptDeliveries(ctx, since, "codex", 20)
	if err != nil {
		t.Fatal(err)
	}
	if got.Proven[ProofTranscript] != 1 || len(got.Proven) != 1 || got.Abandoned != 2 || got.No != 1 || got.Pending != 0 ||
		got.Unknown != 0 || got.HerdrAcks != 0 {
		t.Fatalf("CountTranscriptDeliveries(codex, 20) = %+v", got)
	}
	// The newest three that settled: the one not typed, the one proven and the note given up.
	if got, err := st.CountTranscriptDeliveries(ctx, since, "codex", 3); err != nil || got.Proven[ProofTranscript] != 1 || got.No != 1 || got.Abandoned != 1 {
		t.Fatalf("CountTranscriptDeliveries(codex, 3) = %+v, %v", got, err)
	}
	if got, err := st.CountTranscriptDeliveries(ctx, since, "codex", 1); err != nil || len(got.Proven) != 0 || got.No != 1 || got.Abandoned != 0 {
		t.Fatalf("CountTranscriptDeliveries(codex, 1) = %+v, %v", got, err)
	}
	if got, err := st.CountTranscriptDeliveries(ctx, since, "claude", 20); err != nil || got.Proven[ProofTranscript] != 1 || got.Abandoned != 0 {
		t.Fatalf("CountTranscriptDeliveries(claude, 20) = %+v, %v", got, err)
	}
}

// The open records and a run's records are read through their indexes.
func TestTheDeliveryQueriesUseTheirIndexes(t *testing.T) {
	st, _ := newStore(t)
	if plan := queryPlan(t, st, openDeliveriesQuery+" ORDER BY id"); !strings.Contains(plan, "deliveries_open") {
		t.Errorf("open deliveries plan: %s; want deliveries_open", plan)
	}
	if plan := queryPlan(t, st, "SELECT id FROM deliveries WHERE run_id = 'r-1' ORDER BY id"); !strings.Contains(plan, "deliveries_run") {
		t.Errorf("deliveries of a run plan: %s; want deliveries_run", plan)
	}
}

// Migration 33 adds the deliveries table to a registry the previous binary
// wrote (user_version 32), with its two indexes, keeps the data, and the
// migrated registry takes records.
func TestMigrationV32ToV33AddsTheDeliveries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "magnum.db")
	ctx := context.Background()
	db, err := sql.Open("sqlite", path+"?"+sqlitetest.FastFile)
	if err != nil {
		t.Fatal(err)
	}
	ts := FormatTime(t0)
	var stmts []string
	for _, m := range migrations[:32] {
		stmts = append(stmts, m.SQL)
	}
	stmts = append(stmts, "PRAGMA user_version = 32",
		`INSERT INTO repos (id, node_id, owner, name, watch_owner, mode, last_seen_at) VALUES (1, 'R_1', 'talkable', 'talkable', 'talkable', 'pool', '`+ts+`')`,
		`INSERT INTO prs (id, repo_id, node_id, number, url, head_sha, head_changed_at, state, identity, simplify_done, created_at, updated_at, gh_state)
		 VALUES (1, 1, 'PR_1', 7, 'u7', 'h1', '`+ts+`', 'reviewing', 'talkable-app', 0, '`+ts+`', '`+ts+`', 'OPEN')`,
		`INSERT INTO sessions (id, pr_id, role, generation, agent_kind, env_json, state, started_at)
		 VALUES (10, 1, 'judge', 1, 'codex', '{}', 'live', '`+ts+`')`,
		`INSERT INTO runs (id, pr_id, round, role, session_id, kind, target_sha, identity, reviewer_login, state, prompt_text, created_at)
		 VALUES ('r-a', 1, 1, 'judge', 10, 'initial', 'h1', 'talkable-app', 'talkable[bot]', 'working', 'p', '`+ts+`')`)
	for _, q := range stmts {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("v32 setup: %v\n%s", err, q)
		}
	}
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open v32 database: %v", err)
	}
	defer st.Close()
	if v, _ := st.SchemaVersion(ctx); v != LatestSchemaVersion() || v < 33 {
		t.Fatalf("schema version = %d (latest %d)", v, LatestSchemaVersion())
	}
	if names := indexNames(t, st, "deliveries"); strings.Join(names, ",") != "deliveries_open,deliveries_run" {
		t.Fatalf("deliveries indexes = %v", names)
	}
	var unique int
	var where string
	if err := st.DB().QueryRowContext(ctx, `SELECT il."unique", m.sql FROM pragma_index_list('deliveries') il
		JOIN sqlite_master m ON m.name = il.name WHERE il.name = 'deliveries_open'`).Scan(&unique, &where); err != nil {
		t.Fatal(err)
	}
	if unique != 1 || !strings.Contains(where, "WHERE state IN ('intent','sent','unknown')") {
		t.Fatalf("deliveries_open: unique %d, %s", unique, where)
	}
	run, err := st.RunByID(ctx, "r-a")
	if err != nil || run.State != RunWorking {
		t.Fatalf("the run after the migration = %+v, %v", run, err)
	}
	s, err := st.SessionByID(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.OpenDelivery(ctx, newDelivery(s, &run, DeliverPrompt), false)
	if err != nil || d.State != DeliveryIntent || Deref(d.RunID) != "r-a" {
		t.Fatalf("a record on the migrated registry = %+v, %v", d, err)
	}
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO deliveries (session_id, generation, what, backend, pane, digest, bytes, state, created_at)
		VALUES (10, 1, 'prompt', 'herdr', 'p', 'x', 1, 'sent', ?)`, ts); err == nil {
		t.Fatal("a second open record of the session was taken")
	}
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO deliveries (session_id, generation, what, backend, pane, digest, bytes, state, proof, created_at)
		VALUES (10, 1, 'prompt', 'herdr', 'p', 'x', 1, 'yes', 'guess', ?)`, ts); err == nil {
		t.Fatal("a proof the schema does not know was taken")
	}
}
