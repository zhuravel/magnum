package factory

// The factory's CI fix by request (`magnum fix --ci`, ReqFixCI; DECISIONS
// "The factory's CI fix by request", the port of the engine's fix_ci.go):
// a fix loop whose first cycle fixes your PR's failed required CI, on the
// rules of rule 11 (fixwork's CIWorkOf and CIFixWords, the engine's words),
// read from magnum's registry (the PR's checks, its repository's required
// checks, the PR's files, magnum's last review: MagnumFixes.FixCI) and from
// GitHub (the base's CI as the watch's poll identity; the failed jobs and
// their logs as [[repo]] ci_dispatch_as, else the poll identity, in an
// Actions batch: PRCI), never as the fixer's pane. It refuses, with rule
// 11's words, a head where nothing failed (a check that did not run is
// ci_dispatch's or yours, one that still runs waits), a failure red or never
// run on the base, a PR that changes its own CI config, a check that is no
// Actions job, the cap of 3, a head magnum has not reviewed or whose review
// leaves work (f fixes it first), a fix already queued or at work, a drain
// and a GitHub budget below the floor (ask again after: a CI fix is never
// held for them). It reads the base and the failed jobs itself when the
// PR's record lacks them for the head, its dry run too: the plan its y/N
// asks (FixPlan, ReqFixCI) starts nothing and writes nothing to GitHub, but
// reads why the check failed as a start would, once for the head, and
// keeps it (the PR work's CI record, ci-failures.json in the PR work's
// folder, fix.ci_read) for the start; its y binds the start to the head,
// the failed set and the CI fix's count, for fixAskedWait (askedRefusal).
// A start records the CI fix before it (fixwork.CIFixRecord, the record
// T4a.1 imported and the factory keeps: PRWork.CIFix), so the cap holds
// across a restart, and queues the loop's first cycle at the head, which
// waits in line as any fix (fix_max_active, the factory's holds) and starts
// only at that head, and only while rule 11, read again from magnum's
// registry alone, still gives it as the ask did (ciStartRefusal: its check
// may pass while it waits). Its fixer works in CI-only mode (prompts/fix.md) from
// ci-failures.json beside its report, and pushes with `magnum push --ci`,
// which refuses a change to CI config. The CI fix starts on the PR's head,
// as the factory's other first cycles do until T4c merges the parent first.
// The next cycles fix the re-review's findings as any loop's, leaving alone
// what waits for you as the ledger's last read sorts it
// (fixwork.Ledger.LastReadWaits of the factory's ledger, factoryLedger:
// no change request waits there by pushback). Each end records the CI fix's outcome
// (noteCIFixOutcome): pushed, cannot (the fixer's class word, the loop
// ending quietly), failed, stopped, lost (an end that knows none), or
// unstarted for a start whose turn never went out (it does not count).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// PRCI is the fix lane's GitHub reads of a PR's CI (Deps.CI): a commit and
// its first parents with their checks as an identity (BaseChecks, the
// base's CI as the watch's poll identity), and a batch of Actions calls as
// an identity (Actions: its CI reader and the release of the token minted
// for the batch, which revokes it; a dedicated fixer App mints one with
// Actions added, config's DaemonMintsActions, never in a file or a pane).
type PRCI interface {
	BaseChecks(ctx context.Context, name, owner, repo, sha string) ([]github.CommitWithChecks, error)
	Actions(ctx context.Context, name string) (CIActionsClient, func(), error)
}

// CIClients is PRCI over a *github.Client per identity (client, as
// ThreadClients makes them) and, for an identity whose App mints a token
// of the daemon's own with Actions added (mints), its source (source, an
// identity.App's ActionsEnv): the batch's client is the identity's own over
// that token's env (github.Client.WithEnv).
type CIClients struct {
	client func(name string) (*github.Client, error)
	source func(name string) (identity.Source, bool)
	mints  func(name string) bool
	log    *slog.Logger
}

var _ PRCI = (*CIClients)(nil)

