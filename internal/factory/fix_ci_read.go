package factory

// The CI fix's reads, which the CI fix by request (fix_ci.go: ciVerdict)
// and the look's CI fix (fix_open_ci.go: lookCIBase, lookCIRead) share, so
// the two cannot drift (DECISIONS "The look's CI fix"; the port of the
// engine's readCIBase, ensureCIRead, ciRunMoved, readCIFailures and
// noteRunMoved): the head's required CI as rule 11 reads it (ciHeadFacts),
// the base's CI of the failed required checks (recordCIBase: one GraphQL
// call as the watch's poll identity, once per head, failed set and base
// tip), and the CI reader's read of why they failed before a start
// (ensureCIRead, over a batch of Actions calls), which a read that stands
// at the head takes unless the run it named ran again (ciRunMoved: the
// head's runs, read at most once a settle_quiet before the start the read
// would feed). Each records what it read in the PR work's CI records, and
// says a read that failed once while its cause stays the same, in
// readFailed's words (GitHub's status, never its message).

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// ciHeadFacts sets f's CI of the head of magnum's PR ci for PR work w
// (rule 11's, which ciFacts and the look's lookCI share): the head's
// required CI (fixwork.HeadCI), with a check that did not run failed where
// the run magnum's start of ci_dispatch's workflow (w's CIDispatch at the
// head) or its re-run (w's CIRerun at the head) ended failure
// (fixwork.CIShape3), and the CI workflow and those records.
func (e *Engine) ciHeadFacts(ci FixCIPR, w registry.PRWork, f *fixwork.Facts) {
	full := ci.Repo.FullName()
	f.CI = fixwork.HeadCI(ci.PR, ci.Required, ci.GitHub, e.cfg.IgnoreChecks(full), e.cfg.CIDispatch(full) != "")
	f.CIWorkflow, f.CIStart, f.CIRerun = "", fixwork.CIStart{}, fixwork.CIRerun{}
	if len(f.CI.Missing) > 0 {
		if f.CIWorkflow = e.cfg.CIDispatch(full); f.CIWorkflow != "" && w.CIDispatch.Head == ci.PR.HeadSHA {
			f.CIStart = w.CIDispatch
		}
		if w.CIRerun.Head == ci.PR.HeadSHA {
			f.CIRerun = w.CIRerun
		}
		f.CI = fixwork.CIShape3(f.CI, f.CIStart, f.CIRerun)
	}
}

// recordCIBase reads the CI of the base of magnum's PR ci for runs, the
// failed required checks of its head, as identity (the watch's poll
// identity) in one GraphQL call (PRCI.BaseChecks: the base's tip and its
// first parents), at the tip fixwork.CIBaseTip gives of l (the tip the
// look's check of the base recorded, the ledger's Conflict.Tip; else
// magnum's base_sha: no read fetches the base), and records each check's
// word in PR work w's CI record (its Base, keyed by the head, the failed
// set and the tip), which w takes; it reports whether it recorded. A read
// that fails is recorded as failed, tried again settle_max later
// (fix.ci_base_error, readFailed's words, once while its cause stays the
// same); nothing is read without a tip or a client.
func (e *Engine) recordCIBase(ctx context.Context, w *registry.PRWork, ci FixCIPR, runs []fixwork.CIFailedCheck, l fixwork.Ledger,
	identity string) bool {
	pr, repo := ci.PR, ci.Repo
	base := cmp.Or(store.Deref(pr.BaseRef), repo.DefaultBranch)
	tip := fixwork.CIBaseTip(pr, l, base)
	read := fixwork.CIBaseRead{Head: pr.HeadSHA, Key: fixwork.CIKeyAt(runs), Tip: tip, At: e.now()}
	var commits []github.CommitWithChecks
	var err error
	switch {
	case e.d.CI == nil || tip == "":
		read.Failed = true
	default:
		if commits, err = e.d.CI.BaseChecks(ctx, identity, repo.Owner, repo.Name, tip); err != nil {
			read.Failed = true
			if e.ciNote(*w, "ci_base", err.Error()) {
				e.event(ctx, w.TaskID, "fix.ci_base_error", registry.PhaseFail, fmt.Sprintf("%s: the CI of %s's base at %s, read as %s: %s",
					workKey(*w), textx.ShortSHA(pr.HeadSHA), textx.ShortSHA(tip), identity, readFailed(identity, err)))
			}
		} else {
			e.ciNote(*w, "ci_base", "")
		}
	}
	if !read.Failed {
		for _, c := range runs {
			read.Checks = append(read.Checks, fixwork.CIBaseOf(commits, c))
		}
	}
	if err := e.updateCIFix(ctx, w, func(r *fixwork.CIFixRecord) bool { r.Base = read; return true }); err != nil {
		e.log.Warn("fix lane: record the base's CI", "work", w.ID, "err", err)
		return false
	}
	return true
}

