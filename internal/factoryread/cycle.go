package factoryread

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// ErrNoCycle is CycleOf's error when the factory's registry holds no review
// cycle of that id: the round the request named is gone.
var ErrNoCycle = errors.New("the factory's registry has no such review cycle")

// ReviewCycle is one round of the factory's local review (review_cycles) as
// magnum's re-review of a factory fix reads it, by its id (DECISIONS
// "Magnum's re-review of a factory fix builds on its local round"): the
// task it is of, or the PR work whose fix cycle ran it (WorkID, with the
// PR's repository and number: DECISIONS "A fix cycle's local rounds"), and
// its number in the task's loop or the work's rounds (N), the head it
// started on and the head it left, the SHA-256 of the judge skill it ran
// with, when it began and ended (Ended zero while it runs) and the loop's
// exit after it ("" when the loop went on).
type ReviewCycle struct {
	ID, TaskID, WorkID    int64
	Repo                  string
	Number                int
	N                     int
	HeadBefore, HeadAfter string
	SkillHash             string
	Started, Ended        time.Time
	Exit                  string
}

// Clean reports whether the round ended with the loop's exit clean
// (registry.ExitClean): the local review found nothing more to fix.
func (c ReviewCycle) Clean() bool { return !c.Ended.IsZero() && c.Exit == registry.ExitClean }

// Folder is where the factory keeps the round in layout l, the folder
// RoundFilesOf reads it in: its PR work's folder (Layout.FactoryPRWork) for
// a fix cycle's round, else its task's directory (Layout.FactoryTaskDir).
func (c ReviewCycle) Folder(l paths.Layout) string {
	if c.WorkID != 0 {
		return l.FactoryPRWork(c.Repo, c.Number)
	}
	return l.FactoryTaskDir(c.TaskID)
}

// CycleOf reads review cycle id of the factory's registry at path, read only.
// A registry that does not exist is ErrNoRegistry, one without the cycle
// ErrNoCycle, and one that cannot be read (not a database, a row whose time
// does not parse) another error.
func CycleOf(ctx context.Context, path string, id int64) (ReviewCycle, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return ReviewCycle{}, ErrNoRegistry
	} else if err != nil {
		return ReviewCycle{}, fmt.Errorf("the factory's registry: %w", err)
	}
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return ReviewCycle{}, fmt.Errorf("open the factory's registry: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	c := ReviewCycle{ID: id}
	var started string
	var ended, repo sql.NullString
	var task, work, number sql.NullInt64
	err = db.QueryRowContext(ctx, `SELECT c.task_id, c.pr_work_id, w.repo, w.number, c.n, c.head_before, c.head_after, c.skill_hash, c.started_at,
		c.ended_at, c.exit FROM review_cycles c LEFT JOIN pr_work w ON w.id = c.pr_work_id WHERE c.id = ?`, id).
		Scan(&task, &work, &repo, &number, &c.N, &c.HeadBefore, &c.HeadAfter, &c.SkillHash, &started, &ended, &c.Exit)
	c.TaskID, c.WorkID, c.Repo, c.Number = task.Int64, work.Int64, repo.String, int(number.Int64)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ReviewCycle{}, fmt.Errorf("review cycle %d: %w", id, ErrNoCycle)
	case err != nil:
		return ReviewCycle{}, fmt.Errorf("read review cycle %d of the factory's registry: %w", id, err)
	}
	if c.Started, err = store.ParseTime(started); err != nil {
		return ReviewCycle{}, fmt.Errorf("review cycle %d's start %q: %w", id, started, err)
	}
	if ended.Valid && ended.String != "" {
		if c.Ended, err = store.ParseTime(ended.String); err != nil {
			return ReviewCycle{}, fmt.Errorf("review cycle %d's end %q: %w", id, ended.String, err)
		}
	}
	return c, nil
}

// RoundReport is one file of a local round's report directory: its name
// there, its bytes, and whether it is the round's judge's result.
type RoundReport struct {
	Name  string
	Data  []byte
	Judge bool
}

