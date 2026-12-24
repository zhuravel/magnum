package factory

// The fixers' kept commits: their record and their prune. A claim's switch
// and a release keep the commits of a fix checkout's HEAD on no remote under
// refs/magnum/factory-kept/<N>/<sha> of the main clone, so no fixer's work
// is lost silently (the engine owner's T3b rulings 1 and 2), and so does the
// end of a carry. The factory records each on the PR's work (DECISIONS "A
// stop names the commit it kept"): the look's ledger lists it
// (fixwork.Ledger.Kept) and a fix.kept event under the PR's key says it
// (noteKept), so the stop's answer, `magnum factory status` and the PR's card
// name the ref and the git command that takes the commits. Nothing needs
// them once their PR closed or merged and you had the time its saves are
// kept for (slots.SaveKeep, 14 days) to look: then they go, with an event
// that names them, and the ledger's list with them (syncKept, which also
// drops the record of a ref you deleted).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// fixKeptKeep is how long a PR's kept commits stay after it closed or
// merged: as long as the saves of its checkouts.
const fixKeptKeep = slots.SaveKeep

// pruneKept deletes the kept commit refs of each PR with fix work that
// closed or merged fixKeptKeep or longer ago, as magnum's registry says
// (Magnum.PRStates; a PR it cannot read keeps them), at most once per
// pruneEvery, with a fix.kept_pruned event per PR that names how many and
// where. A read of the fix work or of magnum's registry that fails, and a
// clone the copies cannot reach, keep them, logged. The same pass drops
// from each PR's ledger the kept commits whose refs are gone (syncKept):
// the ones it just deleted, and the ones you deleted once you looked.
func (e *Engine) pruneKept(ctx context.Context, now time.Time) {
	if e.d.Copies == nil || e.d.Magnum == nil || !e.keptPruned.IsZero() && now.Sub(e.keptPruned) < pruneEvery {
		return
	}
	e.keptPruned = now
	rows, err := e.reg.PRWorkIn(ctx, registry.PRWorkIdle, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview,
		registry.PRWorkPushing, registry.PRWorkReviewing, registry.PRWorkHeld)
	if err != nil {
		e.log.Warn("prune the fixers' kept commits: read the PRs' fix work", "err", err)
		return
	}
	if len(rows) == 0 {
		return
	}
	refs := make([]PRRef, len(rows))
	for i, w := range rows {
		refs[i] = PRRef{Repo: w.Repo, Number: w.Number}
	}
	states, err := e.d.Magnum.PRStates(ctx, refs)
	if err != nil {
		e.log.Warn("prune the fixers' kept commits: read the PRs in magnum's registry", "err", err)
		return
	}
	for i, w := range rows {
		e.pruneKeptOf(ctx, w, states[refs[i]], now)
		e.syncKept(ctx, w)
	}
}

// pruneKeptOf is pruneKept for PR work w, whose PR is st in magnum's
// registry: its kept refs go once the PR closed or merged fixKeptKeep or
// longer ago.
func (e *Engine) pruneKeptOf(ctx context.Context, w registry.PRWork, st PRState, now time.Time) {
	at, how := closedAt(st)
	if at.IsZero() || now.Sub(at) < fixKeptKeep {
		return
	}
	gone, err := e.d.Copies.PruneFixKept(ctx, w)
	if err != nil {
		e.log.Warn("prune the fixers' kept commits", "pr", workKey(w), "err", err)
		return
	}
	if len(gone) > 0 {
		e.event(ctx, w.TaskID, "fix.kept_pruned", registry.PhaseInfo, fmt.Sprintf("%s: deleted its %d kept commit ref(s) under %s%d/: the "+
			"PR %s on %s, at least 14 days ago", workKey(w), len(gone), fixKeptPrefix, w.Number, how, at.Local().Format("Jan 2")))
	}
}

// closedAt is when the PR st closed or merged, and which; zero for an open
// PR or one magnum's registry does not have.
func closedAt(st PRState) (time.Time, string) {
	switch {
	case st.GHState == store.GHMerged && st.MergedAt != nil:
		return *st.MergedAt, "merged"
	case st.GHState == store.GHClosed && st.ClosedAt != nil:
		return *st.ClosedAt, "closed"
	}
	return time.Time{}, ""
}

// noteKept records, on the loop, the commits a claim, a move, a release or
// the end of a carry of PR work w kept under refs of its main clone: one
// fix.kept event each under the PR's key, in the words the stop's answer
// says them in (fixwork.KeptCommit.Words: the ref, the clone, how long it
// stays and the git command that takes the commits), and the look's ledger
// lists them (fixwork.Ledger.Kept), which `magnum factory status` and the
// PR's card read. Work whose row is gone (its PR's fix work ended for good)
// keeps the events alone.
func (e *Engine) noteKept(ctx context.Context, w registry.PRWork, kept []fixwork.KeptCommit) {
	if len(kept) == 0 {
		return
	}
	for _, k := range kept {
		e.event(ctx, w.TaskID, "fix.kept", registry.PhaseInfo, workKey(w)+": "+k.Words())
	}
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err == nil {
		l := cur.Ledger
		l.AddKept(kept...)
		err = e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) })
	}
	if err != nil && !errors.Is(err, registry.ErrNotFound) {
		e.log.Warn("fix lane: record the kept commits", "work", w.ID, "err", err)
	}
}