// ciReader is a CI fix's read of why the failed checks failed, as the
// request and the look make it (ensureCIRead): the PR's work (w: the
// records the read writes, which w takes), magnum's PR (ci), the facts the
// read is made by (f: the failed checks, the settle, the time and the CI
// fix facts with the read that stands; the read takes its place there),
// the batch of Actions calls it goes over (acts), and how f's CI facts are
// gathered again from w's records once a run magnum named ran again
// (facts: the request's ciFacts, the look's lookCIFacts).
type ciReader struct {
	w     *registry.PRWork
	ci    FixCIPR
	f     *fixwork.Facts
	acts  *ciBatch
	facts func()
}

// ensureCIRead is the CI reader's read before a CI fix of r (the engine's
// ensureCIRead), in r's batch of Actions calls, and reports whether it read
// (f changed, so the caller decides again). A read of the failed set that
// stands at the head is taken unless the runs it named moved since
// (ciRunMoved). Else it reads why the failed checks failed
// (fixwork.ReadCIFailures), writes ci-failures.json and ci-failures.md
// into the PR work's folder for the head and says it (fix.ci_read: counts
// and the file's digest, never a line of it), and records the read in the
// PR work's CI record (its Read). A read that failed (no client, a refused
// token, the runs or the jobs unread) is Unread with no file, said once
// (fix.ci_read_error, readFailed's words); a refused token, and a build
// with no CI client, say why (UnreadWhy: no later read works either, and
// rule 11 names the CI as yours); a run whose newest attempt has
// not ended is Running; a check of a run magnum named (its start or
// re-run) that ran again since it failed (Moved) takes the failure back out
// of r's facts: that run goes in the start's or the re-run's record
// (noteRunMoved), and no read is recorded.
func (e *Engine) ensureCIRead(ctx context.Context, r ciReader) bool {
	if r.f.CIFix.Read.Head != "" && !e.ciRunMoved(ctx, r) {
		return false
	}
	pr, as := r.ci.PR, r.acts.as
	read := fixwork.CIFailRead{Head: pr.HeadSHA, At: e.now()}
	var file fixwork.CIFailures
	got, f, err := e.readCIFailed(ctx, r, read.At)
	switch {
	case err != nil:
		read.Unread = true
		switch {
		case errors.Is(err, identity.ErrActionsNotGranted):
			read.UnreadWhy = actionsNotGranted(as)
		case errors.Is(err, errNoCIClient): // a build that reads no CI on GitHub (P3-2 of T4d.4's review)
			read.UnreadWhy = errNoCIClient.Error()
		}
		if e.ciNote(*r.w, "ci_read", err.Error()) {
			e.event(ctx, r.w.TaskID, "fix.ci_read_error", registry.PhaseFail, fmt.Sprintf("%s: the failed CI at %s, read as %s: %s", workKey(*r.w),
				textx.ShortSHA(pr.HeadSHA), as, readFailed(as, err)))
		}
	case got.Moved != nil:
		e.noteRunMoved(ctx, r, *got.Moved)
		return true
	default:
		read, file = got, f
	}
	if !read.Unread && !read.Running {
		e.writeCIRead(ctx, r, &read, file)
	}
	read.Key = fixwork.CIKeyAt(r.f.CI.FailedRuns)
	if err := e.updateCIFix(ctx, r.w, func(rec *fixwork.CIFixRecord) bool { rec.Read = read; return true }); err != nil {
		e.log.Warn("fix lane: record the read of the failed CI", "work", r.w.ID, "err", err)
		return false
	}
	r.f.CIFix.Read = read
	return true
}