// RoundFiles is what a local round left in its folder: the result the
// factory keeps of it (the round's outcome, the judge's verdict, its
// findings' counts by priority, P0 to P3, and the reviewer roles whose
// report the judge went without) and the round's reports (RoundReport),
// the reviewers' first, in the order asked, then the judge's result.
type RoundFiles struct {
	Outcome, Verdict string
	Counts           [4]int
	Missing          []string
	Reports          []RoundReport
}

// roundResult is the part of a local round's result file
// (evalrun.LocalResult, which the factory writes as
// local-review-<n>.json in the task's directory) that RoundFilesOf reads.
type roundResult struct {
	Outcome, Verdict      string
	ReportDir, ResultFile string
	Counts                [4]int
	Missing               []string
}

// RoundFilesOf reads the round of review cycle n in dir, the folder the
// factory keeps it in (a task's directory: Layout.FactoryTaskDir), read only
// and inside dir: the result the factory wrote at the round's end
// (local-review-<n>.json, evalrun.LocalResultFile), then, in the report
// directory it names, each of names that is there (the reviewers' reports,
// config.Role.ReportFile) and the judge's result file it names. A result
// that is missing or does not read, a report directory outside dir, no
// judge's result, no reviewer's report, and a file larger than TaskFileMax
// are errors: such a round cannot be built on.
func RoundFilesOf(dir string, n int, names []string) (RoundFiles, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return RoundFiles{}, fmt.Errorf("the local round's folder: %w", err)
	}
	defer root.Close()
	name := fmt.Sprintf("local-review-%d.json", n)
	b, err := readWithin(root, name)
	if err != nil {
		return RoundFiles{}, fmt.Errorf("the local round's result %s: %w", name, err)
	}
	var res roundResult
	if err := json.Unmarshal(b, &res); err != nil {
		return RoundFiles{}, fmt.Errorf("the local round's result %s: %w", name, err)
	}
	reports, err := within(dir, res.ReportDir)
	if err != nil {
		return RoundFiles{}, fmt.Errorf("the local round's report directory: %w", err)
	}
	out := RoundFiles{Outcome: res.Outcome, Verdict: res.Verdict, Counts: res.Counts, Missing: res.Missing}
	for _, report := range names {
		if report == "" || strings.ContainsAny(report, `/\`) || report == filepath.Base(res.ResultFile) {
			continue
		}
		data, err := readWithin(root, filepath.Join(reports, report))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return RoundFiles{}, fmt.Errorf("the local round's report %s: %w", report, err)
		}
		out.Reports = append(out.Reports, RoundReport{Name: report, Data: data})
	}
	if len(out.Reports) == 0 {
		return RoundFiles{}, errors.New("the local round's report directory holds no reviewer's report")
	}
	if res.ResultFile == "" || filepath.Dir(res.ResultFile) != filepath.Clean(res.ReportDir) {
		return RoundFiles{}, errors.New("the local round's result names no judge's result in its report directory")
	}
	judge := filepath.Base(res.ResultFile)
	data, err := readWithin(root, filepath.Join(reports, judge))
	if err != nil {
		return RoundFiles{}, fmt.Errorf("the local round's judge's result %s: %w", judge, err)
	}
	out.Reports = append(out.Reports, RoundReport{Name: judge, Data: data, Judge: true})
	return out, nil
}

// within is path relative to dir, an error when path is not absolute or not
// inside dir.
func within(dir, path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%q is not an absolute path", path)
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%q is not inside the round's folder", path)
	}
	return rel, nil
}

// readWithin reads the regular file name of root, at most TaskFileMax bytes
// (a larger one is an error).
func readWithin(root *os.Root, name string) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, TaskFileMax+1))
	if err != nil {
		return nil, err
	}
	if len(b) > TaskFileMax {
		return nil, fmt.Errorf("larger than %d KiB", TaskFileMax>>10)
	}
	return b, nil
}