// NewCIClients is PRCI over client (a GitHub client of an identity by
// name), source (its identity's source) and mints (config's
// DaemonMintsActions).
func NewCIClients(client func(name string) (*github.Client, error), source func(name string) (identity.Source, bool), mints func(name string) bool,
	log *slog.Logger) *CIClients {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &CIClients{client: client, source: source, mints: mints, log: log}
}

// BaseChecks reads sha of owner/repo and its first parents with their
// checks as identity name.
func (c *CIClients) BaseChecks(ctx context.Context, name, owner, repo, sha string) ([]github.CommitWithChecks, error) {
	gh, err := c.client(name)
	if err != nil {
		return nil, err
	}
	return gh.FirstParentChecks(ctx, owner, repo, sha)
}

// actionsMinter is an identity that mints a token of the daemon's own for
// a batch of Actions calls (*identity.App has it).
type actionsMinter interface {
	ActionsEnv(ctx context.Context) (map[string]string, func(), error)
}

var _ actionsMinter = (*identity.App)(nil)

// Actions is a batch of Actions calls as identity name: its own client, or
// for an App that mints one (mints), its client over a token minted for
// the batch, which the release revokes.
func (c *CIClients) Actions(ctx context.Context, name string) (CIActionsClient, func(), error) {
	gh, err := c.client(name)
	if err != nil {
		return nil, func() {}, err
	}
	if c.mints == nil || !c.mints(name) {
		return gh, func() {}, nil
	}
	src, ok := c.source(name)
	m, minter := src.(actionsMinter)
	if !ok || !minter {
		return nil, func() {}, fmt.Errorf("no GitHub client of %s over a token of its own", name)
	}
	env, release, err := m.ActionsEnv(ctx)
	if err != nil {
		return nil, func() {}, err
	}
	return gh.WithEnv(env), release, nil
}

// ciAsk is what a CI fix of a PR read before its plan or its start: the PR
// work, magnum's PR, the facts rule 11 decides from, the failed required
// entries and the CI fixes the PR had (Starts; this one is the next).
type ciAsk struct {
	w       registry.PRWork
	ci      FixCIPR
	f       fixwork.Facts
	entries []string
	role    config.Role
}

// errCINeverHeld ends a CI fix's refusal for a hold it does not wait out.
const errCINeverHeld = "a CI fix is never held"

// ciFixAsk reads PR pr for a CI fix (the file's comment) and refuses it
// with rule 11's words, or returns what the plan and the start need: the
// base read and the failed jobs read when the record lacks them for the
// head, recorded in the PR work.
func (e *Engine) ciFixAsk(ctx context.Context, pr PRRef) (ciAsk, error) {
	label := prLabel(pr)
	if e.drainsHeld() {
		return ciAsk{}, fmt.Errorf("the factory daemon drains for a restart: ask again after it (%s)", errCINeverHeld)
	}
	watch := e.cfg.WatchFor(pr.Repo)
	if watch == nil {
		return ciAsk{}, fmt.Errorf("%s is not watched (no [[watch]] covers it)", pr.Repo)
	}
	w, err := e.fixWorkAskable(ctx, pr)
	if err != nil {
		return ciAsk{}, err
	}
	if w.Phase == registry.PRWorkQueued {
		return ciAsk{}, fmt.Errorf("a fix of %s is queued: its push runs CI again; ask after it", label)
	}
	role, why := e.fixerRoleOf(watch, pr.Repo)
	if why != "" {
		return ciAsk{}, errors.New(why)
	}
	if why, low := e.threadsLow(ctx, w); low {
		return ciAsk{}, fmt.Errorf("%s; ask again once it recovers: %s", why, errCINeverHeld)
	}
	ci, err := e.d.Fixes.FixCI(ctx, pr, e.cfg.RequiredChecks(pr.Repo))
	switch {
	case err != nil:
		return ciAsk{}, fmt.Errorf("magnum's registry cannot read %s (%w): nothing was done; ask again", label, err)
	case !ci.Found:
		return ciAsk{}, fmt.Errorf("magnum's registry has no %s", label)
	case ci.PR.GHState != store.GHOpen:
		return ciAsk{}, fmt.Errorf("%s is not open", label)
	}
	a := ciAsk{w: w, ci: ci, role: role}
	if err := e.ciVerdict(ctx, &a, nil); err != nil {
		return ciAsk{}, err
	}
	return a, nil
}