// ciRunCheckDue reports whether the standing read of f's failed checks is
// due its check against the head's runs (ciRunMoved): it is of a run magnum
// named (a failed check with its Run: fixwork.CIShape3), and a settle_quiet
// has passed since the read or its last check (Read.At, Read.Checked).
// ciRunMoved and the starts of a queued CI fix (lookStands, ciVerdict)
// share it, so the two cannot drift (P2-1 of T4d.4's review).
func ciRunCheckDue(f fixwork.Facts) bool {
	rd := f.CIFix.Read
	named := slices.ContainsFunc(f.CI.FailedRuns, func(c fixwork.CIFailedCheck) bool { return c.Run != 0 })
	return named && !f.Now.Before(later(rd.At, rd.Checked).Add(f.Settle.Quiet))
}

// ciRunMoved reports whether the standing read of r's failed checks is of a
// run magnum named (fixwork.CIShape3: its start of ci_dispatch's workflow
// or its re-run of the head, which no rollup shows, so a re-run of it by
// hand shows nowhere else) whose newest attempt is no longer the one read,
// has not ended or did not fail, or, for magnum's start, that a later start
// of its workflow at the head speaks for (fixwork.CIRunNow): the engine's
// ciRunMoved, which serves the request and the look alike (P3-6 of T4b's
// review). It reads the head's runs, in r's batch, at most once per
// settle_quiet (ciRunCheckDue: the standing read's Checked, recorded),
// before the start the read would feed. A read of no named run, or one that
// fails (logged, and tried again a settle_quiet later, as one that found
// nothing moved), leaves the read standing.
func (e *Engine) ciRunMoved(ctx context.Context, r ciReader) bool {
	f := r.f
	rd := f.CIFix.Read
	if !ciRunCheckDue(*f) {
		return false
	}
	checked := func() bool { // the read stands; the next check is a settle_quiet away
		now := e.now()
		if err := e.updateCIFix(ctx, r.w, func(rec *fixwork.CIFixRecord) bool {
			if rec.Read.Head != rd.Head || rec.Read.Key != rd.Key {
				return false
			}
			rec.Read.Checked = now
			return true
		}); err != nil {
			e.log.Warn("fix lane: record the check of the failed CI's runs", "work", r.w.ID, "err", err)
		}
		f.CIFix.Read.Checked = now
		return false
	}
	gh, err := r.acts.client(ctx)
	var runs []github.WorkflowRun
	if err == nil {
		runs, err = gh.HeadRuns(ctx, r.ci.Repo.Owner, r.ci.Repo.Name, r.ci.PR.HeadSHA)
	}
	if err != nil { // tried again a settle_quiet later, not at every look while the start waits
		e.log.Info("fix lane: the head's runs before a CI fix", "work", r.w.ID, "err", readFailed(r.acts.as, err))
		return checked()
	}
	for _, c := range f.CI.FailedRuns {
		run, moved := fixwork.CIRunNow(runs, c)
		switch {
		case moved: // a newer attempt or run that has not ended or did not fail
			return true
		case run.ID == 0: // no run magnum named, or one GitHub no longer lists
			continue
		}
		if i := slices.IndexFunc(rd.Runs, func(x fixwork.CIReadRun) bool { return x.ID == run.ID }); i < 0 || rd.Runs[i].Attempt != run.Attempt {
			return true
		}
	}
	return checked()
}

// readCIFailed reads why r's failed checks failed at at
// (fixwork.ReadCIFailures), in r's batch of Actions calls.
func (e *Engine) readCIFailed(ctx context.Context, r ciReader, at time.Time) (fixwork.CIFailRead, fixwork.CIFailures, error) {
	gh, err := r.acts.client(ctx)
	if err != nil {
		return fixwork.CIFailRead{}, fixwork.CIFailures{}, err
	}
	return fixwork.ReadCIFailures(ctx, gh, r.ci.Repo.Owner, r.ci.Repo.Name, r.ci.PR, fixwork.CIChecksFor(r.f.CI.FailedRuns, r.w.CIFix.Base), at)
}

