package fixwork

// The CI fix's facts as both daemons gather them (moved from the engine's
// ci_fix.go with the factory's CI fix by request, its first factory
// reader): which failed runs get no CI fix (CIFixRefusal, CIConfigPath),
// the base tip the base's CI is read at (CIBaseTip), the read key of the
// failed runs (CIKeyAt), the failed checks of a run magnum started or re-ran
// (CIShape3), the base's word on a failed check (CIBaseOf) and the CI fix
// facts of a head (CIFixFactsOf). Each daemon reads the records and GitHub
// itself; these decide from what it read.

import (
	"cmp"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// workflowDirs are what a repository's GitHub Actions run as the PR's head
// has them: its workflows and its local actions, at the checkout's root.
var workflowDirs = []string{".github/workflows/", ".github/actions/"}

// ChangesWorkflow reports whether p, a path the PR changes, is under one of
// workflowDirs, in any case (GitHub reads them in one; a stricter match
// costs nothing).
func ChangesWorkflow(p string) bool {
	lower := strings.ToLower(p)
	return slices.ContainsFunc(workflowDirs, func(dir string) bool { return strings.HasPrefix(lower, dir) })
}

// ChangesActions reports whether p, a path the PR changes, is a file GitHub
// Actions runs as the PR's head has it: a workflow or a local action
// (ChangesWorkflow), or an action's metadata anywhere (action.yml,
// action.yaml, in any case).
func ChangesActions(p string) bool {
	base := strings.ToLower(path.Base(p))
	return ChangesWorkflow(p) || base == "action.yml" || base == "action.yaml"
}

// CIConfigPath reports whether p, a path a PR or a push changes, is CI
// config a CI fix never changes, in any case: a file GitHub Actions runs as
// the head has it (ChangesActions) or a script of .github/bin that a
// workflow runs. No CI fix goes to a PR that changes one (CIFixRefusal: its
// fixer could only answer config, and spend one of 3), and `magnum push
// --ci` refuses a push that changes one from the base's.
func CIConfigPath(p string) bool {
	return ChangesActions(p) || strings.HasPrefix(strings.ToLower(p), ".github/bin/")
}

// CIFixRefusal is why the failed runs of a PR's head whose files are files
// (listed: the poll listed them) get no CI fix ("" = none), and whether the
// CI fix waits for the head's list (wait): a check that is no GitHub
// Actions job (no log to read), a list GitHub cut short, and a PR that
// changes its own CI config (CIConfigPath: a workflow, an action, a script
// of .github/bin), whose CI is the operator's.
func CIFixRefusal(files store.PRFiles, listed bool, head string, runs []CIFailedCheck) (refused string, wait bool) {
	if slices.ContainsFunc(runs, func(c CIFailedCheck) bool { return c.WorkflowFile == "" }) {
		return "no GitHub Actions job, so magnum cannot read why", false
	}
	switch {
	case !listed || files.HeadSHA != head:
		return "", true
	case slices.ContainsFunc(files.Paths, CIConfigPath):
		return "the PR changes its own CI config (a workflow, an action, a script of .github/bin), so its CI is yours", false
	case files.Truncated:
		return "GitHub did not list every file of the PR, so magnum cannot tell whether it changes its CI", false
	}
	return "", false
}

// CIShape3 is ci with its missing required checks failed where the run of
// their workflow that magnum started at the head (ci_dispatch, s) or the
// re-run's new attempt (r) ended failure or timed out: GitHub's rollup
// leaves a dispatched run out, and talkable's Completion is posted only on
// success, so a red CI there shows as a check that did not run. A run that
// ended otherwise, or never came, leaves ci as it is (ci_missing). The
// start's run may be a re-run of it by hand or a later start of the
// workflow (s.Moved, the engine's noteRunMoved): "the newest run of ci.yml
// ended failure"; the re-run's attempt one by hand (r.Moved).
func CIShape3(ci OpenCI, s CIStart, r CIRerun) OpenCI {
	if len(ci.Missing) == 0 || ci.Running {
		return ci
	}
	var run int64
	var workflow, how string
	dispatched := false
	switch {
	case !s.At.IsZero() && s.Failed == "" && s.Run.Ended() && RunFailed(s.Run.Conclusion) && s.Run.ID != 0:
		run, workflow, dispatched = s.Run.ID, s.Workflow, true
		how = "magnum's run of " + workflow + " ended " + strings.ReplaceAll(s.Run.Conclusion, "_", " ")
		if !s.Moved.IsZero() {
			how = "the newest run of " + workflow + " ended " + strings.ReplaceAll(s.Run.Conclusion, "_", " ")
		}
	case r.Asked() && r.Seen.Ended() && !r.Seen.NoJob && RunFailed(r.Seen.Conclusion):
		run, workflow = r.Run.ID, r.Run.Workflow
		how = "magnum's re-run of " + r.Run.Named() + " ended " + strings.ReplaceAll(r.Seen.Conclusion, "_", " ")
		if !r.Moved.IsZero() {
			how = "the newest attempt of " + r.Run.Named() + " ended " + strings.ReplaceAll(r.Seen.Conclusion, "_", " ")
		}
	default:
		return ci
	}
	var failed []CIFailedCheck
	for _, m := range ci.Missing {
		c := CIFailedCheck{Entry: m, WorkflowFile: workflow, Run: run, Dispatched: dispatched}
		if !strings.HasPrefix(m, store.RequiredWorkflowPrefix) {
			c.Name = m
		}
		failed = append(failed, c)
	}
	return OpenCI{Failed: MissingWhat(ci.Missing), FailedRuns: failed, How: how}
}

// CIBaseTip is the base tip the base's CI of pr is read at: the one the
// look's conflict check fetched for base (fresh, where pr.BaseSHA, the last
// Details read, can trail by days), else pr.BaseSHA.
func CIBaseTip(pr store.PR, l Ledger, base string) string {
	if c := l.Conflict; c.Base == base && c.Tip != "" {
		return c.Tip
	}
	return store.Deref(pr.BaseSHA)
}

// CIKeyAt is the read key of the failed runs: their entries, runs and when
// the rollup says each finished (CIReadKey).
func CIKeyAt(runs []CIFailedCheck) string {
	return CIReadKey(runs, func(c CIFailedCheck) string { return c.At.UTC().Format(time.RFC3339Nano) })
}

// CIChecksFor are the failed runs with the base's word on each, from the
// record's base read (the reader's file names it).
func CIChecksFor(runs []CIFailedCheck, b CIBaseRead) []CIFailedCheck {
	out := slices.Clone(runs)
	if len(b.Checks) == len(out) {
		for i := range out {
			out[i].Base = b.Checks[i]
		}
	}
	return out
}

// CIFixFactsOf are f's CI fix facts for pr (the engine's ciFixFactsOf, the
// factory's CI fix by request): from rec, the PR's record of CI fixes, the
// PR's files at the head (files and listed, as the registry lists them;
// filesErr, a list that could not be read, waits for it: CIFixRefusal), the
// base's last read for the failed set at the tip read (CIBaseTip of l),
// and the CI reader's standing read. Only a failed required check with runs
// a CI fix may fix turns them on. base is the PR's base branch (its base
// ref, else the repository's default branch).
func CIFixFactsOf(rec CIFixRecord, files store.PRFiles, listed bool, filesErr error, pr store.PR, base string, f Facts, l Ledger) CIFixFacts {
	var c CIFixFacts
	failed := f.CI.Failed != "" && len(f.CI.FailedRuns) > 0
	c.Starts = rec.Count()
	c.Last, c.LastN = rec.LastPushed()
	if !failed {
		return c
	}
	c.On = true
	if filesErr != nil {
		c.FilesWait = true
	} else {
		c.Refused, c.FilesWait = CIFixRefusal(files, listed, pr.HeadSHA, f.CI.FailedRuns)
	}
	c.AtHead = rec.AtHead(pr.HeadSHA)
	c.BaseName = "the base"
	if base != "" && gitx.ShellSafeRef(base) {
		c.BaseName = base
	}
	key, tip := CIKeyAt(f.CI.FailedRuns), CIBaseTip(pr, l, base)
	b := rec.Base
	if b.Head == pr.HeadSHA && b.Key == key && b.Tip == tip {
		c.Base, c.BaseSHA = b.Word()
		c.BaseFailed, c.BaseRetry = b.Failed, b.At.Add(f.Settle.Max)
		c.BaseDue = (b.Failed || c.Base == CIBaseRunning) && !f.Now.Before(c.BaseRetry)
		if b.Failed {
			c.Base = ""
		}
	} else {
		c.BaseDue = true
	}
	if r := rec.Read; r.Head == pr.HeadSHA && r.Key == key && (!r.Unread && !r.Running || f.Now.Before(r.At.Add(f.Settle.Max))) {
		c.Read = r
	}
	return c
}

// CIBaseOf is the base's word on c, a failed check, from commits, the base
// tip and its first parents, newest first: for each check c is compared by
// (its own name, or the failed jobs a skipped one's workflow had; c's entry
// where it names none: a missing check of magnum's run), the newest commit
// whose check runs of that name (any workflow: a reusable workflow on the
// base names its jobs as the PR's) finished it decides: passed, or failed
// (a run skipped beside a failed job of its workflow file counts as
// failed). A commit where it has not ended is passed over for an older one
// that passed it (a busy base's tip runs it while its parent finished it),
// and it is running when no commit read finished it but one runs it, or
// one runs it above a commit that failed it (the newer run may pass, and a
// running word is read again settle_max later, where a failed one stands
// until the tip moves); a skip with no failure beside it (a path filter) is
// no run. No commit that ran it is never. The worst of its names is c's
// word (failed, running, never, passed), each name's word in Each when it
// compared more than one.
func CIBaseOf(commits []github.CommitWithChecks, c CIFailedCheck) CIBaseCheck {
	names := c.Compare
	if len(names) == 0 {
		names = []string{cmp.Or(c.Name, c.Entry)}
	}
	worst := CIBaseCheck{}
	var each []CIBaseCheck
	rank := map[string]int{CIBaseFailed: 4, CIBaseRunning: 3, CIBaseNever: 2, CIBasePassed: 1}
	for _, name := range names {
		got := CIBaseCheck{Name: name, State: CIBaseNever}
		for _, cm := range commits {
			state, ok := baseStateOf(cm.Checks, name, c.Name == "" && len(c.Compare) == 0)
			switch {
			case !ok:
				continue
			case state == CIBaseRunning: // an older commit that passed it decides; running when none finished it
				if got.State == CIBaseNever {
					got = CIBaseCheck{Name: name, SHA: cm.SHA, State: state}
				}
				continue
			}
			if state == CIBasePassed || got.State != CIBaseRunning { // a failure under a newer run that may pass: running
				got = CIBaseCheck{Name: name, SHA: cm.SHA, State: state}
			}
			break
		}
		each = append(each, got)
		if rank[got.State] > rank[worst.State] {
			worst = got
		}
	}
	if len(each) > 1 {
		worst.Each = each
	}
	return worst
}

// baseStateOf is the word of the newest check run of checks that name
// matches (a check run's name, or, entry, a required entry's runs:
// store.RequiredNames), ok false when none finished it there.
func baseStateOf(checks []github.Check, name string, entry bool) (string, bool) {
	var best *github.Check
	for i, ch := range checks {
		match := !ch.Status && ch.Name == name
		if entry {
			match = store.RequiredNames(name, CheckResult(ch))
		}
		if match && (best == nil || ch.At.After(best.At)) {
			best = &checks[i]
		}
	}
	if best == nil {
		return "", false
	}
	switch best.State {
	case github.CheckPassed:
		return CIBasePassed, true
	case github.CheckFailed:
		return CIBaseFailed, true
	case github.CheckPending:
		return CIBaseRunning, true
	}
	if best.WorkflowFile != "" && slices.ContainsFunc(checks, func(o github.Check) bool {
		return !o.Status && o.WorkflowFile == best.WorkflowFile && o.State == github.CheckFailed
	}) {
		return CIBaseFailed, true
	}
	return "", false
}