// ciEntriesMoved is why a queued CI fix whose failed required checks are
// another set at its start is dropped: the engine's movedSince words of a
// y asked about other checks.
const ciEntriesMoved = "the failed required checks changed since the question: ask again"

// ciVerdict is rule 11 on a CI fix of magnum's PR a.ci for PR work a.w,
// whose record holds the PR's CI fixes before this one: it gathers the
// facts (ciFacts, with a try by hand's AtHead), refuses in rule 11's words
// a head where nothing failed, one magnum has not reviewed and one whose
// review leaves work, decides by CIWorkOf and CIFixWords, and sets the
// failed entries the CI fix fixes (a.entries). The ask (queued nil) reads
// the base's CI and the failed jobs on GitHub when the record lacks them
// for the head. The start of a queued CI fix (queued: its start, which
// a.w's record leaves out, so it neither counts toward the cap nor stands
// as the CI fix at the head) reads the base's CI when that read is due, as
// the ask does, in one call as the poll identity (P3-2 of the review of
// T4b's fix round), and leaves the queued start out of the facts again
// after it (readCIBase hands back the stored record, the start in it); a
// read that fails, a check that still runs on the base and a due read
// below the floor wait in line (ciStartWait), and only rule 11 on the
// base's new tip, red or never run there, drops it. It never reads the
// failed jobs: a read of them that is due refuses it, saying so, and the
// failed entries must still be its start's, else the engine's movedSince
// words. A standing read of a run magnum named is checked against the
// head's runs once that check is due (ciStartRunMoved), and a run that
// ran again since refuses it too. The ask and the start share it, so the
// two cannot drift (F1 of T4b's review; M1 of its fix round's brief check).
func (e *Engine) ciVerdict(ctx context.Context, a *ciAsk, queued *fixwork.CIFixStart) error {
	label := prLabel(PRRef{Repo: a.w.Repo, Number: a.w.Number})
	ci := a.ci
	a.f = e.ciFacts(ctx, ci, a.w)
	head := ci.PR.HeadSHA
	short := textx.ShortSHA(head)
	switch f := a.f; {
	case f.CI.Failed == "" && len(f.CI.Missing) > 0:
		return fmt.Errorf("%s did not run at %s: nothing failed to fix (ci_dispatch starts it, or you run it)", fixwork.MissingWhat(f.CI.Missing), short)
	case f.CI.Failed == "" && f.CI.Pending:
		return fmt.Errorf("CI at %s still runs: nothing failed yet", short)
	case f.CI.Failed == "":
		return fmt.Errorf("nothing to fix: no required check failed at %s", short)
	case len(f.CI.FailedRuns) == 0:
		return fmt.Errorf("%s failed at %s, and no required check names the failure: magnum fixes a failed required check alone", f.CI.Failed, short)
	case store.Deref(ci.PR.ReviewedSHA) != head || !ci.HasReview:
		return fmt.Errorf("magnum has not reviewed %s yet: its review comes first", short)
	}
	sum := ci.Review
	if fixwork.ReviewWork(sum, fixwork.P3Calls{}, e.reviewDescribes(a.w.Repo, a.w.Number, sum.SHA)) {
		return fmt.Errorf("magnum's review of %s leaves work: f fixes it first, then the CI after its push", textx.ShortSHA(sum.SHA))
	}
	a.f.Sum = &sum
	if queued != nil && !slices.Equal(fixwork.CIEntries(a.f.CI.FailedRuns), queued.Entries) {
		return errors.New(ciEntriesMoved)
	}
	switch c := a.f.CIFix; {
	case c.BaseDue && queued != nil && a.f.Low:
		return ciStartWait{fmt.Sprintf("reading %s's CI for the failure at %s waits for the GitHub budget", c.BaseName, short)}
	case c.BaseDue && !a.f.Low:
		e.readCIBase(ctx, a, e.pollIdentity(a.w))
		if queued != nil { // readCIBase took the stored record, the queued start in it (M1's trap)
			a.w = withoutQueued(a.w)
			a.f.CIFix = e.ciFixFacts(a.ci, a.w, a.f)
		}
	}
	if queued != nil {
		switch c := a.f.CIFix; {
		case c.Base == "" && c.BaseFailed:
			return ciStartWait{fmt.Sprintf("%s's CI could not be read for the failure at %s; the start reads it again at %s", c.BaseName, short,
				fixwork.WaitClock(c.BaseRetry, e.now()))}
		case c.Base == fixwork.CIBaseRunning:
			return ciStartWait{fmt.Sprintf("%s still runs on %s at %s; the start reads it again at %s", a.f.CI.Failed, c.BaseName,
				textx.ShortSHA(c.BaseSHA), fixwork.WaitClock(c.BaseRetry, e.now()))}
		}
	}
	refusal := func() (recheck bool, err error) {
		if _, ok := fixwork.CIWorkOf(a.f, nil, nil); ok {
			return false, nil
		}
		_, why, _, _, recheck := fixwork.CIFixWords(a.f, short)
		return recheck, errors.New(why)
	}
	recheck, err := refusal()
	switch {
	case queued != nil && err != nil:
		return err
	case queued != nil && (a.f.CIFix.Read.Head == "" || a.f.CIFix.Read.File == ""):
		return fmt.Errorf("why the CI at %s failed has not been read: `magnum fix --ci %s` reads it", short, label)
	case queued != nil && e.ciStartRunMoved(ctx, a):
		return fmt.Errorf("the run magnum named at %s ran again since why it failed was read: `magnum fix --ci %s` reads it again", short, label)
	case queued != nil:
		a.entries = fixwork.CIEntries(a.f.CI.FailedRuns)
		return nil
	case err != nil && !recheck: // a read that listed no failed job is checked again below
		return err
	}
	acts := e.ciActs(a.w)
	defer acts.end()
	// fix_ci_read.go: the read, unless one stands whose runs did not move since (ciRunMoved)
	e.ensureCIRead(ctx, ciReader{w: &a.w, ci: a.ci, f: &a.f, acts: acts, facts: func() { a.f = e.ciFacts(ctx, a.ci, a.w) }})
	if a.f.CI.Failed == "" { // the run magnum named ran again since it failed: the failure is taken back
		again := a.f.CIStart.Workflow + " was run again at " + short + " after magnum's run of it failed"
		if a.f.CIStart.Moved.IsZero() && a.f.CIRerun.Run != nil {
			again = a.f.CIRerun.Run.Named() + " was run again at " + short + " after magnum's re-run of it failed"
		}
		return errors.New(again + ": nothing failed to fix")
	}
	if _, err := refusal(); err != nil {
		return err
	}
	a.entries = fixwork.CIEntries(a.f.CI.FailedRuns)
	return nil
}

