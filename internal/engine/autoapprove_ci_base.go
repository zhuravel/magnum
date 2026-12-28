package engine

// A failing check that fails on the base branch's tip too does not hold an
// automatic approval (DECISIONS "A check that fails on the base too does not
// hold an auto-approval"): on one PR Dependency Audit was red for days on the
// PR's heads and on master alike, the reviews said so in prose, and the gate
// still refused every approval of it with "its head's checks fail". A head
// whose rollup fails is let through when each check it fails (the same
// check, store.CheckResult.Key: a check run's workflow file and name, a
// status's context) failed on the base tip the last Details fetch read
// (prs.base_sha) too, once its other checks finished; anything it cannot
// tell refuses as before. The base tip's checks are read once per tip and
// baseChecksTTL, not once per PR or tick.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The CI refusals of autoGateRefusal (the card's words). ciMissingRefusal
// is a required check with no run on the head (requiredCIOf,
// enforcedMissing), which waits as checks that run do, in the same class
// (publicCIRuns).
const (
	ciFailsRefusal   = "its head's checks fail (magnum approves it once they pass)"
	ciRunsRefusal    = "its head's checks have not finished (magnum approves it once they pass)"
	ciMissingRefusal = "its head's required checks have not run (magnum approves it once they pass)"
)

// baseChecksTTL is how long the gates keep a base tip's checks
// (baseTipChecks), a failed read too: a tip's checks change only while they
// run, and a restart reads them again.
const baseChecksTTL = 10 * time.Minute

// baseTip is a base branch's tip: its repository ("owner/name") and commit.
type baseTip struct{ repo, sha string }

// baseTipRead is a base tip's checks as read at at; ok is false when the
// read failed. retry is when a read GitHub refused for its rate limit is
// made again (the identity's reset, autoapprove_budget.go): the read is
// kept until then, or baseChecksTTL when that is later.
type baseTipRead struct {
	checks []github.Check
	ok     bool
	at     time.Time
	retry  time.Time
}

// fresh reports whether r is still the tip's read at now.
func (r baseTipRead) fresh(now time.Time) bool {
	return now.Sub(r.at) < baseChecksTTL || now.Before(r.retry)
}

// kvAutoApproveCIBase records "<head>|<run id>" once the gates let that
// head's failing checks through after that round of magnum's because the
// base tip fails them too (review.auto_approve_ci_base, once per head and
// round: the gates run on every tick until the approval posts).
func kvAutoApproveCIBase(prID int64) string { return fmt.Sprintf("pr.%d.auto_approve_ci_base", prID) }

// ciAnswer is what the CI gate (ciGateOf) says of a PR's head: why it
// holds an approval back ("" = it does not; never an error's text: a
// withdrawal posts it on GitHub), whether that is only checks that still
// run, which auto-approval waits out (waits), the CI state it decided by
// (pipeline.CIGreen, CIRunning, CIRedLikeBase, CIRed), and, when every
// failing check that counts fails on the base tip too, how many (failing)
// and that tip (base), which auto-approval records once it goes ahead on
// them (noteCIBase); the gate itself records nothing, so the judge's CI
// gate (approval_gates.go) reads the same answer. missing are the required
// checks with no run on the head that its ciMissingRefusal waits for.
type ciAnswer struct {
	why     string
	waits   bool
	state   string
	failing int
	base    string
	missing []string
}

// refusal is a as auto-approval's refusal (autoGateRefusal), with its class:
// checks that run or have not run (ciRunsRefusal, ciMissingRefusal) or fail
// (ciFailsRefusal).
func (a ciAnswer) refusal() autoRefusal {
	r := autoRefusal{why: a.why, waits: a.waits, ci: a.state}
	if a.why == ciMissingRefusal && len(a.missing) > 0 {
		r.missing = missingWhat(a.missing)
	}
	switch a.why {
	case ciRunsRefusal, ciMissingRefusal:
		r.public = publicCIRuns
	case ciFailsRefusal:
		r.public = publicCIFails
	}
	return r
}

