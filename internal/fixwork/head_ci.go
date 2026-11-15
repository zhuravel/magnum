package fixwork

// The head's required CI as both daemons read it (moved from the engine
// with the factory's CI fix, its first factory reader: DECISIONS "The
// factory's CI fix by request"): what a head's stored checks say of the
// checks its repository requires (RequiredCIOf), the checks GitHub enforces
// with no run at the head (EnforcedMissing), the failed required checks
// (FailedRequired) and rule 11's CI of the head (OpenCIOf, HeadCI). The
// engine's look and its CI gate call them through its aliases.

import (
	"slices"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// RequiredCI is what a head's stored checks say of the checks
// required_checks names (RequiredCIOf): the required runs that failed
// (Failed), whether a required run has not finished (Running), the entries
// that name no check on the head (Missing: it never ran there, or has not
// started yet) and the failed checks no entry names (Ignored).
type RequiredCI struct {
	Failed  []store.CheckResult
	Running bool
	Missing []string
	Ignored []store.CheckResult
}

// RequiredCIOf reads pr's stored checks against required, its repository's
// required checks; ok is false when they cannot decide and the rollup does,
// as without a list: no list, checks not read whole at the head (HeadRead),
// or an entry that names no check on the head where strict is false. An
// entry with no run is missing there (CIStatus: the checks list every one),
// never passed; strict says such an entry holds the head (the [[repo]] list
// of a repository that sets ci_dispatch, whose CI may not run at a head),
// else it may be a workflow the head's paths skip, and what it would be is
// unknown. A run two entries name counts once.
func RequiredCIOf(pr store.PR, required []string, strict bool) (RequiredCI, bool) {
	if len(required) == 0 || !HeadRead(pr) {
		return RequiredCI{}, false
	}
	ci := pr.CI
	var r RequiredCI
	counted := map[store.CheckKey]bool{} // the stored checks hold one run of each
	for _, entry := range required {
		runs := store.RequiredRuns(ci.Checks, entry)
		if len(runs) == 0 {
			if !strict {
				return RequiredCI{}, false
			}
			r.Missing = append(r.Missing, entry)
			continue
		}
		for _, run := range runs {
			k := run.Key()
			if counted[k] {
				continue
			}
			counted[k] = true
			switch run.State {
			case store.CheckFailed:
				r.Failed = append(r.Failed, run)
			case store.CheckPending:
				r.Running = true
			}
		}
	}
	for _, ch := range ci.Checks {
		if ch.State == store.CheckFailed && !slices.ContainsFunc(required, func(entry string) bool { return store.RequiredNames(entry, ch) }) {
			r.Ignored = append(r.Ignored, ch)
		}
	}
	return r, true
}

// HeadRead reports whether pr's stored checks are its head's, every one
// (GitHub lists 100), kept by workflow file (CIStatus.ByWorkflowFile: in an
// earlier build's read a PR's own workflow of the base's name, or a status,
// may have replaced a run): only then does a check absent from them have no
// run on the head.
func HeadRead(pr store.PR) bool {
	ci := pr.CI
	return ci != nil && ci.SHA == pr.HeadSHA && ci.Complete && ci.ByWorkflowFile
}

// EnforcedMissing are the checks g, GitHub's list of what its rulesets or
// branch protection require on g.Branch, names that have no run at pr's
// head, neither a check run nor a commit status of that name: GitHub will
// not merge that head, whatever the other checks say. It reads pr's checks
// as GitHub reported them, those ignore_checks names included (they ran;
// magnum only does not count them), and each entry as the name GitHub
// gives (a context, never a glob). nil where it cannot say or GitHub would
// merge: a list GitHub would not give, a PR whose base is another branch
// (the list is the default branch's, and a stacked PR's base may require
// nothing), checks not read whole at the head (HeadRead).
func EnforcedMissing(pr store.PR, g store.GitHubRequiredChecks) []string {
	if !g.Known || g.Branch == "" || store.Deref(pr.BaseRef) != g.Branch || !HeadRead(pr) {
		return nil
	}
	var out []string
	for _, name := range g.Checks {
		if !slices.Contains(out, name) && !slices.ContainsFunc(pr.CI.Checks, func(c store.CheckResult) bool { return c.Name == name }) {
			out = append(out, name)
		}
	}
	return out
}

// WithMissing is missing with the entries of more it lacks added.
func WithMissing(missing, more []string) []string {
	for _, m := range more {
		if !slices.Contains(missing, m) {
			missing = append(missing, m)
		}
	}
	return missing
}

// SeenRequired is required, a repository's required checks, as its CI
// readers read them beside ignore (its ignore_checks): without the entries
// whose every run on pr's stored head checks is one ignore names. Such an
// entry ran on the head, and magnum does not see it (the engine's seenPR):
// it is neither passed nor missing there, so it does not count; the entries
// that name no run at all stay, and RequiredCIOf reads them as missing
// where it is strict. nil when none is left: the rollup derived from the
// checks magnum sees decides, as without a list.
func SeenRequired(pr store.PR, required, ignore []string) []string {
	if pr.CI == nil || len(ignore) == 0 {
		return required
	}
	ignored := func(c store.CheckResult) bool {
		return slices.ContainsFunc(ignore, func(entry string) bool { return store.RequiredNames(entry, c) })
	}
	var out []string
	for _, entry := range required {
		if runs := store.RequiredRuns(pr.CI.Checks, entry); len(runs) == 0 ||
			slices.ContainsFunc(runs, func(c store.CheckResult) bool { return !ignored(c) }) {
			out = append(out, entry)
		}
	}
	return out
}

// FailedRequired are the failed required checks of pr's head by entries
// (its required list) and r (RequiredCIOf of them): each required run that
// failed, under the first entry that names it, compared on the base by its
// own name; and each entry whose runs were all skipped while a job of the
// same workflow file failed (talkable's Completion, skipped when a job it
// needs fails), compared on the base by those failed jobs.
func FailedRequired(pr store.PR, entries []string, r RequiredCI) []CIFailedCheck {
	var out []CIFailedCheck
	entryOf := func(c store.CheckResult) string {
		for _, e := range entries {
			if store.RequiredNames(e, c) {
				return e
			}
		}
		return c.Name
	}
	for _, run := range r.Failed {
		out = append(out, CIFailedCheck{Entry: entryOf(run), Name: run.Name, WorkflowFile: run.WorkflowFile, At: run.At, Compare: []string{run.Name}})
	}
	if len(out) > 0 || pr.CI == nil {
		return out
	}
	for _, entry := range entries {
		runs := store.RequiredRuns(pr.CI.Checks, entry)
		if len(runs) == 0 || slices.ContainsFunc(runs, func(c store.CheckResult) bool { return c.State != store.CheckSkipped }) {
			continue
		}
		skipped := runs[0]
		if skipped.WorkflowFile == "" {
			continue
		}
		var compare []string
		at := skipped.At
		for _, c := range pr.CI.Checks {
			if !c.Status && c.State == store.CheckFailed && c.WorkflowFile == skipped.WorkflowFile {
				compare = append(compare, c.Name)
				at = later(at, c.At)
			}
		}
		if len(compare) > 0 {
			out = append(out, CIFailedCheck{Entry: entry, Name: skipped.Name, WorkflowFile: skipped.WorkflowFile, At: at, Compare: compare})
		}
	}
	return out
}

// CIEntries are the distinct required entries of runs, in their order.
func CIEntries(runs []CIFailedCheck) []string {
	var out []string
	for _, r := range runs {
		if !slices.Contains(out, r.Entry) {
			out = append(out, r.Entry)
		}
	}
	return out
}

// OpenCIOf is rule 11's CI of pr's head by required, its repository's
// required checks (store.Store.RequiredChecks: the [[repo]] block's, else
// GitHub's for the default branch), and enforced, the checks GitHub
// requires on the PR's base with no run at the head (EnforcedMissing): a
// known empty list leaves CI out; the head's stored checks decide where
// they can (RequiredCIOf, where strict, the [[repo]] list of a repository
// that sets ci_dispatch, makes an entry with no run missing, never green;
// a required run that failed, or one skipped beside a failed job of its
// workflow file, FailedRequired, fails it), and GitHub's rollup otherwise,
// a required list with no rollup at all (no check has run) waiting for it.
// An enforced check is missing either way, and goes before the rollup's
// failure, which may be a check nobody requires.
func OpenCIOf(pr store.PR, required store.RequiredChecks, strict bool, enforced []string) OpenCI {
	if required.Source != "" && len(required.Checks) == 0 {
		return OpenCI{}
	}
	ci := OpenCI{Missing: enforced}
	if r, ok := RequiredCIOf(pr, required.Checks, strict); ok {
		if failed := FailedRequired(pr, required.Checks, r); len(failed) > 0 {
			return OpenCI{Failed: MissingWhat(CIEntries(failed)), FailedRuns: failed, Pending: r.Running}
		}
		ci.Pending, ci.Missing = r.Running, WithMissing(r.Missing, enforced)
	} else {
		switch store.Deref(pr.CIState) {
		case "FAILURE", "ERROR":
			if len(enforced) == 0 {
				return OpenCI{Failed: "CI"}
			}
		case "PENDING", "EXPECTED":
			ci.Pending = true
		case "":
			ci.Pending = len(required.Checks) > 0
		}
	}
	if len(ci.Missing) > 0 && pr.CI != nil {
		ci.Running = slices.ContainsFunc(pr.CI.Checks, func(c store.CheckResult) bool { return c.State == store.CheckPending })
	}
	return ci
}

// HeadCI is rule 11's CI of pr's head (OpenCIOf) from what the registry
// keeps of its repository: required, its required checks
// (store.Store.RequiredChecks), and g, the list GitHub enforces on the
// default branch (store.Store.GitHubRequiredChecks), with the checks
// ignore (the repository's ignore_checks) names left out, and the required
// entries that name only such checks (SeenRequired; none left: the rollup
// derived from the rest decides, as without a list); an entry with no run
// at the head is missing where GitHub requires it on the PR's base
// (EnforcedMissing, which reads the checks as GitHub gave them: an ignored
// one ran) or the repository's [[repo]] list names it and dispatch (its
// ci_dispatch is set) holds.
func HeadCI(pr store.PR, required store.RequiredChecks, g store.GitHubRequiredChecks, ignore []string, dispatch bool) OpenCI {
	if len(required.Checks) > 0 {
		if required.Checks = SeenRequired(pr, required.Checks, ignore); len(required.Checks) == 0 {
			required = store.RequiredChecks{}
		}
	}
	strict := required.Source == store.RequiredFromConfig && dispatch
	return OpenCIOf(pr.IgnoringChecks(ignore), required, strict, EnforcedMissing(pr, g))
}

// CheckResult is the registry's view of check c.
func CheckResult(c github.Check) store.CheckResult {
	return store.CheckResult{Name: c.Name, State: c.State, Workflow: c.Workflow, WorkflowFile: c.WorkflowFile, Status: c.Status, At: c.At, URL: c.URL}
}
