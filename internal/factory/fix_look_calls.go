package factory

// The fixer's calls the look raised (fixwork's look_calls.go; DECISIONS "A
// call the fixer left is a call when the look raises it"; the port of the
// engine's fix_look_calls.go). The factory's look records, in its ledger,
// each finding it raised whose thread the newest fixer report of the PR
// names as an author's call with options: magnum's reports, of the runs of
// its fixer before the flip (magnum's registry and reviews directory, read
// only, through an os.Root of that directory, as fixerReport reads them),
// and the factory's own, of its cycles (cycles.json), each dated by its
// run's end (magnum's runs row; the factory's turn record), else by its
// file's time. A PR handed over before this build, whose imported ledger
// raised the finding with no record, gets it at the look's first read.
// in.Calls takes the record (fixerCalls), and `magnum fix --decide`
// answers it.

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// lookCalls keeps the look calls of the step's ledger in step with the
// look's raise at the end of its step (fixwork.Ledger.SyncLookCalls): while
// the raise is the PR's attention on magnum's row (RaisedHere), a step that
// recorded the raise (s.raised: magnum took it in this step) or read
// GitHub finds the call of a raised finding that has none from the PR's
// fixer reports (lookReports, read once, only then), made at or before the
// step's time.
func (e *Engine) lookCalls(ctx context.Context, s *lookStep) {
	up := s.l.RaisedHere(s.f.PR, s.f.Attention)
	var find func(root int64, url string) (fixwork.LookCall, bool)
	if up && (s.raised || s.read != nil) {
		var reports []fixwork.CallReport
		read := false
		find = func(root int64, url string) (fixwork.LookCall, bool) {
			if !read {
				reports, read = e.lookReports(ctx, s), true
			}
			return fixwork.LookCallOf(root, url, reports, s.f.Now)
		}
	}
	s.l.SyncLookCalls(up, find)
}

// lookReports are the fixer reports of the step's PR a look call may come
// from: magnum's (MagnumFixes.FixReports; a read that fails gives none of
// them, logged) and the factory's own (ownCallReports).
func (e *Engine) lookReports(ctx context.Context, s *lookStep) []fixwork.CallReport {
	w := s.c.in.w
	reports, err := e.d.Fixes.FixReports(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	if err != nil {
		e.log.Info("fix lane: the look: magnum's fixer reports, for the calls its raise names", "work", w.ID, "err", err)
		reports = nil
	}
	return append(reports, e.ownCallReports(s.c.in)...)
}

// ownCallReports are the reports of the factory's cycles on in's PR
// (cycles.json) a look call may come from: each cycle's report when it is
// that cycle's run's (one report per head), or its turn's next run's after
// a pause (the turn record names the cycle's run among the ones before
// it), dated by the turn record's end when it names that run, else by the
// file's time. A record that does not read gives none.
func (e *Engine) ownCallReports(in lookInput) []fixwork.CallReport {
	rec, err := readCycles(e.cyclesPath(in.w))
	if err != nil {
		return nil
	}
	var out []fixwork.CallReport
	for _, c := range rec.Cycles {
		if c.Report == "" {
			continue
		}
		run := c.Run
		if t := in.turn; in.hasTurn && t.Run != c.Run && slices.Contains(t.Runs, c.Run) {
			run = t.Run // the turn went on after a pause, as a run of its own
		}
		var ended time.Time
		if t := in.turn; in.hasTurn && t.Run == run {
			ended = t.Ended
		}
		f, err := os.Open(c.Report)
		if err != nil {
			continue
		}
		if r, ok := fixwork.ReadCallReport(f, c.Report, run, ended); ok {
			out = append(out, r)
		}
		_ = f.Close()
	}
	return out
}

// FixReports reads the reports of magnum's fix runs on PR ref (kind fix,
// with a report): each run's own report under magnum's reviews directory,
// read through an os.Root of it so that no link leads out of it (as
// fixerReport reads one), dated by the run's end as magnum dates the calls
// of a report (verified, else ended), else by the file's time. A report
// that is not there, lies outside the directory or is another run's (one
// report per head) is none. No registry, no PR: none.
func (m *magnumRegistry) FixReports(ctx context.Context, ref PRRef) ([]fixwork.CallReport, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return nil, err
	}
	defer st.Close()
	_, pr, ok, err := magnumFixPR(ctx, st, ref)
	if err != nil || !ok {
		return nil, err
	}
	runs, err := st.RunsByPR(ctx, pr.ID)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(m.l.Reviews())
	if err != nil {
		return nil, nil
	}
	defer root.Close()
	var out []fixwork.CallReport
	for _, r := range runs {
		path := store.Deref(r.ReportPath)
		rel, err := filepath.Rel(m.l.Reviews(), path)
		if r.Kind != store.RunFix || path == "" || err != nil || !filepath.IsLocal(rel) {
			continue
		}
		f, err := root.Open(rel)
		if err != nil {
			continue
		}
		var ended time.Time
		if at := cmp.Or(r.VerifiedAt, r.EndedAt); at != nil {
			ended = *at
		}
		if rep, ok := fixwork.ReadCallReport(f, path, r.ID, ended); ok {
			out = append(out, rep)
		}
		_ = f.Close()
	}
	return out, nil
}
