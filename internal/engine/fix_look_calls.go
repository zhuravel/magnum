package engine

// The fixer's calls the look raised (fixwork's look_calls.go; DECISIONS "A
// call the fixer left is a call when the look raises it"): the look of
// autofix = "open" records, in its ledger, each finding it raised whose
// thread the newest of the PR's fixer reports names as an author's call
// with options, and in.Calls takes those beside the calls a loop's end
// recorded (fixerCalls), so `magnum fix --decide` answers them.

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// openLookCalls keeps the look calls of l, PR pr's ledger, in step with
// the look's raise at the end of its look at now
// (fixwork.Ledger.SyncLookCalls): while the raise is pr's attention, of
// kind (RaisedHere: still up, or raised by this look), a look that raised
// it (it was not up at the look's start: wasUp) or read GitHub finds the
// call of a raised finding that has none, from the PR's fix runs' reports
// (fixCallReports, read once, only then) made at or before now. A dry-run
// daemon writes no ledger, and records none.
func (e *Engine) openLookCalls(ctx context.Context, pr store.PR, l *openLedger, kind string, wasUp bool, now time.Time) {
	if e.d.DryRun {
		return
	}
	up := l.RaisedHere(pr, kind)
	var find func(root int64, url string) (fixwork.LookCall, bool)
	if up && (!wasUp || l.Read.At.Equal(now)) {
		var reports []fixwork.CallReport
		read := false
		find = func(root int64, url string) (fixwork.LookCall, bool) {
			if !read {
				reports, read = e.fixCallReports(ctx, pr.ID), true
			}
			return fixwork.LookCallOf(root, url, reports, now)
		}
	}
	l.SyncLookCalls(up, find)
}

// fixCallReports are the reports of PR prID's fix runs a look call may
// come from (fixwork.CallReport): each run's own report (one another run
// at its head rewrote is none), dated by the run's end as magnum dates the
// calls of its report (fixRunTime: verified, else ended), else by the
// file's time. Runs that cannot be read give none.
func (e *Engine) fixCallReports(ctx context.Context, prID int64) []fixwork.CallReport {
	runs, err := e.st.RunsByPR(ctx, prID)
	if err != nil {
		e.log.Info("autofix open: the PR's fix runs, for the calls the look raised", "pr", prID, "err", err)
		return nil
	}
	var out []fixwork.CallReport
	for _, r := range runs {
		path := deref(r.ReportPath)
		if r.Kind != store.RunFix || path == "" {
			continue
		}
		f, err := os.Open(path)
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
	return out
}

// lookCallTimes are the calls the look's raise names on PR prID, with when
// the fixer made each (its ledger's fixwork.Ledger.LookCallTimes); none
// when the ledger is not there or does not read.
func (e *Engine) lookCallTimes(ctx context.Context, prID int64) map[int64]time.Time {
	raw, ok := e.getKV(ctx, kvPRFixSeen(prID))
	if !ok {
		return nil
	}
	var l openLedger
	if json.Unmarshal([]byte(raw), &l) != nil {
		return nil
	}
	return l.LookCallTimes()
}