// writeCIRead writes the CI reader's file of read (ci-failures.json and its
// short ci-failures.md) into r's PR work's folder for the head and says it
// (fix.ci_read); a file that cannot be written makes the read Unread.
func (e *Engine) writeCIRead(ctx context.Context, r ciReader, read *fixwork.CIFailRead, file fixwork.CIFailures) {
	pr, w := r.ci.PR, *r.w
	b, err := json.MarshalIndent(file, "", "  ")
	if err == nil {
		b = append(b, '\n')
		err = fixwork.WriteCIFiles(e.ciDir(w, pr.HeadSHA), b, fixwork.CIFailuresText(r.ci.Repo, pr, file))
	}
	if err != nil {
		read.Unread = true
		e.log.Warn("fix lane: write the failed CI's file", "work", w.ID, "err", err)
		return
	}
	sum := sha256.Sum256(b)
	read.File, read.Digest = filepath.Join(e.ciDir(w, pr.HeadSHA), fixwork.CIFailuresFile), hex.EncodeToString(sum[:])
	read.Jobs, read.Steps, read.Lines, read.Bytes = file.Counts()
	e.ciNote(w, "ci_read", "")
	e.event(ctx, w.TaskID, "fix.ci_read", registry.PhaseInfo, fmt.Sprintf("%s: the failed CI at %s: %s, %s, %s (digest %s, read as %s)", workKey(w),
		textx.ShortSHA(pr.HeadSHA), textx.Count(read.Jobs, "job", "jobs"), textx.Count(read.Steps, "failed step", "failed steps"),
		textx.Count(read.Lines, "line", "lines"), textx.ShortSHA(read.Digest), r.acts.as))
}

// ciDir is where the CI reader's files of PR work w's head lie: its folder's
// ci/<head>.
func (e *Engine) ciDir(w registry.PRWork, head string) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), "ci", head)
}

// noteRunMoved records run, which now speaks for the run magnum named that
// one of r's failed checks failed in (a re-run of it by hand, or a later
// start of ci_dispatch's workflow at the head), with when it was found
// (Moved): as the start's run (PRWork.CIDispatch) for magnum's start, as
// the attempt (PRWork.CIRerun's Seen) for its re-run; then r's CI facts are
// gathered again from the records (r.facts), which takes the failure back
// (the look waits for that run as for its own, and the fix lane's tick
// reads it: ciAwaitRun, ciAwaitRerun). A record it could not write is
// logged, and the facts take the run all the same. Where no record names
// the run, the failure stays out of these facts alone (the engine's): the
// head's CI without magnum's runs.
func (e *Engine) noteRunMoved(ctx context.Context, r ciReader, run github.WorkflowRun) {
	now := e.now()
	w := r.w
	switch rr := w.CIRerun; {
	case slices.ContainsFunc(r.f.CI.FailedRuns, func(c fixwork.CIFailedCheck) bool { return c.Dispatched }):
		s := w.CIDispatch
		s.Run, s.Moved = &fixwork.CIRun{ID: run.ID, Status: run.Status, Conclusion: run.Conclusion}, now
		if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.CIDispatch(s) }); err != nil {
			e.log.Warn("fix lane: record the run of magnum's start that ran again", "work", w.ID, "err", err)
		}
		w.CIDispatch = s
	case rr.Run != nil && rr.Run.ID == run.ID:
		rr.Seen, rr.Moved = &fixwork.CIAttempt{Attempt: run.Attempt, Status: run.Status, Conclusion: run.Conclusion}, now
		if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.CIRerun(rr) }); err != nil {
			e.log.Warn("fix lane: record the re-run's attempt by hand", "work", w.ID, "err", err)
		}
		w.CIRerun = rr
	default: // no record names the run: the failure stays out of this read's facts
		full := r.ci.Repo.FullName()
		r.f.CI = fixwork.HeadCI(r.ci.PR, r.ci.Required, r.ci.GitHub, e.cfg.IgnoreChecks(full), e.cfg.CIDispatch(full) != "")
		return
	}
	e.log.Info("fix lane: a run that failed ran again", "work", w.ID, "head", textx.ShortSHA(r.ci.PR.HeadSHA), "workflow", run.Workflow,
		"run", run.ID, "attempt", run.Attempt, "status", run.Status, "conclusion", run.Conclusion)
	r.facts()
}
