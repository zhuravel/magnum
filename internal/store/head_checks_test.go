package store

import (
	"context"
	"testing"
	"time"
)

// completionOutside is a run of Completion, in state, that magnum read at
// head b1 outside GitHub's rollup.
func completionOutside(state string) HeadChecks {
	return HeadChecks{Head: "b1", Reads: []HeadCheckRead{{Entry: "Completion", At: time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC),
		Runs: []CheckResult{{Name: "Completion", State: state, Workflow: "CI", WorkflowFile: "ci.yml"}}}}}
}

// A required check magnum read at the head outside GitHub's rollup joins
// the head's stored checks as one more of the rollup's contexts: tallied,
// counted in Total, and the rollup's state read with it (FAILURE when it
// failed, PENDING when it runs, SUCCESS for a rollup of no checks, a
// rollup that fails stays failing). Another head's read, a list GitHub
// cut short and a check the rollup holds already add nothing; the stored
// checks are never changed.
func TestARequiredCheckReadOutsideTheRollupJoinsTheHeadsChecks(t *testing.T) {
	empty := func() *CIStatus {
		return &CIStatus{SHA: "b1", Complete: true, ByWorkflowFile: true, Checks: []CheckResult{}}
	}
	for _, tc := range []struct {
		name  string
		ci    *CIStatus
		h     HeadChecks
		state string
		added bool
	}{
		{name: "passed, no rollup", ci: empty(), h: completionOutside(CheckPassed), state: "SUCCESS", added: true},
		{name: "failed", ci: empty(), h: completionOutside(CheckFailed), state: "FAILURE", added: true},
		{name: "runs", ci: empty(), h: completionOutside(CheckPending), state: "PENDING", added: true},
		{name: "passed beside a failing rollup", ci: &CIStatus{SHA: "b1", State: "FAILURE", Complete: true, ByWorkflowFile: true,
			Checks: []CheckResult{{Name: "lint", State: CheckFailed}}}, h: completionOutside(CheckPassed), state: "FAILURE", added: true},
		{name: "another head's read", ci: empty(), h: HeadChecks{Head: "b0", Reads: completionOutside(CheckPassed).Reads}, state: ""},
		{name: "a list GitHub cut short", ci: &CIStatus{SHA: "b1", Complete: false, Checks: []CheckResult{}}, h: completionOutside(CheckPassed), state: ""},
		{name: "the rollup holds it", ci: &CIStatus{SHA: "b1", State: "SUCCESS", Complete: true, Checks: []CheckResult{{Name: "Completion",
			State: CheckPassed, Workflow: "CI", WorkflowFile: "ci.yml"}}}, h: completionOutside(CheckFailed), state: "SUCCESS"},
		// the live shape of 2026-12-03: a passing re-run's Completion posted
		// through the API into another workflow's suite, after the read of
		// the dispatched run found it failed (or pending) by its run
		{name: "the rollup holds it in another workflow", ci: &CIStatus{SHA: "b1", State: "SUCCESS", Complete: true, ByWorkflowFile: true,
			Checks: []CheckResult{{Name: "Completion", State: CheckPassed, Workflow: "Pronto", WorkflowFile: "pronto.yml"}}},
			h: completionOutside(CheckFailed), state: "SUCCESS"},
		{name: "the rollup holds it in another workflow, read running", ci: &CIStatus{SHA: "b1", State: "SUCCESS", Complete: true,
			ByWorkflowFile: true, Checks: []CheckResult{{Name: "Completion", State: CheckPassed, Workflow: "Pronto", WorkflowFile: "pronto.yml"}}},
			h: completionOutside(CheckPending), state: "SUCCESS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(tc.ci.Checks)
			pr := PR{HeadSHA: "b1", CI: tc.ci, CIState: new(tc.ci.State)}
			got := pr.WithHeadChecks(tc.h)
			if len(tc.ci.Checks) != before {
				t.Fatalf("the stored checks changed: %+v", tc.ci)
			}
			if !tc.added {
				if got.CI != tc.ci || Deref(got.CIState) != tc.ci.State {
					t.Fatalf("view = %+v (%q), want the stored checks", got.CI, Deref(got.CIState))
				}
				return
			}
			if len(got.CI.Checks) != before+1 || got.CI.Total != tc.ci.Total+1 || got.CI.State != tc.state || Deref(got.CIState) != tc.state {
				t.Fatalf("view = %+v (%q), want Completion added and %s", got.CI, Deref(got.CIState), tc.state)
			}
		})
	}
}

// The view comes before ignore_checks: a check read outside the rollup
// that ignore_checks names is absent, as any other.
func TestACheckReadOutsideTheRollupIsLeftOutWhereIgnoreChecksNamesIt(t *testing.T) {
	pr := PR{HeadSHA: "b1", CIState: new(""), CI: &CIStatus{SHA: "b1", Complete: true, Checks: []CheckResult{}}}
	seen := pr.WithHeadChecks(completionOutside(CheckFailed)).IgnoringChecks([]string{"Completion"})
	if len(seen.CI.Checks) != 0 || seen.CI.Failed != 0 {
		t.Fatalf("seen = %+v", seen.CI)
	}
}

// The record round-trips through the registry, one PR's at a time and
// every PR's in one read; a record that does not parse is left out.
func TestTheHeadChecksRecordIsReadFromTheRegistry(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	h := completionOutside(CheckPassed)
	if err := st.SetKV(ctx, KVPRHeadChecks(7), h.Value()); err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, KVPRHeadChecks(8), "{truncated"); err != nil {
		t.Fatal(err)
	}
	got, err := st.HeadChecksOf(ctx, 7)
	if r, ok := got.Read("Completion"); err != nil || got.Head != "b1" || !ok || len(r.Runs) != 1 {
		t.Fatalf("HeadChecksOf = %+v, %v", got, err)
	}
	all, err := st.HeadChecksByPR(ctx)
	if err != nil || len(all) != 1 || all[7].Head != "b1" {
		t.Fatalf("HeadChecksByPR = %+v, %v", all, err)
	}
	if none, err := st.HeadChecksOf(ctx, 9); err != nil || none.Head != "" {
		t.Fatalf("HeadChecksOf a PR with none = %+v, %v", none, err)
	}
}