// ciActs is a batch of Actions calls for PR work w (ciBatch), as [[repo]]
// ci_dispatch_as, else the watch's poll identity.
func (e *Engine) ciActs(w registry.PRWork) *ciBatch {
	return &ciBatch{ci: e.d.CI, as: cmp.Or(e.cfg.CIDispatchAs(w.Repo), e.pollIdentity(w))}
}

// ciStartRunMoved is ciRunMoved at the start of a's queued CI fix (P2-1 of
// T4d.4's review): a standing read of a run magnum named whose check against
// the head's runs is due (ciRunCheckDue) is checked, in a batch of its own,
// released before the fixer starts. True when the run moved or a newer
// attempt of it failed again: the start never reads the failed jobs, and
// your y was bound to the plan of the read that stands, so the fix is
// dropped and your next ask reads the run again (A1 of the fix round's
// brief check). The check's record of when it checked hands back the stored
// record, its queued start in it, so it writes into a copy of a.w.
func (e *Engine) ciStartRunMoved(ctx context.Context, a *ciAsk) bool {
	acts := e.ciActs(a.w)
	defer acts.end()
	w := a.w
	return e.ciRunMoved(ctx, ciReader{w: &w, ci: a.ci, f: &a.f, acts: acts})
}

// ciStartRefusal is why PR work w's queued CI fix s does not start
// (fixStartable), read from magnum's registry (FixCI), and the base's CI
// and the head's runs on GitHub when those reads are due: rule 11 on the PR
// as it is now, by the ask's own verdict (ciVerdict) over w's record
// without s, so s counts neither toward the cap nor as the CI fix at the
// head. A check that passed while the CI fix waited in line, another failed
// set, a read of the failed jobs that is due again, a run magnum named that
// ran again since its read (ciStartRunMoved) and anything else rule 11
// refuses (a base red or never run at its new tip among it) drop it
// (dropStart: fix.dropped and an alert, its start unstarted); a read of
// magnum's registry that fails, and a read of the base that fails, still
// runs there or waits for the GitHub budget (ciStartWait), wait in line,
// tried again at a later tick; a read of the head's runs that fails leaves
// the read standing, as ciRunMoved's does.
func (e *Engine) ciStartRefusal(ctx context.Context, w registry.PRWork, ref PRRef, s fixwork.CIFixStart) startRefusal {
	ci, err := e.d.Fixes.FixCI(ctx, ref, e.cfg.RequiredChecks(ref.Repo))
	switch {
	case err != nil:
		return startRefusal{why: "magnum's registry cannot read the PR's CI (" + err.Error() + ")", retry: true}
	case !ci.Found || ci.PR.GHState != store.GHOpen:
		return startRefusal{why: "magnum's registry has the PR closed or has no row of it"}
	}
	a := ciAsk{w: withoutQueued(w), ci: ci} // queuedCIFix: s is the record's newest start
	err = e.ciVerdict(ctx, &a, &s)
	if wait, ok := errors.AsType[ciStartWait](err); ok {
		return startRefusal{why: "the queued CI fix waits: " + wait.why, retry: true}
	}
	if err != nil {
		return startRefusal{why: "the queued CI fix is dropped: " + err.Error(), dropped: true}
	}
	return startRefusal{}
}

