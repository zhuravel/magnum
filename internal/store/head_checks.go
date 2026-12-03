package store

// The required checks of a head that GitHub's rollup leaves out (DECISIONS
// "A required check that passed on the head counts where the rollup leaves
// it out"): a run of the CI workflow someone started by hand
// (workflow_dispatch) on a PR's branch is a check suite GitHub does not
// associate with the PR, so its checks are in no statusCheckRollup, of the
// PR's last commit or of the commit read by its SHA, and a required check
// it passed read as one that never ran. The engine reads such a check at
// the head (internal/engine's ci_view.go) and keeps what it read in
// KVPRHeadChecks; every reader of a head's required checks sees it through
// PR.WithHeadChecks (or WithHeadChecks for the checks alone), before
// ignore_checks: the approval's CI gate, the look's CI, magnum's own
// staging deploy, the CI follow-up, the judge's failing-checks.json, the
// board and the factory's screen and CI fix. A check run that decides
// nothing itself (skipped, neutral) takes its state from its workflow run
// (CheckResult.ByRun).

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// KVPRHeadChecks holds the required checks magnum read at the PR's head
// outside GitHub's rollup (HeadChecks as JSON), the last head's.
func KVPRHeadChecks(prID int64) string { return fmt.Sprintf("pr.%d.head_checks", prID) }

// HeadChecks is what magnum read at a PR's head (Head) of the required
// checks its stored checks have no run of: one read per required entry
// (Reads), and Start, the fingerprint of magnum's start of the PR's CI
// workflow at the head when it last read (a start whose run moved makes
// the reads due again).
type HeadChecks struct {
	Head  string          `json:"head"`
	Start string          `json:"start,omitempty"`
	Reads []HeadCheckRead `json:"reads,omitempty"`
}

// HeadCheckRead is one required entry's read at the head: the entry (a
// check's name, or RequiredWorkflowPrefix and a workflow), when it was
// read, and the newest run that counts for it (Runs: one for a check's
// name, one of each workflow file a workflow entry matches; none: no run
// counted).
type HeadCheckRead struct {
	Entry string        `json:"entry"`
	At    time.Time     `json:"at"`
	Runs  []CheckResult `json:"runs,omitempty"`
}

// Pending reports whether a run r found has not finished: it is read
// again on the CI poll's cadence.
func (r HeadCheckRead) Pending() bool {
	return slices.ContainsFunc(r.Runs, func(c CheckResult) bool { return c.State == CheckPending })
}

// ParseHeadChecks reads a KVPRHeadChecks value; false for one that does
// not parse or names no head.
func ParseHeadChecks(v string) (HeadChecks, bool) {
	var h HeadChecks
	if json.Unmarshal([]byte(v), &h) != nil || h.Head == "" {
		return HeadChecks{}, false
	}
	return h, true
}

// Value is h as KVPRHeadChecks holds it.
func (h HeadChecks) Value() string {
	b, _ := json.Marshal(h)
	return string(b)
}

// Read is h's read of entry, if any.
func (h HeadChecks) Read(entry string) (HeadCheckRead, bool) {
	for _, r := range h.Reads {
		if r.Entry == entry {
			return r, true
		}
	}
	return HeadCheckRead{}, false
}

// With is h with r as its read of r.Entry (replacing an earlier one).
func (h HeadChecks) With(r HeadCheckRead) HeadChecks {
	h.Reads = slices.Clone(h.Reads)
	if i := slices.IndexFunc(h.Reads, func(o HeadCheckRead) bool { return o.Entry == r.Entry }); i >= 0 {
		h.Reads[i] = r
		return h
	}
	h.Reads = append(h.Reads, r)
	return h
}

// HeadChecksOf is the record of PR prID's reads outside the rollup
// (KVPRHeadChecks); zero when there is none, or it does not parse.
func (s *Store) HeadChecksOf(ctx context.Context, prID int64) (HeadChecks, error) {
	v, ok, err := s.GetKV(ctx, KVPRHeadChecks(prID))
	if err != nil || !ok {
		return HeadChecks{}, err
	}
	h, _ := ParseHeadChecks(v)
	return h, nil
}

