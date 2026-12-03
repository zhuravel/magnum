package engine

// A required check that did not run at an own PR's head (DECISIONS "A
// required check that did not run at the head is never green", "The look
// starts the CI workflow a head's required check did not run in"): a
// repository whose CI workflow runs only when a PR opens gives every later
// push, the fixer's included, no run of the check GitHub requires, and the
// operator started it by hand. Rule 11 of the look waits for such a check
// while a check of the head runs (a job that needs others is created only
// when they end) and until settle_max after the push, and then needs you,
// or, where the repository's [[repo]] ci_dispatch names the workflow that
// produces its required checks, starts that workflow on the PR's branch
// once for the head (openStartCI) as [[repo]] ci_dispatch_as, else the
// watch's poll identity, the daemon's own client of that identity (never
// the fixer's pane; a fixer App's over a token with Actions write minted
// for the daemon alone, ci_actions.go), and waits for its run while the
// head's checks run, while the run is queued or runs (the poll reads it,
// awaitCIRuns: GitHub's rollup of the head leaves it out) and settle_max
// after the start. GitHub runs the workflow as the branch has it and
// refuses one without a workflow_dispatch trigger there; a PR that changes
// its own workflows or actions is never started (its CI would run its own
// code with the repository's secrets). The start is recorded before the
// call (kvPRCIStart), so a head is started at most once, a crash between
// the two included. Before it needs you or starts the workflow, rule 11
// reads the head's runs once and re-runs a run that started no job
// (ci_rerun.go).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// kvPRCIStart holds the look's start of the PR's CI workflow (ciStart as
// JSON), the last head's.
func kvPRCIStart(prID int64) string { return fmt.Sprintf("pr.%d.ci_dispatch", prID) }

// ciRunSkew is how long before the look's start GitHub may have created
// its run, GitHub's clock against the daemon's: a run created earlier is
// an older one of the head (someone's start by hand), not the look's.
const ciRunSkew = time.Minute

// workflowDispatcher is the engine's GitHub client's start of a workflow
// run (*github.Client's DispatchWorkflow); dispatchedRunLister its list of
// the runs a dispatch started (DispatchedRuns).
type (
	workflowDispatcher interface {
		DispatchWorkflow(ctx context.Context, owner, repo, workflow, ref string) error
	}
	dispatchedRunLister interface {
		DispatchedRuns(ctx context.Context, owner, repo, workflow, sha string) ([]github.WorkflowRun, error)
	}
)

var (
	_ workflowDispatcher  = (*github.Client)(nil)
	_ dispatchedRunLister = (*github.Client)(nil)
)

// ciDispatchIdentity is the identity that starts the CI workflow of
// repository full under w, and reads its runs: [[repo]] ci_dispatch_as,
// else the watch's poll identity, else its identity.
func (e *Engine) ciDispatchIdentity(full string, w config.Watch) string {
	return cmp.Or(e.cfg.CIDispatchAs(full), w.PollIdentity, w.Identity)
}

// openCIStartOf is what the look knows of starting pr's CI workflow, of
// repository full, for f.ci (rule 11's): [[repo]] ci_dispatch where a
// required check did not run at the head ("" otherwise), and its start at
// the head (zero: none).
func (e *Engine) openCIStartOf(ctx context.Context, full string, pr store.PR, ci openCI) (string, ciStart) {
	if len(ci.Missing) == 0 {
		return "", ciStart{}
	}
	workflow := e.cfg.CIDispatch(full)
	if workflow == "" {
		return "", ciStart{}
	}
	return workflow, e.ciStartAt(ctx, pr)
}

// ciStartAt is the look's start of pr's CI workflow at its head
// (kvPRCIStart; zero: none, or an older head's).
func (e *Engine) ciStartAt(ctx context.Context, pr store.PR) ciStart {
	var s ciStart
	if raw, ok := e.getKV(ctx, kvPRCIStart(pr.ID)); ok && json.Unmarshal([]byte(raw), &s) == nil && s.Head == pr.HeadSHA {
		return s
	}
	return ciStart{}
}