// ciStartWait is ciVerdict's answer to the start of a queued CI fix whose
// read of the base's CI it waits on (why): it failed, it still runs there,
// or it waits for the GitHub budget. The CI fix stays in line.
type ciStartWait struct{ why string }

func (w ciStartWait) Error() string { return w.why }

// withoutQueued is PR work w with its record's newest CI fix start, the
// queued one (queuedCIFix), left out: what the start's verdict counts.
func withoutQueued(w registry.PRWork) registry.PRWork {
	if n := len(w.CIFix.Starts); n > 0 {
		w.CIFix.Starts = slices.Clone(w.CIFix.Starts[:n-1])
	}
	return w
}

// ciFacts are rule 11's facts of the CI of magnum's PR ci for PR work w:
// the head's required CI (fixwork.HeadCI), with a check that did not run
// failed where the run magnum started or re-ran at the head ended failure
// (fixwork.CIShape3, from the records the PR work keeps), the poll
// identity's budget, the ledger and the CI fix facts of the record.
func (e *Engine) ciFacts(ctx context.Context, ci FixCIPR, w registry.PRWork) fixwork.Facts {
	p := e.cfg.Pipeline
	f := fixwork.Facts{Now: e.now(), PR: ci.PR, Ledger: w.Ledger,
		Settle: fixwork.Settle{Quiet: p.SettleQuiet.Duration, Max: p.SettleMax.Duration, Late: p.MagnumLateAfter.Duration}}
	e.ciHeadFacts(ci, w, &f) // fix_ci_read.go
	if e.d.Threads != nil {
		_, f.Low = e.threadsLow(ctx, w)
	}
	f.CIFix = e.ciFixFacts(ci, w, f)
	return f
}

