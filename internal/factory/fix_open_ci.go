package factory

// The look's CI fix (DECISIONS "The look's CI fix"; the port of the
// engine's look over ci_fix.go and ci_failures.go: rule 11's reads and the
// CI fix the look starts by itself). Where a required check failed at the
// head of a PR the factory fixes, green on the base, with nothing else
// open (fixwork's CIWorkOf), the look reads the base's CI of the failed
// checks once per head, failed set and base tip, at the tip its own check
// of the base recorded (lookCIBase, through the request's recordCIBase:
// one GraphQL call as the watch's poll identity; it never fetches the
// base), and, before it starts a CI fix, why they failed (lookCIRead,
// through the request's ensureCIRead, in the step's batch of Actions
// calls: lookActs), unless a read stands at the head whose runs did not
// move since (ciRunMoved, at most once a settle_quiet); a run magnum named
// that ran again since it failed takes the failure back (noteRunMoved), and
// the look decides again on what it read. With [factory] fix off it reads
// them too, so the verdict says what it would do, and starts nothing.
// Its CI fix (lookStart's CI mode, through lookQueue) is recorded first
// (noteCIFixStart, by autofix: a start whose record cannot be written does
// not start), then queued at the head with the failed entries and the
// loop's Waits; it starts only while the look's decision again at its start
// (lookStands) says so from the stored records alone, its own queued start
// left out of the CI record, with no GitHub read, and leaves the queue
// unstarted otherwise (counting nothing), a read due at the start among it
// (the check of a run magnum named against the head's runs: ciRunCheckDue),
// which the next look makes. At most fixwork.CIFixMax CI
// fixes a PR, none at a head a CI fix tried already, none for a PR that
// changes its own CI config (fixwork.CIWorkOf and CIFixWords: the rules
// stay fixwork's, so the verdict's words are the engine's).

import (
	"cmp"
	"context"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// lookCIBase reads the base's CI of the failed required checks when the
// verdict asks it (ReadCIBase: rule 11, once per head, failed set and the
// tip the look's base check recorded, the ledger's Conflict.Tip; the
// engine's readCIBase from its lookOpen), as the watch's poll identity
// (recordCIBase, which the request shares), and reports whether it read,
// for the decision again. It never fetches the base: while the look's
// check of the head against this base waits for its fetch off the loop
// (fix_open_base.go) and no tip of the base is recorded, it waits for that
// tip (the verdict says it reads the base's CI), so the base is read once,
// at the tip the fetch records, not at magnum's older base_sha and again
// (the engine's fetch, in its look, came first). With no check to wait for
// (no clone, a fetch that failed) it reads at magnum's base_sha. The
// decision again at a queued fix's start (lookStands) reads nothing, and
// without a CI client (Deps.CI nil) the look reads nothing.
func (e *Engine) lookCIBase(ctx context.Context, s *lookStep) bool {
	if s.again || e.d.CI == nil {
		return false
	}
	pr := s.f.PR
	base := cmp.Or(store.Deref(pr.BaseRef), s.c.look.Repo.DefaultBranch)
	if _, waiting := e.lookWaitOf(s.c.in.w.ID, pr.HeadSHA, base); waiting && (s.l.Conflict.Base != base || s.l.Conflict.Tip == "") {
		return false // the fetch lands at a later tick, and the base is read at its tip then
	}
	w := s.c.in.w
	if !e.recordCIBase(ctx, &w, s.c.look.FixCIPR, s.f.CI.FailedRuns, s.l, e.pollIdentity(w)) {
		return false
	}
	s.c.in.w.CIFix = w.CIFix
	e.lookCIFixFacts(s)
	return true
}

// lookCIRead reads why the head's failed checks failed, for the CI item or
// a read to check again (the verdict's RecheckCIRead; the engine's
// ensureCIRead from its lookOpen), in the step's batch of Actions calls
// (lookActs), through the request's ensureCIRead (a read that stands at
// the head is checked against the head's runs: ciRunMoved), and reports
// whether it read, for the decision again. A run magnum named that ran
// again since it failed is recorded in the start's or the re-run's record,
// and the step's CI facts are gathered again from them. The decision again
// at a queued fix's start (lookStands) reads nothing, and without a CI
// client the look reads nothing.
func (e *Engine) lookCIRead(ctx context.Context, s *lookStep) bool {
	if s.again {
		return false
	}
	acts := e.lookActs(s)
	if acts == nil {
		return false
	}
	w := s.c.in.w // the read writes the PR work's CI records, which the step's work takes, CI records alone
	take := func() { s.c.in.w.CIFix, s.c.in.w.CIDispatch, s.c.in.w.CIRerun = w.CIFix, w.CIDispatch, w.CIRerun }
	read := e.ensureCIRead(ctx, ciReader{w: &w, ci: s.c.look.FixCIPR, f: &s.f, acts: acts, facts: func() {
		take()
		e.ciHeadFacts(s.c.look.FixCIPR, s.c.in.w, &s.f)
		e.lookCIFixFacts(s)
	}})
	take()
	return read
}

// lookCIFixFacts are the step's CI fix facts (fixwork.CIFixFactsOf) from the
// PR work's CI record, magnum's list of the head's files and the step's
// ledger (the tip the base was read at): the look's decision and its
// decision again after a CI read.
func (e *Engine) lookCIFixFacts(s *lookStep) {
	c, pr := s.c, s.f.PR
	s.f.CIFix = fixwork.CIFixFactsOf(c.in.w.CIFix, c.look.Files, c.look.Listed, nil, pr, cmp.Or(store.Deref(pr.BaseRef), c.look.Repo.DefaultBranch),
		s.f, s.l)
}