// HeadChecksByPR is every PR's record of reads outside the rollup
// (KVPRHeadChecks), by PR id, in one read: a screen's load. A record that
// does not parse is left out.
func (s *Store) HeadChecksByPR(ctx context.Context) (map[int64]HeadChecks, error) {
	vals, err := s.KVValues(ctx, "pr.*.head_checks")
	if err != nil {
		return nil, err
	}
	out := map[int64]HeadChecks{}
	for key, v := range vals {
		var id int64
		if _, err := fmt.Sscanf(key, "pr.%d.head_checks", &id); err != nil || KVPRHeadChecks(id) != key {
			continue
		}
		if h, ok := ParseHeadChecks(v); ok {
			out[id] = h
		}
	}
	return out, nil
}

// WithHeadChecks is ci, the stored checks of a PR whose head is head, with
// the runs h read at that head outside GitHub's rollup added as the
// rollup's contexts are: each run of an entry (h.Reads) whose check
// (CheckResult.Key) ci does not hold, the counts tallied again, Total one
// more for each, and State as the rollup's would read with them: FAILURE
// when one failed, else PENDING when one runs (a rollup that fails stays
// FAILURE or ERROR), else SUCCESS for a rollup of no checks; a rollup
// that passed stays as it was. ci itself when h is of another head, ci is
// not head's whole list (Complete), or h adds nothing; ci is never changed.
// A read of an entry that ci now holds a check of (RequiredRuns) adds
// nothing: the engine reads an entry only while the rollup has no check of
// it, so such a read is stale (a passing re-run's Completion posted
// through the API into another workflow's suite, after a read of the
// dispatched run found it failed or pending by its run), and ci's check
// decides. It comes before ignore_checks (SeenCI): a run ignore_checks
// names is left out as any other is.
func WithHeadChecks(ci *CIStatus, head string, h HeadChecks) *CIStatus {
	if ci == nil || head == "" || h.Head != head || ci.SHA != head || !ci.Complete {
		return ci
	}
	var add []CheckResult
	for _, r := range h.Reads {
		if len(RequiredRuns(ci.Checks, r.Entry)) > 0 { // stale: the rollup holds the entry's check now
			continue
		}
		for _, run := range r.Runs {
			k := run.Key()
			if slices.ContainsFunc(ci.Checks, func(c CheckResult) bool { return c.Key() == k }) ||
				slices.ContainsFunc(add, func(c CheckResult) bool { return c.Key() == k }) {
				continue
			}
			add = append(add, run)
		}
	}
	if len(add) == 0 {
		return ci
	}
	out := *ci
	out.Checks = append(slices.Clone(ci.Checks), add...)
	out.Total = ci.Total + len(add)
	out.Tally()
	out.State = withRunsState(ci.State, add)
	return &out
}

// withRunsState is rollup state with the runs add counted in, as GitHub's
// rollup counts a context: a failed one makes it FAILURE, a running one
// PENDING unless it fails, and passed or skipped ones SUCCESS where it had
// no checks.
func withRunsState(state string, add []CheckResult) string {
	failing := strings.EqualFold(state, "FAILURE") || strings.EqualFold(state, "ERROR")
	switch {
	case slices.ContainsFunc(add, func(c CheckResult) bool { return c.State == CheckFailed }):
		if failing {
			return state
		}
		return "FAILURE"
	case failing:
		return state
	case slices.ContainsFunc(add, func(c CheckResult) bool { return c.State == CheckPending }):
		return "PENDING"
	case state == "":
		return "SUCCESS"
	}
	return state
}

// WithHeadChecks is p with h's runs at its head added to its stored checks
// (WithHeadChecks), and its rollup (CIState) as the rollup's would read
// with them (FAILURE, PENDING, SUCCESS for a rollup of no checks): the
// view of p's head every reader of its required checks takes. p itself
// when h adds nothing; p's CI and CIState are never changed.
func (p PR) WithHeadChecks(h HeadChecks) PR {
	ci := WithHeadChecks(p.CI, p.HeadSHA, h)
	if ci == p.CI {
		return p
	}
	p.CIState = new(withRunsState(Deref(p.CIState), ci.Checks[len(p.CI.Checks):])) // WithHeadChecks appends what it adds
	p.CI = ci
	return p
}