// ciFixFacts are f's CI fix facts of PR work w's record (fixwork.CIFixFactsOf),
// by hand: a try by hand may follow a cannot at the head (the engine's
// byHand), so none stands there.
func (e *Engine) ciFixFacts(ci FixCIPR, w registry.PRWork, f fixwork.Facts) fixwork.CIFixFacts {
	c := fixwork.CIFixFactsOf(w.CIFix, ci.Files, ci.Listed, nil, ci.PR, cmp.Or(store.Deref(ci.PR.BaseRef), ci.Repo.DefaultBranch), f, w.Ledger)
	c.AtHead = fixwork.CIFixStart{}
	return c
}

// readCIBase reads the CI of the PR's base for a's failed checks, as
// identity (the watch's poll identity), into the PR work's CI record
// (recordCIBase, which the look shares) and gathers the facts again.
func (e *Engine) readCIBase(ctx context.Context, a *ciAsk, identity string) {
	if e.recordCIBase(ctx, &a.w, a.ci, a.f.CI.FailedRuns, a.w.Ledger, identity) {
		a.f.CIFix = e.ciFixFacts(a.ci, a.w, a.f)
	}
}

// ciNote reports whether cause (a read's error at PR work w, by what: ""
// for one that worked) is new since the last one, so an error is said once
// while it stays the same.
func (e *Engine) ciNote(w registry.PRWork, what, cause string) bool {
	key := fmt.Sprintf("%s:%d", what, w.ID)
	if e.ciErrs == nil {
		e.ciErrs = map[string]string{}
	}
	if e.ciErrs[key] == cause {
		return false
	}
	e.ciErrs[key] = cause
	return cause != ""
}

// ciFixPlan is the plan of a CI fix of pr (Plan's ReqFixCI): what it would
// fix and as whom, and what its y/N binds (the head, the failed entries
// and the CI fix's number).
func (e *Engine) ciFixPlan(ctx context.Context, pr PRRef) (FixPlan, error) {
	a, err := e.ciFixAsk(ctx, pr)
	if err != nil {
		return FixPlan{}, err
	}
	n := a.f.CIFix.Starts + 1
	text := fmt.Sprintf("%s%s: %s fixes %s at %s (%s) in a checkout it claims as %s, CI fix %d of %d: %d of %d fix loops at work", ciFixDry,
		prLabel(pr), a.role.Name, a.f.CI.Failed, textx.ShortSHA(a.ci.PR.HeadSHA), textx.Count(a.f.CIFix.Read.Jobs, "failed job", "failed jobs"),
		e.fixerLogin(a.role), n, fixwork.CIFixMax, e.fixAtWork(ctx), max(e.cfg.Factory.FixMaxActive, 1))
	return FixPlan{Asked: FixAsked{Head: a.ci.PR.HeadSHA, Entries: a.entries, Count: n, At: e.now().UTC()}, Text: text}, nil
}

// ciFixDry is how the words of a CI fix's plan start (FixPlan.Text), as
// the engine's (engine.CIFixDry).
const ciFixDry = "dry run: would fix the failed CI of "

// fixerLogin is the login role's fixer pushes as: its identity's login,
// else "you" (a gh fixer pushes as you).
func (e *Engine) fixerLogin(role config.Role) string {
	if id := e.cfg.IdentityByName(role.Identity); id != nil && id.Login != "" && e.cfg.DedicatedFixApp(role.Identity) {
		return id.Login
	}
	return "you"
}