// awaitCIRuns is the poll's read of the runs of the look's starts of the
// CI workflow of repository full under w at now, and the numbers of the
// radar's PRs whose checks the poll reads for them, whatever the rollup
// says (fetchDetails). A start waits where GitHub took it at the head the
// radar still shows, the head's stored checks miss a required check
// (openCI), and it is less than settle_max old (or the look found its run
// run again less than settle_max ago: ciStart.Moved) or its run was queued
// or running at the last read. For such a PR the poll reads the head's checks
// and the workflow's dispatched runs at the head (dispatchedRun), and keeps
// the newest one that GitHub created since the start in the start's record
// (ciStart.Run). GitHub's rollup of the head leaves that run out (its
// workflow_dispatch check suite), so a run that is queued or runs shows
// only there, and the Completion check the run creates at its end in an
// older suite of the head is created passed, which moves neither the
// rollup's state nor its failed or pending counts. So the look waits while
// the run does, past settle_max (GitHub's limits end a run), and the poll
// that sees the run end reads the checks it left. One read of each a poll
// for such a PR at most, none once the run's check shows, the run ended
// and, with no run, the wait ended; it starts nothing. The look's re-run of
// a run that started no job (ci_rerun.go) waits the same way in every
// repository, ci_dispatch or not: while GitHub took it, the head's stored
// checks miss a required check, and it is less than settle_max old or its
// new attempt was queued or running at the last read, the poll reads the
// head's checks and its runs (seeRerun). For a PR the factory fixes, the
// factory's own start and re-run wait by the same rule (factoryCIWaits),
// and the poll reads that PR's checks alone: no run, and none of magnum's
// own records of it.
func (e *Engine) awaitCIRuns(ctx context.Context, w config.Watch, full string, prs []github.PRRadar, byNode map[string]store.PR, now time.Time) map[int]bool {
	owner, name, _ := strings.Cut(full, "/")
	identity, dispatch, settleMax := e.ciDispatchIdentity(full, w), e.cfg.CIDispatch(full) != "", e.openSettle().Max
	acts := e.ciActions(identity) // ci_actions.go: one token for the poll's reads of the repository
	defer acts.end()
	var awaited map[int]bool
	for _, p := range prs {
		pr, ok := byNode[p.NodeID]
		if !ok || pr.HeadSHA != p.HeadRefOid { // a moved head's checks are read anyway; the start was the old head's
			continue
		}
		// P3-7 of T4b's review: a PR the factory fixes waits for the factory's start and re-run, whose runs the factory reads
		if waits, ok := e.factoryCIWaits(ctx, full, pr, dispatch, settleMax, now); ok {
			if waits && len(e.openCI(ctx, full, pr).Missing) > 0 {
				if awaited == nil {
					awaited = map[int]bool{}
				}
				awaited[p.Number] = true
			}
			continue
		}
		r := e.ciRerunAt(ctx, pr) // ci_rerun.go: the look's re-run waits as a start does
		rerun := r.RerunWaits(now, settleMax)
		var s ciStart
		if dispatch {
			s = e.ciStartAt(ctx, pr)
		}
		start := !s.At.IsZero() && s.Failed == "" && (now.Before(later(s.At, s.Moved).Add(settleMax)) || s.Run.Running())
		if !rerun && !start || len(e.openCI(ctx, full, pr).Missing) == 0 {
			continue
		}
		if awaited == nil {
			awaited = map[int]bool{}
		}
		awaited[p.Number] = true
		if rerun {
			e.seeRerun(ctx, acts, owner, name, pr, r)
		}
		if !start {
			continue
		}
		if run, ok := e.dispatchedRun(ctx, acts, owner, name, s); ok && (s.Run == nil || *s.Run != run) {
			s.Run = &run
			e.writeCIStart(ctx, pr, s)
		}
	}
	return awaited
}

// factoryCIWaits reports, for pr of repository full, whether the factory
// fixes it (ok: its owner row names the factory, and the daemon reads the
// factory's registry, Deps.FactoryCIOf), and then whether the factory's
// start of its CI workflow (dispatch: the repository sets ci_dispatch) or
// its re-run of a run that started no job waits at pr's head at now, by the
// rule magnum's own wait by (awaitCIRuns): GitHub took it, and it is less
// than settleMax old (or the factory found its run run again less than
// settleMax ago: Moved), or its run, or the re-run's new attempt, was queued
// or running at the factory's last read. The poll reads such a PR's checks,
// never its runs, nor magnum's own records of it: the factory imported them
// at the flip and reads the runs of its records itself (DECISIONS "The poll
// reads the checks of a PR whose factory start waits"). An owner row that
// cannot be read leaves the PR to magnum's records, as before; a factory
// registry that cannot be read waits for nothing (the PR's checks are read
// when its rollup moves: a poll or two later, never a wrong state), said
// once while its cause stays the same (poll.factory_ci_error).
func (e *Engine) factoryCIWaits(ctx context.Context, full string, pr store.PR, dispatch bool, settleMax time.Duration, now time.Time) (waits, ok bool) {
	if e.d.FactoryCIOf == nil {
		return false, false
	}
	if o, _, owned, err := e.fixOwner(ctx, pr.ID); err != nil || !owned || !o.Factory() {
		return false, false
	}
	key := fmt.Sprintf("factory_ci:%s#%d", full, pr.Number)
	recs, err := e.d.FactoryCIOf(ctx, full, pr.Number)
	if err != nil {
		if e.changed(key, err.Error()) {
			e.event(ctx, "warn", "repo:"+full, "poll.factory_ci_error", fmt.Sprintf("the factory's CI records of #%d cannot be read (%v): "+
				"the poll reads its checks when their rollup moves", pr.Number, err), nil)
		}
		return false, true
	}
	e.changed(key, "")
	s, r := recs.Start, recs.Rerun
	start := dispatch && s.Head == pr.HeadSHA && !s.At.IsZero() && s.Failed == "" && (now.Before(later(s.At, s.Moved).Add(settleMax)) || s.Run.Running())
	return start || r.Head == pr.HeadSHA && r.RerunWaits(now, settleMax), true
}

