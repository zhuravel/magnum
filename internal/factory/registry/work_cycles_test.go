package registry_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// A fix cycle's local round is a review cycle of the PR's fix work (B2 of
// T5a's brief: review_cycles.task_id was NOT NULL): numbered within the
// work from 1, in the one id space the task's rounds use, so magnum's read
// by id finds either; a task's rounds never list it, it ends as theirs
// do, and no finding of the task's is seen in it. A work the registry does
// not hold has no round.
func TestAPRWorksLocalRoundsAreReviewCyclesOfItsOwn(t *testing.T) {
	t.Parallel()
	r, _ := openAt(t)
	ctx := t.Context()
	task := createTask(t, r, "PR-12401")
	tc, err := r.BeginCycle(ctx, task.ID, "aaa", "skill")
	if err != nil {
		t.Fatal(err)
	}
	w, err := r.EnsurePRWork(ctx, "example/app", 7)
	if err != nil {
		t.Fatal(err)
	}
	first, err := r.BeginWorkCycle(ctx, w.ID, "bbb", "skill")
	if err != nil {
		t.Fatalf("BeginWorkCycle: %v", err)
	}
	if first.WorkID != w.ID || first.TaskID != 0 || first.N != 1 || first.ID <= tc.ID || first.HeadBefore != "bbb" || first.SkillHash != "skill" {
		t.Fatalf("the work's first round = %+v, want round 1 of work %d after the task's cycle %d", first, w.ID, tc.ID)
	}
	if err := r.EndCycle(ctx, first.ID, "bbb", "", registry.ExitClean, 0); err != nil {
		t.Fatalf("EndCycle of the work's round: %v", err)
	}
	second, err := r.BeginWorkCycle(ctx, w.ID, "ccc", "skill")
	if err != nil || second.N != 2 {
		t.Fatalf("the work's second round = %+v, %v; want round 2", second, err)
	}
	got, err := r.WorkCycles(ctx, w.ID)
	if err != nil || len(got) != 2 || got[0].ID != first.ID || got[0].Exit != registry.ExitClean || got[1].ID != second.ID {
		t.Fatalf("WorkCycles = %+v, %v; want its two rounds, the first ended clean", got, err)
	}
	if cs, err := r.Cycles(ctx, task.ID); err != nil || len(cs) != 1 || cs[0].ID != tc.ID || cs[0].WorkID != 0 {
		t.Fatalf("the task's Cycles = %+v, %v; want its own round alone", cs, err)
	}
	if _, err := r.SeeFinding(ctx, first.ID, registry.Finding{Fingerprint: "f1"}); err == nil {
		t.Error("SeeFinding took a finding of a task in a PR work's round")
	}
	if _, err := r.BeginWorkCycle(ctx, w.ID+100, "ddd", "skill"); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("BeginWorkCycle of a work the registry does not hold: %v, want ErrNotFound", err)
	}
}

// The local rounds in flight are the review cycles that have not ended, a
// task's and a PR work's alike, in the order they began: a round that runs,
// or one set aside to run again in its cycle. The factory's sweep of the
// local rounds' report folders keeps theirs.
func TestOpenCyclesAreTheRoundsThatHaveNotEnded(t *testing.T) {
	t.Parallel()
	r, _ := openAt(t)
	ctx := t.Context()
	task := createTask(t, r, "PR-12402")
	ended, err := r.BeginCycle(ctx, task.ID, "aaa", "skill")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.EndCycle(ctx, ended.ID, "aaa", "", "", 0); err != nil {
		t.Fatal(err)
	}
	running, err := r.BeginCycle(ctx, task.ID, "aaa", "skill")
	if err != nil {
		t.Fatal(err)
	}
	w, err := r.EnsurePRWork(ctx, "example/app", 8)
	if err != nil {
		t.Fatal(err)
	}
	fix, err := r.BeginWorkCycle(ctx, w.ID, "bbb", "skill")
	if err != nil {
		t.Fatal(err)
	}
	open, err := r.OpenCycles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 2 || open[0].ID != running.ID || open[0].TaskID != task.ID || open[1].ID != fix.ID || open[1].WorkID != w.ID {
		t.Fatalf("OpenCycles = %+v, want the task's running round %d and the work's %d", open, running.ID, fix.ID)
	}
}

// Migration 10 rebuilds review_cycles on a file an older binary left: its
// task's rounds keep their ids, numbers, heads, ends and exits, and a PR
// work's round takes the next id; a row of neither a task nor a work, or
// of both, is refused.
func TestTheWorkCyclesMigrationKeepsTheTasksRounds(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "factory.db")
	writeVersion9(t, path)
	r, err := registry.Open(path, registry.Options{})
	if err != nil {
		t.Fatalf("Open of a version 9 file: %v", err)
	}
	defer r.Close()
	ctx := t.Context()
	cs, err := r.Cycles(ctx, 1)
	if err != nil || len(cs) != 2 || cs[0].ID != 5 || cs[0].N != 1 || cs[0].Exit != "" || cs[0].Ended.IsZero() || cs[1].ID != 6 ||
		cs[1].HeadBefore != "b2" || cs[1].Exit != registry.ExitClean {
		t.Fatalf("the task's rounds after the migration = %+v, %v", cs, err)
	}
	w, err := r.EnsurePRWork(ctx, "example/app", 7)
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.BeginWorkCycle(ctx, w.ID, "c3", "skill")
	if err != nil || c.ID != 7 || c.N != 1 {
		t.Fatalf("the work's first round = %+v, %v; want id 7, round 1", c, err)
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ts := store.FormatTime(t0)
	for _, q := range []string{
		"INSERT INTO review_cycles (n, started_at) VALUES (1, '" + ts + "')",
		"INSERT INTO review_cycles (task_id, pr_work_id, n, started_at) VALUES (1, 1, 9, '" + ts + "')",
	} {
		if _, err := db.ExecContext(ctx, q); err == nil {
			t.Errorf("%s: taken", q)
		}
	}
}

// writeVersion9 writes a factory registry at migration 9 with task 1 and
// its two rounds, ids 5 and 6, the second ended clean.
func writeVersion9(t *testing.T, path string) {
	t.Helper()
	ctx := t.Context()
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(OFF)&_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for v := 1; v <= 9; v++ {
		if _, err := tx.ExecContext(ctx, registry.MigrationSQLForTest(v)); err != nil {
			t.Fatalf("migration %d: %v", v, err)
		}
	}
	ts := store.FormatTime(t0)
	for _, q := range []string{
		"PRAGMA user_version = 9",
		`INSERT INTO tasks (id, jira_key, kind, repo, title, state, created_at, updated_at)
			VALUES (1, 'PR-12402', 'bug', 'example/app', 'First', 'active', '` + ts + `', '` + ts + `')`,
		`INSERT INTO review_cycles (id, task_id, n, head_before, head_after, started_at, ended_at, exit)
			VALUES (5, 1, 1, 'b1', 'b2', '` + ts + `', '` + ts + `', '')`,
		`INSERT INTO review_cycles (id, task_id, n, head_before, head_after, started_at, ended_at, exit)
			VALUES (6, 1, 2, 'b2', 'b2', '` + ts + `', '` + ts + `', 'clean')`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
