package engine

// A failing check the repository's required_checks does not name does not
// hold an automatic approval (DECISIONS "The approval's CI gate counts only
// the checks required_checks names"): on talkable#12036 a path-filtered
// workflow's job failed on a flake while the CI workflow, the only one the
// repository's `required_checks = ["workflow:CI"]` names, passed, and the
// gate held the reviewed PR for a day, since the base tip never runs that
// workflow. Where the PR's [[repo]] block sets required_checks the head's
// stored checks decide by the runs that list names (store.RequiredRuns, as
// the board reads them), not GitHub's combined rollup: a required run that
// fails goes to the base-tip comparison (failsLikeTheBase), one that runs
// waits, and the checks outside the list neither refuse nor wait; the
// approval's events and the daemon's log name the failing ones it ignored.
// A required check with no run on a head whose checks magnum read whole
// holds it as a required run that has not finished (DECISIONS "A required
// check that did not run at the head is never green"), where something
// makes it required there: GitHub's list for the branch the PR merges into
// (enforcedMissing: GitHub will not merge that head), or the list of a
// repository that sets ci_dispatch (its CI may run only when a PR opens, so
// a later push gets no run of it). An entry of a list GitHub does not
// enforce may name a workflow whose path filters skip the head: without
// ci_dispatch it leaves the gate to the rollup, as do stored checks that
// cannot say (none of the head's, a list GitHub cut at 100) and a
// repository without the key.

import (
	"context"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// enforcedMissingOf is enforcedMissing of pr, a PR of repository full
// ("owner/name"), by the GitHub list the poller last read; nil when it
// could not read it (logged).
func (e *Engine) enforcedMissingOf(ctx context.Context, full string, pr store.PR) []string {
	g, _, err := e.st.GitHubRequiredChecks(ctx, full)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the required checks GitHub enforces", "repo", full)
		return nil
	}
	return enforcedMissing(pr, g)
}

// requiredCIRefusal is the CI gate's answer (ciGateOf) for c by r, its
// head's required checks: a failing one goes to the base-tip comparison
// (failsLikeTheBase, which waits for a required one that still runs or has
// no run yet), one with no run on the head waits for it (ciMissingRefusal),
// a running one waits (ciRunsRefusal), and every one passed or skipped lets
// it through, whatever the checks outside the list do.
func (e *Engine) requiredCIRefusal(ctx context.Context, c store.RepoPR, r requiredCI) ciAnswer {
	switch {
	case len(r.Failed) > 0:
		return e.failsLikeTheBase(ctx, c, r.Failed, r.Running || len(r.Missing) > 0)
	case len(r.Missing) > 0:
		return ciAnswer{why: ciMissingRefusal, waits: true, state: pipeline.CIRunning, missing: r.Missing}
	case r.Running:
		return ciAnswer{why: ciRunsRefusal, waits: true, state: pipeline.CIRunning}
	}
	return ciAnswer{state: pipeline.CIGreen}
}

// ignoredChecksShown is how many failing checks an ignored-checks note
// names; it counts the rest.
const ignoredChecksShown = 5

// ignoredChecksNote is what the approval of pr says of the failing checks
// outside its repository's required_checks that the gate ignored
// (requiredCIOf), "" for none: "ignored 1 failing check outside
// required_checks: Terraform scripts / lint". It names a check as the board
// does (its workflow, " / ", its name) when that is plain text
// (shownCheckName), at most ignoredChecksShown of them, and counts the rest
// ("and 2 more"): a workflow a PR adds names its own checks. A check the
// repository's ignore_checks names is no failing check here either, as the
// gate reads them (seenPR): the note never names it.
func (e *Engine) ignoredChecksNote(full string, pr store.PR) string {
	r, ok := requiredCIOf(e.seenPR(full, pr), seenRequired(pr, e.cfg.RequiredChecks(full), e.cfg.IgnoreChecks(full)), e.cfg.CIDispatch(full) != "")
	if !ok || len(r.Ignored) == 0 {
		return ""
	}
	var shown []string
	for _, ch := range r.Ignored {
		name := ch.Name
		if ch.Workflow != "" {
			name = ch.Workflow + " / " + ch.Name
		}
		if len(shown) < ignoredChecksShown && shownCheckName(name) {
			shown = append(shown, name)
		}
	}
	note := "ignored " + textx.Count(len(r.Ignored), "failing check", "failing checks") + " outside required_checks"
	if len(shown) == 0 {
		return note
	}
	note += ": " + strings.Join(shown, ", ")
	if rest := len(r.Ignored) - len(shown); rest > 0 {
		note += fmt.Sprintf(" and %d more", rest)
	}
	return note
}
