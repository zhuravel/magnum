package factory

// The prune of the fixers' kept commits (the engine owner's T3b rulings 1
// and 2): a claim's switch and a release keep the commits of a fix
// checkout's HEAD on no remote under refs/magnum/factory-kept/<N>/<sha> of
// the main clone, so no fixer's work is lost silently. Nothing needs them
// once their PR closed or merged and you had the time its saves are kept
// for (slots.SaveKeep, 14 days) to look: then they go, with an event that
// names them.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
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
// clone the copies cannot reach, keep them, logged.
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
		st := states[refs[i]]
		at, how := closedAt(st)
		if at.IsZero() || now.Sub(at) < fixKeptKeep {
			continue
		}
		gone, err := e.d.Copies.PruneFixKept(ctx, w)
		if err != nil {
			e.log.Warn("prune the fixers' kept commits", "pr", workKey(w), "err", err)
			continue
		}
		if len(gone) > 0 {
			e.event(ctx, w.TaskID, "fix.kept_pruned", registry.PhaseInfo, fmt.Sprintf("%s: deleted its %d kept commit ref(s) under %s%d/: the "+
				"PR %s on %s, at least 14 days ago", workKey(w), len(gone), fixKeptPrefix, w.Number, how, at.Local().Format("Jan 2")))
		}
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
	if !fsx.Exists(place.clone) {
		return nil, nil
	}
	refs, err := c.git.RefsUnder(ctx, place.clone, fixKeptPrefix+strconv.Itoa(w.Number)+"/")
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, ref := range refs {
		if !strings.HasPrefix(ref, fixKeptPrefix+strconv.Itoa(w.Number)+"/") {
			continue
		}
		if err := c.git.UpdateRefDelete(ctx, place.clone, ref); err != nil {
			return gone, err
		}
		gone = append(gone, ref)
	}
	return gone, nil
}
