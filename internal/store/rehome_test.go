package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/sqlitetest"
)

const (
	macData    = "/Users/alice/.local/share/magnum"
	serverData = "/home/magnum/.local/share/magnum"
)

var rehomeMaps = []PrefixMap{{From: macData, To: serverData}}

// MapPath replaces the prefix of the longest map that holds a path, and
// only a whole parent: a sibling that shares the prefix's letters keeps
// its path.
func TestMapPathReplacesTheLongestWholePrefix(t *testing.T) {
	maps := []PrefixMap{{From: "/Users/alice", To: "/home/alice"}, {From: "/Users/alice/.local/share/magnum", To: "/srv/data"}}
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"/Users/alice/.local/share/magnum/reviews/r1", "/srv/data/reviews/r1", true},
		{"/Users/alice/.local/share/magnum", "/srv/data", true},
		{"/Users/alice/.local/share/magnum2/x", "/home/alice/.local/share/magnum2/x", true},
		{"/Users/alice/Projects", "/home/alice/Projects", true},
		{"/Users/alicex/y", "/Users/alicex/y", false},
		{"relative/path", "relative/path", false},
	} {
		got, ok := MapPath(c.in, maps)
		if got != c.want || ok != c.ok {
			t.Errorf("MapPath(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// rehomeSeed is a registry as a Mac leaves it: live and parked sessions
// with the ids of its pane server and its paths, a claimed pool slot, a
// busy per-PR worktree, an external slot, the data dir's paths in the
// report, proposal and critique columns, the pane binding and its moves,
// the drain record and a request that waits.
type rehomeSeed struct {
	live, parked, closed Session
	pool, perPR, ext     Slot
	poolA, perPRA        Assignment
	runID                string
	learnID, notesID     int64
	request              int64
}

func seedMacRegistry(t *testing.T, st *Store) rehomeSeed {
	t.Helper()
	ctx := context.Background()
	repo := mustRepo(t, st)
	pr1 := mustPR(t, st, repo.ID, 1, PRReviewing)
	pr2 := mustPR(t, st, repo.ID, 2, PRReviewing)
	var s rehomeSeed
	var err error
	scratch := "/Volumes/Work/.ms/r/x1"
	env := map[string]string{"TMPDIR": scratch, "MAGNUM_REPORT_DIR": macData + "/reviews/1/r1", "MAGNUM_PR_URL": "https://example.com/pull/1"}
	if s.live, err = st.CreateSession(ctx, Session{PRID: pr1.ID, Role: RoleJudge, HerdrPaneID: new("w1:p1"), HerdrWorkspaceID: new("w1"),
		Cwd: new("/Volumes/Work/Projects/talkable.review1"), Env: env, State: SessionLive}); err != nil {
		t.Fatal(err)
	}
	if s.parked, err = st.CreateSession(ctx, Session{PRID: pr1.ID, Role: RoleClaude, HerdrPaneID: new("w1:p2"), State: SessionParked,
		Env: map[string]string{"MAGNUM_HOME": macData}}); err != nil {
		t.Fatal(err)
	}
	if s.closed, err = st.CreateSession(ctx, Session{PRID: pr2.ID, Role: RoleJudge, State: SessionClosed, Cwd: new(macData + "/learn/wt/1")}); err != nil {
		t.Fatal(err)
	}
	s.pool = mustSlot(t, st, "review1", SlotFree)
	if _, err := st.AssignSlot(ctx, pr1.ID, s.pool.ID); err != nil {
		t.Fatal(err)
	}
	if s.poolA, err = st.OpenAssignmentBySlot(ctx, s.pool.ID); err != nil {
		t.Fatal(err)
	}
	if s.perPR, err = st.CreateSlot(ctx, Slot{Name: "talkable-pr-2", RepoFullName: "talkable/talkable", Kind: SlotKindPerPR,
		Path: "/Volumes/Work/Projects/clones/talkable-pr-2", MainClone: "/Users/alice/Projects/talkable", State: SlotBusy, PRID: &pr2.ID}); err != nil {
		t.Fatal(err)
	}
	if s.perPRA, err = st.OpenAssignment(ctx, Assignment{PRID: pr2.ID, SlotID: s.perPR.ID, Path: s.perPR.Path}); err != nil {
		t.Fatal(err)
	}
	if s.ext, err = st.CreateSlot(ctx, Slot{Name: "mine", RepoFullName: "talkable/talkable", Kind: SlotKindExternal,
		Path: "/Users/alice/Projects/mine", MainClone: "/Users/alice/Projects/talkable", State: SlotObserved}); err != nil {
		t.Fatal(err)
	}
	run, err := st.CreateRun(ctx, Run{PRID: pr1.ID, Round: 1, Role: RoleJudge, SessionID: &s.live.ID, Kind: RunInitial, TargetSHA: "sha-1",
		Identity: "talkable-app", ReviewerLogin: "rev-ann", State: RunEnded, ReportPath: new(macData + "/reviews/1/r1"), PromptText: "p"})
	if err != nil {
		t.Fatal(err)
	}
	s.runID = run.ID
	lp, err := st.CreateLearnProposal(ctx, LearnProposalInput{Trigger: "evidence", BaseSHA: "b", Branch: "learn/1", State: LearnGating,
		Scratch: macData + "/learn/scratch/1", RunDir: macData + "/learn/runs/1"})
	if err != nil {
		t.Fatal(err)
	}
	s.learnID = lp.ID
	res, err := st.db.ExecContext(ctx, `INSERT INTO notes_proposals (repo_id, kind, state, scratch, created_at) VALUES (?, 'curation', ?, ?, ?)`,
		repo.ID, ProposalPending, macData+"/notes/scratch/1", FormatTime(t0))
	if err != nil {
		t.Fatal(err)
	}
	s.notesID, _ = res.LastInsertId()
	if _, err := st.db.ExecContext(ctx, `INSERT INTO notes_critiques (proposal_id, repo_id, run_id, run_dir, started_at) VALUES (?, ?, 'c1', ?, ?)`,
		s.notesID, repo.ID, macData+"/notes/critic/c1", FormatTime(t0)); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		KVHerdrPanes:                 `{"backend":"herdr-core","name":"reviews","socket":"/Users/alice/.local/state/herdr-core/magnum/magnum.sock","instance":"i-1"}`,
		KVRoutedPanes("rex"):         `{"backend":"rex","socket":"/tmp/x.sock"}`,
		"herdr.panes_move":           `{"to":"x"}`,
		"herdr.panes_move.alice":     `{"to":"y"}`,
		"daemon.reboot_drain":        `{"boot":"b1","keep":true}`,
		"herdr.up":                   "1",
		"pr.1.codex_flag":            "1",
		"herdr.panesX":               "kept: no glob of the rehome names it",
		"daemon.reboot_drain_ack":    "a",
		"herdr.panes_movement.notes": "kept as well",
	} {
		if err := st.SetKV(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	if s.request, err = st.EnqueueRequest(ctx, "review", map[string]string{"pr": "1"}); err != nil {
		t.Fatal(err)
	}
	return s
}

const serverPanes = `{"backend":"herdr-core","name":"reviews","socket":"/run/user/1001/herdr-core/magnum.sock"}`

var rehomeDropKV = []string{"herdr.panes.*", "herdr.panes_move", "herdr.panes_move.*"}

func forwardPlan() RehomePlan {
	return RehomePlan{Maps: rehomeMaps, EnvPathKeys: []string{"TMPDIR", "MAGNUM_REPORT_DIR", "MAGNUM_HOME"},
		Panes: serverPanes, DropKV: rehomeDropKV, From: macData, To: serverData}
}

// The forward rehome, on a registry a Mac leaves: every pane id forgotten
// (live sessions lost), the routed bindings and moves dropped, the
// server's binding recorded, the pool and per-PR slots removed with their
// assignments closed (the external one kept), the data dir's paths moved
// in every column and pane variable that holds one, the request failed,
// the drain record and the PR's Codex mark kept; one event per table and
// the record of the rehome. Run again, it changes nothing.
func TestRehomeMovesAMacRegistryToTheServer(t *testing.T) {
	st, c := newStore(t)
	ctx := context.Background()
	s := seedMacRegistry(t, st)
	c.Add(time.Minute)

	counts, err := st.Rehome(ctx, forwardPlan())
	if err != nil {
		t.Fatal(err)
	}
	byTable := map[string]int64{}
	for _, n := range counts {
		byTable[n.Table+": "+n.What] = n.Rows
	}
	want := map[string]int64{
		"sessions: pane ids forgotten (live ones lost)":         2,
		"kv: bindings and moves of panes dropped":               3,
		"kv: herdr.panes set":                                   1,
		"assignments: open ones closed":                         2,
		"slots: marked removed (no folder or database touched)": 2,
		"runs: report_path rewritten":                           1,
		"notes_proposals: scratch rewritten":                    1,
		"learn_proposals: scratch rewritten":                    1,
		"learn_proposals: run_dir rewritten":                    1,
		"notes_critiques: run_dir rewritten":                    1,
		"sessions: cwd rewritten":                               1,
		"sessions: env_json paths rewritten":                    2,
		"requests: pending ones failed":                         1,
	}
	for k, v := range want {
		if byTable[k] != v {
			t.Errorf("%s = %d, want %d (all: %v)", k, byTable[k], v, byTable)
		}
	}
	if len(byTable) != len(want) {
		t.Errorf("counts = %v, want only %v", byTable, want)
	}

	live, _ := st.SessionByID(ctx, s.live.ID)
	if live.State != SessionLost || live.HerdrPaneID != nil || live.HerdrWorkspaceID != nil {
		t.Errorf("live session = %s %v %v, want lost with no ids", live.State, live.HerdrPaneID, live.HerdrWorkspaceID)
	}
	if live.Env["TMPDIR"] != "/Volumes/Work/.ms/r/x1" || live.Env["MAGNUM_REPORT_DIR"] != serverData+"/reviews/1/r1" ||
		live.Env["MAGNUM_PR_URL"] != "https://example.com/pull/1" {
		t.Errorf("live env = %v: only the data dir's paths move", live.Env)
	}
	if Deref(live.Cwd) != "/Volumes/Work/Projects/talkable.review1" {
		t.Errorf("live cwd = %v: a path under no map stays", Deref(live.Cwd))
	}
	parked, _ := st.SessionByID(ctx, s.parked.ID)
	if parked.State != SessionParked || parked.HerdrPaneID != nil || parked.Env["MAGNUM_HOME"] != serverData {
		t.Errorf("parked session = %+v, want parked with no ids and the server's MAGNUM_HOME", parked)
	}
	closed, _ := st.SessionByID(ctx, s.closed.ID)
	if Deref(closed.Cwd) != serverData+"/learn/wt/1" {
		t.Errorf("closed cwd = %v", Deref(closed.Cwd))
	}

	for _, id := range []int64{s.pool.ID, s.perPR.ID} {
		sl, _ := st.SlotByID(ctx, id)
		if sl.State != SlotRemoved || sl.PRID != nil || sl.Pinned || sl.Path == "" {
			t.Errorf("slot %s = %s pr %v, want removed, its path kept (%s)", sl.Name, sl.State, sl.PRID, sl.Path)
		}
	}
	if ext, _ := st.SlotByID(ctx, s.ext.ID); ext.State != SlotObserved {
		t.Errorf("external slot = %s, want observed", ext.State)
	}
	for _, id := range []int64{s.pool.ID, s.perPR.ID} {
		if a, err := st.OpenAssignmentBySlot(ctx, id); err == nil {
			t.Errorf("slot %d still has the open assignment %+v", id, a)
		}
	}
	run, _ := st.RunByID(ctx, s.runID)
	if Deref(run.ReportPath) != serverData+"/reviews/1/r1" {
		t.Errorf("report path = %v", Deref(run.ReportPath))
	}
	var lScratch, lRun, nScratch, cRun string
	_ = st.db.QueryRowContext(ctx, "SELECT scratch, run_dir FROM learn_proposals WHERE id = ?", s.learnID).Scan(&lScratch, &lRun)
	_ = st.db.QueryRowContext(ctx, "SELECT scratch FROM notes_proposals WHERE id = ?", s.notesID).Scan(&nScratch)
	_ = st.db.QueryRowContext(ctx, "SELECT run_dir FROM notes_critiques").Scan(&cRun)
	if lScratch != serverData+"/learn/scratch/1" || lRun != serverData+"/learn/runs/1" || nScratch != serverData+"/notes/scratch/1" ||
		cRun != serverData+"/notes/critic/c1" {
		t.Errorf("proposal paths = %s %s %s %s", lScratch, lRun, nScratch, cRun)
	}
	var lState, nState string
	_ = st.db.QueryRowContext(ctx, "SELECT state FROM learn_proposals WHERE id = ?", s.learnID).Scan(&lState)
	_ = st.db.QueryRowContext(ctx, "SELECT state FROM notes_proposals WHERE id = ?", s.notesID).Scan(&nState)
	if lState != LearnGating || nState != ProposalPending {
		t.Errorf("proposals = %s, %s: the forward rehome leaves their states", lState, nState)
	}

	for k, want := range map[string]string{
		KVHerdrPanes: serverPanes, "daemon.reboot_drain": `{"boot":"b1","keep":true}`, "pr.1.codex_flag": "1",
		"herdr.panesX": "kept: no glob of the rehome names it", "herdr.panes_movement.notes": "kept as well",
	} {
		if v, ok, _ := st.GetKV(ctx, k); !ok || v != want {
			t.Errorf("kv %s = %q, %v; want %q", k, v, ok, want)
		}
	}
	for _, k := range []string{KVRoutedPanes("rex"), "herdr.panes_move", "herdr.panes_move.alice"} {
		if _, ok, _ := st.GetKV(ctx, k); ok {
			t.Errorf("kv %s survived the rehome", k)
		}
	}
	reqs, _ := st.RequestsSince(ctx, "review", t0)
	if len(reqs) != 1 || reqs[0].State != RequestFailed || !strings.Contains(Deref(reqs[0].Result), "another machine") {
		t.Errorf("request = %+v, want failed", reqs)
	}

	events := rehomeEvents(t, st)
	tables := []string{}
	for _, e := range events {
		var d struct {
			Table string `json:"table"`
		}
		_ = json.Unmarshal(e.Data, &d)
		tables = append(tables, d.Table)
	}
	slices.Sort(tables)
	wantTables := []string{"assignments", "kv", "learn_proposals", "notes_critiques", "notes_proposals", "requests", "runs", "sessions", "slots"}
	if !slices.Equal(tables, wantTables) {
		t.Errorf("event tables = %v, want one each of %v", tables, wantTables)
	}
	rec, ok, writes, err := st.RehomeWrites(ctx)
	if err != nil || !ok || rec.From != macData || rec.To != serverData || writes != 0 {
		t.Errorf("RehomeWrites = %+v, %v, %d, %v", rec, ok, writes, err)
	}

	c.Add(time.Minute)
	again, err := st.Rehome(ctx, forwardPlan())
	if err != nil || len(again) != 0 {
		t.Fatalf("second rehome = %v, %v; want no change", again, err)
	}
	if n := len(rehomeEvents(t, st)); n != len(events) {
		t.Errorf("a second rehome wrote %d events more", n-len(events))
	}
	if rec2, _, _, _ := st.RehomeWrites(ctx); !rec2.At.Equal(rec.At) {
		t.Errorf("a second rehome that changed nothing rewrote the record: %v, was %v", rec2.At, rec.At)
	}
}

func rehomeEvents(t *testing.T, st *Store) []Event {
	t.Helper()
	rows, err := st.db.QueryContext(context.Background(), "SELECT kind, message, COALESCE(data_json, '') FROM events WHERE kind = ? ORDER BY id", KindRehome)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var data string
		if err := rows.Scan(&e.Kind, &e.Message, &data); err != nil {
			t.Fatal(err)
		}
		e.Data = json.RawMessage(data)
		out = append(out, e)
	}
	return out
}

// After a rehome, the rows a daemon writes (a session it starts) count as
// writes since: a rehome run then again is refused by the CLI.
func TestRehomeWritesCountsTheRowsADaemonWroteSince(t *testing.T) {
	st, c := newStore(t)
	ctx := context.Background()
	s := seedMacRegistry(t, st)
	if _, ok, _, err := st.RehomeWrites(ctx); ok || err != nil {
		t.Fatalf("no rehome yet: %v, %v", ok, err)
	}
	if _, err := st.Rehome(ctx, forwardPlan()); err != nil {
		t.Fatal(err)
	}
	c.Add(time.Minute)
	if _, err := st.CreateSession(ctx, Session{PRID: s.live.PRID, Role: RoleJudge, State: SessionStarting}); err != nil {
		t.Fatal(err)
	}
	if _, ok, n, err := st.RehomeWrites(ctx); !ok || n != 1 || err != nil {
		t.Fatalf("RehomeWrites = %v, %d, %v; want the one session", ok, n, err)
	}
}

// The reverse: the frozen registry's slots and open assignments come back
// over the rows of their ids (their values' types kept), the slots the
// server added are removed, the server's open assignments closed, the
// learn proposals that would land by themselves held and the notes
// proposals that wait expired.
func TestRehomeRestoresTheFrozenSlotsAndHoldsTheProposals(t *testing.T) {
	frozen, _ := newStore(t)
	ctx := context.Background()
	s := seedMacRegistry(t, frozen)
	restore, err := ReadSlotRestore(ctx, frozen.DB())
	if err != nil {
		t.Fatal(err)
	}
	if len(restore.Slots) != 3 || len(restore.Assignments) != 2 {
		t.Fatalf("restore = %d slots, %d assignments", len(restore.Slots), len(restore.Assignments))
	}

	st, c := newStore(t)
	seedMacRegistry(t, st)
	if _, err := st.Rehome(ctx, forwardPlan()); err != nil {
		t.Fatal(err)
	}
	c.Add(time.Hour)
	// The server revives review1 at its own path and adds review2.
	if _, err := st.db.ExecContext(ctx, "UPDATE slots SET state = ?, path = ? WHERE id = ?", SlotFree, "/home/magnum/work/talkable.review1", s.pool.ID); err != nil {
		t.Fatal(err)
	}
	r2, err := st.CreateSlot(ctx, Slot{Name: "review2", RepoFullName: "talkable/talkable", Kind: SlotKindPool,
		Path: "/home/magnum/work/talkable.review2", MainClone: "/home/magnum/Projects/talkable", State: SlotFree})
	if err != nil {
		t.Fatal(err)
	}
	pr3 := mustPR(t, st, *mustRepoID(t, st), 3, PRReviewing)
	if _, err := st.AssignSlot(ctx, pr3.ID, r2.ID); err != nil {
		t.Fatal(err)
	}

	back := RehomePlan{Maps: []PrefixMap{{From: serverData, To: macData}}, Restore: &restore, HoldProposals: true,
		DropKV: rehomeDropKV, Panes: `{"backend":"herdr-core","name":"reviews","socket":"/Users/alice/.local/state/herdr-core/magnum/magnum.sock"}`,
		From: serverData, To: macData}
	counts, err := st.Rehome(ctx, back)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, n := range counts {
		got[n.Table+": "+n.What] = n.Rows
	}
	for k, v := range map[string]int64{
		"slots: restored from the frozen registry":                                     2, // the external one never changed
		"slots: of this registry's own marked removed (no folder or database touched)": 1,
		"assignments: open ones closed":                                                1,
		"assignments: open ones of the frozen registry restored":                       2,
		"learn_proposals: held for the operator":                                       1,
		"notes_proposals: waiting ones expired":                                        1,
	} {
		if got[k] != v {
			t.Errorf("%s = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
	pool, _ := st.SlotByID(ctx, s.pool.ID)
	if pool.State != SlotClaimed || pool.Path != "/tmp/talkable.review1" || Deref(pool.PRID) != s.poolA.PRID {
		t.Errorf("review1 = %s %s %v, want the frozen row", pool.State, pool.Path, pool.PRID)
	}
	if sl, _ := st.SlotByID(ctx, r2.ID); sl.State != SlotRemoved || sl.PRID != nil {
		t.Errorf("the server's review2 = %s pr %v, want removed", sl.State, sl.PRID)
	}
	if a, err := st.OpenAssignmentBySlot(ctx, s.pool.ID); err != nil || a.ID != s.poolA.ID {
		t.Errorf("review1's assignment = %+v, %v; want %d open again", a, err, s.poolA.ID)
	}
	if _, err := st.OpenAssignmentBySlot(ctx, r2.ID); err == nil {
		t.Errorf("the server's assignment stayed open")
	}
	var types string
	_ = st.db.QueryRowContext(ctx, "SELECT typeof(name) || typeof(pinned) || typeof(pr_id) || typeof(created_at) FROM slots WHERE id = ?", s.pool.ID).Scan(&types)
	if types != "textintegerintegertext" {
		t.Errorf("restored column types = %s", types)
	}
	var lState, nState, nBy string
	_ = st.db.QueryRowContext(ctx, "SELECT state FROM learn_proposals WHERE id = ?", s.learnID).Scan(&lState)
	_ = st.db.QueryRowContext(ctx, "SELECT state, decided_by FROM notes_proposals WHERE id = ?", s.notesID).Scan(&nState, &nBy)
	if lState != LearnHeld || nState != ProposalExpired || nBy != DecidedByMagnum {
		t.Errorf("proposals = %s, %s by %s; want held, expired by magnum", lState, nState, nBy)
	}
	if again, err := st.Rehome(ctx, back); err != nil || len(again) != 0 {
		t.Fatalf("second reverse = %v, %v; want no change", again, err)
	}
}

func mustRepoID(t *testing.T, st *Store) *int64 {
	t.Helper()
	var id int64
	if err := st.db.QueryRowContext(context.Background(), "SELECT id FROM repos LIMIT 1").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return &id
}

// The reads of the reverse's check: a freshly migrated schema equals this
// registry's, a trigger is extra, SQLite finds the file whole, the paths
// and pane variables come with where they are.
func TestRehomeCheckReadsTheSchemaThePathsAndTheEnv(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	seedMacRegistry(t, st)
	fresh, err := FreshSchema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := SchemaObjects(ctx, st.DB())
	if err != nil {
		t.Fatal(err)
	}
	if d := SchemaDiff(got, fresh); len(d) != 0 {
		t.Fatalf("a migrated registry differs from a fresh one: %v", d)
	}
	if _, err := st.db.ExecContext(ctx, "CREATE TRIGGER t1 AFTER INSERT ON kv BEGIN SELECT 1; END"); err != nil {
		t.Fatal(err)
	}
	got, _ = SchemaObjects(ctx, st.DB())
	if d := SchemaDiff(got, fresh); !slices.Equal(d, []string{`extra trigger "t1"`}) {
		t.Fatalf("diff = %v, want the extra trigger", d)
	}
	if err := IntegrityCheck(ctx, st.DB()); err != nil {
		t.Fatal(err)
	}
	paths, err := ReadPaths(ctx, st.DB(), []string{"TMPDIR", "MAGNUM_HOME"})
	if err != nil {
		t.Fatal(err)
	}
	var where []string
	for _, p := range paths {
		where = append(where, p.Table+"."+p.Column+"="+p.Value)
	}
	for _, w := range []string{
		"runs.report_path=" + macData + "/reviews/1/r1", "sessions.env_json:TMPDIR=/Volumes/Work/.ms/r/x1",
		"sessions.env_json:MAGNUM_HOME=" + macData, "assignments.path=/tmp/talkable.review1", "learn_proposals.run_dir=" + macData + "/learn/runs/1",
	} {
		if !slices.Contains(where, w) {
			t.Errorf("ReadPaths lacks %s: %v", w, where)
		}
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE sessions SET env_json = '{"A":1}' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	envs, err := ReadSessionEnvs(ctx, st.DB())
	if err != nil || len(envs) != 2 || envs[0].Bad == "" || envs[1].Env["MAGNUM_HOME"] != macData {
		t.Fatalf("ReadSessionEnvs = %+v, %v", envs, err)
	}
}

// A trigger or a view written straight into sqlite_master under a name of
// SQLite's own (sqlite_*, which CREATE refuses but writable_schema lets in)
// is extra like any other: it would fire on the reverse's own writes. What
// SQLite makes by itself (ANALYZE's statistics) is no difference, and a
// name or a type the copy chose is quoted.
func TestSchemaObjectsNamesATriggerOrViewUnderSQLitesPrefix(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	fresh, err := FreshSchema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, "ANALYZE"); err != nil {
		t.Fatal(err)
	}
	got, err := SchemaObjects(ctx, st.DB())
	if err != nil {
		t.Fatal(err)
	}
	if d := SchemaDiff(got, fresh); len(d) != 0 {
		t.Fatalf("after ANALYZE: diff = %v, want none", d)
	}
	plantSchema(t, st.DB(),
		`('trigger', 'sqlite_evil', 'slots', 0, 'CREATE TRIGGER sqlite_evil AFTER UPDATE ON slots BEGIN UPDATE sessions SET env_json = ''{}''; END')`,
		`('view', 'sqlite_v', 'sqlite_v', 0, 'CREATE VIEW sqlite_v AS SELECT 1')`)
	got, _ = SchemaObjects(ctx, st.DB())
	want := []string{`extra trigger "sqlite_evil"`, `extra view "sqlite_v"`}
	if d := SchemaDiff(got, fresh); !slices.Equal(d, want) {
		t.Fatalf("diff = %q, want %q", d, want)
	}
	odd := []SchemaObject{{Type: "odd\nkind", Name: "x\ny"}}
	if d := SchemaDiff(odd, nil); !slices.Equal(d, []string{`extra "odd\nkind" "x\ny"`}) {
		t.Fatalf("diff = %q, want the copy's type and name quoted", d)
	}
}

// A table named as one of SQLite's own is skipped only when its SQL, its
// blanks collapsed, makes an ordinary table: a virtual one under such a
// name, however its SQL is spaced or commented, is compared, and extra.
func TestSchemaObjectsComparesAVirtualTableUnderSQLitesOwnName(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	fresh, err := FreshSchema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plantSchema(t, st.DB(),
		`('table', 'sqlite_stat2', 'sqlite_stat2', 0, 'CREATE  VIRTUAL TABLE sqlite_stat2 USING fts5(x)')`,
		`('table', 'sqlite_stat3', 'sqlite_stat3', 0, 'CREATE/**/VIRTUAL TABLE sqlite_stat3 USING fts5(x)')`,
		`('table', 'sqlite_stat4', 'sqlite_stat4', 0, 'create   table sqlite_stat4(tbl,idx,neq,nlt,ndlt,sample)')`)
	got, err := SchemaObjects(ctx, st.DB())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`extra table "sqlite_stat2"`, `extra table "sqlite_stat3"`}
	if d := SchemaDiff(got, fresh); !slices.Equal(d, want) {
		t.Fatalf("diff = %q, want %q", d, want)
	}
}

// The reverse checks a PATH folder by folder with the maps applied, and
// the rehome stores it so: each folder under a map's prefix is moved, the
// others stay.
func TestRehomeMapsAPATHFolderByFolder(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	s := seedMacRegistry(t, st)
	path := "/Users/alice/.local/bin:" + macData + "/shims:/usr/bin:/Users/alicex/bin"
	if _, err := st.db.ExecContext(ctx, "UPDATE sessions SET env_json = json_set(env_json, '$.PATH', ?) WHERE id = ?", path, s.parked.ID); err != nil {
		t.Fatal(err)
	}
	maps := []PrefixMap{{From: macData, To: serverData}, {From: "/Users/alice", To: "/home/magnum"}}
	if _, err := st.Rehome(ctx, RehomePlan{Maps: maps, EnvPathKeys: []string{"MAGNUM_HOME"}, EnvListKeys: []string{"PATH"},
		From: macData, To: serverData}); err != nil {
		t.Fatal(err)
	}
	got, err := st.SessionByID(ctx, s.parked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := "/home/magnum/.local/bin:" + serverData + "/shims:/usr/bin:/Users/alicex/bin"; got.Env["PATH"] != want {
		t.Fatalf("PATH = %q, want %q", got.Env["PATH"], want)
	}
	if got.Env["MAGNUM_HOME"] != serverData {
		t.Fatalf("MAGNUM_HOME = %q", got.Env["MAGNUM_HOME"])
	}
}

// plantSchema writes rows straight into db's sqlite_master with
// writable_schema, as a hostile copy can, and bumps the schema version so
// every connection reads them.
func plantSchema(t *testing.T, db *sql.DB, rows ...string) {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var v int
	if err := conn.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	stmts := []string{"PRAGMA writable_schema = ON"}
	for _, r := range rows {
		stmts = append(stmts, "INSERT INTO sqlite_master (type, name, tbl_name, rootpage, sql) VALUES "+r)
	}
	stmts = append(stmts, fmt.Sprintf("PRAGMA schema_version = %d", v+1), "PRAGMA writable_schema = OFF")
	for _, q := range stmts {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// OpenReadOnly reads a file with trusted_schema off and writes nothing.
func TestOpenReadOnlyTrustsNoSchemaAndWritesNothing(t *testing.T) {
	image, err := migratedImage()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "magnum.db")
	if err := os.WriteFile(path, sqlitetest.FileImage(image), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var trusted int
	if err := db.QueryRowContext(context.Background(), "PRAGMA trusted_schema").Scan(&trusted); err != nil || trusted != 0 {
		t.Fatalf("trusted_schema = %d, %v", trusted, err)
	}
	if _, err := db.ExecContext(context.Background(), "INSERT INTO kv (key, value, updated_at) VALUES ('a', 'b', 'c')"); err == nil {
		t.Fatal("a write through OpenReadOnly passed")
	}
	if _, err := OpenReadOnly(path + ".absent"); err == nil {
		t.Fatal("OpenReadOnly opened an absent file")
	}
}