// ciGateOf is the CI gate of c's head, read as magnum sees its checks
// (ciView: a required check GitHub's rollup leaves out, read at the head,
// is one of them; seenPR: a check the repository's ignore_checks names is
// absent, and the rollup derived from the rest of the head's complete
// checks): where the
// repository sets required_checks, the checks it names decide in place of
// the rollup (requiredCIRefusal: one outside the list neither fails nor
// runs, and one the list names with no run on the head waits where the
// repository sets ci_dispatch, else leaves the gate to the rollup; an
// entry that names only ignored checks does not count, seenRequired); else
// a rollup that fails goes to the base-tip comparison (failingCIRefusal),
// one that runs waits (ciRunsRefusal), and any other (passed, none) lets
// it through. Either way a check GitHub requires on the PR's base with no
// run at the head (enforcedMissing) waits (ciMissingRefusal): GitHub will
// not merge that head, though the list GitHub's rulesets declare decides
// nothing else here. A rollup the registry never read (a NULL ci_state:
// the poll's CI read failed, or the PR was never fetched in full) lets it
// through too, as pipeline.CIUnknown, so that the judge's event can tell
// "never read" from "passed".
func (e *Engine) ciGateOf(ctx context.Context, c store.RepoPR) ciAnswer {
	c.PR = e.ciView(ctx, c.Repo, c.PR)                                                       // ci_view.go: the required checks the rollup leaves out
	enforced := e.enforcedMissingOf(ctx, c.Repo, c.PR)                                       // autoapprove_required.go
	required := seenRequired(c.PR, e.cfg.RequiredChecks(c.Repo), e.cfg.IgnoreChecks(c.Repo)) // ignore_checks.go
	c.PR = e.seenPR(c.Repo, c.PR)
	pr := c.PR
	if r, ok := requiredCIOf(pr, required, e.cfg.CIDispatch(c.Repo) != ""); ok {
		r.Missing = withMissing(r.Missing, enforced)
		return e.requiredCIRefusal(ctx, c, r) // autoapprove_required.go: the rollup does not decide
	}
	missing := ciAnswer{why: ciMissingRefusal, waits: true, state: pipeline.CIRunning, missing: enforced}
	if pr.CIState == nil {
		if len(enforced) > 0 {
			return missing
		}
		return ciAnswer{state: pipeline.CIUnknown}
	}
	switch strings.ToUpper(*pr.CIState) {
	case "FAILURE", "ERROR":
		return e.failingCIRefusal(ctx, c, len(enforced) > 0)
	case "PENDING", "EXPECTED":
		return ciAnswer{why: ciRunsRefusal, waits: true, state: pipeline.CIRunning}
	}
	if len(enforced) > 0 {
		return missing
	}
	return ciAnswer{state: pipeline.CIGreen}
}

// failingCIRefusal is the CI gate's answer for c, whose head's rollup
// fails: failsLikeTheBase for every check the head's stored checks (pr.CI,
// read on the head, every one listed; those ignore_checks names left out
// by ciGateOf) fail and whether any of them still runs (GitHub's rollup
// fails as soon as one check fails) or a check GitHub requires has no run
// (missing); ciFailsRefusal when it cannot tell (no checks stored for the
// head, or not every one).
func (e *Engine) failingCIRefusal(ctx context.Context, c store.RepoPR, missing bool) ciAnswer {
	ci := c.PR.CI
	if ci == nil || ci.SHA != c.PR.HeadSHA || !ci.Complete {
		return ciAnswer{why: ciFailsRefusal, state: pipeline.CIRed}
	}
	var failed []store.CheckResult
	running := missing
	for _, ch := range ci.Checks {
		switch ch.State {
		case store.CheckFailed:
			failed = append(failed, ch)
		case store.CheckPending:
			running = true
		}
	}
	return e.failsLikeTheBase(ctx, c, failed, running)
}

// failsLikeTheBase is the CI gate's answer for failed, the failing checks
// of c's head that count (every one, or those required_checks names:
// requiredCIRefusal): through (pipeline.CIRedLikeBase, with their number
// and the tip) when each failed on the base tip (pr.BaseSHA) too, the same
// check (store.CheckResult.Key), and no check that counts still runs
// (running); ciRunsRefusal, which waits, when they match but one still
// runs; ciFailsRefusal otherwise, and when it cannot tell (no failed
// check, no base tip, a read that failed).
func (e *Engine) failsLikeTheBase(ctx context.Context, c store.RepoPR, failed []store.CheckResult, running bool) ciAnswer {
	red := ciAnswer{why: ciFailsRefusal, state: pipeline.CIRed}
	base := deref(c.PR.BaseSHA)
	if len(failed) == 0 || base == "" {
		return red
	}
	checks, ok := e.baseTipChecks(ctx, c, base)
	if !ok {
		return red
	}
	for _, f := range failed {
		if !slices.ContainsFunc(checks, func(b github.Check) bool {
			return checkResult(b).Key() == f.Key() && b.State == github.CheckFailed
		}) {
			return red
		}
	}
	if running {
		return ciAnswer{why: ciRunsRefusal, waits: true, state: pipeline.CIRunning}
	}
	return ciAnswer{state: pipeline.CIRedLikeBase, failing: len(failed), base: base}
}

