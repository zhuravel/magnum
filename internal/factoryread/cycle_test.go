package factoryread

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/paths"
)

func endedCycle(id, task, n, before, after, skill, exit string) string {
	return `INSERT INTO review_cycles (id, task_id, n, head_before, head_after, skill_hash, started_at, ended_at, exit) VALUES (` + id + `, ` + task +
		`, ` + n + `, '` + before + `', '` + after + `', '` + skill + `', '2026-11-15T09:00:00Z', '2026-11-15T09:40:00Z', '` + exit + `')`
}

// Magnum's re-review of a factory fix reads the local round its request
// names by the cycle's id, never by task: its task and number, its heads,
// its judge skill's hash, its times and its exit, clean only once it ended
// so; a cycle that runs is not clean. An id the registry does not hold is
// ErrNoCycle, a registry that is not there ErrNoRegistry, and one that is no
// database another error.
func TestCycleOfReadsTheLocalRoundByItsID(t *testing.T) {
	path := fixture(t, task("7"), endedCycle("41", "7", "2", cycleOne, cycleOne, "skillsum", "clean"),
		startedCycle("7", "3", approved, "2026-11-15T10:00:00Z"))
	ctx := context.Background()
	c, err := CycleOf(ctx, path, 41)
	if err != nil {
		t.Fatal(err)
	}
	want := ReviewCycle{ID: 41, TaskID: 7, N: 2, HeadBefore: cycleOne, HeadAfter: cycleOne, SkillHash: "skillsum",
		Started: time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC), Ended: time.Date(2026, 11, 15, 9, 40, 0, 0, time.UTC), Exit: "clean"}
	if !c.Started.Equal(want.Started) || !c.Ended.Equal(want.Ended) {
		t.Fatalf("times %v, %v, want %v, %v", c.Started, c.Ended, want.Started, want.Ended)
	}
	c.Started, c.Ended, want.Started, want.Ended = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	if c != want {
		t.Fatalf("cycle %+v, want %+v", c, want)
	}
	if c, err = CycleOf(ctx, path, 41); err != nil || !c.Clean() {
		t.Errorf("an ended clean cycle: clean %v, %v", c.Clean(), err)
	}
	running, err := CycleOf(ctx, path, 42)
	if err != nil || running.Clean() || !running.Ended.IsZero() || running.HeadBefore != approved {
		t.Errorf("the running cycle %+v, %v: not clean, no end", running, err)
	}
	if _, err := CycleOf(ctx, path, 99); !errors.Is(err, ErrNoCycle) {
		t.Errorf("an id the registry does not hold: %v, want ErrNoCycle", err)
	}
	if _, err := CycleOf(ctx, filepath.Join(t.TempDir(), "none.db"), 41); !errors.Is(err, ErrNoRegistry) {
		t.Errorf("no registry: %v, want ErrNoRegistry", err)
	}
	junk := filepath.Join(t.TempDir(), "factory.db")
	if err := os.WriteFile(junk, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CycleOf(ctx, junk, 41); err == nil || errors.Is(err, ErrNoCycle) || errors.Is(err, ErrNoRegistry) {
		t.Errorf("a file that is no database: %v, want a read error", err)
	}
}

// A fix cycle's local round is a cycle of the PR's fix work (B2 of T5a's
// brief): read by its id as a task's round is, it names its PR work and the
// PR (its repository and number), and its folder is the PR work's
// (Layout.FactoryPRWork), where its result and reports are; a task's round's
// folder is the task's directory.
func TestCycleOfReadsAPRWorksLocalRoundWithItsFolder(t *testing.T) {
	path := fixture(t, task("7"), endedCycle("41", "7", "2", cycleOne, cycleOne, "skillsum", "clean"),
		`INSERT INTO pr_work (id, repo, number, phase, cycle, created_at, updated_at)
			VALUES (3, 'talkable/talkable', 812, 'local_review', 1, '2026-11-15T09:00:00Z', '2026-11-15T09:00:00Z')`,
		`INSERT INTO review_cycles (id, pr_work_id, n, head_before, head_after, skill_hash, started_at, ended_at, exit)
			VALUES (42, 3, 1, '`+cycleOne+`', '`+cycleOne+`', 'skillsum', '2026-11-15T10:00:00Z', '2026-11-15T10:30:00Z', 'clean')`)
	ctx := context.Background()
	c, err := CycleOf(ctx, path, 42)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != 42 || c.TaskID != 0 || c.WorkID != 3 || c.Repo != "talkable/talkable" || c.Number != 812 || c.N != 1 || !c.Clean() {
		t.Fatalf("the PR work's round %+v: want cycle 42, round 1 of work 3 (talkable/talkable#812), clean", c)
	}
	l := paths.Layout{Home: "/m"}
	if got, want := c.Folder(l), l.FactoryPRWork("talkable/talkable", 812); got != want {
		t.Errorf("the PR work's round's folder %s, want %s", got, want)
	}
	tc, err := CycleOf(ctx, path, 41)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := tc.Folder(l), l.FactoryTaskDir(7); got != want || tc.WorkID != 0 || tc.Repo != "" {
		t.Errorf("the task's round %+v: folder %s, want %s", tc, got, want)
	}
}