// ciFixStart starts a CI fix of pr (ReqFixCI's start, a bound y already
// checked against the plan now): its record before the start
// (noteCIFixStart), then its first cycle queued at the head.
func (e *Engine) ciFixStart(ctx context.Context, pr PRRef) (string, error) {
	a, err := e.ciFixAsk(ctx, pr)
	if err != nil {
		return "", err
	}
	head := a.ci.PR.HeadSHA
	n := a.f.CIFix.Starts + 1
	if err := e.noteCIFixStart(ctx, &a.w, head, a.entries, fixBy); err != nil {
		return "", fmt.Errorf("%s: the CI fix could not be recorded before its start (%w); nothing started", prLabel(pr), err)
	}
	cycles := e.fixCap(pr.Repo)
	e.dropAsk(a.w) // fix_open_start.go: the fix is the CI fix you asked, no other's
	if err := e.reg.UpdatePRWork(ctx, a.w.ID, []string{a.w.Phase}, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Set("head", head)
		u.Set("cycle", 1)
		u.Set("cap", cycles)
	}); err != nil {
		e.noteCIFixOutcome(ctx, a.w.ID, head, fixwork.CIOutcomeUnstarted, "", "")
		return "", err
	}
	delete(e.fixNotes, a.w.ID)
	e.event(ctx, a.w.TaskID, "fix.queued", registry.PhaseInfo, fmt.Sprintf("%s: a CI fix of %s at %s is queued (CI fix %d of %d, cycle 1 of %d)",
		workKey(a.w), a.f.CI.Failed, textx.ShortSHA(head), n, fixwork.CIFixMax, cycles))
	e.Kick()
	starts := fmt.Sprintf("it starts when one of %d fix loops is free", max(e.cfg.Factory.FixMaxActive, 1))
	if wt := e.queuedWaitOf(ctx, a.w); wt.after != "" {
		starts = "it starts " + wt.after + " (" + wt.why + ")"
	}
	return fmt.Sprintf("fixing the failed CI of %s: %s fixes %s at %s (%s), CI fix %d of %d; %s, if the PR is still at %s; `magnum fix --stop %s` "+
		"stops it", prLabel(pr), a.role.Name, a.f.CI.Failed, textx.ShortSHA(head), textx.Count(a.f.CIFix.Read.Jobs, "failed job", "failed jobs"), n,
		fixwork.CIFixMax, starts, textx.ShortSHA(head), prLabel(pr)), nil
}

// fixBy is who asks a fix by hand, as the engine's fixBy.
const fixBy = "magnum fix"

// updateCIFix changes PR work w's CI record by fn and writes it, w taking
// the new record; fn returns false to write nothing. The fix lane's
// requests and ticks run on one goroutine, so no other writer interleaves.
func (e *Engine) updateCIFix(ctx context.Context, w *registry.PRWork, fn func(r *fixwork.CIFixRecord) bool) error {
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err != nil {
		return err
	}
	rec := cur.CIFix
	rec.Starts = slices.Clone(rec.Starts)
	if !fn(&rec) {
		*w = cur
		return nil
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.CIFix(rec) }); err != nil {
		return err
	}
	cur.CIFix = rec
	*w = cur
	return nil
}

// noteCIFixStart records a CI fix of entries at head by by before its start
// (the record's Starts). It takes the place of an unstarted one at the head,
// so the record keeps one of them per head at most.
func (e *Engine) noteCIFixStart(ctx context.Context, w *registry.PRWork, head string, entries []string, by string) error {
	return e.updateCIFix(ctx, w, func(r *fixwork.CIFixRecord) bool {
		s := fixwork.CIFixStart{Head: head, Entries: entries, At: e.now().UTC(), By: by}
		if n := len(r.Starts); n > 0 && r.Starts[n-1].Head == head && r.Starts[n-1].Outcome == fixwork.CIOutcomeUnstarted {
			r.Starts[n-1] = s
			return true
		}
		r.Starts = append(r.Starts, s)
		return true
	})
}

// noteCIFixOutcome sets the outcome of PR work id's CI fix at head that has
// none yet (the newest such), with why and the head it pushed: the first end
// that knows says it, and a later one (the loop's end after its push) does
// not overwrite it. A record that cannot be written is logged.
func (e *Engine) noteCIFixOutcome(ctx context.Context, id int64, head, outcome, why, pushed string) {
	w := registry.PRWork{ID: id}
	err := e.updateCIFix(ctx, &w, func(r *fixwork.CIFixRecord) bool {
		for i, s := range slices.Backward(r.Starts) {
			if s.Head == head && s.Outcome == "" {
				r.Starts[i].Outcome, r.Starts[i].Why, r.Starts[i].Pushed = outcome, why, pushed
				return true
			}
		}
		return false
	})
	if err != nil {
		e.log.Warn("fix lane: record the end of a CI fix", "work", id, "err", err)
	}
}