// factoryCIReader is Deps.FactoryCIOf over the factory's registry and PR
// work folders of layout l (factoryread.CIIn, read only, across processes):
// a registry, a table, a row or a push record that is not there gives no
// records, and one that cannot be read is an error.
func factoryCIReader(l paths.Layout) func(ctx context.Context, repo string, number int) (factoryread.CIRecords, error) {
	return func(ctx context.Context, repo string, number int) (factoryread.CIRecords, error) {
		return factoryread.CIIn(ctx, l, repo, number)
	}
}

// dispatchedRun is the newest run of start s's workflow at its head that
// GitHub created since the start (less ciRunSkew), as identity reads the
// runs a dispatch started (DispatchedRuns); ok is false for none, and for
// runs that were not read: identity's GitHub budget is low, it has no
// client that lists them, or the call failed (said once per distinct
// error, poll.ci_runs_error), which leaves the last read standing.
func (e *Engine) dispatchedRun(ctx context.Context, acts *ciActions, owner, name string, s ciStart) (ciRun, bool) {
	if _, low := e.githubLow(acts.identity); low {
		return ciRun{}, false
	}
	gh, err := acts.client(ctx)
	if errors.Is(err, errNoGitHub) {
		return ciRun{}, false
	}
	full := owner + "/" + name
	var runs []github.WorkflowRun
	if err == nil {
		l, ok := gh.(dispatchedRunLister)
		if !ok {
			return ciRun{}, false
		}
		runs, err = l.DispatchedRuns(ctx, owner, name, s.Workflow, s.Head)
	}
	if err != nil {
		if e.changed("ci_runs:"+full, err.Error()) {
			e.event(ctx, "warn", "repo:"+full, "poll.ci_runs_error",
				fmt.Sprintf("the runs of %s that magnum started at %s: %v", s.Workflow, textx.ShortSHA(s.Head), err), nil)
		}
		return ciRun{}, false
	}
	e.changed("ci_runs:"+full, "")
	for _, r := range runs { // newest first
		if !r.CreatedAt.Before(s.At.Add(-ciRunSkew)) {
			return ciRun{ID: r.ID, Status: r.Status, Conclusion: r.Conclusion}, true
		}
	}
	return ciRun{}, false
}

// openStartCI starts workflow, [[repo]] ci_dispatch, on the branch of pr,
// an own PR of repo under w whose required check did not run at its head
// (rule 11 asked: v.dispatch), and returns the start as the verdict reads
// it; ok is false when it did nothing and the next look asks again (the
// head's file list is not read yet, or the record could not be written).
// The start itself, its refusals, its record and its identity are
// startCI's (ci_dispatch.go), with the look's events:
// fix.open_ci_dispatch, fix.open_ci_dispatch_failed or
// fix.open_ci_dispatch_refused.
func (e *Engine) openStartCI(ctx context.Context, acts *ciActions, repo store.Repo, pr store.PR, workflow, what string) (ciStart, bool) {
	lead := what + " did not run at " + textx.ShortSHA(pr.HeadSHA)
	return e.startCI(ctx, acts, repo, pr, workflow, ciWords{
		kind:    "fix.open_ci_dispatch",
		refused: func(why string) string { return fmt.Sprintf("%s; magnum does not start %s: %s", lead, workflow, why) },
		failed: func(identity, why string) string {
			return fmt.Sprintf("%s; magnum's start of %s as %s failed: %s", lead, workflow, identity, why)
		},
		started: func(identity string) string {
			return fmt.Sprintf("%s; magnum started %s on the PR's branch as %s", lead, workflow, identity)
		},
	})
}

// cannotStartWorkflows says why GitHub refused identity a workflow start
// (HTTP 403, not its rate limit), in magnum's words: the identity cannot
// start workflows, what one of its kind needs, and the key that names an
// identity that can.
func (e *Engine) cannotStartWorkflows(identity string) string {
	need := "an App needs Actions: write, a gh login push access and the repo scope"
	if id := e.cfg.IdentityByName(identity); id != nil {
		need = "a gh login needs push access and the repo scope"
		if id.Kind == "app" {
			need = "an App needs Actions: write"
		}
	}
	return identity + " cannot start workflows, " + need + "; set [[repo]] ci_dispatch_as to an identity that can"
}

// writeCIStart records s as pr's start of its CI workflow (kvPRCIStart),
// and reports whether it did.
func (e *Engine) writeCIStart(ctx context.Context, pr store.PR, s ciStart) bool {
	b, err := json.Marshal(s)
	if err == nil {
		err = e.st.SetKV(ctx, kvPRCIStart(pr.ID), string(b))
	}
	if err != nil {
		e.warnUnlessStopped(ctx, err, "autofix open: record the start of the PR's CI", "pr", pr.ID)
		return false
	}
	return true
}