// writeRound writes, in the task folder dir, round n's result as the
// factory keeps it (local-review-<n>.json) and the files of its report
// directory, which the result names.
func writeRound(t *testing.T, dir string, n int, files map[string]string) string {
	t.Helper()
	reports := filepath.Join(dir, "local-review", "1-abc", "reviews", "example", "shop", "9000111", cycleOne[:12])
	if err := os.MkdirAll(reports, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(reports, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := json.Marshal(map[string]any{"Outcome": "dry_run", "ReportDir": reports, "ResultFile": filepath.Join(reports, "codex-judge.json"),
		"Verdict": "clean", "Counts": []int{0, 0, 0, 1}, "Missing": []string{"codex-review"}, "Round": 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "local-review-"+strconv.Itoa(n)+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return reports
}

// A local round's files are read inside its folder: the result the factory
// kept (its outcome, verdict, counts and the reports it went without) and,
// in the report directory it names, the reviewers' reports asked for that
// are there, in that order, then the judge's result. A result that is
// missing or does not read, a report directory outside the folder, one
// without a reviewer's report or the judge's result, and a report that is no
// regular file are errors: such a round cannot be built on.
func TestRoundFilesOfReadsTheRoundsReportsInsideItsFolder(t *testing.T) {
	dir := t.TempDir()
	writeRound(t, dir, 2, map[string]string{"claude-review.md": "## Findings\nnone", "claude-simplify.md": "nothing", "codex-judge.json": `{"verdict":"clean"}`,
		"prepass.json": "{}"})
	got, err := RoundFilesOf(dir, 2, []string{"claude-review.md", "codex-review.md", "claude-simplify.md", "../escape.md"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != "dry_run" || got.Verdict != "clean" || got.Counts != [4]int{0, 0, 0, 1} || len(got.Missing) != 1 || got.Missing[0] != "codex-review" {
		t.Errorf("result %+v", got)
	}
	var names []string
	for _, r := range got.Reports {
		names = append(names, r.Name)
		if r.Judge != (r.Name == "codex-judge.json") {
			t.Errorf("report %s: judge %v", r.Name, r.Judge)
		}
	}
	if strings.Join(names, ",") != "claude-review.md,claude-simplify.md,codex-judge.json" {
		t.Errorf("reports %v, want the reviewers' that are there in order, then the judge's result", names)
	}
	if string(got.Reports[0].Data) != "## Findings\nnone" {
		t.Errorf("claude-review.md = %q", got.Reports[0].Data)
	}

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{"no result", func(t *testing.T, dir string) { t.Helper() }},
		{"a result that does not read", func(t *testing.T, dir string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, "local-review-2.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"a report directory outside the folder", func(t *testing.T, dir string) {
			t.Helper()
			b, _ := json.Marshal(map[string]any{"ReportDir": t.TempDir(), "ResultFile": "/x/codex-judge.json"})
			if err := os.WriteFile(filepath.Join(dir, "local-review-2.json"), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"no reviewer's report", func(t *testing.T, dir string) {
			t.Helper()
			writeRound(t, dir, 2, map[string]string{"codex-judge.json": "{}"})
		}},
		{"no judge's result", func(t *testing.T, dir string) {
			t.Helper()
			writeRound(t, dir, 2, map[string]string{"claude-review.md": "x"})
		}},
		{"a report that is no regular file", func(t *testing.T, dir string) {
			t.Helper()
			reports := writeRound(t, dir, 2, map[string]string{"codex-judge.json": "{}"})
			if err := os.Mkdir(filepath.Join(reports, "claude-review.md"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.setup(t, dir)
			if got, err := RoundFilesOf(dir, 2, []string{"claude-review.md"}); err == nil {
				t.Errorf("read %+v, want an error", got)
			}
		})
	}
}