// keptAfter is a job's note, off the loop, of the commits a move of PR work
// w's checkout kept: only the loop writes a PR's ledger, so the note waits
// for the next tick (noteKeptAfter).
func (e *Engine) keptAfter(w registry.PRWork, kept []fixwork.KeptCommit) {
	if len(kept) == 0 {
		return
	}
	e.fixKeptMu.Lock()
	defer e.fixKeptMu.Unlock()
	e.fixKeptNotes = append(e.fixKeptNotes, keptNote{w: w, kept: kept})
}

// keptNote is what keptAfter left the loop: PR work w and the commits kept.
type keptNote struct {
	w    registry.PRWork
	kept []fixwork.KeptCommit
}

// noteKeptAfter records, on the loop, what the jobs off it noted since the
// last tick (keptAfter).
func (e *Engine) noteKeptAfter(ctx context.Context) {
	e.fixKeptMu.Lock()
	notes := e.fixKeptNotes
	e.fixKeptNotes = nil
	e.fixKeptMu.Unlock()
	for _, n := range notes {
		e.noteKept(ctx, n.w, n.kept)
	}
}

// keptClause says the commits a stop kept after the stop's own words: "; 1
// commit on no remote is kept as <ref> in <clone> until 14 days after the PR
// closes: `git -C <clone> cherry-pick <sha>` takes it" for each; "" for
// none, so a stop that kept nothing names no commit.
func keptClause(kept []fixwork.KeptCommit) string {
	var b strings.Builder
	for _, k := range kept {
		b.WriteString("; " + k.Words())
	}
	return b.String()
}

// syncKept drops from PR work w's ledger the kept commits whose refs their
// main clone no longer has (the prune's, or your `git update-ref -d` once
// you looked), so the list names only commits that are still there. A clone
// that is not there (a drive unplugged) or cannot be read says nothing of
// its refs: their records stay.
func (e *Engine) syncKept(ctx context.Context, w registry.PRWork) {
	if len(w.Ledger.Kept) == 0 {
		return
	}
	listed := map[string][]string{} // a clone's kept refs of the PR
	silent := map[string]bool{}     // the clones that say nothing of theirs
	var gone []string
	for _, k := range w.Ledger.Kept {
		if _, seen := listed[k.Clone]; !seen && !silent[k.Clone] {
			refs, ok, err := e.d.Copies.FixKeptRefs(ctx, k.Clone, w.Number)
			if err != nil {
				e.log.Warn("fix lane: read a PR's kept commit refs", "pr", workKey(w), "err", err)
			}
			if err != nil || !ok {
				silent[k.Clone] = true
			} else {
				listed[k.Clone] = refs
			}
		}
		if !silent[k.Clone] && !slices.Contains(listed[k.Clone], k.Ref) {
			gone = append(gone, k.Ref)
		}
	}
	if len(gone) == 0 {
		return
	}
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err != nil {
		return
	}
	l := cur.Ledger
	if !l.DropKept(gone) {
		return
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) }); err != nil {
		e.log.Warn("fix lane: drop the kept commits whose refs are gone", "work", w.ID, "err", err)
	}
}

// PruneFixKept deletes PR work w's kept commit refs in its main clone
// (fixKeptRef: refs/magnum/factory-kept/<N>/*) and returns them; none when
// the clone is not there.
func (c *copySet) PruneFixKept(ctx context.Context, w registry.PRWork) ([]string, error) {
	place, err := c.fixPlaceOf(ctx, w)
	if _, wait := errors.AsType[noCopy](err); wait {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	refs, _, err := c.FixKeptRefs(ctx, place.clone, w.Number)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, ref := range refs {
		if err := c.git.UpdateRefDelete(ctx, place.clone, ref); err != nil {
			return gone, err
		}
		gone = append(gone, ref)
	}
	return gone, nil
}

// FixKeptRefs lists the kept commit refs of PR number in the main clone
// clone (refs/magnum/factory-kept/<number>/*); ok is false when the clone
// is not there, which says nothing of them.
func (c *copySet) FixKeptRefs(ctx context.Context, clone string, number int) (refs []string, ok bool, err error) {
	if clone == "" || !fsx.Exists(clone) {
		return nil, false, nil
	}
	prefix := fixKeptPrefix + strconv.Itoa(number) + "/"
	all, err := c.git.RefsUnder(ctx, clone, prefix)
	if err != nil {
		return nil, false, err
	}
	for _, ref := range all {
		if strings.HasPrefix(ref, prefix) {
			refs = append(refs, ref)
		}
	}
	return refs, true, nil
}