// queuedCIFix is the CI fix PR work w's queued first cycle is: the newest
// start of its record at w's head with no outcome yet (ok false: a plain
// fix, or a next cycle).
func queuedCIFix(w registry.PRWork) (fixwork.CIFixStart, bool) {
	if w.Cycle > 1 || len(w.CIFix.Starts) == 0 {
		return fixwork.CIFixStart{}, false
	}
	s := w.CIFix.Starts[len(w.CIFix.Starts)-1]
	return s, s.Head == w.Head && s.Outcome == ""
}

// queuedCIFix is queuedCIFix of PR work w, whose head may be the daemon's
// merge of the parent made on the head the CI fix was asked at
// (fix_parent.go: sameHead).
func (e *Engine) queuedCIFix(w registry.PRWork) (fixwork.CIFixStart, bool) {
	if s, ok := queuedCIFix(w); ok || w.Cycle > 1 || len(w.CIFix.Starts) == 0 {
		return s, ok
	}
	s := w.CIFix.Starts[len(w.CIFix.Starts)-1]
	return s, s.Outcome == "" && e.sameHead(w, s.Head, w.Head)
}

// ciUnstarted records PR work w's queued CI fix, which left the queue with
// no turn of its fixer (dropped, refused, stopped, switched off), as
// unstarted: it does not count toward the cap.
func (e *Engine) ciUnstarted(ctx context.Context, w registry.PRWork) {
	if s, ok := e.queuedCIFix(w); ok {
		e.noteCIFixOutcome(ctx, w.ID, s.Head, fixwork.CIOutcomeUnstarted, "", "")
	}
}

// ciLoopEnd records the end of PR work w's loop l, begun as a CI fix (its
// CIHead), with outcome ("" when its end knows none: lost), before its
// record goes: the first end that knows says it.
func (e *Engine) ciLoopEnd(ctx context.Context, w registry.PRWork, l fixLoop, outcome, why, pushed string) {
	if l.CIHead == "" {
		return
	}
	e.noteCIFixOutcome(ctx, w.ID, l.CIHead, cmp.Or(outcome, fixwork.CIOutcomeLost), why, pushed)
}

// endCIFix ends PR work w's loop l, a CI fix whose fixer pushed nothing and
// left you nothing else (the engine's endCIFix): quietly, with the class its
// fixer named (the record's outcome cannot, fixwork.CICannotWords), in
// fix.ended and an alert, as magnum's daemon says it with a toast; rule 11
// then names the head as yours.
func (e *Engine) endCIFix(ctx context.Context, w registry.PRWork, l fixLoop) {
	why, merged := "", ""
	if cur, err := e.reg.PRWorkByID(ctx, w.ID); err == nil {
		switch s := cur.CIFix.AtHead(l.CIHead); s.Outcome {
		case fixwork.CIOutcomeCannot:
			why = s.Why
		case fixwork.CIOutcomeMerged: // fix_parent.go: the daemon's merge of the parent moved the head
			why, merged = s.Why, s.Pushed
		}
	}
	msg := ciFixEndsLead + "the CI fix found " + fixwork.CICannotWords(cmp.Or(why, "unfixed"))
	switch {
	case merged != "" && why != "":
		msg += ", on magnum's merge of the parent " + textx.ShortSHA(merged)
	case merged != "":
		msg = ciFixEndsLead + "magnum merged the parent, and CI runs on the merge " + textx.ShortSHA(merged)
	}
	e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: msg})
	e.alert(ctx, w.TaskID, workKey(w)+": "+msg)
}

// ciOutcomeOf is the CI fix's outcome of a loop that ends as end says: a
// failure fails it, a stop stops it, and an end that knows nothing of it
// (the PR closed, the cap, needs you after its push) leaves the outcome
// the settle set, else lost.
func ciOutcomeOf(end loopEnding) string {
	switch end.kind {
	case "fix.failed":
		return fixwork.CIOutcomeFailed
	case "fix.stopped":
		return fixwork.CIOutcomeStopped
	}
	return ""
}