// baseTipChecks is the checks of c's base tip sha, read as its watch's poll
// identity and kept baseChecksTTL; ok is false when they cannot be read (no
// watch or client, no read while the identity's GitHub budget holds
// auto-approval's reads, a failed read, logged at info: a reason never
// carries an error's text). A read GitHub refused for its rate limit is
// kept until the identity's reset, and a read the daemon's stop cut short
// is not kept. baseMu guards the cache, held for no GitHub read, so a
// round's judge gate (approval_gates.go) never waits behind auto-approval's
// writes under autoMu; two reads of one tip at once both go out, and the
// later one is kept.
func (e *Engine) baseTipChecks(ctx context.Context, c store.RepoPR, sha string) ([]github.Check, bool) {
	k, now := baseTip{c.Repo, sha}, e.now()
	e.baseMu.Lock()
	r, hit := e.baseChecks[k]
	e.baseMu.Unlock()
	if hit && r.fresh(now) {
		return r.checks, r.ok
	}
	w := e.cfg.WatchFor(c.Repo)
	if w == nil {
		return nil, false
	}
	gh := e.gh(w.PollIdentity)
	if gh == nil || e.autoReadHeld(w.PollIdentity, 0) {
		return nil, false
	}
	repo := repoOf(c.Repo)
	checks, err := gh.CommitChecks(ctx, repo.Owner, repo.Name, sha)
	read := baseTipRead{checks: checks, ok: err == nil, at: now}
	if err != nil {
		if ctx.Err() != nil {
			return nil, false
		}
		if errors.Is(err, github.ErrRateLimited) {
			read.retry = e.autoRetryAt(w.PollIdentity)
			e.log.Info("auto approval: the base tip's checks; GitHub refused the read for its rate limit, read again after the reset",
				"pr", c.PR.ID, "base", textx.ShortSHA(sha), "identity", w.PollIdentity, "until", read.retry, "err", err)
		} else {
			e.log.Info("auto approval: the base tip's checks", "pr", c.PR.ID, "base", textx.ShortSHA(sha), "err", err)
		}
	}
	e.baseMu.Lock()
	defer e.baseMu.Unlock()
	for old, r := range e.baseChecks {
		if !r.fresh(now) {
			delete(e.baseChecks, old)
		}
	}
	if e.baseChecks == nil {
		e.baseChecks = map[baseTip]baseTipRead{}
	}
	e.baseChecks[k] = read
	return checks, err == nil
}

// noteCIBase records review.auto_approve_ci_base for c's head and round
// sum, once (kvAutoApproveCIBase): its n failing checks fail on the base
// tip sha too, so the approval goes ahead. The event names no check: the
// checks' names are the repository's workflows', kept in the registry.
func (e *Engine) noteCIBase(ctx context.Context, c store.RepoPR, sum store.ReviewSummary, n int, sha string) {
	pr := c.PR
	key, mark := kvAutoApproveCIBase(pr.ID), pr.HeadSHA+"|"+sum.RunID
	if v, _ := e.getKV(ctx, key); v == mark {
		return
	}
	e.setKV(ctx, key, mark)
	tip := "the base branch's tip"
	if b := deref(pr.BaseRef); b != "" { // shell-safe: classify refuses another base first
		tip = b + "'s tip"
	}
	repo := repoOf(c.Repo)
	e.event(ctx, "info", prSubject(repo, pr.Number), "review.auto_approve_ci_base",
		fmt.Sprintf("%s#%d: its head's %s %s on %s %s too; the approval goes ahead", repo.FullName(), pr.Number,
			textx.Count(n, "failing check", "failing checks"), textx.Plural(n, "fails", "fail"), tip, textx.ShortSHA(sha)),
		map[string]any{"head_sha": pr.HeadSHA, "run_id": sum.RunID, "base_sha": sha, "failing": n})
}
